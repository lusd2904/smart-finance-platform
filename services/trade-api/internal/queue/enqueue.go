package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

const (
	ticketKeyFmt     = "sfp:job:ticket:%s"
	ticketTTLSeconds = 3600
	timeLayout       = "2006-01-02 15:04:05"
)

type Enqueuer struct {
	redis *redis.Client
	loc   *time.Location
}

func NewEnqueuer(rdb *redis.Client) *Enqueuer {
	return &Enqueuer{redis: rdb, loc: time.Local}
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

func (e *Enqueuer) Submit(ctx context.Context, jobType string, payload map[string]any) (*Ticket, error) {
	if !jobspec.KnownType(jobType) {
		return nil, fmt.Errorf("unknown job type: %s", jobType)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	qName := jobspec.GroupFor(jobType)
	queueKey := jobspec.QueueKey(qName)
	jobID := strings.ReplaceAll(uuid.NewString(), "-", "")
	now := time.Now().In(e.loc).Format(timeLayout)
	job := Job{
		Type: jobType, Payload: payload, JobID: jobID,
		Queue: string(qName), EnqueuedAt: now,
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return nil, err
	}
	ticket := &Ticket{
		Accepted: true, JobID: jobID, Type: jobType,
		Queue: string(qName), Status: "queued", EnqueuedAt: now,
	}
	ticketRaw, err := json.Marshal(ticket)
	if err != nil {
		return nil, err
	}
	pipe := e.redis.TxPipeline()
	pipe.LPush(ctx, queueKey, string(raw))
	if idxKey := jobspec.ActiveIndexKey(qName); idxKey != "" {
		pipe.HSet(ctx, idxKey, jobID, jobType)
		pipe.Expire(ctx, idxKey, 48*time.Hour)
	}
	if jobspec.SlowLLMJobTypes[jobType] {
		if slowKey := jobspec.SlowIndexKey(qName); slowKey != "" {
			pipe.HSet(ctx, slowKey, jobID, string(raw))
			pipe.Expire(ctx, slowKey, 48*time.Hour)
		}
	}
	pipe.Set(ctx, fmt.Sprintf(ticketKeyFmt, jobID), ticketRaw, ticketTTLSeconds*time.Second)
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	return ticket, nil
}
