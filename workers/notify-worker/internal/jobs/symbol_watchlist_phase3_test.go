package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
)

type symbolPhase3Rows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *symbolPhase3Rows) Columns() []string { return r.cols }
func (r *symbolPhase3Rows) Close() error      { return nil }
func (r *symbolPhase3Rows) Next(dst []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dst, r.data[r.idx])
	r.idx++
	return nil
}

type symbolPhase3Connector struct {
	eventErr error
	events   [][]driver.Value
	mlErr    error
	mlRows   [][]driver.Value
	queries  []string
}

func (c *symbolPhase3Connector) Connect(context.Context) (driver.Conn, error) {
	return &symbolPhase3Conn{c}, nil
}
func (*symbolPhase3Connector) Driver() driver.Driver { return nil }

type symbolPhase3Conn struct{ c *symbolPhase3Connector }

func (*symbolPhase3Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*symbolPhase3Conn) Close() error                        { return nil }
func (*symbolPhase3Conn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *symbolPhase3Conn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.c.queries = append(c.c.queries, q)
	if strings.Contains(q, "FROM sentiment_entity_impact") {
		if c.c.eventErr != nil {
			return nil, c.c.eventErr
		}
		return &symbolPhase3Rows{cols: []string{"symbol", "event_type", "sentiment", "high_risk", "summary", "event_time"}, data: c.c.events}, nil
	}
	if strings.Contains(q, "FROM algo_ml_prediction") {
		if c.c.mlErr != nil {
			return nil, c.c.mlErr
		}
		return &symbolPhase3Rows{cols: []string{"horizon", "trade_date", "ensemble_score", "calibrated_prob", "pred_excess_pct"}, data: c.c.mlRows}, nil
	}
	return &symbolPhase3Rows{}, nil
}

func TestSymbolHighRiskEventVeto(t *testing.T) {
	row := map[string]interface{}{"recommendation": "买入", "stance": "偏多", "operationAdvice": "买入", "riskWarning": "原风险", "tags": []string{"技术面"}}
	(&Service{}).applyHighRiskEventVeto(row, []map[string]interface{}{{"highRisk": true, "sentiment": -0.4, "summary": "业绩突发预警"}})
	if row["recommendation"] != "观望" || row["stance"] != "偏空" || row["operationAdvice"] != "暂缓买入，规避突发高危事件" || row["sentimentBlocked"] != true {
		t.Fatalf("high-risk veto did not override buy: %#v", row)
	}
	if !containsString(row["tags"].([]string), "高危事件否决") || !strings.Contains(stringFrom(row["riskWarning"]), "近24h触发") {
		t.Fatalf("veto metadata missing: %#v", row)
	}

	row = map[string]interface{}{"recommendation": "买入", "stance": "偏多", "tags": []string{}}
	(&Service{}).applyHighRiskEventVeto(row, []map[string]interface{}{})
	if row["recommendation"] != "买入" || boolFrom(row["sentimentBlocked"], false) {
		t.Fatalf("revoked high-risk events must not block: %#v", row)
	}
}

