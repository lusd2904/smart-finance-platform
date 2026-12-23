package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

func TestDebateStructuredEvidenceIncludesABSAAndFinancialMetrics(t *testing.T) {
	var sawABSAFilter, sawMarketFinancial bool
	conn := &p12Connector{query: func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
		switch {
		case strings.Contains(q, "FROM sentiment_entity_impact"):
			sawABSAFilter = strings.Contains(q, "COALESCE(revoked,0)=0") && len(args) == 2 && args[0].Value == "US" && args[1].Value == "AAPL"
			return &stockPickP5Rows{cols: []string{"event_type", "role", "sentiment", "surprise", "novelty", "high_risk", "summary", "event_time"}, rows: [][]driver.Value{{"earnings", "company", 0.8, 12.5, 0.7, int64(0), "营收超预期", nil}}}, nil, true
		case strings.Contains(q, "FROM research_company_financials"):
			sawMarketFinancial = strings.Contains(q, "market = ?") && strings.Contains(q, "ORDER BY filed_date DESC, period_end DESC") && len(args) == 2 && args[0].Value == "US" && args[1].Value == "AAPL"
			return &stockPickP5Rows{cols: []string{"filed_date", "period_end", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "eps_surprise_pct"}, rows: [][]driver.Value{{"2026-11-01", "2026-09-30", 12.5, 8.2, 42.3, 18.4, 6.1}}}, nil, true
		}
		return nil, nil, false
	}}
	db := sql.OpenDB(conn)
	defer db.Close()
	svc := &Service{db: db}
	evidences := renumberDebateEvidences(append(svc.loadDebateABSAEvidences(context.Background(), "US", "AAPL"), svc.loadDebateFinancialEvidence(context.Background(), "US", "AAPL")...))
	if !sawABSAFilter || !sawMarketFinancial || len(evidences) != 2 {
		t.Fatalf("expected market scoped ABSA and financial evidence, filters=%v/%v evidence=%+v", sawABSAFilter, sawMarketFinancial, evidences)
	}
	if evidences[0].Source != "ABSA结构化事件" || !strings.Contains(evidences[0].Summary, "惊喜度=12.50") || !strings.Contains(evidences[0].Summary, "营收超预期") {
		t.Fatalf("ABSA fields were not assembled: %+v", evidences[0])
	}
	if evidences[1].Source != "财报与XBRL指标" || !strings.Contains(evidences[1].Summary, "revenue_yoy=12.5") || !strings.Contains(evidences[1].Summary, "gross_margin=42.3") {
		t.Fatalf("financial metrics were not assembled: %+v", evidences[1])
	}
	citOK, numOK, warnings := ValidateDebateCitationsAndNumbers(evidences, "结构化事件惊喜度 12.5 [src1]，营收同比 12.5、毛利率 42.3 [src2]", []string{"src1", "src2"})
	if !citOK || !numOK || len(warnings) != 0 {
		t.Fatalf("structured values should validate: citations=%v numbers=%v warnings=%v", citOK, numOK, warnings)
	}
}

