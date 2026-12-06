package jobs

import (
	"context"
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
	res := RunBullBearRiskDebate(context.Background(), client, aiModelRow{
		BaseURL: srv.URL, APIKey: "k", ModelCode: "mock-m", Temperature: 0.2,
	}, "AAPL", "US", evs)

	if !res.CitationValid || res.NumberCheckPassed {
		t.Fatalf("expected CitationValid=true and NumberCheckPassed=false for fabricated 888.8%%, got %+v", res)
	}
	if res.Confidence > 45 || len(res.HallucinationWarnings) == 0 || !strings.Contains(strings.Join(res.HallucinationWarnings, "|"), "888.8") {
		t.Fatalf("expected fail-closed confidence downgrade <= 45 and warning for 888.8, got %+v", res)
	}
}
