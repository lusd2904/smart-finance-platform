package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/cron"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/jobs"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/queue"
	"github.com/lusd2904/smart-finance-platform/services/sfp-scheduler/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/leader"
)

type fakeLocker struct {
	mu           sync.Mutex
	ensureCalls  int
	acquireSeq   []bool
	renewSeq     []bool
	renewFn      func(call int) (bool, error)
	acquireCalls int
	renewCalls   int
	releaseCalls int
}

func (f *fakeLocker) EnsureTable(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensureCalls++
	return nil
}

func (f *fakeLocker) TryAcquire(context.Context) (leader.Lease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	idx := f.acquireCalls
	f.acquireCalls++
	held := true
	if idx < len(f.acquireSeq) {
		held = f.acquireSeq[idx]
	}
	return leader.Lease{Held: held, Epoch: int64(idx + 1)}, nil
}

func (f *fakeLocker) Renew(context.Context) (bool, error) {
	f.mu.Lock()
	idx := f.renewCalls
	f.renewCalls++
	fn := f.renewFn
	seq := f.renewSeq
	f.mu.Unlock()
	if fn != nil {
		return fn(idx)
	}
	if idx < len(seq) {
		return seq[idx], nil
	}
	return true, nil
}

func (f *fakeLocker) Release(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseCalls++
	return nil
}

type memRedisOps struct {
	mu       sync.Mutex
	kv       map[string]string
	hashes   map[string]map[string]bool
	lists    map[string][]string
	setNXErr error
}

func newMemRedisOps() *memRedisOps {
	return &memRedisOps{
		kv:     map[string]string{},
		hashes: map[string]map[string]bool{},
		lists:  map[string][]string{},
	}
}

func (m *memRedisOps) SetNX(_ context.Context, key, val string, _ time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.setNXErr != nil {
		return false, m.setNXErr
	}
	if _, ok := m.kv[key]; ok {
		return false, nil
	}
	m.kv[key] = val
	return true, nil
}

func (m *memRedisOps) Get(_ context.Context, key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.kv[key]
	return v, ok, nil
}

func (m *memRedisOps) Set(_ context.Context, key, val string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kv[key] = val
	return nil
}

func (m *memRedisOps) Del(_ context.Context, keys ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, k := range keys {
		delete(m.kv, k)
	}
	return nil
}

func (m *memRedisOps) RenewLock(_ context.Context, key, owner string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kv[key] != owner {
		return errors.New("lock not owned")
	}
	return nil
}

func (m *memRedisOps) ReleaseLock(_ context.Context, key, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kv[key] == owner {
		delete(m.kv, key)
	}
	return nil
}

func (m *memRedisOps) HExists(_ context.Context, key, field string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		return false, nil
	}
	return m.hashes[key][field], nil
}

func (m *memRedisOps) LRange(_ context.Context, key string, _, _ int64) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]string, len(m.lists[key]))
	copy(cp, m.lists[key])
	return cp, nil
}

func (m *memRedisOps) Subscribe(ctx context.Context, _ ...string) (<-chan pubsubMsg, func() error) {
	ch := make(chan pubsubMsg)
	return ch, func() error { return nil }
}

type fakeJobStore struct {
	mu   sync.Mutex
	rows []store.JobRow
	logs int
}

func (f *fakeJobStore) ListJobs(context.Context) ([]store.JobRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]store.JobRow, len(f.rows))
	copy(cp, f.rows)
	return cp, nil
}

func (f *fakeJobStore) GetJob(_ context.Context, jobID int64) (*store.JobRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.rows {
		if f.rows[i].JobID == jobID {
			cp := f.rows[i]
			return &cp, nil
		}
	}
	return nil, errors.New("not found")
}

func (f *fakeJobStore) InsertJobLog(context.Context, store.JobRow, string, string, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs++
	return nil
}

type fakeEnqueuer struct {
	ops   *memRedisOps
	seq   atomic.Int64
	block chan struct{}
	onCtx func(ctx context.Context)
	jobs  []queue.Job
	mu    sync.Mutex
	err   error
}

