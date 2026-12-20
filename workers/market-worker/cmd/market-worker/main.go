package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/handler"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/influx"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/kline"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/queue"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := config.Load()

	writer, err := influx.NewWriter(cfg)
	if err != nil {
		logger.Error("influx init failed", "err", err)
		os.Exit(1)
	}
	defer writer.Close()

	reader := (*influx.Reader)(nil)
	klineClient := kline.NewClient(cfg.SourceInterval)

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

	syncStore, err := store.NewService(cfg, writer, reader, klineClient, rdb)
	if err != nil {
		logger.Error("mysql init failed", "err", err)
		os.Exit(1)
	}
	defer syncStore.Close()

	h := handler.New(syncStore)
	consumer := queue.NewConsumer(
		rdb,
		h.Handle,
		cfg.VisibilityTimeout,
		cfg.MaxRetries,
		cfg.ConsumerPollInterval,
		cfg.ReclaimInterval,
		logger,
	)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	reg := metrics.New("market-worker")
	reg.AttachDB(syncStore.DB())

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		qCtx, qCancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer qCancel()
		depth := consumer.QueueDepth(qCtx)
		resp := map[string]interface{}{
			"status":     "up",
			"role":       "market-worker",
			"queueDepth": depth,
			"redisQueue": jobspec.QueueKey(jobspec.QueueMarket),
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
		reg.SetGauge("sfp_market_queue_depth", float64(consumer.QueueDepth(qCtx)))
		reg.SetGauge("sfp_job_dead_letters", float64(consumer.DeadLetterDepth(qCtx)))
		qCancel()
		reg.Handler()(w, r)
	})
	mux.HandleFunc("/readyz", metrics.ReadyzHandler("market-worker",
		metrics.Check{Name: "mysql", Fn: syncStore.DB().PingContext},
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
		logger.Info("health server listening", "port", cfg.WorkerPort)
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
	logger.Info("shutdown signal received, draining active market jobs")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http server shutdown error", "err", err)
	}
	wg.Wait()
	logger.Info("market worker stopped cleanly")
}
