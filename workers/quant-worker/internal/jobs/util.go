package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const (
	stopLossCooldownTTL = 4 * time.Hour
	userTradeLockTTL    = 60 * time.Second
)

type EncKeys struct {
	CredentialKey string
	JWTSecret     string
	AppEnv        string
}

type kvStore interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	SetNX(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.BoolCmd
	Set(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd
	Exists(ctx context.Context, keys ...string) *redis.IntCmd
	Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd
}

func wrapRedis(rdb *redis.Client) kvStore {
	if rdb == nil {
		return nil
	}
	return rdb
}

func userTradeLockKey(userID int) string {
	return fmt.Sprintf("sfp:trade:lock:user:%d", userID)
}

func stopLossCooldownKey(userID int, symbol, market string) string {
	lb := tradeexec.ToLongbridgeSymbol(symbol, market)
	if lb == "" {
		lb = strings.ToUpper(strings.TrimSpace(symbol))
	}
	return fmt.Sprintf("sfp:trade:stoploss:cool:%d:%s", userID, lb)
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func jsonBytes(v interface{}) ([]byte, error) {
	return json.Marshal(v)
}

// readHaltFailClosed checks sfp:trade:halt (and, when userIDs are given, the per-user
// sfp:trade:halt:user:<id> keys written by trade-api PUT /trade/halt scope=user) with
// Fail-Closed semantics: missing Redis client or Redis errors are treated as halted.
// FIX 2026-11-22 (T1): 之前只检查全局键，用户级"紧急停机"对自动交易无效。
func readHaltFailClosed(ctx context.Context, kv kvStore, userIDs ...int) (tradeexec.HaltState, error) {
	if kv == nil {
		return tradeexec.HaltState{Halted: true, Reason: "停机状态校验服务未就绪(Fail-Closed)"}, errors.New("redis client is nil")
	}
	ids := make([]int64, 0, len(userIDs))
	for _, uid := range userIDs {
		if uid > 0 {
			ids = append(ids, int64(uid))
		}
	}
	st, err := sharedhalt.ReadFailClosed(ctx, func(c context.Context, k string) (string, error) {
		return kv.Get(c, k).Result()
	}, func(err error) bool {
		return errors.Is(err, redis.Nil)
	}, ids...)
	return tradeexec.HaltState{Halted: st.Halted, Reason: st.Reason, By: st.By, At: st.At}, err
}

func readHalt(ctx context.Context, rdb *redis.Client) tradeexec.HaltState {
	st, _ := readHaltFailClosed(ctx, wrapRedis(rdb))
	return st
}

func payloadInt(payload map[string]interface{}, key string) int {
	if payload == nil {
		return 0
	}
	switch v := payload[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		var n int
		_, _ = parseInt(v, &n)
		return n
	default:
		return 0
	}
}

func payloadString(payload map[string]interface{}, key string) string {
	if payload == nil || payload[key] == nil {
		return ""
	}
	if s, ok := payload[key].(string); ok {
		return s
	}
	return ""
}

func parseInt(s string, n *int) (int, error) {
	var v int
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		v = v*10 + int(r-'0')
	}
	*n = v
	return v, nil
}

func uniqueInts(sets ...[]int) []int {
	seen := map[int]struct{}{}
	var out []int
	for _, set := range sets {
		for _, id := range set {
			if id <= 0 {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}
