package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func TestTruncateRuneSafe(t *testing.T) {
	s := "中文测试截断ABC"
	got := truncate(s, 5)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 5 || got != "中文测试截" {
		t.Fatalf("unexpected truncate=%q", got)
	}
	if truncate(s, 0) != "" {
		t.Fatal("n=0 should return empty string")
	}
}

type txRecord struct {
	query string
	args  []driver.Value
}

type storeFakeConnector struct {
	protectedRows [][]driver.Value
	txStarted     int
	txCommitted   int
	txRolledBack  int
	execs         []txRecord
	queries       []txRecord
}

func (c *storeFakeConnector) Connect(context.Context) (driver.Conn, error) {
	return &storeFakeConn{c: c}, nil
}
func (c *storeFakeConnector) Driver() driver.Driver { return nil }

type storeFakeConn struct{ c *storeFakeConnector }

func (f *storeFakeConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (f *storeFakeConn) Close() error                        { return nil }
func (f *storeFakeConn) Begin() (driver.Tx, error)           { return f.BeginTx(context.Background(), driver.TxOptions{}) }
func (f *storeFakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	f.c.txStarted++
	return &storeFakeTx{c: f.c}, nil
}

type storeFakeTx struct{ c *storeFakeConnector }

func (t *storeFakeTx) Commit() error {
	t.c.txCommitted++
	return nil
}
func (t *storeFakeTx) Rollback() error {
	t.c.txRolledBack++
	return nil
}

func (f *storeFakeConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	f.c.queries = append(f.c.queries, txRecord{query: query, args: vals})
	if strings.Contains(query, "SELECT list_id FROM quant_daily_list") {
		return &memRows{cols: []string{"list_id"}, rows: [][]driver.Value{{int64(10)}}}, nil
	}
	if strings.Contains(query, "SELECT symbol, market FROM quant_daily_list_item") {
		return &memRows{cols: []string{"symbol", "market"}, rows: f.c.protectedRows}, nil
	}
	return &emptyDriverRows{}, nil
}

func (f *storeFakeConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	f.c.execs = append(f.c.execs, txRecord{query: query, args: vals})
	return driver.ResultNoRows, nil
}

type memRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *memRows) Columns() []string { return r.cols }
func (r *memRows) Close() error      { return nil }
func (r *memRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestUpsertDailyListPreservesProtectedStatusesAndUpdatesCount(t *testing.T) {
	conn := &storeFakeConnector{
		protectedRows: [][]driver.Value{{"AAPL", "US"}},
	}
	db := sql.OpenDB(conn)
	defer db.Close()

	svc := &Service{db: db}
	buys := []quantfactor.Signal{
		{Symbol: "AAPL", Market: "US", Score: 90, Confidence: 80, Reason: "already queued"},
		{Symbol: "MSFT", Market: "US", Score: 85, Confidence: 78, Reason: "fresh pick"},
	}
	res, err := svc.upsertDailyList(
		context.Background(), 1,
		time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC),
		"balanced", "open", "msg", buys, nil, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if conn.txStarted != 1 || conn.txCommitted != 1 {
		t.Fatalf("expected 1 tx start & commit, got start=%d commit=%d", conn.txStarted, conn.txCommitted)
	}
	if res["itemCount"] != 2 {
		t.Fatalf("expected total itemCount=2 (1 protected + 1 inserted), got %v", res["itemCount"])
	}
	var sawSafeDelete, sawInsertMSFT, sawSkipAAPL, sawFinalCountUpdate bool
	sawSkipAAPL = true
	for _, ex := range conn.execs {
		if strings.Contains(ex.query, "DELETE FROM quant_daily_list_item") {
			if !strings.Contains(ex.query, "status NOT IN ('queued','submitting','submitted','filled','unknown')") {
				t.Fatalf("delete query must protect active statuses: %s", ex.query)
			}
			sawSafeDelete = true
		}
		if strings.Contains(ex.query, "INSERT INTO quant_daily_list_item") {
			if !strings.Contains(ex.query, "`signal`") {
				t.Fatalf("quant_daily_list_item insert must backtick signal: %s", ex.query)
			}
			if len(ex.args) >= 4 && ex.args[3] == "AAPL" {
				sawSkipAAPL = false
			}
			if len(ex.args) >= 4 && ex.args[3] == "MSFT" {
				sawInsertMSFT = true
			}
		}
		if strings.Contains(ex.query, "UPDATE quant_daily_list SET item_count=?") && len(ex.args) >= 1 && ex.args[0] == int64(2) {
			sawFinalCountUpdate = true
		}
	}
	if !sawSafeDelete || !sawSkipAAPL || !sawInsertMSFT || !sawFinalCountUpdate {
		t.Fatalf("unexpected execs: del=%v skipAAPL=%v insMSFT=%v countUpd=%v", sawSafeDelete, sawSkipAAPL, sawInsertMSFT, sawFinalCountUpdate)
	}
}

func TestPersistStrategyRunSingleTxAndIncludesMarket(t *testing.T) {
	conn := &storeFakeConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	svc := &Service{db: db}
	sigs := []quantfactor.Signal{
		{
			Symbol: "0700.HK", Market: "HK", Signal: "BUY", Score: 88, Confidence: 82, OK: true, Reason: "strong",
			Metrics: quantfactor.Metrics{TradeDate: "2026-12-04", Alpha101: map[string]float64{"a1": 1.2}},
		},
	}
	if _, _, err := svc.persistStrategyRun(context.Background(), 1, "balanced", 1, sigs); err != nil {
		t.Fatal(err)
	}
	if conn.txStarted != 1 || conn.txCommitted != 1 {
		t.Fatalf("expected single tx commit, start=%d commit=%d", conn.txStarted, conn.txCommitted)
	}
	var sawMarket bool
	for _, ex := range conn.execs {
		if strings.Contains(ex.query, "INSERT INTO quant_strategy_signal") {
			if !strings.Contains(ex.query, "`signal`") {
				t.Fatalf("quant_strategy_signal insert must backtick signal: %s", ex.query)
			}
			for _, a := range ex.args {
				if s, ok := a.(string); ok && strings.Contains(s, `"market":"HK"`) {
					sawMarket = true
				}
			}
		}
	}
	if !sawMarket {
		t.Fatal("expected factor_json to include market field")
	}
}
