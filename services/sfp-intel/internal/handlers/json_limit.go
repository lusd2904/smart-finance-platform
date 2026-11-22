package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	maxJSONBodyBytes int64 = 1 << 20 // 1 MiB
	llmRateLimitMax  int64 = 30      // 每用户每分钟最多发起 30 次 LLM 对话/研判请求
	llmRateWindow          = time.Minute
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
	key := fmt.Sprintf("sfp:intel:llm:rl:%d:%d", userID, time.Now().Unix()/int64(llmRateWindow.Seconds()))
	n, err := kv.IncrWithTTL(ctx, key, llmRateWindow)
	if err == nil && n > llmRateLimitMax {
		return fmt.Errorf("模型调用过于频繁，请稍后再试")
	}
	return nil
}
