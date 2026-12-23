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

	"github.com/google/uuid"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

const (
	QueueKeyLLM      = "sfp:job:queue:llm"
	ClaimsKey        = "sfp:job:claims:llm"
	TicketKeyFmt     = "sfp:job:ticket:%s"
	TicketTTLSeconds = 3600
	maxDeadLetters   = 1000
	defaultRetryBase = 2 * time.Second
	maxRetryBackoff  = 60 * time.Second
	group            = string(jobspec.QueueLLM)
)

func isValidLLMJob(jobType string) bool {
	return jobspec.KnownType(jobType) && jobspec.GroupFor(jobType) == jobspec.QueueLLM
}

var (
	promoteScript = redis.NewScript(`
local n = redis.call("LREM", KEYS[1], 1, ARGV[1])
if n == 1 then
	redis.call("LPUSH", KEYS[2], ARGV[1])
	if ARGV[2] ~= "" then
		redis.call("HSET", KEYS[3], ARGV[2], ARGV[3])
	end
end
return n
`)
	rollbackPromoteScript = redis.NewScript(`
local n = redis.call("LREM", KEYS[2], 1, ARGV[1])
if n == 1 then
	redis.call("RPUSH", KEYS[1], ARGV[1])
	if ARGV[2] ~= "" then
		redis.call("HDEL", KEYS[3], ARGV[2])
	end
end
return n
`)
	// popClaimScript 把"弹出到 processing"与"写入 claim"合并为一个原子操作（R1），
	// 避免其他副本的 recoverStale 在两步之间把正在执行的任务当作无主条目重新入队。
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
	redeferScript = redis.NewScript(`
local n = redis.call("LREM", KEYS[1], 1, ARGV[1])
if n == 1 then
	if #KEYS >= 3 and ARGV[2] and ARGV[2] ~= "" then
		redis.call("HDEL", KEYS[3], ARGV[2])
	end
	redis.call("LPUSH", KEYS[2], ARGV[1])
end
return n
`)
	requeueProcessingScript = redis.NewScript(`
local n = redis.call("LREM", KEYS[1], 1, ARGV[1])
if n == 1 then
	if ARGV[3] ~= "" then
		redis.call("HDEL", KEYS[3], ARGV[3])
	end
	redis.call("LPUSH", KEYS[2], ARGV[2])
	if #KEYS >= 4 and KEYS[4] ~= "" and ARGV[3] ~= "" then
		redis.call("HSET", KEYS[4], ARGV[3], ARGV[2])
	end
end
return n
`)
)

// slowJobTypes aliases jobspec.SlowLLMJobTypes as the single source of truth for
// slow-lane promotion and extended timeouts on the llm queue.
var slowJobTypes = jobspec.SlowLLMJobTypes

type panicJobError struct {
	err error
}

func (e *panicJobError) Error() string { return e.err.Error() }
func (e *panicJobError) Unwrap() error { return e.err }

func isPanicJobError(err error) bool {
	var pe *panicJobError
	return errors.As(err, &pe)
}

const slowLaneBuffer = 32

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

type Consumer struct {
	redis             *redis.Client
	handler           Handler
	visibilityTimeout time.Duration
	maxRetries        int
	pollInterval      time.Duration
	reclaimInterval   time.Duration
	retryBase         time.Duration
	logger            *slog.Logger

	slow     chan string
	inflight sync.Map // jobID -> struct{}; claims heart-beaten while waiting/running locally
}

func NewConsumer(rdb *redis.Client, handler Handler, visibility time.Duration, maxRetries int, poll, reclaim time.Duration, logger *slog.Logger) *Consumer {
	if logger == nil {
		logger = slog.Default()
	}
	return &Consumer{
		redis: rdb, handler: handler, visibilityTimeout: visibility, maxRetries: maxRetries,
		pollInterval: poll, reclaimInterval: reclaim, retryBase: defaultRetryBase, logger: logger,
		slow: make(chan string, slowLaneBuffer),
	}
}

