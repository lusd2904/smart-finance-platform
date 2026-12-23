package queue

import (
	"context"
	"encoding/json"
	"errors"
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
	RunningKey       = "sfp:job:running:quant"
	TicketTTLSeconds = 3600
	maxDeadLetters   = 1000
	slowLaneBuffer   = 32
	group            = string(jobspec.QueueQuant)
)

type Job struct {
	Type       string                 `json:"type"`
	Payload    map[string]interface{} `json:"payload"`
	JobID      string                 `json:"jobId"`
	Queue      string                 `json:"queue"`
	EnqueuedAt string                 `json:"enqueuedAt"`
	Retries    int                    `json:"retries"`
	NotBefore  int64                  `json:"notBefore,omitempty"`
}

type Handler func(ctx context.Context, job Job) (interface{}, error)

type panicError struct {
	err error
}

func (e *panicError) Error() string { return e.err.Error() }
func (e *panicError) Unwrap() error { return e.err }

var (
	popClaimScript = redis.NewScript(`
local v = redis.call("RPOPLPUSH", KEYS[1], KEYS[2])
if v then
	local ok, job = pcall(cjson.decode, v)
	if ok and type(job) == "table" and job["jobId"] ~= nil and job["jobId"] ~= "" then
		redis.call("HSET", KEYS[3], tostring(job["jobId"]), ARGV[1])
	end
end
return v
`)
	requeueProcessingScript = redis.NewScript(`
local n = redis.call("LREM", KEYS[1], 1, ARGV[1])
if n == 1 then
	if ARGV[3] ~= "" then
		redis.call("HDEL", KEYS[3], ARGV[3])
	end
	redis.call("LPUSH", KEYS[2], ARGV[2])
end
return n
`)
)

