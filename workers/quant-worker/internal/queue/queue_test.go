package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

type memRedisQueue struct {
	mu      sync.Mutex
	lists   map[string][]string
	hashes  map[string]map[string]string
	tickets map[string]string
}

func newMemRedisQueue() *memRedisQueue {
	return &memRedisQueue{
		lists:   map[string][]string{},
		hashes:  map[string]map[string]string{},
		tickets: map[string]string{},
	}
}

func (m *memRedisQueue) PopClaim(_ context.Context, src, dst, claimsKey string, nowUnix int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	arr := m.lists[src]
	if len(arr) == 0 {
		return "", redis.Nil
	}
	v := arr[len(arr)-1]
	m.lists[src] = arr[:len(arr)-1]
	m.lists[dst] = append([]string{v}, m.lists[dst]...)
	var parsed Job
	if json.Unmarshal([]byte(v), &parsed) == nil && parsed.JobID != "" {
		if m.hashes[claimsKey] == nil {
			m.hashes[claimsKey] = map[string]string{}
		}
		m.hashes[claimsKey][parsed.JobID] = fmt.Sprint(nowUnix)
	}
	return v, nil
}

func (m *memRedisQueue) RequeueFromProcessing(_ context.Context, procKey, qKey, claimsKey, oldRaw, newRaw, jobID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	arr := m.lists[procKey]
	var removed int64
	out := make([]string, 0, len(arr))
	for _, s := range arr {
		if s == oldRaw && removed == 0 {
			removed++
			continue
		}
		out = append(out, s)
	}
	m.lists[procKey] = out
	if removed == 1 {
		if m.hashes[claimsKey] != nil && jobID != "" {
			delete(m.hashes[claimsKey], jobID)
		}
		m.lists[qKey] = append([]string{newRaw}, m.lists[qKey]...)
	}
	return removed, nil
}

func (m *memRedisQueue) LRem(_ context.Context, key string, count int64, value interface{}) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	target := fmt.Sprint(value)
	arr := m.lists[key]
	var removed int64
	out := make([]string, 0, len(arr))
	for _, s := range arr {
		if s == target && (count == 0 || removed < count) {
			removed++
			continue
		}
		out = append(out, s)
	}
	m.lists[key] = out
	return redis.NewIntResult(removed, nil)
}

func (m *memRedisQueue) LPush(_ context.Context, key string, values ...interface{}) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range values {
		var s string
		if b, ok := v.([]byte); ok {
			s = string(b)
		} else {
			s = fmt.Sprint(v)
		}
		m.lists[key] = append([]string{s}, m.lists[key]...)
	}
	return redis.NewIntResult(int64(len(m.lists[key])), nil)
}

func (m *memRedisQueue) LTrim(_ context.Context, key string, start, stop int64) *redis.StatusCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	arr := m.lists[key]
	n := int64(len(arr))
	if n == 0 || start >= n {
		m.lists[key] = nil
		return redis.NewStatusResult("OK", nil)
	}
	if start < 0 {
		start = 0
	}
	if stop >= n {
		stop = n - 1
	}
	if stop < start {
		m.lists[key] = nil
		return redis.NewStatusResult("OK", nil)
	}
	m.lists[key] = append([]string(nil), arr[start:stop+1]...)
	return redis.NewStatusResult("OK", nil)
}

func (m *memRedisQueue) LRange(_ context.Context, key string, start, stop int64) *redis.StringSliceCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	arr := m.lists[key]
	n := int64(len(arr))
	if n == 0 {
		return redis.NewStringSliceResult(nil, nil)
	}
	if stop < 0 || stop >= n {
		stop = n - 1
	}
	if start < 0 {
		start = 0
	}
	if start > stop {
		return redis.NewStringSliceResult(nil, nil)
	}
	return redis.NewStringSliceResult(append([]string(nil), arr[start:stop+1]...), nil)
}

func (m *memRedisQueue) LLen(_ context.Context, key string) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	return redis.NewIntResult(int64(len(m.lists[key])), nil)
}

func (m *memRedisQueue) HSet(_ context.Context, key string, values ...interface{}) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = map[string]string{}
	}
	for i := 0; i+1 < len(values); i += 2 {
		m.hashes[key][fmt.Sprint(values[i])] = fmt.Sprint(values[i+1])
	}
	return redis.NewIntResult(1, nil)
}

func (m *memRedisQueue) HDel(_ context.Context, key string, fields ...string) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	if m.hashes[key] != nil {
		for _, f := range fields {
			if _, ok := m.hashes[key][f]; ok {
				delete(m.hashes[key], f)
				n++
			}
		}
	}
	return redis.NewIntResult(n, nil)
}

func (m *memRedisQueue) HGetAll(_ context.Context, key string) *redis.MapStringStringCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := map[string]string{}
	for k, v := range m.hashes[key] {
		cp[k] = v
	}
	return redis.NewMapStringStringResult(cp, nil)
}

func (m *memRedisQueue) SetEx(_ context.Context, key string, value interface{}, _ time.Duration) *redis.StatusCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tickets[key] = fmt.Sprint(value)
	return redis.NewStatusResult("OK", nil)
}