func (f *fakeEnqueuer) Enqueue(ctx context.Context, spec jobs.Spec) (queue.Job, error) {
	if f.err != nil {
		return queue.Job{}, f.err
	}
	if f.onCtx != nil {
		f.onCtx(ctx)
	}
	if f.block != nil {
		select {
		case <-ctx.Done():
			return queue.Job{}, ctx.Err()
		case <-f.block:
		}
	}
	if ctx.Err() != nil {
		return queue.Job{}, ctx.Err()
	}
	id := fmt.Sprintf("job-%d", f.seq.Add(1))
	j := queue.Job{
		Type:  spec.JobType,
		Queue: string(jobs.GroupFor(spec.JobType)),
		JobID: id,
	}
	if f.ops != nil {
		qKey := jobs.QueueKey(jobs.GroupFor(spec.JobType))
		raw, _ := json.Marshal(j)
		f.ops.mu.Lock()
		f.ops.lists[qKey] = append(f.ops.lists[qKey], string(raw))
		f.ops.mu.Unlock()
		ticketRaw, _ := json.Marshal(queue.Ticket{
			Accepted: true, JobID: id, Type: j.Type, Queue: j.Queue, Status: "queued",
		})
		_ = f.ops.Set(ctx, fmt.Sprintf(queue.TicketKeyFmt, id), string(ticketRaw), time.Hour)
	}
	f.mu.Lock()
	f.jobs = append(f.jobs, j)
	f.mu.Unlock()
	return j, nil
}

func (f *fakeEnqueuer) Depth(context.Context) int64 { return 0 }

func (f *fakeEnqueuer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.jobs)
}

func TestBuildWorkerIDUniqueWithSameHostAndPID1(t *testing.T) {
	id1 := BuildWorkerID("sfp-scheduler", 1)
	id2 := BuildWorkerID("sfp-scheduler", 1)
	if id1 == id2 {
		t.Fatalf("expected unique worker IDs for PID=1, got identical %q", id1)
	}
	if len(id1) > 128 {
		t.Fatalf("worker ID length %d exceeds VARCHAR(128)", len(id1))
	}
}

func TestEngineStateMachineNonRecursiveAndLossCancelsEnqueue(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ops := newMemRedisOps()
	locker := &fakeLocker{
		// First try fails (standby), second acquires, third (after renewal loss) re-acquires.
		acquireSeq: []bool{false, true, true},
		// First renewal fails -> triggers transition back to standby; subsequent succeed.
		renewSeq: []bool{false, true, true},
	}
	enq := &fakeEnqueuer{ops: ops}
	st := &fakeJobStore{}
	cfg := config.Config{
		LockTTL:           time.Second,
		LockRenewInterval: 25 * time.Millisecond,
		SyncInterval:      time.Second,
		HeartbeatInterval: time.Second,
	}
	eng := &Engine{
		cfg:             cfg,
		store:           st,
		enqueuer:        enq,
		ops:             ops,
		locker:          locker,
		loc:             time.UTC,
		logger:          logger,
		workerID:        BuildWorkerID("scheduler-test", 1),
		acquireInterval: 10 * time.Millisecond,
		fireInterval:    15 * time.Millisecond,
		jobs:            map[int64]*scheduledJob{},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := eng.Run(ctx)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected Run error: %v", err)
	}

	if locker.ensureCalls != 1 {
		t.Fatalf("expected EnsureTable called once, got %d", locker.ensureCalls)
	}
	if locker.acquireCalls < 3 {
		t.Fatalf("expected state machine to transition standby->leader->standby->leader, acquireCalls=%d", locker.acquireCalls)
	}
	if locker.renewCalls < 1 {
		t.Fatalf("expected renewal goroutine to run, renewCalls=%d", locker.renewCalls)
	}
	if locker.releaseCalls < 1 {
		t.Fatalf("expected Release called on exit, releaseCalls=%d", locker.releaseCalls)
	}
	if eng.IsLeader() || eng.Running() {
		t.Fatalf("expected leader=%v running=%v both false after stop", eng.IsLeader(), eng.Running())
	}
}

