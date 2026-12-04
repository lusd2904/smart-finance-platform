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
		return nil, jobspec.Permanent(errors.New("unsupported job type"))
	}
	ctx := context.Background()
	raw := mustJobRaw(t, "unsupported_type", "perm-1", 0)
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
