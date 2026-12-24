package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/config"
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

func TestConfigLoadEODConcurrencyBounds(t *testing.T) {
	t.Setenv("KLINE_EOD_CONCURRENCY", "")
	if got := config.Load().EODConcurrency; got != 4 {
		t.Fatalf("default EODConcurrency=%d want 4", got)
	}
	t.Setenv("KLINE_EOD_CONCURRENCY", "0")
	if got := config.Load().EODConcurrency; got != 1 {
		t.Fatalf("lower clamp EODConcurrency=%d want 1", got)
	}
	t.Setenv("KLINE_EOD_CONCURRENCY", "99")
	if got := config.Load().EODConcurrency; got != 16 {
		t.Fatalf("upper clamp EODConcurrency=%d want 16", got)
	}
	t.Setenv("KLINE_EOD_CONCURRENCY", "8")
	if got := config.Load().EODConcurrency; got != 8 {
		t.Fatalf("valid EODConcurrency=%d want 8", got)
	}
}

func TestRunBoundedEODPassRaceFreeAndDeterministic(t *testing.T) {
	list := []Instrument{
		{Symbol: "MSFT"},
		{Symbol: "AAPL"},
		{Symbol: "NVDA"},
		{Symbol: "TSLA"},
		{Symbol: "AMZN"},
		{Symbol: "GOOGL"},
	}
	details := map[string]int{}
	total := 0
	var active, peak atomic.Int32

	missing := runBoundedEODPass(context.Background(), list, 4, 0, func(inst Instrument) (int, bool, error) {
		cur := active.Add(1)
		for {
			prev := peak.Load()
			if cur <= prev || peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		active.Add(-1)
		if inst.Symbol == "TSLA" {
			return 0, false, errors.New("vendor timeout")
		}
		if inst.Symbol == "AAPL" {
			return 3, false, nil
		}
		return 5, true, nil
	}, details, &total)

	if total != 23 {
		t.Fatalf("total=%d want 23", total)
	}
	if len(details) != len(list) {
		t.Fatalf("details len=%d want %d", len(details), len(list))
	}
	if len(missing) != 2 || missing[0].Symbol != "AAPL" || missing[1].Symbol != "TSLA" {
		t.Fatalf("missing=%+v want [AAPL TSLA]", missing)
	}
	if peak.Load() < 2 {
		t.Fatalf("expected concurrent execution, peak=%d", peak.Load())
	}
}

func TestShouldRetryEODMissing(t *testing.T) {
	cases := []struct {
		name    string
		cov     EODCoverage
		missing int
		want    bool
	}{
		{name: "no missing", cov: EODCoverage{Active: 5000, Got: 5000, Ratio: 1.0}, missing: 0, want: false},
		{name: "small missing above threshold", cov: EODCoverage{Active: 5196, Got: 5105, Ratio: 0.982}, missing: 91, want: true},
		{name: "boundary 500 above threshold", cov: EODCoverage{Active: 10000, Got: 9500, Ratio: 0.95}, missing: 500, want: true},
		{name: "large missing below threshold", cov: EODCoverage{Active: 5000, Got: 4200, Ratio: 0.84}, missing: 800, want: true},
		{name: "large missing above threshold", cov: EODCoverage{Active: 10000, Got: 9200, Ratio: 0.92}, missing: 800, want: false},
	}
	for _, tc := range cases {
		if got := shouldRetryEODMissing(tc.cov, tc.missing); got != tc.want {
			t.Errorf("%s: got %v want %v (cov=%+v missing=%d)", tc.name, got, tc.want, tc.cov, tc.missing)
		}
	}
}
