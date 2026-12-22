package heatsnap

import (
	"math"
	"testing"
)

func TestPhase4FiveDimensionHeatAndRegimes(t *testing.T) {
	weights := map[string]float64{"breadth": 0.25, "activity": 0.20, "momentum": 0.20, "strength": 0.20, "structure": 0.15}
	components := map[string]float64{"breadth": 80, "activity": 60, "momentum": 50, "strength": 70, "structure": 40}
	if got := calcHeatScore(components, weights); math.Abs(got-62) > 1e-9 {
		t.Fatalf("heat=%v", got)
	}
	for _, tc := range []struct {
		pct  float64
		want string
	}{{5, "冰点"}, {20, "偏冷"}, {50, "中性"}, {80, "活跃"}, {95, "过热"}} {
		if got := classifyHeatRegime(tc.pct); got != tc.want {
			t.Errorf("%v => %s", tc.pct, got)
		}
	}
}

func TestPhase4SectorRPSHHIAndMainline(t *testing.T) {
	cap1, cap2 := 100.0, 300.0
	rows := []*Row{{Symbol: "A", Industry: "AI", Volume: 10, Turnover: 90, ChangePct: 4, Limit: 1, MarketCap: &cap1}, {Symbol: "B", Industry: "AI", Volume: 10, Turnover: 10, ChangePct: -2, MarketCap: &cap2}}
	dailies := buildSectorDailies(rows)
	if len(dailies) != 1 {
		t.Fatalf("sectors=%+v", dailies)
	}
	d := dailies[0]
	if d.stockCount != 2 || d.upCount != 1 || d.limitUp != 1 {
		t.Fatalf("counts=%+v", d)
	}
	if math.Abs(d.hhi-0.82) > 1e-9 {
		t.Fatalf("HHI=%v", d.hhi)
	}
	if math.Abs(d.capWeighted-(-0.5)) > 1e-9 {
		t.Fatalf("cap weighted=%v", d.capWeighted)
	}
	if got := sectorRPS([]float64{10, 10}, 2); math.Abs(got-21) > 1e-9 {
		t.Fatalf("RPS raw=%v", got)
	}
	penalized := sectorMainlineScore(80, 60, 0.4, 70, 0.5)
	if math.Abs(penalized-50) > 1e-9 {
		t.Fatalf("mainline=%v", penalized)
	}
}
