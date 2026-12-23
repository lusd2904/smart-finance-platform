package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type haltTestConn struct {
	queryFn func(query string, args []driver.Value) (driver.Rows, error)
}

func (c *haltTestConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *haltTestConn) Driver() driver.Driver                        { return nil }
func (c *haltTestConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *haltTestConn) Close() error                                 { return nil }
func (c *haltTestConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *haltTestConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	args := make([]driver.Value, len(named))
	for i, nv := range named {
		args[i] = nv.Value
	}
	return c.queryFn(query, args)
}

type haltTestRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *haltTestRows) Columns() []string { return r.cols }
func (r *haltTestRows) Close() error      { return nil }
func (r *haltTestRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestNewHaltCheckerUsesMySQLTradeHaltStateFallback(t *testing.T) {
	// 1. Both Redis and DB nil -> Fail-Closed
	chkNil := newHaltChecker(nil, nil)
	if st, err := chkNil(context.Background()); !st.Halted || err == nil {
		t.Fatalf("nil redis and nil db must fail closed, got st=%+v err=%v", st, err)
	}

	// 2. Redis nil, DB returns user halt row -> Halted=true
	conn := &haltTestConn{
		queryFn: func(query string, args []driver.Value) (driver.Rows, error) {
			if !strings.Contains(query, "FROM trade_halt_state") {
				t.Fatalf("expected query on trade_halt_state, got %s", query)
			}
			if len(args) >= 1 && args[0] == "user:7" {
				return &haltTestRows{
					cols: []string{"halted", "reason", "by_user", "updated_at"},
					rows: [][]driver.Value{{int64(1), "人工紧急停机", "admin", "2026-12-23 12:00:00"}},
				}, nil
			}
			return &haltTestRows{cols: []string{"halted", "reason", "by_user", "updated_at"}}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()

	chk := newHaltChecker(nil, db)
	ctxUser := tradeexec.WithHaltUserID(context.Background(), 7)
	st, err := chk(ctxUser)
	if err != nil || !st.Halted || st.Reason != "人工紧急停机" {
		t.Fatalf("expected halted from MySQL trade_halt_state, got st=%+v err=%v", st, err)
	}

	// Unhalted user passes when global and user rows absent
	ctxOther := tradeexec.WithHaltUserID(context.Background(), 8)
	st2, err2 := chk(ctxOther)
	if err2 != nil || st2.Halted {
		t.Fatalf("expected non-halted for user 8, got st=%+v err=%v", st2, err2)
	}

	// 3. DB error -> Fail-Closed
	errDB := sql.OpenDB(&haltTestConn{
		queryFn: func(string, []driver.Value) (driver.Rows, error) {
			return nil, errors.New("mysql connection lost")
		},
	})
	defer errDB.Close()
	chkErr := newHaltChecker(nil, errDB)
	if stErr, err := chkErr(ctxUser); !stErr.Halted || err == nil {
		t.Fatalf("db error must fail closed, got st=%+v err=%v", stErr, err)
	}
}

func TestRenderMetricsWithZeroUnknownPreinitialized(t *testing.T) {
	reg := metrics.New("quant-worker")

	// 1) Startup with zero orders: sfp_orders_total{service="quant-worker",outcome="unknown"} 0 is exported.
	out0 := renderMetricsWithZeroUnknown(reg, "quant-worker")
	if !strings.Contains(out0, "# TYPE sfp_orders_total counter\n") ||
		!strings.Contains(out0, `sfp_orders_total{service="quant-worker",outcome="unknown"} 0`+"\n") {
		t.Fatalf("startup metrics must pre-initialize unknown counter to 0, got:\n%s", out0)
	}

	// 2) After a submitted order (still 0 unknown): single # TYPE block contains both unknown=0 and submitted=1.
	reg.IncCounter("sfp_orders_total", "outcome", "submitted")
	out1 := renderMetricsWithZeroUnknown(reg, "quant-worker")
	if strings.Count(out1, "# TYPE sfp_orders_total counter") != 1 {
		t.Fatalf("expected single # TYPE sfp_orders_total counter block, got:\n%s", out1)
	}
	if !strings.Contains(out1, `sfp_orders_total{service="quant-worker",outcome="unknown"} 0`+"\n") ||
		!strings.Contains(out1, `sfp_orders_total{service="quant-worker",outcome="submitted"} 1`+"\n") {
		t.Fatalf("expected both unknown=0 and submitted=1, got:\n%s", out1)
	}

	// 3) After an unknown order: unknown=1 exported with no duplicate unknown=0 line.
	reg.IncCounter("sfp_orders_total", "outcome", "unknown")
	out2 := renderMetricsWithZeroUnknown(reg, "quant-worker")
	if strings.Contains(out2, `sfp_orders_total{service="quant-worker",outcome="unknown"} 0`) {
		t.Fatalf("must not emit duplicate zero line once unknown counter incremented:\n%s", out2)
	}
	if !strings.Contains(out2, `sfp_orders_total{service="quant-worker",outcome="unknown"} 1`+"\n") {
		t.Fatalf("expected unknown=1, got:\n%s", out2)
	}
}
