package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
)

const (
	TicketTTLSeconds = 3600
	TicketKeyFmt     = "sfp:job:ticket:%s"
	TimeLayout       = "2006-01-02 15:04:05"
)

type Job struct {
	Type       string         `json:"type"`
	Payload    map[string]any `json:"payload"`
	JobID      string         `json:"jobId"`
	Queue      string         `json:"queue"`
	EnqueuedAt string         `json:"enqueuedAt"`
}

type Ticket struct {
	Accepted   bool   `json:"accepted"`
	JobID      string `json:"jobId"`
	Type       string `json:"type"`
	Queue      string `json:"queue"`
	Status     string `json:"status"`
	EnqueuedAt string `json:"enqueuedAt"`
}

func NewJobID() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")
}

func Encode(jobType string, payload map[string]any, loc *time.Location, jobID string) (string, Job, error) {
	if !jobs.KnownType(jobType) {
		return "", Job{}, fmt.Errorf("unknown job type: %s", jobType)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if loc == nil {
		loc = time.Local
	}
	if jobID == "" {
		jobID = NewJobID()
	}
	job := Job{
		Type:       jobType,
		Payload:    payload,
		JobID:      jobID,
		Queue:      string(jobs.GroupFor(jobType)),
		EnqueuedAt: time.Now().In(loc).Format(TimeLayout),
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return "", Job{}, err
	}
	return string(raw), job, nil
}

func Decode(raw string) (*Job, error) {
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return nil, err
	}
	if !jobs.KnownType(job.Type) {
		return nil, fmt.Errorf("unknown job type: %s", job.Type)
	}
	if job.Payload == nil {
		job.Payload = map[string]any{}
	}
	return &job, nil
}

type Enqueuer struct {
	redis *redis.Client
	loc   *time.Location
}

func NewEnqueuer(rdb *redis.Client, loc *time.Location) *Enqueuer {
	if loc == nil {
		loc = time.Local
	}
	return &Enqueuer{redis: rdb, loc: loc}
}

func (e *Enqueuer) Enqueue(ctx context.Context, spec jobs.Spec) (Job, error) {
	raw, job, err := Encode(spec.JobType, spec.Payload, e.loc, "")
	if err != nil {
		return Job{}, err
	}
	key := jobs.QueueKey(jobs.GroupFor(job.Type))
	if key == "" {
		return Job{}, fmt.Errorf("no queue key for %s", job.Type)
	}
	ticket := Ticket{
		Accepted:   true,
		JobID:      job.JobID,
		Type:       job.Type,
		Queue:      job.Queue,
		Status:     "queued",
		EnqueuedAt: job.EnqueuedAt,
	}
	ticketRaw, err := json.Marshal(ticket)
	if err != nil {
		return Job{}, err
	}
	qGroup := jobs.GroupFor(job.Type)
	var execErr error
	backoffs := []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}
	for attempt := 0; attempt < 3; attempt++ {
		pipe := e.redis.TxPipeline()
		pipe.LPush(ctx, key, raw)
		if idxKey := jobspec.ActiveIndexKey(qGroup); idxKey != "" {
			pipe.HSet(ctx, idxKey, job.JobID, job.Type)
			pipe.Expire(ctx, idxKey, 48*time.Hour)
		}
		if jobspec.SlowLLMJobTypes[job.Type] {
			if slowKey := jobspec.SlowIndexKey(qGroup); slowKey != "" {
				pipe.HSet(ctx, slowKey, job.JobID, string(raw))
				pipe.Expire(ctx, slowKey, 48*time.Hour)
			}
		}
		pipe.Set(ctx, fmt.Sprintf(TicketKeyFmt, job.JobID), ticketRaw, time.Duration(TicketTTLSeconds)*time.Second)
		if _, execErr = pipe.Exec(ctx); execErr == nil {
			return job, nil
		}
		if attempt < len(backoffs) {
			if err := ctxutil.Sleep(ctx, backoffs[attempt]); err != nil {
				return Job{}, err
			}
		}
	}
	return Job{}, execErr
}

func (e *Enqueuer) Depth(ctx context.Context) int64 {
	var total int64
	for _, key := range []string{
		jobs.QueueKey(jobs.QueueMarket),
		jobs.QueueKey(jobs.QueueQuant),
		jobs.QueueKey(jobs.QueueLLM),
	} {
		n, err := e.redis.LLen(ctx, key).Result()
		if err == nil {
			total += n
		}
	}
	return total
}
