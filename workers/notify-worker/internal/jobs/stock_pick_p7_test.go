package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/influx"
)

type stockPickP7Connector struct {
	runContextJSON string
	itemMetrics    []map[string]interface{}
}

func (c *stockPickP7Connector) Connect(context.Context) (driver.Conn, error) {
	return &stockPickP7Conn{c: c}, nil
}
func (c *stockPickP7Connector) Driver() driver.Driver { return nil }

type stockPickP7Conn struct {
	c *stockPickP7Connector
}

func (c *stockPickP7Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *stockPickP7Conn) Close() error                        { return nil }
func (c *stockPickP7Conn) Begin() (driver.Tx, error)           { return &stockPickP7Tx{}, nil }

type stockPickP7Tx struct{}

func (stockPickP7Tx) Commit() error   { return nil }
func (stockPickP7Tx) Rollback() error { return nil }

type stockPickP7Rows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stockPickP7Rows) Columns() []string { return r.cols }
func (r *stockPickP7Rows) Close() error      { return nil }
func (r *stockPickP7Rows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func p7Symbols() []string {
	return []string{"AAA", "BBB", "CCC", "DDD", "EEE", "FFF", "GGG", "HHH"}
}

func (c *stockPickP7Conn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	syms := p7Symbols()
	switch {
	case strings.Contains(q, "FROM market_heat_snapshot_meta"):
		return &stockPickP7Rows{
			cols: []string{"trade_date", "snap", "is_final", "heat_score", "summary_json"},
			rows: [][]driver.Value{{"2026-12-05", "2026-12-05 16:00:00", int64(1), 62.0, `{"indices":[{"name":"S&P 500","symbol":"^GSPC","last":5100,"changePct":-1.2}],"sessionProgressPct":100}`}},
		}, nil
	case strings.Contains(q, "FROM sentiment_analysis"):
		return &stockPickP7Rows{
			cols: []string{"summary", "us_score", "hk_score", "a_score", "us_direction", "hk_direction", "a_direction", "us_reason", "hk_reason", "a_reason", "create_time", "model_name"},
			rows: [][]driver.Value{{"承压回调", -1.0, 0.0, 0.0, "bear", "neutral", "neutral", "估值收缩", "一般", "观望", time.Now().UTC(), "mock"}},
		}, nil
	case strings.Contains(q, "SELECT pick_id FROM market_stock_pick"):
		return &stockPickP7Rows{cols: []string{"pick_id"}}, nil
	case strings.Contains(q, "FROM market_heat_snapshot"):
		inds := []string{"Tech", "Tech", "Finance", "Healthcare", "Energy", "Consumer", "Industrials", "Utilities"}
		var rows [][]driver.Value
		for i, sym := range syms {
			rows = append(rows, []driver.Value{
				sym, sym + " Inc", inds[i], 120.0 + float64(i)*3, 121.0 + float64(i)*3,
				1_800_000.0, -0.5 + float64(i)*0.2, 8e10 * float64(i+1), 55.0,
			})
		}
		return &stockPickP7Rows{
			cols: []string{"symbol", "name", "industry", "last", "prev_close", "volume", "change_pct", "market_cap", "heat_score"},
			rows: rows,
		}, nil
	case strings.Contains(q, "FROM algo_pick_model_version"):
		return &stockPickP7Rows{
			cols: []string{"model_id", "version", "scoring_rule", "scoring_mode", "weights_json", "factor_stats_json"},
		}, nil
	case strings.Contains(q, "FROM market_stock_pick_item"):
		return &stockPickP7Rows{cols: []string{"symbol", "name"}}, nil
	default:
		return &stockPickP7Rows{cols: []string{"c"}}, nil
	}
}

func (c *stockPickP7Conn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "INSERT INTO market_stock_pick ") {
		for _, a := range args {
			if s, ok := a.Value.(string); ok && strings.Contains(s, `"regime"`) {
				c.c.runContextJSON = s
			}
		}
		return clusterInsertResult{id: 99, rows: 1}, nil
	}
	if strings.Contains(q, "INSERT INTO market_stock_pick_item") {
		if len(args) >= 21 {
			if fj, ok := args[20].Value.(string); ok && fj != "" {
				var m map[string]interface{}
				if json.Unmarshal([]byte(fj), &m) == nil {
					c.c.itemMetrics = append(c.c.itemMetrics, m)
				}
			}
		}
	}
	return clusterInsertResult{id: 1, rows: 1}, nil
}