func TestEnrichTopPicksDebatePointInTimeBackfillGuards(t *testing.T) {
	oldToday := pickMarketToday
	pickMarketToday = func(string) string { return "2026-12-17" }
	t.Cleanup(func() { pickMarketToday = oldToday })
	wantEnd := time.Date(2026, time.December, 11, 4, 59, 59, 0, time.UTC)
	for _, legacy := range []bool{false, true} {
		name := "current schema"
		if legacy {
			name = "legacy schema"
		}
		t.Run(name, func(t *testing.T) {
			var abQueries, absaQueries, financialQueries int
			conn := &p12Connector{query: func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
				switch {
				case strings.Contains(q, "FROM algo_debate_ab_attribution"):
					abQueries++
					if !strings.Contains(q, "as_of <= ?") || len(args) != 2 || args[0].Value != "US" || args[1].Value != "2026-12-10" {
						t.Errorf("AB attribution must use decision date: query=%s args=%v", q, args)
					}
					return &stockPickP5Rows{cols: []string{"debate_degraded", "degrade_reason"}, rows: [][]driver.Value{{int64(0), ""}}}, nil, true
				case strings.Contains(q, "FROM ai_models"):
					return &stockPickP5Rows{cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"}, rows: [][]driver.Value{{int64(1), "offline", "k", "mock", .2, "market"}}}, nil, true
				case strings.Contains(q, "FROM sentiment_entity_impact"):
					absaQueries++
					if !strings.Contains(q, "event_time >= ? AND event_time <= ?") || strings.Contains(q, "UTC_TIMESTAMP()") || len(args) != 4 {
						t.Errorf("ABSA must retain bounded history window: query=%s args=%v", q, args)
					} else {
						start, startOK := args[2].Value.(time.Time)
						end, endOK := args[3].Value.(time.Time)
						if args[0].Value != "US" || args[1].Value != "AAPL" || !startOK || !endOK || !start.Equal(wantEnd.Add(-72*time.Hour)) || !end.Equal(wantEnd) || end.Location() != time.UTC {
							t.Errorf("ABSA window must end at US local decision-day end in UTC: args=%v", args)
						}
					}
					if legacy && absaQueries == 1 {
						if !strings.Contains(q, "COALESCE(revoked,0)=0") {
							t.Errorf("first ABSA query must exclude revoked events: %s", q)
						}
						return nil, errors.New("Error 1054: Unknown column 'revoked' in 'where clause'"), true
					}
					if strings.Contains(q, "COALESCE(revoked,0)=0") == legacy {
						t.Errorf("unexpected revoked filter after schema fallback: %s", q)
					}
					return &stockPickP5Rows{cols: []string{"event_type", "role", "sentiment", "surprise", "novelty", "high_risk", "summary", "event_time"}, rows: [][]driver.Value{{"earnings", "company", .8, 12.5, .7, int64(0), "营收超预期", wantEnd.Add(-time.Hour)}}}, nil, true
				case strings.Contains(q, "FROM research_company_financials"):
					financialQueries++
					if !legacy || financialQueries == 1 {
						guard := "AND ((filed_date IS NOT NULL AND filed_date <= ?) OR (filed_date IS NULL AND period_end <= DATE_SUB(?, INTERVAL 45 DAY)))"
						if !strings.Contains(q, guard) || len(args) != 4 || args[0].Value != "US" || args[1].Value != "AAPL" || args[2].Value != "2026-12-10" || args[3].Value != "2026-12-10" {
							t.Errorf("financial query must enforce filing date and 45-day fallback: query=%s args=%v", q, args)
						}
						if legacy {
							return nil, errors.New("Error 1054: Unknown column 'filed_date' in 'field list'"), true
						}
						return &stockPickP5Rows{cols: []string{"filed_date", "period_end", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "eps_surprise_pct"}, rows: [][]driver.Value{{"2026-11-01", "2026-09-30", 12.5, 8.2, 42.3, 18.4, 6.1}}}, nil, true
					}
					if strings.Contains(q, "filed_date") || !strings.Contains(q, "AND period_end <= DATE_SUB(?, INTERVAL 45 DAY)") || len(args) != 3 || args[0].Value != "US" || args[1].Value != "AAPL" || args[2].Value != "2026-12-10" {
						t.Errorf("legacy financial query must retain 45-day cutoff: query=%s args=%v", q, args)
					}
					return &stockPickP5Rows{cols: []string{"period_end", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "eps_surprise_pct"}, rows: [][]driver.Value{{"2026-09-30", 12.5, 8.2, 42.3, 18.4, 6.1}}}, nil, true
				}
				return nil, nil, false
			}}
			db := sql.OpenDB(conn)
			defer db.Close()
			row := map[string]interface{}{"symbol": "AAPL", "tradeDate": "2026-12-17", "recommendation": "买入", "metrics": map[string]interface{}{}}
			(&Service{db: db}).enrichTopPicksWithDebateAt(context.Background(), "US", "2026-12-10", []map[string]interface{}{row})
			wantQueries := 1
			if legacy {
				wantQueries = 2
			}
			if abQueries != 1 || absaQueries != wantQueries || financialQueries != wantQueries {
				t.Fatalf("unexpected evidence query counts: AB=%d ABSA=%d financial=%d", abQueries, absaQueries, financialQueries)
			}
			result, ok := row["metrics"].(map[string]interface{})["debate"].(DebateResult)
			if !ok || result.EvidenceCount != 3 {
				t.Fatalf("point-in-time evidence must reach debate: %+v", row)
			}
		})
	}
}

