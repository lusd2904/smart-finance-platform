package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/cron"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/queue"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/leader"
)

const (
	CommandChannel = "sfp:scheduler:command"
	SyncChannel    = "scheduler:sync:request"
	HeartbeatKey   = "sfp:scheduler:heartbeat"
	HeartbeatTTL   = 25 * time.Second
	LockKey        = "app:scheduler:lock"
	TimeLayout     = "2006-01-02 15:04:05"

	runningKeyFmt = "sfp:job:running:%d"
	runningKeyTTL = time.Hour

	// Python sets misfire_grace_time=1e12 seconds when misfire_policy=="3"
	// (effectively always fire). int64 cannot hold that many seconds.
	policy3Grace       = 100 * 365 * 24 * time.Hour
	policy1RetryBudget = 5 * time.Minute
	enqueueRetryDelay  = 10 * time.Second
)

var beijingZone = time.FixedZone("CST", 8*3600)

type leaderLocker interface {
	EnsureTable(ctx context.Context) error
	TryAcquire(ctx context.Context) (leader.Lease, error)
	Renew(ctx context.Context) (bool, error)
	Release(ctx context.Context) error
}

type jobStore interface {
	ListJobs(ctx context.Context) ([]store.JobRow, error)
	GetJob(ctx context.Context, jobID int64) (*store.JobRow, error)
	InsertJobLog(ctx context.Context, row store.JobRow, trigger, message, status, exception string) error
}

type jobEnqueuer interface {
	Enqueue(ctx context.Context, spec jobs.Spec) (queue.Job, error)
	Depth(ctx context.Context) int64
}

type pubsubMsg struct {
	Channel string
	Payload string
}

type redisOps interface {
	SetNX(ctx context.Context, key, val string, ttl time.Duration) (bool, error)
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, val string, ttl time.Duration) error
	Del(ctx context.Context, keys ...string) error
	RenewLock(ctx context.Context, key, owner string, ttl time.Duration) error
	ReleaseLock(ctx context.Context, key, owner string) error
	HExists(ctx context.Context, key, field string) (bool, error)
	LRange(ctx context.Context, key string, start, stop int64) ([]string, error)
	Subscribe(ctx context.Context, channels ...string) (<-chan pubsubMsg, func() error)
}

type goRedisOps struct {
	rdb *redis.Client
}

func (g goRedisOps) SetNX(ctx context.Context, key, val string, ttl time.Duration) (bool, error) {
	return g.rdb.SetNX(ctx, key, val, ttl).Result()
}

func (g goRedisOps) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := g.rdb.Get(ctx, key).Result()
	if err == redis.Nil {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

func (g goRedisOps) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	return g.rdb.Set(ctx, key, val, ttl).Err()
}

func (g goRedisOps) Del(ctx context.Context, keys ...string) error {
	return g.rdb.Del(ctx, keys...).Err()
}

func (g goRedisOps) RenewLock(ctx context.Context, key, owner string, ttl time.Duration) error {
	script := redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0`)
	ok, err := script.Run(ctx, g.rdb, []string{key}, owner, ttl.Milliseconds()).Int()
	if err != nil {
		return err
	}
	if ok == 0 {
		return fmt.Errorf("lock not owned")
	}
	return nil
}

func (g goRedisOps) ReleaseLock(ctx context.Context, key, owner string) error {
	script := redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0`)
	return script.Run(ctx, g.rdb, []string{key}, owner).Err()
}

func (g goRedisOps) HExists(ctx context.Context, key, field string) (bool, error) {
	return g.rdb.HExists(ctx, key, field).Result()
}

func (g goRedisOps) LRange(ctx context.Context, key string, start, stop int64) ([]string, error) {
	return g.rdb.LRange(ctx, key, start, stop).Result()
}

