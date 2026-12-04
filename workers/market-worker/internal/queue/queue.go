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
	QueueKeyMarket   = "sfp:job:queue:market"
	ClaimsKey        = "sfp:job:claims"
	RunningKey       = "sfp:job:running:market"
	TicketTTLSeconds = 3600
	ProcessingKeyFmt = "sfp:job:processing:%s"
	DeadKeyFmt       = "sfp:job:dead:%s"
	TicketKeyFmt     = "sfp:job:ticket:%s"
	maxDeadLetters   = 1000
	group            = string(jobspec.QueueMarket)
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

// slowJobTypes run in a separate in-process lane so a long backfill
// (e.g. a 52-day eod_kline_sync, ~1.5h) cannot starve the 5-minute
// heat snapshots and other short jobs that share the market queue.
var slowJobTypes = map[string]bool{
	"eod_kline_sync":         true,
	"klines_slow":            true,
	"listings_sync":          true,
	"symbol_detail_snapshot": true,
	"split_adjust":           true,
}

const slowLaneBuffer = 32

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
	SetEx(ctx context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd
}

type goQueueRedis struct {
	rdb *redis.Client
}

func (g goQueueRedis) PopClaim(ctx context.Context, src, dst, claimsKey string, nowUnix int64) (string, error) {
	return popClaimScript.Run(ctx, g.rdb, []string{src, dst, claimsKey}, nowUnix).Text()
}

func (g goQueueRedis) RequeueFromProcessing(ctx context.Context, procKey, qKey, claimsKey, oldRaw, newRaw, jobID string) (int64, error) {
	return requeueProcessingScript.Run(ctx, g.rdb, []string{procKey, qKey, claimsKey}, oldRaw, newRaw, jobID).Int64()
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

	slow     chan string
	inflight sync.Map // jobID -> struct{}; claims heart-beaten, never reclaimed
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
		redis:             rc,
		handler:           handler,
		visibilityTimeout: visibility,
		maxRetries:        maxRetries,
		pollInterval:      poll,
		reclaimInterval:   reclaim,
		logger:            logger,
		slow:              make(chan string, slowLaneBuffer),
	}
}

func queueKey() string {
	if k := jobspec.QueueKey(jobspec.QueueMarket); k != "" {
		return k
	}
	return QueueKeyMarket
}

func isMarketJobType(jobType string) bool {
	return jobspec.KnownType(jobType) && jobspec.GroupFor(jobType) == jobspec.QueueMarket
}

func Decode(raw string) (*Job, error) {
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return nil, err
	}
	if !isMarketJobType(job.Type) {
		return nil, fmt.Errorf("unknown job type: %s", job.Type)
	}
	if job.Payload == nil {
		job.Payload = map[string]interface{}{}
	}
	return &job, nil
}

func Encode(jobType string, payload map[string]interface{}) (string, error) {
	if !isMarketJobType(jobType) {
		return "", fmt.Errorf("unknown job type: %s", jobType)
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}
	job := Job{
		Type:       jobType,
		Payload:    payload,
		JobID:      strings.ReplaceAll(uuid.NewString(), "-", ""),
		Queue:      group,
		EnqueuedAt: time.Now().Format("2006-01-02 15:04:05"),
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (c *Consumer) Run(ctx context.Context) error {
	c.logger.Info("market worker consumer started", "queue", queueKey(), "slowLane", true)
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
		if job, derr := Decode(raw); derr == nil && job != nil {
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
			if slowJobTypes[job.Type] {
				if job.JobID != "" {
					c.inflight.Store(job.JobID, struct{}{})
					_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, time.Now().Unix()).Err()
				}
				select {
				case c.slow <- raw:
					c.logger.Info("job dispatched to slow lane", "type", job.Type, "jobId", job.JobID)
					continue
				default:
					// lane buffer full: fall back to inline execution below
					if job.JobID != "" {
						c.inflight.Delete(job.JobID)
					}
				}
			}
		}
		c.runOne(ctx, raw, true)
	}
}

