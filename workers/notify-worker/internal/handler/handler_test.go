package handler

import (
	"context"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/queue"
)

func TestAllLLMJobsAreNative(t *testing.T) {
	for _, jobType := range []string{
		"sentiment_collect", "sentiment_analyze", "watchlist_analyze",
		"daily_review", "req_send", "req_summarize", "feishu_push",
		"stock_pick_run", "market_review", "ai_analyze", "ai_batch", "user_notice",
	} {
		if !nativeJobs[jobType] {
			t.Fatalf("%s should be handled natively", jobType)
		}
	}
}

func TestDeferredJobTypesDocumented(t *testing.T) {
	if len(DeferredJobTypes()) != 0 {
		t.Fatalf("all llm jobs should be native, deferred=%v", DeferredJobTypes())
	}
}

func TestUnsupportedJobReturnsPermanentError(t *testing.T) {
	h := New(nil, nil)
	_, err := h.Handle(context.Background(), queue.Job{Type: "unknown_job_type"})
	if err == nil || !jobspec.IsPermanent(err) {
		t.Fatalf("expected Permanent error for unknown job type, got %v", err)
	}
}
