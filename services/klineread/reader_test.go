package klineread

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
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

func TestTurnoverPassesThroughValueBars(t *testing.T) {
	turnover := 12345.0
	bars := []Bar{{Date: "2026-12-20", Turnover: &turnover}}
	values := ToValueBars(bars)
	if len(values) != 1 || values[0].Turnover != turnover {
		t.Fatalf("turnover not passed through: %+v", values)
	}
	if got := ToValueBars([]Bar{{}})[0].Turnover; got != 0 {
		t.Fatalf("missing turnover should default to zero, got %v", got)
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

type p4SqlRow struct {
	vals []driver.Value
}

type p4SqlStubConnector struct {
	queries         []string
	failAdjMissing  bool
	usTaggedInPlace bool
}

func (c *p4SqlStubConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *p4SqlStubConnector) Driver() driver.Driver                        { return nil }
func (c *p4SqlStubConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *p4SqlStubConnector) Close() error                                 { return nil }
func (c *p4SqlStubConnector) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *p4SqlStubConnector) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.queries = append(c.queries, query)
	if strings.Contains(query, "FROM market_adj_factor") {
		if c.failAdjMissing {
			return nil, errors.New("Error 1146: Table 'market_adj_factor' doesn't exist")
		}
		if strings.Contains(query, "symbol IN (") {
			if strings.Contains(query, "ROW_NUMBER()") {
				return &p4StubRows{cols: []string{"symbol", "trade_date", "total_adj_factor", "split_factor"}, rows: nil}, nil
			}
			return &p4StubRows{
				cols: []string{"symbol", "trade_date", "total_adj_factor", "split_factor"},
				rows: []p4SqlRow{
					{vals: []driver.Value{"0700.HK", "2026-01-02", 0.4, 0.5}},
					{vals: []driver.Value{"0700.HK", "2026-01-03", 1.0, 1.0}},
				},
			}, nil
		}
		if strings.Contains(query, "total_adj_factor, split_factor") {
			return &p4StubRows{
				cols: []string{"trade_date", "total_adj_factor", "split_factor"},
				rows: []p4SqlRow{
					{vals: []driver.Value{"2026-01-02", 0.4, 0.5}},
					{vals: []driver.Value{"2026-01-03", 1.0, 1.0}},
				},
			}, nil
		}
		return &p4StubRows{
			cols: []string{"trade_date", "split_factor"},
			rows: []p4SqlRow{
				{vals: []driver.Value{"2026-01-02", 0.5}},
				{vals: []driver.Value{"2026-01-03", 1.0}},
			},
		}, nil
	}

	if strings.Contains(query, "symbol IN (") {
		return &p4StubRows{
			cols: []string{"symbol", "trade_date", "open_price", "high_price", "low_price", "close_price", "volume", "src_col"},
			rows: []p4SqlRow{
				{vals: []driver.Value{"0700.HK", "2026-01-02", 400.0, 410.0, 390.0, 400.0, 1000.0, "tencent"}},
				{vals: []driver.Value{"0700.HK", "2026-01-03", 200.0, 205.0, 195.0, 200.0, 2000.0, "tencent"}},
			},
		}, nil
	}

	src1 := "tencent"
	if c.usTaggedInPlace {
		src1 = "sina|qfq"
	}
	sym := ""
	if len(args) > 0 {
		sym, _ = args[0].Value.(string)
	}
	if sym == "MISS" {
		return &p4StubRows{cols: []string{"trade_date", "open_price", "high_price", "low_price", "close_price", "volume", "src"}, rows: nil}, nil
	}
	return &p4StubRows{
		cols: []string{"trade_date", "open_price", "high_price", "low_price", "close_price", "volume", "src"},
		rows: []p4SqlRow{
			{vals: []driver.Value{"2026-01-02", 400.0, 410.0, 390.0, 400.0, 1000.0, src1}},
			{vals: []driver.Value{"2026-01-03", 200.0, 205.0, 195.0, 200.0, 2000.0, "tencent"}},
		},
	}, nil
}

type p4StubRows struct {
	cols []string
	rows []p4SqlRow
	idx  int
}

func (r *p4StubRows) Columns() []string { return r.cols }
func (r *p4StubRows) Close() error      { return nil }
func (r *p4StubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx].vals)
	r.idx++
	return nil
}