func (g goRedisOps) Subscribe(ctx context.Context, channels ...string) (<-chan pubsubMsg, func() error) {
	ps := g.rdb.Subscribe(ctx, channels...)
	rawCh := ps.Channel()
	out := make(chan pubsubMsg, 16)
	go func() {
		defer close(out)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("redis subscribe goroutine panic recovered", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		for m := range rawCh {
			if m == nil {
				continue
			}
			select {
			case out <- pubsubMsg{Channel: m.Channel, Payload: m.Payload}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, ps.Close
}

type scheduledJob struct {
	row        store.JobRow
	schedule   *cron.Schedule
	next       time.Time
	spec       jobs.Spec
	retryUntil time.Time
}

type HeartbeatJob struct {
	JobID       string  `json:"jobId"`
	Name        string  `json:"name"`
	NextRunTime *string `json:"nextRunTime"`
}

type Engine struct {
	cfg      config.Config
	store    jobStore
	enqueuer jobEnqueuer
	redis    *redis.Client
	ops      redisOps
	locker   leaderLocker
	loc      *time.Location
	logger   *slog.Logger
	workerID string

	acquireInterval time.Duration
	fireInterval    time.Duration

	mu      sync.Mutex
	jobs    map[int64]*scheduledJob
	leader  atomic.Bool
	running atomic.Bool

	renewMu      sync.Mutex
	leadCancelMu sync.Mutex
	leadCancelFn context.CancelFunc
	monoOnce     sync.Once
	monoOrigin   time.Time
	lastRenewSet atomic.Bool

	// enqueued 记录本进程为 concurrent=1 任务写入的 running marker（sysJobID -> 队列 jobId），
	// 用于 ticket 缺失时判断 marker 是否由本调度器写入（R8b）。
	enqueued sync.Map
	// lastRenewNano 记录最近一次成功获取/续租调度器锁相对 monoOrigin 的单调纳秒偏移，
	// 用于 fireDue 在进程休眠/长 STW 恢复时先同步校验租约再派发任务（T1.3）。
	lastRenewNano atomic.Int64
	// misfireSkipped 统计因超过宽限被跳过的触发次数（R8a），可暴露为 sfp_scheduler_misfire_total。
	misfireSkipped atomic.Int64
}

func New(cfg config.Config, st *store.Store, rdb *redis.Client, loc *time.Location, logger *slog.Logger, workerID string) *Engine {
	if loc == nil {
		loc = time.Local
	}
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(workerID) == "" {
		workerID = BuildWorkerID(hostname(), os.Getpid())
	}
	e := &Engine{
		cfg:             cfg,
		enqueuer:        queue.NewEnqueuer(rdb, loc),
		redis:           rdb,
		loc:             loc,
		logger:          logger,
		workerID:        workerID,
		acquireInterval: 5 * time.Second,
		fireInterval:    time.Second,
		jobs:            map[int64]*scheduledJob{},
	}
	if st != nil {
		e.store = st
		if db := st.DB(); db != nil {
			e.locker = leader.New(db, LockKey, workerID, cfg.LockTTL)
		}
	}
	if rdb != nil {
		e.ops = goRedisOps{rdb: rdb}
	}
	return e
}

// BuildWorkerID constructs a collision-free worker identity with a startup UUID
// so containers sharing PID=1 and similar hostnames never race on the same lock owner ID.
func BuildWorkerID(host string, pid int) string {
	host = strings.TrimSpace(host)
	if host == "" {
		host = "sfp-scheduler"
	}
	if len(host) > 48 {
		host = host[:48]
	}
	return fmt.Sprintf("sfp-scheduler-%s-%d-%s", host, pid, uuid.NewString())
}

func (e *Engine) EnsureLeaderTable(ctx context.Context) error {
	if e.locker == nil {
		return nil
	}
	return e.locker.EnsureTable(ctx)
}

// MisfireSkipped 返回自启动以来因超过宽限期而跳过触发的定时任务次数。
func (e *Engine) MisfireSkipped() int64 {
	return e.misfireSkipped.Load()
}

func (e *Engine) IsLeader() bool {
	return e.leader.Load()
}

func (e *Engine) Running() bool {
	return e.running.Load()
}

func (e *Engine) JobCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.jobs)
}

func (e *Engine) QueueDepth(ctx context.Context) int64 {
	if e.enqueuer == nil {
		return 0
	}
	return e.enqueuer.Depth(ctx)
}

func (e *Engine) SnapshotJobs() []HeartbeatJob {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]HeartbeatJob, 0, len(e.jobs))
	for id, job := range e.jobs {
		item := HeartbeatJob{JobID: fmt.Sprintf("%d", id), Name: job.row.JobName}
		if !job.next.IsZero() {
			s := job.next.In(e.loc).Format(TimeLayout)
			item.NextRunTime = &s
		}
		out = append(out, item)
	}
	return out
}

// Run executes a flat, non-recursive standby <-> leader state machine so
// leadership transitions never grow the stack or leak tickers/goroutines.
func (e *Engine) Run(ctx context.Context) error {
	if err := e.EnsureLeaderTable(ctx); err != nil {
		e.logger.Warn("ensure sfp_cluster_leader table failed", "err", err)
	}
	for ctx.Err() == nil {
		if err := e.waitForLeadership(ctx); err != nil {
			return err
		}
		e.runLeaderSession(ctx)
	}
	return ctx.Err()
}

