package heat

import (
	"math"
	"testing"
)

func TestCNIndexSymbolAndNormalizeWeightsGuard(t *testing.T) {
	if got := MarketMeta["CN"].IndexSymbol; got != "000001.SH" {
		t.Fatalf("CN IndexSymbol=%q want 000001.SH", got)
	}
	neg := NormalizeWeights(map[string]float64{
		"index":           -5,
		"turnover":        math.NaN(),
		"advance_decline": math.Inf(1),
	})
	wantDef := NormalizeWeights(DefaultWeights())
	for k, w := range wantDef {
		if math.Abs(neg[k]-w) > 1e-6 {
			t.Fatalf("expected fallback default weights %+v, got %+v", wantDef, neg)
		}
	}
	partial := NormalizeWeights(map[string]float64{
		"index":           -1,
		"turnover":        3,
		"advance_decline": 1,
	})
	if partial["index"] != 0 || math.Abs(partial["turnover"]-0.75) > 1e-6 || math.Abs(partial["advance_decline"]-0.25) > 1e-6 {
		t.Fatalf("unexpected clamped normalization: %+v", partial)
	}
}