func TestSymbolABSAAndMLLoadersAndMissingTables(t *testing.T) {
	conn := &symbolPhase3Connector{
		events: [][]driver.Value{{"0700", "earnings_warning", -0.8, int64(1), "profit warning", "2026-12-17 00:00:00"}},
		mlRows: [][]driver.Value{{int64(5), "2026-12-17", 82.0, 0.73, 2.4}, {int64(10), "2026-12-16", 76.0, 0.68, 3.1}},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	svc := &Service{db: db}
	events := svc.loadSymbolABSAEvents(context.Background(), "HK", "0700.HK", 72)
	if len(events) != 1 || events[0]["highRisk"] != true || !strings.Contains(conn.queries[0], "COALESCE(revoked,0)=0") {
		t.Fatalf("unexpected event results/query: %#v %q", events, conn.queries)
	}
	ml := svc.loadSymbolMLPrediction(context.Background(), "HK", "0700.HK")
	if ml["5D"] == nil || ml["10D"] == nil || floatFrom(ml["5D"].(map[string]interface{})["calibratedProb"]) != .73 {
		t.Fatalf("ML signals not loaded: %#v", ml)
	}

	conn.eventErr = errors.New("Error 1146: table doesn't exist")
	conn.mlErr = errors.New("Error 1054: unknown column calibrated_prob")
	if got := svc.loadSymbolABSAEvents(context.Background(), "US", "AAPL", 72); len(got) != 0 {
		t.Fatalf("missing ABSA table should degrade to empty: %#v", got)
	}
	if got := svc.loadSymbolMLPrediction(context.Background(), "US", "AAPL"); len(got) != 0 {
		t.Fatalf("legacy ML schema should degrade to empty: %#v", got)
	}
}

func TestWatchlistHighRiskRiskMarkerReturned(t *testing.T) {
	row := map[string]interface{}{"recommendation": "关注", "stance": "中性", "riskWarning": "无", "tags": []string{}}
	(&Service{}).applyHighRiskEventVeto(row, []map[string]interface{}{{"highRisk": true, "sentiment": -1.0, "summary": "监管调查"}})
	if row["recommendation"] != "观望" || !boolFrom(row["sentimentBlocked"], false) || !containsString(row["tags"].([]string), "高危事件否决") {
		t.Fatalf("watchlist risk marker missing: %#v", row)
	}
}

func TestWatchP4CorrelationAndPortfolioAlignByCommonTradeDate(t *testing.T) {
	// Stock A (US) and Stock B (HK) have different market holidays, but identical returns
	// on their 4 common trade dates and opposite noise on non-overlapping dates.
	a := map[string]float64{
		"2026-12-01": 0.01,
		"2026-12-02": -0.02,
		"2026-12-03": 0.05,  // US-only day (HK holiday)
		"2026-12-04": 0.03,
		"2026-12-07": -0.01,
	}
	b := map[string]float64{
		"2026-12-01": 0.01,
		"2026-12-02": -0.02,
		"2026-12-04": 0.03,
		"2026-12-05": -0.08, // HK-only day (US holiday)
		"2026-12-07": -0.01,
	}
	rho, overlap := watchP4CorrelationByDate(a, b)
	if overlap != 4 || math.Abs(rho-1.0) > 1e-9 {
		t.Fatalf("expected exact intersection correlation 1.0 over 4 common days, got rho=%v overlap=%d", rho, overlap)
	}

	// Disjoint dates must yield 0 correlation instead of pairing mismatched days by tail index.
	disjoint := map[string]float64{
		"2026-11-01": 0.01,
		"2026-11-02": -0.02,
		"2026-11-03": 0.03,
		"2026-11-04": -0.01,
	}
	if rhoDisjoint, ov := watchP4CorrelationByDate(a, disjoint); ov != 0 || rhoDisjoint != 0 {
		t.Fatalf("disjoint dates must produce zero overlap/correlation, got rho=%v ov=%d", rhoDisjoint, ov)
	}

	items := []watchP4Item{
		{market: "US", symbol: "AAPL", key: "US:AAPL"},
		{market: "HK", symbol: "0700.HK", key: "HK:0700.HK"},
	}
	port := watchP4AlignedPortfolioReturns(items, map[string]map[string]float64{
		"US:AAPL":    a,
		"HK:0700.HK": b,
	})
	if len(port) != 4 {
		t.Fatalf("expected 4 aligned portfolio return days, got %d (%v)", len(port), port)
	}
	want := []float64{0.01, -0.02, 0.03, -0.01}
	for i := range want {
		if math.Abs(port[i]-want[i]) > 1e-9 {
			t.Fatalf("aligned portfolio return[%d] = %v, want %v", i, port[i], want[i])
		}
	}
}

func TestWatchP4PortfolioRiskEarningsClusterQueriesOnlyUSMarket(t *testing.T) {
	var seenQuery string
	var seenArgs []driver.NamedValue
	conn := &p12Connector{
		query: func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
			if strings.Contains(q, "research_earnings_calendar") {
				seenQuery = q
				seenArgs = append([]driver.NamedValue(nil), args...)
				return &symbolPhase3Rows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(2)}}}, nil, true
			}
			return nil, nil, false
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	svc := &Service{db: db}
	// First target is HK (old bug used targets[0].Market and skipped US or queried HK in US calendar).
	risk := svc.watchP4PortfolioRisk(context.Background(), []watchlistTarget{
		{Market: "HK", Symbol: "00700.HK"},
		{Market: "US", Symbol: "AAPL"},
		{Market: "CN", Symbol: "600519.SH"},
		{Market: "US", Symbol: "NVDA"},
	})
	if intFrom(risk["earningsCluster7d"]) != 2 {
		t.Fatalf("expected earningsCluster7d=2 for US subset, got %+v", risk)
	}
	if seenQuery == "" || len(seenArgs) != 2 {
		t.Fatalf("expected earnings query with only 2 US symbols, got query=%q args=%+v", seenQuery, seenArgs)
	}
	for _, a := range seenArgs {
		if a.Value != "AAPL" && a.Value != "NVDA" {
			t.Fatalf("non-US symbol leaked into US earnings query: %+v", seenArgs)
		}
	}
}
