package quantfactor

import (
	"math"
	"testing"
	"time"
)

func TestConstructPortfolioCorrDedupIndustryCapAndRiskParity(t *testing.T) {
	baseRet := make([]float64, 60)
	altRet1 := make([]float64, 60)
	altRet2 := make([]float64, 60)
	altRet3 := make([]float64, 60)
	for i := range baseRet {
		baseRet[i] = 0.01 * math.Sin(float64(i)*0.5)
		altRet1[i] = 0.01 * math.Cos(float64(i)*0.3)
		altRet2[i] = 0.01 * math.Sin(float64(i)*0.9+1.0)
		altRet3[i] = 0.01 * math.Cos(float64(i)*1.1+0.5)
	}
	// AAPL_CLONE 与 AAPL 近 60 日收益完全同构（corr = 1.0 > 0.75），应被去重后延/降权
	cands := []PortfolioCandidate{
		{Symbol: "AAPL", Market: "US", Industry: "Tech", Score: 92, Volatility: 0.40, Returns: baseRet},
		{Symbol: "AAPL_CLONE", Market: "US", Industry: "Tech", Score: 91, Volatility: 0.40, Returns: baseRet},
		{Symbol: "JPM", Market: "US", Industry: "Finance", Score: 85, Volatility: 0.20, Returns: altRet1},
		{Symbol: "XOM", Market: "US", Industry: "Energy", Score: 83, Volatility: 0.22, Returns: altRet2},
		{Symbol: "UNH", Market: "US", Industry: "Healthcare", Score: 81, Volatility: 0.18, Returns: altRet3},
	}

	res := ConstructPortfolio(cands, PortfolioOptions{
		MaxPicks:          4,
		CorrThreshold:     0.75,
		MaxIndustryCount:  2,
		MaxIndustryWeight: 0.35,
		MinSingleWeight:   0.05,
		MaxSingleWeight:   0.35,
		GrossExposure:     0.70,
	})
	if len(res.Allocations) != 4 {
		t.Fatalf("expected 4 allocations, got %d", len(res.Allocations))
	}
	if _, leaked := res.BySymbol["AAPL_CLONE"]; leaked {
		t.Fatalf("expected highly correlated AAPL_CLONE to be deferred outside top-4, got %+v", res.Allocations)
	}
	if math.Abs(res.GrossExposure-0.70) > 0.01 {
		t.Fatalf("expected GrossExposure near 0.70, got %.4f", res.GrossExposure)
	}
	// Risk Parity：低波 UNH (0.18) 权重大于高波 AAPL (0.40)
	if res.BySymbol["UNH"].TargetWeight <= res.BySymbol["AAPL"].TargetWeight {
		t.Fatalf("expected Risk Parity to weight low-vol UNH higher than high-vol AAPL: UNH=%.4f AAPL=%.4f",
			res.BySymbol["UNH"].TargetWeight, res.BySymbol["AAPL"].TargetWeight)
	}
	if res.MaxIndustryShare > 0.36 {
		t.Fatalf("expected max industry share <= 0.35, got %.4f", res.MaxIndustryShare)
	}
}

func TestDatedCorrelationAlignsCommonTradingDates(t *testing.T) {
	a := make([]DatedReturn, 20)
	b := make([]DatedReturn, 20)
	for i := range a {
		a[i] = DatedReturn{Date: time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), Ret: float64(i)}
		b[i] = DatedReturn{Date: time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), Ret: float64(i)}
	}
	// Shifted slice ordering/extra dates must not shift the paired observations.
	b = append([]DatedReturn{{Date: "2025-12-31", Ret: 900}}, b...)
	corr, ok := datedCorrelation(a, b)
	if !ok || math.Abs(corr-1) > 1e-9 {
		t.Fatalf("expected date-aligned correlation 1, got %.4f (ok=%v)", corr, ok)
	}
	if _, ok := datedCorrelation(a[:14], b); ok {
		t.Fatal("expected insufficient common-date sample to be rejected")
	}
}

func TestDatedCorrelationNormalizesDatesAndDeduplicatesA(t *testing.T) {
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	a, b := make([]DatedReturn, 0, 15), make([]DatedReturn, 0, 15)
	for i := 0; i < 15; i++ {
		date := base.AddDate(0, 0, i).Format("2006-01-02")
		a = append(a, DatedReturn{Date: "  " + date + "T00:00:00Z ", Ret: float64(i)})
		b = append(b, DatedReturn{Date: date, Ret: float64(i)})
	}
	corr, ok := datedCorrelation(a, b)
	if !ok || math.Abs(corr-1) > 1e-9 {
		t.Fatalf("trimmed YYYY-MM-DD dates should align, got %.4f (ok=%v)", corr, ok)
	}

	// 重复 a 日期不能把 14 个共同交易日扩充成满足门槛的 15 个样本。
	a = a[:14]
	for i := 0; i < 10; i++ {
		a = append(a, a[0])
	}
	if _, ok := datedCorrelation(a, b); ok {
		t.Fatal("duplicate dates in a must not inflate the common-date sample count")
	}
}

func TestConstructPortfolioUsesDatedReturnsForDedupAndAverageCorrelation(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dated := make([]DatedReturn, 20)
	for i := range dated {
		dated[i] = DatedReturn{Date: base.AddDate(0, 0, i).Format("2006-01-02"), Ret: math.Sin(float64(i) * .4)}
	}
	cands := []PortfolioCandidate{
		{Symbol: "A", Score: 90, Returns: make([]float64, 20), DatedReturns: dated},
		{Symbol: "B", Score: 80, Returns: alternatingReturns(20), DatedReturns: append([]DatedReturn(nil), dated...)},
	}
	res := ConstructPortfolio(cands, PortfolioOptions{MaxPicks: 2, CorrThreshold: .75, GrossExposure: 1})
	if len(res.Allocations) != 2 || !res.BySymbol["B"].CorrPenalized {
		t.Fatalf("dated returns should drive correlation deduplication: %+v", res)
	}
	if math.Abs(res.AvgPairwiseCorr-1) > .001 {
		t.Fatalf("average pairwise correlation should use date-aligned returns, got %.4f", res.AvgPairwiseCorr)
	}
}

func TestConstructPortfolioFallsBackToUndatedReturns(t *testing.T) {
	a := make([]float64, 20)
	b := make([]float64, 20)
	for i := range a {
		a[i] = math.Sin(float64(i) * .3)
		b[i] = a[i]
	}
	res := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "A", Score: 2, Returns: a},
		{Symbol: "B", Score: 1, Returns: b},
	}, PortfolioOptions{MaxPicks: 2, CorrThreshold: .75})
	if len(res.Allocations) != 2 || !res.BySymbol["B"].CorrPenalized || math.Abs(res.AvgPairwiseCorr-1) > .001 {
		t.Fatalf("empty DatedReturns must retain Returns compatibility: %+v", res)
	}
}

func alternatingReturns(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.Cos(float64(i) * .73)
	}
	return out
}
