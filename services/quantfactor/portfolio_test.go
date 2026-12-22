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
	corr, _, ok := datedCorrelation(a, b)
	if !ok || math.Abs(corr-1) > 1e-9 {
		t.Fatalf("expected date-aligned correlation 1, got %.4f (ok=%v)", corr, ok)
	}
	if _, _, ok := datedCorrelation(a[:14], b); ok {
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
	corr, _, ok := datedCorrelation(a, b)
	if !ok || math.Abs(corr-1) > 1e-9 {
		t.Fatalf("trimmed YYYY-MM-DD dates should align, got %.4f (ok=%v)", corr, ok)
	}

	// 重复 a 日期不能把 14 个共同交易日扩充成满足门槛的 15 个样本。
	a = a[:14]
	for i := 0; i < 10; i++ {
		a = append(a, a[0])
	}
	if _, _, ok := datedCorrelation(a, b); ok {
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

func TestConstructPortfolioRebalanceBufferRetainsBoundaryHolding(t *testing.T) {
	base := PortfolioOptions{MaxPicks: 1, GrossExposure: 1, MinSingleWeight: 0, MaxSingleWeight: 1, RebalanceBuffer: 2}
	res := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: " NEW ", Score: 100},
		{Symbol: " old ", Score: 99},
	}, PortfolioOptions{
		MaxPicks: base.MaxPicks, GrossExposure: base.GrossExposure, MinSingleWeight: base.MinSingleWeight, MaxSingleWeight: base.MaxSingleWeight,
		PriorHoldings: map[string]float64{" old ": 1}, RebalanceBuffer: base.RebalanceBuffer,
	})
	if len(res.Allocations) != 1 || res.Allocations[0].Symbol != " old " || !res.Allocations[0].Retained {
		t.Fatalf("expected prior holding retained, got %+v", res)
	}
	if res.RetainedCount != 1 || res.GrossExposure > 0.3501 || res.TurnoverRate <= 0 {
		t.Fatalf("expected retained count 1 with industry-cap cash reserve, got gross=%.4f count=%d turnover=%.4f", res.GrossExposure, res.RetainedCount, res.TurnoverRate)
	}
}

func TestConstructPortfolioRebalanceBufferAllowsStrongReplacement(t *testing.T) {
	res := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "NEW", Score: 110},
		{Symbol: "OLD", Score: 100},
	}, PortfolioOptions{
		MaxPicks: 1, GrossExposure: 1, MinSingleWeight: 0, MaxSingleWeight: 1,
		PriorHoldings: map[string]float64{"old": 1}, RebalanceBuffer: 2,
	})
	if len(res.Allocations) != 1 || res.Allocations[0].Symbol != "NEW" || res.Allocations[0].Retained {
		t.Fatalf("expected strong new candidate to replace old holding, got %+v", res)
	}
	if res.RetainedCount != 0 || res.TurnoverRate < 0.49 {
		t.Fatalf("expected full replacement turnover, got count=%d turnover=%.4f", res.RetainedCount, res.TurnoverRate)
	}
}

func TestConstructPortfolioPriorHoldingsKeepDiversificationConstraints(t *testing.T) {
	baseRet := make([]float64, 20)
	for i := range baseRet {
		baseRet[i] = math.Sin(float64(i))
	}
	res := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "OLD", Industry: "Tech", Score: 100, Returns: baseRet},
		{Symbol: "CLONE", Industry: "Tech", Score: 99, Returns: baseRet},
		{Symbol: "FIN", Industry: "Finance", Score: 98},
	}, PortfolioOptions{
		MaxPicks: 2, CorrThreshold: .75, MaxIndustryCount: 1, GrossExposure: 1,
		PriorHoldings: map[string]float64{"old": 1}, RebalanceBuffer: 5,
	})
	if len(res.Allocations) != 2 || res.BySymbol["CLONE"].Symbol != "" {
		t.Fatalf("expected correlation/industry constraints to remain active, got %+v", res)
	}
	if res.BySymbol["OLD"].Symbol == "" || res.BySymbol["FIN"].Symbol == "" {
		t.Fatalf("expected retained old and diversified finance holdings, got %+v", res)
	}
}

func TestConstructPortfolioNoPriorHoldingsPreservesLegacyBehavior(t *testing.T) {
	cands := []PortfolioCandidate{{Symbol: "A", Score: 2}, {Symbol: "B", Score: 1}}
	legacy := ConstructPortfolio(cands, PortfolioOptions{MaxPicks: 1, GrossExposure: 1})
	zero := ConstructPortfolio(cands, PortfolioOptions{MaxPicks: 1, GrossExposure: 1, RebalanceBuffer: 3, TurnoverPenalty: 4})
	if len(legacy.Allocations) != len(zero.Allocations) || legacy.Allocations[0].Symbol != zero.Allocations[0].Symbol || zero.TurnoverRate != 0 || zero.RetainedCount != 0 {
		t.Fatalf("zero prior holdings must preserve legacy behavior: legacy=%+v zero=%+v", legacy, zero)
	}
}

