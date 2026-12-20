package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

const (
	maxJSONBodyBytes           int64 = 1 << 20 // 1 MiB
	llmRateLimitMax            int64 = 30      // 每用户每分钟最多发起 30 次 LLM 对话/研判请求
	llmRateWindow                    = time.Minute
	queueRateLimitMax          int64 = 20 // 每用户每分钟最多提交 20 次队列任务
	defaultDailyLLMTokenBudget int64 = 500000
	dailyLLMTokenTTL                 = 25 * time.Hour
)

var reSafeSymbol = regexp.MustCompile(`^[A-Za-z0-9._-]{1,20}$`)

func decodeJSONBody(r *http.Request, dst interface{}) error {
	if r == nil || r.Body == nil {
		return fmt.Errorf("empty body")
	}
	return json.NewDecoder(io.LimitReader(r.Body, maxJSONBodyBytes)).Decode(dst)
}

func validateChatSymbolMarket(symbol, market string) (string, string, error) {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if sym == "" {
		sym = "NVDA.US"
	}
	if !reSafeSymbol.MatchString(sym) {
		return "", "", fmt.Errorf("标的代码格式无效")
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	switch mkt {
	case "US", "HK", "CN", "SH", "SZ":
		return sym, mkt, nil
	default:
		return "", "", fmt.Errorf("市场代码无效")
	}
}

func sanitizeHistoryRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "assistant":
		return "assistant"
	default:
		return "user"
	}
}

func checkUserLLMRateLimit(ctx context.Context, kv openKV, userID int64) error {
	if kv == nil || userID <= 0 {
		return nil
	}
	key := httpx.FixedWindowKey("sfp:intel:llm:rl", userID, llmRateWindow, time.Now())
	allowed, _, _ := httpx.AllowFixedWindow(ctx, kv, key, llmRateLimitMax, llmRateWindow)
	if !allowed {
		return fmt.Errorf("模型调用过于频繁，请稍后再试")
	}
	return nil
}

type incrByTTLKV interface {
	IncrByWithTTL(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}

func dailyLLMTokenBudget() int64 {
	raw := strings.TrimSpace(os.Getenv("LLM_DAILY_TOKEN_BUDGET"))
	if strings.EqualFold(raw, "unlimited") {
		return 0
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		return n
	}
	return defaultDailyLLMTokenBudget
}

func dailyLLMTokenKey(userID int64, now time.Time) string {
	return fmt.Sprintf("sfp:intel:llm:tok:%d:%s", userID, now.UTC().Format("2006-01-02"))
}

func checkUserLLMDailyTokenBudget(ctx context.Context, kv openKV, userID int64) error {
	if kv == nil || userID <= 0 {
		return nil
	}
	budget := dailyLLMTokenBudget()
	if budget <= 0 {
		return nil
	}
	used, err := kv.GetInt64(ctx, dailyLLMTokenKey(userID, time.Now()))
	if err != nil {
		if !errors.Is(err, redis.Nil) && !strings.Contains(strings.ToLower(err.Error()), "not found") {
			return fmt.Errorf("AI 额度校验暂不可用，请稍后重试")
		}
		used = 0
	}
	if used >= budget {
		return fmt.Errorf("今日 AI Token 额度已达上限，请明日再试")
	}
	return nil
}

func recordUserLLMTokens(ctx context.Context, kv openKV, userID, delta int64) {
	if kv == nil || userID <= 0 || delta <= 0 {
		return
	}
	key := dailyLLMTokenKey(userID, time.Now())
	if ikv, ok := kv.(incrByTTLKV); ok {
		_, _ = ikv.IncrByWithTTL(ctx, key, delta, dailyLLMTokenTTL)
		return
	}
	used, _ := kv.GetInt64(ctx, key)
	_ = kv.Set(ctx, key, strconv.FormatInt(used+delta, 10), dailyLLMTokenTTL)
}

func estimateLLMTokens(texts ...string) int64 {
	totalRunes := 0
	for _, s := range texts {
		totalRunes += utf8.RuneCountInString(s)
	}
	est := int64(math.Ceil(float64(totalRunes) * 0.7))
	if est < 16 {
		return 16
	}
	return est
}

func metricsTotalTokens(metrics map[string]interface{}, fallbackTexts ...string) int64 {
	if metrics != nil {
		switch v := metrics["totalTokens"].(type) {
		case int:
			if v > 0 {
				return int64(v)
			}
		case int64:
			if v > 0 {
				return v
			}
		case float64:
			if v > 0 {
				return int64(v)
			}
		}
	}
	return estimateLLMTokens(fallbackTexts...)
}

func checkQueueSubmitRateLimit(ctx context.Context, kv openKV, action string, userID int64, clientIP string) error {
	if kv == nil {
		return nil
	}
	subject := clientIP
	if userID > 0 {
		subject = fmt.Sprintf("u:%d", userID)
	}
	if subject == "" {
		subject = "anon"
	}
	key := httpx.FixedWindowKey("sfp:intel:queue:rl:"+action, subject, llmRateWindow, time.Now())
	allowed, _, _ := httpx.AllowFixedWindow(ctx, kv, key, queueRateLimitMax, llmRateWindow)
	if !allowed {
		return fmt.Errorf("提交队列任务过于频繁，请稍后再试")
	}
	return nil
}