func TestEnrichTopPicksDebateResolvesDecisionDate(t *testing.T) {
	oldToday := pickMarketToday
	pickMarketToday = func(string) string { return "2026-12-17" }
	t.Cleanup(func() { pickMarketToday = oldToday })
	for _, tc := range []struct {
		name, explicit, rowDate, want string
		useWrapper                    bool
	}{
		{"explicit overrides row", " 2026-12-10 ", "2026-12-11", "2026-12-10", false},
		{"row fallback", " ", " 2026-12-11 ", "2026-12-11", false},
		{"today fallback", "", " ", "2026-12-17", false},
		{"wrapper uses row", "", "2026-12-10", "2026-12-10", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sawAB bool
			conn := &p12Connector{query: func(q string, args []driver.NamedValue) (driver.Rows, error, bool) {
				if strings.Contains(q, "FROM algo_debate_ab_attribution") {
					sawAB = true
					if len(args) != 2 || args[1].Value != tc.want {
						t.Errorf("decision date args=%v want=%s", args, tc.want)
					}
					return &stockPickP5Rows{cols: []string{"debate_degraded", "degrade_reason"}}, nil, true
				}
				if strings.Contains(q, "FROM ai_models") {
					return &stockPickP5Rows{cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"}}, nil, true
				}
				return nil, nil, false
			}}
			db := sql.OpenDB(conn)
			defer db.Close()
			svc := &Service{db: db}
			picked := []map[string]interface{}{{"symbol": "AAPL", "tradeDate": tc.rowDate}}
			if tc.useWrapper {
				svc.enrichTopPicksWithDebate(context.Background(), "US", picked)
			} else {
				svc.enrichTopPicksWithDebateAt(context.Background(), "US", tc.explicit, picked)
			}
			if !sawAB {
				t.Fatal("expected AB attribution query")
			}
		})
	}
}

func debateEnrichmentDB(t *testing.T, srvURL string, degraded bool) *sql.DB {
	t.Helper()
	conn := &p12Connector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error, bool) {
		switch {
		case strings.Contains(q, "FROM algo_debate_ab_attribution"):
			flag := int64(0)
			if degraded {
				flag = 1
			}
			return &stockPickP5Rows{cols: []string{"debate_degraded", "degrade_reason"}, rows: [][]driver.Value{{flag, "负向净Alpha"}}}, nil, true
		case strings.Contains(q, "FROM ai_models"):
			return &stockPickP5Rows{cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"}, rows: [][]driver.Value{{int64(1), srvURL, "k", "mock", .2, "market"}}}, nil, true
		case strings.Contains(q, "FROM sentiment_entity_impact"), strings.Contains(q, "FROM research_company_financials"):
			return nil, errors.New("Error 1146: table doesn't exist"), true
		}
		return nil, nil, false
	}}
	return sql.OpenDB(conn)
}

func TestEnrichTopPicksDebateRespectsABDegradedGate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content := `{"stance":"回避","thesis":"短期风险偏高 [src1]","citedSources":["src1"],"confidence":85}`
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"choices": []map[string]interface{}{{"message": map[string]string{"content": content}}}})
	}))
	defer srv.Close()
	db := debateEnrichmentDB(t, srv.URL, true)
	defer db.Close()
	row := map[string]interface{}{"symbol": "AAPL", "recommendation": "买入", "stance": "偏多", "operationAdvice": "分批买入", "metrics": map[string]interface{}{}}
	(&Service{db: db, llm: llm.NewClientWithHTTP(srv.Client())}).enrichTopPicksWithDebate(context.Background(), "US", []map[string]interface{}{row})
	metrics := row["metrics"].(map[string]interface{})
	if row["recommendation"] != "买入" || row["stance"] != "偏多" || row["operationAdvice"] != "分批买入" || row["preDebateRecommendation"] != "买入" || metrics["preDebateRecommendation"] != "买入" || metrics["debateDegraded"] != true || metrics["debateDegradeReason"] != "负向净Alpha" {
		t.Fatalf("degraded debate must preserve recommendation and record gate: row=%v metrics=%v", row, metrics)
	}
	if _, ok := metrics["debate"].(DebateResult); !ok || row["debateVerdict"] != "回避" || row["debateDowngraded"] != false {
		t.Fatalf("degraded debate analysis should remain visible without downgrade: row=%v", row)
	}
}