func processingKey() string { return fmt.Sprintf("sfp:job:processing:%s", group) }
func deadKey() string       { return fmt.Sprintf("sfp:job:dead:%s", group) }

func decode(raw string) (*Job, error) {
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return nil, err
	}
	if !isValidLLMJob(job.Type) {
		return nil, fmt.Errorf("unknown llm job type: %s", job.Type)
	}
	if job.Payload == nil {
		job.Payload = map[string]interface{}{}
	}
	return &job, nil
}

func (c *Consumer) retryBackoff(retries int) time.Duration {
	if retries <= 0 {
		return 0
	}
	base := c.retryBase
	if base <= 0 {
		base = defaultRetryBase
	}
	shift := retries - 1
	if shift > 10 {
		shift = 10
	}
	d := base << shift
	if d > maxRetryBackoff {
		d = maxRetryBackoff
	}
	return d
}

func (c *Consumer) Run(ctx context.Context) error {
	c.logger.Info("notify worker consumer started", "queue", QueueKeyLLM, "slowLane", true)
	var wg sync.WaitGroup
	c.goSafe(&wg, "slowLane", func() { c.slowLane(ctx) })
	c.goSafe(&wg, "heartbeat", func() { c.heartbeat(ctx) })
	c.goSafe(&wg, "promoteSlow", func() { c.promoteSlow(ctx) })
	defer wg.Wait()
	nextReclaim := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(nextReclaim) {
			if err := c.recoverStale(ctx); err != nil {
				c.logger.Warn("stale reclaim failed", "error", err)
			}
			nextReclaim = time.Now().Add(c.reclaimInterval)
		}
		raw, err := popClaimScript.Run(ctx, c.redis, []string{QueueKeyLLM, processingKey(), ClaimsKey}, time.Now().Unix()).Text()
		if err == redis.Nil {
			if serr := ctxutil.Sleep(ctx, c.pollInterval); serr != nil {
				return serr
			}
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.logger.Warn("rpoplpush failed", "error", err)
			if serr := ctxutil.Sleep(ctx, time.Second); serr != nil {
				return serr
			}
			continue
		}
		if job, derr := decode(raw); derr == nil && job != nil {
			if rem := job.NotBefore - time.Now().UnixMilli(); rem > 0 {
				_, _ = redeferScript.Run(ctx, c.redis, []string{processingKey(), QueueKeyLLM, ClaimsKey}, raw, job.JobID).Result()
				sleep := c.pollInterval
				if d := time.Duration(rem) * time.Millisecond; d < sleep {
					sleep = d
				}
				if sleep > 0 {
					if serr := ctxutil.Sleep(ctx, sleep); serr != nil {
						return serr
					}
				}
				continue
			}
			if jobspec.IsSlowLLMJob(job.Type) && job.JobID != "" {
				c.inflight.Store(job.JobID, struct{}{})
				_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, time.Now().Unix()).Err()
				select {
				case c.slow <- raw:
					c.logger.Info("job dispatched to slow lane", "type", job.Type, "jobId", job.JobID)
					continue
				default:
					c.inflight.Delete(job.JobID)
				}
			}
		}
		c.runOne(ctx, raw)
	}
}

// promoteSlow pulls slow-lane jobs (stock picks) out of the shared FIFO every
// few seconds, so they do not wait behind a long backlog of sentiment/research
// jobs while the main loop is busy.
func (c *Consumer) promoteSlow(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.promoteOnce(ctx)
		}
	}
}

