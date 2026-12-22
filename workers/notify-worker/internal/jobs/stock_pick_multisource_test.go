package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// msCaptureConnector 记录多源因子查询的 SQL 与参数，按表名返回固定行（去重由 SQL 完成，这里只断言 SQL 形态）。
type msCaptureConnector struct {
	queries       []string
	args          [][]any
	queryErr      func(string) error
	noRatingRows  bool
	financialRows [][]driver.Value
}

func (c *msCaptureConnector) Connect(context.Context) (driver.Conn, error) {
	return &msCaptureConn{c: c}, nil
}
func (c *msCaptureConnector) Driver() driver.Driver { return nil }

type msCaptureConn struct {
	c *msCaptureConnector
}

func (c *msCaptureConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *msCaptureConn) Close() error                        { return nil }
func (c *msCaptureConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

func (c *msCaptureConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	vals := make([]any, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	c.c.queries = append(c.c.queries, q)
	c.c.args = append(c.c.args, vals)
	if c.c.queryErr != nil {
		if err := c.c.queryErr(q); err != nil {
			return nil, err
		}
	}
	switch {
	case strings.Contains(q, "FROM research_company_financials"):
		return &stockPickP5Rows{cols: []string{"symbol", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "free_cash_flow", "total_equity", "total_assets"}, rows: c.c.financialRows}, nil
	case strings.Contains(q, "FROM research_company_rating"):
		rows := [][]driver.Value{{"AAPL", 80.0, 60.0, 70.0, 50.0, 70.0, 0.1, 3000.0}}
		if c.c.noRatingRows {
			rows = nil
		}
		return &stockPickP5Rows{
			cols: []string{"symbol", "total_score", "score_valuation", "score_growth", "score_financial", "score_moat", "target_upside", "market_cap_b"},
			rows: rows,
		}, nil
	case strings.Contains(q, "FROM algo_symbol_sentiment"):
		return &stockPickP5Rows{
			cols: []string{"symbol", "score", "ts_zscore", "cs_rank", "divergence", "absa_score", "propagated_score"},
			rows: [][]driver.Value{{"00700", 12.0, 1.1, 0.3, 0.2, 0.4, 0.05}},
		}, nil
	case strings.Contains(q, "FROM algo_heat_anomaly"):
		return &stockPickP5Rows{
			cols: []string{"symbol", "score", "turnover_z"},
			rows: [][]driver.Value{{"AAPL", 40.0, 1.8}},
		}, nil
	}
	return &stockPickP5Rows{}, nil
}

func newMSCaptureService(t *testing.T) (*Service, *msCaptureConnector) {
	t.Helper()
	conn := &msCaptureConnector{}
	db := sql.OpenDB(conn)
	t.Cleanup(func() { _ = db.Close() })
	return &Service{db: db}, conn
}

func TestPickAsOfWindowBoundaries(t *testing.T) {
	cases := []struct {
		name string
		got  func() (pickAsOfWindow, error)
		want pickAsOfWindow
	}{
		{"research end of day", func() (pickAsOfWindow, error) { return pickResearchWindow("2026-12-05") }, pickAsOfWindow{Upper: "2026-12-06", UpperOp: "<"}},
		{"research year end", func() (pickAsOfWindow, error) { return pickResearchWindow("2026-12-31") }, pickAsOfWindow{Upper: "2027-01-01", UpperOp: "<"}},
		{"heat cross month", func() (pickAsOfWindow, error) { return pickHeatAnomalyWindow("2026-03-02") }, pickAsOfWindow{Lower: "2026-02-25", Upper: "2026-03-02", UpperOp: "<="}},
		{"ext sent US inclusive", func() (pickAsOfWindow, error) { return pickExtSentimentWindow("US", "2026-12-05") }, pickAsOfWindow{Lower: "2026-12-02", Upper: "2026-12-05", UpperOp: "<="}},
		{"ext sent us lower-case", func() (pickAsOfWindow, error) { return pickExtSentimentWindow(" us ", "2026-12-05") }, pickAsOfWindow{Lower: "2026-12-02", Upper: "2026-12-05", UpperOp: "<="}},
		{"ext sent HK exclusive", func() (pickAsOfWindow, error) { return pickExtSentimentWindow("HK", "2026-12-05") }, pickAsOfWindow{Lower: "2026-12-02", Upper: "2026-12-05", UpperOp: "<"}},
		{"ext sent CN cross year", func() (pickAsOfWindow, error) { return pickExtSentimentWindow("CN", "2026-01-02") }, pickAsOfWindow{Lower: "2025-12-30", Upper: "2026-01-02", UpperOp: "<"}},
	}
	for _, tc := range cases {
		w, err := tc.got()
		if err != nil {
			t.Fatalf("%s: unexpected err %v", tc.name, err)
		}
		if w != tc.want {
			t.Fatalf("%s: got %+v want %+v", tc.name, w, tc.want)
		}
	}
}

func TestPickAsOfWindowEmptyAndInvalid(t *testing.T) {
	for _, fn := range []func(string) (pickAsOfWindow, error){
		pickResearchWindow,
		pickHeatAnomalyWindow,
		func(a string) (pickAsOfWindow, error) { return pickExtSentimentWindow("US", a) },
	} {
		w, err := fn("  ")
		if err != nil || !w.empty() {
			t.Fatalf("empty asOf: want empty window, got %+v err=%v", w, err)
		}
		if _, err := fn("2026/12/05"); err == nil {
			t.Fatalf("invalid asOf: want error")
		}
	}
}

func TestPickAsOfWindowSQLClause(t *testing.T) {
	if c, a := (pickAsOfWindow{}).sqlClause("as_of"); c != "" || a != nil {
		t.Fatalf("empty window: got %q %v", c, a)
	}
	c, a := pickAsOfWindow{Lower: "2026-12-02", Upper: "2026-12-05", UpperOp: "<"}.sqlClause("as_of")
	if c != " AND as_of >= ? AND as_of < ?" || !reflect.DeepEqual(a, []any{"2026-12-02", "2026-12-05"}) {
		t.Fatalf("got %q %v", c, a)
	}
	c, _ = pickAsOfWindow{Upper: "2026-12-05", UpperOp: "; DROP"}.sqlClause("trade_date")
	if c != " AND trade_date <= ?" {
		t.Fatalf("unknown op must fall back to <=, got %q", c)
	}
}

func assertMSQuery(t *testing.T, q string, mustHave, mustNot []string) {
	t.Helper()
	for _, s := range mustHave {
		if !strings.Contains(q, s) {
			t.Fatalf("query missing %q:\n%s", s, q)
		}
	}
	for _, s := range mustNot {
		if strings.Contains(q, s) {
			t.Fatalf("query must not contain %q:\n%s", s, q)
		}
	}
}

var msNoColumnFuncs = []string{"DATE(", "STR_TO_DATE(", "DATE_FORMAT("}

func TestLoadPickResearchRatingsAsOf(t *testing.T) {
	withPickToday(t, "2026-12-10") // asOf 早于市场当前本地日期 → 补跑，带截断窗口
	svc, conn := newMSCaptureService(t)
	out := svc.loadPickResearchRatings(context.Background(), "US", []string{"AAPL", "MSFT"}, "2026-12-05")
	if len(conn.queries) != 2 {
		t.Fatalf("want rating query and financial fallback query, got %d", len(conn.queries))
	}
	assertMSQuery(t, conn.queries[0], []string{
		"ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY create_time DESC, id DESC)",
		"symbol IN (?,?)", "create_time < ?", "(analyzed_at IS NULL OR analyzed_at < ?)", "t.rn = 1",
	}, msNoColumnFuncs)
	wantArgs := []any{"US", "AAPL", "MSFT", "2026-12-06", "2026-12-06"}
	if !reflect.DeepEqual(conn.args[0], wantArgs) {
		t.Fatalf("args got %v want %v", conn.args[0], wantArgs)
	}
	assertMSQuery(t, conn.queries[1], []string{"FROM research_company_financials", "ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY period_end DESC)", "period_end>=?", "period_end<=?", "t.rn=1"}, []string{"period_end<=''"})
	if want := []any{"US", "2025-10-31", "2026-10-21", "MSFT"}; !reflect.DeepEqual(conn.args[1], want) {
		t.Fatalf("financial fallback args got %v want %v", conn.args[1], want)
	}
	r, ok := out["AAPL"]
	if !ok || r.TotalScore != 80 || r.Quality != 60 {
		t.Fatalf("unexpected result %+v", out)
	}
}

func TestLoadPickResearchRatingsNoAsOfKeepsLatest(t *testing.T) {
	withPickToday(t, "2026-12-10")
	svc, conn := newMSCaptureService(t)
	svc.loadPickResearchRatings(context.Background(), "US", []string{"AAPL"}, "")
	assertMSQuery(t, conn.queries[0], []string{"ROW_NUMBER() OVER (PARTITION BY symbol", "t.rn = 1"},
		[]string{"create_time <", "analyzed_at"})
	if !reflect.DeepEqual(conn.args[0], []any{"US", "AAPL"}) {
		t.Fatalf("args got %v", conn.args[0])
	}
}

func TestLoadPickExtendedSentimentWindow(t *testing.T) {
	svc, conn := newMSCaptureService(t)
	out := svc.loadPickExtendedSentiment(context.Background(), "HK", []string{"00700"}, "2026-12-05")
	assertMSQuery(t, conn.queries[0], []string{
		"ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY as_of DESC)", "as_of >= ?", "as_of < ?", "t.rn = 1",
	}, append([]string{"as_of <= ?"}, msNoColumnFuncs...))
	if !reflect.DeepEqual(conn.args[0], []any{"HK", "00700", "2026-12-02", "2026-12-05"}) {
		t.Fatalf("args got %v", conn.args[0])
	}
	if out["00700"].Score != 12 && out["700"].Score != 12 {
		t.Fatalf("unexpected result %+v", out)
	}

	svc.loadPickExtendedSentiment(context.Background(), "US", []string{"AAPL"}, "2026-12-05")
	assertMSQuery(t, conn.queries[1], []string{"as_of >= ?", "as_of <= ?"}, nil)

	svc.loadPickExtendedSentiment(context.Background(), "HK", []string{"00700"}, "")
	assertMSQuery(t, conn.queries[2], []string{"ROW_NUMBER()", "t.rn = 1"}, []string{"as_of >=", "as_of <"})
	if !reflect.DeepEqual(conn.args[2], []any{"HK", "00700"}) {
		t.Fatalf("args got %v", conn.args[2])
	}
}

func TestLoadPickHeatAnomaliesWindow(t *testing.T) {
	svc, conn := newMSCaptureService(t)
	out := svc.loadPickHeatAnomalies(context.Background(), "US", []string{"AAPL"}, "2026-12-05")
	assertMSQuery(t, conn.queries[0], []string{
		"ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY trade_date DESC)", "trade_date >= ?", "trade_date <= ?", "t.rn = 1",
	}, msNoColumnFuncs)
	if !reflect.DeepEqual(conn.args[0], []any{"US", "AAPL", "2026-11-30", "2026-12-05"}) {
		t.Fatalf("args got %v", conn.args[0])
	}
	if out["AAPL"].Score != 40 {
		t.Fatalf("unexpected result %+v", out)
	}

	svc.loadPickHeatAnomalies(context.Background(), "US", []string{"AAPL"}, "")
	assertMSQuery(t, conn.queries[1], []string{"ROW_NUMBER()", "t.rn = 1"}, []string{"trade_date >=", "trade_date <="})
}

func TestLoadPickMultiSourceInvalidAsOfFailsClosed(t *testing.T) {
	svc, conn := newMSCaptureService(t)
	ctx := context.Background()
	if len(svc.loadPickResearchRatings(ctx, "US", []string{"AAPL"}, "bad")) != 0 ||
		len(svc.loadPickExtendedSentiment(ctx, "US", []string{"AAPL"}, "bad")) != 0 ||
		len(svc.loadPickHeatAnomalies(ctx, "US", []string{"AAPL"}, "bad")) != 0 {
		t.Fatalf("invalid asOf must yield empty maps")
	}
	if len(conn.queries) != 0 {
		t.Fatalf("invalid asOf must not query, got %d", len(conn.queries))
	}
}

// withPickToday 把「市场当前本地日期」固定为 today，测试结束时恢复；返回每次取时钟时传入的市场代码。
// 本包测试不使用 t.Parallel，替换包级变量是安全的。
func withPickToday(t *testing.T, today string) *[]string {
	t.Helper()
	prev := pickMarketToday
	mkts := &[]string{}
	pickMarketToday = func(mkt string) string {
		*mkts = append(*mkts, mkt)
		return today
	}
	t.Cleanup(func() { pickMarketToday = prev })
	return mkts
}

func assertMSMarkets(t *testing.T, mkts *[]string, want string) {
	t.Helper()
	if len(*mkts) == 0 {
		t.Fatalf("market clock not consulted")
	}
	for _, m := range *mkts {
		if m != want {
			t.Fatalf("market clock consulted with %q want %q (all: %v)", m, want, *mkts)
		}
	}
}

func TestIsPickBackfill(t *testing.T) {
	cases := []struct {
		asOf, today string
		want        bool
	}{
		{"", "2026-12-10", false},
		{"   ", "2026-12-10", false},
		{"2026-12-10", "2026-12-10", false},
		{"2026-12-11", "2026-12-10", false},
		{"2026-12-09", "2026-12-10", true},
		{" 2026-12-09 ", "2026-12-10", true},
		{"2026-11-30", "2026-12-01", true},
		{"2026-12-31", "2027-01-01", true},
		{"2027-01-01", "2026-12-31", false},
		{"2026/12/09", "2026-12-10", false},
		{"2026-12-09", "", false},
		{"2026-12-09", "bad", false},
	}
	for _, tc := range cases {
		if got := isPickBackfill(tc.asOf, tc.today); got != tc.want {
			t.Fatalf("isPickBackfill(%q, %q) = %v want %v", tc.asOf, tc.today, got, tc.want)
		}
	}
}

func TestLoadPickResearchRatingsRealtimeNoDateFilter(t *testing.T) {
	mkts := withPickToday(t, "2026-12-10")
	svc, conn := newMSCaptureService(t)
	for _, asOf := range []string{"2026-12-10", "2026-12-11"} {
		svc.loadPickResearchRatings(context.Background(), "US", []string{"AAPL"}, asOf)
	}
	if len(conn.queries) != 2 {
		t.Fatalf("want 2 queries, got %d", len(conn.queries))
	}
	for i, q := range conn.queries {
		assertMSQuery(t, q, []string{"market = ? AND symbol IN (?) AND total_score IS NOT NULL", "t.rn = 1"},
			[]string{"create_time <", "analyzed_at"})
		if !reflect.DeepEqual(conn.args[i], []any{"US", "AAPL"}) {
			t.Fatalf("query %d args got %v", i, conn.args[i])
		}
	}
	assertMSMarkets(t, mkts, "US")
}

func TestLoadPickResearchRatingsBackfillYearEnd(t *testing.T) {
	withPickToday(t, "2027-01-04")
	svc, conn := newMSCaptureService(t)
	svc.loadPickResearchRatings(context.Background(), "US", []string{"AAPL"}, "2026-12-31")
	assertMSQuery(t, conn.queries[0], []string{"market = ? AND symbol IN (?)", "create_time < ?", "(analyzed_at IS NULL OR analyzed_at < ?)"},
		msNoColumnFuncs)
	if !reflect.DeepEqual(conn.args[0], []any{"US", "AAPL", "2027-01-01", "2027-01-01"}) {
		t.Fatalf("args got %v", conn.args[0])
	}
}

func TestLoadSymbolNewsEventRatiosAsOf(t *testing.T) {
	ctx := context.Background()
	syms := []string{"AAPL", "MSFT"}
	mkts := withPickToday(t, "2026-03-10")
	for _, asOf := range []string{"", "2026-03-10", "2026-03-11"} {
		svc, conn := newMSCaptureService(t)
		svc.loadSymbolNewsEventRatios(ctx, "US", syms, asOf)
		if len(conn.queries) != 1 {
			t.Fatalf("asOf %q: want 1 query, got %d", asOf, len(conn.queries))
		}
		assertMSQuery(t, conn.queries[0], []string{
			"FROM algo_news_event\nWHERE market=? AND day >= DATE_SUB(CURDATE(), INTERVAL 1 DAY) AND symbol IN (?,?)\n",
		}, []string{"day >= ?", "day <= ?"})
		if !reflect.DeepEqual(conn.args[0], []any{"US", "AAPL", "MSFT"}) {
			t.Fatalf("asOf %q: args got %v", asOf, conn.args[0])
		}
	}
	for _, tc := range []struct{ asOf, lower string }{
		{"2026-03-01", "2026-02-28"}, // 跨月
		{"2026-01-01", "2025-12-31"}, // 跨年
	} {
		svc, conn := newMSCaptureService(t)
		svc.loadSymbolNewsEventRatios(ctx, "US", syms, tc.asOf)
		assertMSQuery(t, conn.queries[0], []string{
			"WHERE market=? AND day >= ? AND day <= ? AND symbol IN (?,?)\n",
		}, append([]string{"CURDATE"}, msNoColumnFuncs...))
		if want := []any{"US", tc.lower, tc.asOf, "AAPL", "MSFT"}; !reflect.DeepEqual(conn.args[0], want) {
			t.Fatalf("asOf %q: args got %v want %v", tc.asOf, conn.args[0], want)
		}
	}
	assertMSMarkets(t, mkts, "US")

	svc, conn := newMSCaptureService(t)
	if out := svc.loadSymbolNewsEventRatios(ctx, "US", syms, "bad"); len(out) != 0 || len(conn.queries) != 0 {
		t.Fatalf("invalid asOf must fail closed without query, got %v / %d queries", out, len(conn.queries))
	}
}

func TestLoadSymbolNewsBundleAsOf(t *testing.T) {
	ctx := context.Background()
	likes := []any{"%AAPL%", "%AAPL%", "%Apple%", "%Apple%"}
	const (
		sentQ  = "FROM algo_symbol_sentiment\nWHERE symbol=? AND market=? AND "
		eventQ = "FROM algo_news_event\nWHERE symbol=? AND market=? AND "
		newsQ  = "WHERE COALESCE(skip_analysis,0)=0\n  AND "
	)

	mkts := withPickToday(t, "2026-12-10")
	for _, asOf := range []string{"", "2026-12-10"} {
		svc, conn := newMSCaptureService(t)
		svc.loadSymbolNewsBundle(ctx, " us ", "aapl", "Apple", asOf)
		if len(conn.queries) != 3 {
			t.Fatalf("asOf %q: want 3 queries, got %d", asOf, len(conn.queries))
		}
		assertMSQuery(t, conn.queries[0], []string{sentQ + "as_of >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)\n"}, []string{"as_of >= ?"})
		assertMSQuery(t, conn.queries[1], []string{eventQ + "day >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)\n"}, []string{"day >= ?"})
		assertMSQuery(t, conn.queries[2], []string{newsQ + "COALESCE(pub_time, create_time) >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR)\n"},
			[]string{"COALESCE(pub_time, create_time) < ?"})
		for i, want := range [][]any{{"AAPL", "US"}, {"AAPL", "US"}, likes} {
			if !reflect.DeepEqual(conn.args[i], want) {
				t.Fatalf("asOf %q query %d: args got %v want %v", asOf, i, conn.args[i], want)
			}
		}
	}
	assertMSMarkets(t, mkts, "US")

	noRealtime := []string{"CURDATE", "UTC_TIMESTAMP", "DATE(as_of", "DATE(day", "DATE(pub_time"}
	for _, tc := range []struct{ today, asOf, lower3, lower2, upper1 string }{
		{"2026-03-10", "2026-03-02", "2026-02-27", "2026-02-28", "2026-03-03"}, // 跨月
		{"2027-01-05", "2027-01-01", "2026-12-29", "2026-12-30", "2027-01-02"}, // 下界跨年
		{"2027-01-05", "2026-12-31", "2026-12-28", "2026-12-29", "2027-01-01"}, // 上界跨年
	} {
		withPickToday(t, tc.today)
		svc, conn := newMSCaptureService(t)
		svc.loadSymbolNewsBundle(ctx, "US", "AAPL", "Apple", tc.asOf)
		if len(conn.queries) != 3 {
			t.Fatalf("asOf %q: want 3 queries, got %d", tc.asOf, len(conn.queries))
		}
		assertMSQuery(t, conn.queries[0], []string{sentQ + "as_of >= ? AND as_of <= ?\n"}, noRealtime)
		assertMSQuery(t, conn.queries[1], []string{eventQ + "day >= ? AND day <= ?\n"}, noRealtime)
		assertMSQuery(t, conn.queries[2], []string{newsQ + "COALESCE(pub_time, create_time) >= ? AND COALESCE(pub_time, create_time) < ?\n"}, noRealtime)
		win := []any{"AAPL", "US", tc.lower3, tc.asOf}
		news := append([]any{tc.lower2, tc.upper1}, likes...)
		for i, want := range [][]any{win, win, news} {
			if !reflect.DeepEqual(conn.args[i], want) {
				t.Fatalf("asOf %q query %d: args got %v want %v", tc.asOf, i, conn.args[i], want)
			}
		}
	}

	svc, conn := newMSCaptureService(t)
	if out := svc.loadSymbolNewsBundle(ctx, "US", "AAPL", "Apple", "bad"); len(conn.queries) != 0 || out["score"] != nil {
		t.Fatalf("invalid asOf must fail closed without query, got %v / %d queries", out, len(conn.queries))
	}
}

func TestLoadPickResearchRatingsUnknownMarketColumnFallback(t *testing.T) {
	unknown := errors.New("Unknown column 'market' in 'where clause'")
	for _, tc := range []struct {
		market      string
		wantQueries int
	}{{"US", 2}, {"HK", 1}, {"CN", 1}} {
		t.Run(tc.market, func(t *testing.T) {
			withPickToday(t, "2026-12-10")
			svc, conn := newMSCaptureService(t)
			conn.queryErr = func(q string) error {
				if strings.Contains(q, "FROM research_company_rating") && strings.Contains(q, "market = ?") {
					return unknown
				}
				return nil
			}
			out := svc.loadPickResearchRatings(context.Background(), tc.market, []string{"AAPL"}, "")
			if len(conn.queries) != tc.wantQueries {
				t.Fatalf("queries=%d want %d", len(conn.queries), tc.wantQueries)
			}
			if tc.market == "US" {
				if _, ok := out["AAPL"]; !ok {
					t.Fatalf("US legacy fallback did not return rating: %v", out)
				}
				if !strings.Contains(conn.queries[1], "FROM research_company_rating") || strings.Contains(conn.queries[1], "market = ?") {
					t.Fatalf("expected US symbol-only fallback: %s", conn.queries[1])
				}
			} else if len(out) != 0 {
				t.Fatalf("%s must not fall back across markets: %v", tc.market, out)
			}
		})
	}
}

func TestLoadPickResearchFinancialFallbackClampsScores(t *testing.T) {
	withPickToday(t, "2026-12-10")
	svc, conn := newMSCaptureService(t)
	conn.noRatingRows = true
	conn.financialRows = [][]driver.Value{{"AAPL", 100.0, 10.0, 100.0, 100.0, 1.0, 100.0, 1.0}}
	out := svc.loadPickResearchRatings(context.Background(), "US", []string{"AAPL"}, "")
	r, ok := out["AAPL"]
	if !ok || r.Growth != 100 || r.Quality != 100 || r.TotalScore != 100 {
		t.Fatalf("financial fallback scores must clamp to [0,100], got %+v", r)
	}
	if len(conn.queries) != 2 || !strings.Contains(conn.queries[1], "period_end>=?") || !strings.Contains(conn.queries[1], "period_end<=?") || !strings.Contains(conn.queries[1], "ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY period_end DESC)") || !strings.Contains(conn.queries[1], "IFNULL(revenue_yoy,0)") {
		t.Fatalf("missing bounded financial window: %v", conn.queries)
	}
	if got, want := conn.args[1][:3], []any{"US", "2025-11-05", "2026-12-10"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("realtime financial bounds got %v want %v", got, want)
	}
}

func TestLoadTopMLSymbolsDateOptionalAndLatestPredictionSQL(t *testing.T) {
	svc, conn := newMSCaptureService(t)
	_ = svc.loadTopMLSymbols(context.Background(), "US", "", 30)
	if len(conn.queries) != 1 {
		t.Fatalf("want one pool query, got %d", len(conn.queries))
	}
	assertMSQuery(t, conn.queries[0], []string{
		"ROW_NUMBER() OVER (PARTITION BY p.symbol ORDER BY p.trade_date DESC)",
		"ranked.rn = 1", "ranked.ensemble_score DESC", "p.symbol NOT LIKE '^%'", "NOT LIKE '%ST%'",
		"MAX(h2.trade_date)",
	}, []string{"trade_date <= ''", "trade_date >= ''"})
	if want := []any{"US", "US", "US", int64(30)}; !reflect.DeepEqual(conn.args[0], want) {
		t.Fatalf("empty tradeDate args got %v want %v", conn.args[0], want)
	}

	_ = svc.loadTopMLSymbols(context.Background(), "US", "2026-12-11", 10)
	if len(conn.queries) != 2 || !strings.Contains(conn.queries[1], "p.trade_date <= ? AND p.trade_date >= ?") || !strings.Contains(conn.queries[1], "h.trade_date = ?") {
		t.Fatalf("dated query must bound prediction and snapshot dates: %v", conn.queries)
	}
	if want := []any{"US", "2026-12-11", "2026-11-27", "US", "2026-12-11", int64(10)}; !reflect.DeepEqual(conn.args[1], want) {
		t.Fatalf("dated tradeDate args got %v want %v", conn.args[1], want)
	}
}