func TestEnrichTopPicksDebateRecordsNormalDowngrade(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content := `{"stance":"回避","thesis":"短期风险偏高 [src1]","citedSources":["src1"],"confidence":85}`
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"choices": []map[string]interface{}{{"message": map[string]string{"content": content}}}})
	}))
	defer srv.Close()
	db := debateEnrichmentDB(t, srv.URL, false)
	defer db.Close()
	row := map[string]interface{}{"symbol": "AAPL", "recommendation": "买入", "metrics": map[string]interface{}{}}
	(&Service{db: db, llm: llm.NewClientWithHTTP(srv.Client())}).enrichTopPicksWithDebate(context.Background(), "US", []map[string]interface{}{row})
	metrics := row["metrics"].(map[string]interface{})
	if row["recommendation"] != "观望" || row["preDebateRecommendation"] != "买入" || metrics["preDebateRecommendation"] != "买入" || row["debateVerdict"] != "回避" || row["debateDowngraded"] != true || metrics["debateDowngraded"] != true {
		t.Fatalf("expected recorded normal downgrade: row=%v metrics=%v", row, metrics)
	}
}

func TestValidateDebateCitationsAndNumbers(t *testing.T) {
	evs := []EvidenceItem{
		{ID: "src1", Source: "SEC XBRL", Summary: "Q3 2026 营收 95.4 亿美元，同比增长 12.5%，净利润 21.3 亿美元"},
		{ID: "src2", Source: "行情指标", Summary: "收盘价 185.20，RSI14=58.4，20日涨幅 8.6%"},
	}

	// Grounded case
	okCit, okNum, warns := ValidateDebateCitationsAndNumbers(
		evs,
		"营收增长 12.5% 达到 95.4 亿美元 [src1]，同时 RSI14=58.4 表明动能偏强 [src2]。",
		[]string{"src1", "src2"},
	)
	if !okCit || !okNum || len(warns) != 0 {
		t.Fatalf("expected grounded validation pass, got cit=%v num=%v warns=%v", okCit, okNum, warns)
	}

	// Ungrounded numeric hallucination + non-existent [src9]
	badCit, badNum, badWarns := ValidateDebateCitationsAndNumbers(
		evs,
		"公司订单暴增 340.8% [src9]，市值将翻倍。",
		[]string{"src9"},
	)
	if badCit || badNum || len(badWarns) < 2 {
		t.Fatalf("expected hallucination check to catch bad citation & fabricated number, got cit=%v num=%v warns=%v",
			badCit, badNum, badWarns)
	}
}

func TestValidateDebateCitationScopeIncludesSentenceLocalRefs(t *testing.T) {
	evs := []EvidenceItem{
		{ID: "src1", Source: "财报", Summary: "收入增长 12.5%"},
		{ID: "src2", Source: "行情", Summary: "收盘价 185.2"},
	}
	text := "收入增长 12.5% [src1]。收盘价 185.2 [src2]。"
	citOK, numOK, warnings := ValidateDebateCitationsAndNumbers(evs, text, []string{"src1", "src2"})
	if !citOK || !numOK || len(warnings) != 0 {
		t.Fatalf("sentence-local citations should validate their own claims, got cit=%v num=%v warnings=%v", citOK, numOK, warnings)
	}
	text = "收入增长 99.9% [src1]。收盘价 185.2 [src2]。"
	_, numOK, warnings = ValidateDebateCitationsAndNumbers(evs, text, []string{"src1", "src2"})
	if numOK || len(warnings) == 0 {
		t.Fatalf("wrong numeric claim should fail sentence-local evidence check, got num=%v warnings=%v", numOK, warnings)
	}
}

