package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/flow"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/handlers"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/jobqueue"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/cache"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/config"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/influx"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/middleware"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/logx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func main() {
	logx.SetupDefault("data-api")
	if os.Getenv("LISTEN_ADDR") == "" {
		_ = os.Setenv("LISTEN_ADDR", ":8081")
	}
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	cacheClient := cache.New(cfg)
	if err := cacheClient.Ping(context.Background()); err != nil {
		log.Fatalf("redis: %v", err)
	}

	db, err := store.New(cfg)
	if err != nil {
		log.Fatalf("mysql: %v", err)
	}

	influxClient := influx.New(cfg, db.SQL())
	authn := auth.NewWithDB(cfg, cacheClient.Client(), db.SQL())
	mw := &middleware.Middleware{Auth: authn}
	srv := &handlers.Server{
		Auth:   authn,
		Cache:  cacheClient,
		Influx: influxClient,
		DB:     db,
		Queue:  jobqueue.New(cacheClient.Client()),
		Flow:   flow.NewWithDB(cacheClient, db.SQL()),
	}
	srv.Broker = tradeexec.NewSDKBrokerWithHalt(srv.BrokerHaltCheck)

	reg := metrics.New("data-api")
	reg.AttachDB(db.SQL())

	mux := http.NewServeMux()
	mux.HandleFunc("/health", handlers.Health)
	mux.HandleFunc("/metrics", metricsHandler(reg))
	mux.Handle("/readyz", metrics.ReadyzHandler(
		"data-api",
		metrics.Check{Name: "mysql", Fn: func(ctx context.Context) error { return db.SQL().PingContext(ctx) }},
		metrics.Check{Name: "redis", Fn: cacheClient.Ping},
	))

	// Jobs
	mux.Handle("/market/jobs/", mw.RequirePerms(
		"market:ai:analyze", "market:watchlist:list", "market:review:analyze", "market:picks:run", "market:heat:collect",
	)(http.HandlerFunc(srv.GetJobTicket)))

	// Market read
	mux.Handle("/market/instrument/list", mw.RequirePerms("market:instrument:list")(http.HandlerFunc(srv.InstrumentList)))
	mux.Handle("/market/instrument/universe", mw.RequirePerms("market:instrument:list")(http.HandlerFunc(srv.InstrumentUniverse)))
	mux.Handle("/market/finance/briefings", mw.RequirePerms("market:finance:list")(http.HandlerFunc(srv.FinanceBriefings)))
	mux.Handle("/market/review/latest", mw.RequirePerms("market:review:list")(http.HandlerFunc(srv.ReviewLatest)))
	mux.Handle("/market/review/history", mw.RequirePerms("market:review:list")(http.HandlerFunc(srv.ReviewHistory)))
	mux.Handle("/market/picks/mood", mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")(http.HandlerFunc(srv.StockPickMood)))
	mux.Handle("/market/picks/dates", mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")(http.HandlerFunc(srv.StockPickDates)))
	mux.Handle("/market/picks/latest", mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")(http.HandlerFunc(srv.StockPickLatest)))
	// 2026-12-07 推荐后表现与排行（只读，价格取 market_price_history_daily）
	mux.Handle("/market/picks/performance", mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")(http.HandlerFunc(srv.StockPickPerformance)))
	mux.Handle("/market/picks/ranking", mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")(http.HandlerFunc(srv.StockPickRanking)))
	phase5ReadPerm := mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")
	mux.Handle("/market/signals/smart-money", phase5ReadPerm(http.HandlerFunc(srv.MarketSmartMoney)))
	mux.Handle("/market/signals/microstructure", phase5ReadPerm(http.HandlerFunc(srv.MarketMicrostructure)))
	mux.Handle("/market/signals/macro-calendar", phase5ReadPerm(http.HandlerFunc(srv.MarketMacroCalendar)))
	mux.Handle("/market/picks/falsification", phase5ReadPerm(http.HandlerFunc(srv.MarketPickFalsification)))
	mux.Handle("/market/research/filing-diff", phase5ReadPerm(http.HandlerFunc(srv.MarketFilingDiff)))
	mux.Handle("/market/picks/attribution", mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")(http.HandlerFunc(srv.PicksAttribution)))
	mux.Handle("/market/heat/sector-rotation", mw.RequirePerms("market:heat:list")(http.HandlerFunc(srv.SectorRotation)))
	// 2026-11-01 算法结果（只读预计算表）
	algoPerm := mw.RequirePerms("market:picks:list", "market:heat:list", "market:instrument:list")
	mux.Handle("/market/algo/backtest", algoPerm(http.HandlerFunc(srv.AlgoBacktest)))
	mux.Handle("/market/algo/symbol-sentiment", algoPerm(http.HandlerFunc(srv.AlgoSymbolSentiment)))
	mux.Handle("/market/algo/events", algoPerm(http.HandlerFunc(srv.AlgoEvents)))
	mux.Handle("/market/algo/event-clusters", algoPerm(http.HandlerFunc(srv.AlgoEventClusters)))
	mux.Handle("/market/algo/heat-anomaly", algoPerm(http.HandlerFunc(srv.AlgoHeatAnomaly)))
	mux.Handle("/market/algo/rating-changes", algoPerm(http.HandlerFunc(srv.AlgoRatingChanges)))
	mux.Handle("/market/algo/sentiment-corr", algoPerm(http.HandlerFunc(srv.AlgoSentimentCorr)))
	mux.Handle("/market/algo/learner/models", algoPerm(http.HandlerFunc(srv.AlgoLearnerModels)))
	mux.Handle("/market/algo/learner/runs", algoPerm(http.HandlerFunc(srv.AlgoLearnerRuns)))
	mux.Handle("/market/algo/ml-predictions", algoPerm(http.HandlerFunc(srv.AlgoMLPredictions)))
	mux.Handle("/market/algo/ml-eval", algoPerm(http.HandlerFunc(srv.AlgoMLEval)))
	mux.Handle("/market/algo/ml-eval/trend", algoPerm(http.HandlerFunc(srv.AlgoMLEvalTrend)))
	mux.Handle("/market/algo/governance", algoPerm(http.HandlerFunc(srv.AlgoGovernance)))
	mux.Handle("/market/algo/event-impact-stats", algoPerm(http.HandlerFunc(srv.AlgoEventImpactStats)))
	mux.Handle("/market/algo/ai-ab", algoPerm(http.HandlerFunc(srv.AlgoAIAB)))
	mux.Handle("/market/algo/debate-ab", algoPerm(http.HandlerFunc(srv.AlgoDebateAB)))
	mux.Handle("/market/algo/event-calibration", algoPerm(http.HandlerFunc(srv.AlgoEventCalibration)))
	mux.Handle("/market/algo/entity-graph", algoPerm(http.HandlerFunc(srv.AlgoEntityGraph)))
	mux.Handle("/market/algo/entity-graph/linkage", algoPerm(http.HandlerFunc(srv.AlgoEntityGraphLinkage)))
	mux.Handle("/market/algo/entity-graph/candidates", algoPerm(http.HandlerFunc(srv.AlgoEntityGraphCandidates)))
	mux.Handle("/market/algo/entity-graph/candidates/review", mw.RequirePerms("market:picks:run", "market:ai:analyze")(http.HandlerFunc(srv.AlgoReviewEntityGraphCandidate)))
	mux.Handle("/market/watchlist/overview", mw.RequirePerms("market:watchlist:list")(http.HandlerFunc(srv.WatchlistOverview)))
	mux.Handle("/market/watchlist/list", mw.RequirePerms("market:watchlist:list")(http.HandlerFunc(srv.WatchlistList)))
	mux.Handle("/market/watchlist", mw.RequirePerms("market:watchlist:add")(http.HandlerFunc(routeWatchlistRoot(srv))))
	mux.Handle("/market/watchlist/analyze", mw.RequirePerms("market:watchlist:analyze")(http.HandlerFunc(srv.WatchlistAnalyze)))
	mux.Handle("/market/watchlist/", mw.RequirePerms("market:watchlist:list", "market:watchlist:remove")(http.HandlerFunc(routeWatchlistSub(srv))))
	mux.Handle("/market/symbols/", mw.RequirePerms("market:symbol:overview", "market:ai:analyze", "market:kline:list", "market:symbol:content")(http.HandlerFunc(routeSymbols(srv))))
	mux.Handle("/market/flow/board", mw.RequirePerms("market:flow:list", "market:heat:list")(http.HandlerFunc(srv.FlowBoard)))
	mux.Handle("/market/tradingview/config", mw.RequirePerms("market:kline:list")(http.HandlerFunc(srv.TradingViewConfig)))
	mux.Handle("/market/tradingview/symbols", mw.RequirePerms("market:kline:list")(http.HandlerFunc(srv.TradingViewSymbols)))
	mux.Handle("/market/tradingview/history", mw.RequirePerms("market:kline:list")(http.HandlerFunc(srv.TradingViewHistory)))
	mux.Handle("/market/tradingview/time", mw.RequirePerms("market:kline:list")(http.HandlerFunc(srv.TradingViewTime)))

	// 美股研究（标普500 / 纳指100非标普分析）
	mux.Handle("/market/research/list", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchList)))
	mux.Handle("/market/research/sectors", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchSectors)))
	mux.Handle("/market/research/batches", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchBatches)))
	mux.Handle("/market/research/detail/", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchDetail)))
	mux.Handle("/market/research/financials/", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchFinancials)))
	mux.Handle("/market/research/earnings-calendar", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchEarningsCalendar)))
	mux.Handle("/market/research/versions/", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchVersions)))
	mux.Handle("/market/research/reanalysis-tasks", mw.RequirePerms("market:research:list")(http.HandlerFunc(srv.ResearchReanalysisTasks)))

	// Market job POST
	mux.Handle("/market/sync", mw.RequirePerms("market:sync")(http.HandlerFunc(srv.MarketSync)))
	// 市场热度快照（预计算，2026-10-29）
	mux.Handle("/market/heat/snapshot/list", mw.RequirePerms("market:heat:list")(http.HandlerFunc(srv.HeatSnapshotList)))
	mux.Handle("/market/heat/snapshot/meta", mw.RequirePerms("market:heat:list")(http.HandlerFunc(srv.HeatSnapshotMeta)))
	mux.Handle("/market/heat/snapshot/treemap", mw.RequirePerms("market:heat:list")(http.HandlerFunc(srv.HeatSnapshotTreemap)))
	mux.Handle("/market/heat/collect", mw.RequirePerms("market:heat:collect")(http.HandlerFunc(srv.HeatCollect)))
	mux.Handle("/market/picks/run", mw.RequirePerms("market:picks:run", "market:ai:analyze")(http.HandlerFunc(srv.StockPickRun)))
	mux.Handle("/market/picks/mood/refresh", mw.RequirePerms("market:picks:run", "market:ai:analyze")(http.HandlerFunc(srv.StockPickMoodRefresh)))
	mux.Handle("/market/ai/analyze", mw.RequirePerms("market:ai:analyze")(http.HandlerFunc(routeAIAnalyze(srv))))
	mux.Handle("/market/review/analyze", mw.RequirePerms("market:review:analyze")(http.HandlerFunc(srv.ReviewAnalyze)))

	// Native market/quant routes (Go; legacy-data profile is emergency rollback only)
	mux.Handle("/market/indicators", mw.RequirePerms("market:indicators:list")(http.HandlerFunc(srv.MarketIndicators)))
	mux.Handle("/market/ai/analyze/stream", mw.RequirePerms("market:ai:analyze")(http.HandlerFunc(srv.MarketAIAnalyzeStream)))

	// Quant read
	mux.Handle("/quant/factor/schema", mw.RequirePerms("quant:factor:list")(http.HandlerFunc(srv.FactorSchema)))
	mux.Handle("/quant/factor/snapshots/export", mw.RequirePerms("quant:factor:list")(http.HandlerFunc(srv.FactorSnapshotsExport)))
	mux.Handle("/quant/factor/snapshots", mw.RequirePerms("quant:factor:list")(http.HandlerFunc(srv.FactorSnapshots)))
	mux.Handle("/quant/factor/qc", mw.RequirePerms("quant:factor:list")(http.HandlerFunc(srv.FactorQC)))
	mux.Handle("/quant/factor/qc/history", mw.RequirePerms("quant:factor:list")(http.HandlerFunc(srv.FactorQCHistory)))
	mux.Handle("/quant/watchlist/list", mw.RequirePerms("quant:watchlist:list")(http.HandlerFunc(srv.QuantWatchlistList)))
	mux.Handle("/quant/watchlist", mw.RequirePerms("quant:watchlist:add")(http.HandlerFunc(routeQuantWatchlistRoot(srv))))
	mux.Handle("/quant/watchlist/", mw.RequirePerms("quant:watchlist:remove")(http.HandlerFunc(routeQuantWatchlistDelete(srv))))
	mux.Handle("/quant/strategy/history", mw.RequirePerms("quant:strategy:history")(http.HandlerFunc(srv.StrategyHistory)))
	mux.Handle("/quant/scan-runs/", mw.RequirePerms("quant:scan:query")(http.HandlerFunc(srv.ScanRunDetail)))
	mux.Handle("/quant/scan-runs", mw.RequirePerms("quant:scan:list")(http.HandlerFunc(srv.ScanRuns)))
	mux.Handle("/quant/symbols/", mw.RequirePerms("quant:scan:query")(http.HandlerFunc(routeQuantSymbols(srv))))
	mux.Handle("/quant/daily-list", mw.RequirePerms("quant:dailylist:list")(http.HandlerFunc(srv.DailyList)))
	mux.Handle("/quant/readmodel/overview", mw.RequirePerms("quant:factor:list")(http.HandlerFunc(srv.ReadmodelOverview)))

	// Quant job POST
	mux.Handle("/quant/scan/daily", mw.RequirePerms("quant:strategy:run")(http.HandlerFunc(srv.QuantScanDaily)))
	mux.Handle("/quant/factor/qc/run", mw.RequirePerms("quant:factor:compute")(http.HandlerFunc(srv.QuantFactorQCRun)))
	mux.Handle("/quant/strategy/run", mw.RequirePerms("quant:strategy:run")(http.HandlerFunc(srv.QuantStrategyRun)))
	mux.Handle("/quant/daily-list/scan", mw.RequirePerms("quant:dailylist:scan")(http.HandlerFunc(srv.QuantDailyListScan)))

	// Native quant routes (Longbridge via openapi-go; factor via Go math)
	mux.Handle("/quant/factor/compute", mw.RequirePerms("quant:factor:compute")(http.HandlerFunc(srv.FactorCompute)))
	mux.Handle("/quant/scan/indicators", mw.RequirePerms("quant:factor:compute")(http.HandlerFunc(srv.ScanIndicators)))
	mux.Handle("/quant/scan/positions", mw.RequirePerms("quant:strategy:run")(http.HandlerFunc(srv.ScanPositions)))
	mux.Handle("/quant/longbridge/config", mw.RequirePerms("quant:longbridge:config")(http.HandlerFunc(routeLongbridgeConfig(srv))))
	mux.Handle("/quant/longbridge/test", mw.RequirePerms("quant:longbridge:test")(http.HandlerFunc(srv.LongbridgeTest)))
	mux.Handle("/quant/daily-list/open", mw.RequirePerms("quant:dailylist:open")(http.HandlerFunc(srv.DailyListOpen)))
	mux.Handle("/quant/daily-list/auto", mw.RequirePerms("quant:dailylist:auto")(http.HandlerFunc(srv.DailyListAuto)))

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           reg.Middleware(httpx.LimitRequestBody(httpx.DefaultMaxJSONBodyBytes, nil, mux)),
		ReadHeaderTimeout: 5 * time.Second,
		// FIX 2026-11-22 (R5a): 增加整体读超时与空闲超时。注意 net/http 的 ReadTimeout 从请求开始计时，
		// 超时后会取消仍在执行的 handler 的 ctx，因此取值需大于该服务最长的请求处理时间（SSE / 回测等）。
		ReadTimeout: 300 * time.Second,
		IdleTimeout: 120 * time.Second,
	}

	go func() {
		log.Printf("data-api listening on %s", cfg.ListenAddr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	_ = server.Shutdown(ctx)
	tradeexec.CloseQuoteSessions()
	tradeexec.CloseTradeSessions()
	influxClient.Close()
	_ = db.Close()
	_ = cacheClient.Close()
}

const shutdownTimeout = 25 * time.Second

func metricsHandler(reg *metrics.Registry) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !reg.Authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		reg.Handler()(w, r)
	}
}

