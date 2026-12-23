package tradeexec

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"testing"
	"time"
)

func TestCNTradingDay(t *testing.T) {
	nyd := time.Date(2026, 1, 1, 12, 0, 0, 0, cnLocation)
	if IsCNTradingDay(nyd) {
		t.Fatal("2026-01-01 is a holiday")
	}
	makeup := time.Date(2026, 2, 14, 12, 0, 0, 0, cnLocation)
	if IsCNTradingDay(makeup) {
		t.Fatal("2026-02-14 is a Saturday makeup workday: SSE/SZSE are closed on weekends")
	}
	sat := time.Date(2026, 9, 5, 12, 0, 0, 0, cnLocation) // Saturday
	if IsCNTradingDay(sat) {
		t.Fatal("weekend")
	}
	next := NextCNTradingDay(time.Date(2026, 1, 1, 0, 0, 0, 0, cnLocation))
	if dateKey(next) != "2026-01-05" { // Fri 2 Jan holiday, Sat/Sun, Mon 5
		// 2026-01-01 Thu holiday, 01-02 Fri holiday, 01-03 Sat, 01-04 Sun → 01-05
		if dateKey(next) != "2026-01-05" {
			t.Fatalf("next=%s", dateKey(next))
		}
	}
}

func TestUSOutsideRTHMode(t *testing.T) {
	// Tuesday 10:00 ET → anytime
	et := time.Date(2026, 9, 8, 10, 0, 0, 0, usLocation)
	if USOutsideRTHMode(et) != "anytime" {
		t.Fatal(USOutsideRTHMode(et))
	}
	// Tuesday 21:00 ET → overnight
	et = time.Date(2026, 9, 8, 21, 0, 0, 0, usLocation)
	if USOutsideRTHMode(et) != "overnight" {
		t.Fatal(USOutsideRTHMode(et))
	}
}

func TestIsMarketSessionOpenUS(t *testing.T) {
	// Tuesday 10:00 ET regular
	et := time.Date(2026, 9, 8, 10, 0, 0, 0, usLocation)
	if !IsMarketSessionOpen("US", et) {
		t.Fatal("regular should be open")
	}
	// Saturday noon ET
	sat := time.Date(2026, 9, 5, 12, 0, 0, 0, usLocation)
	if IsMarketSessionOpen("US", sat) {
		t.Fatal("saturday closed")
	}
	// Sunday 01:00 ET must NOT be treated as US overnight open (Sunday == 0 bug)
	sunEarly := time.Date(2026, 9, 6, 1, 0, 0, 0, usLocation)
	if IsMarketSessionOpen("US", sunEarly) {
		t.Fatal("sunday 01:00 ET must be closed")
	}
	// HK midday lunch break (12:30 HKT) must be closed
	hkLunch := time.Date(2026, 9, 8, 12, 30, 0, 0, hkLocation)
	if IsMarketSessionOpen("HK", hkLunch) {
		t.Fatal("HK midday break 12:30 HKT must be closed")
	}
	// US Labor Day (2026-09-07) must be closed
	usHol := time.Date(2026, 9, 7, 11, 0, 0, 0, usLocation)
	if IsMarketSessionOpen("US", usHol) {
		t.Fatal("US Labor Day must be closed")
	}
}

func TestExchangeTradingDayStartUTC(t *testing.T) {
	// 2026-11-23 01:30:00 UTC = 2026-11-22 20:30:00 EST (US) = 2026-11-23 09:30:00 CST (HK/CN)
	now := time.Date(2026, 11, 23, 1, 30, 0, 0, time.UTC)
	if got := ExchangeTradingDayStartUTC("US", now); got != "2026-11-22 05:00:00" {
		t.Fatalf("US standard day start = %q, want 2026-11-22 05:00:00", got)
	}
	if got := ExchangeTradingDayStartUTC("HK", now); got != "2026-11-22 16:00:00" {
		t.Fatalf("HK day start = %q, want 2026-11-22 16:00:00", got)
	}
	if got := ExchangeTradingDayStartUTC("CN", now); got != "2026-11-22 16:00:00" {
		t.Fatalf("CN day start = %q, want 2026-11-22 16:00:00", got)
	}
	minS, usS, hkS, cnS := TodayDecisionWindowUTCArgs(now)
	if minS != "2026-11-22 05:00:00" || usS != "2026-11-22 05:00:00" || hkS != "2026-11-22 16:00:00" || cnS != "2026-11-22 16:00:00" {
		t.Fatalf("TodayDecisionWindowUTCArgs = %q %q %q %q", minS, usS, hkS, cnS)
	}

	// EDT DST: 2026-07-15 14:00 EDT = 2026-07-15 18:00 UTC -> 00:00 EDT is 04:00:00 UTC
	summer := time.Date(2026, 7, 15, 18, 0, 0, 0, time.UTC)
	if got := ExchangeTradingDayStartUTC("US", summer); got != "2026-07-15 04:00:00" {
		t.Fatalf("US DST day start = %q, want 2026-07-15 04:00:00", got)
	}
}

