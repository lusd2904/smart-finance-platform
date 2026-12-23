package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/logx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/autoscan"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/cache"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/handlers"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/influx"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/middleware"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/platform"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/queue"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/repo"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/service"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

const (
	gracefulShutdownTimeout = 35 * time.Second
	unknownOrderMetricKey   = `sfp_orders_total{service="trade-api",outcome="unknown"} `
	unknownOrderMetricLine  = `sfp_orders_total{service="trade-api",outcome="unknown"} 0`
	ordersMetricTypeHeader  = "# TYPE sfp_orders_total counter"
)

func writeMetrics(w io.Writer, reg *metrics.Registry) {
	var buf bytes.Buffer
	reg.WritePrometheus(&buf)
	out := buf.String()
	if !strings.Contains(out, unknownOrderMetricKey) {
		if idx := strings.Index(out, ordersMetricTypeHeader+"\n"); idx >= 0 {
			insertAt := idx + len(ordersMetricTypeHeader) + 1
			out = out[:insertAt] + unknownOrderMetricLine + "\n" + out[insertAt:]
		} else {
			if len(out) > 0 && !strings.HasSuffix(out, "\n") {
				out += "\n"
			}
			out += ordersMetricTypeHeader + "\n" + unknownOrderMetricLine + "\n"
		}
	}
	_, _ = io.WriteString(w, out)
}