func TestSQLStoreAutoQFQAndPreventsDoubleAdjust(t *testing.T) {
	conn := &p4SqlStubConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	// 1. Default NewSQL uses AdjQFQTotal (price uses total_adj_factor 0.4 -> 400*0.4=160, volume uses split_factor 0.5 -> 2000)
	r := NewSQL(db)
	bars, err := r.QueryDaily(context.Background(), "HK", "0700.HK", "2026-01-01", "2026-01-05", nil)
	if err != nil || len(bars) != 2 {
		t.Fatalf("QueryDaily failed: bars=%d err=%v", len(bars), err)
	}
	if deref(bars[0].Close) != 160.0 || deref(bars[0].Volume) != 2000.0 {
		t.Fatalf("expected default AdjQFQTotal close=160 vol=2000, got close=%v vol=%v", deref(bars[0].Close), deref(bars[0].Volume))
	}

	// 2. Explicit AdjNone returns raw unadjusted prices without touching market_adj_factor
	rawBars, err := r.QueryDailyWithAdj(context.Background(), "HK", "0700.HK", "2026-01-01", "2026-01-05", nil, AdjNone)
	if err != nil || deref(rawBars[0].Close) != 400.0 {
		t.Fatalf("AdjNone must return raw 400, got %v err=%v", deref(rawBars[0].Close), err)
	}

	// 3. Explicit AdjQFQSplit is respected (price uses split_factor 0.5 -> 200, volume -> 2000)
	splitReader := NewSQLWithAdj(db, AdjQFQSplit)
	splitBars, err := splitReader.QueryDaily(context.Background(), "HK", "0700.HK", "2026-01-01", "2026-01-05", nil)
	if err != nil || deref(splitBars[0].Close) != 200.0 || deref(splitBars[0].Volume) != 2000.0 {
		t.Fatalf("AdjQFQSplit expected close=200 vol=2000, got close=%v vol=%v err=%v", deref(splitBars[0].Close), deref(splitBars[0].Volume), err)
	}

	// 4. QueryDailyMany applies default AdjQFQTotal batch adjustment cleanly
	many, err := r.QueryDailyMany(context.Background(), "HK", []string{"0700.HK"}, "2026-01-01", 60)
	if err != nil || len(many["0700.HK"]) != 2 || deref(many["0700.HK"][0].Close) != 160.0 || deref(many["0700.HK"][0].Volume) != 2000.0 {
		t.Fatalf("QueryDailyMany expected default AdjQFQTotal close=160 vol=2000, got %+v err=%v", many, err)
	}

	// 5. Already adjusted US rows ("sina|qfq") must NEVER be double-adjusted
	usConn := &p4SqlStubConnector{usTaggedInPlace: true}
	usDB := sql.OpenDB(usConn)
	defer usDB.Close()
	usBars, err := NewSQL(usDB).QueryDaily(context.Background(), "US", "AAPL", "2026-01-01", "2026-01-05", nil)
	if err != nil || deref(usBars[0].Close) != 400.0 {
		t.Fatalf("tagged |qfq row must remain untouched at 400, got %v err=%v", deref(usBars[0].Close), err)
	}

	// 6. Missing market_adj_factor table gracefully falls back to raw bars
	missConn := &p4SqlStubConnector{failAdjMissing: true}
	missDB := sql.OpenDB(missConn)
	defer missDB.Close()
	missBars, err := NewSQL(missDB).QueryDaily(context.Background(), "CN", "600519.SH", "2026-01-01", "2026-01-05", nil)
	if err != nil || deref(missBars[0].Close) != 400.0 {
		t.Fatalf("missing adj table must gracefully return raw 400, got %v err=%v", deref(missBars[0].Close), err)
	}
}

func TestApplyAdjFactorsAnchorsBeforeFirstFactorDate(t *testing.T) {
	c0, c1, c2 := 1000.0, 1000.0, 100.0
	v0, v1, v2 := 100.0, 100.0, 1000.0
	bars := []Bar{
		{Date: "2019-12-31", Close: &c0, Volume: &v0}, // strictly earlier than first factor date
		{Date: "2020-01-02", Close: &c1, Volume: &v1}, // first factor date
		{Date: "2026-01-02", Close: &c2, Volume: &v2}, // latest factor date (10:1 split)
	}
	priceFactors := map[string]float64{"2020-01-02": 0.08, "2026-01-02": 1.0}
	splitFactors := map[string]float64{"2020-01-02": 0.10, "2026-01-02": 1.0}
	adj := ApplyAdjFactorsWithSplits(bars, priceFactors, splitFactors, AdjQFQTotal)
	// Earlier bar must anchor backward to firstFactor/latestFactor (0.08 price, 0.10 split),
	// staying continuous with 2020-01-02 instead of creating a -92% phantom crash.
	if deref(adj[0].Close) != 80.0 || deref(adj[1].Close) != 80.0 || deref(adj[2].Close) != 100.0 {
		t.Fatalf("pre-first-factor close discontinuity: %v -> %v -> %v", deref(adj[0].Close), deref(adj[1].Close), deref(adj[2].Close))
	}
	if deref(adj[0].Volume) != 1000.0 || deref(adj[1].Volume) != 1000.0 || deref(adj[2].Volume) != 1000.0 {
		t.Fatalf("pre-first-factor volume discontinuity: %v -> %v -> %v", deref(adj[0].Volume), deref(adj[1].Volume), deref(adj[2].Volume))
	}
}