func (c *Consumer) promoteOnce(ctx context.Context) int {
	n := 0
	nowUnix := time.Now().Unix()
	nowMilli := time.Now().UnixMilli()

	tryPromoteRaw := func(raw string) bool {
		job, derr := decode(raw)
		if derr != nil || job == nil || !jobspec.IsSlowLLMJob(job.Type) || job.JobID == "" {
			return false
		}
		if job.NotBefore > nowMilli {
			return false
		}
		if len(c.slow) >= cap(c.slow) {
			return true
		}
		c.inflight.Store(job.JobID, struct{}{})
		moved, perr := promoteScript.Run(ctx, c.redis, []string{QueueKeyLLM, processingKey(), ClaimsKey}, raw, job.JobID, nowUnix).Int64()
		if perr != nil {
			c.inflight.Delete(job.JobID)
			return false
		}
		if slowKey := jobspec.SlowIndexKey(jobspec.QueueLLM); slowKey != "" {
			_ = c.redis.HDel(ctx, slowKey, job.JobID).Err()
		}
		if moved != 1 {
			c.inflight.Delete(job.JobID)
			return false
		}
		select {
		case c.slow <- raw:
			n++
			c.logger.Info("job promoted to slow lane", "type", job.Type, "jobId", job.JobID, "enqueuedAt", job.EnqueuedAt)
		default:
			c.inflight.Delete(job.JobID)
			_, _ = rollbackPromoteScript.Run(ctx, c.redis, []string{QueueKeyLLM, processingKey(), ClaimsKey}, raw, job.JobID).Result()
			if slowKey := jobspec.SlowIndexKey(jobspec.QueueLLM); slowKey != "" && jobspec.SlowLLMJobTypes[job.Type] {
				_ = c.redis.HSet(ctx, slowKey, job.JobID, raw).Err()
			}
			return true
		}
		return false
	}

	// P5: 优先查慢车道 Redis Hash 索引；仅在索引为空且兼容旧入队器时做有界扫描（前 200 条）。
	if slowKey := jobspec.SlowIndexKey(jobspec.QueueLLM); slowKey != "" {
		if idxItems, err := c.redis.HGetAll(ctx, slowKey).Result(); err == nil && len(idxItems) > 0 {
			for jid, raw := range idxItems {
				if len(c.slow) >= cap(c.slow) {
					return n
				}
				if raw == "" {
					_ = c.redis.HDel(ctx, slowKey, jid).Err()
					continue
				}
				if stop := tryPromoteRaw(raw); stop {
					return n
				}
			}
			return n
		}
	}

	items, err := c.redis.LRange(ctx, QueueKeyLLM, 0, 199).Result()
	if err != nil {
		return 0
	}
	for _, raw := range items {
		if stop := tryPromoteRaw(raw); stop {
			return n
		}
	}
	return n
}

// slowLane runs long jobs one at a time, in arrival order.
func (c *Consumer) slowLane(ctx context.Context) {
	defer c.drainSlowLane()
	for {
		select {
		case <-ctx.Done():
			return
		case raw := <-c.slow:
			c.runOne(ctx, raw)
			if job, err := decode(raw); err == nil && job != nil && job.JobID != "" {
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
			var jid, jtype string
			if job, err := decode(raw); err == nil && job != nil {
				jid, jtype = job.JobID, job.Type
			}
			_, _ = redeferScript.Run(drainCtx, c.redis, []string{processingKey(), QueueKeyLLM, ClaimsKey}, raw, jid).Result()
			if slowKey := jobspec.SlowIndexKey(jobspec.QueueLLM); slowKey != "" && jid != "" && jobspec.SlowLLMJobTypes[jtype] {
				_ = c.redis.HSet(drainCtx, slowKey, jid, raw).Err()
			}
			if jid != "" {
				c.inflight.Delete(jid)
			}
		default:
			return
		}
	}
}

// heartbeat refreshes claims of in-process jobs so recoverStale never requeues
// a job that is still waiting or running in this process.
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
				_ = c.redis.HSet(ctx, ClaimsKey, k.(string), now).Err()
				return true
			})
		}
	}
}

