package heatsnap

import (
	"math"
	"testing"
)

func f64p(v float64) *float64 { return &v }

func TestIntradayVolumeProgressUShapedCurve(t *testing.T) {
	if got := intradayVolumeProgress(0); got != 0.18 {
		t.Fatalf("progress=0 want 0.18 floor, got %v", got)
	}
	if got := intradayVolumeProgress(0.05); got != 0.18 {
		t.Fatalf("early open progress=0.05 want 0.18 floor, got %v", got)
	}
	mid := intradayVolumeProgress(0.5)
	wantMid := math.Pow(0.5, 0.72)
	if math.Abs(mid-wantMid) > 1e-9 || mid <= 0.5 {
		t.Fatalf("midday progress=0.5 want concave %v (>0.5), got %v", wantMid, mid)
	}
	if got := intradayVolumeProgress(1.0); got != 1.0 {
		t.Fatalf("close progress=1 want 1, got %v", got)
	}
}

func TestPctRankAverageTieHandling(t *testing.T) {
	// Sorted values: [10 (idx 0), 20 (idx 1), 20 (idx 2), 30 (idx 3)]
	// Tied indices 1 and 2 must both receive average rank (1+2)/2 / 3 = 0.5
	ranks := pctRank([]float64{20, 10, 30, 20})
	if len(ranks) != 4 {
		t.Fatalf("len=%d", len(ranks))
	}
	if ranks[0] != 0.5 || ranks[3] != 0.5 {
		t.Fatalf("tied values must share exact midpoint 0.5 (no order bias): %v", ranks)
	}
	if ranks[1] != 0 || ranks[2] != 1 {
		t.Fatalf("expected min=0, max=1, got %v", ranks)
	}
}

func TestScoreRowsMissingIndicatorsRenormalizesWeightsNoOrderBias(t *testing.T) {
	// Two identical-turnover / change rows ("AAA" vs "ZZZ") with missing TurnoverRate
	// and VolumeRatio (nil): both must tie identically and not be penalized by nil=0.
	rows := []*Row{
		{Symbol: "AAA", Turnover: 1e9, ChangePct: 5.0},
		{Symbol: "ZZZ", Turnover: 1e9, ChangePct: 5.0},
		{Symbol: "MID", Turnover: 6e8, ChangePct: 2.0, TurnoverRate: f64p(4.0), VolumeRatio: f64p(3.0)},
		{Symbol: "LOW", Turnover: 5e8, ChangePct: 1.0, TurnoverRate: f64p(2.0), VolumeRatio: f64p(1.5)},
	}
	scoreRows(rows)
	if rows[0].Heat != rows[1].Heat {
		t.Fatalf("tied rows with missing indicators must get identical score (no alphabetical bias): %v vs %v", rows[0].Heat, rows[1].Heat)
	}
	// AAA and ZZZ tie at top on Turnover and |ChangePct|: avg rank (2+3)/2 / 3 = 5/6 -> 83.3
	wantTop := math.Round((5.0/6.0)*1000) / 10
	if math.Abs(rows[0].Heat-wantTop) > 0.1 {
		t.Fatalf("expected renormalized score ~%v (not penalized by nil=0), got %v", wantTop, rows[0].Heat)
	}
	if rows[3].Heat != 0 {
		t.Fatalf("lowest row across all present dims should get 0, got %v", rows[3].Heat)
	}
}