// slowLane runs long jobs one at a time, in arrival order.
func (c *Consumer) slowLane(ctx context.Context) {
	defer c.drainSlowLane()
	for {
		select {
		case <-ctx.Done():
			return
		case raw := <-c.slow:
			c.runOne(ctx, raw, false)
			if job, err := Decode(raw); err == nil && job != nil && job.JobID != "" {
				c.inflight.Delete(job.JobID)
			}
		}
	}
}

func (c *Consumer) drainSlowLane() {
	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		select {
		case raw := <-c.slow:
			var jid string
			if job, err := Decode(raw); err == nil && job != nil {
				jid = job.JobID
			}
			_, _ = c.redis.RequeueFromProcessing(drainCtx, processingKey(), queueKey(), ClaimsKey, raw, raw, jid)
			if jid != "" {
				c.inflight.Delete(jid)
			}
		default:
			return
		}
	}
}

// heartbeat refreshes the claim timestamp of jobs owned by this process so
// recoverStale never re-queues a job that is still running or waiting in the
// slow lane. If the process dies, heartbeats stop and the normal visibility
// timeout reclaims them.
func (c *Consumer) heartbeat(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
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

// safeHandle 捕获任务 panic（R3），转为永久失败，避免整个 worker 进程退出。
func (c *Consumer) safeHandle(ctx context.Context, job Job) (result interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			c.logger.Error("job panicked", "type", job.Type, "jobId", job.JobID, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			result = nil
			err = jobspec.Permanent(fmt.Errorf("job panic: %v", r))
		}
	}()
	return c.handler(ctx, job)
}

func processingKey() string {
	return fmt.Sprintf(ProcessingKeyFmt, group)
}

func deadKey() string {
	return fmt.Sprintf(DeadKeyFmt, group)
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

func extractRawJobID(raw string) string {
	var partial struct {
		JobID string `json:"jobId"`
	}
	_ = json.Unmarshal([]byte(raw), &partial)
	return strings.TrimSpace(partial.JobID)
}

func (c *Consumer) runOne(ctx context.Context, raw string, manageInflight bool) {
	job, err := Decode(raw)
	if err != nil || job == nil {
		c.logger.Warn("dropping unparseable job", "err", err)
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = c.redis.LRem(cleanCtx, processingKey(), 1, raw).Err()
		if badID := extractRawJobID(raw); badID != "" {
			_ = c.redis.HDel(cleanCtx, ClaimsKey, badID).Err()
			_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueMarket), badID).Err()
		}
		cancel()
		return
	}
	if job.JobID != "" {
		if manageInflight {
			c.inflight.Store(job.JobID, struct{}{})
			defer c.inflight.Delete(job.JobID)
		}
		_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, time.Now().Unix()).Err()
	}
	_ = c.redis.HSet(ctx, RunningKey, job.Type, time.Now().Format("2006-01-02 15:04:05")).Err()
	c.writeTicket(ctx, job, "running", "", nil)

	jobTimeout := 20 * time.Minute
	if slowJobTypes[job.Type] {
		jobTimeout = 2 * time.Hour
	}
	jobCtx, jobCancel := context.WithTimeout(ctx, jobTimeout)
	result, runErr := c.safeHandle(jobCtx, *job)
	jobCancel()

	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	if runErr != nil && !jobspec.IsPermanent(runErr) {
		retries := job.Retries + 1
		if retries <= c.maxRetries {
			job.Retries = retries
			job.NotBefore = time.Now().Add(retryBackoff(retries)).UnixMilli()
			retryRaw, _ := json.Marshal(job)
			moved, rqErr := c.redis.RequeueFromProcessing(cleanCtx, processingKey(), queueKey(), ClaimsKey, raw, string(retryRaw), job.JobID)
			_ = c.redis.HDel(cleanCtx, RunningKey, job.Type).Err()
			if rqErr != nil {
				c.logger.Error("atomic retry requeue failed", "type", job.Type, "jobId", job.JobID, "err", rqErr)
				if job.JobID != "" {
					_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueMarket), job.JobID).Err()
				}
				c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
				return
			}
			if moved != 1 {
				c.logger.Warn("skipping requeue because processing entry already removed", "type", job.Type, "jobId", job.JobID, "removed", moved)
				return
			}
			c.writeTicket(cleanCtx, job, "retrying", runErr.Error(), nil)
			c.logger.Warn("job will retry", "type", job.Type, "jobId", job.JobID, "retries", retries, "err", runErr)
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
			_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueMarket), job.JobID).Err()
		}
		c.writeTicket(cleanCtx, job, "done", "", result)
		c.logger.Info("job completed", "type", job.Type, "jobId", job.JobID)
		return
	}

	if remErr != nil || removed != 1 {
		c.logger.Warn("skipping dead-letter because processing entry already removed", "type", job.Type, "jobId", job.JobID, "removed", removed, "err", remErr)
		return
	}

	if jobspec.IsPermanent(runErr) {
		if job.JobID != "" {
			_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueMarket), job.JobID).Err()
		}
		c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
		c.logger.Warn("job skipped due to permanent error", "type", job.Type, "jobId", job.JobID, "err", runErr)
		return
	}

	if job.JobID != "" {
		_ = c.redis.HDel(cleanCtx, jobspec.ActiveIndexKey(jobspec.QueueMarket), job.JobID).Err()
	}
	c.writeTicket(cleanCtx, job, "failed", runErr.Error(), nil)
	c.pushDeadLetter(cleanCtx, job, runErr.Error())
	c.logger.Error("job dead-lettered", "type", job.Type, "jobId", job.JobID, "err", runErr)
}

