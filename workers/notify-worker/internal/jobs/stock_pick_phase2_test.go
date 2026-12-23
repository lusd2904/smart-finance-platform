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

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

type phase2EventConnector struct {
	oldSchema bool
	queries   []string
	args      [][]driver.NamedValue
}

func (c *phase2EventConnector) Connect(context.Context) (driver.Conn, error) {
	return &phase2EventConn{c}, nil
}
func (c *phase2EventConnector) Driver() driver.Driver { return nil }

type phase2EventConn struct{ c *phase2EventConnector }

func (c *phase2EventConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *phase2EventConn) Close() error                        { return nil }
func (c *phase2EventConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *phase2EventConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.c.queries = append(c.c.queries, q)
	c.c.args = append(c.c.args, args)
	if c.c.oldSchema && strings.Contains(q, "revoked") {
		return nil, errors.New("Unknown column 'revoked' in 'where clause'")
	}
	return &phase2EventRows{rows: [][]driver.Value{{"00700.HK", "earnings_warning", "profit warning"}}}, nil
}

type phase2EventRows struct {
	rows [][]driver.Value
	idx  int
}

func (*phase2EventRows) Columns() []string { return []string{"symbol", "event_type", "summary"} }
func (*phase2EventRows) Close() error      { return nil }
func (r *phase2EventRows) Next(dst []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dst, r.rows[r.idx])
	r.idx++
	return nil
}

func TestLoadHighRiskEventBlocksFiltersRevokedAndNormalizesHK(t *testing.T) {
	oldToday := pickMarketToday
	pickMarketToday = func(string) string { return "2026-12-17" }
	defer func() { pickMarketToday = oldToday }()
	for _, tc := range []struct {
		name        string
		old         bool
		wantQueries int
	}{{"current_schema", false, 1}, {"legacy_schema", true, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			c := &phase2EventConnector{oldSchema: tc.old}
			db := sql.OpenDB(c)
			defer db.Close()
			got := (&Service{db: db}).loadHighRiskEventBlocks(context.Background(), "HK", []string{"0700.HK"}, "2026-12-16")
			if len(got) != 1 || got[pickSymbolKey("HK", "0700.HK")].EventType != "earnings_warning" {
				t.Fatalf("unexpected normalized block map: %#v", got)
			}
			if len(c.queries) != tc.wantQueries {
				t.Fatalf("queries=%d want %d", len(c.queries), tc.wantQueries)
			}
			if !strings.Contains(c.queries[0], "market = ? AND high_risk = 1") || !strings.Contains(c.queries[0], "COALESCE(revoked, 0) = 0") || !strings.Contains(c.queries[0], "event_time <= ? AND event_time >= ?") {
				t.Fatalf("missing market, revoked, or as-of filter: %s", c.queries[0])
			}
		})
	}
}

func TestBlendPickScoreWithMLV3AdaptsMarketAndRegimeAndFailsClosed(t *testing.T) {
	rule, ml5, ml10 := 60.0, 90.0, 40.0
	trend, trendW, ok := blendPickScoreWithMLV3("US", "low_vol_trend", rule, ml5, ml10, .12, .9, true, true, true)
	chop, chopW, ok2 := blendPickScoreWithMLV3("US", "high_vol_chop", rule, ml5, ml10, .12, .9, true, true, true)
	hk, _, _ := blendPickScoreWithMLV3("HK", "neutral", rule, ml5, ml10, .12, .9, true, true, true)
	if !ok || !ok2 || trend == chop || trendW <= chopW || hk == trend {
		t.Fatalf("expected adaptive blend differences: trend %.2f/%.3f chop %.2f/%.3f hk %.2f", trend, trendW, chop, chopW, hk)
	}
	got, w, used := blendPickScoreWithMLV3("US", "bear", rule, math.NaN(), ml10, .1, .8, true, true, true)
	if used || w != 0 || got != rule {
		t.Fatalf("invalid prediction must fail closed: score %.2f weight %.2f used %v", got, w, used)
	}
	got, w, used = blendPickScoreWithMLV3("US", "neutral", rule, ml5, ml10, .1, .8, true, true, false)
	if used || w != 0 || got != rule {
		t.Fatalf("closed gate must preserve rule score: score %.2f weight %.2f used %v", got, w, used)
	}
}