func TestRunBullBearRiskDebateLowersConfidenceOnHallucination(t *testing.T) {
	var turn int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&turn, 1)
		w.Header().Set("Content-Type", "application/json")
		var resp map[string]interface{}
		switch n {
		case 1:
			resp = map[string]interface{}{"stance": "看多", "thesis": "营收增长 888.8% 突破新高 [src1]", "citedSources": []string{"src1"}, "confidence": 92}
		case 2:
			resp = map[string]interface{}{"stance": "谨慎", "thesis": "估值已偏高 [src1]", "citedSources": []string{"src1"}, "confidence": 75}
		default:
			resp = map[string]interface{}{"stance": "持有观望", "thesis": "控制仓位 [src1]", "citedSources": []string{"src1"}, "confidence": 80}
		}
		b, _ := json.Marshal(resp)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{"message": map[string]string{"content": string(b)}}},
		})
	}))
	defer srv.Close()

	client := llm.NewClientWithHTTP(srv.Client())
	evs := []EvidenceItem{{ID: "src1", Source: "XBRL", Summary: "营收增长 11.2%，净利率 22.0%"}}
	res, statusOK := runBullBearRiskDebateWithStatus(context.Background(), client, aiModelRow{
		BaseURL: srv.URL, APIKey: "k", ModelCode: "mock-m", Temperature: 0.2,
	}, "AAPL", "US", evs)

	if !statusOK || !res.CitationValid || res.NumberCheckPassed {
		t.Fatalf("expected CitationValid=true and NumberCheckPassed=false for fabricated 888.8%%, got %+v", res)
	}
	if res.Confidence > 45 || len(res.HallucinationWarnings) == 0 || !strings.Contains(strings.Join(res.HallucinationWarnings, "|"), "888.8") {
		t.Fatalf("expected fail-closed confidence downgrade <= 45 and warning for 888.8, got %+v", res)
	}
}

func TestFormatDebateReturn20UsesPercentValueDirectly(t *testing.T) {
	if got := formatDebateReturn20(12.34); got != "12.34%" {
		t.Fatalf("got %q, want 12.34%%", got)
	}
}

func TestDebateFailuresReportStatusForModelFailover(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}))
	defer srv.Close()
	res, ok := runBullBearRiskDebateWithStatus(context.Background(), llm.NewClientWithHTTP(srv.Client()), aiModelRow{
		BaseURL: srv.URL, APIKey: "k", ModelCode: "broken-model", Temperature: .2,
	}, "AAPL", "US", []EvidenceItem{{ID: "src1", Summary: "营收保持稳定"}})
	if ok || res.ModelName != "broken-model" || res.EvidenceCount != 1 {
		t.Fatalf("network failures must report unsuccessful while preserving fallback result: ok=%v result=%+v", ok, res)
	}
}

