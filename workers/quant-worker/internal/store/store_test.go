package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/factorqc"
)

func TestPayloadTargetsParsesObjectsAndStrings(t *testing.T) {
	payload := map[string]any{
		"symbols": []any{
			map[string]any{"symbol": "0700.HK", "market": "HK"},
			map[string]any{"symbol": "600519", "market": "CN"},
			"AAPL",
			"9988.HK",
		},
	}
	got := payloadTargets(payload)
	if len(got) != 4 {
		t.Fatalf("len=%d got=%+v", len(got), got)
	}
	if got[0].symbol != "0700.HK" || got[0].market != "HK" {
		t.Fatalf("item0=%+v", got[0])
	}
	if got[1].symbol != "600519" || got[1].market != "CN" {
		t.Fatalf("item1=%+v", got[1])
	}
	if got[2].symbol != "AAPL" || got[2].market != "US" {
		t.Fatalf("item2=%+v", got[2])
	}
	if got[3].symbol != "9988.HK" || got[3].market != "HK" {
		t.Fatalf("item3=%+v", got[3])
	}
}

type recordedSQL struct {
	query string
	args  []any
}

type mockExec struct {
	calls []recordedSQL
	errAt int
}

func (m *mockExec) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	m.calls = append(m.calls, recordedSQL{query: query, args: args})
	if m.errAt > 0 && len(m.calls) == m.errAt {
		return nil, errors.New("simulated db error")
	}
	return driver.RowsAffected(1), nil
}

func TestBatchInsertAlphaValuesChunks200(t *testing.T) {
	values := make(map[string]float64, 450)
	for i := 0; i < 450; i++ {
		values[string(rune('A'+i/26))+string(rune('a'+i%26))+string(rune('0'+i%10))] = float64(i)
	}
	// Ensure exact 450 unique keys
	values = make(map[string]float64, 450)
	for i := 0; i < 450; i++ {
		values[strings.ReplaceAll(strings.ToUpper(string(rune('a'+i/100))+string(rune('a'+(i/10)%10))+string(rune('a'+i%10))), " ", "")] = float64(i)
	}
	if len(values) != 450 {
		t.Fatalf("expected 450 unique keys, got %d", len(values))
	}

	exec := &mockExec{}
	err := batchInsertAlphaValues(context.Background(), exec, "quant_alpha158_value", "AAPL", "US", "2026-06-01", values)
	if err != nil {
		t.Fatal(err)
	}
	if len(exec.calls) != 3 {
		t.Fatalf("expected 3 multi-row INSERT batches (200+200+50), got %d", len(exec.calls))
	}
	if len(exec.calls[0].args) != 200*5 || len(exec.calls[1].args) != 200*5 || len(exec.calls[2].args) != 50*5 {
		t.Fatalf("unexpected arg counts: %d %d %d", len(exec.calls[0].args), len(exec.calls[1].args), len(exec.calls[2].args))
	}
}

// minimal sql/driver connector for testing persistQCWithDB with real *sql.DB queries & execs
type qcMemConnector struct {
	failExec bool
	queries  []string
	execs    []string
}

func (c *qcMemConnector) Connect(context.Context) (driver.Conn, error) { return &qcMemConn{c: c}, nil }
func (c *qcMemConnector) Driver() driver.Driver                        { return nil }

type qcMemConn struct{ c *qcMemConnector }

