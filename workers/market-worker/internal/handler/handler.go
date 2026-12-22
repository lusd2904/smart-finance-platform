package handler

import (
	"context"
	"fmt"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/heatsnap"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/queue"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/store"
)

// nativeJobs run entirely in Go without Python delegation.
var nativeJobs = map[string]bool{
	"market_sync":            true,
	"eod_kline_sync":         true,
	"klines_slow":            true,
	"board_warmup":           true,
	"listings_sync":          true,
	"finance_briefings":      true,
	"market_heat_collect":    true,
	"symbol_content":         true,
	"earnings_calendar_sync": true,
	"market_heat_snapshot":   true,
	"symbol_detail_snapshot": true,
	"split_adjust":           true,
	"sector_backfill":        true,
	"microstructure_compute": true,
	"smart_money_sync":       true,
	"macro_calendar_sync":    true,
}

type Handler struct {
	store *store.Service
}

func New(store *store.Service) *Handler {
	return &Handler{store: store}
}

func (h *Handler) Handle(ctx context.Context, job queue.Job) (interface{}, error) {
	if nativeJobs[job.Type] {
		return h.handleNative(ctx, job)
	}
	return nil, jobspec.Permanent(fmt.Errorf("unsupported market job type: %s", job.Type))
}

func (h *Handler) handleNative(ctx context.Context, job queue.Job) (interface{}, error) {
	switch job.Type {
	case "market_sync":
		years := intFrom(job.Payload["years"], 10)
		symbol := stringFrom(job.Payload["symbol"])
		if symbol != "" {
			market := stringFrom(job.Payload["market"])
			if market == "" {
				market = "US"
			}
			pts, err := h.store.SyncSymbol(ctx, symbol, market, years)
			if err != nil {
				return nil, err
			}
			return map[string]interface{}{
				"synced_symbols": []string{symbol},
				"total_points":   pts,
				"details":        map[string]int{symbol: pts},
			}, nil
		}
		return h.store.SyncFeatured(ctx, years)
	case "eod_kline_sync":
		market := stringFrom(job.Payload["market"])
		if market == "" {
			market = "US"
		}
		opt := store.EODOptions{
			Days:       intFrom(job.Payload["days"], 10),
			Full:       boolFrom(job.Payload["full"]),
			Years:      intFrom(job.Payload["years"], 2),
			Symbols:    listFrom(job.Payload["symbols"]),
			Force:      boolFrom(job.Payload["force"]),
			SkipMinute: boolFrom(job.Payload["skipMinute"]),
		}
		return h.store.SyncEODMarket(ctx, market, opt)
	case "klines_slow":
		years := intFrom(job.Payload["years"], 10)
		return h.store.SyncUniverse(ctx, years)
	case "board_warmup":
		return h.store.RefreshBoardQuotesCache(ctx)
	case "listings_sync":
		return h.store.SyncFromMySQL(ctx)
	case "finance_briefings":
		return h.store.RefreshFinanceBriefings(ctx)
	case "market_heat_collect":
		market := stringFrom(job.Payload["market"])
		if market == "" {
			market = "US"
		}
		tradeDate := stringFrom(job.Payload["tradeDate"])
		if tradeDate == "" {
			tradeDate = stringFrom(job.Payload["trade_date"])
		}
		return h.store.CollectMarketHeat(ctx, market, tradeDate)
	case "symbol_content":
		return h.store.RefreshSymbolContent(ctx)
	case "market_heat_snapshot":
		// 2026-10-29 市场热度快照 + 每市场复盘分析 (internal/heatsnap)
		return h.store.HeatSnapshot(ctx, stringFrom(job.Payload["market"]), boolFrom(job.Payload["final"]), boolFrom(job.Payload["force"]))
	case "symbol_detail_snapshot":
		// 2026-10-30 详情页指标预计算（slow lane）
		chain := false // AI 排程由 notify-worker 的 digest lane 自动完成；chainAI=true 时才额外投 llm 队列
		if v, ok := job.Payload["chainAI"]; ok {
			chain = boolFrom(v)
		}
		return h.store.DetailSnapshot(ctx, stringFrom(job.Payload["market"]), boolFrom(job.Payload["force"]), listFrom(job.Payload["symbols"]), chain)
	case "split_adjust":
		// 2026-10-30 美股拆股/合股每日检测 + 前复权（slow lane，排在 EOD 拉日K 之后、详情快照之前）
		return h.store.SplitAdjust(ctx, job.Payload)
	case "earnings_calendar_sync":
		return h.store.RunEarningsCalendarSync(ctx, job.Payload)
	case "sector_backfill":
		market := marketOrAll(job.Payload)
		days := intFrom(job.Payload["days"], 30)
		return heatsnap.BackfillSectorDaily(ctx, h.store.DB(), market, days)
	case "microstructure_compute":
		market := marketOrAll(job.Payload)
		tradeDate := stringFrom(job.Payload["tradeDate"])
		if tradeDate == "" {
			tradeDate = stringFrom(job.Payload["trade_date"])
		}
		return h.store.ComputeMicrostructureDaily(ctx, market, tradeDate)
	case "smart_money_sync":
		market := stringFrom(job.Payload["market"])
		tradeDate := stringFrom(job.Payload["tradeDate"])
		if tradeDate == "" {
			tradeDate = stringFrom(job.Payload["trade_date"])
		}
		return h.store.SyncSmartMoney(ctx, market, tradeDate)
	case "macro_calendar_sync":
		return h.store.SyncMacroCalendar(ctx)
	default:
		return nil, jobspec.Permanent(fmt.Errorf("unhandled native job: %s", job.Type))
	}
}

func marketOrAll(payload map[string]interface{}) string {
	market := stringFrom(payload["market"])
	if market == "" {
		return "ALL"
	}
	return market
}

func intFrom(v interface{}, fallback int) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		var n int
		_, _ = fmt.Sscan(x, &n)
		if n > 0 {
			return n
		}
	}
	return fallback
}

func stringFrom(v interface{}) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func boolFrom(v interface{}) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x == "1" || x == "true" || x == "yes"
	}
	return false
}

func listFrom(v interface{}) []string {
	var out []string
	switch x := v.(type) {
	case []interface{}:
		for _, e := range x {
			if s := fmt.Sprint(e); s != "" {
				out = append(out, s)
			}
		}
	case string:
		for _, e := range strings.Split(x, ",") {
			if e = strings.TrimSpace(e); e != "" {
				out = append(out, e)
			}
		}
	}
	return out
}
