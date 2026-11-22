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
	"unicode/utf8"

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
	policy3Grace = 100 * 365 * 24 * time.Hour
)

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
	row      store.JobRow
	schedule *cron.Schedule
	next     time.Time
	spec     jobs.Spec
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

	// enqueued 记录本进程为 concurrent=1 任务写入的 running marker（sysJobID -> 队列 jobId），
	// 用于 ticket 缺失时判断 marker 是否由本调度器写入（R8b）。
	enqueued sync.Map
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

func (e *Engine) waitForLeadership(ctx context.Context) error {
	poll := e.acquireInterval
	if poll <= 0 {
		poll = 5 * time.Second
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ok, err := e.tryAcquire(ctx)
		if err != nil {
			e.logger.Warn("scheduler lock acquire failed", "err", err)
		} else if ok {
			return nil
		} else {
			e.setLeader(false)
			e.logger.Info("waiting for scheduler lock (another instance holds it)")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (e *Engine) tryAcquire(ctx context.Context) (bool, error) {
	if e.locker != nil {
		lease, err := e.locker.TryAcquire(ctx)
		if err != nil {
			return false, err
		}
		if !lease.Held {
			return false, nil
		}
		if e.ops != nil {
			if err := e.ops.Set(ctx, LockKey, e.workerID, e.lockTTL()); err != nil {
				_ = e.locker.Release(context.Background())
				return false, err
			}
		}
		return true, nil
	}
	if e.ops == nil {
		return false, fmt.Errorf("neither mysql leader locker nor redis is configured")
	}
	ok, err := e.ops.SetNX(ctx, LockKey, e.workerID, e.lockTTL())
	if err != nil {
		return false, err
	}
	if ok {
		return true, nil
	}
	cur, exists, err := e.ops.Get(ctx, LockKey)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}
	return cur == e.workerID, nil
}

func (e *Engine) runLeaderSession(ctx context.Context) {
	leadCtx, leadCancel := context.WithCancel(ctx)
	defer leadCancel()

	e.setLeader(true)
	e.logger.Info("acquired scheduler lock", "worker", e.workerID, "tz", e.loc.String())
	if err := e.Sync(leadCtx); err != nil && leadCtx.Err() == nil {
		e.logger.Error("initial job sync failed", "err", err)
	}
	e.setRunning(true)

	// High-priority dedicated lock renewal goroutine: immediately cancels leadCtx on
	// lease loss so fireDue / enqueue / Sync abort immediately without waiting on slow I/O.
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		defer func() {
			if r := recover(); r != nil {
				leadCancel()
				e.setLeader(false)
				e.setRunning(false)
				e.logger.Error("lock renew goroutine panic recovered", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		renewInterval := e.cfg.LockRenewInterval
		if renewInterval <= 0 {
			renewInterval = 20 * time.Second
		}
		renewTick := time.NewTicker(renewInterval)
		defer renewTick.Stop()
		for {
			select {
			case <-leadCtx.Done():
				return
			case <-renewTick.C:
				rCtx, rCancel := context.WithTimeout(leadCtx, e.renewTimeout())
				err := e.renewLock(rCtx)
				rCancel()
				if err != nil {
					leadCancel()
					e.setLeader(false)
					e.setRunning(false)
					e.logger.Warn("lost scheduler lock", "err", err)
					return
				}
			}
		}
	}()

	cmdDone := make(chan struct{})
	go func() {
		defer close(cmdDone)
		defer func() {
			if r := recover(); r != nil {
				e.logger.Error("command listener panic recovered", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		e.listenCommands(leadCtx)
	}()

	_ = e.WriteHeartbeat(leadCtx)

	syncInterval := e.cfg.SyncInterval
	if syncInterval <= 0 {
		syncInterval = 30 * time.Second
	}
	beatInterval := e.cfg.HeartbeatInterval
	if beatInterval <= 0 {
		beatInterval = 8 * time.Second
	}
	fireInterval := e.fireInterval
	if fireInterval <= 0 {
		fireInterval = time.Second
	}

	syncTick := time.NewTicker(syncInterval)
	beatTick := time.NewTicker(beatInterval)
	fireTick := time.NewTicker(fireInterval)
	defer syncTick.Stop()
	defer beatTick.Stop()
	defer fireTick.Stop()

	var syncBusy atomic.Bool
	var syncWG sync.WaitGroup

loop:
	for {
		select {
		case <-leadCtx.Done():
			break loop
		case <-syncTick.C:
			// 非阻塞单飞触发 Sync，避免慢 MySQL 查询阻塞 fireDue / WriteHeartbeat。
			if syncBusy.CompareAndSwap(false, true) {
				syncWG.Add(1)
				go func() {
					defer syncWG.Done()
					defer syncBusy.Store(false)
					defer func() {
						if r := recover(); r != nil {
							e.logger.Error("job sync panic recovered", "panic", r, "stack", string(debug.Stack()))
						}
					}()
					sCtx, sCancel := context.WithTimeout(leadCtx, 15*time.Second)
					err := e.Sync(sCtx)
					sCancel()
					if err != nil && leadCtx.Err() == nil {
						e.logger.Warn("job sync failed", "err", err)
					}
				}()
			}
		case <-beatTick.C:
			if err := e.WriteHeartbeat(leadCtx); err != nil && leadCtx.Err() == nil {
				e.logger.Warn("heartbeat failed", "err", err)
			}
		case <-fireTick.C:
			func() {
				defer func() {
					if r := recover(); r != nil {
						e.logger.Error("fireDue panic recovered", "panic", r, "stack", string(debug.Stack()))
					}
				}()
				e.fireDue(leadCtx, time.Now().In(e.loc))
			}()
		}
	}

	leadCancel()
	<-renewDone
	<-cmdDone
	syncWG.Wait()
	e.release(context.Background())
}

func (e *Engine) renewTimeout() time.Duration {
	t := 5 * time.Second
	if e.cfg.LockTTL > 0 && e.cfg.LockTTL/2 < t {
		t = e.cfg.LockTTL / 2
	}
	if t < 100*time.Millisecond {
		t = 100 * time.Millisecond
	}
	return t
}

func (e *Engine) lockTTL() time.Duration {
	if e.cfg.LockTTL <= 0 {
		return 60 * time.Second
	}
	return e.cfg.LockTTL
}

func (e *Engine) renewLock(ctx context.Context) error {
	if e.locker != nil {
		ok, err := e.locker.Renew(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("mysql leader lease not owned")
		}
		if e.ops != nil {
			if err := e.ops.Set(ctx, LockKey, e.workerID, e.lockTTL()); err != nil {
				return err
			}
		}
		return nil
	}
	if e.ops == nil {
		return fmt.Errorf("no lock backend configured")
	}
	return e.ops.RenewLock(ctx, LockKey, e.workerID, e.lockTTL())
}

func (e *Engine) release(ctx context.Context) {
	if e.ops != nil {
		_ = e.ops.ReleaseLock(ctx, LockKey, e.workerID)
	}
	if e.locker != nil {
		_ = e.locker.Release(ctx)
	}
	e.setLeader(false)
	e.setRunning(false)
}

func (e *Engine) setLeader(v bool) {
	e.leader.Store(v)
}

func (e *Engine) setRunning(v bool) {
	e.running.Store(v)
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

func (e *Engine) fireDue(ctx context.Context, now time.Time) {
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
		} else {
			due = append(due, *job)
		}
		job.next = job.schedule.Next(now)
	}
	e.mu.Unlock()

	sort.Slice(due, func(i, j int) bool { return due[i].row.JobID < due[j].row.JobID })
	for i := range due {
		if ctx.Err() != nil || !e.IsLeader() {
			return
		}
		e.enqueueJob(ctx, &due[i], "cron")
	}
}

func (e *Engine) enqueueJob(ctx context.Context, job *scheduledJob, reason string) {
	if ctx.Err() != nil {
		return
	}
	if job.row.Concurrent == "1" && e.isJobRunning(ctx, job) {
		e.logger.Info("skip duplicate concurrent=1 job", "sysJobId", job.row.JobID, "type", job.spec.JobType, "reason", reason)
		return
	}
	queued, err := e.enqueuer.Enqueue(ctx, job.spec)
	if err != nil {
		e.logger.Error("enqueue failed", "jobId", job.row.JobID, "type", job.spec.JobType, "err", err)
		if e.store != nil {
			_ = e.store.InsertJobLog(ctx, job.row, job.row.CronExpression,
				fmt.Sprintf("事件类型: Enqueue, 任务ID: %d, 任务名称: %s, 执行于%s", job.row.JobID, job.row.JobName, time.Now().In(e.loc).Format(TimeLayout)),
				"1", err.Error())
		}
		return
	}
	if job.row.Concurrent == "1" && e.ops != nil && job.row.JobID > 0 {
		if rerr := e.ops.Set(ctx, fmt.Sprintf(runningKeyFmt, job.row.JobID), queued.JobID, runningKeyTTL); rerr != nil {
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
				job.row.JobID, job.row.JobName, time.Now().In(e.loc).Format(TimeLayout), queued.Queue, queued.Type, queued.JobID),
			"0", "")
	}
}

func (e *Engine) isJobRunning(ctx context.Context, job *scheduledJob) bool {
	if e.ops == nil || job.row.JobID <= 0 {
		return false
	}
	runKey := fmt.Sprintf(runningKeyFmt, job.row.JobID)
	prevJobID, ok, err := e.ops.Get(ctx, runKey)
	if err != nil {
		e.logger.Warn("check running key failed", "sysJobId", job.row.JobID, "err", err)
		return false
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

func (e *Engine) RunOnce(ctx context.Context, jobID int64) error {
	row, err := e.store.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	spec, err := jobs.Resolve(row.InvokeTarget, row.JobArgs, row.JobKwargs)
	if err != nil {
		return err
	}
	tmp := &scheduledJob{row: *row, spec: spec}
	e.mu.Lock()
	if cur, ok := e.jobs[jobID]; ok {
		tmp.schedule = cur.schedule
	}
	e.mu.Unlock()
	e.enqueueJob(ctx, tmp, "run")
	return nil
}

func (e *Engine) listenCommands(ctx context.Context) {
	if e.ops == nil {
		return
	}
	for ctx.Err() == nil {
		ch, closeFn := e.ops.Subscribe(ctx, CommandChannel, SyncChannel)
		e.logger.Info("listening for scheduler commands", "channels", []string{CommandChannel, SyncChannel})
	loop:
		for {
			select {
			case <-ctx.Done():
				_ = closeFn()
				return
			case msg, ok := <-ch:
				if !ok {
					break loop
				}
				e.handleCommand(ctx, msg.Channel, msg.Payload)
			}
		}
		_ = closeFn()
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (e *Engine) handleCommand(ctx context.Context, channel, raw string) {
	if channel == SyncChannel {
		if err := e.Sync(ctx); err != nil && ctx.Err() == nil {
			e.logger.Warn("sync command failed", "err", err)
		}
		return
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		e.logger.Warn("ignore bad command", "raw", truncate(raw, 200))
		return
	}
	action, _ := payload["action"].(string)
	switch action {
	case "sync":
		if err := e.Sync(ctx); err != nil && ctx.Err() == nil {
			e.logger.Warn("sync command failed", "err", err)
		}
	case "run":
		id, err := asInt64(payload["jobId"])
		if err != nil {
			e.logger.Warn("run command missing jobId")
			return
		}
		e.logger.Info("immediate run command", "jobId", id)
		if err := e.RunOnce(ctx, id); err != nil {
			e.logger.Warn("immediate run failed", "jobId", id, "err", err)
		}
	}
}

func (e *Engine) WriteHeartbeat(ctx context.Context) error {
	if e.ops == nil {
		return nil
	}
	now := time.Now().In(e.loc).Format(TimeLayout)
	body := map[string]any{
		"alive":      true,
		"role":       "scheduler",
		"engine":     "sfp-scheduler",
		"workerId":   e.workerID,
		"pid":        os.Getpid(),
		"hostname":   hostname(),
		"queueDepth": e.QueueDepth(ctx),
		"running":    []any{},
		"jobs":       e.SnapshotJobs(),
		"ts":         now,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return e.ops.Set(ctx, HeartbeatKey, string(raw), HeartbeatTTL)
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "sfp-scheduler"
	}
	return h
}

func asInt64(v any) (int64, error) {
	switch n := v.(type) {
	case float64:
		return int64(n), nil
	case int64:
		return n, nil
	case int:
		return int64(n), nil
	case json.Number:
		return n.Int64()
	case string:
		var out int64
		_, err := fmt.Sscan(n, &out)
		return out, err
	default:
		return 0, fmt.Errorf("not an id")
	}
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
