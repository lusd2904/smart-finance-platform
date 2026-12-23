package queue

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
)

func TestRunOneSlowRetryReindexesSlowKeyAndNotBefore(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 2)
	defer cleanup()
	c.handler = func(ctx context.Context, j Job) (interface{}, error) {
		return nil, errors.New("temporary failure")
	}
	ctx := context.Background()
	raw := mustJobRaw(t, "stock_pick_run", "slow-retry-1", 0)
	if err := rdb.LPush(ctx, processingKey(), raw).Err(); err != nil {
		t.Fatal(err)
	}

	c.runOne(ctx, raw)

	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 0 {
		t.Fatalf("expected processing empty, got %d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 1 {
		t.Fatalf("expected 1 retried item in queue, got %d", n)
	}
	slowRaw, err := rdb.HGet(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), "slow-retry-1").Result()
	if err != nil {
		t.Fatalf("expected SlowIndexKey entry after retry: %v", err)
	}
	var retried Job
	if err := json.Unmarshal([]byte(slowRaw), &retried); err != nil {
		t.Fatal(err)
	}
	if retried.Retries != 1 || retried.NotBefore <= 0 {
		t.Fatalf("unexpected retried job metadata: %+v", retried)
	}
}

func TestDrainSlowLaneRestoresQueueAndSlowIndex(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 2)
	defer cleanup()
	ctx := context.Background()
	raw := mustJobRaw(t, "stock_pick_run", "slow-drain-1", 0)
	if err := rdb.LPush(ctx, processingKey(), raw).Err(); err != nil {
		t.Fatal(err)
	}
	c.inflight.Store("slow-drain-1", struct{}{})
	c.slow <- raw

	c.drainSlowLane()

	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 0 {
		t.Fatalf("expected processing empty after drain, got %d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 1 {
		t.Fatalf("expected queue restored after drain, got %d", n)
	}
	slowRaw, err := rdb.HGet(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), "slow-drain-1").Result()
	if err != nil || slowRaw != raw {
		t.Fatalf("expected SlowIndexKey restored, err=%v raw=%q", err, slowRaw)
	}
}

func TestRunOnePermanentErrorSkipsRetryAndDeadLetter(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 3)
	defer cleanup()
	c.handler = func(ctx context.Context, j Job) (interface{}, error) {
		return nil, jobspec.Permanent(errors.New("unsupported job config"))
	}
	ctx := context.Background()
	raw := mustJobRaw(t, "sentiment_analyze", "perm-1", 0)
	if err := rdb.LPush(ctx, processingKey(), raw).Err(); err != nil {
		t.Fatal(err)
	}

	c.runOne(ctx, raw)

	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 0 {
		t.Fatalf("processing=%d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 0 {
		t.Fatalf("permanent error must not retry, queue=%d", n)
	}
	if n, _ := rdb.LLen(ctx, deadKey()).Result(); n != 0 {
		t.Fatalf("permanent error must not dead-letter, dead=%d", n)
	}
}