type holidayMemConnector struct{}

func (holidayMemConnector) Connect(context.Context) (driver.Conn, error) {
	return holidayMemConn{}, nil
}
func (holidayMemConnector) Driver() driver.Driver { return nil }

type holidayMemConn struct{}

func (holidayMemConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (holidayMemConn) Close() error                        { return nil }
func (holidayMemConn) Begin() (driver.Tx, error)           { return nil, nil }
func (holidayMemConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &holidayMemRows{
		rows: [][]driver.Value{
			{"US", "2028-07-04"},
			{"CN", "2028-01-01"},
			{"HK", "2028-01-01"},
		},
	}, nil
}

type holidayMemRows struct {
	rows [][]driver.Value
	idx  int
}

func (r *holidayMemRows) Columns() []string { return []string{"market", "holiday_date"} }
func (r *holidayMemRows) Close() error      { return nil }
func (r *holidayMemRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestSyncHolidaysFromDBMergesFutureYear(t *testing.T) {
	t.Cleanup(ResetDefaultHolidays)
	db := sql.OpenDB(holidayMemConnector{})
	defer db.Close()

	if err := SyncHolidaysFromDB(context.Background(), db); err != nil {
		t.Fatalf("SyncHolidaysFromDB failed: %v", err)
	}
	if got := HolidayCalendarMaxYear(); got < 2028 {
		t.Fatalf("expected maxYear >= 2028 after DB sync, got %d", got)
	}
	usJul4 := time.Date(2028, 7, 4, 11, 0, 0, 0, usLocation)
	if IsTradingDay("US", usJul4) {
		t.Fatal("2028-07-04 loaded from DB must be closed for US market")
	}
}

func TestHalfDaySessions2026And2027(t *testing.T) {
	// US half-days (13:00 ET regular close, 17:00 ET extended close):
	// 2026-11-27 (Black Friday), 2026-12-24 (Christmas Eve), 2027-11-26 (Black Friday).
	for _, dt := range []time.Time{
		time.Date(2026, 11, 27, 12, 30, 0, 0, usLocation),
		time.Date(2026, 12, 24, 12, 30, 0, 0, usLocation),
		time.Date(2027, 11, 26, 12, 30, 0, 0, usLocation),
	} {
		if !IsMarketHalfDay("US", dt) {
			t.Fatalf("expected %s to be US half-day", dt.Format("2006-01-02"))
		}
		if !IsUSRegularSessionOpen(dt) || !IsRegularMarketSessionOpen("US", dt) {
			t.Fatalf("expected %s 12:30 ET to be open for regular trading", dt.Format("2006-01-02"))
		}
		if reason := RegularSessionBlockReason("US", dt); reason != "" {
			t.Fatalf("expected empty block reason at 12:30 ET on half-day, got %q", reason)
		}
		afterEarlyClose := time.Date(dt.Year(), dt.Month(), dt.Day(), 13, 0, 0, 0, usLocation)
		if IsUSRegularSessionOpen(afterEarlyClose) || IsRegularMarketSessionOpen("US", afterEarlyClose) {
			t.Fatalf("expected %s 13:00 ET to be closed for regular session", dt.Format("2006-01-02"))
		}
		if reason := RegularSessionBlockReason("US", afterEarlyClose); reason == "" {
			t.Fatalf("expected non-empty block reason at 13:00 ET on US half-day")
		}
		afterExtendedClose := time.Date(dt.Year(), dt.Month(), dt.Day(), 17, 0, 0, 0, usLocation)
		if IsUSTradeSessionOpen(afterExtendedClose) || IsMarketSessionOpen("US", afterExtendedClose) {
			t.Fatalf("expected %s 17:00 ET to close extended US session on half-day", dt.Format("2006-01-02"))
		}
	}

	// HK half-days (09:30-12:00 HKT morning only, no afternoon session):
	// 2026-02-16 (LNY Eve), 2026-12-24 (Xmas Eve), 2026-12-31 (NY Eve),
	// 2027-02-05 (LNY Eve), 2027-12-24 (Xmas Eve), 2027-12-31 (NY Eve).
	for _, dt := range []time.Time{
		time.Date(2026, 2, 16, 10, 30, 0, 0, hkLocation),
		time.Date(2026, 12, 24, 10, 30, 0, 0, hkLocation),
		time.Date(2026, 12, 31, 10, 30, 0, 0, hkLocation),
		time.Date(2027, 2, 5, 10, 30, 0, 0, hkLocation),
		time.Date(2027, 12, 24, 10, 30, 0, 0, hkLocation),
		time.Date(2027, 12, 31, 10, 30, 0, 0, hkLocation),
	} {
		if !IsMarketHalfDay("HK", dt) {
			t.Fatalf("expected %s to be HK half-day", dt.Format("2006-01-02"))
		}
		if !IsMarketSessionOpen("HK", dt) || !IsRegularMarketSessionOpen("HK", dt) {
			t.Fatalf("expected %s 10:30 HKT morning session open", dt.Format("2006-01-02"))
		}
		afternoon := time.Date(dt.Year(), dt.Month(), dt.Day(), 14, 0, 0, 0, hkLocation)
		if IsMarketSessionOpen("HK", afternoon) || IsRegularMarketSessionOpen("HK", afternoon) {
			t.Fatalf("expected %s 14:00 HKT afternoon session closed on HK half-day", dt.Format("2006-01-02"))
		}
		if reason := RegularSessionBlockReason("HK", afternoon); reason == "" {
			t.Fatalf("expected non-empty block reason on HK half-day afternoon")
		}
	}
}

func TestIsRegularMarketSessionOpenExcludesUSExtendedAndOvernight(t *testing.T) {
	// Normal US Tuesday 2026-09-08:
	// pre-market 08:00 ET, after-hours 16:30 ET, overnight 21:30 ET and 02:00 ET are open in extended
	// session (IsMarketSessionOpen) but MUST be blocked by IsRegularMarketSessionOpen.
	for _, ts := range []time.Time{
		time.Date(2026, 9, 8, 8, 0, 0, 0, usLocation),
		time.Date(2026, 9, 8, 16, 30, 0, 0, usLocation),
		time.Date(2026, 9, 8, 21, 30, 0, 0, usLocation),
		time.Date(2026, 9, 8, 2, 0, 0, 0, usLocation),
	} {
		if !IsMarketSessionOpen("US", ts) {
			t.Fatalf("expected extended US session open at %s", ts)
		}
		if IsRegularMarketSessionOpen("US", ts) {
			t.Fatalf("regular session helper must reject non-RTH time %s", ts)
		}
		if reason := RegularSessionBlockReason("US", ts); reason == "" {
			t.Fatalf("expected non-empty block reason at non-RTH time %s", ts)
		}
	}
	regular := time.Date(2026, 9, 8, 10, 30, 0, 0, usLocation)
	if !IsRegularMarketSessionOpen("US", regular) || RegularSessionBlockReason("US", regular) != "" {
		t.Fatalf("expected US regular trading open at 10:30 ET")
	}

	// Normal HK afternoon 14:00 HKT is open; CN morning 10:00 CST is open.
	hkPM := time.Date(2026, 9, 8, 14, 0, 0, 0, hkLocation)
	if !IsRegularMarketSessionOpen("HK", hkPM) || RegularSessionBlockReason("HK", hkPM) != "" {
		t.Fatalf("expected normal HK afternoon open")
	}
	cnAM := time.Date(2026, 9, 8, 10, 0, 0, 0, cnLocation)
	if !IsRegularMarketSessionOpen("CN", cnAM) || RegularSessionBlockReason("CN", cnAM) != "" {
		t.Fatalf("expected normal CN morning open")
	}
}
