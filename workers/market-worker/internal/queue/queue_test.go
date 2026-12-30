package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

func TestEncodeDecodeRoundtrip(t *testing.T) {
	raw, err := Encode("eod_kline_sync", map[string]interface{}{"market": "US"})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	job, err := Decode(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if job.Type != "eod_kline_sync" {
		t.Fatalf("type mismatch: %s", job.Type)
	}
	if job.Payload["market"] != "US" {
		t.Fatalf("payload mismatch: %v", job.Payload)
	}
	if job.Queue != "market" {
		t.Fatalf("queue=%s", job.Queue)
	}
	if queueKey() != jobspec.QueueKey(jobspec.QueueMarket) {
		t.Fatalf("queueKey=%s", queueKey())
	}
}

func TestDecodeRejectsUnknownType(t *testing.T) {
	raw, _ := json.Marshal(map[string]interface{}{"type": "factor_scan", "payload": map[string]interface{}{}})
	if _, err := Decode(string(raw)); err == nil {
		t.Fatal("expected error for quant job on market worker")
	}
}

func TestMarketJobTypes(t *testing.T) {
	for _, jobType := range []string{
		"market_sync", "eod_kline_sync", "klines_slow", "market_heat_collect", "symbol_content",
		"finance_briefings", "board_warmup", "listings_sync", "earnings_calendar_sync",
		"market_heat_snapshot", "symbol_detail_snapshot", "split_adjust",
	} {
		if !isMarketJobType(jobType) {
			t.Fatalf("missing job type %s", jobType)
		}
	}
}

type memQueueRedis struct {
	mu           sync.Mutex
	lists        map[string][]string
	hashes       map[string]map[string]string
	kv           map[string]string
	requeueCalls int
	dlqCalls     int
}

func newMemQueueRedis() *memQueueRedis {
	return &memQueueRedis{
		lists:  map[string][]string{},
		hashes: map[string]map[string]string{},
		kv:     map[string]string{},
	}
}

func (m *memQueueRedis) PopClaim(ctx context.Context, src, dst, claimsKey string, nowUnix int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	arr := m.lists[src]
	if len(arr) == 0 {
		return "", redis.Nil
	}
	val := arr[len(arr)-1]
	m.lists[src] = arr[:len(arr)-1]
	m.lists[dst] = append([]string{val}, m.lists[dst]...)
	var parsed Job
	if json.Unmarshal([]byte(val), &parsed) == nil && parsed.JobID != "" {
		if m.hashes[claimsKey] == nil {
			m.hashes[claimsKey] = map[string]string{}
		}
		m.hashes[claimsKey][parsed.JobID] = fmt.Sprint(nowUnix)
	}
	return val, nil
}

func (m *memQueueRedis) RequeueFromProcessing(ctx context.Context, procKey, qKey, claimsKey, runningKey, oldRaw, newRaw, jobID, jobType string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requeueCalls++
	arr := m.lists[procKey]
	var out []string
	var removed int64
	for _, item := range arr {
		if item == oldRaw && removed == 0 {
			removed++
			continue
		}
		out = append(out, item)
	}
	m.lists[procKey] = out
	if removed == 1 {
		if m.hashes[claimsKey] != nil && jobID != "" {
			delete(m.hashes[claimsKey], jobID)
		}
		if runningKey != "" && jobType != "" && m.hashes[runningKey] != nil {
			delete(m.hashes[runningKey], jobType)
		}
		m.lists[qKey] = append([]string{newRaw}, m.lists[qKey]...)
	}
	return removed, nil
}

func (m *memQueueRedis) DeadLetterFromProcessing(ctx context.Context, procKey, dKey, claimsKey, runningKey, activeIdxKey, oldRaw, deadRaw, jobID, jobType string, maxDead int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dlqCalls++
	arr := m.lists[procKey]
	var out []string
	var removed int64
	for _, item := range arr {
		if item == oldRaw && removed == 0 {
			removed++
			continue
		}
		out = append(out, item)
	}
	m.lists[procKey] = out
	if removed == 1 {
		if jobID != "" {
			if m.hashes[claimsKey] != nil {
				delete(m.hashes[claimsKey], jobID)
			}
			if activeIdxKey != "" && m.hashes[activeIdxKey] != nil {
				delete(m.hashes[activeIdxKey], jobID)
			}
		}
		if runningKey != "" && jobType != "" && m.hashes[runningKey] != nil {
			delete(m.hashes[runningKey], jobType)
		}
		m.lists[dKey] = append([]string{deadRaw}, m.lists[dKey]...)
		if maxDead > 0 && int64(len(m.lists[dKey])) > maxDead {
			m.lists[dKey] = m.lists[dKey][:maxDead]
		}
	}
	return removed, nil
}

func (m *memQueueRedis) LRem(ctx context.Context, key string, count int64, value interface{}) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	var target string
	switch v := value.(type) {
	case string:
		target = v
	case []byte:
		target = string(v)
	default:
		target = fmt.Sprint(v)
	}
	arr := m.lists[key]
	var out []string
	var removed int64
	for _, item := range arr {
		if item == target && (count == 0 || removed < count) {
			removed++
			continue
		}
		out = append(out, item)
	}
	m.lists[key] = out
	return redis.NewIntResult(removed, nil)
}

