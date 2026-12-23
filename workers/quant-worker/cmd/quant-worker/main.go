package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "time/tzdata" // ensure Asia/Shanghai / America/New_York work without OS zoneinfo

	"github.com/redis/go-redis/v9"

	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	mwcfg "github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/handler"
	jobspkg "github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/queue"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/store"
)

// newHaltChecker 在 SDKBroker.SubmitOrder 内部做最后一道停机校验。
// ARCH-01: 接入 sfpshared/halt.ReadFailClosedWithDB，Redis 作为加速缓存，miss 时回查 MySQL trade_halt_state 真源。
func newHaltChecker(rdb *redis.Client, db *sql.DB) func(ctx context.Context) (tradeexec.HaltState, error) {
	dbRead := jobspkg.NewDBHaltReader(db)
	return func(ctx context.Context) (tradeexec.HaltState, error) {
		var readFn sharedhalt.ReadFunc
		if rdb != nil {
			readFn = func(c context.Context, key string) (string, error) {
				return rdb.Get(c, key).Result()
			}
		}
		var ids []int64
		if uid := tradeexec.HaltUserIDFromContext(ctx); uid > 0 {
			ids = []int64{uid}
		}
		st, err := sharedhalt.ReadFailClosedWithDB(ctx, readFn, func(e error) bool {
			return errors.Is(e, redis.Nil)
		}, dbRead, ids...)
		return tradeexec.HaltState{Halted: st.Halted, Reason: st.Reason, By: st.By, At: st.At}, err
	}
}

// renderMetricsWithZeroUnknown 预初始化 sfp_orders_total{outcome="unknown"} 为 0（ARCH-03），
// 避免首次 unknown 下单前 Prometheus 序列不存在导致 increase() 漏报首次告警。
func renderMetricsWithZeroUnknown(reg *metrics.Registry, service string) string {
	var buf bytes.Buffer
	reg.WritePrometheus(&buf)
	out := buf.String()
	seriesPrefix := fmt.Sprintf(`sfp_orders_total{service=%q,outcome="unknown"}`, service)
	if strings.Contains(out, seriesPrefix) {
		return out
	}
	zeroLine := seriesPrefix + " 0\n"
	typeHeader := "# TYPE sfp_orders_total counter\n"
	if idx := strings.Index(out, typeHeader); idx >= 0 {
		insertAt := idx + len(typeHeader)
		return out[:insertAt] + zeroLine + out[insertAt:]
	}
	return out + typeHeader + zeroLine
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := mwcfg.Load()
	if cfg.WorkerPort == 9098 {
		cfg.WorkerPort = 9097
	}

	rdb := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.RedisHost, cfg.RedisPort),
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})
	initCtx, initCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := rdb.Ping(initCtx).Err(); err != nil {
		initCancel()
		_ = rdb.Close()
		logger.Error("redis ping failed", "err", err)
		os.Exit(1)
	}
	initCancel()
	defer rdb.Close()

	svc, err := store.NewService(cfg, rdb)
	if err != nil {
		logger.Error("mysql init failed", "err", err)
		os.Exit(1)
	}
	defer svc.Close()

	syncCtx, syncCancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := tradeexec.SyncHolidaysFromDB(syncCtx, svc.DB()); err != nil {
		logger.Warn("sync market holidays from db failed", "err", err)
	}
	syncCancel()

	broker := tradeexec.NewSDKBrokerWithHalt(newHaltChecker(rdb, svc.DB()))
	strategy := &jobspkg.LocalFactorStrategy{
		DB:     svc.DB(),
		Reader: svc.Reader(),
	}
	h := handler.New(
		svc,
		&jobspkg.Repo{DB: svc.DB()},
		broker,
		strategy,
		rdb,
		svc.Reader(),
		cfg,
	)
	consumer := queue.NewConsumer(rdb, h.Handle, cfg.VisibilityTimeout, cfg.MaxRetries, cfg.ConsumerPollInterval, cfg.ReclaimInterval, logger)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	reg := metrics.New("quant-worker")
	reg.AttachDB(svc.DB())
	h.Metrics = reg

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		qCtx, qCancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer qCancel()
		resp := map[string]interface{}{
			"status":        "up",
			"role":          "quant-worker",
			"queueDepth":    consumer.QueueDepth(qCtx),
			"nativeJobs":    handler.NativeJobTypes(),
			"deferredToP1":  handler.DeferredJobTypes(),
			"redisQueue":    jobspec.QueueKey(jobspec.QueueQuant),
			"redisDatabase": cfg.RedisDB,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if !reg.Authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		qCtx, qCancel := context.WithTimeout(r.Context(), 2*time.Second)
		reg.SetGauge("sfp_quant_queue_depth", float64(consumer.QueueDepth(qCtx)))
		reg.SetGauge("sfp_job_dead_letters", float64(consumer.DeadLetterDepth(qCtx)))
		qCancel()
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(renderMetricsWithZeroUnknown(reg, "quant-worker")))
	})
	mux.HandleFunc("/readyz", metrics.ReadyzHandler("quant-worker",
		metrics.Check{Name: "mysql", Fn: svc.DB().PingContext},
		metrics.Check{Name: "redis", Fn: func(c context.Context) error { return rdb.Ping(c).Err() }},
	))

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.WorkerPort),
		Handler:           reg.Middleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
		// FIX 2026-11-22 (R5a): 增加整体读超时与空闲超时。注意 net/http 的 ReadTimeout 从请求开始计时，
		// 超时后会取消仍在执行的 handler 的 ctx，因此取值需大于该服务最长的请求处理时间（SSE / 回测等）。
		ReadTimeout: 30 * time.Second,
		IdleTimeout: 120 * time.Second,
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		logger.Info("quant worker listening", "port", cfg.WorkerPort)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("health server failed", "err", err)
			cancel()
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := consumer.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("consumer stopped", "err", err)
			cancel()
		}
	}()

	<-ctx.Done()
	logger.Info("shutdown signal received, draining active jobs")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http server shutdown error", "err", err)
	}
	wg.Wait()
	tradeexec.CloseQuoteSessions()
	tradeexec.CloseTradeSessions()
	logger.Info("quant-worker exited cleanly")
}