func TestDebateBullOnlySuccessStillFailsStatus(t *testing.T) {
	var turn int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&turn, 1)
		if n > 1 {
			http.Error(w, "bad", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"stance\":\"看多\",\"thesis\":\"稳健 [src1]\",\"citedSources\":[\"src1\"]}"}}]}`))
	}))
	defer srv.Close()
	_, ok := runBullBearRiskDebateWithStatus(context.Background(), llm.NewClientWithHTTP(srv.Client()), aiModelRow{BaseURL: srv.URL, APIKey: "k", ModelCode: "one"}, "AAPL", "US", []EvidenceItem{{ID: "src1", Summary: "营收稳定"}})
	if ok {
		t.Fatal("Bull-only success must not report debate success")
	}
}

func TestEnrichTopPicksDebateFailsOverAfterBullOnlySuccess(t *testing.T) {
	var firstCalls, secondCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		var stance string
		if req.Model == "first" {
			if firstCalls.Add(1) > 1 {
				http.Error(w, "upstream unavailable", http.StatusBadGateway)
				return
			}
			stance = "看多"
		} else {
			secondCalls.Add(1)
			stance = "回避"
		}
		content, _ := json.Marshal(map[string]interface{}{"stance": stance, "thesis": "保持审慎 [src1]", "citedSources": []string{"src1"}, "confidence": 80})
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"choices": []map[string]interface{}{{"message": map[string]string{"content": string(content)}}}})
	}))
	defer srv.Close()
	conn := &p12Connector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error, bool) {
		if strings.Contains(q, "FROM ai_models") {
			return &stockPickP5Rows{cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"}, rows: [][]driver.Value{
				{int64(1), srv.URL, "k", "first", .2, "market"},
				{int64(2), srv.URL, "k", "second", .2, "market"},
			}}, nil, true
		}
		return nil, nil, false
	}}
	db := sql.OpenDB(conn)
	defer db.Close()
	row := map[string]interface{}{"symbol": "AAPL", "pickScore": 80.0, "recommendation": "买入", "metrics": map[string]interface{}{"return20": 2.0, "rsi14": 50.0}}
	(&Service{db: db, llm: llm.NewClientWithHTTP(srv.Client())}).enrichTopPicksWithDebate(context.Background(), "US", []map[string]interface{}{row})
	metrics := row["metrics"].(map[string]interface{})
	debate := metrics["debate"].(DebateResult)
	if firstCalls.Load() != 3 || secondCalls.Load() != 3 || debate.ModelName != "second" || debate.Verdict != "回避" || row["recommendation"] != "观望" || !boolFrom(metrics["debateDowngraded"], false) {
		t.Fatalf("must fail over and apply second model risk verdict: first=%d second=%d row=%v debate=%+v", firstCalls.Load(), secondCalls.Load(), row, debate)
	}
}

func TestApplyDebateRecommendationDowngradesAndAnnotates(t *testing.T) {
	cases := []struct {
		name, verdict, rec, want string
		highRisk                 bool
	}{
		{"avoid", "AVOID", "关注", "观望", false},
		{"bearish hint", "不建议买入", "买入", "关注", false},
		{"validation risk", "中性", "买入", "关注", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := map[string]interface{}{"recommendation": tc.rec, "riskWarning": "原风险"}
			metrics := map[string]interface{}{}
			result := DebateResult{Verdict: tc.verdict, CitationValid: !tc.highRisk, NumberCheckPassed: !tc.highRisk}
			if tc.highRisk {
				result.HallucinationWarnings = []string{"高危数字风险"}
			}
			applyDebateRecommendation(row, metrics, result)
			if stringFrom(row["recommendation"]) != tc.want || !boolFrom(metrics["debateDowngraded"], false) || stringFrom(metrics["debateRiskNote"]) == "" || !strings.Contains(stringFrom(row["riskWarning"]), "原风险；") {
				t.Fatalf("expected annotated downgrade to %s, row=%v metrics=%v", tc.want, row, metrics)
			}
		})
	}
}

func TestDebateNumberCheckStripsISODatesAndOnlyScalesPercentAndInjectsSystemGuard(t *testing.T) {
	evs := []EvidenceItem{
		{ID: "src1", Source: "XBRL 2026-09-30", Summary: "0700.HK 营业利润率 0.25，ROE 15.0"},
	}
	// ISO date & HK ticker must not trigger false positives; 25% matches 0.25 because it has %
	citOK, numOK, warns := ValidateDebateCitationsAndNumbers(evs, "截至 2026-09-30，0700.HK 营业利润率达 25% [src1]。", []string{"src1"})
	if !citOK || !numOK || len(warns) != 0 {
		t.Fatalf("expected ISO date/ticker ignored and 25%% matched to 0.25, got cit=%v num=%v warns=%v", citOK, numOK, warns)
	}
	// Non-percent 25 must NOT falsely match 0.25 via *100 scaling!
	_, numOK2, _ := ValidateDebateCitationsAndNumbers(evs, "目标价 25 美元 [src1]。", []string{"src1"})
	if numOK2 {
		t.Fatal("non-percent 25 must not match 0.25 via *100 scaling")
	}

	// Verify systemGuard is injected into askRole system prompt
	var sawGuard atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, m := range body.Messages {
			if m.Role == "system" && strings.Contains(m.Content, "<<<UNTRUSTED_SEC_FILING_") {
				sawGuard.Store(true)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{"message": map[string]string{"content": `{"stance":"中性","thesis":"保持观察 [src1]","citedSources":["src1"],"confidence":65}`}}},
		})
	}))
	defer srv.Close()
	_, ok := runBullBearRiskDebateWithStatus(context.Background(), llm.NewClientWithHTTP(srv.Client()), aiModelRow{
		BaseURL: srv.URL, APIKey: "k", ModelCode: "m",
	}, "0700.HK", "HK", evs)
	if !ok || !sawGuard.Load() {
		t.Fatalf("expected debate askRole to inject systemGuard, ok=%v sawGuard=%v", ok, sawGuard.Load())
	}
}