type redisQueueClient interface {
	PopClaim(ctx context.Context, src, dst, claimsKey string, nowUnix int64) (string, error)
	RequeueFromProcessing(ctx context.Context, procKey, queueKey, claimsKey, oldRaw, newRaw, jobID string) (int64, error)
	LRem(ctx context.Context, key string, count int64, value interface{}) *redis.IntCmd
	LPush(ctx context.Context, key string, values ...interface{}) *redis.IntCmd
	LTrim(ctx context.Context, key string, start, stop int64) *redis.StatusCmd
	LRange(ctx context.Context, key string, start, stop int64) *redis.StringSliceCmd
	LLen(ctx context.Context, key string) *redis.IntCmd
	HSet(ctx context.Context, key string, values ...interface{}) *redis.IntCmd
	HDel(ctx context.Context, key string, fields ...string) *redis.IntCmd
	HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd
	Get(ctx context.Context, key string) *redis.StringCmd
	SetEx(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd
}

type goQueueRedis struct {
	rdb *redis.Client
}

func (g goQueueRedis) PopClaim(ctx context.Context, src, dst, claimsKey string, nowUnix int64) (string, error) {
	return popClaimScript.Run(ctx, g.rdb, []string{src, dst, claimsKey}, nowUnix).Text()
}

func (g goQueueRedis) RequeueFromProcessing(ctx context.Context, procKey, queueKey, claimsKey, oldRaw, newRaw, jobID string) (int64, error) {
	return requeueProcessingScript.Run(ctx, g.rdb, []string{procKey, queueKey, claimsKey}, oldRaw, newRaw, jobID).Int64()
}

func (g goQueueRedis) LRem(ctx context.Context, key string, count int64, value interface{}) *redis.IntCmd {
	return g.rdb.LRem(ctx, key, count, value)
}
func (g goQueueRedis) LPush(ctx context.Context, key string, values ...interface{}) *redis.IntCmd {
	return g.rdb.LPush(ctx, key, values...)
}
func (g goQueueRedis) LTrim(ctx context.Context, key string, start, stop int64) *redis.StatusCmd {
	return g.rdb.LTrim(ctx, key, start, stop)
}
func (g goQueueRedis) LRange(ctx context.Context, key string, start, stop int64) *redis.StringSliceCmd {
	return g.rdb.LRange(ctx, key, start, stop)
}
func (g goQueueRedis) LLen(ctx context.Context, key string) *redis.IntCmd {
	return g.rdb.LLen(ctx, key)
}
func (g goQueueRedis) HSet(ctx context.Context, key string, values ...interface{}) *redis.IntCmd {
	return g.rdb.HSet(ctx, key, values...)
}
func (g goQueueRedis) HDel(ctx context.Context, key string, fields ...string) *redis.IntCmd {
	return g.rdb.HDel(ctx, key, fields...)
}
func (g goQueueRedis) HGetAll(ctx context.Context, key string) *redis.MapStringStringCmd {
	return g.rdb.HGetAll(ctx, key)
}
func (g goQueueRedis) Get(ctx context.Context, key string) *redis.StringCmd {
	return g.rdb.Get(ctx, key)
}
func (g goQueueRedis) SetEx(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	return g.rdb.SetEx(ctx, key, value, expiration)
}

type Consumer struct {
	redis             redisQueueClient
	handler           Handler
	visibilityTimeout time.Duration
	maxRetries        int
	pollInterval      time.Duration
	reclaimInterval   time.Duration
	logger            *slog.Logger

	slow     chan string // dedicated slow lane for factor_scan / factor_qc / strategy_run / daily_list_scan
	inflight sync.Map    // jobID -> struct{}; protected from recoverStale while running or queued in slow lane
}

func NewConsumer(rdb *redis.Client, handler Handler, visibility time.Duration, maxRetries int, poll, reclaim time.Duration, logger *slog.Logger) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}
	var rc redisQueueClient
	if rdb != nil {
		rc = goQueueRedis{rdb: rdb}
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
		slow: make(chan string, slowLaneBuffer),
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
func ticketKey(jobID string) string {
	return fmt.Sprintf("sfp:job:ticket:%s", jobID)
}

// tradingJobTypes 会向券商下单，属于非幂等动作（R4）：失败或可见性超时后不自动重试，
// 直接进入死信队列由人工核对（下一个调度周期会重新评估，而不是重放本次任务）。
var tradingJobTypes = map[string]bool{
	"auto_trade_scan":  true,
	"daily_list_open":  true,
	"position_monitor": true,
}

// fastLaneJobTypes 属于交易/风控/对账快车道，绝不被重计算扫描任务阻塞。
var fastLaneJobTypes = map[string]bool{
	"position_monitor":         true,
	"reconcile_unknown_orders": true,
	"auto_trade_scan":          true,
	"daily_list_open":          true,
	"indicator_refresh":        true,
}

// slowLaneJobTypes 属于量化扫描/质检/策略重计算慢车道，在独立 goroutine 中串行执行，
// 防止耗时扫描卡死持仓止损（position_monitor）与异常单对账（reconcile_unknown_orders）。
var slowLaneJobTypes = map[string]bool{
	"factor_scan":     true,
	"factor_qc":       true,
	"strategy_run":    true,
	"daily_list_scan": true,
}

func IsFastLaneJob(jobType string) bool {
	return fastLaneJobTypes[jobType]
}

func IsSlowLaneJob(jobType string) bool {
	return slowLaneJobTypes[jobType]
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
	c.logger.Info("quant worker consumer started", "queue", queueKey(), "slowLane", true)
	var wg sync.WaitGroup
	c.goSafe(&wg, "slowLane", func() { c.slowLane(ctx) })
	c.goSafe(&wg, "heartbeat", func() { c.heartbeat(ctx) })
	defer wg.Wait()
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
		raw, err := c.redis.PopClaim(ctx, queueKey(), processingKey(), ClaimsKey, time.Now().Unix())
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
		job, derr := decode(raw)
		if derr != nil || job == nil {
			c.runOne(ctx, raw)
			continue
		}
		if rem := job.NotBefore - time.Now().UnixMilli(); rem > 0 {
			_, _ = c.redis.RequeueFromProcessing(ctx, processingKey(), queueKey(), ClaimsKey, raw, raw, job.JobID)
			sleep := c.pollInterval
			if d := time.Duration(rem) * time.Millisecond; d < sleep {
				sleep = d
			}
			if sleep > 0 {
				if err := ctxutil.Sleep(ctx, sleep); err != nil {
					return err
				}
			}
			continue
		}
		if IsSlowLaneJob(job.Type) {
			if job.JobID != "" {
				c.inflight.Store(job.JobID, struct{}{})
				_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, time.Now().Unix()).Err()
			}
			select {
			case c.slow <- raw:
				c.logger.Info("quant job dispatched to slow lane", "type", job.Type, "jobId", job.JobID)
				continue
			default:
				// Slow lane buffer full: requeue back to queue tail rather than blocking the trading fast lane.
				if job.JobID != "" {
					c.inflight.Delete(job.JobID)
				}
				_, _ = c.redis.RequeueFromProcessing(ctx, processingKey(), queueKey(), ClaimsKey, raw, raw, job.JobID)
				c.logger.Warn("quant slow lane full, requeued scan job to protect fast lane", "type", job.Type, "jobId", job.JobID)
				if err := ctxutil.Sleep(ctx, c.pollInterval); err != nil {
					return err
				}
				continue
			}
		}
		c.runOne(ctx, raw)
	}
}

