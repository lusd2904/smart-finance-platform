package store

import (
	"math"
	"testing"
	"time"
)

func TestBuildSplitSegmentsAdvancesLoEvenWhenSegmentEmpty(t *testing.T) {
	segs := buildSplitSegments([]splitEv{
		{Ex: "2022-08-25", Ratio: 20},
		{Ex: "2020-08-31", Ratio: 4},
	})
	if len(segs) != 2 {
		t.Fatalf("len=%d", len(segs))
	}
	if segs[0].Lo != "" || segs[0].Hi != "2020-08-31" || segs[0].Factor != 80 {
		t.Fatalf("seg0=%+v want ['', '2020-08-31', 80]", segs[0])
	}
	if segs[1].Lo != "2020-08-31" || segs[1].Hi != "2022-08-25" || segs[1].Factor != 20 {
		t.Fatalf("seg1=%+v want ['2020-08-31', '2022-08-25', 20]", segs[1])
	}
}

func TestSortSplitCandidatesLiquidityOrderPreventsStarvation(t *testing.T) {
	syms := []string{"AAAA", "BBBB", "TSLA", "NVDA", "MANU"}
	cand := map[string][]string{
		"AAAA": {"cliff"},
		"BBBB": {"cliff"},
		"TSLA": {"cliff"},
		"NVDA": {"sa_list"},
		"MANU": {"manual"},
	}
	liq := map[string]float64{
		"AAAA": 1e4,
		"BBBB": 2e4,
		"TSLA": 5e9,
		"NVDA": 9e9,
		"MANU": 1e3,
	}
	sortSplitCandidates(syms, cand, liq)
	want := []string{"MANU", "NVDA", "TSLA", "BBBB", "AAAA"}
	for i, w := range want {
		if syms[i] != w {
			t.Fatalf("order=%v want %v", syms, want)
		}
	}
}

func TestComputeAdjFactorRows(t *testing.T) {
	evs := []splitEv{
		{Ex: "2020-08-31", Ratio: 4},
		{Ex: "2022-08-25", Ratio: 20},
	}
	rows := computeAdjFactorRows("US", "TSLA", []string{"2020-08-28", "2020-08-31", "2022-08-25"}, evs)
	if len(rows) != 3 {
		t.Fatalf("len=%d", len(rows))
	}
	if math.Abs(rows[0].SplitFactor-1.0/80.0) > 1e-12 {
		t.Fatalf("pre-both splits factor=%v want %v", rows[0].SplitFactor, 1.0/80.0)
	}
	if math.Abs(rows[1].SplitFactor-1.0/20.0) > 1e-12 {
		t.Fatalf("between splits factor=%v want %v", rows[1].SplitFactor, 1.0/20.0)
	}
	if rows[2].SplitFactor != 1.0 || rows[2].TotalAdjFactor != 1.0 {
		t.Fatalf("post-split factor=%+v want 1.0", rows[2])
	}
}

func TestIsMarketHolidayCNHKUS(t *testing.T) {
	cases := []struct {
		market string
		date   string
		want   bool
	}{
		{"CN", "2026-10-01", true},
		{"CN", "2026-10-09", false},
		{"HK", "2026-07-01", true},
		{"HK", "2026-07-02", false},
		{"US", "2026-11-26", true},
		{"US", "2026-11-27", false},
	}
	for _, tc := range cases {
		d, _ := time.Parse("2006-01-02", tc.date)
		if got := isMarketHoliday(tc.market, d); got != tc.want {
			t.Fatalf("isMarketHoliday(%s, %s)=%v want %v", tc.market, tc.date, got, tc.want)
		}
	}
}