func TestEngineLockLossCancelsInFlightEnqueueImmediately(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ops := newMemRedisOps()
	enqueueStarted := make(chan struct{})
	enqueueCanceled := make(chan struct{})
	var startOnce, cancelOnce sync.Once

	locker := &fakeLocker{
		renewFn: func(_ int) (bool, error) {
			select {
			case <-enqueueStarted:
				// Once Enqueue is in-flight/blocked, simulate immediate lease loss.
				return false, nil
			default:
				return true, nil
			}
		},
	}
	enq := &fakeEnqueuer{
		ops:   ops,
		block: make(chan struct{}), // blocks until ctx is canceled
		onCtx: func(c context.Context) {
			startOnce.Do(func() { close(enqueueStarted) })
			go func() {
				<-c.Done()
				cancelOnce.Do(func() { close(enqueueCanceled) })
			}()
		},
	}
	st := &fakeJobStore{
		rows: []store.JobRow{
			{
				JobID:          101,
				JobName:        "slow-enqueue",
				InvokeTarget:   "finance_briefings",
				CronExpression: "* * * * * ?",
				MisfirePolicy:  "3",
				Concurrent:     "0",
				Status:         "0",
			},
		},
	}
	eng := &Engine{
		cfg: config.Config{
			LockTTL:           time.Second,
			LockRenewInterval: 20 * time.Millisecond,
			SyncInterval:      5 * time.Second,
			HeartbeatInterval: 5 * time.Second,
		},
		store:           st,
		enqueuer:        enq,
		ops:             ops,
		locker:          locker,
		loc:             time.UTC,
		logger:          logger,
		workerID:        BuildWorkerID("scheduler-test", 1),
		acquireInterval: 500 * time.Millisecond,
		fireInterval:    20 * time.Millisecond,
		jobs:            map[int64]*scheduledJob{},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- eng.Run(ctx)
	}()

	select {
	case <-enqueueStarted:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("timed out waiting for cron tick to start Enqueue")
	}

	select {
	case <-enqueueCanceled:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("expected dedicated renewal goroutine to cancel blocked Enqueue immediately on lock loss")
	}

	cancel()
	<-done
}

