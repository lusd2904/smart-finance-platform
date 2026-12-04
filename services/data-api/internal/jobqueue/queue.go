package jobqueue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

const TicketTTLSeconds = 3600

var (
	QueueMarket = jobspec.QueueKey(jobspec.QueueMarket)
	QueueQuant  = jobspec.QueueKey(jobspec.QueueQuant)
	QueueLLM    = jobspec.QueueKey(jobspec.QueueLLM)
)

var QueueKeys = map[string]string{
	string(jobspec.QueueMarket): QueueMarket,
	string(jobspec.QueueQuant):  QueueQuant,
	string(jobspec.QueueLLM):    QueueLLM,
}

var JobGroups map[string]string
var KnownJobs map[string]struct{}

func init() {
	JobGroups = make(map[string]string, len(jobspec.JobGroups))
	KnownJobs = make(map[string]struct{}, len(jobspec.JobGroups))
	for k, v := range jobspec.JobGroups {
		JobGroups[k] = string(v)
		KnownJobs[k] = struct{}{}
	}
}

type Queue struct {
	rdb *redis.Client
}

func New(rdb *redis.Client) *Queue {
	return &Queue{rdb: rdb}
}

func GroupFor(jobType string) string {
	return string(jobspec.GroupFor(jobType))
}

func QueueKeyFor(jobType string) string {
	key := jobspec.QueueKey(jobspec.GroupFor(jobType))
	if key == "" {
		return QueueMarket
	}
	return key
}

func ticketKey(jobID string) string {
	return "sfp:job:ticket:" + jobID
}

type Job struct {
	Type       string                 `json:"type"`
	Payload    map[string]interface{} `json:"payload"`
	JobID      string                 `json:"jobId"`
	Queue      string                 `json:"queue"`
	EnqueuedAt string                 `json:"enqueuedAt"`
	Retries    int                    `json:"retries,omitempty"`
}

func Encode(jobType string, payload map[string]interface{}, jobID string) (string, error) {
	jobType = strings.TrimSpace(jobType)
	if !jobspec.KnownType(jobType) {
		return "", fmt.Errorf("未知任务类型: %s", jobType)
	}
	if jobID == "" {
		jobID = newJobID()
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}
	job := Job{
		Type:       jobType,
		Payload:    payload,
		JobID:      jobID,
		Queue:      GroupFor(jobType),
		EnqueuedAt: time.Now().Format("2006-01-02 15:04:05"),
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func Decode(raw string) (*Job, error) {
	if raw == "" {
		return nil, nil
	}
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return nil, err
	}
	if !jobspec.KnownType(job.Type) {
		return nil, errors.New("unknown job type")
	}
	return &job, nil
}

func TicketView(job *Job, status string) map[string]interface{} {
	if job == nil {
		return nil
	}
	view := map[string]interface{}{
		"accepted":   true,
		"jobId":      job.JobID,
		"type":       job.Type,
		"queue":      firstNonEmpty(job.Queue, GroupFor(job.Type)),
		"status":     status,
		"enqueuedAt": job.EnqueuedAt,
	}
	for _, key := range []string{"userId", "ownerUserId"} {
		if uid := ticketUserID(job.Payload[key]); uid > 0 {
			view["userId"] = uid
			break
		}
	}
	return view
}

func ticketUserID(v interface{}) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

func (q *Queue) Submit(ctx context.Context, jobType string, payload map[string]interface{}) (map[string]interface{}, error) {
	if q.rdb == nil {
		return nil, errors.New("redis unavailable")
	}
	jobID := newJobID()
	raw, err := Encode(jobType, payload, jobID)
	if err != nil {
		return nil, err
	}
	job, err := Decode(raw)
	if err != nil {
		return nil, err
	}
	ticket := TicketView(job, "queued")
	ticketRaw, err := json.Marshal(ticket)
	if err != nil {
		return nil, err
	}
	qGroup := jobspec.GroupFor(jobType)
	pipe := q.rdb.Pipeline()
	pipe.LPush(ctx, QueueKeyFor(jobType), raw)
	if idxKey := jobspec.ActiveIndexKey(qGroup); idxKey != "" {
		pipe.HSet(ctx, idxKey, jobID, jobType)
		pipe.Expire(ctx, idxKey, 48*time.Hour)
	}
	if jobspec.SlowLLMJobTypes[jobType] {
		if slowKey := jobspec.SlowIndexKey(qGroup); slowKey != "" {
			pipe.HSet(ctx, slowKey, jobID, raw)
			pipe.Expire(ctx, slowKey, 48*time.Hour)
		}
	}
	pipe.SetEx(ctx, ticketKey(jobID), string(ticketRaw), TicketTTLSeconds*time.Second)
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	return ticket, nil
}

func (q *Queue) GetTicket(ctx context.Context, jobID string) (map[string]interface{}, error) {
	if q.rdb == nil || jobID == "" {
		return nil, nil
	}
	raw, err := q.rdb.Get(ctx, ticketKey(jobID)).Result()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ticket map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &ticket); err != nil {
		return nil, fmt.Errorf("decode job ticket %s: %w", jobID, err)
	}
	return ticket, nil
}

func newJobID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
