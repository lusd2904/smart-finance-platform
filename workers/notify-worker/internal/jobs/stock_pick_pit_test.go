package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

type pitEvalConnector struct {
	queries []string
	args    [][]any
	rows    [][]driver.Value
	err     error
}

func (c *pitEvalConnector) Connect(context.Context) (driver.Conn, error) { return &pitEvalConn{c}, nil }
func (c *pitEvalConnector) Driver() driver.Driver                        { return nil }

type pitEvalConn struct{ c *pitEvalConnector }

func (c *pitEvalConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *pitEvalConn) Close() error                        { return nil }
func (c *pitEvalConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *pitEvalConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.c.queries = append(c.c.queries, q)
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	c.c.args = append(c.c.args, vals)
	if c.c.err != nil {
		return nil, c.c.err
	}
	cols := []string{"as_of", "psi_status", "gate_passed", "gate_reason", "dsr", "rank_ic_mean"}
	if strings.Contains(q, "pit_verified") {
		cols = append(cols, "pit_verified", "coverage_ratio", "universe_version", "cost_model_version", "model_version")
	}
	if strings.Contains(q, "algo_ai_ab_attribution") {
		cols = []string{"ai_degraded", "delta_alpha", "t_stat", "sample_picks", "degrade_reason"}
	}
	if strings.Contains(q, "algo_feature_rollout_config") {
		cols = []string{"mode"}
	}
	return &pitEvalRows{cols: cols, rows: c.c.rows}, nil
}

type pitEvalRows struct {
	cols []string
	rows [][]driver.Value
	i    int
}

func (r *pitEvalRows) Columns() []string { return r.cols }
func (r *pitEvalRows) Close() error      { return nil }
func (r *pitEvalRows) Next(dst []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dst, r.rows[r.i])
	r.i++
	return nil
}

func TestPickMLEvalMetaUsesDecisionDateAndFailsClosed(t *testing.T) {
	withPickToday(t, "2026-12-10")
	tests := []struct {
		name, date string
		rows       [][]driver.Value
		dbErr      error
		pass       bool
		reason     string
	}{
		{name: "past evaluation selected by bounded query", date: "2026-12-05", rows: [][]driver.Value{{"2026-12-04", "ok", int64(1), "", .8, .04, int64(1), .9, "u1", "c1", "m1"}}, pass: true},
		{name: "pit unverified", date: "2026-12-05", rows: [][]driver.Value{{"2026-12-04", "ok", int64(1), "", .8, .04, int64(0), .9, "u1", "c1", "m1"}}, reason: "点时验证"},
		{name: "stale", date: "2026-12-05", rows: [][]driver.Value{{"2026-11-01", "ok", int64(1), "", .8, .04, int64(1), .9, "u1", "c1", "m1"}}, reason: "过期"},
		{name: "no evaluation", date: "2026-12-05", reason: "无不晚于"},
		{name: "query error", date: "2026-12-05", dbErr: errors.New("db unavailable"), reason: "查询失败"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := &pitEvalConnector{rows: tc.rows, err: tc.dbErr}
			db := sql.OpenDB(c)
			defer db.Close()
			got := (&Service{db: db}).loadPickMLEvalMeta(context.Background(), "US", tc.date)
			if got.GatePassed != tc.pass {
				t.Fatalf("gate=%v want %v meta=%+v", got.GatePassed, tc.pass, got)
			}
			if !tc.pass && !strings.Contains(got.GateReason, tc.reason) {
				t.Fatalf("reason %q lacks %q", got.GateReason, tc.reason)
			}
			if len(c.queries) < 1 || !strings.Contains(c.queries[0], "as_of <= ?") {
				t.Fatalf("missing as_of bound: %v", c.queries)
			}
			if len(c.args[0]) != 2 || c.args[0][1] != tc.date {
				t.Fatalf("unexpected bounded args: %v", c.args)
			}
		})
	}
}

func TestPickMLEvalMetaRealtimeUsesMarketDateAndRejectsInvalidDate(t *testing.T) {
	markets := withPickToday(t, "2026-12-10")
	c := &pitEvalConnector{rows: [][]driver.Value{{"2026-12-09", "ok", int64(1), "", .8, .04, int64(1), .9, "u", "c", "m"}}}
	db := sql.OpenDB(c)
	defer db.Close()
	svc := &Service{db: db}
	got := svc.loadPickMLEvalMeta(context.Background(), "HK", " ")
	if !got.GatePassed {
		t.Fatalf("current-date evaluation should pass: %+v", got)
	}
	if len(*markets) != 1 || (*markets)[0] != "HK" || c.args[0][1] != "2026-12-10" {
		t.Fatalf("wrong local date binding markets=%v args=%v", *markets, c.args)
	}
	bad := svc.loadPickMLEvalMeta(context.Background(), "HK", "2026/12/10")
	if bad.GatePassed || bad.GateReason != "非法交易日期，ML门控拒绝" {
		t.Fatalf("invalid date must reject: %+v", bad)
	}
}

func TestPickAIABStateAsOfBoundsAndRolloutDefaults(t *testing.T) {
	withPickToday(t, "2026-12-10")
	c := &pitEvalConnector{rows: [][]driver.Value{{int64(1), -1.2, -2.0, int64(20), "degraded"}}}
	db := sql.OpenDB(c)
	defer db.Close()
	svc := &Service{db: db}
	st := svc.loadPickAIABStateAsOf(context.Background(), "US", "2026-12-05")
	if !st.Degraded {
		t.Fatalf("unexpected AB state %+v", st)
	}
	if !strings.Contains(c.queries[0], "as_of <= ?") || c.args[0][1] != "2026-12-05" {
		t.Fatalf("AB query lacks decision-date bound: %v %v", c.queries, c.args)
	}
	// Missing rollout row/table defaults to current active behavior.
	c.rows = nil
	cfg := svc.loadPickRolloutConfig(context.Background(), "US", "stock_pick_ml")
	if cfg.Mode != "active" {
		t.Fatalf("default mode=%q", cfg.Mode)
	}
}