func TestEngineConcurrent1DedupPreventsDuplicateEnqueue(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ops := newMemRedisOps()
	enq := &fakeEnqueuer{ops: ops}
	eng := &Engine{
		cfg:      config.Config{LockTTL: time.Minute},
		enqueuer: enq,
		ops:      ops,
		loc:      time.UTC,
		logger:   logger,
		workerID: "w1",
		jobs:     map[int64]*scheduledJob{},
	}
	eng.setLeader(true)

	sched, err := cron.Parse("0 0 12 * * ?", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	spec1, err := jobs.Resolve("eod_kline_sync", "", `{"market":"US"}`)
	if err != nil {
		t.Fatal(err)
	}
	spec2, err := jobs.Resolve("learner_run", "", "")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	eng.jobs[123] = &scheduledJob{
		row:      store.JobRow{JobID: 123, JobName: "eod-us", Concurrent: "1", MisfirePolicy: "3"},
		schedule: sched,
		next:     now.Add(-time.Second),
		spec:     spec1,
	}
	eng.jobs[200] = &scheduledJob{
		row:      store.JobRow{JobID: 200, JobName: "learner", Concurrent: "1", MisfirePolicy: "3"},
		schedule: sched,
		next:     now.Add(-time.Second),
		spec:     spec2,
	}
	eng.jobs[300] = &scheduledJob{
		row:      store.JobRow{JobID: 300, JobName: "allow-conc", Concurrent: "0", MisfirePolicy: "3"},
		schedule: sched,
		next:     now.Add(-time.Second),
		spec:     spec1,
	}

	// Round 1: all 3 jobs enqueue.
	eng.fireDue(context.Background(), now)
	if enq.count() != 3 {
		t.Fatalf("round 1 expected 3 enqueues, got %d", enq.count())
	}

	// Round 2: jobs 123 & 200 are still in queue/running, so concurrent=1 skips them; job 300 (concurrent=0) still fires!
	eng.jobs[123].next = now
	eng.jobs[200].next = now
	eng.jobs[300].next = now
	eng.fireDue(context.Background(), now.Add(time.Second))
	if enq.count() != 4 {
		t.Fatalf("round 2 expected only job 300 to enqueue (total 4), got %d", enq.count())
	}

	// Simulate market-worker completing job 123 (ticket status="done") and notify-worker completing job 200 (removed from llm queue).
	prev123, ok, _ := ops.Get(context.Background(), fmt.Sprintf(runningKeyFmt, 123))
	if !ok || prev123 == "" {
		t.Fatalf("expected running marker for job 123")
	}
	_ = ops.Set(context.Background(), fmt.Sprintf(queue.TicketKeyFmt, prev123), `{"status":"done"}`, time.Hour)
	ops.mu.Lock()
	delete(ops.lists, jobs.QueueKey(jobs.QueueLLM))
	ops.mu.Unlock()

	eng.jobs[123].next = now
	eng.jobs[200].next = now
	eng.jobs[300].next = now
	eng.fireDue(context.Background(), now.Add(2*time.Second))
	if enq.count() != 7 {
		t.Fatalf("round 3 expected all 3 jobs to enqueue after completion (total 7), got %d", enq.count())
	}

	// Simulate external sfp:job:running:{jobId} lock marker without ticket -> must skip!
	_ = ops.Set(context.Background(), "sfp:job:running:123", "external-worker-1", time.Minute)
	eng.jobs[123].next = now
	eng.jobs[200].next = now.Add(time.Hour)
	eng.jobs[300].next = now.Add(time.Hour)
	eng.fireDue(context.Background(), now.Add(3*time.Second))
	if enq.count() != 7 {
		t.Fatalf("expected external running marker to skip job 123, got %d", enq.count())
	}

	// P5: active_idx:<queue> allows O(1) active detection without scanning list items.
	_ = ops.Del(context.Background(), fmt.Sprintf(runningKeyFmt, 123))
	_ = ops.Set(context.Background(), fmt.Sprintf(runningKeyFmt, 200), "job-idx-only", time.Minute)
	eng.enqueued.Store(int64(200), "job-idx-only")
	ops.mu.Lock()
	if ops.hashes == nil {
		ops.hashes = map[string]map[string]bool{}
	}
	ops.hashes[jobspec.ActiveIndexKey(jobspec.QueueLLM)] = map[string]bool{"job-idx-only": true}
	ops.mu.Unlock()
	activeIdx, qErr := eng.isJobIDActiveInQueues(context.Background(), "job-idx-only", jobs.QueueKey(jobs.QueueLLM), "sfp:job:processing:llm")
	if qErr != nil || !activeIdx {
		t.Fatalf("expected active_idx lookup to report active=true, got active=%v err=%v", activeIdx, qErr)
	}
}

func TestEngineLeaseFenceBlocksStaleDispatchAndDemotes(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ops := newMemRedisOps()
	enq := &fakeEnqueuer{ops: ops}
	locker := &fakeLocker{renewSeq: []bool{false}}

	sched, err := cron.Parse("* * * * * ?", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := jobs.Resolve("sentiment_collect", "", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	eng := &Engine{
		cfg:      config.Config{LockTTL: 2 * time.Second},
		enqueuer: enq,
		ops:      ops,
		locker:   locker,
		loc:      time.UTC,
		logger:   logger,
		workerID: "w-stale",
		jobs: map[int64]*scheduledJob{
			100: {
				row:      store.JobRow{JobID: 100, JobName: "stale-fence", Concurrent: "0", MisfirePolicy: "3"},
				schedule: sched,
				next:     now.Add(-time.Second),
				spec:     spec,
			},
		},
	}
	eng.setLeader(true)
	eng.setRunning(true)
	// Simulate sleep/pause longer than LockTTL/2 (1s) so fireDue must synchronously check lease.
	eng.markRenewed(now.Add(-3 * time.Second))

	eng.fireDue(context.Background(), now)

	if enq.count() != 0 {
		t.Fatalf("stale lease must block dispatch, got enqueued=%d", enq.count())
	}
	if eng.IsLeader() || eng.Running() {
		t.Fatal("failed synchronous lease check must demote leader & running flags")
	}

	// When renewal succeeds after a stale gap, fireDue refreshes lastRenewNano and dispatches.
	lockerOK := &fakeLocker{renewSeq: []bool{true}}
	eng.locker = lockerOK
	eng.setLeader(true)
	eng.setRunning(true)
	eng.markRenewed(now.Add(-3 * time.Second))
	eng.fireDue(context.Background(), now)
	if enq.count() != 1 || !eng.IsLeader() {
		t.Fatalf("expected valid lease renewal to dispatch job=1 and stay leader, got count=%d leader=%v", enq.count(), eng.IsLeader())
	}
}

func TestAsInt64RejectsMalformedAndClearJobsWorks(t *testing.T) {
	if _, err := asInt64("12abc"); err == nil {
		t.Fatal("expected error for trailing garbage 12abc")
	}
	if v, err := asInt64(" 42 "); err != nil || v != 42 {
		t.Fatalf("asInt64(' 42 ') = %d, %v", v, err)
	}
	eng := &Engine{jobs: map[int64]*scheduledJob{1: {}}}
	eng.clearJobs()
	if eng.JobCount() != 0 {
		t.Fatalf("clearJobs failed: count=%d", eng.JobCount())
	}
}
func TestEnqueueJobReturnsConcurrentClaimError(t *testing.T) {
	wantErr := errors.New("redis unavailable")
	ops := newMemRedisOps()
	ops.setNXErr = wantErr
	eng := &Engine{ops: ops, enqueuer: &fakeEnqueuer{}, workerID: "worker", logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	job := &scheduledJob{row: store.JobRow{JobID: 42, Concurrent: "1"}, spec: jobs.Spec{JobType: "sentiment_collect"}}
	if err := eng.enqueueJob(context.Background(), job, "test"); !errors.Is(err, wantErr) {
		t.Fatalf("enqueueJob error=%v want %v", err, wantErr)
	}
}

func TestFireDuePolicyOneUsesIndependentRetryBudget(t *testing.T) {
	sched, err := cron.Parse("0 0 12 * * ?", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	enq := &fakeEnqueuer{err: errors.New("queue unavailable")}
	eng := &Engine{
		enqueuer: enq,
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		jobs: map[int64]*scheduledJob{1: {
			row:      store.JobRow{JobID: 1, Concurrent: "0", MisfirePolicy: "1"},
			schedule: sched,
			next:     now.Add(-time.Second),
		}},
	}
	eng.setLeader(true)
	eng.fireDue(context.Background(), now)
	deadline := eng.jobs[1].retryUntil
	if deadline.IsZero() || !deadline.Equal(now.Add(policy1RetryBudget)) {
		t.Fatalf("retry deadline=%v want %v", deadline, now.Add(policy1RetryBudget))
	}

	retryNow := now.Add(4 * time.Minute)
	eng.jobs[1].next = retryNow.Add(-time.Second)
	eng.fireDue(context.Background(), retryNow)
	if !eng.jobs[1].retryUntil.Equal(deadline) || !eng.jobs[1].next.Equal(retryNow.Add(enqueueRetryDelay)) {
		t.Fatalf("retry state after 4m: deadline=%v next=%v", eng.jobs[1].retryUntil, eng.jobs[1].next)
	}

	expiredNow := now.Add(6 * time.Minute)
	eng.jobs[1].next = expiredNow.Add(-time.Second)
	eng.fireDue(context.Background(), expiredNow)
	if !eng.jobs[1].next.After(expiredNow) {
		t.Fatalf("expired retry budget should leave the regular schedule next=%v now=%v", eng.jobs[1].next, expiredNow)
	}
}

func TestSameScheduleIncludesConcurrent(t *testing.T) {
	base := store.JobRow{CronExpression: "0 * * * *", Concurrent: "0"}
	changed := base
	changed.Concurrent = "1"
	if sameSchedule(base, changed) {
		t.Fatal("concurrent change must invalidate cached schedule")
	}
}

func TestRunOnceReturnsEnqueueError(t *testing.T) {
	wantErr := errors.New("queue unavailable")
	eng := &Engine{store: &fakeJobStore{rows: []store.JobRow{{JobID: 7, InvokeTarget: "sentiment_collect"}}}, enqueuer: &fakeEnqueuer{err: wantErr}, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), loc: time.UTC, jobs: map[int64]*scheduledJob{}}
	if err := eng.RunOnce(context.Background(), 7); !errors.Is(err, wantErr) {
		t.Fatalf("RunOnce error=%v want %v", err, wantErr)
	}
}

func TestRunningMarkerTTLAlignsWithSlowMarketAndLLMJobs(t *testing.T) {
	eng := &Engine{}
	for jt := range jobspec.SlowMarketJobTypes {
		ttl := eng.runningMarkerTTL(&scheduledJob{spec: jobs.Spec{JobType: jt}})
		if ttl < 2*time.Hour {
			t.Fatalf("slow market job %q marker TTL=%v must cover >= 2h worker budget", jt, ttl)
		}
	}
	for jt := range jobspec.SlowLLMJobTypes {
		ttl := eng.runningMarkerTTL(&scheduledJob{spec: jobs.Spec{JobType: jt}})
		if ttl < 2*time.Hour {
			t.Fatalf("slow LLM job %q marker TTL=%v must cover >= 2h budget", jt, ttl)
		}
	}
	for _, fast := range []string{"market_heat_snapshot", "bark_push", "feishu_push", "factor_scan"} {
		ttl := eng.runningMarkerTTL(&scheduledJob{spec: jobs.Spec{JobType: fast}})
		if ttl != runningKeyTTL {
			t.Fatalf("fast job %q marker TTL=%v want %v", fast, ttl, runningKeyTTL)
		}
	}
}
