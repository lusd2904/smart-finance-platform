package klineread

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

func TestUpsertReadDailyRange(t *testing.T) {
	mem := NewMemStore()
	mem.UpsertDaily(DailyRow{Symbol: "AAPL", Market: "US", TradeDate: "2026-09-01", Open: 100, High: 110, Low: 90, Close: 105, Volume: 1000})
	mem.UpsertDaily(DailyRow{Symbol: "AAPL", Market: "US", TradeDate: "2026-09-02", Open: 105, High: 115, Low: 100, Close: 112, Volume: 1100})
	mem.UpsertDaily(DailyRow{Symbol: "AAPL", Market: "US", TradeDate: "2026-09-02", Open: 106, High: 116, Low: 101, Close: 113, Volume: 1200})

	r := New(mem)
	bars, err := r.QueryDaily(context.Background(), "US", "AAPL", "2026-09-01", "2026-09-02", nil)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(bars) != 2 {
		t.Fatalf("got %d bars, want 2", len(bars))
	}
	if bars[0].Date != "2026-09-01" || deref(bars[0].Close) != 105 {
		t.Fatalf("first=%+v", bars[0])
	}
	if bars[1].Date != "2026-09-02" || deref(bars[1].Close) != 113 {
		t.Fatalf("upsert did not replace 2026-09-02: %+v", bars[1])
	}
}

func TestUpsertReadMinuteRange(t *testing.T) {
	mem := NewMemStore()
	t1 := time.Date(2026, 9, 11, 9, 31, 0, 0, beijing)
	t2 := time.Date(2026, 9, 11, 9, 32, 0, 0, beijing)
	mem.UpsertMinute(MinuteRow{Symbol: "AAPL", Market: "US", BarTime: t1, Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10})
	mem.UpsertMinute(MinuteRow{Symbol: "AAPL", Market: "US", BarTime: t2, Open: 1.5, High: 2.5, Low: 1, Close: 2, Volume: 12})
	mem.UpsertMinute(MinuteRow{Symbol: "AAPL", Market: "US", BarTime: t2, Open: 1.6, High: 2.6, Low: 1.1, Close: 2.1, Volume: 13})

	r := New(mem)
	bars, err := r.QueryMinute(context.Background(), "US", "AAPL", "2026-09-11 09:31:00", "2026-09-11 09:32:00", nil)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(bars) != 2 {
		t.Fatalf("got %d bars, want 2", len(bars))
	}
	if bars[0].Date != "2026-09-11 09:31" {
		t.Fatalf("minute date=%q", bars[0].Date)
	}
	if deref(bars[1].Close) != 2.1 {
		t.Fatalf("upsert did not replace 09:32 close=%v", deref(bars[1].Close))
	}
}

func TestEmptyHSIMinute(t *testing.T) {
	mem := NewMemStore()
	mem.UpsertMinute(MinuteRow{
		Symbol: "0700.HK", Market: "HK",
		BarTime: time.Date(2026, 9, 11, 9, 31, 0, 0, beijing),
		Close:   400,
	})
	r := New(mem)
	for _, sym := range []string{"HSI", "HSI.HK"} {
		bars, err := r.QueryMinute(context.Background(), "HK", sym, "-2d", "now()", nil)
		if err != nil {
			t.Fatalf("%s: %v", sym, err)
		}
		if len(bars) != 0 {
			t.Fatalf("%s should be empty (never stored), got %d", sym, len(bars))
		}
	}
}

func TestNoSilentRemapShangzhengToPingan(t *testing.T) {
	mem := NewMemStore()
	mem.UpsertDaily(DailyRow{Symbol: "000001.SZ", Market: "CN", TradeDate: recentDay(3), Close: 12.3})
	r := New(mem)
	bars, err := r.QueryDaily(context.Background(), "CN", "000001", "-30d", "now()", nil)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(bars) != 0 {
		t.Fatalf("000001 must not remap to 000001.SZ, got %d bars close=%v", len(bars), deref(bars[0].Close))
	}
	sz, err := r.QueryDaily(context.Background(), "CN", "000001.SZ", "-30d", "now()", nil)
	if err != nil || len(sz) != 1 || deref(sz[0].Close) != 12.3 {
		t.Fatalf("exact 000001.SZ: bars=%v err=%v", sz, err)
	}
}