type minute1054StubConnector struct {
	errOnTurnover error
	turnoverCalls atomic.Int64
	legacyCalls   atomic.Int64
}

func (c *minute1054StubConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *minute1054StubConnector) Driver() driver.Driver                        { return nil }
func (c *minute1054StubConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *minute1054StubConnector) Close() error                                 { return nil }
func (c *minute1054StubConnector) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *minute1054StubConnector) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "turnover") {
		c.turnoverCalls.Add(1)
		return nil, c.errOnTurnover
	}
	c.legacyCalls.Add(1)
	return &p4StubRows{
		cols: []string{"bar_time_fmt", "open_price", "high_price", "low_price", "close_price", "volume"},
		rows: []p4SqlRow{
			{vals: []driver.Value{"2026-09-11 09:31", 100.0, 101.0, 99.0, 100.5, 500.0}},
		},
	}, nil
}

func TestQueryMinute1054ProbedOnceAndCached(t *testing.T) {
	// 1. MySQL Error 1054 probes turnover once, falls back, and caches the missing-column state.
	conn := &minute1054StubConnector{
		errOnTurnover: errors.New("Error 1054 (42S22): Unknown column 'turnover' in 'field list'"),
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	r := NewSQL(db)

	lim := 10
	bars, err := r.QueryMinute(context.Background(), "US", "AAPL", "2026-09-11 09:30:00", "2026-09-11 10:00:00", &lim)
	if err != nil || len(bars) != 1 || deref(bars[0].Close) != 100.5 {
		t.Fatalf("first QueryMinute fallback failed: bars=%+v err=%v", bars, err)
	}
	if conn.turnoverCalls.Load() != 1 || conn.legacyCalls.Load() != 1 {
		t.Fatalf("expected 1 turnover probe + 1 legacy query, got turnover=%d legacy=%d",
			conn.turnoverCalls.Load(), conn.legacyCalls.Load())
	}

	// Subsequent concurrent requests must hit legacy directly with zero additional 1054 probes.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(useLimit bool) {
			defer wg.Done()
			var l *int
			if useLimit {
				v := 5
				l = &v
			}
			got, qErr := r.QueryMinute(context.Background(), "US", "AAPL", "2026-09-11 09:30:00", "2026-09-11 10:00:00", l)
			if qErr != nil || len(got) != 1 {
				t.Errorf("cached QueryMinute failed: bars=%d err=%v", len(got), qErr)
			}
		}(i%2 == 0)
	}
	wg.Wait()
	if conn.turnoverCalls.Load() != 1 {
		t.Fatalf("expected turnover probe only once after caching 1054, got %d", conn.turnoverCalls.Load())
	}
	if conn.legacyCalls.Load() != 7 {
		t.Fatalf("expected 7 total legacy queries, got %d", conn.legacyCalls.Load())
	}

	// 2. Non-1054 errors (e.g. deadlock / timeout) must fail fast without retrying legacy SQL.
	deadlockConn := &minute1054StubConnector{
		errOnTurnover: errors.New("Error 1213 (40001): Deadlock found when trying to get lock"),
	}
	deadlockDB := sql.OpenDB(deadlockConn)
	defer deadlockDB.Close()
	_, err = NewSQL(deadlockDB).QueryMinute(context.Background(), "US", "AAPL", "2026-09-11 09:30:00", "2026-09-11 10:00:00", nil)
	if err == nil {
		t.Fatal("expected non-1054 error to propagate without fallback")
	}
	if deadlockConn.turnoverCalls.Load() != 1 || deadlockConn.legacyCalls.Load() != 0 {
		t.Fatalf("non-1054 error must not trigger legacy retry: turnover=%d legacy=%d",
			deadlockConn.turnoverCalls.Load(), deadlockConn.legacyCalls.Load())
	}
}
