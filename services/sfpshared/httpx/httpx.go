// Package httpx provides shared HTTP error sanitization and Redis/memory
// fixed-window rate limiting helpers shared across Go API gateways.
package httpx

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
)

// FixedWindowLuaScript atomically increments KEYS[1] and ensures PEXPIRE ARGV[1]
// milliseconds is set even after a previous crash left the key without a TTL.
const FixedWindowLuaScript = `
local n = redis.call("INCR", KEYS[1])
if n == 1 or redis.call("PTTL", KEYS[1]) < 0 then
	redis.call("PEXPIRE", KEYS[1], ARGV[1])
end
return n
`

// WindowCounter abstracts Redis or in-memory fixed-window counters.
type WindowCounter interface {
	IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error)
}

// PublicErrorMsg sanitizes internal errors for HTTP responses (S13a):
//   - Nil error returns "操作失败".
//   - Pure non-CJK errors (SQL/network/driver internals) are logged under scope
//     and replaced with "服务内部错误，请稍后重试".
//   - CJK messages with ": <internal>" keep only the CJK prefix before ": " and log full detail.
//   - Pure CJK business errors pass through verbatim.
func PublicErrorMsg(scope string, err error) string {
	if err == nil {
		return "操作失败"
	}
	msg := err.Error()
	hasCJK := false
	for _, r := range msg {
		if unicode.Is(unicode.Han, r) {
			hasCJK = true
			break
		}
	}
	if !hasCJK {
		slog.Warn("http handler internal error", "scope", scope, "err", err)
		return "服务内部错误，请稍后重试"
	}
	if i := strings.Index(msg, ": "); i > 0 {
		slog.Warn("http handler error detail", "scope", scope, "err", err)
		return msg[:i]
	}
	return msg
}

// FixedWindowKey builds a deterministic time-bucket key for rate limiting.
func FixedWindowKey(prefix string, identity interface{}, window time.Duration, now time.Time) string {
	sec := int64(window.Seconds())
	if sec <= 0 {
		sec = 60
	}
	return fmt.Sprintf("%s:%v:%d", prefix, identity, now.Unix()/sec)
}

// AllowFixedWindow checks whether the counter for key is within limit over window.
// When counter is nil or storage errors occur, it fails open (allowed=true) so a
// transient cache outage does not take down business APIs.
func AllowFixedWindow(ctx context.Context, counter WindowCounter, key string, limit int64, window time.Duration) (allowed bool, current int64, err error) {
	if counter == nil || limit <= 0 {
		return true, 0, nil
	}
	if window <= 0 {
		window = time.Minute
	}
	n, err := counter.IncrWithTTL(ctx, key, window)
	if err != nil {
		slog.Warn("rate limiter backend error", "key", key, "err", err)
		return true, 0, err
	}
	return n <= limit, n, nil
}

// MemoryWindowCounter is an in-process thread-safe WindowCounter for tests and standalone mode.
type MemoryWindowCounter struct {
	mu      sync.Mutex
	buckets map[string]memBucket
}

type memBucket struct {
	count     int64
	expiresAt time.Time
}

func NewMemoryWindowCounter() *MemoryWindowCounter {
	return &MemoryWindowCounter{buckets: map[string]memBucket{}}
}

func (m *MemoryWindowCounter) IncrWithTTL(_ context.Context, key string, ttl time.Duration) (int64, error) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.buckets[key]
	if !ok || (!b.expiresAt.IsZero() && now.After(b.expiresAt)) {
		b = memBucket{count: 0, expiresAt: now.Add(ttl)}
	}
	b.count++
	m.buckets[key] = b
	return b.count, nil
}
