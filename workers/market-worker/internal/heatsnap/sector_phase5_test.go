package heatsnap

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"testing"
)

func TestSectorConsecutiveInflowDays(t *testing.T) {
	if got := nextSectorInflowStreak(12, sql.NullFloat64{Float64: 4, Valid: true}, sql.NullInt64{Int64: 3, Valid: true}, true); got != 4 {
		t.Fatalf("continued streak=%d", got)
	}
	if got := nextSectorInflowStreak(12, sql.NullFloat64{Float64: -4, Valid: true}, sql.NullInt64{Int64: 3, Valid: true}, true); got != 1 {
		t.Fatalf("reset streak=%d", got)
	}
	if got := nextSectorInflowStreak(-1, sql.NullFloat64{Float64: 4, Valid: true}, sql.NullInt64{Int64: 3, Valid: true}, true); got != 0 {
		t.Fatalf("outflow streak=%d", got)
	}
}

type sectorMissingTableDriver struct{}
type sectorMissingTableConn struct{}

func init() { sql.Register("market_worker_sector_missing_test", sectorMissingTableDriver{}) }
func (sectorMissingTableDriver) Open(string) (driver.Conn, error) {
	return sectorMissingTableConn{}, nil
}
func (sectorMissingTableConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (sectorMissingTableConn) Close() error                        { return nil }
func (sectorMissingTableConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (sectorMissingTableConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, errors.New("Table 'db.market_heat_snapshot_meta' doesn't exist")
}

func TestBackfillSectorDailyMissingTableSkips(t *testing.T) {
	db, err := sql.Open("market_worker_sector_missing_test", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	result, err := BackfillSectorDaily(context.Background(), db, "ALL", 0)
	if err != nil || result["skipped"] != true || result["days"] != 65 {
		t.Fatalf("result=%v err=%v", result, err)
	}
}

func TestSectorBackfillDateOrderAndFlowProxy(t *testing.T) {
	dates := chronologicalDates([]string{"2026-12-22", "2026-12-21", "2026-12-18"})
	want := []string{"2026-12-18", "2026-12-21", "2026-12-22"}
	for i := range want {
		if dates[i] != want[i] {
			t.Fatalf("dates=%v", dates)
		}
	}
	rows := []*Row{{Industry: "AI", Turnover: 100, ChangePct: 10}, {Industry: "AI", Turnover: 40, ChangePct: -2}}
	if got := sectorMainNetInflow(rows, "AI"); math.Abs(got-21) > 1e-9 {
		t.Fatalf("proxy flow=%v", got)
	}
}
