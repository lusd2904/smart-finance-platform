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
	TicketTTLSeconds      = 3600
	ActiveIndexTTLSeconds = 48 * 3600
	TicketKeyFmt          = "sfp:job:ticket:%s"
	TimeLayout            = "2006-01-02 15:04:05"
)

// idempotentEnqueueScript deduplicates retries using HEXISTS on ActiveIndexKey so
// a network timeout after Redis commits cannot push a duplicate job on retry (D4-11).
//
// KEYS[1] = queueKey
// KEYS[2] = activeIdxKey
// KEYS[3] = ticketKey
// KEYS[4] = slowIdxKey (empty when not a slow LLM job)
// ARGV[1] = jobID
// ARGV[2] = jobType
// ARGV[3] = rawJobJSON
// ARGV[4] = ticketRawJSON
// ARGV[5] = activeIdxTTLSeconds
// ARGV[6] = ticketTTLSeconds
var idempotentEnqueueScript = redis.NewScript(`
if KEYS[2] ~= "" and redis.call("HEXISTS", KEYS[2], ARGV[1]) == 1 then
	return 0
end
redis.call("LPUSH", KEYS[1], ARGV[3])
if KEYS[2] ~= "" then
	redis.call("HSET", KEYS[2], ARGV[1], ARGV[2])
	redis.call("EXPIRE", KEYS[2], tonumber(ARGV[5]))
end
if KEYS[4] ~= "" then
	redis.call("HSET", KEYS[4], ARGV[1], ARGV[3])
	redis.call("EXPIRE", KEYS[4], tonumber(ARGV[5]))
end
redis.call("SET", KEYS[3], ARGV[4], "EX", tonumber(ARGV[6]))
return 1
`)

type enqueueBackend interface {
	EnqueueAtomic(ctx context.Context, queueKey, activeIdxKey, ticketKey, slowIdxKey, jobID, jobType, rawJob, ticketRaw string, activeTTLSec, ticketTTLSec int) (int64, error)
	LLen(ctx context.Context, key string) (int64, error)
}

type goRedisEnqueueBackend struct {
	rdb *redis.Client
}

func (g goRedisEnqueueBackend) EnqueueAtomic(ctx context.Context, queueKey, activeIdxKey, ticketKey, slowIdxKey, jobID, jobType, rawJob, ticketRaw string, activeTTLSec, ticketTTLSec int) (int64, error) {
	return idempotentEnqueueScript.Run(
		ctx,
		g.rdb,
		[]string{queueKey, activeIdxKey, ticketKey, slowIdxKey},
		jobID, jobType, rawJob, ticketRaw, activeTTLSec, ticketTTLSec,
	).Int64()
}

func (g goRedisEnqueueBackend) LLen(ctx context.Context, key string) (int64, error) {
	return g.rdb.LLen(ctx, key).Result()
}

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
		loc = time.UTC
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
	redis   *redis.Client
	backend enqueueBackend
	loc     *time.Location
}

func NewEnqueuer(rdb *redis.Client, loc *time.Location) *Enqueuer {
	if loc == nil {
		loc = time.UTC
	}
	var b enqueueBackend
	if rdb != nil {
		b = goRedisEnqueueBackend{rdb: rdb}
	}
	return &Enqueuer{redis: rdb, backend: b, loc: loc}
}

func newEnqueuerWithBackend(b enqueueBackend, loc *time.Location) *Enqueuer {
	if loc == nil {
		loc = time.UTC
	}
	return &Enqueuer{backend: b, loc: loc}
}

func (e *Enqueuer) Enqueue(ctx context.Context, spec jobs.Spec) (Job, error) {
	if e == nil || e.backend == nil {
		return Job{}, fmt.Errorf("redis enqueuer backend not configured")
	}
	raw, job, err := Encode(spec.JobType, spec.Payload, e.loc, "")
	if err != nil {
		return Job{}, err
	}
	qGroup := jobs.GroupFor(job.Type)
	key := jobs.QueueKey(qGroup)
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
	idxKey := jobspec.ActiveIndexKey(qGroup)
	slowKey := ""
	if jobspec.SlowLLMJobTypes[job.Type] {
		slowKey = jobspec.SlowIndexKey(qGroup)
	}
	ticketKey := fmt.Sprintf(TicketKeyFmt, job.JobID)

	var execErr error
	backoffs := []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}
	for attempt := 0; attempt < 3; attempt++ {
		if _, execErr = e.backend.EnqueueAtomic(
			ctx,
			key,
			idxKey,
			ticketKey,
			slowKey,
			job.JobID,
			job.Type,
			raw,
			string(ticketRaw),
			ActiveIndexTTLSeconds,
			TicketTTLSeconds,
		); execErr == nil {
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
	if e == nil || e.backend == nil {
		return 0
	}
	var total int64
	for _, key := range []string{
		jobs.QueueKey(jobs.QueueMarket),
		jobs.QueueKey(jobs.QueueQuant),
		jobs.QueueKey(jobs.QueueLLM),
	} {
		n, err := e.backend.LLen(ctx, key)
		if err == nil {
			total += n
		}
	}
	return total
}
