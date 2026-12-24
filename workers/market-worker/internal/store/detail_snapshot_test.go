package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
)

func TestComputeDetailNoBlindSplitAdjust(t *testing.T) {
	var b []dBar
	for i := 0; i < 300; i++ {
		p := 2000.0 + float64(i)
		if i >= 200 {
			p = (2000.0 + float64(i)) / 10
		}
		b = append(b, dBar{D: fmt.Sprintf("d%03d", i), O: p, H: p * 1.01, L: p * 0.99, C: p, V: 100})
	}
	r := computeDetail("US", "X", b, "d299")
	if r.Split != "" {
		t.Fatalf("must not apply heuristic ungrounded split adjustment, got Split=%q", r.Split)
	}
	if r.High52 == nil || *r.High52 < 2000 {
		t.Fatalf("prices must stay unadjusted without verified split event, got High52=%v", r.High52)
	}
	if r.RSI == nil || r.ATR == nil {
		t.Fatalf("bad indicators: rsi=%v atr=%v", r.RSI, r.ATR)
	}
}

func TestApplyDetailAdjFactorsQFQTotalBackwardAnchorAndSafeGuard(t *testing.T) {
	bars := []dBar{
		// Earlier than first factor date -> must backward-anchor to 1.0/2.2 (NOT 1.0)
		{D: "2026-01-01", O: 220, H: 220, L: 220, C: 220, V: 1000},
		// At split date factor=1.0 (before 2:1 split + 10% dividend -> latest total=2.2, split=2.0)
		{D: "2026-01-10", O: 220, H: 220, L: 220, C: 220, V: 1000},
		// Already in-place adjusted row -> must NOT be double-adjusted
		{D: "2026-01-15", O: 100, H: 100, L: 100, C: 100, V: 2000},
		// Post split & dividend
		{D: "2026-02-01", O: 100, H: 100, L: 100, C: 100, V: 2000},
	}
	alreadyAdj := []bool{false, false, true, false}
	priceFactors := map[string]float64{"2026-01-10": 1.0, "2026-02-01": 2.2}
	splitFactors := map[string]float64{"2026-01-10": 1.0, "2026-02-01": 2.0}

	got := applyDetailAdjFactorsSafe(bars, alreadyAdj, priceFactors, splitFactors)
	// Row 0 & 1: price * (1.0/2.2) = 100, volume / (1.0/2.0) = 2000 (cash dividend must not distort volume)
	for _, idx := range []int{0, 1} {
		if math.Abs(got[idx].C-100.0) > 1e-3 {
			t.Fatalf("row %d close=%v want 100.0", idx, got[idx].C)
		}
		if math.Abs(got[idx].V-2000.0) > 1e-3 {
			t.Fatalf("row %d volume=%v want 2000.0 (split-only)", idx, got[idx].V)
		}
	}
	// Row 2: alreadyAdjusted -> unchanged 100.0 / 2000
	if got[2].C != 100.0 || got[2].V != 2000.0 {
		t.Fatalf("alreadyAdjusted row must not be double-adjusted: %+v", got[2])
	}
	// Row 3: latest -> unchanged
	if got[3].C != 100.0 || got[3].V != 2000.0 {
		t.Fatalf("latest row changed unexpectedly: %+v", got[3])
	}
}

type detailAdjSQLDriver struct {
	queries []string
}

func (d *detailAdjSQLDriver) Connect(context.Context) (driver.Conn, error) {
	return &detailAdjSQLConn{d: d}, nil
}
func (d *detailAdjSQLDriver) Driver() driver.Driver { return nil }

type detailAdjSQLConn struct{ d *detailAdjSQLDriver }

func (c *detailAdjSQLConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *detailAdjSQLConn) Close() error                        { return nil }
func (c *detailAdjSQLConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *detailAdjSQLConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.queries = append(c.d.queries, query)
	if strings.Contains(query, "market_price_history_daily") {
		return &detailSQLRows{
			cols: []string{"symbol", "trade_date", "open_price", "high_price", "low_price", "close_price", "volume", "turnover", "source"},
			rows: [][]driver.Value{
				{"0700.HK", "2026-01-05", 400.0, 410.0, 395.0, 400.0, 1000.0, 400000.0, "tencent"},
				{"0700.HK", "2026-01-20", 200.0, 205.0, 198.0, 200.0, 2000.0, 400000.0, "tencent"},
			},
		}, nil
	}
	if strings.Contains(query, "market_adj_factor") && strings.Contains(query, "trade_date>=?") {
		return &detailSQLRows{
			cols: []string{"symbol", "trade_date", "total_adj_factor", "split_factor"},
			rows: [][]driver.Value{
				{"0700.HK", "2026-01-20", 2.0, 2.0},
			},
		}, nil
	}
	if strings.Contains(query, "market_adj_factor") && strings.Contains(query, "trade_date<?") {
		return &detailSQLRows{
			cols: []string{"symbol", "trade_date", "total_adj_factor", "split_factor"},
			rows: [][]driver.Value{
				{"0700.HK", "2025-12-31", 1.0, 1.0},
			},
		}, nil
	}
	return &detailSQLRows{cols: []string{"x"}}, nil
}

type detailSQLRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *detailSQLRows) Columns() []string { return r.cols }
func (r *detailSQLRows) Close() error      { return nil }
func (r *detailSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestLoadDetailBarsAppliesQFQTotalFromMarketAdjFactor(t *testing.T) {
	drv := &detailAdjSQLDriver{}
	db := sql.OpenDB(drv)
	defer db.Close()
	svc := &Service{db: db}

	barsBySym, err := svc.loadDetailBars(context.Background(), "HK", []string{"0700.HK"}, "2026-01-01", "2026-01-31")
	if err != nil {
		t.Fatal(err)
	}
	bars := barsBySym["0700.HK"]
	if len(bars) != 2 {
		t.Fatalf("expected 2 bars, got %+v", bars)
	}
	if math.Abs(bars[0].C-200.0) > 1e-3 || math.Abs(bars[0].V-2000.0) > 1e-3 {
		t.Fatalf("expected pre-split bar adjusted to C=200 V=2000, got %+v", bars[0])
	}
	if math.Abs(bars[1].C-200.0) > 1e-3 || math.Abs(bars[1].V-2000.0) > 1e-3 {
		t.Fatalf("expected post-split bar C=200 V=2000, got %+v", bars[1])
	}
}

type detailSessionSQLDriver struct {
	sessionErr error
	queries    []string
}

func (d *detailSessionSQLDriver) Connect(context.Context) (driver.Conn, error) {
	return &detailSessionSQLConn{d: d}, nil
}
func (d *detailSessionSQLDriver) Driver() driver.Driver { return nil }

type detailSessionSQLConn struct{ d *detailSessionSQLDriver }

func (c *detailSessionSQLConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *detailSessionSQLConn) Close() error                        { return nil }
func (c *detailSessionSQLConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *detailSessionSQLConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "CREATE TABLE IF NOT EXISTS") {
		return driver.RowsAffected(0), nil
	}
	return nil, fmt.Errorf("unexpected exec: %s", query)
}
func (c *detailSessionSQLConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.queries = append(c.d.queries, query)
	if c.d.sessionErr != nil {
		return nil, c.d.sessionErr
	}
	return &detailSQLRows{cols: []string{"trade_date"}}, nil
}

func TestDetailSnapshotSkipsWhenNoRecentSessionCoverage(t *testing.T) {
	drv := &detailSessionSQLDriver{}
	db := sql.OpenDB(drv)
	defer db.Close()
	svc := &Service{db: db}

	out, err := svc.DetailSnapshot(context.Background(), "HK", false, nil, false)
	if err != nil {
		t.Fatalf("expected nil error when no recent session coverage, got: %v", err)
	}
	if out["skipped"] != true || out["reason"] != "no_recent_session_coverage" {
		t.Fatalf("unexpected skip result: %+v", out)
	}
	if out["market"] != "HK" || out["total"] != 0 || out["computed"] != 0 || out["failed"] != 0 {
		t.Fatalf("unexpected counts/market: %+v", out)
	}
	if len(drv.queries) != 1 {
		t.Fatalf("expected exactly 1 query, got %d: %+v", len(drv.queries), drv.queries)
	}
}

func TestDetailSnapshotReturnsErrorOnSessionQueryFailure(t *testing.T) {
	drv := &detailSessionSQLDriver{sessionErr: errors.New("db connection refused")}
	db := sql.OpenDB(drv)
	defer db.Close()
	svc := &Service{db: db}

	out, err := svc.DetailSnapshot(context.Background(), "CN", false, nil, false)
	if err == nil {
		t.Fatalf("expected error on db failure, got out=%+v", out)
	}
	if !strings.Contains(err.Error(), "session:") || !strings.Contains(err.Error(), "db connection refused") {
		t.Fatalf("unexpected error: %v", err)
	}
}
