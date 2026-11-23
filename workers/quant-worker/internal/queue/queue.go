package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

const (
	QueueKeyQuant    = "sfp:job:queue:quant"
	ClaimsKey        = "sfp:job:claims:quant"
	RunningKey       = "sfp:job:running"
	TicketTTLSeconds = 3600
	maxDeadLetters   = 1000
	group            = string(jobspec.QueueQuant)
)

type Job struct {
	Type       string                 `json:"type"`
	Payload    map[string]interface{} `json:"payload"`
	JobID      string                 `json:"jobId"`
	Queue      string                 `json:"queue"`
	EnqueuedAt string                 `json:"enqueuedAt"`
	Retries    int                    `json:"retries"`
}

type Handler func(ctx context.Context, job Job) (interface{}, error)

type redisQueueClient interface {
	RPopLPush(ctx context.Context, source, destination string) *redis.StringCmd
	LRem(ctx context.Context, key string, count int64, value interface{}) *redis.IntCmd
	LPush(ctx context.Context, key string, values ...interface{}) *redis.IntCmd
	LTrim(ctx context.Context, key string, start, stop int64) *redis.StatusCmd
	LRange(ctx context.Context, key string, start, stop int64) *redis.StringSliceCmd
	LLen(ctx context.Context, key string) *redis.IntCmd
	HSet(ctx context.Context, key string, values ...interface{}) *redis.IntCmd
	HDel(ctx context.Context, key string, fields ...string) *redis.IntCmd
	HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd
	SetEx(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd
}

type Consumer struct {
	redis             redisQueueClient
	handler           Handler
	visibilityTimeout time.Duration
	maxRetries        int
	pollInterval      time.Duration
	reclaimInterval   time.Duration
	logger            *slog.Logger

	inflight sync.Map // jobID -> struct{}; protected from recoverStale while running
}

func NewConsumer(rdb *redis.Client, handler Handler, visibility time.Duration, maxRetries int, poll, reclaim time.Duration, logger *slog.Logger) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}
	var rc redisQueueClient
	if rdb != nil {
		rc = rdb
	}
	return newConsumerWithClient(rc, handler, visibility, maxRetries, poll, reclaim, logger)
}

func newConsumerWithClient(rc redisQueueClient, handler Handler, visibility time.Duration, maxRetries int, poll, reclaim time.Duration, logger *slog.Logger) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Consumer{
		redis: rc, handler: handler, visibilityTimeout: visibility, maxRetries: maxRetries,
		pollInterval: poll, reclaimInterval: reclaim, logger: logger,
	}
}

func queueKey() string {
	if k := jobspec.QueueKey(jobspec.QueueQuant); k != "" {
		return k
	}
	return QueueKeyQuant
}

func processingKey() string { return fmt.Sprintf("sfp:job:processing:%s", group) }
func deadKey() string       { return fmt.Sprintf("sfp:job:dead:%s", group) }

// tradingJobTypes 会向券商下单，属于非幂等动作（R4）：失败或可见性超时后不自动重试，
// 直接进入死信队列由人工核对（下一个调度周期会重新评估，而不是重放本次任务）。
var tradingJobTypes = map[string]bool{
	"auto_trade_scan":  true,
	"daily_list_open":  true,
	"position_monitor": true,
}

func isRetryableJob(jobType string) bool {
	return !tradingJobTypes[jobType]
}

func isQuantJobType(jobType string) bool {
	return jobspec.KnownType(jobType) && jobspec.GroupFor(jobType) == jobspec.QueueQuant
}

func decode(raw string) (*Job, error) {
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return nil, err
	}
	if !isQuantJobType(job.Type) {
		return nil, fmt.Errorf("unknown job type: %s", job.Type)
	}
	if job.Payload == nil {
		job.Payload = map[string]interface{}{}
	}
	return &job, nil
}

func (c *Consumer) Run(ctx context.Context) error {
	c.logger.Info("quant worker consumer started", "queue", queueKey())
	c.goSafe("heartbeat", func() { c.heartbeat(ctx) })
	nextReclaim := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(nextReclaim) {
			if err := c.recoverStale(ctx); err != nil {
				c.logger.Warn("stale reclaim failed", "err", err)
			}
			nextReclaim = time.Now().Add(c.reclaimInterval)
		}
		raw, err := c.redis.RPopLPush(ctx, queueKey(), processingKey()).Result()
		if err == redis.Nil {
			if err := ctxutil.Sleep(ctx, c.pollInterval); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.logger.Warn("rpoplpush failed", "err", err)
			if err := ctxutil.Sleep(ctx, time.Second); err != nil {
				return err
			}
			continue
		}
		c.runOne(ctx, raw)
	}
}

func heartbeatInterval(visibility time.Duration) time.Duration {
	if visibility <= 0 {
		return 30 * time.Second
	}
	d := visibility / 3
	if d > 30*time.Second {
		return 30 * time.Second
	}
	if d < time.Second {
		return time.Second
	}
	return d
}