// slowLane executes heavy scan/QC/strategy jobs sequentially in arrival order
// without starving position_monitor / reconcile_unknown_orders / auto_trade_scan.
func (c *Consumer) slowLane(ctx context.Context) {
	defer c.drainSlowLane()
	for {
		select {
		case <-ctx.Done():
			return
		case raw := <-c.slow:
			c.runOne(ctx, raw)
		}
	}
}

func (c *Consumer) drainSlowLane() {
	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		select {
		case raw := <-c.slow:
			jid, _ := extractRawMeta(raw)
			_, _ = c.redis.RequeueFromProcessing(drainCtx, processingKey(), queueKey(), ClaimsKey, raw, raw, jid)
			if jid != "" {
				c.inflight.Delete(jid)
			}
		default:
			return
		}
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
// never reclaims a job that is still running in this process or queued in slowLane.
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

func extractRawMeta(raw string) (jobID, jobType string) {
	var partial struct {
		JobID string `json:"jobId"`
		Type  string `json:"type"`
	}
	_ = json.Unmarshal([]byte(raw), &partial)
	return strings.TrimSpace(partial.JobID), strings.TrimSpace(partial.Type)
}

func (c *Consumer) handleDecodeFailure(ctx context.Context, raw string, decErr error) {
	errMsg := "unparseable quant job"
	if decErr != nil {
		errMsg = decErr.Error()
	}
	badID, badType := extractRawMeta(raw)
	c.logger.Error("unparseable quant job dead-lettered", "jobId", badID, "type", badType, "err", errMsg)
	removed, remErr := c.redis.LRem(ctx, processingKey(), 1, raw).Result()
	if badID != "" {
		c.inflight.Delete(badID)
		_ = c.redis.HDel(ctx, ClaimsKey, badID).Err()
		_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueQuant), badID).Err()
		c.writeTicket(ctx, &Job{JobID: badID, Type: badType, Queue: group}, "failed", errMsg, nil)
	}
	if remErr == nil && removed == 1 {
		c.pushRawDeadLetter(ctx, raw, badID, badType, errMsg)
	}
}

func (c *Consumer) runOne(ctx context.Context, raw string) {
	job, err := decode(raw)
	if err != nil || job == nil {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		c.handleDecodeFailure(cleanCtx, raw, err)
		cancel()
		return
	}
	if job.JobID != "" {
		c.inflight.Store(job.JobID, struct{}{})
		defer c.inflight.Delete(job.JobID)
		_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, time.Now().Unix()).Err()
	}
	_ = c.redis.HSet(ctx, RunningKey, job.Type, time.Now().Format("2006-01-02 15:04:05")).Err()
	c.writeTicket(ctx, job, "running", "", nil)

	jobTimeout := 30 * time.Minute
	if tradingJobTypes[job.Type] || job.Type == "reconcile_unknown_orders" {
		jobTimeout = 15 * time.Minute
	}
	jobCtx, jobCancel := context.WithTimeout(ctx, jobTimeout)
	result, runErr := c.safeHandle(jobCtx, *job)
	jobCancel()

	// Use non-cancelled cleanup context so graceful shutdown finishes persisting
	// final state / requeue without stranding jobs in processing.
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	var pe *panicError
	isPanic := errors.As(runErr, &pe)

	if runErr != nil && !jobspec.IsPermanent(runErr) && !isPanic {
		retries := job.Retries + 1
		if retries <= c.maxRetries && isRetryableJob(job.Type) {
			job.Retries = retries
			job.NotBefore = time.Now().Add(retryBackoff(retries)).UnixMilli()
			retryRaw, _ := json.Marshal(job)
			moved, rqErr := c.redis.RequeueFromProcessing(cleanCtx, processingKey(), queueKey(), ClaimsKey, raw, string(retryRaw), job.JobID)
			_ = c.redis.HDel(cleanCtx, RunningKey, job.Type).Err()
			if rqErr != nil {
				c.logger.Error("atomic retry requeue failed", "type", job.Type, "jobId", job.JobID, "err", rqErr)
				if job.JobID != "" {
					_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueQuant), job.JobID).Err()
				}
				c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
				return
			}
			if moved != 1 {
				c.logger.Warn("skipping requeue because processing entry already removed", "jobId", job.JobID, "removed", moved)
				return
			}
			c.writeTicket(cleanCtx, job, "retrying", runErr.Error(), nil)
			c.logger.Warn("job requeued with non-blocking backoff", "type", job.Type, "jobId", job.JobID, "retries", retries)
			return
		}
	}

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

	if jobspec.IsPermanent(runErr) && !isPanic {
		if job.JobID != "" {
			_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueQuant), job.JobID).Err()
		}
		c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
		c.logger.Warn("job skipped due to permanent error", "type", job.Type, "jobId", job.JobID, "err", runErr)
		return
	}

	if job.JobID != "" {
		_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueQuant), job.JobID).Err()
	}
	c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
	c.pushDeadLetter(cleanCtx, job, runErr.Error())
	c.logger.Error("job dead-lettered", "type", job.Type, "jobId", job.JobID, "panic", isPanic, "err", runErr)
}