func TestSelectPortfolioPicksWithPriorRetainsAndReportsTurnover(t *testing.T) {
	rows := []map[string]interface{}{
		{"symbol": "HELD", "market": "US", "industry": "A", "pickScore": 50.0, "signal": "HOLD", "recommendation": "关注", "metrics": map[string]interface{}{}},
		{"symbol": "NEW", "market": "US", "industry": "B", "pickScore": 52.0, "signal": "HOLD", "recommendation": "关注", "metrics": map[string]interface{}{}},
		{"symbol": "BLOCKED", "market": "US", "industry": "C", "pickScore": 100.0, "signal": "HOLD", "recommendation": "回避", "sentimentBlocked": true, "metrics": map[string]interface{}{}},
	}
	got, res := selectPortfolioPicksWithPrior(rows, nil, "2026-12-16", 1, 1, factor.RegimeState{}, map[string]float64{"HELD": 1})
	if len(got) != 1 || stringFrom(got[0]["symbol"]) != "HELD" {
		t.Fatalf("buffer should retain incumbent and exclude blocked: %#v", got)
	}
	if res.RetainedCount != 1 || res.TurnoverRate != 0.375 {
		t.Fatalf("bad turnover stats: %+v", res)
	}
	m := got[0]["metrics"].(map[string]interface{})
	if m["retained"] != true || intFrom(m["retainedCount"]) != 1 || floatFrom(m["turnoverRate"]) != 0.375 {
		t.Fatalf("metrics missing portfolio stats: %#v", m)
	}
}

func TestRecallChannelTracking(t *testing.T) {
	top := []market.Candidate{{Symbol: "A"}}
	featured := []market.Candidate{{Symbol: "B"}}
	ml := []market.Candidate{{Symbol: "A"}}
	got := recallChannelsFor("A", top, featured, ml, nil, nil)
	if len(got) != 2 || got[0] != "heat" || got[1] != "ml" {
		t.Fatalf("unexpected channel marks %v", got)
	}
}

type phase2GenericRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *phase2GenericRows) Columns() []string { return r.cols }
func (r *phase2GenericRows) Close() error      { return nil }
func (r *phase2GenericRows) Next(dst []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dst, r.rows[r.idx])
	r.idx++
	return nil
}

type phase2RecallConnector struct {
	queries []string
	args    [][]driver.NamedValue
}

func (c *phase2RecallConnector) Connect(context.Context) (driver.Conn, error) {
	return &phase2RecallConn{c}, nil
}
func (c *phase2RecallConnector) Driver() driver.Driver { return nil }

type phase2RecallConn struct{ c *phase2RecallConnector }

func (c *phase2RecallConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *phase2RecallConn) Close() error                        { return nil }
func (c *phase2RecallConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *phase2RecallConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.c.queries = append(c.c.queries, q)
	c.c.args = append(c.c.args, args)
	switch {
	case strings.Contains(q, "FROM research_company_rating"):
		return &phase2GenericRows{cols: []string{"symbol", "name"}, rows: [][]driver.Value{{"FUND_A", "Quality Co"}}}, nil
	case strings.Contains(q, "FROM research_company_financials"):
		return &phase2GenericRows{cols: []string{"symbol", "name"}, rows: [][]driver.Value{{"FUND_B", "Growth Co"}}}, nil
	case strings.Contains(q, "FROM sentiment_entity_impact") && strings.Contains(q, "high_risk = 0"):
		return &phase2GenericRows{cols: []string{"symbol", "event_type", "summary"}, rows: [][]driver.Value{{"CAT_C", "buyback", "repurchase announced"}}}, nil
	case strings.Contains(q, "FROM sentiment_entity_impact"):
		return &phase2GenericRows{cols: []string{"symbol", "event_type", "summary"}}, nil
	default:
		return &phase2GenericRows{}, nil
	}
}

