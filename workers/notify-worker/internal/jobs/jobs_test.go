package jobs

import (
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/newscollect"
)

func TestSourceReportsPreserveSkipAndError(t *testing.T) {
	out := sourceReports([]newscollect.SourceResult{
		{Source: "eastmoney", Fetched: 2},
		{Source: "x_monitor", Skipped: "ingest-only"},
		{Source: "ths", Error: "http 503"},
	})
	if len(out) != 3 {
		t.Fatalf("len=%d", len(out))
	}
	if out[1]["skipped"] != "ingest-only" {
		t.Fatalf("x_monitor skip lost: %v", out[1])
	}
	if out[2]["error"] != "http 503" {
		t.Fatalf("ths error lost: %v", out[2])
	}
}

func TestShouldAnalyzeFromPayloadDefaultsTrue(t *testing.T) {
	if !shouldAnalyzeFromPayload(nil) {
		t.Fatal("nil payload should analyze")
	}
	if !shouldAnalyzeFromPayload(map[string]interface{}{}) {
		t.Fatal("omitted analyze should analyze (job 100 empty job_kwargs)")
	}
	if !shouldAnalyzeFromPayload(map[string]interface{}{"analyze": nil}) {
		t.Fatal("null analyze should analyze")
	}
	if !shouldAnalyzeFromPayload(map[string]interface{}{"analyze": true}) {
		t.Fatal("explicit true should analyze")
	}
	if !shouldAnalyzeFromPayload(map[string]interface{}{"analyze": "true"}) {
		t.Fatal("string true should analyze")
	}
	if shouldAnalyzeFromPayload(map[string]interface{}{"analyze": false}) {
		t.Fatal("explicit false is collect-only")
	}
	if shouldAnalyzeFromPayload(map[string]interface{}{"analyze": "false"}) {
		t.Fatal("string false is collect-only")
	}
}

func TestShouldTryNextSentimentModel(t *testing.T) {
	cases := []struct {
		code int
		next bool
	}{
		{401, true},
		{402, true},
		{403, true},
		{408, true},
		{502, true},
		{503, true},
		{504, true},
		{524, true},
		{529, true},
		{429, false},
		{400, false},
		{404, false},
		{500, true},
		{200, false},
		{0, true},
	}
	for _, tc := range cases {
		if got := shouldTryNextSentimentModel(tc.code); got != tc.next {
			t.Fatalf("code %d: got %v want %v", tc.code, got, tc.next)
		}
	}
}

func TestSentimentModelLoopContinuesPast401And402(t *testing.T) {
	codes := []int{401, 402, 200}
	tried := 0
	for _, code := range codes {
		tried++
		if code == 200 {
			break
		}
		if code == 429 || !shouldTryNextSentimentModel(code) {
			t.Fatalf("loop stopped early at %d after %d tries", code, tried)
		}
	}
	if tried != 3 {
		t.Fatalf("tried=%d want 3", tried)
	}
}

func TestSentimentModelLoopStopsOn429(t *testing.T) {
	tried := 0
	for _, code := range []int{429, 200} {
		tried++
		if code == 200 {
			t.Fatal("should not reach the next model after 429")
		}
		if code == 429 || !shouldTryNextSentimentModel(code) {
			break
		}
	}
	if tried != 1 {
		t.Fatalf("tried=%d want 1", tried)
	}
}

func TestOrderSentimentModelsPrefersGrok(t *testing.T) {
	ordered := orderSentimentModels([]aiModelRow{
		{ModelCode: "openai/gpt-4o-mini", Scope: "global"},
		{ModelCode: "x-ai/grok-4.6", Scope: "chat"},
		{ModelCode: "grok-4.6", Scope: "sentiment"},
	})
	if ordered[0].ModelCode != "grok-4.6" {
		t.Fatalf("preferred model should stay first, got %s", ordered[0].ModelCode)
	}
}

func TestFlattenPickAnalysis(t *testing.T) {
	flat := flattenPickAnalysis(map[string]interface{}{
		"ok": true, "symbol": "AAPL", "market": "US", "recommendation": "关注",
		"stance": "偏多", "confidence": 72, "summary": "test",
	})
	if flat["finalDecision"] != "关注" || flat["finalConfidence"] != 72 {
		t.Fatalf("unexpected flat: %v", flat)
	}
}

func TestNormalizeMarketReviewResult(t *testing.T) {
	fallback := map[string]interface{}{"stance": "中性", "score": 50, "title": "fallback"}
	out := normalizeMarketReviewResult(map[string]interface{}{
		"stance": "偏多", "score": 120, "title": "AI title",
	}, fallback)
	if out["stance"] != "偏多" {
		t.Fatalf("expected parsed stance")
	}
	if intFrom(out["score"]) != 100 {
		t.Fatalf("score should clamp to 100, got %v", out["score"])
	}
}

func TestStringSliceFrom(t *testing.T) {
	got := stringSliceFrom([]interface{}{"AAPL", "MSFT"})
	if len(got) != 2 || got[0] != "AAPL" {
		t.Fatalf("unexpected slice: %v", got)
	}
}

