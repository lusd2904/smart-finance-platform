package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func TestLrnStatsZeroVarianceReturnsZeroIR(t *testing.T) {
	st := lrnStats([]float64{0.001, 0.001, 0.001, 0.001}, []float64{0.5, 0.5, 0.5, 0.5}, []float64{0.1, 0.1, 0.1, 0.1})
	if st.IR != 0 {
		t.Fatalf("expected zero-variance IR=0, got %+v", st)
	}
}

func TestLrnEvalCachedUsesOriginalDayIndexOnSparseSubset(t *testing.T) {
	d := &lrnData{sent: map[string]map[string]float64{}}
	days := make([]lrnDayPrecomp, 0, 12)
	for i := 0; i < 12; i++ {
		rows := make([]lrnRowPrecomp, 0, 32)
		for s := 0; s < 32; s++ {
			rows = append(rows, lrnRowPrecomp{
				Sym:  strings.Repeat("A", 1) + string(rune('A'+s/26)) + string(rune('A'+s%26)),
				Ret5: 0.01,
				Comp: factor.FamilyScore{Trend: float64(100 - s)},
			})
		}
		days = append(days, lrnDayPrecomp{Idx: i, Date: shiftDate("2026-01-01", i), Rows: rows})
	}
	cache := &lrnCache{days: days}
	// Only enable day Idx=0 and Idx=5 (gap = 5 = lrnHoldDays), identical rankings => turnover = 0 on second day.
	allowed := map[string]bool{days[0].Date: true, days[5].Date: true}
	cand := &lrnCand{Name: "t", Weights: copyWeights(lrnPresets["balanced"]), Rule: "legacy"}
	lrnEvalCached(d, cache, "US", cand, allowed)
	if cand.All.Days != 2 {
		t.Fatalf("days=%d want 2", cand.All.Days)
	}
}

type lrnFakeDriver struct {
	lockErr      error
	prevParams   []byte
	prevBM       []byte
	affectedZero bool
	txRolledBack int
}

func (d *lrnFakeDriver) Connect(context.Context) (driver.Conn, error) {
	return &lrnFakeConn{d: d}, nil
}
func (d *lrnFakeDriver) Driver() driver.Driver { return nil }

type lrnFakeConn struct{ d *lrnFakeDriver }

func (c *lrnFakeConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *lrnFakeConn) Close() error                        { return nil }
func (c *lrnFakeConn) Begin() (driver.Tx, error)           { return c.BeginTx(context.Background(), driver.TxOptions{}) }
func (c *lrnFakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &lrnFakeTx{d: c.d}, nil
}
func (c *lrnFakeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "GET_LOCK") {
		if c.d.lockErr != nil {
			return nil, c.d.lockErr
		}
		return &lrnRows{cols: []string{"g"}, rows: [][]driver.Value{{int64(1)}}}, nil
	}
	if strings.Contains(query, "FROM algo_model_versions a") {
		actJSON := `{"weights":{"trend":0.26,"priceAction":0.12,"momentum":0.16,"breakout":0.14,"volumeFlow":0.11,"reversion":0.07,"volatility":0.09,"liquidity":0.05},"scoringRule":"legacy"}`
		return &lrnRows{
			cols: []string{"id", "prev_id", "params", "activated_at", "params", "bt_metrics"},
			rows: [][]driver.Value{{int64(2), int64(1), []byte(actJSON), time.Now().Add(-30 * 24 * time.Hour), c.d.prevParams, c.d.prevBM}},
		}, nil
	}
	return &lrnRows{cols: []string{"c"}}, nil
}
func (c *lrnFakeConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	if c.d.affectedZero {
		return driver.RowsAffected(0), nil
	}
	return driver.RowsAffected(1), nil
}

type lrnFakeTx struct{ d *lrnFakeDriver }

func (t *lrnFakeTx) Commit() error { return nil }
func (t *lrnFakeTx) Rollback() error {
	t.d.txRolledBack++
	return nil
}

type lrnRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *lrnRows) Columns() []string { return r.cols }
func (r *lrnRows) Close() error      { return nil }
func (r *lrnRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestRunLearnerReturnsErrorWhenAllMarketsFailAndMonitorSkipsInvalidPrevBM(t *testing.T) {
	dLockErr := &lrnFakeDriver{lockErr: context.DeadlineExceeded}
	dbErr := sql.OpenDB(dLockErr)
	defer dbErr.Close()
	svcErr := &Service{db: dbErr}
	if _, err := svcErr.RunLearner(context.Background(), map[string]interface{}{"market": "US"}); err == nil {
		t.Fatal("expected RunLearner to return error when lock fails")
	}

	dBadBM := &lrnFakeDriver{
		prevParams: []byte(`{"weights":{"trend":0.26,"priceAction":0.12,"momentum":0.16,"breakout":0.14,"volumeFlow":0.11,"reversion":0.07,"volatility":0.09,"liquidity":0.05},"scoringRule":"legacy"}`),
		prevBM:     []byte(`{"all":{"days":0}}`),
	}
	dbBad := sql.OpenDB(dBadBM)
	defer dbBad.Close()
	res, err := (&Service{db: dbBad}).learnerMonitor(context.Background(), "US", false)
	if err != nil {
		t.Fatal(err)
	}
	if res["decision"] != "ok" || res["reason"] != "invalid previous bt_metrics" {
		t.Fatalf("expected invalid previous bt_metrics skip, got %+v", res)
	}
}

func TestRRFetchIRRejectsNonHTTPS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Fatal("http:// IR fallback must never be called")
	}))
	defer srv.Close()

	params := map[string]interface{}{
		"ir_fallback_urls": map[string]interface{}{"AAPL": srv.URL},
	}
	if _, _, err := rrFetchPressRelease(context.Background(), nil, "AAPL", "manual-test", params, 1000); err == nil {
		t.Fatal("expected error for manual-test / non-HTTPS IR url")
	}
}
