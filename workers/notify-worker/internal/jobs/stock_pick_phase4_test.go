package jobs

import (
	"math"
	"testing"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

func TestPickP4WeightedRRFAndConsensus(t *testing.T) {
	heat := make([]market.Candidate, 40)
	for i := range heat {
		heat[i] = market.Candidate{Symbol: string(rune('A' + i)), Market: "US"}
	}
	shared := market.Candidate{Symbol: "SHARED", Market: "US"}
	got, meta := pickP4WeightedRRF(map[string][]market.Candidate{"heat": heat, "ml": {shared}, "fundamental": {shared}, "catalyst": {shared}}, 140)
	if len(got) < 35 {
		t.Fatalf("heat reserve missing: %d", len(got))
	}
	if len(meta[pickSymbolKey("US", "SHARED")].Channels) != 3 {
		t.Fatalf("expected 3 channel resonance: %+v", meta)
	}
	if meta[pickSymbolKey("US", "SHARED")].Score <= 0 {
		t.Fatal("RRF score missing")
	}
}

func TestPickP4ResearchNormalizationAndMultiWeights(t *testing.T) {
	r := pickP4NormalizeResearchRow(24, 4, 3, 5, 2, 0.2, 12)
	if r.TotalScore != 80 || r.Valuation != 80 || r.Growth != 60 || r.Quality != 70 || r.Upside != 20 {
		t.Fatalf("unexpected normalized research row: %+v", r)
	}
	if !pickP4HasMultiSourceWeights(map[string]float64{"trend": .7, "fundamental": .1, "sentiment": .1, "sectorFlow": .1}) {
		t.Fatal("multi-source dimensions not detected")
	}
}

func TestPickP4DecideSignalUsesFinalBlendedScore(t *testing.T) {
	score := factor.Score{Total: 20, TrendDirection: "up", RiskLevel: "low", Tags: []string{"blend"}}
	if got := pickP4DecideAfterBlend(score, 75); got.Signal != "BUY" {
		t.Fatalf("final fused score should drive signal: %+v", got)
	}
	if got := pickP4DecideAfterBlend(score, 45); got.Signal != "HOLD" {
		t.Fatalf("lower final score should not keep pre-ML buy: %+v", got)
	}
}

func TestPickP4ATRAndSectorOverlay(t *testing.T) {
	levels := pickP4ATRLevels(100, 2, -5, 4, factor.RegimeState{Regime: factor.RegimeLowVolTrend})
	if floatFrom(levels["atrStopLoss"]) >= 100 || floatFrom(levels["atrTakeProfit1"]) <= 100 || floatFrom(levels["rr20"]) <= 0 {
		t.Fatalf("bad ATR levels: %+v", levels)
	}
	bull := pickP4SectorOverlay("Tech", 4, 1, .8, 2, factor.RegimeState{})
	bear := pickP4SectorOverlay("Tech", 4, 1, .8, 2, factor.RegimeState{Regime: factor.RegimeBear})
	if math.Abs(bull) > 3.5 || math.Abs(bear) > 3.5 || math.Abs(bull) <= math.Abs(bear) {
		t.Fatalf("overlay clamp/regime mismatch: bull=%v bear=%v", bull, bear)
	}
}

func TestPickP4AttributionHasBoundedDrivers(t *testing.T) {
	score := factor.Score{Trend: 15, Momentum: 9, Breakout: 7, Volatility: -12, Reversion: -4, Liquidity: -2}
	got := pickP4Attribution(score)
	if len(got["positive"].([]map[string]interface{})) != 3 || len(got["negative"].([]map[string]interface{})) != 2 {
		t.Fatalf("unexpected attribution: %+v", got)
	}
}

func TestPickP4RescaleRespectsExplicitCapAndIndustryCap(t *testing.T) {
	rows := []map[string]interface{}{
		{"recommendation": "买入", "industry": "Tech", "metrics": map[string]interface{}{"targetWeight": 0.22, "maxTargetWeightCap": 0.12}},
		{"recommendation": "关注", "industry": "Tech", "metrics": map[string]interface{}{"targetWeight": 0.22}},
		{"recommendation": "关注", "industry": "Tech", "metrics": map[string]interface{}{"targetWeight": 0.22}},
		{"recommendation": "关注", "industry": "Health", "metrics": map[string]interface{}{"targetWeight": 0.20}},
		{"recommendation": "观望", "industry": "Finance", "metrics": map[string]interface{}{"targetWeight": 0.14}},
	}
	rescalePickWeights(rows, 0.85)
	w0 := floatFrom(rows[0]["metrics"].(map[string]interface{})["targetWeight"])
	w1 := floatFrom(rows[1]["metrics"].(map[string]interface{})["targetWeight"])
	w2 := floatFrom(rows[2]["metrics"].(map[string]interface{})["targetWeight"])
	w3 := floatFrom(rows[3]["metrics"].(map[string]interface{})["targetWeight"])
	w4 := floatFrom(rows[4]["metrics"].(map[string]interface{})["targetWeight"])
	if w0 > 0.1201 {
		t.Fatalf("explicit cap violated: %.4f", w0)
	}
	if w0+w1+w2 > 0.3501 {
		t.Fatalf("industry cap violated: %.4f", w0+w1+w2)
	}
	if w3 > 0.2501 || w4 != 0 {
		t.Fatalf("single cap or downgrade failed: w3=%.4f w4=%.4f", w3, w4)
	}
}