// heartbeat refreshes claim timestamps for active local jobs so recoverStale
// never reclaims a job that is still running in this process.
func (c *Consumer) heartbeat(ctx context.Context) {
	t := time.NewTicker(heartbeatInterval(c.visibilityTimeout))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := time.Now().Unix()
			c.inflight.Range(func(k, _ any) bool {
				jobID, _ := k.(string)
				if jobID != "" {
					_ = c.redis.HSet(ctx, ClaimsKey, jobID, now).Err()
				}
				return true
			})
		}
	}
}

func retryBackoff(retries int) time.Duration {
	if retries <= 0 {
		return time.Second
	}
	sec := 1 << (retries - 1) // 1s, 2s, 4s, 8s...
	if sec > 30 {
		sec = 30
	}
	return time.Duration(sec) * time.Second
}

func waitBackoff(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (c *Consumer) runOne(ctx context.Context, raw string) {
	job, err := decode(raw)
	if err != nil || job == nil {
		c.logger.Warn("dropping unparseable quant job", "err", err)
		_ = c.redis.LRem(ctx, processingKey(), 1, raw).Err()
		return
	}
	if job.JobID != "" {
		c.inflight.Store(job.JobID, struct{}{})
		defer c.inflight.Delete(job.JobID)
		_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, time.Now().Unix()).Err()
	}
	_ = c.redis.HSet(ctx, RunningKey, job.Type, time.Now().Format("2006-01-02 15:04:05")).Err()
	c.writeTicket(ctx, job, "running", "", nil)

	result, runErr := c.safeHandle(ctx, *job)

	// Use non-cancelled cleanup context so graceful shutdown finishes persisting
	// final state / requeue without stranding jobs in processing.
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	removed, remErr := c.redis.LRem(cleanCtx, processingKey(), 1, raw).Result()
	if job.JobID != "" {
		_ = c.redis.HDel(cleanCtx, ClaimsKey, job.JobID).Err()
	}
	_ = c.redis.HDel(cleanCtx, RunningKey, job.Type).Err()

	if runErr == nil {
		if job.JobID != "" {
			_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueQuant), job.JobID).Err()
		}
		c.writeTicket(cleanCtx, job, "done", "", result)
		c.logger.Info("job completed", "type", job.Type, "jobId", job.JobID)
		return
	}

	c.logger.Error("job failed", "type", job.Type, "jobId", job.JobID, "err", runErr)
	if remErr != nil || removed != 1 {
		// Already reclaimed or removed elsewhere; do not duplicate retry/dead-letter.
		c.logger.Warn("skipping requeue because processing entry already removed", "jobId", job.JobID, "removed", removed, "err", remErr)
		return
	}

	if jobspec.IsPermanent(runErr) {
		if job.JobID != "" {
			_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueQuant), job.JobID).Err()
		}
		c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
		c.logger.Warn("job skipped due to permanent error", "type", job.Type, "jobId", job.JobID, "err", runErr)
		return
	}

	retries := job.Retries + 1
	if retries <= c.maxRetries && isRetryableJob(job.Type) {
		job.Retries = retries
		c.writeTicket(cleanCtx, job, "retrying", runErr.Error(), nil)
		retryRaw, _ := json.Marshal(job)
		waitBackoff(ctx, retryBackoff(retries))
		// waitBackoff 期间 cleanCtx（5s 超时）必然已过期，重入队必须重新申请独立有界 context。
		pushCtx, pushCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = c.redis.LPush(pushCtx, queueKey(), retryRaw).Err()
		pushCancel()
		c.logger.Warn("job requeued with backoff", "type", job.Type, "jobId", job.JobID, "retries", retries)
		return
	}

	if job.JobID != "" {
		_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueQuant), job.JobID).Err()
	}
	c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
	c.pushDeadLetter(cleanCtx, job, runErr.Error())
	c.logger.Error("job dead-lettered", "type", job.Type, "jobId", job.JobID, "err", runErr)
}

// safeHandle 捕获任务 panic（R3），避免单个任务崩溃导致整个 worker 进程退出。
func (c *Consumer) safeHandle(ctx context.Context, job Job) (result interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			c.logger.Error("job panicked", "type", job.Type, "jobId", job.JobID, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			result = nil
			err = fmt.Errorf("job panic: %v", r)
		}
	}()
	return c.handler(ctx, job)
}

func (c *Consumer) pushDeadLetter(ctx context.Context, job *Job, errMsg string) {
	deadRaw, _ := json.Marshal(map[string]interface{}{
		"job":      job,
		"payload":  job.Payload,
		"error":    truncateStr(errMsg, 500),
		"retries":  job.Retries,
		"failedAt": time.Now().Format("2006-01-02 15:04:05"),
	})
	_ = c.redis.LPush(ctx, deadKey(), deadRaw).Err()
	_ = c.redis.LTrim(ctx, deadKey(), 0, maxDeadLetters-1).Err()
}

