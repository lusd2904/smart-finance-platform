package scheduler

// Scheduler RunOnce, Redis pub/sub command listener, and heartbeat publishing.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"
	"unicode/utf8"

	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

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
		if err := ctxutil.Sleep(ctx, 5*time.Second); err != nil {
			return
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
