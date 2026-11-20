package internaljobs

import (
	"context"
	"fmt"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/jobqueue"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/jobs"
	sharedcrypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
)

type Router struct {
	token   string
	enqueue *jobqueue.Enqueuer
}

func New(token, _intelURL, _strategyEvalURL string, enqueue *jobqueue.Enqueuer) *Router {
	return &Router{
		token:   strings.TrimSpace(token),
		enqueue: enqueue,
	}
}

func (r *Router) TokenConfigured() bool { return r != nil && r.token != "" }

func (r *Router) Authorize(header string) bool {
	if r == nil {
		return false
	}
	return sharedcrypto.ConstantTimeEqual(strings.TrimSpace(header), r.token)
}

type Request struct {
	Type    string                 `json:"type"`
	Payload map[string]interface{} `json:"payload"`
}

func (r *Router) Run(ctx context.Context, jobType string, payload map[string]interface{}) (map[string]interface{}, error) {
	jobType = strings.TrimSpace(jobType)
	if err := jobs.ValidateType(jobType); err != nil {
		return nil, err
	}
	if r.enqueue == nil {
		return nil, fmt.Errorf("job queue unavailable")
	}
	job, err := r.enqueue.Enqueue(ctx, jobType, payload)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"ok": true, "queued": true, "jobId": job.JobID, "queue": job.Queue, "type": jobType,
	}, nil
}

func (r *Router) IsKnown(jobType string) bool {
	return jobs.IsDelegatable(jobType)
}