func (e *Engine) Sync(ctx context.Context) error {
	if e.store == nil {
		return nil
	}
	rows, err := e.store.ListJobs(ctx)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	seen := map[int64]struct{}{}
	now := time.Now().In(e.loc)
	for _, row := range rows {
		seen[row.JobID] = struct{}{}
		if row.Status != "0" {
			if _, ok := e.jobs[row.JobID]; ok {
				delete(e.jobs, row.JobID)
				e.logger.Info("paused job removed from schedule", "jobId", row.JobID, "name", row.JobName)
			}
			continue
		}
		spec, err := jobs.Resolve(row.InvokeTarget, row.JobArgs, row.JobKwargs)
		if err != nil {
			e.logger.Warn("skip unmapped job", "jobId", row.JobID, "target", row.InvokeTarget, "err", err)
			delete(e.jobs, row.JobID)
			continue
		}
		sched, err := cron.Parse(row.CronExpression, e.loc)
		if err != nil {
			e.logger.Warn("skip job with bad cron", "jobId", row.JobID, "cron", row.CronExpression, "err", err)
			delete(e.jobs, row.JobID)
			continue
		}
		cur, exists := e.jobs[row.JobID]
		if exists && sameSchedule(cur.row, row) {
			cur.row = row
			cur.spec = spec
			continue
		}
		next := sched.Next(now)
		e.jobs[row.JobID] = &scheduledJob{row: row, schedule: sched, next: next, spec: spec}
		if exists {
			e.logger.Info("updated job", "jobId", row.JobID, "cron", row.CronExpression, "next", next.Format(TimeLayout))
		} else {
			e.logger.Info("loaded job", "jobId", row.JobID, "name", row.JobName, "cron", row.CronExpression, "next", next.Format(TimeLayout))
		}
	}
	for id := range e.jobs {
		if _, ok := seen[id]; !ok {
			delete(e.jobs, id)
			e.logger.Info("removed deleted job", "jobId", id)
		}
	}
	return nil
}

func sameSchedule(a, b store.JobRow) bool {
	return a.CronExpression == b.CronExpression &&
		a.InvokeTarget == b.InvokeTarget &&
		a.JobArgs == b.JobArgs &&
		a.JobKwargs == b.JobKwargs &&
		a.MisfirePolicy == b.MisfirePolicy &&
		a.Concurrent == b.Concurrent &&
		a.Status == b.Status
}

func misfireGrace(policy string) time.Duration {
	switch policy {
	case "3":
		// Match Python APScheduler: huge grace, fire even if very late.
		return policy3Grace
	case "2":
		// Coalesce: one fire for a missed window (cap 24h).
		return 24 * time.Hour
	default:
		// Policy 1 / other: Python sets misfire_grace_time=None (~1s default).
		// FIX 2026-11-22 (R8a): Sync 查询 / 心跳 / 入队偶发耗时超过 1s 会导致任务被静默跳过，放宽到 30s。
		return 30 * time.Second
	}
}

func (e *Engine) monoBase() time.Time {
	e.monoOnce.Do(func() {
		e.monoOrigin = time.Now()
	})
	return e.monoOrigin
}

func (e *Engine) setLeadCancel(fn context.CancelFunc) {
	e.leadCancelMu.Lock()
	e.leadCancelFn = fn
	e.leadCancelMu.Unlock()
}