func TestRunOneMalformedAndPanicGoToDLQ(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 3)
	defer cleanup()
	ctx := context.Background()

	// 1. Corrupt JSON payload -> cleaned up & pushed to DLQ
	badJSON := `{"jobId":"bad-json-1", broken`
	_ = rdb.LPush(ctx, processingKey(), badJSON).Err()
	c.runOne(ctx, badJSON)
	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 0 {
		t.Fatalf("bad JSON left in processing: %d", n)
	}
	if n, _ := rdb.LLen(ctx, deadKey()).Result(); n != 1 {
		t.Fatalf("expected bad JSON in DLQ, got %d", n)
	}
	dlqRaw, _ := rdb.LIndex(ctx, deadKey(), 0).Result()
	var dlqItem map[string]interface{}
	_ = json.Unmarshal([]byte(dlqRaw), &dlqItem)
	if dlqItem["reason"] != "decode_failed" {
		t.Fatalf("unexpected malformed DLQ entry: %+v", dlqItem)
	}

	// 2. Unknown job type -> cleaned up & pushed to DLQ
	unknownRaw := mustJobRaw(t, "unsupported_type", "bad-type-1", 0)
	_ = rdb.LPush(ctx, processingKey(), unknownRaw).Err()
	c.runOne(ctx, unknownRaw)
	if n, _ := rdb.LLen(ctx, deadKey()).Result(); n != 2 {
		t.Fatalf("expected unknown job type in DLQ, got %d", n)
	}

	// 3. Handler panic -> recovered, not retried, pushed to DLQ with reason="panic"
	c.handler = func(context.Context, Job) (interface{}, error) {
		panic("unexpected nil deref")
	}
	panicRaw := mustJobRaw(t, "sentiment_analyze", "panic-1", 0)
	_ = rdb.LPush(ctx, processingKey(), panicRaw).Err()
	_ = rdb.HSet(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), "panic-1", "1").Err()
	c.runOne(ctx, panicRaw)
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 0 {
		t.Fatalf("panicking job must not retry, queue=%d", n)
	}
	if n, _ := rdb.LLen(ctx, deadKey()).Result(); n != 3 {
		t.Fatalf("expected panicking job in DLQ, got %d", n)
	}
	panicDLQRaw, _ := rdb.LIndex(ctx, deadKey(), 0).Result()
	var panicDLQ map[string]interface{}
	_ = json.Unmarshal([]byte(panicDLQRaw), &panicDLQ)
	if panicDLQ["reason"] != "panic" {
		t.Fatalf("expected reason=panic in DLQ, got %+v", panicDLQ)
	}
	if exists, _ := rdb.HExists(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), "panic-1").Result(); exists {
		t.Fatal("active_idx must be cleared after panic")
	}
}

func TestWriteTicketPreservesExistingUserID(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 2)
	defer cleanup()
	ctx := context.Background()

	// Pre-existing ticket written by API gateway with userId=42
	_ = rdb.Set(ctx, "sfp:job:ticket:tk-owner-1", `{"jobId":"tk-owner-1","userId":42,"status":"queued"}`, time.Hour).Err()
	job := &Job{Type: "sentiment_analyze", JobID: "tk-owner-1", Queue: group, Payload: map[string]interface{}{}}
	c.writeTicket(ctx, job, "running", "", nil)
	c.writeTicket(ctx, job, "done", "", "ok")

	raw, err := rdb.Get(ctx, "sfp:job:ticket:tk-owner-1").Result()
	if err != nil {
		t.Fatalf("get ticket failed: %v", err)
	}
	if got := jobspec.ExtractTicketUserID(raw); got != "42" {
		t.Fatalf("ticket userId was lost: raw=%s extracted=%q", raw, got)
	}

	// Also inherits userId directly from job.Payload when no prior ticket exists
	job2 := &Job{Type: "bark_push", JobID: "tk-owner-2", Queue: group, Payload: map[string]interface{}{"userId": 99}}
	c.writeTicket(ctx, job2, "done", "", "sent")
	raw2, err := rdb.Get(ctx, "sfp:job:ticket:tk-owner-2").Result()
	if err != nil {
		t.Fatalf("get ticket2 failed: %v", err)
	}
	if got := jobspec.ExtractTicketUserID(raw2); got != "99" {
		t.Fatalf("ticket2 userId from payload lost: raw=%s extracted=%q", raw2, got)
	}
}

func TestSlowLaneAlignedWithJobspecSlowLLMJobTypes(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 2)
	defer cleanup()
	ctx := context.Background()

	for _, jt := range []string{"stock_pick_run", "learner_run", "research_reanalyze", "ai_batch"} {
		if !slowJobTypes[jt] || !jobspec.IsSlowLLMJob(jt) {
			t.Fatalf("expected %s to be in slow lane", jt)
		}
	}
	_ = rdb.LPush(ctx, QueueKeyLLM, mustJobRaw(t, "sentiment_collect", "fast-1", 0)).Err()
	_ = rdb.LPush(ctx, QueueKeyLLM, mustJobRaw(t, "research_reanalyze", "slow-rr-1", 0)).Err()
	_ = rdb.LPush(ctx, QueueKeyLLM, mustJobRaw(t, "ai_batch", "slow-ab-1", 0)).Err()
	if promoted := c.promoteOnce(ctx); promoted != 2 {
		t.Fatalf("expected research_reanalyze and ai_batch promoted to slow lane, got %d", promoted)
	}
}