func (m *memQueueRedis) LPush(ctx context.Context, key string, values ...interface{}) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range values {
		var s string
		switch val := v.(type) {
		case string:
			s = val
		case []byte:
			s = string(val)
		default:
			s = fmt.Sprint(val)
		}
		m.lists[key] = append([]string{s}, m.lists[key]...)
	}
	return redis.NewIntResult(int64(len(m.lists[key])), nil)
}

func (m *memQueueRedis) LTrim(ctx context.Context, key string, start, stop int64) *redis.StatusCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	arr := m.lists[key]
	if len(arr) == 0 || start < 0 || stop < start {
		return redis.NewStatusResult("OK", nil)
	}
	if int(start) >= len(arr) {
		m.lists[key] = nil
		return redis.NewStatusResult("OK", nil)
	}
	end := int(stop) + 1
	if end > len(arr) {
		end = len(arr)
	}
	m.lists[key] = arr[start:end]
	return redis.NewStatusResult("OK", nil)
}

func (m *memQueueRedis) LRange(ctx context.Context, key string, start, stop int64) *redis.StringSliceCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	arr := m.lists[key]
	if stop < 0 || int(stop) >= len(arr) {
		return redis.NewStringSliceResult(append([]string(nil), arr...), nil)
	}
	return redis.NewStringSliceResult(append([]string(nil), arr[start:stop+1]...), nil)
}

func (m *memQueueRedis) LLen(ctx context.Context, key string) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	return redis.NewIntResult(int64(len(m.lists[key])), nil)
}

func (m *memQueueRedis) HSet(ctx context.Context, key string, values ...interface{}) *redis.IntCmd {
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

func (m *memQueueRedis) HDel(ctx context.Context, key string, fields ...string) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.hashes[key]
	var n int64
	for _, f := range fields {
		if _, ok := h[f]; ok {
			delete(h, f)
			n++
		}
	}
	return redis.NewIntResult(n, nil)
}

func (m *memQueueRedis) HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := map[string]string{}
	for k, v := range m.hashes[key] {
		cp[k] = v
	}
	return redis.NewMapStringStringResult(cp, nil)
}

