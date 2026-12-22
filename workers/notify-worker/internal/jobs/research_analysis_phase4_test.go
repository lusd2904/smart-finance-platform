package jobs

import "testing"

func TestResearchAnalysisPhase4DebateGrounding(t *testing.T) {
	evs := []EvidenceItem{{ID: "src1", Source: "指标", Summary: "RSI14=58.4，收益率 -18.5%"}}
	cit, nums, warnings := ValidateDebateCitationsAndNumbers(evs, "RSI14=58.4，收益率 -18.5% [src1]", []string{"src1"})
	if !cit || !nums || len(warnings) != 0 {
		t.Fatalf("grounded metric rejected: %v %v %v", cit, nums, warnings)
	}
	_, nums, _ = ValidateDebateCitationsAndNumbers(evs, "收益率 +18.5% [src1]", []string{"src1"})
	if nums {
		t.Fatal("sign reversal must fail")
	}
}

func TestResearchAnalysisPhase4RiskVetoAndPortfolioCorrelation(t *testing.T) {
	row := map[string]interface{}{"recommendation": "买入", "stance": "偏多"}
	(&Service{}).applyHighRiskEventVeto(row, []map[string]interface{}{{"highRisk": true, "sentiment": -1.0, "summary": "重大风险"}})
	if row["stance"] != "偏空" || row["recommendation"] != "观望" {
		t.Fatalf("veto=%v", row)
	}
	if got := watchP4Correlation([]float64{1, 2, 3}, []float64{2, 4, 6}); got < 0.99 {
		t.Fatalf("correlation=%v", got)
	}
}