func (q *qcMemConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (q *qcMemConn) Close() error                        { return nil }
func (q *qcMemConn) Begin() (driver.Tx, error)           { return nil, nil }
func (q *qcMemConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	q.c.queries = append(q.c.queries, query)
	return &emptyDriverRows{}, nil
}
func (q *qcMemConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	q.c.execs = append(q.c.execs, query)
	if q.c.failExec {
		return nil, errors.New("db write failed")
	}
	return driver.RowsAffected(1), nil
}

type emptyDriverRows struct{}

func (e *emptyDriverRows) Columns() []string         { return []string{"qc_id"} }
func (e *emptyDriverRows) Close() error              { return nil }
func (e *emptyDriverRows) Next([]driver.Value) error { return io.EOF }

func TestPersistQCHistoryByAsOfAndPropagatesDBErrors(t *testing.T) {
	conn := &qcMemConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	ic := 0.12
	items := make([]factorqc.Item, 65)
	for i := range items {
		items[i] = factorqc.Item{
			FactorKey: fmt.Sprintf("f%02d", i), FactorLabel: "因子", Family: "momentum",
			HorizonRow: factorqc.HorizonRow{Horizon: 5, ICMean: &ic, SampleDates: 30, SymbolCount: 20, OK: true},
		}
	}
	rep := factorqc.Report{
		Engine: factorqc.EngineVersion,
		Market: "US",
		AsOf:   "2026-06-01",
		Items:  items,
	}
	saved, err := persistQCWithDB(context.Background(), db, rep)
	if err != nil || saved != 65 {
		t.Fatalf("saved=%d err=%v", saved, err)
	}
	if len(conn.queries) != 0 {
		t.Fatalf("batch upsert must avoid N+1 SELECTs, got %d queries", len(conn.queries))
	}
	if len(conn.execs) != 4 {
		t.Fatalf("expected 4 batched INSERT statements (2 quant_factor_qc + 2 quant_factor_qc_history), got %d", len(conn.execs))
	}
	if !strings.Contains(conn.execs[0], "ON DUPLICATE KEY UPDATE") || !strings.Contains(conn.execs[0], "qc_status=VALUES(qc_status)") {
		t.Fatalf("unexpected quant_factor_qc upsert SQL: %s", conn.execs[0])
	}
	if !strings.Contains(conn.execs[1], "INSERT INTO quant_factor_qc_history") || !strings.Contains(conn.execs[1], "weight_mult=VALUES(weight_mult)") {
		t.Fatalf("unexpected quant_factor_qc_history upsert SQL: %s", conn.execs[1])
	}

	// Must propagate DB error instead of swallowing it
	conn.failExec = true
	if _, err := persistQCWithDB(context.Background(), db, rep); err == nil {
		t.Fatal("expected persistQCWithDB to return DB write error")
	}
}

func TestAttachCrossSectionSeparatesMarkets(t *testing.T) {
	rows := []quantfactor.CSRow{
		{Symbol: "AAPL", Market: "US", Return20: 10},
		{Symbol: "MSFT", Market: "US", Return20: 20},
		{Symbol: "NVDA", Market: "US", Return20: 30},
		{Symbol: "0700.HK", Market: "HK", Return20: -5},
		{Symbol: "9988.HK", Market: "HK", Return20: 0},
		{Symbol: "3690.HK", Market: "HK", Return20: 5},
	}
	byMkt := map[string][]int{}
	for i, r := range rows {
		byMkt[r.Market] = append(byMkt[r.Market], i)
	}
	for _, idxs := range byMkt {
		sub := make([]quantfactor.CSRow, len(idxs))
		for k, idx := range idxs {
			sub[k] = rows[idx]
		}
		quantfactor.AttachCrossSection(sub)
		for k, idx := range idxs {
			rows[idx] = sub[k]
		}
	}
	// NVDA is top in US, 3690.HK is top in HK -> both must get top percentile (1.0), not compared across markets
	if rows[2].AlphaCs["csMom20"] != 1 || rows[5].AlphaCs["csMom20"] != 1 {
		t.Fatalf("unexpected per-market cross-section ranks: NVDA=%v 3690=%v", rows[2].AlphaCs, rows[5].AlphaCs)
	}
}

func TestLoadActiveModelWeightsFallbackForQC(t *testing.T) {
	hkWeights := quantfactor.LoadActiveModelWeights(context.Background(), nil, "HK")
	if len(hkWeights) != 8 {
		t.Fatalf("expected 8 HK fallback weights, got %d", len(hkWeights))
	}
	sum := 0.0
	for _, w := range hkWeights {
		sum += w
	}
	if sum < 0.9999 || sum > 1.0001 {
		t.Fatalf("expected normalized weights sum=1.0, got %v", sum)
	}
}

func TestToFactorBarsPassesTurnover(t *testing.T) {
	got := toFactorBars([]klineread.ValueBar{
		{Date: "2026-12-20", Open: 10, High: 12, Low: 9, Close: 11, Volume: 500, Turnover: 5600},
	})
	if len(got) != 1 || got[0].Turnover != 5600 {
		t.Fatalf("expected Turnover=5600 passed through toFactorBars, got %+v", got)
	}
}

func TestAlphaLibraryPersistSkippedByDefaultAndEnabledByEnv(t *testing.T) {
	// Default: ENABLE_ALPHA_LIBRARY_PERSIST unset -> skips quant_alpha101_value / quant_alpha158_value
	t.Setenv("ENABLE_ALPHA_LIBRARY_PERSIST", "")
	execDefault := &mockExec{}
	if err := replaceAlphaForSignalExec(context.Background(), execDefault, "AAPL", "US", "2026-12-20", map[string]float64{"a1": 1}, map[string]float64{"k1": 2}); err != nil {
		t.Fatal(err)
	}
	if len(execDefault.calls) != 0 {
		t.Fatalf("expected 0 alpha DB writes by default, got %d", len(execDefault.calls))
	}

	connDefault := &storeFakeConnector{}
	dbDefault := sql.OpenDB(connDefault)
	defer dbDefault.Close()
	svcDefault := &Service{db: dbDefault}
	snaps := []factorSnap{{
		symbol: "AAPL", market: "US", asOf: "2026-12-20",
		score:   quantfactor.Score{Total: 75, RiskLevel: "low", TrendDirection: "up"},
		metrics: quantfactor.Metrics{Alpha101N: 1, Alpha158N: 1, Alpha101: map[string]float64{"a1": 1}, Alpha158: map[string]float64{"k1": 2}},
	}}
	if err := svcDefault.persistFactorSnaps(context.Background(), snaps, nil); err != nil {
		t.Fatal(err)
	}
	for _, ex := range connDefault.execs {
		if strings.Contains(ex.query, "quant_alpha101_value") || strings.Contains(ex.query, "quant_alpha158_value") {
			t.Fatalf("alpha tables must be skipped by default, saw: %s", ex.query)
		}
	}

	// Enabled via ENABLE_ALPHA_LIBRARY_PERSIST=1 -> writes both alpha tables
	t.Setenv("ENABLE_ALPHA_LIBRARY_PERSIST", "1")
	execEnabled := &mockExec{}
	if err := replaceAlphaForSignalExec(context.Background(), execEnabled, "AAPL", "US", "2026-12-20", map[string]float64{"a1": 1}, map[string]float64{"k1": 2}); err != nil {
		t.Fatal(err)
	}
	if len(execEnabled.calls) != 4 {
		t.Fatalf("expected 4 alpha SQL calls (2 deletes + 2 inserts) when ENABLE_ALPHA_LIBRARY_PERSIST=1, got %d", len(execEnabled.calls))
	}
}