func TestCleanSymbolMatchTermsAndFormatNewsReview(t *testing.T) {
	terms := cleanSymbolMatchTerms("00700.HK", "腾讯控股有限公司")
	if len(terms) != 3 || terms[0] != "00700.HK" || terms[1] != "00700" || terms[2] != "腾讯" {
		t.Fatalf("unexpected match terms: %v", terms)
	}
	review := formatSymbolNewsReview(map[string]interface{}{
		"score":     -42.5,
		"newsCount": 7,
		"events":    []map[string]interface{}{{"day": "2026-12-04", "ratio": 3.2}},
		"news":      []map[string]interface{}{{"title": "业绩低于预期引发抛压"}},
	})
	if !strings.Contains(review, "-42.5") || !strings.Contains(review, "3.2倍") || !strings.Contains(review, "业绩低于预期") {
		t.Fatalf("unexpected review summary: %s", review)
	}
}

func TestShortTickerDisallowsBareLike(t *testing.T) {
	if terms := cleanSymbolMatchTerms("A", ""); len(terms) != 0 {
		t.Fatalf("single-letter ticker must produce no bare LIKE terms, got %v", terms)
	}
	if terms := cleanSymbolMatchTerms("AI", "C3.ai"); len(terms) != 1 || terms[0] != "C3.ai" {
		t.Fatalf("short ASCII ticker must not appear as bare term, got %v", terms)
	}
	if terms := cleanSymbolMatchTerms("JD.US", "京东集团"); len(terms) != 1 || terms[0] != "京东" {
		t.Fatalf("short .US ticker must not appear as bare term, got %v", terms)
	}
	if pats := buildSymbolNewsMatchPatterns("A", ""); len(pats) != 0 {
		t.Fatalf("single-letter ticker must produce no LIKE patterns, got %v", pats)
	}
	pats := buildSymbolNewsMatchPatterns("AI", "")
	for _, p := range pats {
		if p == "%AI%" {
			t.Fatalf("bare short ticker LIKE pattern %%AI%% is forbidden: %v", pats)
		}
	}
	if len(pats) == 0 {
		t.Fatalf("expected delimited patterns for 2-3 char ticker AI")
	}
}

func TestNegativeSentimentGuardAIConsistencyAndTieringSkip(t *testing.T) {
	neg60 := -60.0
	if blocked, _ := isNegativeSentimentBlocked(&neg60, 0); !blocked {
		t.Fatal("score <= -50 should trigger negative sentiment block")
	}
	neg25 := -25.0
	if blocked, _ := isNegativeSentimentBlocked(&neg25, 3.5); !blocked {
		t.Fatal("eventRatio >= 3 and score <= -20 should trigger negative sentiment block")
	}
	if blocked, _ := isNegativeSentimentBlocked(&neg25, 1.5); blocked {
		t.Fatal("score -25 without 3x news surge should not block")
	}

	row := map[string]interface{}{
		"symbol":          "TSLA",
		"recommendation":  "买入",
		"stance":          "偏多",
		"operationAdvice": "买入",
		"riskWarning":     "无",
		"pickScore":       85.0,
		"tags":            []string{"动量强"},
	}
	applyAISentimentConsistencyGuard(row, map[string]interface{}{
		"score": -58.0,
	})
	if row["recommendation"] != "观望" || row["stance"] != "中性" || !boolFrom(row["sentimentBlocked"], false) {
		t.Fatalf("AI 买入 should downgrade to 观望/中性 with sentimentBlocked=true, got %+v", row)
	}
	if !strings.Contains(stringFrom(row["riskWarning"]), "-58.0") {
		t.Fatalf("riskWarning should note negative sentiment reason: %v", row["riskWarning"])
	}

	// applyPickTiering must not promote sentimentBlocked item
	picked := []map[string]interface{}{row}
	applyPickTiering(picked, 60)
	if picked[0]["recommendation"] != "观望" {
		t.Fatalf("applyPickTiering should skip sentimentBlocked row, got %v", picked[0]["recommendation"])
	}
}

func TestShouldFailoverLLMAndCrossRoundDeduper(t *testing.T) {
	for _, code := range []int{0, 401, 402, 403, 408, 500, 502, 503, 504, 524, 529} {
		if !shouldFailoverLLM(code) {
			t.Fatalf("shouldFailoverLLM(%d) expected true", code)
		}
	}
	for _, code := range []int{400, 404, 429, 200} {
		if shouldFailoverLLM(code) {
			t.Fatalf("shouldFailoverLLM(%d) expected false", code)
		}
	}

	dedup := newTitleDeduper()
	if dedup.SeenOrAdd("【财联社】美联储宣布维持联邦基金利率区间不变符合市场普遍预期") {
		t.Fatal("initial preheat title should be recorded")
	}
	if !dedup.SeenOrAdd("新浪财经讯：美联储宣布维持联邦基金利率区间不变符合市场预期") {
		t.Fatal("cross-round near-duplicate title should be skipped after preheat")
	}
	if dedup.SeenOrAdd("宁德时代发布新一代高能量密度动力电池方案引发关注") {
		t.Fatal("fresh unrelated title must not be skipped")
	}
}