func (m *memQueueRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.kv[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(v, nil)
}

func (m *memQueueRedis) SetEx(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch v := value.(type) {
	case string:
		m.kv[key] = v
	case []byte:
		m.kv[key] = string(v)
	default:
		m.kv[key] = fmt.Sprint(v)
	}
	return redis.NewStatusResult("OK", nil)
}

func TestRunOneSkipsRequeueWhenProcessingAlreadyRemoved(t *testing.T) {
	rc := newMemQueueRedis()
	raw, _ := json.Marshal(Job{Type: "market_heat_collect", JobID: "j1", Queue: "market", Retries: 0})
	// Deliberately do NOT put raw in processingKey() to simulate another replica already reclaiming it.
	c := newConsumerWithClient(rc, func(ctx context.Context, job Job) (interface{}, error) {
		return nil, errors.New("boom")
	}, 60*time.Second, 2, time.Second, time.Second, slog.Default())

	c.runOne(context.Background(), string(raw), true)
	if len(rc.lists[queueKey()]) != 0 || len(rc.lists[deadKey()]) != 0 {
		t.Fatalf("expected no retry/dead push when LRem==0, queue=%v dead=%v", rc.lists[queueKey()], rc.lists[deadKey()])
	}
}

func TestRecoverStaleDeadLetterAndTrim1000AndCleanClaimsAtomicLua(t *testing.T) {
	rc := newMemQueueRedis()
	staleMax, _ := json.Marshal(Job{Type: "market_sync", JobID: "job-max", Queue: "market", Retries: 2})
	staleRetry, _ := json.Marshal(Job{Type: "market_heat_collect", JobID: "job-retry", Queue: "market", Retries: 0})
	mine, _ := json.Marshal(Job{Type: "listings_sync", JobID: "job-mine", Queue: "market", Retries: 0})
	rc.lists[processingKey()] = []string{string(staleMax), string(staleRetry), string(mine)}
	staleTs := fmt.Sprint(time.Now().Add(-10 * time.Minute).Unix())
	rc.hashes[ClaimsKey] = map[string]string{
		"job-max":   staleTs,
		"job-retry": staleTs,
		"job-mine":  staleTs,
	}
	rc.hashes[RunningKey] = map[string]string{
		"market_sync":         "now",
		"market_heat_collect": "now",
	}
	rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)] = map[string]string{
		"job-max": "market_sync",
	}
	for i := 0; i < 1005; i++ {
		rc.lists[deadKey()] = append(rc.lists[deadKey()], fmt.Sprintf(`{"n":%d}`, i))
	}

	c := newConsumerWithClient(rc, nil, 60*time.Second, 2, time.Second, time.Second, slog.Default())
	c.inflight.Store("job-mine", struct{}{})
	if err := c.recoverStale(context.Background()); err != nil {
		t.Fatalf("recoverStale err: %v", err)
	}
	if rc.dlqCalls != 1 || rc.requeueCalls != 1 {
		t.Fatalf("expected atomic Lua calls (dlq=1, requeue=1), got dlq=%d requeue=%d", rc.dlqCalls, rc.requeueCalls)
	}
	if _, ok := rc.hashes[ClaimsKey]["job-max"]; ok {
		t.Fatal("stale claim job-max was not cleaned")
	}
	if _, ok := rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)]["job-max"]; ok {
		t.Fatal("stale active index job-max was not cleaned")
	}
	if _, ok := rc.hashes[ClaimsKey]["job-retry"]; ok {
		t.Fatal("stale claim job-retry was not cleaned")
	}
	if _, ok := rc.hashes[ClaimsKey]["job-mine"]; !ok {
		t.Fatal("inflight job claim should remain protected")
	}
	if _, ok := rc.hashes[RunningKey]["market_sync"]; ok {
		t.Fatal("RunningKey should be cleared for reclaimed job")
	}
	if _, ok := rc.hashes[RunningKey]["market_heat_collect"]; ok {
		t.Fatal("RunningKey should be cleared for requeued job")
	}
	if len(rc.lists[deadKey()]) != maxDeadLetters {
		t.Fatalf("dead letter length=%d want %d", len(rc.lists[deadKey()]), maxDeadLetters)
	}
	if len(rc.lists[queueKey()]) != 1 {
		t.Fatalf("requeued count=%d want 1", len(rc.lists[queueKey()]))
	}
	if len(rc.lists[processingKey()]) != 1 {
		t.Fatalf("only inflight job should stay in processing, got %v", rc.lists[processingKey()])
	}
}

func TestRetryBackoffExponential(t *testing.T) {
	if retryBackoff(1) != 1*time.Second || retryBackoff(2) != 2*time.Second || retryBackoff(3) != 4*time.Second || retryBackoff(10) != 30*time.Second {
		t.Fatalf("unexpected retryBackoff curve: %v %v %v %v", retryBackoff(1), retryBackoff(2), retryBackoff(3), retryBackoff(10))
	}
}

func TestRunOneSkipsRetryAndDLQOnPermanentError(t *testing.T) {
	rc := newMemQueueRedis()
	raw, _ := json.Marshal(Job{Type: "market_sync", JobID: "m-perm", Queue: "market", Retries: 0})
	rc.lists[processingKey()] = []string{string(raw)}
	rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)] = map[string]string{"m-perm": "1"}

	c := newConsumerWithClient(rc, func(ctx context.Context, job Job) (interface{}, error) {
		return nil, jobspec.Permanent(errors.New("permanent market config error"))
	}, 60*time.Second, 3, time.Second, time.Second, slog.Default())

	c.runOne(context.Background(), string(raw), true)
	if len(rc.lists[queueKey()]) != 0 || len(rc.lists[deadKey()]) != 0 {
		t.Fatalf("expected no retry/dead push on permanent error, queue=%v dead=%v", rc.lists[queueKey()], rc.lists[deadKey()])
	}
	if _, ok := rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)]["m-perm"]; ok {
		t.Fatal("expected active index entry cleared on permanent error")
	}
}

