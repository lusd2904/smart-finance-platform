package handler

import (
	"context"
	"fmt"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/queue"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/store"
)

var nativeJobs = map[string]bool{
	"feishu_push":       true,
	"bark_push":         true,
	"user_notice":       true,
	"sentiment_collect": true, "sentiment_analyze": true, "daily_review": true,
	"req_send": true, "req_summarize": true,
	"watchlist_analyze": true, "stock_pick_run": true, "market_review": true,
	"ai_analyze": true, "ai_batch": true,
	"research_reanalyze":  true,
	"symbol_ai_digest":    true,
	"learner_run":         true,
	"falsification_watch": true,
}

type Handler struct {
	store *store.Service
	jobs  *jobs.Service
}

func New(store *store.Service, jobsSvc *jobs.Service) *Handler {
	return &Handler{store: store, jobs: jobsSvc}
}

func NativeJobTypes() []string {
	out := make([]string, 0, len(nativeJobs))
	for t := range nativeJobs {
		out = append(out, t)
	}
	return out
}

func DeferredJobTypes() []string {
	return []string{}
}

func (h *Handler) Handle(ctx context.Context, job queue.Job) (interface{}, error) {
	if !nativeJobs[job.Type] {
		return nil, jobspec.Permanent(fmt.Errorf("unsupported llm job type: %s", job.Type))
	}
	if job.Type == "feishu_push" {
		return h.store.RunFeishuPush(ctx)
	}
	if job.Type == "stock_pick_run" && job.EnqueuedAt != "" {
		// 门禁按入队（定时触发）时刻判断，避免排队延迟导致误跳过
		p := make(map[string]interface{}, len(job.Payload)+1)
		for k, v := range job.Payload {
			p[k] = v
		}
		if _, ok := p["_enqueuedAt"]; !ok {
			p["_enqueuedAt"] = job.EnqueuedAt
		}
		return h.jobs.Handle(ctx, job.Type, p)
	}
	return h.jobs.Handle(ctx, job.Type, job.Payload)
}