func buildP7BearMemKlines() *klineread.MemStore {
	mem := klineread.NewMemStore()
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	// Index ^GSPC: sustained downtrend so RegimeDetect returns bear
	idxPrice := 6000.0
	for d := 0; d < 80; d++ {
		dt := base.AddDate(0, 0, d).Format("2006-01-02")
		delta := -0.004
		if d < 20 {
			delta = 0.001
		}
		if d%3 == 0 && d >= 20 {
			delta = -0.011
		}
		next := idxPrice * (1.0 + delta)
		mem.UpsertDaily(klineread.DailyRow{
			Symbol: "^GSPC", Market: "US", TradeDate: dt,
			Open: idxPrice, High: idxPrice * 1.005, Low: next * 0.995, Close: next, Volume: 5_000_000,
		})
		idxPrice = next
	}

	// Candidate stocks with varied returns & volatility
	for sIdx, sym := range p7Symbols() {
		price := 100.0 + float64(sIdx)*10
		for d := 0; d < 80; d++ {
			dt := base.AddDate(0, 0, d).Format("2006-01-02")
			wave := math.Sin(float64(d+sIdx*5)*0.4) * (0.005 + float64(sIdx%3)*0.006)
			next := price * (1.0 + 0.0015 + wave)
			hi := math.Max(price, next) * 1.01
			lo := math.Min(price, next) * 0.99
			mem.UpsertDaily(klineread.DailyRow{
				Symbol: sym, Market: "US", TradeDate: dt,
				Open: price, High: hi, Low: lo, Close: next, Volume: 1_200_000,
			})
			price = next
		}
	}
	return mem
}

func TestRunStockPickP7BearRegimeScalesExposureAndPortfolioMetrics(t *testing.T) {
	pickModelMu.Lock()
	pickModelCache = map[string]pickModelEntry{}
	pickModelMu.Unlock()

	conn := &stockPickP7Connector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	svc := &Service{
		db:     db,
		cfg:    mwcfg.Config{},
		influx: influx.NewReaderWithStore(buildP7BearMemKlines()),
	}

	res, err := svc.RunStockPick(context.Background(), map[string]interface{}{
		"market":    "US",
		"session":   "close",
		"tradeDate": "2026-12-05",
		"useAi":     false,
	})
	if err != nil {
		t.Fatalf("RunStockPick failed: %v", err)
	}
	if intFrom(res["picked"]) == 0 || len(conn.itemMetrics) == 0 {
		t.Fatalf("expected non-empty picked items, res=%+v", res)
	}

	var ctxPayload struct {
		Run map[string]interface{} `json:"run"`
	}
	if err := json.Unmarshal([]byte(conn.runContextJSON), &ctxPayload); err != nil {
		t.Fatalf("unmarshal runContextJSON: %v", err)
	}
	if ctxPayload.Run["regime"] != string(factor.RegimeBear) {
		t.Fatalf("expected regime=bear, got %+v", ctxPayload.Run["regime"])
	}
	if exp := floatFrom(ctxPayload.Run["exposureScale"]); exp > 0.45+1e-6 {
		t.Fatalf("expected bear regime exposureScale <= 0.45, got %.4f", exp)
	}
	if _, ok := ctxPayload.Run["portfolio"].(map[string]interface{}); !ok {
		t.Fatalf("expected portfolio summary in runContextJSON, got %+v", ctxPayload.Run)
	}

	totalWeight := 0.0
	for _, m := range conn.itemMetrics {
		tw := floatFrom(m["targetWeight"])
		if tw < 0 {
			t.Fatalf("expected non-negative targetWeight in item metrics, got %+v", m)
		}
		if m["regime"] != string(factor.RegimeBear) {
			t.Fatalf("expected item regime=bear, got %+v", m["regime"])
		}
		totalWeight += tw
	}
	if totalWeight > 0.45+0.02 {
		t.Fatalf("expected total portfolio targetWeight <= 0.45 in bear regime, got %.4f", totalWeight)
	}
}