func TestRunOnePanicWritesToDLQWithoutRetry(t *testing.T) {
	rc := newMemQueueRedis()
	raw, _ := json.Marshal(Job{Type: "market_heat_collect", JobID: "m-panic", Queue: "market", Retries: 0})
	rc.lists[processingKey()] = []string{string(raw)}
	rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)] = map[string]string{"m-panic": "market_heat_collect"}

	c := newConsumerWithClient(rc, func(ctx context.Context, job Job) (interface{}, error) {
		panic("nil pointer boom")
	}, 60*time.Second, 3, time.Second, time.Second, slog.Default())

	c.runOne(context.Background(), string(raw), true)
	if len(rc.lists[queueKey()]) != 0 {
		t.Fatalf("panicked job must not retry, queue=%v", rc.lists[queueKey()])
	}
	if len(rc.lists[deadKey()]) != 1 || !strings.Contains(rc.lists[deadKey()][0], "nil pointer boom") {
		t.Fatalf("panicked job must be written to DLQ, dead=%v", rc.lists[deadKey()])
	}
	if _, ok := rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)]["m-panic"]; ok {
		t.Fatal("expected active index cleared after panic DLQ")
	}
}

func TestRunOneDecodeFailureWritesToDLQ(t *testing.T) {
	rc := newMemQueueRedis()
	badRaw := `{"jobId":"bad-1","type":"unknown_type"}`
	rc.lists[processingKey()] = []string{badRaw}
	rc.hashes[ClaimsKey] = map[string]string{"bad-1": "100"}
	rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)] = map[string]string{"bad-1": "unknown_type"}

	c := newConsumerWithClient(rc, nil, 60*time.Second, 2, time.Second, time.Second, slog.Default())
	c.runOne(context.Background(), badRaw, true)

	if len(rc.lists[processingKey()]) != 0 {
		t.Fatalf("unparseable job must be removed from processing: %v", rc.lists[processingKey()])
	}
	if len(rc.lists[deadKey()]) != 1 || !strings.Contains(rc.lists[deadKey()][0], "decode failed") {
		t.Fatalf("unparseable job must be written to DLQ, dead=%v", rc.lists[deadKey()])
	}
	if _, ok := rc.hashes[ClaimsKey]["bad-1"]; ok {
		t.Fatal("claims must be cleaned on decode failure")
	}
	if _, ok := rc.hashes[jobspec.ActiveIndexKey(jobspec.QueueMarket)]["bad-1"]; ok {
		t.Fatal("active index must be cleaned on decode failure")
	}
}

func TestWriteTicketPreservesUserID(t *testing.T) {
	rc := newMemQueueRedis()
	// Pre-seed existing ticket written by API gateway with userId=42.
	key := fmt.Sprintf(TicketKeyFmt, "t-owner-1")
	rc.kv[key] = `{"accepted":true,"jobId":"t-owner-1","userId":42,"status":"queued"}`

	c := newConsumerWithClient(rc, nil, 60*time.Second, 2, time.Second, time.Second, slog.Default())
	c.writeTicket(context.Background(), &Job{
		Type:    "market_heat_collect",
		JobID:   "t-owner-1",
		Queue:   "market",
		Payload: map[string]interface{}{"market": "CN"},
	}, "done", "", "ok")

	var decoded map[string]interface{}
	if err := json.Unmarshal([]byte(rc.kv[key]), &decoded); err != nil {
		t.Fatalf("unmarshal ticket: %v", err)
	}
	if decoded["userId"] != float64(42) || decoded["status"] != "done" {
		t.Fatalf("existing userId must be preserved across worker ticket updates, got %#v", decoded)
	}

	// Also verify fallback extraction from job.Payload["ownerUserId"] when no prior ticket exists.
	key2 := fmt.Sprintf(TicketKeyFmt, "t-owner-2")
	c.writeTicket(context.Background(), &Job{
		Type:    "market_heat_collect",
		JobID:   "t-owner-2",
		Queue:   "market",
		Payload: map[string]interface{}{"ownerUserId": 99},
	}, "running", "", nil)
	var decoded2 map[string]interface{}
	if err := json.Unmarshal([]byte(rc.kv[key2]), &decoded2); err != nil {
		t.Fatalf("unmarshal ticket2: %v", err)
	}
	if decoded2["userId"] != float64(99) {
		t.Fatalf("ownerUserId from payload must be written to ticket, got %#v", decoded2)
	}
}

func TestHeartbeatIntervalAdaptsToVisibilityTimeout(t *testing.T) {
	cases := []struct {
		vis  time.Duration
		want time.Duration
	}{
		{900 * time.Second, 30 * time.Second},
		{60 * time.Second, 20 * time.Second},
		{3 * time.Second, time.Second},
		{500 * time.Millisecond, time.Second},
		{0, 30 * time.Second},
	}
	for _, tc := range cases {
		c := newConsumerWithClient(newMemQueueRedis(), nil, tc.vis, 3, time.Second, time.Second, slog.Default())
		if got := c.heartbeatInterval(); got != tc.want {
			t.Fatalf("visibility=%v heartbeatInterval=%v want %v", tc.vis, got, tc.want)
		}
	}
}