// safeHandle 捕获任务 panic（R3 / D4-11），转为不可重试的 panicError，由 runOne 置 ticket 为 failed 并写入 DLQ。
func (c *Consumer) safeHandle(ctx context.Context, job Job) (result interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			c.logger.Error("job panicked", "type", job.Type, "jobId", job.JobID, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			result = nil
			err = &panicError{err: fmt.Errorf("job panic: %v", r)}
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

func (c *Consumer) pushRawDeadLetter(ctx context.Context, raw, jobID, jobType, errMsg string) {
	deadRaw, _ := json.Marshal(map[string]interface{}{
		"raw":      truncateStr(raw, 2000),
		"jobId":    jobID,
		"type":     jobType,
		"error":    truncateStr(errMsg, 500),
		"failedAt": time.Now().Format("2006-01-02 15:04:05"),
	})
	_ = c.redis.LPush(ctx, deadKey(), deadRaw).Err()
	_ = c.redis.LTrim(ctx, deadKey(), 0, maxDeadLetters-1).Err()
}

func toJobspecJob(job *Job) *jobspec.Job {
	if job == nil {
		return nil
	}
	return &jobspec.Job{
		Type:       job.Type,
		Payload:    job.Payload,
		JobID:      job.JobID,
		Queue:      group,
		EnqueuedAt: job.EnqueuedAt,
		Retries:    job.Retries,
		NotBefore:  job.NotBefore,
	}
}

func (c *Consumer) writeTicket(ctx context.Context, job *Job, status, errText string, result interface{}) {
	if job == nil || job.JobID == "" || c.redis == nil {
		return
	}
	key := ticketKey(job.JobID)
	existingUserID := ""
	if prevRaw, err := c.redis.Get(ctx, key).Result(); err == nil && strings.TrimSpace(prevRaw) != "" {
		existingUserID = jobspec.ExtractTicketUserID(prevRaw)
	}
	ticket := jobspec.BuildTicketPayload(toJobspecJob(job), status, errText, result, existingUserID)
	if ticket == nil {
		return
	}
	raw, err := json.Marshal(ticket)
	if err != nil {
		return
	}
	_ = c.redis.SetEx(ctx, key, raw, time.Duration(TicketTTLSeconds)*time.Second).Err()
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
			c.handleDecodeFailure(ctx, raw, decErr)
			reclaimed++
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
		if job.JobID != "" {
			_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueQuant), job.JobID).Err()
		}
		c.writeTicket(ctx, job, "failed", reason, nil)
		c.pushDeadLetter(ctx, job, reason)
		c.logger.Error("stale job dead-lettered", "jobId", job.JobID, "type", job.Type, "retries", job.Retries, "error", reason)
		return true
	}
	job.Retries = next
	job.NotBefore = time.Now().Add(retryBackoff(next)).UnixMilli()
	retryRaw, _ := json.Marshal(job)
	if err := c.redis.LPush(ctx, queueKey(), retryRaw).Err(); err != nil {
		c.logger.Error("stale job requeue push failed", "jobId", job.JobID, "type", job.Type, "err", err)
		return true
	}
	c.writeTicket(ctx, job, "retrying", reason, nil)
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

func (c *Consumer) goSafe(wg *sync.WaitGroup, name string, fn func()) {
	wg.Add(1)
	go func() {
		defer wg.Done()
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
