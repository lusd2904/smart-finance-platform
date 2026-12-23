package leader

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type leaderState struct {
	mu           sync.Mutex
	holder       string
	epoch        int64
	heartbeatSeq int64
	leaseUntil   time.Time
	failExec     bool
}

type leaderConnector struct{ st *leaderState }

func (c *leaderConnector) Connect(context.Context) (driver.Conn, error) {
	return &leaderConn{st: c.st}, nil
}
func (c *leaderConnector) Driver() driver.Driver { return nil }

type leaderConn struct{ st *leaderState }

func (c *leaderConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *leaderConn) Close() error                        { return nil }
func (c *leaderConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

func (c *leaderConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.st.failExec {
		return nil, errors.New("simulated db error")
	}
	q := strings.ToUpper(strings.TrimSpace(query))
	switch {
	case strings.HasPrefix(q, "CREATE TABLE") || strings.HasPrefix(q, "ALTER TABLE"):
		return driver.RowsAffected(0), nil
	case strings.Contains(q, "INSERT IGNORE INTO SFP_CLUSTER_LEADER"):
		if c.st.holder != "" {
			return driver.RowsAffected(0), nil
		}
		holder, _ := args[1].Value.(string)
		ttlSec, _ := args[2].Value.(int64)
		c.st.holder = holder
		c.st.epoch = 1
		c.st.leaseUntil = time.Now().UTC().Truncate(time.Second).Add(time.Duration(ttlSec) * time.Second)
		return driver.RowsAffected(1), nil
	case strings.Contains(q, "SET EPOCH = EPOCH + 1"):
		holder, _ := args[0].Value.(string)
		ttlSec, _ := args[1].Value.(int64)
		if c.st.holder != "" && !c.st.leaseUntil.After(time.Now().UTC()) {
			c.st.epoch++
			c.st.holder = holder
			c.st.leaseUntil = time.Now().UTC().Truncate(time.Second).Add(time.Duration(ttlSec) * time.Second)
			return driver.RowsAffected(1), nil
		}
		return driver.RowsAffected(0), nil
	case strings.Contains(q, "UPDATE SFP_CLUSTER_LEADER") && strings.Contains(q, "LEASE_UNTIL > UTC_TIMESTAMP()"):
		ttlSec, _ := args[0].Value.(int64)
		holder, _ := args[2].Value.(string)
		if c.st.holder == holder && c.st.leaseUntil.After(time.Now().UTC()) {
			nextLease := time.Now().UTC().Truncate(time.Second).Add(time.Duration(ttlSec) * time.Second)
			changed := !nextLease.Equal(c.st.leaseUntil) || strings.Contains(q, "HEARTBEAT_SEQ")
			c.st.leaseUntil = nextLease
			if strings.Contains(q, "HEARTBEAT_SEQ") {
				c.st.heartbeatSeq++
			}
			if !changed {
				return driver.RowsAffected(0), nil // Simulates MySQL changed-rows=0 within same second
			}
			return driver.RowsAffected(1), nil
		}
		return driver.RowsAffected(0), nil
	case strings.Contains(q, "SET LEASE_UNTIL = DATE_SUB(UTC_TIMESTAMP(), INTERVAL 1 SECOND)"):
		holder, _ := args[1].Value.(string)
		if c.st.holder == holder {
			c.st.leaseUntil = time.Now().UTC().Add(-time.Second)
			return driver.RowsAffected(1), nil
		}
		return driver.RowsAffected(0), nil
	case strings.Contains(q, "DELETE FROM SFP_CLUSTER_LEADER"):
		return nil, errors.New("DELETE FROM sfp_cluster_leader must not be used (breaks monotonic epoch)")
	}
	return driver.RowsAffected(0), nil
}

func (c *leaderConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.st.holder == "" {
		return &leaderRows{}, nil
	}
	valid := int64(0)
	if c.st.leaseUntil.After(time.Now().UTC()) {
		valid = 1
	}
	return &leaderRows{
		rows: [][]driver.Value{{c.st.holder, c.st.epoch, valid}},
	}, nil
}

type leaderRows struct {
	rows [][]driver.Value
	idx  int
}

func (r *leaderRows) Columns() []string { return []string{"holder_id", "epoch", "valid"} }
func (r *leaderRows) Close() error      { return nil }
func (r *leaderRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestLockerAcquireRenewTakeoverRelease(t *testing.T) {
	st := &leaderState{}
	db := sql.OpenDB(&leaderConnector{st: st})
	defer db.Close()

	ctx := context.Background()
	a := New(db, "scheduler", "node-a", 2*time.Second)
	if a.ttlSec != 5 || a.TTL() != 5*time.Second {
		t.Fatalf("short ttl must clamp to 5s, got %d (%s)", a.ttlSec, a.TTL())
	}
	b := New(db, "scheduler", "node-b", 20*time.Second)

	if _, err := (*Locker)(nil).Inspect(ctx); err == nil {
		t.Fatal("nil locker Inspect must return error, not panic")
	}

	if err := a.EnsureTable(ctx); err != nil {
		t.Fatal(err)
	}
	_ = b.EnsureTable(ctx)
	lease, err := a.Inspect(ctx)
	if err != nil || lease.Held || lease.HolderID != "" {
		t.Fatalf("empty inspect got %+v err=%v", lease, err)
	}

	leaseA, err := a.TryAcquire(ctx)
	if err != nil || !leaseA.Held || leaseA.HolderID != "node-a" || leaseA.Epoch != 1 {
		t.Fatalf("node-a acquire failed: %+v err=%v", leaseA, err)
	}

	leaseB, err := b.TryAcquire(ctx)
	if err != nil || leaseB.Held || leaseB.HolderID != "node-a" {
		t.Fatalf("node-b must not steal active lease: %+v err=%v", leaseB, err)
	}
	if ok, rerr := b.Renew(ctx); rerr != nil || ok {
		t.Fatalf("non-owner renew must return false, ok=%v err=%v", ok, rerr)
	}
	// Same-second renew must succeed via heartbeat_seq even when truncated DATETIME matches.
	if ok, rerr := a.Renew(ctx); rerr != nil || !ok {
		t.Fatalf("owner same-second renew failed, ok=%v err=%v", ok, rerr)
	}

	// Simulate lease expiry: same holder re-acquiring MUST bump epoch (no silent zombie revival).
	st.mu.Lock()
	st.leaseUntil = time.Now().UTC().Add(-time.Second)
	st.mu.Unlock()
	leaseA2, err := a.TryAcquire(ctx)
	if err != nil || !leaseA2.Held || leaseA2.Epoch != 2 {
		t.Fatalf("same-holder expired reacquire must bump epoch to 2: %+v err=%v", leaseA2, err)
	}

	// Simulate lease expiry so node-b takes over with epoch increment
	st.mu.Lock()
	st.leaseUntil = time.Now().UTC().Add(-time.Second)
	st.mu.Unlock()

	leaseB, err = b.TryAcquire(ctx)
	if err != nil || !leaseB.Held || leaseB.HolderID != "node-b" || leaseB.Epoch != 3 {
		t.Fatalf("expired takeover failed: %+v err=%v", leaseB, err)
	}
	if err := a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if cur, err := b.Inspect(ctx); err != nil || !cur.Held || cur.HolderID != "node-b" {
		t.Fatalf("non-owner Release must not evict current holder: %+v err=%v", cur, err)
	}
	if err := b.Release(ctx); err != nil {
		t.Fatal(err)
	}
	// Release must expire lease_until in place (NOT DELETE row) so epoch stays intact and strictly monotonic.
	cur, err := b.Inspect(ctx)
	if err != nil || cur.Held || cur.HolderID != "node-b" || cur.Epoch != 3 {
		t.Fatalf("owner Release must expire lease while preserving row & epoch=3: %+v err=%v", cur, err)
	}
	if ok, rerr := b.Renew(ctx); rerr != nil || ok {
		t.Fatalf("released owner Renew must return false, ok=%v err=%v", ok, rerr)
	}

	// Next takeover after graceful Release must advance epoch 3 -> 4 (never reset to 1).
	leaseA3, err := a.TryAcquire(ctx)
	if err != nil || !leaseA3.Held || leaseA3.HolderID != "node-a" || leaseA3.Epoch != 4 {
		t.Fatalf("post-Release takeover must advance epoch to 4: %+v err=%v", leaseA3, err)
	}

	// Same-holder graceful Release followed by re-acquire must also advance epoch 4 -> 5.
	if err := a.Release(ctx); err != nil {
		t.Fatal(err)
	}
	leaseA4, err := a.TryAcquire(ctx)
	if err != nil || !leaseA4.Held || leaseA4.HolderID != "node-a" || leaseA4.Epoch != 5 {
		t.Fatalf("same-holder post-Release reacquire must advance epoch to 5: %+v err=%v", leaseA4, err)
	}
	if err := (*Locker)(nil).Release(ctx); err != nil {
		t.Fatalf("nil locker Release must be nil, got %v", err)
	}
}
