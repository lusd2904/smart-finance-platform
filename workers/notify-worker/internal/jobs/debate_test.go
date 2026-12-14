package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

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
