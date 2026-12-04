// Package httpx provides shared HTTP error sanitization and Redis/memory
// fixed-window rate limiting helpers shared across Go API gateways.
package httpx

import (
	"context"
	"errors"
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

// PublicError marks an explicit user-facing message that PublicErrorMsg returns verbatim.
type PublicError struct {
	Msg string
}

func (e *PublicError) Error() string {
	return e.Msg
}

// NewPublicError wraps msg as a safe user-facing error.
func NewPublicError(msg string) error {
	return &PublicError{Msg: msg}
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// PublicErrorMsg sanitizes internal errors for HTTP responses (S13a):
//   - Nil error returns "操作失败".
//   - Explicit *PublicError messages pass through verbatim.
//   - Errors without CJK in their prefix (before ": ") or starting with driver
//     signatures are logged under scope and replaced with "服务内部错误，请稍后重试".
//   - CJK messages with ": <internal>" keep only the CJK prefix before ": " and log full detail.
//   - Pure CJK business errors pass through verbatim.
func PublicErrorMsg(scope string, err error) string {
	if err == nil {
		return "操作失败"
	}
	var pub *PublicError
	if errors.As(err, &pub) && strings.TrimSpace(pub.Msg) != "" {
		return pub.Msg
	}
	msg := err.Error()
	if i := strings.Index(msg, ": "); i > 0 {
		prefix := msg[:i]
		if !containsHan(prefix) {
			slog.Warn("http handler internal error", "scope", scope, "err", err)
			return "服务内部错误，请稍后重试"
		}
		slog.Warn("http handler error detail", "scope", scope, "err", err)
		return prefix
	}
	low := strings.ToLower(strings.TrimSpace(msg))
	if !containsHan(msg) || strings.HasPrefix(low, "error ") || strings.HasPrefix(low, "sql:") || strings.HasPrefix(low, "mysql") || strings.HasPrefix(low, "dial ") {
		slog.Warn("http handler internal error", "scope", scope, "err", err)
		return "服务内部错误，请稍后重试"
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

const defaultMaxMemoryBuckets = 10000

// MemoryWindowCounter is an in-process bounded thread-safe WindowCounter for tests and standalone mode.
type MemoryWindowCounter struct {
	mu         sync.Mutex
	buckets    map[string]memBucket
	maxBuckets int
	ops        uint64
}

type memBucket struct {
	count     int64
	expiresAt time.Time
}

func NewMemoryWindowCounter() *MemoryWindowCounter {
	return &MemoryWindowCounter{
		buckets:    map[string]memBucket{},
		maxBuckets: defaultMaxMemoryBuckets,
	}
}

func (m *MemoryWindowCounter) IncrWithTTL(_ context.Context, key string, ttl time.Duration) (int64, error) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops++
	if m.maxBuckets <= 0 {
		m.maxBuckets = defaultMaxMemoryBuckets
	}
	if m.ops%128 == 0 || len(m.buckets) >= m.maxBuckets {
		for k, v := range m.buckets {
			if !v.expiresAt.IsZero() && now.After(v.expiresAt) {
				delete(m.buckets, k)
			}
		}
		if len(m.buckets) >= m.maxBuckets {
			// Evict oldest-expiring entries down to 90% capacity.
			target := m.maxBuckets - m.maxBuckets/10
			for k := range m.buckets {
				if k == key {
					continue
				}
				delete(m.buckets, k)
				if len(m.buckets) <= target {
					break
				}
			}
		}
	}
	b, ok := m.buckets[key]
	if !ok || (!b.expiresAt.IsZero() && now.After(b.expiresAt)) {
		b = memBucket{count: 0, expiresAt: now.Add(ttl)}
	}
	b.count++
	m.buckets[key] = b
	return b.count, nil
}