func routeWatchlistRoot(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			srv.WatchlistAdd(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func requireSubPerms(w http.ResponseWriter, r *http.Request, perms ...string) bool {
	user := auth.UserFrom(r.Context())
	if user == nil {
		response.Unauthorized(w, "认证失败，无法访问系统资源")
		return false
	}
	if !user.HasPerm(perms...) {
		response.Forbidden(w, "该用户无此接口权限")
		return false
	}
	return true
}

func routeWatchlistSub(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method == http.MethodDelete && strings.HasPrefix(path, "/market/watchlist/") {
			if !requireSubPerms(w, r, "market:watchlist:remove") {
				return
			}
			srv.WatchlistDelete(w, r)
			return
		}
		if r.Method == http.MethodGet {
			switch {
			case strings.HasSuffix(path, "/analysis"):
				if !requireSubPerms(w, r, "market:watchlist:list") {
					return
				}
				srv.WatchlistAnalysis(w, r)
				return
			case strings.HasSuffix(path, "/backtest"):
				if !requireSubPerms(w, r, "market:watchlist:list") {
					return
				}
				srv.WatchlistBacktest(w, r)
				return
			case strings.HasSuffix(path, "/correlation"):
				if !requireSubPerms(w, r, "market:watchlist:list") {
					return
				}
				srv.WatchlistCorrelation(w, r)
				return
			}
		}
		http.NotFound(w, r)
	}
}

func routeSymbols(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method == http.MethodGet && strings.HasSuffix(path, "/overview") {
			if !requireSubPerms(w, r, "market:symbol:overview", "market:kline:list") {
				return
			}
			srv.SymbolOverview(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(path, "/ai/latest") {
			if !requireSubPerms(w, r, "market:ai:analyze", "market:symbol:overview", "market:kline:list") {
				return
			}
			srv.SymbolAILatest(w, r)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(path, "/ai-analyze") {
			if !requireSubPerms(w, r, "market:ai:analyze") {
				return
			}
			srv.SymbolAIAnalyze(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(path, "/content") {
			if !requireSubPerms(w, r, "market:symbol:content", "market:symbol:overview", "market:kline:list") {
				return
			}
			srv.SymbolContent(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func routeAIAnalyze(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			srv.MarketAIAnalyze(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func routeQuantWatchlistRoot(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			srv.QuantWatchlistAdd(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func routeQuantWatchlistDelete(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			srv.QuantWatchlistDelete(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func routeQuantSymbols(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/latest") {
			srv.SymbolLatestScan(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func routeLongbridgeConfig(srv *handlers.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			srv.LongbridgeConfigGet(w, r)
		case http.MethodPut:
			srv.LongbridgeConfigPut(w, r)
		default:
			http.NotFound(w, r)
		}
	}
}
