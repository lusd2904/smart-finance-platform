package factorqc

import (
	"math"
	"testing"
)

func TestMarketCapAtUsesPointInTimeAndLegacyFallback(t *testing.T) {
	p := Panel{MarketCap: []float64{900}, MarketCaps: [][]float64{{100}, {200}}}
	if got := marketCapAt(p, 0, 0); got != 100 {
		t.Fatalf("first date cap=%v", got)
	}
	if got := marketCapAt(p, 1, 0); got != 200 {
		t.Fatalf("second date cap=%v", got)
	}
	if got := marketCapAt(p, 2, 0); got != 900 {
		t.Fatalf("legacy fallback cap=%v", got)
	}
}

func TestFactorTurnoverUsesSymmetricPHorizonOverlap(t *testing.T) {
	rows := make([][]float64, 6)
	for i := range rows {
		rows[i] = make([]float64, 10)
		for j := range rows[i] {
			rows[i][j] = float64(j)
		}
	}
	for j := range rows[5] {
		rows[5][j] = float64(9 - j)
	}
	got := factorTurnover(rows, 5, 5)
	if got == nil || math.Abs(*got-1) > 1e-9 {
		t.Fatalf("symmetric p-horizon turnover=%v, want 1", got)
	}
}

func TestDailyICPreservesDateSlotsAndEWMA(t *testing.T) {
	factor := [][]float64{{1, 2, 3, 4, 5, 6, 7, 8}, {1, 2, 3, 4, 5, 6, 7, 8}, {1, 2, 3, 4, 5, 6, 7, 8}}
	fwd := [][]float64{{1, 2, 3, 4, 5, 6, 7, 8}, {1, 1, 1, 1, 1, 1, 1, 1}, {8, 7, 6, 5, 4, 3, 2, 1}}
	ics := DailyIC(factor, fwd)
	if len(ics) != 3 || !math.IsNaN(ics[1]) {
		t.Fatalf("IC slots=%v", ics)
	}
	if ewmaICIR([]float64{0.1, 0.2, 0.3}, 20) == nil {
		t.Fatal("expected finite EWMA ICIR")
	}
}

func TestEvaluatePruningSkipsOverlappingHistory(t *testing.T) {
	zero := 0.0
	weak := func(date string) HistoryPoint { return HistoryPoint{AsOf: date, ICMean: &zero} }
	item := Item{FactorKey: "alpha101", HorizonRow: HorizonRow{Horizon: 1, ICMean: &zero, SampleDates: 30}}
	history := map[string][]HistoryPoint{"alpha101|1": {weak("2026-12-01"), weak("2026-12-02"), weak("2026-12-03")}}
	got := EvaluatePruning([]Item{item}, "2026-12-04", history)
	if len(got) != 1 || got[0].FailStreak != 1 {
		t.Fatalf("overlapping observations counted: %+v", got)
	}
}
