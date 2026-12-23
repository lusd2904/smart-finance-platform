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

func TestLedoitWolfCovarianceAlignsCommonDates(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	aDated := make([]DatedReturn, 0, 45)
	bDated := make([]DatedReturn, 0, 45)
	// Add 5 extra leading days to B that do not exist in A.
	for i := -5; i < 0; i++ {
		d := base.AddDate(0, 0, i).Format("2006-01-02")
		bDated = append(bDated, DatedReturn{Date: d, Ret: 0.05 * math.Cos(float64(i)*1.7)})
	}
	for i := 0; i < 45; i++ {
		d := base.AddDate(0, 0, i).Format("2006-01-02")
		r := 0.02 * math.Sin(float64(i)*0.6)
		aDated = append(aDated, DatedReturn{Date: d, Ret: r})
		// Simulate 6 suspended days in B; raw tail slicing would misalign indices completely.
		if i >= 15 && i < 21 {
			continue
		}
		bDated = append(bDated, DatedReturn{Date: d, Ret: r})
	}
	cov := ledoitWolfCovariance([]PortfolioCandidate{
		{Symbol: "A", DatedReturns: aDated},
		{Symbol: "B", DatedReturns: bDated},
	})
	if len(cov) != 2 {
		t.Fatalf("expected 2x2 covariance, got %d", len(cov))
	}
	corr := cov[0][1] / math.Sqrt(cov[0][0]*cov[1][1])
	if corr < 0.85 {
		t.Fatalf("date-aligned Ledoit-Wolf covariance should recover high correlation, got %.4f", corr)
	}
}

func TestConstructPortfolioNoDoubleVolPenaltyAndCorrPenalizedBudget(t *testing.T) {
	// 1. Two uncorrelated, equal-score stocks with 1:2 volatility ratio -> ERC risk parity yields ~2:1 weight ratio
	//    (double 1/sigma penalty would distort ratio to ~2.83:1).
	n := 40
	r1, r2 := make([]float64, n), make([]float64, n)
	for i := 0; i < n; i++ {
		angle := 2 * math.Pi * float64(i) / float64(n)
		r1[i] = 0.01 * math.Cos(angle)
		r2[i] = 0.02 * math.Sin(angle)
	}
	rpRes := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "LOW", Industry: "Tech", Score: 70, Volatility: 0.20, Returns: r1},
		{Symbol: "HIGH", Industry: "Finance", Score: 70, Volatility: 0.40, Returns: r2},
	}, PortfolioOptions{
		MaxPicks: 2, MinSingleWeight: 0, MaxSingleWeight: 1, MaxIndustryWeight: 1, GrossExposure: 1,
	})
	wLow := rpRes.BySymbol["LOW"].TargetWeight
	wHigh := rpRes.BySymbol["HIGH"].TargetWeight
	ratio := wLow / wHigh
	if ratio < 1.75 || ratio > 2.25 {
		t.Fatalf("expected ~2:1 risk-parity weight ratio without double 1/sigma penalty, got %.4f (low=%.4f high=%.4f)", ratio, wLow, wHigh)
	}

	// 2. CorrPenalized must materially reduce budget and final weight of the correlated clone.
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	dA := make([]DatedReturn, 30)
	dC := make([]DatedReturn, 30)
	for i := 0; i < 30; i++ {
		d := base.AddDate(0, 0, i).Format("2006-01-02")
		angle := 2 * math.Pi * float64(i) / 30.0
		dA[i] = DatedReturn{Date: d, Ret: 0.015 * math.Cos(angle)}
		dC[i] = DatedReturn{Date: d, Ret: 0.015 * math.Sin(angle)}
	}
	corrRes := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "A", Industry: "Tech", Score: 80, Volatility: 0.25, DatedReturns: dA},
		{Symbol: "A_DUP", Industry: "Finance", Score: 80, Volatility: 0.25, DatedReturns: append([]DatedReturn(nil), dA...)},
		{Symbol: "C", Industry: "Energy", Score: 80, Volatility: 0.25, DatedReturns: dC},
	}, PortfolioOptions{
		MaxPicks: 3, CorrThreshold: 0.75, MinSingleWeight: 0, MaxSingleWeight: 1, MaxIndustryWeight: 1, GrossExposure: 1,
	})
	if !corrRes.BySymbol["A_DUP"].CorrPenalized || corrRes.CorrPenalizedCnt != 1 {
		t.Fatalf("expected A_DUP marked CorrPenalized, got %+v", corrRes)
	}
	if corrRes.BySymbol["A_DUP"].TargetWeight >= corrRes.BySymbol["A"].TargetWeight*0.90 {
		t.Fatalf("corrPenalized must reduce A_DUP target weight below A: A=%.4f A_DUP=%.4f C=%.4f",
			corrRes.BySymbol["A"].TargetWeight, corrRes.BySymbol["A_DUP"].TargetWeight, corrRes.BySymbol["C"].TargetWeight)
	}
}