func extractRawJobID(raw string) string {
	var partial struct {
		JobID string `json:"jobId"`
	}
	_ = json.Unmarshal([]byte(raw), &partial)
	return strings.TrimSpace(partial.JobID)
}

func (c *Consumer) deadLetterMalformed(ctx context.Context, raw string, decErr error) {
	badID := extractRawJobID(raw)
	if badID != "" {
		_ = c.redis.HDel(ctx, ClaimsKey, badID).Err()
		_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), badID).Err()
		_ = c.redis.HDel(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), badID).Err()
		c.writeTicket(ctx, &Job{JobID: badID, Queue: group}, "failed", decErr.Error(), nil)
	}
	deadRaw, _ := json.Marshal(map[string]interface{}{
		"jobId":    badID,
		"raw":      truncateRunes(raw, 2000),
		"reason":   "decode_failed",
		"error":    truncateRunes(decErr.Error(), 500),
		"failedAt": time.Now().Format("2006-01-02 15:04:05"),
	})
	c.pushDeadLetter(ctx, deadRaw)
}

func (c *Consumer) runOne(ctx context.Context, raw string) {
	job, err := decode(raw)
	if err != nil {
		c.logger.Error("dead-lettering unparseable job", "error", err)
		cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = c.redis.LRem(cleanCtx, processingKey(), 1, raw).Err()
		c.deadLetterMalformed(cleanCtx, raw, err)
		cleanCancel()
		return
	}
	if job.JobID != "" {
		c.inflight.Store(job.JobID, struct{}{})
		defer c.inflight.Delete(job.JobID)
	}
	c.claim(ctx, job)
	c.writeTicket(ctx, job, "running", "", nil)
	c.logger.Info("job started", "jobId", job.JobID, "type", job.Type)
	jobTimeout := 20 * time.Minute
	if jobspec.IsSlowLLMJob(job.Type) {
		jobTimeout = 60 * time.Minute
	}
	jobCtx, jobCancel := context.WithTimeout(ctx, jobTimeout)
	result, runErr := c.safeHandle(jobCtx, *job)
	jobCancel()

	// FIX 2026-11-22 (R2): 收尾使用不随 SIGTERM 取消的 context，避免优雅退出时任务滞留 processing / ticket 停在 running。
	cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cleanCancel()
	ctx = cleanCtx

	panicked := isPanicJobError(runErr)
	if runErr != nil && !panicked && !jobspec.IsPermanent(runErr) && job.Retries < c.maxRetries {
		job.Retries++
		job.NotBefore = time.Now().Add(c.retryBackoff(job.Retries)).UnixMilli()
		retryRaw, _ := json.Marshal(job)
		keys := []string{processingKey(), QueueKeyLLM, ClaimsKey}
		if slowKey := jobspec.SlowIndexKey(jobspec.QueueLLM); slowKey != "" && jobspec.IsSlowLLMJob(job.Type) {
			keys = append(keys, slowKey)
		}
		moved, rqErr := requeueProcessingScript.Run(ctx, c.redis, keys, raw, string(retryRaw), job.JobID).Int64()
		if rqErr != nil {
			c.logger.Error("atomic retry requeue failed", "jobId", job.JobID, "type", job.Type, "error", rqErr)
			if job.JobID != "" {
				_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), job.JobID).Err()
				_ = c.redis.HDel(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), job.JobID).Err()
			}
			c.writeTicket(ctx, job, "failed", runErr.Error(), nil)
			return
		}
		if moved <= 0 {
			c.logger.Warn("skipping retry because job already removed from processing", "jobId", job.JobID, "type", job.Type)
			return
		}
		c.writeTicket(ctx, job, "retrying", runErr.Error(), nil)
		c.logger.Warn("job will retry", "jobId", job.JobID, "type", job.Type, "retries", job.Retries, "error", runErr)
		return
	}

	removed, remErr := c.redis.LRem(ctx, processingKey(), 1, raw).Result()
	c.unclaim(ctx, job)
	if runErr == nil {
		if job.JobID != "" {
			_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), job.JobID).Err()
			_ = c.redis.HDel(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), job.JobID).Err()
		}
		c.writeTicket(ctx, job, "done", "", result)
		c.logger.Info("job succeeded", "jobId", job.JobID, "type", job.Type)
		return
	}
	c.logger.Error("job failed", "jobId", job.JobID, "type", job.Type, "error", runErr)
	if remErr != nil || removed <= 0 {
		c.logger.Warn("skipping dead-letter because job already removed from processing", "jobId", job.JobID, "type", job.Type)
		return
	}
	if jobspec.IsPermanent(runErr) && !panicked {
		if job.JobID != "" {
			_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), job.JobID).Err()
			_ = c.redis.HDel(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), job.JobID).Err()
		}
		c.writeTicket(ctx, job, "failed", runErr.Error(), nil)
		c.logger.Warn("job skipped due to permanent error", "jobId", job.JobID, "type", job.Type, "error", runErr)
		return
	}
	if job.JobID != "" {
		_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), job.JobID).Err()
		_ = c.redis.HDel(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), job.JobID).Err()
	}
	c.writeTicket(ctx, job, "failed", runErr.Error(), nil)
	deadPayload := map[string]interface{}{
		"job":      job,
		"error":    truncateRunes(runErr.Error(), 500),
		"failedAt": time.Now().Format("2006-01-02 15:04:05"),
	}
	if panicked {
		deadPayload["reason"] = "panic"
	}
	deadRaw, _ := json.Marshal(deadPayload)
	c.pushDeadLetter(ctx, deadRaw)
	c.logger.Error("job dead-lettered", "jobId", job.JobID, "type", job.Type, "panic", panicked, "error", runErr)
}