func TestRecallLoadersMergeFundamentalAndCatalystChannels(t *testing.T) {
	oldToday := pickMarketToday
	pickMarketToday = func(string) string { return "2026-12-17" }
	defer func() { pickMarketToday = oldToday }()
	c := &phase2RecallConnector{}
	db := sql.OpenDB(c)
	defer db.Close()
	svc := &Service{db: db}
	fund := svc.loadFundamentalRecallSymbols(context.Background(), "US", "2026-12-16", 20)
	cat := svc.loadABSACatalystRecallSymbols(context.Background(), "US", "2026-12-16", 20)
	top := []market.Candidate{{Symbol: "HOT"}}
	candidates := market.MergeCandidates(top, append(fund, cat...), 140)
	got := map[string]bool{}
	for _, v := range candidates {
		got[v.Symbol] = true
	}
	for _, sym := range []string{"FUND_A", "FUND_B", "CAT_C"} {
		if !got[sym] {
			t.Fatalf("missing recalled symbol %s in %#v", sym, candidates)
		}
	}
	channels := map[string]int{"heat": len(top), "fundamental": len(fund), "absaCatalyst": len(cat)}
	if channels["fundamental"] != 2 || channels["absaCatalyst"] != 1 {
		t.Fatalf("wrong recall counts: %#v", channels)
	}
	if marks := recallChannelsFor("CAT_C", top, nil, nil, fund, cat); len(marks) != 1 || marks[0] != "absaCatalyst" {
		t.Fatalf("wrong recall source mark: %v", marks)
	}
	for i, q := range c.queries {
		if !strings.Contains(q, "market = ?") {
			t.Fatalf("recall query lacks market guard: %s", q)
		}
		if i < len(c.args) && len(c.args[i]) == 0 {
			t.Fatalf("missing point-in-time args for %s", q)
		}
	}
}

type phase2PersistConnector struct {
	fallback bool
	queries  []string
	inserts  [][]driver.NamedValue
}

func (c *phase2PersistConnector) Connect(context.Context) (driver.Conn, error) {
	return &phase2PersistConn{c}, nil
}
func (c *phase2PersistConnector) Driver() driver.Driver { return nil }

type phase2PersistConn struct{ c *phase2PersistConnector }

func (c *phase2PersistConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *phase2PersistConn) Close() error                        { return nil }
func (c *phase2PersistConn) Begin() (driver.Tx, error)           { return &phase2PersistTx{}, nil }
func (c *phase2PersistConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.c.queries = append(c.c.queries, q)
	if strings.Contains(q, "INSERT INTO market_stock_pick_item") {
		c.c.inserts = append(c.c.inserts, append([]driver.NamedValue(nil), args...))
		if c.c.fallback && strings.Contains(q, "pre_debate_recommendation") {
			return nil, errors.New("Unknown column 'pre_debate_recommendation' in 'field list'")
		}
	}
	return clusterInsertResult{id: 1, rows: 1}, nil
}

type phase2PersistTx struct{}

func (phase2PersistTx) Commit() error   { return nil }
func (phase2PersistTx) Rollback() error { return nil }

func TestReplaceStockPickItemsDebateSchemaFallback(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "new_schema", true: "old_schema"}[fallback], func(t *testing.T) {
			c := &phase2PersistConnector{fallback: fallback}
			db := sql.OpenDB(c)
			defer db.Close()
			svc := &Service{db: db}
			row := map[string]interface{}{"rankNo": 1, "symbol": "AAPL", "name": "Apple", "market": "US", "price": 10.0, "changePct": 1.0, "factorScore": 70.0, "pickScore": 72.0, "signal": "HOLD", "recommendation": "关注", "stance": "中性", "confidence": .8, "summary": "summary", "indicatorReview": "review", "sentimentReview": "sent", "operationAdvice": "hold", "riskWarning": "none", "tags": []string{}, "source": "rule", "metrics": map[string]interface{}{"preDebateRecommendation": "买入", "debateVerdict": "downgrade", "debateDowngraded": true}}
			if err := svc.replaceStockPickItems(context.Background(), 3, []map[string]interface{}{row}); err != nil {
				t.Fatal(err)
			}
			wantInsertAttempts := 1
			if fallback {
				wantInsertAttempts = 2 // The first attempt probes the newer schema.
			}
			if len(c.inserts) != wantInsertAttempts || !strings.Contains(c.queries[1], "pre_debate_recommendation") {
				t.Fatalf("new schema insert missing: %v", c.queries)
			}
			if fallback {
				if len(c.queries) != 3 || strings.Contains(c.queries[2], "pre_debate_recommendation") {
					t.Fatalf("old schema fallback failed: %v", c.queries)
				}
			} else if len(c.queries) != 2 {
				t.Fatalf("unexpected new schema retry: %v", c.queries)
			}
		})
	}
}