func TestSelectPortfolioPicksP7CorrDedupAndRiskParity(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	mkSeries := func(rets []float64) []factor.Bar {
		bars := make([]factor.Bar, 0, len(rets)+1)
		p := 100.0
		bars = append(bars, factor.Bar{Date: base.Format("2006-01-02"), Open: p, High: p, Low: p, Close: p, Volume: 1e6})
		for i, r := range rets {
			p = p * (1 + r)
			dt := base.AddDate(0, 0, i+1).Format("2006-01-02")
			bars = append(bars, factor.Bar{Date: dt, Open: p, High: p * 1.01, Low: p * 0.99, Close: p, Volume: 1e6})
		}
		return bars
	}

	rCommon := make([]float64, 40)
	rUncorr := make([]float64, 40)
	rLowVol := make([]float64, 40)
	for i := 0; i < 40; i++ {
		if i%2 == 0 {
			rCommon[i] = 0.03
			rUncorr[i] = -0.025
		} else {
			rCommon[i] = -0.025
			rUncorr[i] = 0.02
		}
		rLowVol[i] = math.Sin(float64(i)*1.3) * 0.004
	}

	klineMap := map[string][]factor.Bar{
		"TOP1": mkSeries(rCommon),
		"DUP2": mkSeries(rCommon), // corr == 1.0 with TOP1
		"DIV3": mkSeries(rUncorr),
		"LOW4": mkSeries(rLowVol),
	}

	scored := []map[string]interface{}{
		{"symbol": "TOP1", "market": "US", "industry": "Tech", "pickScore": 85.0, "signal": "BUY", "metrics": map[string]interface{}{}},
		{"symbol": "DUP2", "market": "US", "industry": "Finance", "pickScore": 82.0, "signal": "BUY", "metrics": map[string]interface{}{}},
		{"symbol": "DIV3", "market": "US", "industry": "Healthcare", "pickScore": 78.0, "signal": "BUY", "metrics": map[string]interface{}{}},
		{"symbol": "LOW4", "market": "US", "industry": "Energy", "pickScore": 76.0, "signal": "BUY", "metrics": map[string]interface{}{}},
	}

	picked, pRes := selectPortfolioPicks(scored, klineMap, "2026-12-05", 3, 0.80, factor.RegimeState{Regime: factor.RegimeHighVolChop, Label: "高波震荡"})
	if len(picked) != 3 {
		t.Fatalf("expected 3 picked items, got %d", len(picked))
	}
	for _, row := range picked {
		if stringFrom(row["symbol"]) == "DUP2" {
			t.Fatalf("expected DUP2 excluded by uncorrelated DIV3/LOW4 under MaxPicks=3, got picked=%+v (pRes=%+v)", picked, pRes)
		}
	}

	var wTop1, wLow4 float64
	for _, row := range picked {
		m := row["metrics"].(map[string]interface{})
		switch stringFrom(row["symbol"]) {
		case "TOP1":
			wTop1 = floatFrom(m["targetWeight"])
		case "LOW4":
			wLow4 = floatFrom(m["targetWeight"])
		}
	}
	if math.Abs(wLow4-0.20) > 0.0001 || math.Abs(wTop1-0.20) > 0.0001 {
		t.Fatalf("expected both weights at the 20%% gross-scaled single-name cap, got LOW4=%.4f TOP1=%.4f", wLow4, wTop1)
	}

	// Verify deferred backfill when MaxPicks=4 records correlation penalty on DUP2
	picked4, pRes4 := selectPortfolioPicks(scored, klineMap, "2026-12-05", 4, 0.80, factor.RegimeState{Regime: factor.RegimeHighVolChop, Label: "高波震荡"})
	if len(picked4) != 4 {
		t.Fatalf("expected 4 picked items, got %d", len(picked4))
	}
	if pRes4.CorrPenalizedCnt < 1 {
		t.Fatalf("expected CorrPenalizedCnt >= 1 when DUP2 is backfilled, got %+v", pRes4)
	}
	last := picked4[3]
	if stringFrom(last["symbol"]) != "DUP2" {
		t.Fatalf("expected DUP2 deferred to rank 4, got %v at rank 4", last["symbol"])
	}
	mLast := last["metrics"].(map[string]interface{})
	if mLast["corrPenalized"] != true || floatFrom(mLast["maxCorr"]) <= 0.75 {
		t.Fatalf("expected DUP2 corrPenalized=true & maxCorr>0.75, got %+v", mLast)
	}
}
