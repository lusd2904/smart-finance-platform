package llm

import (
	"context"
	"sync"
)

// RunRegistry tracks in-flight chat runs for cancellation.
type RunRegistry struct {
	mu   sync.Mutex
	runs map[string]runEntry
}

// runEntry 记录运行的取消函数与归属用户（S3：Cancel 时校验归属，owner=0 表示未绑定用户）。
type runEntry struct {
	cancel context.CancelFunc
	owner  int64
}

func NewRunRegistry() *RunRegistry {
	return &RunRegistry{runs: make(map[string]runEntry)}
}

func (r *RunRegistry) Register(runID string, cancel context.CancelFunc) {
	r.RegisterOwner(runID, 0, cancel)
}

// RegisterOwner 注册一个归属于 owner 用户的运行。
func (r *RunRegistry) RegisterOwner(runID string, owner int64, cancel context.CancelFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if prev, ok := r.runs[runID]; ok {
		prev.cancel()
	}
	r.runs[runID] = runEntry{cancel: cancel, owner: owner}
}

func (r *RunRegistry) Cancel(runID string) bool {
	r.mu.Lock()
	e, ok := r.runs[runID]
	if ok {
		delete(r.runs, runID)
	}
	r.mu.Unlock()
	if ok {
		e.cancel()
	}
	return ok
}

// CancelOwner 仅当运行归属于 owner 时才取消（S3）。
func (r *RunRegistry) CancelOwner(runID string, owner int64) bool {
	r.mu.Lock()
	e, ok := r.runs[runID]
	if ok && e.owner != owner {
		ok = false
	}
	if ok {
		delete(r.runs, runID)
	}
	r.mu.Unlock()
	if ok {
		e.cancel()
	}
	return ok
}

func (r *RunRegistry) Done(runID string) {
	r.mu.Lock()
	delete(r.runs, runID)
	r.mu.Unlock()
}