func TestHeartbeatProtectsRunningHeatSnapshotFromPeerReclaim(t *testing.T) {
	rc := newMemQueueRedis()
	raw, _ := json.Marshal(Job{
		Type:    "market_heat_snapshot",
		JobID:   "hs-hb-1",
		Queue:   "market",
		Payload: map[string]interface{}{"market": "CN"},
	})
	rc.lists[processingKey()] = []string{string(raw)}
	// Seed an old claim timestamp to verify refreshClaims actively extends it.
	rc.hashes[ClaimsKey] = map[string]string{"hs-hb-1": fmt.Sprint(time.Now().Add(-10 * time.Second).Unix())}

	started := make(chan struct{})
	release := make(chan struct{})
	owner := newConsumerWithClient(rc, func(ctx context.Context, job Job) (interface{}, error) {
		close(started)
		<-release
		return map[string]any{"ok": true}, nil
	}, 3*time.Second, 3, 50*time.Millisecond, time.Second, slog.Default())
	peer := newConsumerWithClient(rc, nil, 3*time.Second, 3, 50*time.Millisecond, time.Second, slog.Default())

	hbCtx, hbCancel := context.WithCancel(context.Background())
	defer hbCancel()
	go owner.heartbeat(hbCtx)

	done := make(chan struct{})
	go func() {
		owner.runOne(context.Background(), string(raw), true)
		close(done)
	}()

	<-started
	// Force a stale-looking timestamp and let heartbeat refresh it.
	rc.HSet(context.Background(), ClaimsKey, "hs-hb-1", time.Now().Add(-10*time.Second).Unix())
	owner.refreshClaims(context.Background())

	if err := peer.recoverStale(context.Background()); err != nil {
		t.Fatalf("peer recoverStale err: %v", err)
	}
	if rc.requeueCalls != 0 {
		t.Fatalf("peer must not reclaim heart-beaten market_heat_snapshot, requeueCalls=%d", rc.requeueCalls)
	}

	close(release)
	<-done
	hbCancel()

	if len(rc.LRange(context.Background(), processingKey(), 0, -1).Val()) != 0 {
		t.Fatal("processing list should be empty after job completion")
	}
}

func TestRunOneShutdownRequeuesWithoutConsumingRetries(t *testing.T) {
	rc := newMemQueueRedis()
	raw, _ := json.Marshal(Job{
		Type:    "market_heat_snapshot",
		JobID:   "hs-shutdown-1",
		Queue:   "market",
		Retries: 0,
		Payload: map[string]interface{}{"market": "HK"},
	})
	rc.lists[processingKey()] = []string{string(raw)}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newConsumerWithClient(rc, func(jobCtx context.Context, job Job) (interface{}, error) {
		cancel()
		<-jobCtx.Done()
		return nil, jobCtx.Err()
	}, 60*time.Second, 3, time.Second, time.Second, slog.Default())

	c.runOne(ctx, string(raw), true)

	if len(rc.lists[processingKey()]) != 0 {
		t.Fatalf("processing list should be cleared on shutdown requeue: %v", rc.lists[processingKey()])
	}
	if len(rc.lists[deadKey()]) != 0 {
		t.Fatalf("shutdown must not dead-letter job: %v", rc.lists[deadKey()])
	}
	if len(rc.lists[queueKey()]) != 1 {
		t.Fatalf("expected 1 requeued job, got %v", rc.lists[queueKey()])
	}
	requeued, err := Decode(rc.lists[queueKey()][0])
	if err != nil {
		t.Fatalf("decode requeued job: %v", err)
	}
	if requeued.Retries != 0 || requeued.NotBefore != 0 {
		t.Fatalf("shutdown requeue must preserve retries=0 and no backoff, got retries=%d notBefore=%d", requeued.Retries, requeued.NotBefore)
	}
	if _, ok := rc.hashes[RunningKey]["market_heat_snapshot"]; ok {
		t.Fatal("RunningKey must be cleared on shutdown requeue")
	}
	ticketRaw := rc.kv[fmt.Sprintf(TicketKeyFmt, "hs-shutdown-1")]
	if !strings.Contains(ticketRaw, `"status":"queued"`) {
		t.Fatalf("expected ticket reset to queued on shutdown, got %s", ticketRaw)
	}
}