func (c *Consumer) pushDeadLetter(ctx context.Context, job *Job, errText string) {
	dead := map[string]interface{}{
		"job":      job,
		"payload":  job.Payload,
		"error":    truncate(errText, 500),
		"retries":  job.Retries,
		"failedAt": time.Now().Format("2006-01-02 15:04:05"),
	}
	deadRaw, _ := json.Marshal(dead)
	_ = c.redis.LPush(ctx, deadKey(), deadRaw).Err()
	_ = c.redis.LTrim(ctx, deadKey(), 0, maxDeadLetters-1).Err()
}

func (c *Consumer) writeTicket(ctx context.Context, job *Job, status, errText string, result interface{}) {
	if job.JobID == "" {
		return
	}
	ticket := map[string]interface{}{
		"accepted":   true,
		"jobId":      job.JobID,
		"type":       job.Type,
		"queue":      group,
		"status":     status,
		"enqueuedAt": job.EnqueuedAt,
	}
	if result != nil {
		ticket["resultPreview"] = truncate(fmt.Sprint(result), 240)
	}
	if errText != "" {
		ticket["error"] = truncate(errText, 500)
	}
	raw, _ := json.Marshal(ticket)
	key := fmt.Sprintf(TicketKeyFmt, job.JobID)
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
		job, decErr := Decode(raw)
		if decErr != nil || job == nil {
			_ = c.redis.LRem(ctx, processingKey(), 1, raw).Err()
			if badID := extractRawJobID(raw); badID != "" {
				_ = c.redis.HDel(ctx, ClaimsKey, badID).Err()
				_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueMarket), badID).Err()
			}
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
		var claimedAt int64
		if _, scanErr := fmt.Sscan(claimedAtStr, &claimedAt); scanErr == nil && claimedAt > 0 {
			if now-claimedAt <= int64(c.visibilityTimeout.Seconds()) {
				continue
			}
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
	if next > c.maxRetries {
		if job.JobID != "" {
			_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueMarket), job.JobID).Err()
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

func truncate(s string, n int) string {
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