func TestRelativeRangeAndLimit(t *testing.T) {
	mem := NewMemStore()
	mem.UpsertDaily(DailyRow{Symbol: "SPY", Market: "US", TradeDate: "2020-01-02", Close: 1})
	mem.UpsertDaily(DailyRow{Symbol: "SPY", Market: "US", TradeDate: nowBeijing().AddDate(0, 0, -3).Format("2006-01-02"), Close: 2})
	mem.UpsertDaily(DailyRow{Symbol: "SPY", Market: "US", TradeDate: nowBeijing().AddDate(0, 0, -1).Format("2006-01-02"), Close: 3})
	r := New(mem)
	lim := 1
	bars, err := r.QueryDaily(context.Background(), "US", "SPY", "-10d", "now()", &lim)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(bars) != 1 || deref(bars[0].Close) != 3 {
		t.Fatalf("last-N in range: %+v", bars)
	}
}

func TestQueryDailyManyAndLatest(t *testing.T) {
	mem := NewMemStore()
	mem.UpsertDaily(DailyRow{Symbol: "QQQ", Market: "US", TradeDate: recentDay(4), Close: 400})
	mem.UpsertDaily(DailyRow{Symbol: "DIA", Market: "US", TradeDate: recentDay(4), Close: 350})
	r := New(mem)
	grouped, err := r.QueryLatestDailyValues(context.Background(), "US", []string{"QQQ", "DIA", "MISSING"}, 2, "-30d")
	if err != nil {
		t.Fatalf("many: %v", err)
	}
	if grouped["QQQ"][0].Close != 400 || grouped["DIA"][0].Close != 350 {
		t.Fatalf("grouped=%v", grouped)
	}
	if _, ok := grouped["MISSING"]; ok {
		t.Fatalf("missing symbol should be omitted: %v", grouped)
	}
}

func TestInvalidSymbolAndRangeEmpty(t *testing.T) {
	mem := NewMemStore()
	mem.UpsertDaily(DailyRow{Symbol: "AAPL", Market: "US", TradeDate: "2026-09-11", Close: 1})
	r := New(mem)
	bars, err := r.QueryDaily(context.Background(), "US", "AAPL;drop", "-2y", "now()", nil)
	if err != nil || len(bars) != 0 {
		t.Fatalf("invalid symbol: bars=%v err=%v", bars, err)
	}
	bars, err = r.QueryDaily(context.Background(), "US", "AAPL", "not-a-time", "now()", nil)
	if err != nil || len(bars) != 0 {
		t.Fatalf("invalid range: bars=%v err=%v", bars, err)
	}
}

func TestParseBoundRelative(t *testing.T) {
	now := time.Date(2026, 9, 12, 12, 0, 0, 0, beijing)
	got, ok := parseBound("-2d", now)
	if !ok || formatDailyDate(got) != "2026-09-10" {
		t.Fatalf("got %v ok=%v", got, ok)
	}
	got, ok = parseBound("now()", now)
	if !ok || !got.Equal(now) {
		t.Fatalf("now() %v", got)
	}
}

func TestDailyPageSQL(t *testing.T) {
	q, args := dailyPageSQL("US", "2026-01-01", 100, 20)
	for _, part := range []string{"market_price_history_daily", "market=?", "trade_date>=?", "LIMIT ? OFFSET ?"} {
		if !strings.Contains(q, part) {
			t.Fatalf("missing %q in %s", part, q)
		}
	}
	if len(args) != 4 || args[0] != "US" || args[1] != "2026-01-01" || args[2] != 100 || args[3] != 20 {
		t.Fatalf("args=%v", args)
	}
	q, args = dailyPageSQL("HK", "", 10, 0)
	if strings.Contains(q, "trade_date>=?") {
		t.Fatalf("empty since should omit date filter: %s", q)
	}
	if len(args) != 3 {
		t.Fatalf("args=%v", args)
	}
}

// recentDay returns a trade date N days ago so relative ranges like -30d stay valid over time.
func recentDay(n int) string { return time.Now().AddDate(0, 0, -n).Format("2006-01-02") }

func TestDailyBatchAndKeysetSQL(t *testing.T) {
	q, args := dailyBatchSQL("US", []string{"AAPL", "NVDA"}, "2026-01-01", "2026-11-01")
	if !strings.Contains(q, "symbol IN (?,?)") || len(args) != 5 {
		t.Fatalf("unexpected batch sql: %s args=%v", q, args)
	}
	kq, kargs := dailyPageKeysetSQL("US", "2026-01-01", "2026-05-01", "AAPL", 500)
	if !strings.Contains(kq, "(trade_date > ? OR (trade_date = ? AND symbol > ?))") || len(kargs) != 6 {
		t.Fatalf("unexpected keyset sql: %s args=%v", kq, kargs)
	}
}

