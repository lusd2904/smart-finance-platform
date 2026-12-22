package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

func TestCalculateMicrostructureFactors(t *testing.T) {
	bars := make([]minuteBar, 40)
	for i := range bars {
		close := 100 + float64(i)*0.1
		bars[i] = minuteBar{open: close - 0.05, high: close + 0.1, low: close - 0.1, close: close, volume: 10, turnover: close * 10}
	}
	m := calculateMicrostructure(bars)
	if m.barCount != 40 || m.open30Ret <= 0 || m.close30Ret <= 0 || m.divergence < -0.1 || m.vwap <= 100 || m.vwapDevPct <= 0 || m.realizedJumpVol < 0 || m.volumeConcentrationHHI < 0.0249 || m.volumeConcentrationHHI > 0.0251 {
		t.Fatalf("unexpected metrics: %+v", m)
	}
}

type microTestDriver struct{}
type microTestConn struct{}
type microTestRows struct {
	values  [][]driver.Value
	at      int
	columns []string
}
type microTestResult struct{}

var microTestMu sync.Mutex
var microTestExecs [][]driver.NamedValue
var microTestExecSQL string
var microTestQueries []string
var microTestQueryError, microTestExecError error
var microTestNullMax bool

func init()                                               { sql.Register("market_worker_micro_test", microTestDriver{}) }
func (microTestDriver) Open(string) (driver.Conn, error)  { return microTestConn{}, nil }
func (microTestConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (microTestConn) Close() error                        { return nil }
func (microTestConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (microTestConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	microTestMu.Lock()
	defer microTestMu.Unlock()
	microTestQueries = append(microTestQueries, query)
	if microTestQueryError != nil {
		return nil, microTestQueryError
	}
	if strings.Contains(query, "MAX(trade_date)") {
		if microTestNullMax {
			return &microTestRows{columns: []string{"MAX(trade_date)"}, values: [][]driver.Value{{nil}}}, nil
		}
		return &microTestRows{columns: []string{"MAX(trade_date)"}, values: [][]driver.Value{{"2026-12-22"}}}, nil
	}
	values := make([][]driver.Value, 0, 8)
	for _, symbol := range []string{"AAA", "BBB"} {
		for i := 0; i < 4; i++ {
			price := 100.0 + float64(i)
			if symbol == "BBB" {
				price = 200 - float64(i)
			}
			values = append(values, []driver.Value{symbol, "09:30", price, price + 1, price - 1, price, 10.0, price * 10})
		}
	}
	return &microTestRows{columns: []string{"symbol", "bar_time", "open", "high", "low", "close", "volume", "turnover"}, values: values}, nil
}
func (microTestConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	microTestMu.Lock()
	defer microTestMu.Unlock()
	microTestExecSQL = query
	microTestExecs = append(microTestExecs, append([]driver.NamedValue(nil), args...))
	return microTestResult{}, microTestExecError
}
func (r *microTestRows) Columns() []string { return r.columns }
func (*microTestRows) Close() error        { return nil }
func (r *microTestRows) Next(dest []driver.Value) error {
	if r.at >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.at])
	r.at++
	return nil
}
func (microTestResult) LastInsertId() (int64, error) { return 0, nil }
func (microTestResult) RowsAffected() (int64, error) { return 1, nil }
func resetMicroTestState() {
	microTestMu.Lock()
	defer microTestMu.Unlock()
	microTestExecs = nil
	microTestExecSQL = ""
	microTestQueries = nil
	microTestQueryError = nil
	microTestExecError = nil
	microTestNullMax = false
}
func openMicroTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("market_worker_micro_test", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestComputeMicrostructureGroupsBySymbolAndMatchesDDL(t *testing.T) {
	resetMicroTestState()
	result, err := (&Service{db: openMicroTestDB(t)}).ComputeMicrostructureDaily(context.Background(), "us", "2026-12-22")
	if err != nil || result["symbols"] != 2 {
		t.Fatalf("result=%v err=%v", result, err)
	}
	microTestMu.Lock()
	defer microTestMu.Unlock()
	if len(microTestExecs) != 2 {
		t.Fatalf("expected two symbol writes, got %d", len(microTestExecs))
	}
	seen := map[string]bool{}
	for _, args := range microTestExecs {
		seen[args[1].Value.(string)] = true
		if args[11].Value != int64(4) {
			t.Fatalf("bar_count arg=%v", args[11].Value)
		}
	}
	if !seen["AAA"] || !seen["BBB"] {
		t.Fatalf("symbols were not independently written: %v", seen)
	}
	if !strings.Contains(microTestExecSQL, "(market,symbol,trade_date") || strings.Contains(strings.ToLower(microTestExecSQL), ",vwap,") {
		t.Fatalf("DDL mismatch in SQL: %s", microTestExecSQL)
	}
}

func TestComputeMicrostructureAllAndEmptyMarkets(t *testing.T) {
	for _, market := range []string{"ALL", ""} {
		resetMicroTestState()
		result, err := (&Service{db: openMicroTestDB(t)}).ComputeMicrostructureDaily(context.Background(), market, "2026-12-22")
		if err != nil {
			t.Fatal(err)
		}
		markets := result["markets"].(map[string]interface{})
		if len(markets) != 3 || markets["US"] == nil || markets["HK"] == nil || markets["CN"] == nil {
			t.Fatalf("markets=%v", markets)
		}
	}
}

func TestComputeMicrostructureNullMaxDateSkips(t *testing.T) {
	resetMicroTestState()
	microTestNullMax = true
	result, err := (&Service{db: openMicroTestDB(t)}).ComputeMicrostructureDaily(context.Background(), "US", "")
	if err != nil || result["skipped"] != true || result["reason"] != "no minute data" {
		t.Fatalf("result=%v err=%v", result, err)
	}
}

func TestComputeMicrostructureNoDatabaseSkips(t *testing.T) {
	result, err := (*Service)(nil).ComputeMicrostructureDaily(context.Background(), "US", "")
	if err != nil || result["skipped"] != true {
		t.Fatalf("result=%v err=%v", result, err)
	}
}

func TestComputeMicrostructureMissingTablesSkip(t *testing.T) {
	resetMicroTestState()
	microTestQueryError = errors.New("Table 'db.market_price_history_minute' doesn't exist")
	result, err := (&Service{db: openMicroTestDB(t)}).ComputeMicrostructureDaily(context.Background(), "US", "2026-12-22")
	if err != nil || result["skipped"] != true {
		t.Fatalf("result=%v err=%v", result, err)
	}
}