func (c *Consumer) writeTicket(ctx context.Context, job *Job, status, errText string, result interface{}) {
	if job.JobID == "" {
		return
	}
	ticket := map[string]interface{}{"accepted": true, "jobId": job.JobID, "type": job.Type, "queue": group, "status": status}
	if result != nil {
		ticket["resultPreview"] = truncateStr(fmt.Sprint(result), 240)
	}
	if errText != "" {
		ticket["error"] = truncateStr(errText, 500)
	}
	raw, _ := json.Marshal(ticket)
	_ = c.redis.SetEx(ctx, fmt.Sprintf("sfp:job:ticket:%s", job.JobID), raw, time.Duration(TicketTTLSeconds)*time.Second).Err()
}

func (c *Consumer) recoverStale(ctx context.Context) error {
	claims, err := c.redis.HGetAll(ctx, ClaimsKey).Result()
	if err != nil {
		return err
	}
	entries, err := c.redis.LRange(ctx, processingKey(), 0, -1).Result()
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	reclaimed := 0
	for _, raw := range entries {
		job, decErr := decode(raw)
		if decErr != nil || job == nil {
			_ = c.redis.LRem(ctx, processingKey(), 1, raw).Err()
			continue
		}
		if job.JobID != "" {
			if _, mine := c.inflight.Load(job.JobID); mine {
				continue
			}
		}
		claimedAtStr := claims[job.JobID]
		if strings.TrimSpace(claimedAtStr) == "" && job.JobID != "" {
			_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, now).Err()
			continue
		}
		if !isStaleClaim(claimedAtStr, now, c.visibilityTimeout) {
			continue
		}
		if c.requeueOrDead(ctx, raw, job, "可见性超时回收（进程无响应）") {
			reclaimed++
		}
	}
	if reclaimed > 0 {
		c.logger.Info("reclaimed stale processing jobs", "count", reclaimed)
	}
	return nil
}

func isStaleClaim(claimedAtStr string, now int64, visibility time.Duration) bool {
	if strings.TrimSpace(claimedAtStr) == "" {
		return true
	}
	var claimedAt int64
	if _, err := fmt.Sscan(claimedAtStr, &claimedAt); err != nil || claimedAt <= 0 {
		return true
	}
	return now-claimedAt > int64(visibility.Seconds())
}

func (c *Consumer) requeueOrDead(ctx context.Context, raw string, job *Job, reason string) bool {
	removed, err := c.redis.LRem(ctx, processingKey(), 1, raw).Result()
	if err != nil || removed != 1 {
		return false
	}
	if job.JobID != "" {
		_ = c.redis.HDel(ctx, ClaimsKey, job.JobID).Err()
	}
	_ = c.redis.HDel(ctx, RunningKey, job.Type).Err()

	next := job.Retries + 1
	if next > c.maxRetries || !isRetryableJob(job.Type) {
		c.writeTicket(ctx, job, "failed", reason, nil)
		c.pushDeadLetter(ctx, job, reason)
		c.logger.Error("stale job dead-lettered", "jobId", job.JobID, "type", job.Type, "retries", job.Retries, "error", reason)
		return true
	}
	job.Retries = next
	c.writeTicket(ctx, job, "retrying", reason, nil)
	retryRaw, _ := json.Marshal(job)
	_ = c.redis.LPush(ctx, queueKey(), retryRaw).Err()
	c.logger.Warn("stale job requeued", "jobId", job.JobID, "type", job.Type, "retries", job.Retries, "error", reason)
	return true
}

func (c *Consumer) QueueDepth(ctx context.Context) int64 {
	n, err := c.redis.LLen(ctx, queueKey()).Result()
	if err != nil {
		return 0
	}
	return n
}

func (c *Consumer) DeadLetterDepth(ctx context.Context) int64 {
	n, err := c.redis.LLen(ctx, deadKey()).Result()
	if err != nil {
		return 0
	}
	return n
}

func Encode(jobType string, payload map[string]interface{}) (string, error) {
	if !isQuantJobType(jobType) {
		return "", fmt.Errorf("unknown job type: %s", jobType)
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}
	job := Job{
		Type: jobType, Payload: payload,
		JobID: strings.ReplaceAll(uuid.NewString(), "-", ""), Queue: group,
		EnqueuedAt: time.Now().Format("2006-01-02 15:04:05"),
	}
	raw, err := json.Marshal(job)
	return string(raw), err
}

func (c *Consumer) goSafe(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				c.logger.Error("worker goroutine panic recovered", "name", name, "panic", r, "stack", string(debug.Stack()))
			}
		}()
		fn()
	}()
}

func truncateStr(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}