func (e *Engine) cancelLeaderSession() {
	e.leadCancelMu.Lock()
	fn := e.leadCancelFn
	e.leadCancelMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (e *Engine) markRenewed(t time.Time) {
	origin := e.monoBase()
	e.lastRenewNano.Store(int64(t.Sub(origin)))
	e.lastRenewSet.Store(true)
}

func (e *Engine) ensureLeaseFresh(ctx context.Context) bool {
	if !e.IsLeader() {
		return false
	}
	if !e.lastRenewSet.Load() {
		return true
	}
	origin := e.monoBase()
	lastOffset := time.Duration(e.lastRenewNano.Load())
	elapsed := time.Since(origin) - lastOffset
	if elapsed < e.lockTTL()/2 {
		return true
	}
	attemptAt := time.Now()
	rCtx, cancel := context.WithTimeout(ctx, e.renewTimeout())
	err := e.renewLock(rCtx)
	cancel()
	if err != nil {
		e.logger.Warn("scheduler lease fence blocked stale dispatch", "err", err, "staleFor", elapsed.String())
		e.setLeader(false)
		e.setRunning(false)
		e.cancelLeaderSession()
		return false
	}
	e.markRenewed(attemptAt)
	return true
}

func (e *Engine) fireDue(ctx context.Context, now time.Time) {
	if !e.ensureLeaseFresh(ctx) {
		return
	}
	var due []scheduledJob
	e.mu.Lock()
	for _, job := range e.jobs {
		if ctx.Err() != nil || !e.IsLeader() {
			break
		}
		if job.next.IsZero() || job.next.After(now) {
			continue
		}
		late := now.Sub(job.next)
		grace := misfireGrace(job.row.MisfirePolicy)
		if late > grace {
			n := e.misfireSkipped.Add(1)
			e.logger.Warn("misfire skipped", "jobId", job.row.JobID, "late", late.String(), "policy", job.row.MisfirePolicy, "misfireTotal", n)
			job.next = job.schedule.Next(now)
		} else {
			due = append(due, *job)
			job.next = job.schedule.Next(now)
		}
	}
	e.mu.Unlock()

	sort.Slice(due, func(i, j int) bool { return due[i].row.JobID < due[j].row.JobID })
	for i := range due {
		if ctx.Err() != nil || !e.IsLeader() {
			return
		}
		if enqErr := e.enqueueJob(ctx, &due[i], "cron"); enqErr != nil && ctx.Err() == nil {
			retryAllowed := time.Since(due[i].next) < misfireGrace(due[i].row.MisfirePolicy)
			if due[i].row.MisfirePolicy == "1" {
				if due[i].retryUntil.IsZero() {
					due[i].retryUntil = now.Add(policy1RetryBudget)
				}
				retryAllowed = !now.After(due[i].retryUntil)
			}
			if retryAllowed {
				retryAt := now.Add(enqueueRetryDelay)
				e.mu.Lock()
				if cur, ok := e.jobs[due[i].row.JobID]; ok {
					if cur.next.IsZero() || retryAt.Before(cur.next) {
						cur.next = retryAt
					}
					cur.retryUntil = due[i].retryUntil
				}
				e.mu.Unlock()
			}
		} else if enqErr == nil && due[i].row.MisfirePolicy == "1" {
			e.mu.Lock()
			if cur, ok := e.jobs[due[i].row.JobID]; ok {
				cur.retryUntil = time.Time{}
			}
			e.mu.Unlock()
		}
	}
}

func (e *Engine) runningMarkerTTL(job *scheduledJob) time.Duration {
	if job == nil {
		return runningKeyTTL
	}
	// Align marker TTL with worker execution budgets: market slow-lane jobs run up to 2h
	// (add 15m buffer so markers do not expire mid-run), and slow LLM jobs run up to 2h.
	if jobspec.IsSlowMarketJob(job.spec.JobType) {
		return 2*time.Hour + 15*time.Minute
	}
	if jobspec.IsSlowLLMJob(job.spec.JobType) {
		return 2 * time.Hour
	}
	return runningKeyTTL
}

func (e *Engine) enqueueJob(ctx context.Context, job *scheduledJob, reason string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	runKey := fmt.Sprintf(runningKeyFmt, job.row.JobID)
	claimedPending := false
	markerTTL := e.runningMarkerTTL(job)
	if job.row.Concurrent == "1" {
		if e.isJobRunning(ctx, job) {
			e.logger.Info("skip duplicate concurrent=1 job", "sysJobId", job.row.JobID, "type", job.spec.JobType, "reason", reason)
			return nil
		}
		if e.ops != nil && job.row.JobID > 0 {
			pending := "pending:" + e.workerID
			ok, perr := e.ops.SetNX(ctx, runKey, pending, markerTTL)
			if perr != nil {
				e.logger.Warn("claim running marker failed (fail-closed)", "sysJobId", job.row.JobID, "err", perr)
				return perr
			}
			if !ok {
				e.logger.Info("skip concurrent=1 job (atomic pre-claim exists)", "sysJobId", job.row.JobID, "type", job.spec.JobType, "reason", reason)
				return nil
			}
			claimedPending = true
		}
	}
	queued, err := e.enqueuer.Enqueue(ctx, job.spec)
	if err != nil {
		if claimedPending && e.ops != nil {
			cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = e.ops.Del(cleanCtx, runKey)
			cleanCancel()
		}
		e.logger.Error("enqueue failed", "jobId", job.row.JobID, "type", job.spec.JobType, "err", err)
		if e.store != nil {
			_ = e.store.InsertJobLog(ctx, job.row, job.row.CronExpression,
				fmt.Sprintf("事件类型: Enqueue, 任务ID: %d, 任务名称: %s, 执行于%s", job.row.JobID, job.row.JobName, time.Now().In(beijingZone).Format(TimeLayout)),
				"1", err.Error())
		}
		return err
	}
	if job.row.Concurrent == "1" && e.ops != nil && job.row.JobID > 0 {
		if rerr := e.ops.Set(ctx, runKey, queued.JobID, markerTTL); rerr != nil {
			e.logger.Warn("set running marker failed", "sysJobId", job.row.JobID, "err", rerr)
		} else {
			e.enqueued.Store(job.row.JobID, queued.JobID)
		}
	}
	e.logger.Info("enqueued",
		"sysJobId", job.row.JobID,
		"type", queued.Type,
		"queue", queued.Queue,
		"jobId", queued.JobID,
		"reason", reason,
	)
	if e.store != nil {
		_ = e.store.InsertJobLog(ctx, job.row, job.row.CronExpression,
			fmt.Sprintf("事件类型: Enqueue, 任务ID: %d, 任务名称: %s, 执行于%s, queue=%s, type=%s, jobId=%s",
				job.row.JobID, job.row.JobName, time.Now().In(beijingZone).Format(TimeLayout), queued.Queue, queued.Type, queued.JobID),
			"0", "")
	}
	return nil
}

func (e *Engine) isJobRunning(ctx context.Context, job *scheduledJob) bool {
	if e.ops == nil || job.row.JobID <= 0 {
		return false
	}
	runKey := fmt.Sprintf(runningKeyFmt, job.row.JobID)
	prevJobID, ok, err := e.ops.Get(ctx, runKey)
	if err != nil {
		e.logger.Warn("check running key failed (fail-closed)", "sysJobId", job.row.JobID, "err", err)
		return true
	}
	if !ok || strings.TrimSpace(prevJobID) == "" {
		return false
	}
	prevJobID = strings.TrimSpace(prevJobID)

	ticketRaw, ticketOK, ticketErr := e.ops.Get(ctx, fmt.Sprintf(queue.TicketKeyFmt, prevJobID))
	if ticketErr != nil {
		e.logger.Warn("check job ticket failed, treat as running (conservative)", "sysJobId", job.row.JobID, "err", ticketErr)
		return true
	}
	if ticketOK {
		var ticket struct {
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(ticketRaw), &ticket) == nil {
			switch ticket.Status {
			case "done", "failed":
				_ = e.ops.Del(ctx, runKey)
				return false
			case "running", "retrying":
				return true
			}
		}
	}
	// FIX 2026-11-22 (R8b): ticket 缺失时，若 marker 由本调度器写入，则继续检查 claims 与队列，
	// 查不到即视为已结束（worker 崩溃未写 ticket 等），不再最长跳过 1 小时；外部写入的 marker 仍保守视为运行中。
	mine := false
	if v, ok := e.enqueued.Load(job.row.JobID); ok {
		if s, _ := v.(string); s == prevJobID {
			mine = true
		}
	}
	if ticketOK || mine {
		qName := jobs.GroupFor(job.spec.JobType)
		qKey := jobs.QueueKey(qName)
		procKey := fmt.Sprintf("sfp:job:processing:%s", qName)
		active, qErr := e.isJobIDActiveInQueues(ctx, prevJobID, qKey, procKey)
		if qErr == nil {
			if active {
				return true
			}
			_ = e.ops.Del(ctx, runKey)
			return false
		}
	}
	return true
}

func (e *Engine) isJobIDActiveInQueues(ctx context.Context, jobID, qKey, procKey string) (bool, error) {
	for _, claimsKey := range []string{"sfp:job:claims", "sfp:job:claims:llm", "sfp:job:claims:quant"} {
		claimed, err := e.ops.HExists(ctx, claimsKey, jobID)
		if err != nil {
			return false, err
		}
		if claimed {
			return true, nil
		}
	}
	// P5: O(1) 优先查活跃作业哈希索引；未命中时降级到有界扫描（前 200 条）兼容外部/历史入队。
	for _, q := range []jobs.QueueName{jobs.QueueMarket, jobs.QueueQuant, jobs.QueueLLM} {
		if jobs.QueueKey(q) == qKey {
			if idxKey := jobspec.ActiveIndexKey(q); idxKey != "" {
				active, err := e.ops.HExists(ctx, idxKey, jobID)
				if err == nil && active {
					return true, nil
				}
			}
			break
		}
	}
	for _, listKey := range []string{qKey, procKey} {
		if listKey == "" {
			continue
		}
		items, err := e.ops.LRange(ctx, listKey, 0, 199)
		if err != nil {
			return false, err
		}
		for _, item := range items {
			if strings.Contains(item, jobID) {
				return true, nil
			}
		}
	}
	return false, nil
}