// safeHandle 捕获任务 panic（R3），转为不可重试的 panicJobError 并进入 DLQ，避免进程退出或反复重试崩溃任务。
func (c *Consumer) safeHandle(ctx context.Context, job Job) (result interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			c.logger.Error("job panicked", "jobId", job.JobID, "type", job.Type, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			result = nil
			err = &panicJobError{err: fmt.Errorf("job panic: %v", r)}
		}
	}()
	return c.handler(ctx, job)
}

// goSafe 启动长驻 goroutine 并捕获 panic（R3）。
func (c *Consumer) goSafe(wg *sync.WaitGroup, name string, fn func()) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				c.logger.Error("goroutine panicked", "name", name, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			}
		}()
		fn()
	}()
}

func (c *Consumer) pushDeadLetter(ctx context.Context, deadRaw []byte) {
	pipe := c.redis.TxPipeline()
	pipe.LPush(ctx, deadKey(), deadRaw)
	pipe.LTrim(ctx, deadKey(), 0, maxDeadLetters-1)
	_, _ = pipe.Exec(ctx)
}

func (j *Job) toJobspec() *jobspec.Job {
	if j == nil {
		return nil
	}
	q := strings.TrimSpace(j.Queue)
	if q == "" {
		q = group
	}
	return &jobspec.Job{
		Type:       j.Type,
		Payload:    j.Payload,
		JobID:      j.JobID,
		Queue:      q,
		EnqueuedAt: j.EnqueuedAt,
		Retries:    j.Retries,
		NotBefore:  j.NotBefore,
	}
}

func buildTicketPayload(job *Job, status, errText string, result interface{}) map[string]interface{} {
	return jobspec.BuildTicketPayload(job.toJobspec(), status, errText, result, "")
}

