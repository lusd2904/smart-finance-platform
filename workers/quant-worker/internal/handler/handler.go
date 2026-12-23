package handler

import (
	"context"
	"fmt"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/queue"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/store"
	"github.com/redis/go-redis/v9"
)

// Combined native set after #77 + #78:
//
//	#77 — factor_scan, factor_qc, strategy_run, daily_list_scan
//	#78 — daily_list_open, auto_trade_scan, position_monitor (LO sell with collar when auto_trade on)
var nativeJobs = map[string]bool{
	"indicator_refresh":        true,
	"factor_scan":              true,
	"factor_qc":                true,
	"strategy_run":             true,
	"daily_list_scan":          true,
	"position_monitor":         true,
	"daily_list_open":          true,
	"auto_trade_scan":          true,
	"reconcile_unknown_orders": true,
}

type Handler struct {
	store    *store.Service
	jobs     *jobs.Repo
	broker   tradeexec.Broker
	strategy jobs.StrategyClient
	rdb      *redis.Client
	reader   *klineread.Reader
	keys     jobs.EncKeys
	Metrics  *metrics.Registry
}

func New(storeSvc *store.Service, repo *jobs.Repo, broker tradeexec.Broker, strategy jobs.StrategyClient, rdb *redis.Client, reader *klineread.Reader, cfg config.Config) *Handler {
	return &Handler{
		store: storeSvc, jobs: repo, broker: broker, strategy: strategy, rdb: rdb, reader: reader,
		keys: jobs.EncKeys{CredentialKey: cfg.CredentialKey, JWTSecret: cfg.JWTSecret, AppEnv: cfg.AppEnv},
	}
}

func NativeJobTypes() []string {
	return []string{
		"indicator_refresh", "factor_scan", "factor_qc", "strategy_run",
		"daily_list_scan", "position_monitor", "daily_list_open", "auto_trade_scan", "reconcile_unknown_orders",
	}
}

func DeferredJobTypes() []string {
	return nil
}

func (h *Handler) Handle(ctx context.Context, job queue.Job) (interface{}, error) {
	if nativeJobs[job.Type] {
		return h.handleNative(ctx, job)
	}
	return nil, jobspec.Permanent(fmt.Errorf("unsupported quant job type: %s", job.Type))
}

func (h *Handler) handleNative(ctx context.Context, job queue.Job) (interface{}, error) {
	switch job.Type {
	case "indicator_refresh":
		return h.store.RunIndicatorRefresh(ctx)
	case "factor_scan":
		profile := stringFrom(job.Payload["profile"])
		if profile == "" {
			profile = "balanced"
		}
		return h.store.RunFactorScan(ctx, profile)
	case "factor_qc":
		market := strings.ToUpper(stringFrom(job.Payload["market"]))
		if market == "" {
			market = "US"
		}
		return h.store.RunFactorQC(ctx, market)
	case "strategy_run":
		return h.store.RunStrategy(ctx, job.Payload)
	case "daily_list_scan":
		return h.store.RunDailyListScan(ctx, job.Payload)
	case "position_monitor":
		res, err := jobs.RunPositionMonitor(ctx, h.jobs, h.broker, h.rdb, h.keys, h.klineClose)
		if err == nil {
			recordOrderMetrics(h.Metrics, res)
		}
		return res, err
	case "daily_list_open":
		res, err := jobs.RunDailyListOpen(ctx, h.jobs, h.broker, h.rdb, h.keys)
		if err == nil {
			recordOrderMetrics(h.Metrics, res)
		}
		return res, err
	case "auto_trade_scan":
		res, err := jobs.RunAutoTradeScan(ctx, h.jobs, h.broker, h.strategy, h.rdb, h.keys, job.Payload)
		if err == nil {
			recordOrderMetrics(h.Metrics, res)
		}
		return res, err
	case "reconcile_unknown_orders":
		return jobs.RunReconcileUnknownOrders(ctx, h.jobs, h.broker, h.rdb, h.keys)
	default:
		return nil, jobspec.Permanent(fmt.Errorf("unhandled native job: %s", job.Type))
	}
}

func recordOrderMetrics(reg *metrics.Registry, res map[string]interface{}) {
	if reg == nil || res == nil {
		return
	}
	if n, ok := res["submittedOrdersCount"].(int); ok {
		for i := 0; i < n; i++ {
			reg.IncCounter("sfp_orders_total", "outcome", "submitted")
		}
	}
	if n, ok := res["soldCount"].(int); ok {
		for i := 0; i < n; i++ {
			reg.IncCounter("sfp_orders_total", "outcome", "submitted")
		}
	}
	if n, ok := res["unknownCount"].(int); ok {
		for i := 0; i < n; i++ {
			reg.IncCounter("sfp_orders_total", "outcome", "unknown")
		}
	}
	if decisions, ok := res["decisions"].([]map[string]interface{}); ok {
		for _, d := range decisions {
			if unk, _ := d["unknown"].(bool); unk {
				reg.IncCounter("sfp_orders_total", "outcome", "unknown")
			}
		}
	}
	if outcomes, ok := res["outcomes"].([]map[string]interface{}); ok {
		for _, o := range outcomes {
			if unk, _ := o["unknown"].(bool); unk {
				reg.IncCounter("sfp_orders_total", "outcome", "unknown")
			} else if okVal, _ := o["ok"].(bool); okVal {
				if idemp, _ := o["idempotent"].(bool); !idemp {
					reg.IncCounter("sfp_orders_total", "outcome", "submitted")
				}
			}
		}
	}
}

func stringFrom(v interface{}) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func (h *Handler) klineClose(ctx context.Context, market string, symbols []string) (map[string]float64, error) {
	out := map[string]float64{}
	if h.reader == nil {
		return out, nil
	}
	grouped, err := h.reader.QueryLatestDailyValues(ctx, market, symbols, 1, "-30d")
	if err != nil {
		return out, err
	}
	for _, sym := range symbols {
		bars := grouped[sym]
		if len(bars) == 0 {
			continue
		}
		out[sym] = bars[len(bars)-1].Close
	}
	return out, nil
}