func TestConstructPortfolioTailRiskParityPrefersPositiveSkew(t *testing.T) {
	positiveSkew := make([]float64, 20)
	leftTail := make([]float64, 20)
	positiveSkew[0], positiveSkew[1] = -0.01, 0.034
	leftTail[0], leftTail[1] = -0.034, 0.01
	res := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "POS", Score: 2, Returns: positiveSkew},
		{Symbol: "LEFT", Score: 1, Returns: leftTail},
	}, PortfolioOptions{
		MaxPicks: 2, MinSingleWeight: 0, MaxSingleWeight: 1, MaxIndustryWeight: 1, GrossExposure: 1,
	})
	pos, left := res.BySymbol["POS"], res.BySymbol["LEFT"]
	if pos.DownsideVol >= left.DownsideVol || pos.CVaR95 >= left.CVaR95 {
		t.Fatalf("expected positive-skew stock to have lower tail risk: pos=%+v left=%+v", pos, left)
	}
	if pos.TargetWeight <= left.TargetWeight {
		t.Fatalf("expected positive-skew stock to receive higher weight: pos=%.4f left=%.4f", pos.TargetWeight, left.TargetWeight)
	}
	if res.AvgCVaR95 <= 0 {
		t.Fatalf("expected positive average CVaR, got %.4f", res.AvgCVaR95)
	}
}

func TestCandidateCorrelationSampleAdaptiveShrinkage(t *testing.T) {
	x, z := make([]float64, 15), make([]float64, 15)
	for i := range x {
		angle := 2 * math.Pi * float64(i) / 15
		x[i] = math.Cos(angle)
		z[i] = math.Sin(angle)
	}
	makeReturns := func(rho float64) []float64 {
		y := make([]float64, len(x))
		for i := range y {
			y[i] = rho*x[i] + math.Sqrt(1-rho*rho)*z[i]
		}
		return y
	}
	crossA := PortfolioCandidate{Industry: "Tech", Returns: x}
	crossB := PortfolioCandidate{Industry: "Energy", Returns: makeReturns(0.78)}
	shrunk, ok := candidateCorrelation(crossA, crossB)
	if !ok || shrunk >= 0.75 {
		t.Fatalf("expected cross-industry 0.78 correlation to shrink below threshold, got %.4f (ok=%v)", shrunk, ok)
	}
	res := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "A", Industry: "Tech", Score: 2, Returns: x},
		{Symbol: "B", Industry: "Energy", Score: 1, Returns: makeReturns(0.78)},
	}, PortfolioOptions{MaxPicks: 2, CorrThreshold: .75, MaxIndustryWeight: 1, MinSingleWeight: 0, MaxSingleWeight: 1})
	if res.BySymbol["B"].CorrPenalized {
		t.Fatalf("cross-industry shrunk correlation should not be penalized: %+v", res.BySymbol["B"])
	}
	peer := PortfolioCandidate{Industry: "Tech", Returns: makeReturns(0.98)}
	peerCorr, ok := candidateCorrelation(crossA, peer)
	if !ok || peerCorr <= 0.75 {
		t.Fatalf("expected same-industry near-synchronous correlation to remain penalized, got %.4f (ok=%v)", peerCorr, ok)
	}
	peerRes := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "A", Industry: "Tech", Score: 2, Returns: x},
		{Symbol: "PEER", Industry: "Tech", Score: 1, Returns: makeReturns(0.98)},
	}, PortfolioOptions{MaxPicks: 2, CorrThreshold: .75, MaxIndustryWeight: 1, MinSingleWeight: 0, MaxSingleWeight: 1})
	if !peerRes.BySymbol["PEER"].CorrPenalized {
		t.Fatalf("same-industry near-synchronous candidate should be marked penalized: %+v", peerRes.BySymbol["PEER"])
	}
}

func TestConstructPortfolioCandidateMaxWeightCap(t *testing.T) {
	cands := make([]PortfolioCandidate, 0, 6)
	for i := 0; i < 6; i++ {
		maxWeight := 0.0
		if i == 0 {
			maxWeight = 0.12
		}
		cands = append(cands, PortfolioCandidate{
			Symbol: string(rune('A' + i)), Industry: string(rune('A' + i)), Score: float64(10 - i), MaxWeight: maxWeight,
		})
	}
	res := ConstructPortfolio(cands, PortfolioOptions{
		MaxPicks: 6, MinSingleWeight: 0, MaxSingleWeight: 0.40, MaxIndustryWeight: 1, GrossExposure: 1,
	})
	if got := res.BySymbol["A"].TargetWeight; got > 0.1200001 {
		t.Fatalf("candidate MaxWeight must be strict, got %.6f", got)
	}
	var total float64
	for _, alloc := range res.Allocations {
		total += alloc.TargetWeight
	}
	if math.Abs(total-1) > 1e-9 || math.Abs(res.GrossExposure-1) > 1e-9 {
		t.Fatalf("expected weights to sum exactly to GrossExposure, total=%.10f gross=%.10f", total, res.GrossExposure)
	}
}

func alternatingReturns(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.Cos(float64(i) * .73)
	}
	return out
}