func TestConstructPortfolioEmptyIndustryUnifiedConstraints(t *testing.T) {
	cands := []PortfolioCandidate{
		{Symbol: "S1", Industry: "", Score: 90},
		{Symbol: "S2", Industry: "   ", Score: 88},
		{Symbol: "S3", Industry: "unknown", Score: 86},
		{Symbol: "S4", Industry: "--", Score: 84},
		{Symbol: "S5", Industry: "", Score: 82},
	}
	res := ConstructPortfolio(cands, PortfolioOptions{
		MaxPicks: 5, MaxIndustryCount: 3, MaxIndustryWeight: 0.35, MinSingleWeight: 0.05, MaxSingleWeight: 0.25, GrossExposure: 1.0,
	})
	if len(res.Allocations) != 3 {
		t.Fatalf("empty/unknown industries must share MaxIndustryCount=3, got %d allocations", len(res.Allocations))
	}
	if res.GrossExposure > 0.3501 {
		t.Fatalf("empty/unknown industries must share MaxIndustryWeight=0.35, got gross=%.4f", res.GrossExposure)
	}
	if math.Abs(res.MaxIndustryShare-res.GrossExposure) > 1e-3 {
		t.Fatalf("MaxIndustryShare=%.4f should reflect __OTHER__ share %.4f", res.MaxIndustryShare, res.GrossExposure)
	}
}

func TestConstructPortfolioRebalanceBufferCalibration(t *testing.T) {
	// 1. Default 3.0-point buffer when PriorHoldings is supplied on 0-100 scores.
	retained := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "NEW", Industry: "Tech", Score: 82.5},
		{Symbol: "OLD", Industry: "Tech", Score: 80.0},
	}, PortfolioOptions{
		MaxPicks: 1, GrossExposure: 1, MinSingleWeight: 0, MaxSingleWeight: 1, MaxIndustryWeight: 1,
		PriorHoldings: map[string]float64{"OLD": 1},
	})
	if len(retained.Allocations) != 1 || retained.Allocations[0].Symbol != "OLD" || !retained.Allocations[0].Retained {
		t.Fatalf("expected default 3.0-point RebalanceBuffer to retain OLD (80+3 > 82.5), got %+v", retained.Allocations)
	}

	replaced := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "NEW", Industry: "Tech", Score: 84.0},
		{Symbol: "OLD", Industry: "Tech", Score: 80.0},
	}, PortfolioOptions{
		MaxPicks: 1, GrossExposure: 1, MinSingleWeight: 0, MaxSingleWeight: 1, MaxIndustryWeight: 1,
		PriorHoldings: map[string]float64{"OLD": 1},
	})
	if len(replaced.Allocations) != 1 || replaced.Allocations[0].Symbol != "NEW" {
		t.Fatalf("expected +4.0 score lead to overcome default 3.0 buffer, got %+v", replaced.Allocations)
	}

	// 2. Legacy fractional buffer (0.02) auto-calibrates to 2.0 points on 0-100 scores.
	calibrated := ConstructPortfolio([]PortfolioCandidate{
		{Symbol: "NEW", Industry: "Tech", Score: 81.5},
		{Symbol: "OLD", Industry: "Tech", Score: 80.0},
	}, PortfolioOptions{
		MaxPicks: 1, GrossExposure: 1, MinSingleWeight: 0, MaxSingleWeight: 1, MaxIndustryWeight: 1,
		PriorHoldings:   map[string]float64{"OLD": 1},
		RebalanceBuffer: 0.02,
	})
	if len(calibrated.Allocations) != 1 || calibrated.Allocations[0].Symbol != "OLD" {
		t.Fatalf("expected fractional RebalanceBuffer=0.02 calibrated to 2.0 points to retain OLD, got %+v", calibrated.Allocations)
	}
}
