package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/influx"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/newscollect"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/store"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/timeutil"
)

type Service struct {
	db     *sql.DB
	rdb    *redis.Client
	ownDB  bool
	cfg    mwcfg.Config
	llm    *llm.Client
	influx *influx.Reader
	rss    *newscollect.Client
}

func NewService(cfg mwcfg.Config) (*Service, error) {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&loc=UTC&timeout=5s&readTimeout=120s&writeTimeout=60s",
		cfg.MySQLUser, cfg.MySQLPassword, cfg.MySQLHost, cfg.MySQLPort, cfg.MySQLDatabase)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute) // P6: 统一连接生命周期，避免被 MySQL wait_timeout / 代理断开的陈旧连接
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Service{db: db, ownDB: true, cfg: cfg, llm: llm.NewClient()}, nil
}

// NewServiceWithDB creates a jobs Service sharing an existing *sql.DB pool.
func NewServiceWithDB(db *sql.DB, cfg mwcfg.Config) *Service {
	return &Service{db: db, ownDB: false, cfg: cfg, llm: llm.NewClient()}
}

// NewServiceWithDeps creates a jobs Service sharing existing *sql.DB and *redis.Client pools.
func NewServiceWithDeps(db *sql.DB, rdb *redis.Client, cfg mwcfg.Config) *Service {
	return &Service{db: db, rdb: rdb, ownDB: false, cfg: cfg, llm: llm.NewClient()}
}

func (s *Service) Close() error {
	if s == nil || s.db == nil || !s.ownDB {
		return nil
	}
	return s.db.Close()
}

func (s *Service) Handle(ctx context.Context, jobType string, payload map[string]interface{}) (map[string]interface{}, error) {
	switch jobType {
	case "feishu_push":
		return nil, jobspec.Permanent(fmt.Errorf("feishu_push handled by store service"))
	case "bark_push":
		return store.RunBarkPushWithOptions(ctx, s.db, s.rdb, store.BarkOptions{
			CredentialKey: s.cfg.CredentialKey,
			JWTSecret:     s.cfg.JWTSecret,
		})
	case "user_notice":
		return s.RunUserNotice(ctx, payload)
	case "sentiment_analyze":
		return s.RunSentimentAnalyze(ctx)
	case "sentiment_collect":
		return s.RunSentimentCollect(ctx, payload)
	case "daily_review":
		p := map[string]interface{}{"analyze": true}
		for k, v := range payload {
			p[k] = v
		}
		return s.RunSentimentCollect(ctx, p)
	case "req_send":
		return s.RunReqSend(ctx, payload, false)
	case "req_summarize":
		return s.RunReqSend(ctx, payload, true)
	case "watchlist_analyze":
		return s.RunWatchlistAnalyze(ctx, payload)
	case "learner_run":
		return s.RunLearner(ctx, payload)
	case "stock_pick_run":
		return s.RunStockPick(ctx, payload)
	case "market_review":
		return s.RunMarketReview(ctx, payload)
	case "ai_analyze":
		return s.RunAIAnalyze(ctx, payload)
	case "ai_batch":
		return s.RunAIBatch(ctx, payload)
	case "symbol_ai_digest":
		return s.RunAIDigestPlan(ctx, payload)
	case "research_reanalyze":
		return s.RunResearchReanalyze(ctx, payload)
	case "falsification_watch":
		return s.RunFalsificationWatch(ctx, payload)
	default:
		return nil, jobspec.Permanent(fmt.Errorf("unsupported llm job type: %s", jobType))
	}
}

func nowBeijing() time.Time {
	return timeutil.NowShanghai()
}

func formatBeijing(t time.Time) string {
	return timeutil.FormatShanghai(t)
}

func intFrom(v interface{}) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int:
		return int64(n)
	case int64:
		return n
	case string:
		var out int64
		fmt.Sscan(n, &out)
		return out
	default:
		return 0
	}
}

func stringFrom(v interface{}) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func boolFrom(v interface{}, fallback bool) bool {
	if v == nil {
		return fallback
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "1" || b == "true"
	case float64:
		return b != 0
	default:
		return fallback
	}
}
