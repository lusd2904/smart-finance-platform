package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestGapAwareFrom(t *testing.T) {
	session := time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC)
	from := "2026-10-18"
	mk := func(s string, ok bool) Instrument { return Instrument{LastDate: sql.NullString{String: s, Valid: ok}} }
	cases := []struct {
		in   Instrument
		want string
	}{
		{mk("", false), from},
		{mk("2026-10-23", true), from},
		{mk("2026-09-11", true), "2026-09-11"},
		{mk("2024-01-02", true), "2025-10-28"},
	}
	for _, c := range cases {
		if got := gapAwareFrom(from, c.in, session); got != c.want {
			t.Fatalf("%v: got %s want %s", c.in.LastDate, got, c.want)
		}
	}
}

type holidayTTLDriver struct {
	queries   atomic.Int32
	isHoliday atomic.Bool
}

func (d *holidayTTLDriver) Connect(context.Context) (driver.Conn, error) {
	return &holidayTTLConn{d: d}, nil
}
func (d *holidayTTLDriver) Driver() driver.Driver { return nil }

type holidayTTLConn struct{ d *holidayTTLDriver }

func (c *holidayTTLConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *holidayTTLConn) Close() error                        { return nil }
func (c *holidayTTLConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *holidayTTLConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	c.d.queries.Add(1)
	if c.d.isHoliday.Load() {
		return &holidayTTLRows{hit: true}, nil
	}
	return &holidayTTLRows{hit: false}, nil
}

type holidayTTLRows struct {
	hit  bool
	sent bool
}

func (r *holidayTTLRows) Columns() []string { return []string{"1"} }
func (r *holidayTTLRows) Close() error      { return nil }
func (r *holidayTTLRows) Next(dest []driver.Value) error {
	if !r.hit || r.sent {
		return io.EOF
	}
	r.sent = true
	dest[0] = int64(1)
	return nil
}

func TestHolidayCacheRespects10MinuteTTLAndEODSessionDate(t *testing.T) {
	origClock := holidayClockNow
	defer func() {
		holidayClockNow = origClock
		holidayCache.Delete("US|2026-08-12")
	}()
	holidayCache.Delete("US|2026-08-12")

	now := time.Date(2026, 8, 12, 16, 30, 0, 0, time.UTC)
	holidayClockNow = func() time.Time { return now }

	drv := &holidayTTLDriver{}
	db := sql.OpenDB(drv)
	defer db.Close()
	svc := &Service{db: db}
	day := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)

	// 1. First call misses cache -> queries DB (false) and caches for 10m.
	if svc.isMarketHolidayDB(context.Background(), "US", day) {
		t.Fatal("expected non-holiday initially")
	}
	if drv.queries.Load() != 1 {
		t.Fatalf("expected 1 DB query, got %d", drv.queries.Load())
	}

	// 2. Within 10m TTL: DB changes to holiday, but cache serves cached value without querying DB.
	drv.isHoliday.Store(true)
	now = now.Add(5 * time.Minute)
	if svc.isMarketHolidayDB(context.Background(), "US", day) {
		t.Fatal("expected cached false within 10m TTL")
	}
	if drv.queries.Load() != 1 {
		t.Fatalf("expected cache hit without DB query within TTL, got %d", drv.queries.Load())
	}

	// 3. Past 10m TTL: cache expires -> re-queries DB and picks up holiday=true.
	now = now.Add(6 * time.Minute)
	if !svc.isMarketHolidayDB(context.Background(), "US", day) {
		t.Fatal("expected refreshed holiday=true after 10m TTL expiry")
	}
	if drv.queries.Load() != 2 {
		t.Fatalf("expected 2nd DB query after TTL expiry, got %d", drv.queries.Load())
	}

	// 4. eodSessionDateWith skips DB-backed holiday to previous trading day.
	nyLoc, _ := time.LoadLocation("America/New_York")
	afterClose := time.Date(2026, 8, 12, 17, 0, 0, 0, nyLoc)
	gotSession := eodSessionDateWith("US", afterClose, func(m string, d time.Time) bool {
		return d.Format("2006-01-02") == "2026-08-12"
	})
	if gotSession.Format("2006-01-02") != "2026-08-11" {
		t.Fatalf("eodSessionDateWith=%s want 2026-08-11", gotSession.Format("2006-01-02"))
	}
}
