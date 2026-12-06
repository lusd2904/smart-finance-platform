package quantfactor

import (
	"math"
	"testing"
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
