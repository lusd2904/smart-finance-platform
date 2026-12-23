package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type macroTestDriver struct {
	writes   int
	execArgs [][]driver.NamedValue
	queryErr error
	query    string
	args     []driver.NamedValue
}

func (d *macroTestDriver) Open(string) (driver.Conn, error) { return &macroTestConn{owner: d}, nil }

type macroTestConn struct{ owner *macroTestDriver }

func (c *macroTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *macroTestConn) Close() error                        { return nil }
func (c *macroTestConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *macroTestConn) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	c.owner.writes++
	c.owner.execArgs = append(c.owner.execArgs, append([]driver.NamedValue(nil), args...))
	return driver.RowsAffected(1), nil
}
func (c *macroTestConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.owner.query = query
	c.owner.args = append([]driver.NamedValue(nil), args...)
	if c.owner.queryErr != nil {
		return nil, c.owner.queryErr
	}
	return &macroTestRows{values: [][]driver.Value{{"FOMC decision"}}}, nil
}

type macroTestRows struct {
	values [][]driver.Value
	sent   bool
}

func (*macroTestRows) Columns() []string { return []string{"event_name"} }
func (*macroTestRows) Close() error      { return nil }
func (r *macroTestRows) Next(dst []driver.Value) error {
	if r.sent {
		return io.EOF
	}
	r.sent = true
	copy(dst, r.values[0])
	return nil
}

func openMacroTestDB(t *testing.T, d *macroTestDriver) *sql.DB {
	t.Helper()
	name := "macro-test-" + strings.ReplaceAll(t.Name(), "/", "-")
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestMacroCalendarNonfarmFirstFridayAndHolidayRoll(t *testing.T) {
	// 2026-02: Feb 1 is Sun -> first Friday is 2026-02-06 (NOT second Friday 2026-02-13).
	if got := nonfarmReleaseDate(2026, time.February).Format("2006-01-02"); got != "2026-02-06" {
		t.Fatalf("2026-02 nonfarm=%s want 2026-02-06", got)
	}
	// 2026-04: first Friday is 2026-04-03 (Good Friday holiday) -> rolls forward to 2026-04-06.
	if got := nonfarmReleaseDate(2026, time.April).Format("2006-01-02"); got != "2026-04-06" {
		t.Fatalf("2026-04 nonfarm=%s want 2026-04-06 (Good Friday roll)", got)
	}
	// 2026-07: first Friday is 2026-07-03 (Independence Day observed) -> rolls forward to 2026-07-06.
	if got := nonfarmReleaseDate(2026, time.July).Format("2006-01-02"); got != "2026-07-06" {
		t.Fatalf("2026-07 nonfarm=%s want 2026-07-06 (July 4th observed roll)", got)
	}
	// 2027-01: first Friday is 2027-01-01 (New Year's Day) -> rolls forward to 2027-01-04.
	if got := nonfarmReleaseDate(2027, time.January).Format("2006-01-02"); got != "2027-01-04" {
		t.Fatalf("2027-01 nonfarm=%s want 2027-01-04 (New Year roll)", got)
	}
}

func TestMacroCalendarApproximateNotHighAndHKLinked(t *testing.T) {
	events := builtinMacroEvents()
	var hkFOMC, hkUSCPI, hkCNLPR, hkCNPMI int
	for _, ev := range events {
		if ev.kind == "fomc" {
			if ev.impactLevel != "high" {
				t.Fatalf("official FOMC must remain high impact: %+v", ev)
			}
		} else {
			if ev.impactLevel == "high" {
				t.Fatalf("approximate event must NOT be marked high impact: %+v", ev)
			}
			if ev.source != "builtin_approximate" {
				t.Fatalf("approximate event must declare approximate source: %+v", ev)
			}
		}
		if ev.market == "HK" {
			switch ev.kind {
			case "fomc":
				hkFOMC++
			case "us_cpi":
				hkUSCPI++
			case "cn_lpr":
				hkCNLPR++
			case "cn_pmi":
				hkCNPMI++
			}
		}
	}
	if hkFOMC != 16 || hkUSCPI != 24 || hkCNLPR != 24 || hkCNPMI != 24 {
		t.Fatalf("HK linked macro events incomplete: fomc=%d us_cpi=%d cn_lpr=%d cn_pmi=%d", hkFOMC, hkUSCPI, hkCNLPR, hkCNPMI)
	}
}

func TestMacroCalendarWindowAndIdempotentWrites(t *testing.T) {
	d := &macroTestDriver{}
	db := openMacroTestDB(t, d)
	svc := &Service{db: db}
	first, err := svc.SyncMacroCalendar(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first["upserted"] != len(builtinMacroEvents()) {
		t.Fatalf("unexpected first result: %+v", first)
	}
	second, err := svc.SyncMacroCalendar(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second["upserted"] != len(builtinMacroEvents()) || d.writes != len(builtinMacroEvents())*2 {
		t.Fatalf("upsert not repeatable: result=%+v writes=%d", second, d.writes)
	}
	active, events, err := ActiveMacroDefense(context.Background(), db, "US", "2026-06-17")
	if err != nil {
		t.Fatal(err)
	}
	if !active || len(events) != 1 {
		t.Fatalf("expected defense window hit, active=%v events=%v", active, events)
	}
	start, startOK := d.args[1].Value.(time.Time)
	end, endOK := d.args[2].Value.(time.Time)
	if !strings.Contains(d.query, "event_date <= ?") || !startOK || !endOK || start.Format("2006-01-02") != "2026-06-16" || end.Format("2006-01-02") != "2026-06-18" {
		t.Fatalf("expected inclusive [date-1,date+1] window: query=%q args=%v", d.query, d.args)
	}
}

func TestMacroCalendarMissingTableDegrades(t *testing.T) {
	d := &macroTestDriver{queryErr: errors.New("Table 'market_macro_event' doesn't exist")}
	db := openMacroTestDB(t, d)
	active, events, err := ActiveMacroDefense(context.Background(), db, "US", "2026-06-17")
	if err != nil || active || events != nil {
		t.Fatalf("missing table should be inactive: %v %v %v", active, events, err)
	}
}