func TestPickTieringNeverUpgradesAIRecommendationAndDegradedGuardBlocksBuy(t *testing.T) {
	rows := []map[string]interface{}{
		{"symbol": "AAPL", "pickScore": 92.0, "recommendation": "关注", "stance": "偏多", "source": "ai", "confidence": 85, "metrics": map[string]interface{}{}, "tags": []string{}},
		{"symbol": "MSFT", "pickScore": 90.0, "recommendation": "观望", "stance": "中性", "source": "ai", "confidence": 70, "metrics": map[string]interface{}{}, "tags": []string{}},
		{"symbol": "NVDA", "pickScore": 88.0, "recommendation": "买入", "stance": "偏多", "source": "ai", "confidence": 88, "metrics": map[string]interface{}{}, "tags": []string{}},
		{"symbol": "AMZN", "pickScore": 84.0, "recommendation": "关注", "stance": "偏多", "source": "rule", "confidence": 82, "metrics": map[string]interface{}{}, "tags": []string{}},
	}
	applyPickTieringWithRegime(rows, 62.0, "bull")
	if rows[0]["recommendation"] != "关注" {
		t.Fatalf("AI 关注 must NEVER be upgraded to 买入 by tiering: %+v", rows[0])
	}
	if rows[1]["recommendation"] != "观望" {
		t.Fatalf("AI 观望 must NEVER be upgraded by tiering: %+v", rows[1])
	}
	if rows[2]["recommendation"] != "买入" {
		t.Fatalf("high-score AI 买入 should remain 买入 under bull regime: %+v", rows[2])
	}
	if rows[3]["recommendation"] != "买入" {
		t.Fatalf("rule candidate >= buyTh should become 买入: %+v", rows[3])
	}

	// Degraded run guard must forbid issuing high-confidence 买入.
	applyDegradedBuyGuard(rows, []string{"high_risk_events: connection refused"})
	for _, r := range rows {
		if r["recommendation"] == "买入" {
			t.Fatalf("degraded run must not emit 买入: %+v", r)
		}
		if intFrom(r["confidence"]) > 65 {
			t.Fatalf("degraded run must cap confidence <= 65: %+v", r)
		}
	}
	if !strings.Contains(stringFrom(rows[2]["riskWarning"]), "数据降级风控") {
		t.Fatalf("expected degraded risk warning on downgraded row: %+v", rows[2])
	}
	if m, _ := rows[2]["metrics"].(map[string]interface{}); m["runDegraded"] != true {
		t.Fatalf("expected metrics.runDegraded=true: %+v", rows[2])
	}
}

func TestPickP5MacroDefenseUsesTradeDateInsteadOfCurdate(t *testing.T) {
	var seenQuery string
	var seenArgs []driver.NamedValue
	conn := &p12Connector{
		query: func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
			if strings.Contains(q, "market_macro_event") {
				seenQuery = q
				seenArgs = append([]driver.NamedValue(nil), args...)
				return &symbolPhase3Rows{cols: []string{"title"}, data: [][]driver.Value{{"FOMC Rate Decision"}}}, nil, true
			}
			return nil, nil, false
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()

	events, scale := pickP5MacroDefense(context.Background(), db, "US", "2026-08-15")
	if len(events) != 1 || events[0] != "FOMC Rate Decision" || scale >= 1 {
		t.Fatalf("expected macro defense active when high-impact macro event exists: events=%v scale=%v", events, scale)
	}
	if strings.Contains(strings.ToUpper(seenQuery), "CURDATE()") {
		t.Fatalf("pickP5MacroDefense must use explicit tradeDate parameter instead of CURDATE(): %s", seenQuery)
	}
	if len(seenArgs) < 3 || seenArgs[0].Value != "2026-08-15" || seenArgs[1].Value != "2026-08-15" || seenArgs[2].Value != "US" {
		t.Fatalf("expected args [2026-08-15, 2026-08-15, US], got %+v", seenArgs)
	}
}

func TestLookupPickMLPredAlignsHKSymbolAliases(t *testing.T) {
	preds := map[string]pickMLPred{
		pickSymbolKey("HK", "0700.HK"): {EnsembleScore: 81.5, CalibratedProb: 0.72},
	}
	for _, sym := range []string{"00700.HK", "0700.HK", "700.HK", "00700"} {
		p, ok := lookupPickMLPred(preds, "HK", sym)
		if !ok || p.EnsembleScore != 81.5 {
			t.Fatalf("lookupPickMLPred(%q) failed: ok=%v pred=%+v", sym, ok, p)
		}
	}
}
