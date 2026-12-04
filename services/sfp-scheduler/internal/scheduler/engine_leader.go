package scheduler

// Scheduler leader-lease acquisition, renewal loop, and lock release.

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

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

func (e *Engine) clearJobs() {
	e.mu.Lock()
	e.jobs = map[int64]*scheduledJob{}
	e.mu.Unlock()
}

func (e *Engine) runLeaderSession(ctx context.Context) {
	leadCtx, leadCancel := context.WithCancel(ctx)
	e.setLeadCancel(leadCancel)
	defer func() {
		leadCancel()
		e.setLeadCancel(nil)
	}()

	e.clearJobs()
	e.setLeader(true)
	e.markRenewed(time.Now())
	e.logger.Info("acquired scheduler lock", "worker", e.workerID, "tz", e.loc.String())

	// High-priority dedicated lock renewal goroutine: immediately cancels leadCtx on
	// lease loss so initial Sync / fireDue / enqueue abort immediately without waiting on slow I/O.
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
				attemptAt := time.Now()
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
				e.markRenewed(attemptAt)
			}
		}
	}()

	// Initial Sync must succeed before starting fireTick or marking running=true.
	syncBackoff := time.Second
	for {
		if leadCtx.Err() != nil {
			leadCancel()
			<-renewDone
			e.release(context.Background())
			return
		}
		sCtx, sCancel := context.WithTimeout(leadCtx, 15*time.Second)
		err := e.Sync(sCtx)
		sCancel()
		if err == nil {
			break
		}
		if leadCtx.Err() == nil {
			e.logger.Error("initial job sync failed; retrying before dispatch", "err", err, "backoff", syncBackoff.String())
		}
		if sleepErr := ctxutil.Sleep(leadCtx, syncBackoff); sleepErr != nil {
			leadCancel()
			<-renewDone
			e.release(context.Background())
			return
		}
		syncBackoff *= 2
		if syncBackoff > 10*time.Second {
			syncBackoff = 10 * time.Second
		}
	}
	e.setRunning(true)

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
	e.renewMu.Lock()
	defer e.renewMu.Unlock()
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
	rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if e.ops != nil {
		_ = e.ops.ReleaseLock(rCtx, LockKey, e.workerID)
	}
	if e.locker != nil {
		_ = e.locker.Release(rCtx)
	}
	e.clearJobs()
	e.setLeader(false)
	e.setRunning(false)
}

func (e *Engine) setLeader(v bool) {
	e.leader.Store(v)
}

func (e *Engine) setRunning(v bool) {
	e.running.Store(v)
}