func main() {
	logx.SetupDefault("trade-api")
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	cacheClient := cache.New(cfg)
	if err := cacheClient.Ping(context.Background()); err != nil {
		log.Fatalf("redis: %v", err)
	}

	db, err := sql.Open("mysql", cfg.MySQLDSN())
	if err != nil {
		log.Fatalf("mysql open: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(10)
	db.SetConnMaxLifetime(30 * time.Minute) // P6: 统一连接生命周期，避免被 MySQL wait_timeout / 代理断开的陈旧连接
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetMaxIdleConns(5)
	if err := db.PingContext(context.Background()); err != nil {
		log.Fatalf("mysql ping: %v", err)
	}
	syncCtx, syncCancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := tradeexec.SyncHolidaysFromDB(syncCtx, db); err != nil {
		log.Printf("tradeexec: sync holidays from db warning: %v", err)
	}
	syncCancel()

	authn := auth.NewWithDB(cfg, cacheClient.Client(), db)
	mw := &middleware.Middleware{Auth: authn}

	tradeRepo := &repo.Repo{
		DB:            db,
		CredentialKey: cfg.CredentialKey,
		JWTSecret:     cfg.JWTSecret,
		AppEnv:        cfg.AppEnv,
	}
	platformRepo := &platform.Repo{DB: db}
	tradeSvc := &service.Trade{
		Repo:   tradeRepo,
		HaltDB: platformRepo,
		Redis:  cacheClient.Client(),
	}
	broker := tradeexec.NewSDKBrokerWithHalt(tradeSvc.BrokerHaltCheck)
	tradeSvc.Broker = broker
	defer tradeexec.CloseQuoteSessions()
	defer tradeexec.CloseTradeSessions()

	srv := &handlers.Server{
		Trade: tradeSvc,
		Quotes: &service.Quotes{
			Broker: tradeRepo,
			Influx: influx.New(cfg, db),
			Sdk:    broker,
		},
		Platform: &platform.Service{
			Repo:          platformRepo,
			Influx:        influx.New(cfg, db),
			Queue:         queue.NewEnqueuer(cacheClient.Client()),
			Broker:        broker,
			Redis:         cacheClient.Client(),
			CredentialKey: cfg.CredentialKey,
			JWTSecret:     cfg.JWTSecret,
			AppEnv:        cfg.AppEnv,
		},
		AutoScan: &autoscan.StrategyEvaluator{
			DB:       db,
			Klines:   klineread.NewSQL(db),
			Profiles: platformRepo,
		},
		AutoKeys: autoscan.Keys{
			CredentialKey: cfg.CredentialKey,
			JWTSecret:     cfg.JWTSecret,
			AppEnv:        cfg.AppEnv,
		},
	}

	wrap := func(perms []string, fn http.HandlerFunc) http.Handler {
		return mw.RequirePerms(perms...)(http.HandlerFunc(fn))
	}

	router := &handlers.TradeRouter{
		Fallback: http.HandlerFunc(handlers.NotImplementedFallback),
		Native: map[string]http.Handler{
			"GET /trade/account":                  wrap([]string{"trade:account:list"}, srv.Account),
			"GET /trade/positions":                wrap([]string{"trade:position:list"}, srv.Positions),
			"GET /trade/positions/exit-states":    wrap([]string{"trade:position:list"}, srv.PositionExitStates),
			"GET /trade/orders":                   wrap([]string{"trade:order:list"}, srv.Orders),
			"GET /trade/order/{id}":               wrap([]string{"trade:order:list"}, srv.OrderDetail),
			"POST /trade/order":                   wrap([]string{"trade:order:submit"}, srv.SubmitOrder),
			"POST /trade/order/{id}/cancel":       wrap([]string{"trade:order:cancel"}, srv.CancelOrder),
			"GET /trade/quote/realtime":           wrap([]string{"trade:position:list"}, srv.QuoteRealtime),
			"GET /trade/quote/depth":              wrap([]string{"trade:account:list"}, srv.QuoteDepth),
			"GET /trade/quote/trades":             wrap([]string{"trade:account:list"}, srv.QuoteTrades),
			"GET /trade/quote/kline":              wrap([]string{"trade:account:list"}, srv.QuoteKline),
			"GET /trade/quote/snapshot":           wrap([]string{"trade:account:list"}, srv.QuoteSnapshot),
			"GET /trade/halt":                     wrap([]string{"trade:order:submit", "trade:account:list", "trade:aitrade:list"}, srv.GetHalt),
			"PUT /trade/halt":                     wrap([]string{"trade:aitrade:run", "trade:risk:edit", "trade:halt:global"}, srv.PutHalt),
			"GET /trade/auto/status":              wrap([]string{"trade:aitrade:list", "quant:strategy:list", "quant:dailylist:list"}, srv.AutoStatus),
			"PUT /trade/auto/settings":            wrap([]string{"trade:aitrade:run"}, srv.AutoSettings),
			"POST /trade/auto/run":                wrap([]string{"trade:aitrade:run"}, srv.AutoRun),
			"GET /trade/notifications":            wrap([]string{"trade:notice:list"}, srv.Notifications),
			"POST /trade/notifications/read":      wrap([]string{"trade:notice:list"}, srv.NotificationsRead),
			"POST /trade/backtest/run":            wrap([]string{"trade:backtest:run"}, srv.BacktestRun),
			"POST /trade/backtest/portfolio":      wrap([]string{"trade:backtest:run"}, srv.PortfolioBacktestRun),
			"GET /trade/backtest/list":            wrap([]string{"trade:backtest:list"}, srv.BacktestList),
			"GET /trade/backtest/{id}":            wrap([]string{"trade:backtest:list"}, srv.BacktestDetail),
			"GET /trade/ai-trade-runs":            wrap([]string{"trade:aitrade:list"}, srv.AiTradeRuns),
			"GET /trade/auto/decisions":           wrap([]string{"trade:aitrade:list"}, srv.AutoDecisions),
			"GET /trade/execution/slippage":       wrap([]string{"trade:aitrade:list"}, srv.ExecutionSlippage),
			"GET /trade/coverage":                 wrap([]string{"market:kline:list"}, srv.Coverage),
			"GET /trade/strategy-profiles":        wrap([]string{"quant:strategy:list"}, srv.StrategyProfiles),
			"PUT /trade/strategy-profiles/{code}": wrap([]string{"quant:strategy:edit", "quant:strategy:run", "trade:aitrade:run"}, srv.SaveStrategyProfile),
			"PUT /trade/strategy-bind":            wrap([]string{"quant:strategy:edit", "quant:strategy:run", "trade:aitrade:run"}, srv.BindStrategy),
			"GET /trade/risk/tearsheet":           wrap([]string{"trade:risk:list", "trade:position:list"}, srv.RiskTearsheet),
			"GET /trade/risk/rules":               wrap([]string{"trade:risk:list"}, srv.RiskRules),
			"POST /trade/risk/rules":              wrap([]string{"trade:risk:edit"}, srv.RiskRules),
			"DELETE /trade/risk/rules/{id}":       wrap([]string{"trade:risk:edit"}, srv.DeleteRiskRule),
			"GET /trade/risk/events":              wrap([]string{"trade:risk:list"}, srv.RiskEvents),
			"POST /trade/risk/evaluate":           wrap([]string{"trade:risk:edit"}, srv.RiskEvaluate),
			"PUT /trade/risk/events/{id}/status":  wrap([]string{"trade:risk:edit"}, srv.UpdateRiskEventStatus),
			"GET /trade/notices":                  wrap([]string{"trade:notice:list"}, srv.Notices),
			"POST /trade/notices/read":            wrap([]string{"trade:notice:list"}, srv.NoticesRead),
			"POST /trade/ai/batch":                wrap([]string{"market:ai:analyze"}, srv.SubmitAiBatch),
			"GET /trade/ai/batches":               wrap([]string{"market:ai:analyze"}, srv.AiBatches),
			"GET /trade/ai/batches/{id}/items":    wrap([]string{"market:ai:analyze"}, srv.AiBatchItems),
			"GET /trade/feishu/config":            wrap([]string{"trade:feishu:query"}, srv.GetFeishuConfig),
			"PUT /trade/feishu/config":            wrap([]string{"trade:feishu:edit"}, srv.PutFeishuConfig),
			"POST /trade/feishu/test":             wrap([]string{"trade:feishu:test"}, srv.TestFeishu),
			"GET /trade/bark/config":              wrap([]string{"trade:feishu:query"}, srv.GetBarkConfig),
			"PUT /trade/bark/config":              wrap([]string{"trade:feishu:edit"}, srv.PutBarkConfig),
			"POST /trade/bark/test":               wrap([]string{"trade:feishu:test"}, srv.TestBark),
			"GET /trade/bark/logs":                wrap([]string{"trade:feishu:query"}, srv.GetBarkLogs),
		},
	}

	reg := metrics.New("trade-api")
	reg.AttachDB(db)
	tradeSvc.Metrics = reg

	mux := http.NewServeMux()
	mux.HandleFunc("/health", srv.Health)
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if !reg.Authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mCtx, mCancel := context.WithTimeout(r.Context(), time.Second)
		st := tradeSvc.ReadHalt(mCtx)
		mCancel()
		if st.Halted {
			reg.SetGauge("sfp_trade_halt", 1)
		} else {
			reg.SetGauge("sfp_trade_halt", 0)
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		writeMetrics(w, reg)
	})
	mux.Handle("/readyz", metrics.ReadyzHandler(
		"trade-api",
		metrics.Check{Name: "mysql", Fn: func(ctx context.Context) error { return db.PingContext(ctx) }},
		metrics.Check{Name: "redis", Fn: func(ctx context.Context) error { return cacheClient.Ping(ctx) }},
	))
	mux.Handle("/trade/", router)
	mux.Handle("/trade", router)

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           reg.Middleware(httpx.LimitRequestBody(httpx.DefaultMaxJSONBodyBytes, nil, mux)),
		ReadHeaderTimeout: 5 * time.Second,
		// FIX 2026-11-22 (R5a): 增加整体读超时与空闲超时。注意 net/http 的 ReadTimeout 从请求开始计时，
		// 超时后会取消仍在执行的 handler 的 ctx，因此取值需大于该服务最长的请求处理时间（SSE / 回测等）。
		ReadTimeout: 120 * time.Second,
		IdleTimeout: 120 * time.Second,
	}

	go func() {
		log.Printf("trade-api listening on %s (native-only)", cfg.ListenAddr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
	defer cancel()
	_ = server.Shutdown(ctx)
	_ = cacheClient.Close()
}
