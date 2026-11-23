package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alicebob/miniredis/v2"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

func TestIsStaleClaim(t *testing.T) {
	vis := 30 * time.Second
	now := int64(1_000_000)
	if !isStaleClaim("", now, vis) {
		t.Fatal("missing claim should be stale (restart orphan)")
	}
	if !isStaleClaim("bad", now, vis) {
		t.Fatal("unparseable claim should be stale")
	}
	if isStaleClaim("999990", now, vis) {
		t.Fatal("fresh claim should not be stale")
	}
	if !isStaleClaim("999960", now, vis) {
		t.Fatal("expired claim should be stale")
	}
}

func TestRecoverStaleRequeuesOrphans(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 3)
	defer cleanup()
	ctx := context.Background()

	raw := mustJobRaw(t, "sentiment_analyze", "job-orphan", 0)
	if err := rdb.LPush(ctx, processingKey(), raw).Err(); err != nil {
		t.Fatal(err)
	}
	if err := c.recoverStale(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 0 {
		t.Fatalf("processing leftover=%d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 1 {
		t.Fatalf("queue depth=%d", n)
	}
	queued, _ := rdb.LIndex(ctx, QueueKeyLLM, 0).Result()
	job, err := decode(queued)
	if err != nil {
		t.Fatal(err)
	}
	if job.Retries != 1 {
		t.Fatalf("retries=%d", job.Retries)
	}
}

func TestRecoverStaleSkipsFreshClaims(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 90*time.Second, 3)
	defer cleanup()
	ctx := context.Background()

	raw := mustJobRaw(t, "sentiment_analyze", "job-fresh", 0)
	_ = rdb.LPush(ctx, processingKey(), raw).Err()
	_ = rdb.HSet(ctx, ClaimsKey, "job-fresh", time.Now().Unix()).Err()
	if err := c.recoverStale(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 1 {
		t.Fatalf("fresh job should stay in processing, n=%d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 0 {
		t.Fatalf("fresh job should not be requeued, n=%d", n)
	}
}

func TestRecoverStaleRequeuesExpiredClaims(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, time.Second, 3)
	defer cleanup()
	ctx := context.Background()

	raw := mustJobRaw(t, "daily_review", "job-expired", 0)
	_ = rdb.LPush(ctx, processingKey(), raw).Err()
	_ = rdb.HSet(ctx, ClaimsKey, "job-expired", time.Now().Add(-2*time.Second).Unix()).Err()
	if err := c.recoverStale(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 0 {
		t.Fatalf("expired job should leave processing, n=%d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 1 {
		t.Fatalf("expired job should be requeued, n=%d", n)
	}
	if exists, _ := rdb.HExists(ctx, ClaimsKey, "job-expired").Result(); exists {
		t.Fatal("reclaimed job should drop its claim")
	}
}

func TestRecoverStaleDeadLettersMaxRetries(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, time.Second, 1)
	defer cleanup()
	ctx := context.Background()

	raw := mustJobRaw(t, "sentiment_collect", "job-dead", 1)
	_ = rdb.LPush(ctx, processingKey(), raw).Err()
	if err := c.recoverStale(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 0 {
		t.Fatalf("exhausted job should not requeue, n=%d", n)
	}
	if n, _ := rdb.LLen(ctx, deadKey()).Result(); n != 1 {
		t.Fatalf("exhausted job should dead-letter, n=%d", n)
	}
}

func TestEncodeDecodeRoundtrip(t *testing.T) {
	raw, err := Encode("sentiment_analyze", map[string]interface{}{"analyze": true})
	if err != nil {
		t.Fatal(err)
	}
	job, err := decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if job.Type != "sentiment_analyze" || job.Queue != group {
		t.Fatalf("job=%+v", job)
	}
}

func newTestConsumer(t *testing.T, visibility time.Duration, maxRetries int) (*Consumer, *redis.Client, func()) {
	t.Helper()
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: 0, DialTimeout: 200 * time.Millisecond})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		_ = rdb.Close()
		mr.Close()
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := NewConsumer(rdb, func(context.Context, Job) (interface{}, error) {
		return nil, nil
	}, visibility, maxRetries, time.Millisecond, time.Second, logger)
	return c, rdb, func() {
		_ = rdb.Close()
		mr.Close()
	}
}

func mustJobRaw(t *testing.T, jobType, jobID string, retries int) string {
	t.Helper()
	raw, err := json.Marshal(Job{
		Type:    jobType,
		JobID:   jobID,
		Queue:   group,
		Retries: retries,
		Payload: map[string]interface{}{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPromoteSlowMovesStockPickAhead(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 3)
	defer cleanup()
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_ = rdb.LPush(ctx, QueueKeyLLM, mustJobRaw(t, "sentiment_collect", fmt.Sprintf("s%d", i), 0)).Err()
	}
	_ = rdb.LPush(ctx, QueueKeyLLM, mustJobRaw(t, "stock_pick_run", "pick1", 0)).Err()
	if n := c.promoteOnce(ctx); n != 1 {
		t.Fatalf("promoted=%d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 5 {
		t.Fatalf("queue depth=%d", n)
	}
	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 1 {
		t.Fatalf("processing=%d", n)
	}
	if len(c.slow) != 1 {
		t.Fatalf("slow lane=%d", len(c.slow))
	}
}

func TestIsValidLLMJobUsesJobspec(t *testing.T) {
	for _, jt := range []string{"sentiment_analyze", "stock_pick_run", "learner_run", "symbol_ai_digest", "feishu_push"} {
		if !isValidLLMJob(jt) {
			t.Fatalf("%s should be valid LLM job", jt)
		}
		raw, err := Encode(jt, map[string]interface{}{"k": "v"})
		if err != nil {
			t.Fatalf("Encode(%s): %v", jt, err)
		}
		if _, err := decode(raw); err != nil {
			t.Fatalf("decode(%s): %v", jt, err)
		}
	}
	for _, bad := range []string{"eod_kline_sync", "factor_scan", "unknown_type"} {
		if isValidLLMJob(bad) {
			t.Fatalf("%s should NOT be valid LLM job", bad)
		}
		if _, err := Encode(bad, nil); err == nil {
			t.Fatalf("Encode(%s) should fail", bad)
		}
		raw, _ := json.Marshal(Job{Type: bad, JobID: "x"})
		if _, err := decode(string(raw)); err == nil {
			t.Fatalf("decode(%s) should fail", bad)
		}
	}
}

func TestRetryBackoffExponentialAndCapped(t *testing.T) {
	c := &Consumer{retryBase: 2 * time.Second}
	if d := c.retryBackoff(0); d != 0 {
		t.Fatalf("retries=0 delay=%v", d)
	}
	d1 := c.retryBackoff(1)
	d2 := c.retryBackoff(2)
	d3 := c.retryBackoff(3)
	if d1 != 2*time.Second || d2 != 4*time.Second || d3 != 8*time.Second {
		t.Fatalf("unexpected exponential delays: %v %v %v", d1, d2, d3)
	}
	if dCap := c.retryBackoff(10); dCap != maxRetryBackoff {
		t.Fatalf("expected capped delay %v, got %v", maxRetryBackoff, dCap)
	}
}

func TestTruncateRunesQueueSafe(t *testing.T) {
	got := truncateRunes("任务执行失败原因很长", 4)
	if !utf8.ValidString(got) || got != "任务执行" {
		t.Fatalf("unexpected truncateRunes: %q", got)
	}
}

func TestBuildTicketPayload(t *testing.T) {
	job := &Job{Type: "stock_pick_run", JobID: "j123", EnqueuedAt: "2026-11-20 10:00:00", Retries: 2, NotBefore: 1700000000000}
	tk := buildTicketPayload(job, "retrying", "临时失败原因", nil)
	if tk["status"] != "retrying" || tk["queue"] != "llm" || tk["jobId"] != "j123" || tk["notBefore"] != int64(1700000000000) || tk["error"] != "临时失败原因" {
		t.Fatalf("unexpected retrying ticket: %+v", tk)
	}
	done := buildTicketPayload(job, "done", "", "执行完成")
	if done["status"] != "done" || done["resultPreview"] != "执行完成" {
		t.Fatalf("unexpected done ticket: %+v", done)
	}
}

func TestRecoverStaleSkipsLocalInflight(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, time.Second, 3)
	defer cleanup()
	ctx := context.Background()

	raw := mustJobRaw(t, "stock_pick_run", "job-local-inflight", 0)
	_ = rdb.LPush(ctx, processingKey(), raw).Err()
	_ = rdb.HSet(ctx, ClaimsKey, "job-local-inflight", time.Now().Add(-10*time.Second).Unix()).Err()
	c.inflight.Store("job-local-inflight", struct{}{})
	defer c.inflight.Delete("job-local-inflight")

	if err := c.recoverStale(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := rdb.LLen(ctx, processingKey()).Result(); n != 1 {
		t.Fatalf("local inflight job must stay in processing, n=%d", n)
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 0 {
		t.Fatalf("local inflight job must not be requeued, n=%d", n)
	}
}

func TestRequeueOrDeadChecksLRemAndBackoffAndTicket(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, time.Second, 3)
	defer cleanup()
	ctx := context.Background()

	raw := mustJobRaw(t, "sentiment_analyze", "job-race", 0)
	job, _ := decode(raw)
	// Not in processing list (LRem == 0): must NOT push to QueueKeyLLM
	if c.requeueOrDead(ctx, raw, job, "stale") {
		t.Fatal("expected requeueOrDead to return false when LRem removes 0")
	}
	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 0 {
		t.Fatalf("queue should remain empty when LRem == 0, got %d", n)
	}

	// Present in processing list (LRem == 1): must requeue with NotBefore backoff & retrying ticket
	_ = rdb.LPush(ctx, processingKey(), raw).Err()
	before := time.Now().UnixMilli()
	if !c.requeueOrDead(ctx, raw, job, "stale") {
		t.Fatal("expected requeueOrDead to return true")
	}
	queued, _ := rdb.LIndex(ctx, QueueKeyLLM, 0).Result()
	retried, err := decode(queued)
	if err != nil || retried.Retries != 1 || retried.NotBefore <= before {
		t.Fatalf("unexpected retried job: %+v err=%v", retried, err)
	}
	ticketRaw, err := rdb.Get(ctx, fmt.Sprintf(TicketKeyFmt, "job-race")).Result()
	if err != nil {
		t.Fatalf("missing ticket: %v", err)
	}
	var ticket map[string]interface{}
	_ = json.Unmarshal([]byte(ticketRaw), &ticket)
	if ticket["status"] != "retrying" {
		t.Fatalf("expected ticket status retrying, got %+v", ticket)
	}
}

func TestDeadLetterTrimmedTo1000AndRunOneTickets(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 1)
	defer cleanup()
	ctx := context.Background()

	for i := 0; i < maxDeadLetters+15; i++ {
		c.pushDeadLetter(ctx, []byte(fmt.Sprintf(`{"id":%d}`, i)))
	}
	if n, _ := rdb.LLen(ctx, deadKey()).Result(); n != maxDeadLetters {
		t.Fatalf("expected dead letter list trimmed to %d, got %d", maxDeadLetters, n)
	}

	c.handler = func(context.Context, Job) (interface{}, error) {
		return "ok", nil
	}
	rawOK := mustJobRaw(t, "sentiment_analyze", "job-ok", 0)
	_ = rdb.LPush(ctx, processingKey(), rawOK).Err()
	c.runOne(ctx, rawOK)
	tkOK, _ := rdb.Get(ctx, fmt.Sprintf(TicketKeyFmt, "job-ok")).Result()
	var mOK map[string]interface{}
	_ = json.Unmarshal([]byte(tkOK), &mOK)
	if mOK["status"] != "done" || mOK["resultPreview"] != "ok" {
		t.Fatalf("unexpected done ticket: %+v", mOK)
	}

	c.handler = func(context.Context, Job) (interface{}, error) {
		return nil, errors.New("boom")
	}
	rawFail := mustJobRaw(t, "sentiment_analyze", "job-fail", 1)
	_ = rdb.LPush(ctx, processingKey(), rawFail).Err()
	c.runOne(ctx, rawFail)
	tkFail, _ := rdb.Get(ctx, fmt.Sprintf(TicketKeyFmt, "job-fail")).Result()
	var mFail map[string]interface{}
	_ = json.Unmarshal([]byte(tkFail), &mFail)
	if mFail["status"] != "failed" || mFail["error"] != "boom" {
		t.Fatalf("unexpected failed ticket: %+v", mFail)
	}
}

func TestPromoteOnceUsesSlowIndexFirst(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 1)
	defer cleanup()
	ctx := context.Background()

	// Seed 5 normal jobs into QueueKeyLLM and 1 slow stock_pick_run indexed via SlowIndexKey.
	for i := 0; i < 5; i++ {
		_ = rdb.LPush(ctx, QueueKeyLLM, mustJobRaw(t, "sentiment_collect", fmt.Sprintf("norm-%d", i), 0)).Err()
	}
	slowRaw := mustJobRaw(t, "stock_pick_run", "slow-idx-1", 0)
	_ = rdb.LPush(ctx, QueueKeyLLM, slowRaw).Err()
	_ = rdb.HSet(ctx, "sfp:job:slow_idx:llm", "slow-idx-1", slowRaw).Err()

	promoted := c.promoteOnce(ctx)
	if promoted != 1 || len(c.slow) != 1 {
		t.Fatalf("expected 1 promoted via slow index, got promoted=%d len=%d", promoted, len(c.slow))
	}
	// Slow index entry should be cleaned up after promotion.
	if exists, _ := rdb.HExists(ctx, "sfp:job:slow_idx:llm", "slow-idx-1").Result(); exists {
		t.Fatal("expected slow_idx entry to be deleted after promotion")
	}
}

func TestRunOneSkipsRetryAndDLQOnPermanentError(t *testing.T) {
	c, rdb, cleanup := newTestConsumer(t, 30*time.Second, 3)
	defer cleanup()
	ctx := context.Background()

	c.handler = func(context.Context, Job) (interface{}, error) {
		return nil, jobspec.Permanent(errors.New("请先在AI配置中填写Base URL"))
	}
	raw := mustJobRaw(t, "sentiment_analyze", "job-perm", 0)
	_ = rdb.LPush(ctx, processingKey(), raw).Err()
	_ = rdb.HSet(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), "job-perm", "1").Err()

	c.runOne(ctx, raw)

	if n, _ := rdb.LLen(ctx, QueueKeyLLM).Result(); n != 0 {
		t.Fatalf("permanent error must not requeue, queue depth=%d", n)
	}
	if n, _ := rdb.LLen(ctx, deadKey()).Result(); n != 0 {
		t.Fatalf("permanent error must not flood DLQ, dead depth=%d", n)
	}
	if exists, _ := rdb.HExists(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), "job-perm").Result(); exists {
		t.Fatal("active_idx entry must be removed after permanent failure")
	}
	tkRaw, err := rdb.Get(ctx, fmt.Sprintf(TicketKeyFmt, "job-perm")).Result()
	if err != nil {
		t.Fatalf("expected ticket for permanent failure: %v", err)
	}
	var ticket map[string]interface{}
	_ = json.Unmarshal([]byte(tkRaw), &ticket)
	if ticket["status"] != "failed" || ticket["error"] != "请先在AI配置中填写Base URL" {
		t.Fatalf("unexpected permanent failure ticket: %+v", ticket)
	}
}