func TestEncodeDecodeUsesJobspec(t *testing.T) {
	if queueKey() != jobspec.QueueKey(jobspec.QueueQuant) {
		t.Fatalf("queueKey=%s", queueKey())
	}
	raw, err := Encode("factor_scan", map[string]interface{}{"profile": "balanced"})
	if err != nil {
		t.Fatal(err)
	}
	job, err := decode(raw)
	if err != nil || job.Type != "factor_scan" || job.JobID == "" {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	if _, err := Encode("eod_kline_sync", nil); err == nil {
		t.Fatal("market job must be rejected by quant queue")
	}
}

func TestRecoverStaleDeadLetterAndTrim1000AndCleanClaims(t *testing.T) {
	ctx := context.Background()
	rc := newMemRedisQueue()
	c := newConsumerWithClient(rc, nil, 10*time.Second, 2, time.Millisecond, time.Second, slog.Default())

	// Seed 1005 existing dead letters so LTrim trims to 1000.
	for i := 0; i < 1005; i++ {
		rc.lists[deadKey()] = append(rc.lists[deadKey()], fmt.Sprintf(`{"old":%d}`, i))
	}

	staleMaxed := Job{Type: "factor_scan", JobID: "job-max", Retries: 2}
	rawMaxed, _ := json.Marshal(staleMaxed)
	staleRetry := Job{Type: "factor_qc", JobID: "job-retry", Retries: 0}
	rawRetry, _ := json.Marshal(staleRetry)
	activeLocal := Job{Type: "strategy_run", JobID: "job-local", Retries: 0}
	rawLocal, _ := json.Marshal(activeLocal)

	rc.lists[processingKey()] = []string{string(rawMaxed), string(rawRetry), string(rawLocal)}
	oldTS := fmt.Sprint(time.Now().Add(-time.Minute).Unix())
	rc.hashes[ClaimsKey] = map[string]string{
		"job-max":   oldTS,
		"job-retry": oldTS,
		"job-local": oldTS,
	}
	c.inflight.Store("job-local", struct{}{})

	if err := c.recoverStale(ctx); err != nil {
		t.Fatal(err)
	}

	// job-local must remain in processing & claims untouched
	if len(rc.lists[processingKey()]) != 1 || rc.lists[processingKey()][0] != string(rawLocal) {
		t.Fatalf("expected only job-local remaining in processing, got %v", rc.lists[processingKey()])
	}
	// ClaimsKey for reclaimed jobs must be cleared
	if _, ok := rc.hashes[ClaimsKey]["job-max"]; ok {
		t.Fatal("expected job-max claim deleted")
	}
	if _, ok := rc.hashes[ClaimsKey]["job-retry"]; ok {
		t.Fatal("expected job-retry claim deleted")
	}
	// job-retry must be requeued with Retries=1
	if len(rc.lists[queueKey()]) != 1 {
		t.Fatalf("expected 1 requeued job, got %d", len(rc.lists[queueKey()]))
	}
	var rq Job
	_ = json.Unmarshal([]byte(rc.lists[queueKey()][0]), &rq)
	if rq.JobID != "job-retry" || rq.Retries != 1 {
		t.Fatalf("unexpected requeued job: %+v", rq)
	}
	// Dead queue must be trimmed to 1000
	if len(rc.lists[deadKey()]) != maxDeadLetters {
		t.Fatalf("dead queue len=%d want %d", len(rc.lists[deadKey()]), maxDeadLetters)
	}

	// Second call to requeueOrDead on an already-removed raw entry must return false (no duplicate push)
	if c.requeueOrDead(ctx, string(rawRetry), &staleRetry, "dup") {
		t.Fatal("expected LRem==0 guard to prevent duplicate requeue")
	}
}

func TestRetryBackoffExponential(t *testing.T) {
	if retryBackoff(1) != time.Second || retryBackoff(2) != 2*time.Second || retryBackoff(3) != 4*time.Second || retryBackoff(10) != 30*time.Second {
		t.Fatalf("unexpected backoff progression: %v %v %v %v", retryBackoff(1), retryBackoff(2), retryBackoff(3), retryBackoff(10))
	}
}

func TestRunOneSkipsRetryAndDLQOnPermanentError(t *testing.T) {
	rc := newMemRedisQueue()
	raw, _ := json.Marshal(Job{Type: "factor_qc", JobID: "q-perm", Queue: "quant", Retries: 0})
	rc.lists[processingKey()] = []string{string(raw)}
	rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueQuant)] = map[string]string{"q-perm": "1"}

	c := newConsumerWithClient(rc, func(ctx context.Context, job Job) (interface{}, error) {
		return nil, jobspec.Permanent(errors.New("permanent quant config error"))
	}, 60*time.Second, 3, time.Second, time.Second, slog.Default())

	c.runOne(context.Background(), string(raw))
	if len(rc.lists[queueKey()]) != 0 || len(rc.lists[deadKey()]) != 0 {
		t.Fatalf("expected no retry/dead push on permanent error, queue=%v dead=%v", rc.lists[queueKey()], rc.lists[deadKey()])
	}
	if _, ok := rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueQuant)]["q-perm"]; ok {
		t.Fatal("expected active index entry cleared on permanent error")
	}
}
