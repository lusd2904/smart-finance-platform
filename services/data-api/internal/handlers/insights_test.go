package handlers

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

func TestWilson95(t *testing.T) {
	low, high := wilson95(0.5, 100)
	if math.Abs(low-0.4038) > 0.001 || math.Abs(high-0.5962) > 0.001 {
		t.Fatalf("unexpected Wilson interval: %.4f..%.4f", low, high)
	}
	if low, high = wilson95(0, 0); low != 0 || high != 0 {
		t.Fatalf("empty Wilson interval should be zero: %.3f..%.3f", low, high)
	}
}

func TestAlgoEntityGraphLinkageBFS(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		switch {
		case strings.Contains(query, "FROM symbol_entity_graph"):
			cols := []string{"srcSymbol", "srcMarket", "dstSymbol", "dstMarket", "relationType", "weight", "source"}
			return algoStubResult{cols: cols, rows: [][]driver.Value{{"AAPL", "US", "MSFT", "US", "supplier", float64(0.8), "manual"}, {"MSFT", "US", "NVDA", "US", "peer", float64(0.5), "mined"}, {"NVDA", "US", "AMD", "US", "peer", float64(0.9), "mined"}}}
		case strings.Contains(query, "FROM market_heat_snapshot"),
			strings.Contains(query, "FROM algo_symbol_sentiment"),
			strings.Contains(query, "FROM market_price_history_daily"),
			strings.Contains(query, "FROM market_adj_factor"):
			return algoStubResult{err: &mysql.MySQLError{Number: 1146, Message: "table doesn't exist"}}
		default:
			t.Fatalf("unexpected query: %s", query)
			return algoStubResult{}
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoEntityGraphLinkage(rec, httptest.NewRequest(http.MethodGet, "/?market=US&symbol=AAPL", nil))
	if !strings.Contains(rec.Body.String(), `"pathHops":2`) || !strings.Contains(rec.Body.String(), `"effectiveWeight":0.3`) {
		t.Fatalf("expected one/two-hop decayed edges: %s", rec.Body.String())
	}
}

func TestPicksAttributionGroupingAndWilsonCI(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		if strings.Contains(query, "b.ret_10d") {
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'b.ret_10d'"}}
		}
		cols := []string{"market", "regime", "recommendation", "pickScore", "source", "ruleRecommendation", "aiDegraded", "debateDowngraded", "ret_1d", "ret_5d", "ret_20d", "bench_1d", "bench_5d", "bench_20d"}
		return algoStubResult{cols: cols, rows: [][]driver.Value{
			{"US", "bull", "买入", 85.0, "ai", "关注", 0, 0, 1.0, 4.0, 8.0, 0.2, 1.0, 2.0},
			{"US", "bull", "买入", 78.0, "rule", "买入", 0, 0, -0.5, -1.0, 1.0, 0.0, 0.5, 1.0},
			{"US", "bear", "关注", 62.0, "ai", "买入", 1, 1, 0.3, 2.0, -2.0, 0.1, 0.5, 0.0},
		}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.PicksAttribution(rec, httptest.NewRequest(http.MethodGet, "/market/picks/attribution?market=US", nil))
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			SampleCount      int                      `json:"sampleCount"`
			Items            []map[string]interface{} `json:"items"`
			ByMarketRegime   []map[string]interface{} `json:"byMarketRegime"`
			ByRecommendation []map[string]interface{} `json:"byRecommendation"`
			ByScoreQuintile  []map[string]interface{} `json:"byScoreQuintile"`
			ByAiOverride     []map[string]interface{} `json:"byAiOverride"`
			ByDebate         []map[string]interface{} `json:"byDebate"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode failed: %v body=%s", err, rec.Body.String())
	}
	if !resp.Success || resp.Data.SampleCount != 3 || len(resp.Data.ByMarketRegime) == 0 || len(resp.Data.ByAiOverride) == 0 || len(resp.Data.ByDebate) == 0 {
		t.Fatalf("unexpected attribution response: %+v", resp)
	}
	foundOverride := false
	for _, item := range resp.Data.ByAiOverride {
		if item["group"] == "ai_override" && item["horizon"] == float64(5) {
			foundOverride = true
			if item["winRate"].(float64) != 100 || item["winRateCiLow"].(float64) <= 0 {
				t.Fatalf("unexpected ai_override stats: %+v", item)
			}
		}
	}
	if !foundOverride {
		t.Fatalf("missing ai_override 5D bucket: %+v", resp.Data.ByAiOverride)
	}
}

func TestAlgoEntityGraphLinkageEnrichAndCorrelations(t *testing.T) {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	priceRows := [][]driver.Value{}
	aapl := 100.0
	tsm := 50.0
	for i := 0; i < 25; i++ {
		dt := base.AddDate(0, 0, i).Format("2006-01-02")
		delta := 0.02
		if i%2 == 1 {
			delta = -0.015
		}
		aapl *= 1 + delta
		tsm *= 1 + delta
		priceRows = append(priceRows,
			[]driver.Value{"US", "AAPL", dt, aapl, "longbridge"},
			[]driver.Value{"US", "TSM", dt, tsm, "longbridge|qfq"},
		)
	}
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		switch {
		case strings.Contains(query, "FROM symbol_entity_graph"):
			return algoStubResult{
				cols: []string{"srcSymbol", "srcMarket", "dstSymbol", "dstMarket", "relationType", "weight", "source"},
				rows: [][]driver.Value{{"AAPL", "US", "TSM", "US", "supplier", 0.9, "manual"}},
			}
		case strings.Contains(query, "FROM market_heat_snapshot"):
			return algoStubResult{
				cols: []string{"market", "symbol", "changePct", "heat", "turnover"},
				rows: [][]driver.Value{{"US", "TSM", 2.3, 88.0, 1.2e9}},
			}
		case strings.Contains(query, "FROM algo_symbol_sentiment"):
			return algoStubResult{
				cols: []string{"market", "symbol", "score", "absaScore", "propagatedScore"},
				rows: [][]driver.Value{{"US", "TSM", 66.0, 18.0, 9.0}},
			}
		case strings.Contains(query, "FROM market_price_history_daily"):
			return algoStubResult{
				cols: []string{"market", "symbol", "tradeDate", "closePrice", "source"},
				rows: priceRows,
			}
		case strings.Contains(query, "FROM market_adj_factor"):
			return algoStubResult{cols: []string{"market", "symbol", "tradeDate", "adjFactor"}, rows: [][]driver.Value{}}
		default:
			return algoStubResult{err: fmt.Errorf("unexpected query: %s", query)}
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoEntityGraphLinkage(rec, httptest.NewRequest(http.MethodGet, "/?market=US&symbol=AAPL", nil))
	var resp struct {
		Success bool                     `json:"success"`
		Data    []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if !resp.Success || len(resp.Data) != 1 {
		t.Fatalf("unexpected linkage response: %s", rec.Body.String())
	}
	item := resp.Data[0]
	if item["quote"] == nil || item["sentiment"] == nil {
		t.Fatalf("expected quote & sentiment enriched: %+v", item)
	}
	if item["syncCorr"] == nil || item["syncCorr"].(float64) < 0.99 {
		t.Fatalf("expected syncCorr ~1.0, got %+v", item)
	}
	if item["leadLagCorr"] == nil || int(item["corrSampleDays"].(float64)) < 10 {
		t.Fatalf("expected leadLagCorr & corrSampleDays populated: %+v", item)
	}
}

func TestAlgoMLEvalTrendFallback(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		if strings.Contains(query, "net_top10_excess") {
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'net_top10_excess'"}}
		}
		cols := []string{"market", "horizon", "modelName", "asOf", "rankIcMean", "rankIcIr", "netTop5Excess", "psiMax", "weightedPsi", "monoSpearman", "conceptDrift", "gatePassed"}
		return algoStubResult{cols: cols, rows: [][]driver.Value{{"US", 5, "ensemble", "2026-12-20", 0.08, 1.2, 0.9, 0.3, 0.3, nil, "true", 0}}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoMLEvalTrend(rec, httptest.NewRequest(http.MethodGet, "/?market=US", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `"evalDate":"2026-12-20"`) || !strings.Contains(body, `"alerts":[{`) {
		t.Fatalf("expected fallback evalDate and drift alert: %s", body)
	}
	if !strings.Contains(body, `"conceptDrift":true`) || !strings.Contains(body, `"gatePassed":false`) || !strings.Contains(body, `"status":"critical"`) {
		t.Fatalf("expected boolean conceptDrift/gatePassed and critical status: %s", body)
	}
}

func TestAlgoMLEvalTrendReturnsBooleansAndDerivedStatus(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		cols := []string{"market", "horizon", "modelName", "asOf", "rankIcMean", "rankIcIr", "netTop5Excess", "netTop10Excess", "psiMax", "weightedPsi", "monoSpearman", "conceptDrift", "gatePassed"}
		return algoStubResult{
			cols: cols,
			rows: [][]driver.Value{
				{"US", int64(5), "ensemble", "2026-12-24", 0.08, 1.2, 0.9, 0.7, 0.10, 0.10, 0.9, "false", int64(1)},
				{"HK", int64(5), "ensemble", "2026-12-24", 0.04, 0.8, 0.2, 0.1, 0.22, 0.22, 0.6, int64(0), int64(1)},
				{"CN", int64(5), "ensemble", "2026-12-24", 0.01, 0.2, -0.5, -0.3, 1.45, 1.45, 0.2, int64(1), int64(0)},
			},
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoMLEvalTrend(rec, httptest.NewRequest(http.MethodGet, "/market/algo/ml-eval/trend", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data struct {
			Status string                   `json:"status"`
			Alerts []map[string]interface{} `json:"alerts"`
			Items  []map[string]interface{} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if env.Data.Status != "critical" || len(env.Data.Alerts) != 1 || len(env.Data.Items) != 3 {
		t.Fatalf("unexpected trend envelope: %+v", env.Data)
	}
	if cd, ok := env.Data.Items[0]["conceptDrift"].(bool); !ok || cd {
		t.Fatalf("US conceptDrift must be bool false (never string 'false'), got %#v", env.Data.Items[0]["conceptDrift"])
	}
	if gp, ok := env.Data.Items[0]["gatePassed"].(bool); !ok || !gp {
		t.Fatalf("US gatePassed must be bool true, got %#v", env.Data.Items[0]["gatePassed"])
	}
	if env.Data.Items[0]["status"] != "normal" || env.Data.Items[1]["status"] != "warning" || env.Data.Items[2]["status"] != "critical" {
		t.Fatalf("unexpected row statuses: %v / %v / %v", env.Data.Items[0]["status"], env.Data.Items[1]["status"], env.Data.Items[2]["status"])
	}
}

func TestNewInsightEndpointsDegradeWhenTablesAreMissing(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		return algoStubResult{err: &mysql.MySQLError{Number: 1146, Message: "table doesn't exist"}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	checks := []struct {
		path string
		fn   func(http.ResponseWriter, *http.Request)
	}{
		{"/market/heat/sector-rotation", srv.SectorRotation},
		{"/market/picks/attribution", srv.PicksAttribution},
		{"/market/algo/ml-eval/trend", srv.AlgoMLEvalTrend},
		{"/market/algo/governance", srv.AlgoGovernance},
		{"/market/algo/event-impact-stats", srv.AlgoEventImpactStats},
		{"/market/algo/entity-graph/linkage", srv.AlgoEntityGraphLinkage},
	}
	for _, check := range checks {
		rec := httptest.NewRecorder()
		check.fn(rec, httptest.NewRequest(http.MethodGet, check.path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\"success\":true") || !strings.Contains(rec.Body.String(), "\"degraded\":true") {
			t.Errorf("%s status=%d body=%s", check.path, rec.Code, rec.Body.String())
		}
	}
}

func TestAlgoEntityGraphLinkageSQLPushdownTotalAdjAndEmptyMarketBFS(t *testing.T) {
	sentCalls := 0
	var sawHeatPushdown, sawSentPushdown, sawTotalAdjAnchor bool
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		switch {
		case strings.Contains(query, "FROM symbol_entity_graph"):
			return algoStubResult{
				cols: []string{"srcSymbol", "srcMarket", "dstSymbol", "dstMarket", "relationType", "weight", "source"},
				rows: [][]driver.Value{
					{"SUPP", "US", "AAPL", "US", "supplier", 0.8, "manual"},
					{"UP", "US", "SUPP", "US", "upstream", 0.5, "manual"},
					{"AAPL", "US", "MSFT", "US", "partner", 0.9, "manual"},
				},
			}
		case strings.Contains(query, "FROM market_heat_snapshot"):
			if strings.Contains(query, "WHERE (market=") && !strings.Contains(query, "WHERE (h.market=") {
				t.Fatalf("outer WHERE on market_heat_snapshot lacks h. alias (1052 risk): %s", query)
			}
			if strings.Contains(query, "FROM market_heat_snapshot WHERE (market=? AND symbol IN") && strings.Contains(query, "WHERE (h.market=? AND h.symbol IN") {
				sawHeatPushdown = true
			}
			return algoStubResult{cols: []string{"market", "symbol", "changePct", "heat", "turnover"}}
		case strings.Contains(query, "FROM algo_symbol_sentiment"):
			sentCalls++
			if strings.Contains(query, "FROM algo_symbol_sentiment WHERE (market=? AND symbol IN") && strings.Contains(query, "WHERE (a.market=? AND a.symbol IN") {
				sawSentPushdown = true
			}
			return algoStubResult{cols: []string{"market", "symbol", "score", "absaScore", "propagatedScore"}}
		case strings.Contains(query, "FROM market_price_history_daily"):
			return algoStubResult{
				cols: []string{"market", "symbol", "tradeDate", "closePrice", "source"},
				rows: [][]driver.Value{{"US", "AAPL", "2026-12-01", 100.0, "raw"}},
			}
		case strings.Contains(query, "FROM market_adj_factor"):
			if strings.Contains(query, " adj_factor") || strings.Contains(query, ",adj_factor") || strings.Contains(query, ".adj_factor") {
				t.Fatalf("legacy broken adj_factor column queried: %s", query)
			}
			if strings.Contains(query, "total_adj_factor") && strings.Contains(query, "ROW_NUMBER() OVER (PARTITION BY market,symbol ORDER BY trade_date DESC)") && strings.Contains(query, "trade_date < ?") {
				sawTotalAdjAnchor = true
			}
			return algoStubResult{cols: []string{"market", "symbol", "tradeDate", "adjFactor"}}
		default:
			t.Fatalf("unexpected query: %s", query)
			return algoStubResult{}
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	// Empty market must trigger bidirectional 2-hop BFS (AAPL <- SUPP <- UP and AAPL -> MSFT).
	srv.AlgoEntityGraphLinkage(rec, httptest.NewRequest(http.MethodGet, "/?symbol=AAPL", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Success bool                     `json:"success"`
		Data    []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if !resp.Success || len(resp.Data) != 3 {
		t.Fatalf("expected 3 bidirectional edges for empty market BFS, got %d: %s", len(resp.Data), rec.Body.String())
	}
	if !sawHeatPushdown || !sawSentPushdown || !sawTotalAdjAnchor {
		t.Fatalf("missing SQL hardening heat=%v sent=%v adj=%v", sawHeatPushdown, sawSentPushdown, sawTotalAdjAnchor)
	}
	if sentCalls != 1 {
		t.Fatalf("expected 1 sentiment query without useless empty fallback, got %d", sentCalls)
	}
}

func TestPicksAttributionJSONPathAnd180DayWindowAndDBError(t *testing.T) {
	var sawSQL string
	var sawArgs []driver.Value
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		sawSQL = query
		sawArgs = args
		return algoStubResult{cols: []string{"market", "regime", "recommendation", "pickScore", "source", "ruleRecommendation", "aiDegraded", "debateDowngraded", "ret_1d", "ret_5d", "ret_20d", "bench_1d", "bench_5d", "bench_20d", "ret_10d", "bench_10d"}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.PicksAttribution(rec, httptest.NewRequest(http.MethodGet, "/market/picks/attribution?market=US", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(sawSQL, "COALESCE(JSON_UNQUOTE(JSON_EXTRACT(p.context_json,'$.run.regime')), JSON_UNQUOTE(JSON_EXTRACT(p.context_json,'$.regime')), 'unknown')") {
		t.Fatalf("missing fixed regime JSON path: %s", sawSQL)
	}
	if !strings.Contains(sawSQL, "b.trade_date >= ?") || strings.Contains(sawSQL, "?=''") || len(sawArgs) != 2 {
		t.Fatalf("expected 180d date window + dynamic market filter, sql=%s args=%v", sawSQL, sawArgs)
	}

	// Non-1146/1054 DB error must fail closed (HTTP 500) rather than degrading silently.
	errDB := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult {
		return algoStubResult{err: fmt.Errorf("context deadline exceeded")}
	})
	errRec := httptest.NewRecorder()
	(&Server{DB: store.NewWithSQL(errDB)}).PicksAttribution(errRec, httptest.NewRequest(http.MethodGet, "/market/picks/attribution", nil))
	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on timeout, got %d body=%s", errRec.Code, errRec.Body.String())
	}
}

func TestAlgoGovernanceLatestUniverseAndAggregatedFields(t *testing.T) {
	var sawLatestUnivJoin bool
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		switch {
		case strings.Contains(query, "FROM algo_feature_rollout_config"):
			return algoStubResult{
				cols: []string{"market", "module", "mode", "activeVersion", "shadowVersion", "configJson", "updatedBy", "updateTime"},
				rows: [][]driver.Value{{"US", "ml_ranker", "active", "v2", "", "{}", "admin", "2026-12-23 10:00"}},
			}
		case strings.Contains(query, "FROM sentiment_eval_run"):
			return algoStubResult{
				cols: []string{"runId", "datasetVersion", "modelName", "promptVersion", "market", "sampleCount", "entityPrecision", "entityRecall", "eventMacroF1", "sentimentMacroF1", "highRiskPrecision", "highRiskRecall", "gatePassed", "createTime"},
				rows: [][]driver.Value{{int64(1), "ds1", "m1", "p1", "US", int64(50), 0.9, 0.88, 0.85, 0.86, 0.92, 0.9, int64(1), "2026-12-23 09:00"}},
			}
		case strings.Contains(query, "FROM algo_ml_universe_snapshot"):
			if strings.Contains(query, "JOIN (SELECT market,universe_version,MAX(trade_date) AS max_td FROM algo_ml_universe_snapshot") {
				sawLatestUnivJoin = true
			}
			return algoStubResult{
				cols: []string{"market", "universeVersion", "tradeDate", "totalCount", "eligibleCount", "excludedCount"},
				rows: [][]driver.Value{{"US", "pit-v1", "2026-12-22", int64(500), int64(480), int64(20)}},
			}
		case strings.Contains(query, "FROM algo_ai_ab_attribution"):
			return algoStubResult{
				cols: []string{"market", "horizon", "asOf", "deltaAlpha", "aiDegraded", "degradeReason", "updateTime"},
				rows: [][]driver.Value{{"US", int64(5), "2026-12-22", -0.8, int64(1), "AI负增量", "2026-12-23 08:00"}},
			}
		case strings.Contains(query, "FROM algo_debate_ab_attribution"):
			return algoStubResult{
				cols: []string{"market", "horizon", "asOf", "deltaAlpha", "debateDegraded", "degradeReason", "updateTime"},
				rows: [][]driver.Value{{"US", int64(5), "2026-12-22", 0.4, int64(0), "", "2026-12-23 08:05"}},
			}
		case strings.Contains(query, "FROM market_stock_pick"):
			return algoStubResult{
				cols: []string{"market", "tradeDate", "contextJson", "updateTime"},
				rows: [][]driver.Value{{"US", "2026-12-22", `{"run":{"regime":"low_vol_trend","portfolio":{"avgCvar95":0.0325}}}`, "2026-12-23 08:30"}},
			}
		default:
			t.Fatalf("unexpected query: %s", query)
			return algoStubResult{}
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoGovernance(rec, httptest.NewRequest(http.MethodGet, "/market/algo/governance?market=US", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !sawLatestUnivJoin {
		t.Fatal("expected universe snapshot query to join MAX(trade_date) per (market, universe_version)")
	}
	var resp struct {
		Success bool                   `json:"success"`
		Data    map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	d := resp.Data
	if d["regime"] != "low_vol_trend" || d["cvar95"] != 0.0325 || d["abStatus"] != "degraded" || d["status"] != "degraded" || d["degraded"] != true {
		t.Fatalf("unexpected governance aggregate fields: %#v", d)
	}
	if !strings.Contains(fmt.Sprint(d["degradeReason"]), "AI负增量") {
		t.Fatalf("missing degradeReason: %#v", d)
	}
}

func TestSectorRotationTradeDateAndPerMarketLatest(t *testing.T) {
	var queries []string
	var argLists [][]driver.Value
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		queries = append(queries, query)
		argLists = append(argLists, args)
		return algoStubResult{
			cols: []string{"market", "tradeDate", "sectorType", "sectorName", "mainlineScore"},
			rows: [][]driver.Value{{"US", "2026-12-20", "industry", "Tech", 90.0}},
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	// 1. Explicit tradeDate
	rec1 := httptest.NewRecorder()
	srv.SectorRotation(rec1, httptest.NewRequest(http.MethodGet, "/market/heat/sector-rotation?market=US&tradeDate=2026-12-20", nil))
	if rec1.Code != http.StatusOK || !strings.Contains(queries[0], "d.trade_date = ?") || argLists[0][0] != "2026-12-20" {
		t.Fatalf("tradeDate not applied: sql=%s args=%v", queries[0], argLists[0])
	}

	// 2. Empty tradeDate + empty market groups latest MAX(trade_date) per market
	rec2 := httptest.NewRecorder()
	srv.SectorRotation(rec2, httptest.NewRequest(http.MethodGet, "/market/heat/sector-rotation", nil))
	if rec2.Code != http.StatusOK || !strings.Contains(queries[1], "GROUP BY market") || strings.Contains(queries[1], "?=''") {
		t.Fatalf("expected per-market latest date join, sql=%s", queries[1])
	}
}
