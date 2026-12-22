package jobs

import (
	"context"
	"math"
	"testing"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func TestExtractScoreSupportsScalarAndScoreMap(t *testing.T) {
	if got := extractScore(map[string]interface{}{"score": float64(72)}); got != 72 {
		t.Fatalf("scalar score=%v", got)
	}
	if got := extractScore(map[string]interface{}{"score": map[string]interface{}{"total": float64(81)}}); got != 81 {
		t.Fatalf("map score=%v", got)
	}
}

func TestPortfolioDeployableDoesNotDiscountCashTwice(t *testing.T) {
	rets := make([]float64, 45)
	for i := range rets {
		rets[i] = -0.008 - float64(i%2)*0.004
	}
	repo := &Repo{mock: &portfolioOverlayMock{industries: map[string]string{}, barsBySym: map[string][]factor.Bar{
		"^GSPC": mkBarsFromRets(rets), "AAA": mkBarsFromRets(rets),
	}}}
	result := ApplyPortfolioRiskOverlay(context.Background(), repo,
		[]map[string]interface{}{{"symbol": "AAA", "market": "US", "signal": "BUY", "score": float64(80)}},
		nil, 100000, 50000, 0, tradeexec.NewFxRates(), 1)
	if !result.Applied || math.Abs(result.ExposureMultiplier-0.31) > 1e-9 {
		t.Fatalf("unexpected risk overlay: %+v", result)
	}
	target := result.FilteredCands[0]["portfolioTargetUSD"].(float64)
	if math.Abs(target-31000) > 0.01 {
		t.Fatalf("expected continuous regime gross exposure target: $%.2f", target)
	}
}
