package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCalculateMicrostructureFactors(t *testing.T) {
	baseTime := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	bars := make([]minuteBar, 80)
	for i := range bars {
		closePrice := 100 + float64(i)*0.1
		bars[i] = minuteBar{
			barTime: baseTime.Add(time.Duration(i) * time.Minute),
			hasTime: true,
			open:    closePrice - 0.05,
			high:    closePrice + 0.1,
			low:     closePrice - 0.1,
			close:   closePrice,
			volume:  10,
		}
	}
	m := calculateMicrostructure(bars)
	if m.barCount != 80 || m.open30Ret <= 0 || m.close30Ret <= 0 || m.vwap <= 100 || m.vwapDevPct <= 0 || m.realizedJumpVol < 0 || math.Abs(m.volumeConcentrationHHI-1.0/80.0) > 1e-4 {
		t.Fatalf("unexpected metrics: %+v", m)
	}
}

func TestCalculateMicrostructureUsesTrueBarTime30MinWindows(t *testing.T) {
	// 5-minute sparse bars from 09:30 to 15:00 (67 bars): index 29 would be 11:55,
	// whereas true bar_time +30m is 10:00 (index 6) and -30m is 14:30 (index 60).
	baseTime := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	bars := make([]minuteBar, 67)
	for i := range bars {
		ts := baseTime.Add(time.Duration(i*5) * time.Minute)
		price := 100.0
		switch {
		case i == 6: // 10:00 -> +10%
			price = 110.0
		case i > 6 && i < 60: // midday spike to 150 must not affect open30 or close30
			price = 150.0
		case i == 60: // 14:30 -> base for close30
			price = 120.0
		case i > 60 && i < 66:
			price = 122.0
		case i == 66: // 15:00 -> +5% from 14:30
			price = 126.0
		}
		bars[i] = minuteBar{barTime: ts, hasTime: true, open: price, high: price, low: price, close: price, volume: 100}
	}
	m := calculateMicrostructure(bars)
	if math.Abs(m.open30Ret-10.0) > 1e-6 {
		t.Fatalf("open30Ret=%v want 10.0 (by bar_time 09:30..10:00)", m.open30Ret)
	}
	if math.Abs(m.close30Ret-5.0) > 1e-6 {
		t.Fatalf("close30Ret=%v want 5.0 (by bar_time 14:30..15:00)", m.close30Ret)
	}
	if math.Abs(m.divergence-(-5.0)) > 1e-6 {
		t.Fatalf("divergence=%v want -5.0", m.divergence)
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
var microTestRowsBuilder func() [][]driver.Value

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
	if microTestRowsBuilder != nil {
		return &microTestRows{columns: []string{"symbol", "bar_time", "open", "high", "low", "close", "volume"}, values: microTestRowsBuilder()}, nil
	}
	baseTime := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	values := make([][]driver.Value, 0, 140)
	for _, symbol := range []string{"AAA", "BBB"} {
		for i := 0; i < 65; i++ {
			price := 100.0 + float64(i)*0.1
			if symbol == "BBB" {
				price = 200.0 - float64(i)*0.1
			}
			ts := baseTime.Add(time.Duration(i) * time.Minute).Format("2006-01-02 15:04:05")
			values = append(values, []driver.Value{symbol, ts, price, price + 1, price - 1, price, 10.0})
		}
	}
	// Include a sparse symbol with < 60 bars to verify minMicrostructureBars filter.
	for i := 0; i < 40; i++ {
		ts := baseTime.Add(time.Duration(i) * time.Minute).Format("2006-01-02 15:04:05")
		values = append(values, []driver.Value{"SPARSE", ts, 50.0, 51.0, 49.0, 50.0, 10.0})
	}
	return &microTestRows{columns: []string{"symbol", "bar_time", "open", "high", "low", "close", "volume"}, values: values}, nil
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
	microTestRowsBuilder = nil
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

func TestComputeMicrostructureStreamsBatchNoTurnoverAndEnforcesMin60Bars(t *testing.T) {
	resetMicroTestState()
	result, err := (&Service{db: openMicroTestDB(t)}).ComputeMicrostructureDaily(context.Background(), "us", "2026-12-22")
	if err != nil || result["symbols"] != 2 || result["skippedSymbols"] != 1 {
		t.Fatalf("result=%v err=%v", result, err)
	}
	microTestMu.Lock()
	defer microTestMu.Unlock()
	for _, q := range microTestQueries {
		if strings.Contains(strings.ToLower(q), "turnover") {
			t.Fatalf("minute query must NOT reference nonexistent turnover column: %s", q)
		}
	}
	// Two valid symbols should be flushed together in 1 multi-row batch INSERT (24 bind args).
	if len(microTestExecs) != 1 || len(microTestExecs[0]) != 24 {
		t.Fatalf("expected 1 batched multi-row INSERT with 24 args, got execs=%d args0=%d", len(microTestExecs), len(microTestExecs[0]))
	}
	seen := map[string]bool{
		microTestExecs[0][1].Value.(string):  true,
		microTestExecs[0][13].Value.(string): true,
	}
	if !seen["AAA"] || !seen["BBB"] {
		t.Fatalf("symbols were not independently written: %v", seen)
	}
	if microTestExecs[0][11].Value != int64(65) || microTestExecs[0][23].Value != int64(65) {
		t.Fatalf("bar_count args=%v %v", microTestExecs[0][11].Value, microTestExecs[0][23].Value)
	}
	if !strings.Contains(microTestExecSQL, "(market,symbol,trade_date") || strings.Contains(strings.ToLower(microTestExecSQL), ",vwap,") {
		t.Fatalf("DDL mismatch in SQL: %s", microTestExecSQL)
	}
}

func TestComputeMicrostructureStreamsMultipleBatches(t *testing.T) {
	resetMicroTestState()
	baseTime := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	microTestRowsBuilder = func() [][]driver.Value {
		rows := make([][]driver.Value, 0, (microFlushBatchSize+5)*60)
		for s := 0; s < microFlushBatchSize+5; s++ {
			sym := fmt.Sprintf("S%04d", s)
			for i := 0; i < 60; i++ {
				ts := baseTime.Add(time.Duration(i) * time.Minute).Format("2006-01-02 15:04:05")
				p := 100.0 + float64(i)*0.05
				rows = append(rows, []driver.Value{sym, ts, p, p + 0.5, p - 0.5, p, 100.0})
			}
		}
		return rows
	}
	result, err := (&Service{db: openMicroTestDB(t)}).ComputeMicrostructureDaily(context.Background(), "CN", "2026-12-22")
	if err != nil || result["symbols"] != microFlushBatchSize+5 {
		t.Fatalf("result=%v err=%v", result, err)
	}
	microTestMu.Lock()
	defer microTestMu.Unlock()
	if len(microTestExecs) != 2 {
		t.Fatalf("expected 2 streaming batch flushes (100 + 5), got %d", len(microTestExecs))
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