func TestApplyAdjFactors(t *testing.T) {
	c1, c2 := 200.0, 100.0
	v1, v2 := 1000.0, 2000.0
	bars := []Bar{
		{Date: "2026-06-01", Close: &c1, Volume: &v1},
		{Date: "2026-06-02", Close: &c2, Volume: &v2},
	}
	adj := ApplyAdjFactors(bars, map[string]float64{"2026-06-01": 0.5, "2026-06-02": 1.0})
	if deref(adj[0].Close) != 100.0 || deref(adj[0].Volume) != 2000.0 {
		t.Fatalf("expected 2:1 forward adjust, got close=%v vol=%v", deref(adj[0].Close), deref(adj[0].Volume))
	}
	if deref(adj[1].Close) != 100.0 {
		t.Fatalf("latest bar should remain 100, got %v", deref(adj[1].Close))
	}

	// AdjQFQTotal separates dividend price factor from split volume factor.
	adjTotal := ApplyAdjFactorsWithSplits(
		bars,
		map[string]float64{"2026-06-01": 0.4, "2026-06-02": 1.0},
		map[string]float64{"2026-06-01": 0.5, "2026-06-02": 1.0},
		AdjQFQTotal,
	)
	if deref(adjTotal[0].Close) != 80.0 || deref(adjTotal[0].Volume) != 2000.0 {
		t.Fatalf("AdjQFQTotal expected close=80 vol=2000, got close=%v vol=%v", deref(adjTotal[0].Close), deref(adjTotal[0].Volume))
	}
}

func TestStopDateIncludesFullDayMinutesAndLimitedBatchSQL(t *testing.T) {
	mem := NewMemStore()
	mem.UpsertMinute(MinuteRow{
		Symbol:  "AAPL",
		Market:  "US",
		BarTime: time.Date(2026, 9, 11, 14, 30, 0, 0, beijing),
		Close:   123,
	})
	r := New(mem)
	bars, err := r.QueryMinute(context.Background(), "US", "AAPL", "2026-09-11", "2026-09-11", nil)
	if err != nil || len(bars) != 1 || deref(bars[0].Close) != 123 {
		t.Fatalf("stop date must include full day minutes, got bars=%+v err=%v", bars, err)
	}
	lq, largs := dailyBatchLimitedSQL("US", []string{"AAPL"}, "2026-01-01", "2026-11-01", 60)
	if !strings.Contains(lq, "ROW_NUMBER() OVER") || len(largs) != 5 {
		t.Fatalf("unexpected limited batch sql: %s args=%v", lq, largs)
	}
}

type adjStubConnector struct {
	errAfterFirst bool
	gotQuery      string
}

func (c *adjStubConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *adjStubConnector) Driver() driver.Driver                        { return nil }
func (c *adjStubConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *adjStubConnector) Close() error                                 { return nil }
func (c *adjStubConnector) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *adjStubConnector) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.gotQuery = query
	return &adjStubRows{errAfterFirst: c.errAfterFirst}, nil
}

type adjStubRows struct {
	idx           int
	errAfterFirst bool
}

func (r *adjStubRows) Columns() []string { return []string{"trade_date", "split_factor"} }
func (r *adjStubRows) Close() error      { return nil }
func (r *adjStubRows) Next(dest []driver.Value) error {
	if r.idx == 0 {
		dest[0] = "2025-12-31"
		dest[1] = 0.5
		r.idx++
		return nil
	}
	if r.errAfterFirst {
		return errors.New("stream reset")
	}
	return io.EOF
}

func TestQueryAdjFactorsAnchorAndRowsErr(t *testing.T) {
	connOK := &adjStubConnector{}
	dbOK := sql.OpenDB(connOK)
	defer dbOK.Close()
	stOK := &SQLStore{DB: dbOK}
	m := stOK.QueryAdjFactors(context.Background(), "HK", "0700.HK", "2026-01-01", "2026-11-01", AdjQFQSplit)
	if !strings.Contains(connOK.gotQuery, "UNION ALL") || m["2025-12-31"] != 0.5 {
		t.Fatalf("expected UNION ALL anchor query and factor 0.5, got query=%q map=%+v", connOK.gotQuery, m)
	}

	connErr := &adjStubConnector{errAfterFirst: true}
	dbErr := sql.OpenDB(connErr)
	defer dbErr.Close()
	stErr := &SQLStore{DB: dbErr}
	if mErr := stErr.QueryAdjFactors(context.Background(), "HK", "0700.HK", "2026-01-01", "2026-11-01", AdjQFQSplit); len(mErr) != 0 {
		t.Fatalf("rows.Err must discard partial factors, got %+v", mErr)
	}
}