func (c *Consumer) writeTicket(ctx context.Context, job *Job, status, errText string, result interface{}) {
	if job == nil || job.JobID == "" {
		return
	}
	key := fmt.Sprintf(TicketKeyFmt, job.JobID)
	existingUserID := ""
	if existingRaw, err := c.redis.Get(ctx, key).Result(); err == nil {
		existingUserID = jobspec.ExtractTicketUserID(existingRaw)
	}
	payload := jobspec.BuildTicketPayload(job.toJobspec(), status, errText, result, existingUserID)
	raw, _ := json.Marshal(payload)
	_ = c.redis.SetEx(ctx, key, raw, time.Duration(TicketTTLSeconds)*time.Second).Err()
}

func (c *Consumer) claim(ctx context.Context, job *Job) {
	if job.JobID == "" {
		return
	}
	_ = c.redis.HSet(ctx, ClaimsKey, job.JobID, time.Now().Unix()).Err()
}

func (c *Consumer) unclaim(ctx context.Context, job *Job) {
	if job.JobID == "" {
		return
	}
	_ = c.redis.HDel(ctx, ClaimsKey, job.JobID).Err()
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
			removed, _ := c.redis.LRem(ctx, processingKey(), 1, raw).Result()
			if removed > 0 {
				if decErr == nil {
					decErr = errors.New("decoded nil job")
				}
				c.deadLetterMalformed(ctx, raw, decErr)
			}
			continue
		}
		if job.JobID != "" {
			if _, mine := c.inflight.Load(job.JobID); mine {
				continue
			}
		}
		if !isStaleClaim(claims[job.JobID], now, c.visibilityTimeout) {
			continue
		}
		if c.requeueOrDead(ctx, raw, job, "visibility timeout reclaim") {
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
	if err != nil || removed <= 0 {
		return false
	}
	c.unclaim(ctx, job)
	next := job.Retries + 1
	if next > c.maxRetries {
		if job.JobID != "" {
			_ = c.redis.HDel(ctx, jobspec.ActiveIndexKey(jobspec.QueueLLM), job.JobID).Err()
			_ = c.redis.HDel(ctx, jobspec.SlowIndexKey(jobspec.QueueLLM), job.JobID).Err()
		}
		c.writeTicket(ctx, job, "failed", reason, nil)
		deadRaw, _ := json.Marshal(map[string]interface{}{
			"job":      job,
			"error":    truncateRunes(reason, 500),
			"failedAt": time.Now().Format("2006-01-02 15:04:05"),
		})
		c.pushDeadLetter(ctx, deadRaw)
		c.logger.Error("stale job dead-lettered", "jobId", job.JobID, "type", job.Type, "error", reason)
		return true
	}
	job.Retries = next
	job.NotBefore = time.Now().Add(c.retryBackoff(next)).UnixMilli()
	retryRaw, _ := json.Marshal(job)
	if err := c.redis.LPush(ctx, QueueKeyLLM, retryRaw).Err(); err != nil {
		c.logger.Error("stale job requeue push failed", "jobId", job.JobID, "type", job.Type, "error", err)
		return true
	}
	if slowKey := jobspec.SlowIndexKey(jobspec.QueueLLM); slowKey != "" && job.JobID != "" && jobspec.SlowLLMJobTypes[job.Type] {
		_ = c.redis.HSet(ctx, slowKey, job.JobID, string(retryRaw)).Err()
	}
	c.writeTicket(ctx, job, "retrying", reason, nil)
	c.logger.Warn("stale job requeued", "jobId", job.JobID, "type", job.Type, "retries", job.Retries, "error", reason)
	return true
}

func (c *Consumer) QueueDepth(ctx context.Context) int64 {
	n, _ := c.redis.LLen(ctx, QueueKeyLLM).Result()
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
	if !isValidLLMJob(jobType) {
		return "", fmt.Errorf("unknown llm job type: %s", jobType)
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}
	job := Job{Type: jobType, Payload: payload, JobID: strings.ReplaceAll(uuid.NewString(), "-", ""), Queue: group, EnqueuedAt: time.Now().Format("2006-01-02 15:04:05")}
	raw, err := json.Marshal(job)
	return string(raw), err
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
