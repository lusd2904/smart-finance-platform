package handlers

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
			return algoStubResult{err: errors.New("Error 1146: table doesn't exist")}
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
			return algoStubResult{err: errors.New("Error 1054: Unknown column 'b.ret_10d'")}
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
			return algoStubResult{err: errors.New("Error 1054: Unknown column 'net_top10_excess'")}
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
}

func TestNewInsightEndpointsDegradeWhenTablesAreMissing(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		return algoStubResult{err: errors.New("Error 1146: table doesn't exist")}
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
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\"success\":true") {
			t.Errorf("%s status=%d body=%s", check.path, rec.Code, rec.Body.String())
		}
	}
}
