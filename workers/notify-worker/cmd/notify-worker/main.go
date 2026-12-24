package main

import (
	"context"
	"database/sql"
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

	_ "time/tzdata" // ensure Asia/Shanghai works without OS zoneinfo

	_ "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/handler"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/queue"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg := mwcfg.Load()
	if cfg.WorkerPort <= 0 {
		cfg.WorkerPort = 9096
	}

	dsn := fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&loc=UTC&timeout=5s&readTimeout=120s&writeTimeout=60s",
		cfg.MySQLUser, cfg.MySQLPassword, cfg.MySQLHost, cfg.MySQLPort, cfg.MySQLDatabase)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		logger.Error("mysql open failed", "err", err)
		os.Exit(1)
	}
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(6)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(3 * time.Minute)
	initCtx, initCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := db.PingContext(initCtx); err != nil {
		initCancel()
		_ = db.Close()
		logger.Error("mysql ping failed", "err", err)
		os.Exit(1)
	}
	defer db.Close()

	rdb := redis.NewClient(&redis.Options{
		Addr: fmt.Sprintf("%s:%d", cfg.RedisHost, cfg.RedisPort), Password: cfg.RedisPassword, DB: cfg.RedisDB,
	})
	if err := rdb.Ping(initCtx).Err(); err != nil {
		initCancel()
		_ = rdb.Close()
		logger.Error("redis ping failed", "err", err)
		os.Exit(1)
	}
	initCancel()
	defer rdb.Close()

	// Share a single *sql.DB connection pool between store and jobs services.
	store.SetCredentialKeys(cfg.CredentialKey, cfg.JWTSecret)
	svc := store.NewServiceWithDB(db)
	jobsSvc := jobs.NewServiceWithDeps(db, rdb, cfg)

	h := handler.New(svc, jobsSvc)
	consumer := queue.NewConsumer(rdb, h.Handle, cfg.VisibilityTimeout, cfg.MaxRetries, cfg.ConsumerPollInterval, cfg.ReclaimInterval, logger)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	reg := metrics.New("notify-worker")
	reg.AttachDB(db)

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status": "up", "role": "notify-worker", "nativeJobs": handler.NativeJobTypes(),
		})
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if !reg.Authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		qCtx, qCancel := context.WithTimeout(r.Context(), 2*time.Second)
		reg.SetGauge("sfp_notify_queue_depth", float64(consumer.QueueDepth(qCtx)))
		reg.SetGauge("sfp_job_dead_letters", float64(consumer.DeadLetterDepth(qCtx)))
		qCancel()
		reg.Handler()(w, r)
	})
	mux.HandleFunc("/readyz", metrics.ReadyzHandler("notify-worker",
		metrics.Check{Name: "mysql", Fn: db.PingContext},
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
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server stopped unexpectedly", "err", err)
			cancel()
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := consumer.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("queue consumer stopped unexpectedly", "err", err)
			cancel()
		}
	}()

	// 2026-10-30 详情页 AI 研判预计算 lane（DB 任务表驱动，并发 SFP_AI_DIGEST_CONCURRENCY，默认 3）
	wg.Add(1)
	go func() {
		defer wg.Done()
		jobsSvc.StartDigestLane(ctx, logger)
	}()

	// 2026-10-30 舆情补分析 lane（进程内，并发 SFP_SENTIMENT_BACKFILL_CONCURRENCY，默认 2）
	wg.Add(1)
	go func() {
		defer wg.Done()
		jobsSvc.StartSentimentBackfillLane(ctx, logger)
	}()

	<-ctx.Done()
	logger.Info("shutdown signal received, draining active jobs")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http server shutdown error", "err", err)
	}
	wg.Wait()
	logger.Info("notify-worker exited cleanly")
}
