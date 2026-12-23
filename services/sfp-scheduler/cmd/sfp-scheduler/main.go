package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/scheduler"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
)

type metricsProvider interface {
	QueueDepth(ctx context.Context) int64
	JobCount() int
	MisfireSkipped() int64
	IsLeader() bool
}

func newMetricsHandler(reg *metrics.Registry, eng metricsProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !reg.Authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		probeCtx, probeCancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer probeCancel()
		reg.SetGauge("sfp_scheduler_queue_depth", float64(eng.QueueDepth(probeCtx)))
		reg.SetGauge("sfp_scheduler_jobs_loaded", float64(eng.JobCount()))
		leaderVal := 0.0
		if eng.IsLeader() {
			leaderVal = 1.0
		}
		reg.SetGauge("sfp_scheduler_leader", leaderVal)

		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		reg.WritePrometheus(w)
		fmt.Fprintln(w, "# HELP sfp_scheduler_misfire_total Total scheduled jobs skipped due to misfire grace expiry.")
		fmt.Fprintln(w, "# TYPE sfp_scheduler_misfire_total counter")
		fmt.Fprintf(w, "sfp_scheduler_misfire_total{service=%q} %d\n", "sfp-scheduler", eng.MisfireSkipped())
	}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := config.Load()

	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		logger.Error("invalid timezone", "tz", cfg.Timezone, "err", err)
		os.Exit(1)
	}

	st, err := store.Open(store.DSN(cfg.MySQLHost, cfg.MySQLPort, cfg.MySQLUser, cfg.MySQLPassword, cfg.MySQLDatabase))
	if err != nil {
		logger.Error("mysql init failed", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	rdb := redis.NewClient(&redis.Options{
		Addr:     fmt.Sprintf("%s:%d", cfg.RedisHost, cfg.RedisPort),
		Password: cfg.RedisPassword,
		DB:       cfg.RedisDB,
	})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		logger.Error("redis ping failed", "err", err)
		os.Exit(1)
	}
	defer rdb.Close()

	host, _ := os.Hostname()
	workerID := scheduler.BuildWorkerID(host, os.Getpid())
	engine := scheduler.New(cfg, st, rdb, loc, logger, workerID)
	if err := engine.EnsureLeaderTable(context.Background()); err != nil {
		logger.Error("ensure sfp_cluster_leader failed", "err", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	reg := metrics.New("sfp-scheduler")
	reg.AttachDB(st.DB())

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		probeCtx, probeCancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer probeCancel()
		depth := engine.QueueDepth(probeCtx)
		resp := map[string]any{
			"status":           "up",
			"role":             "scheduler",
			"jobGroup":         "none",
			"leader":           engine.IsLeader(),
			"schedulerRunning": engine.Running(),
			"queueDepth":       depth,
			"engine":           "sfp-scheduler",
			"timezone":         loc.String(),
			"jobsLoaded":       engine.JobCount(),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/metrics", newMetricsHandler(reg, engine))
	mux.Handle("/readyz", metrics.ReadyzHandler(
		"sfp-scheduler",
		metrics.Check{Name: "mysql", Fn: func(c context.Context) error { return st.Ping(c) }},
		metrics.Check{Name: "redis", Fn: func(c context.Context) error { return rdb.Ping(c).Err() }},
	))

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.ListenPort),
		Handler:           reg.Middleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
		// FIX 2026-11-22 (R5a): 增加整体读超时与空闲超时。注意 net/http 的 ReadTimeout 从请求开始计时，
		// 超时后会取消仍在执行的 handler 的 ctx，因此取值需大于该服务最长的请求处理时间（SSE / 回测等）。
		ReadTimeout: 30 * time.Second,
		IdleTimeout: 120 * time.Second,
	}
	go func() {
		logger.Info("health server listening", "port", cfg.ListenPort, "tz", loc.String(), "redisDB", cfg.RedisDB)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("health server failed", "err", err)
			cancel()
		}
	}()

	// D4-06 / ARCH-03: Wait for engine.Run(ctx) to finish release() before closing DB/Redis and exiting.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := engine.Run(ctx); err != nil && ctx.Err() == nil {
			logger.Error("scheduler stopped", "err", err)
			cancel()
		}
	}()

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = server.Shutdown(shutdownCtx)
	wg.Wait()
	logger.Info("sfp-scheduler stopped")
}
