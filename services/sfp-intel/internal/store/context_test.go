package store

import "testing"

func TestComputeDailyKlineStats(t *testing.T) {
	bars := make([]DailyCloseBar, 0, 25)
	for i := 0; i < 25; i++ {
		px := 100.0 + float64(i)
		bars = append(bars, DailyCloseBar{
			Date:   "2026-11-01",
			Open:   px - 0.5,
			High:   px + 2.0,
			Low:    px - 2.0,
			Close:  px,
			Volume: 1000,
		})
	}
	bars[24].Volume = 2500
	stats := ComputeDailyKlineStats(bars)
	if stats == nil {
		t.Fatal("expected non-nil stats")
	}
	if stats["latestClose"] != 124.0 {
		t.Fatalf("latestClose=%v want 124", stats["latestClose"])
	}
	if stats["high20"] != 126.0 || stats["low20"] != 103.0 {
		t.Fatalf("unexpected 20d range: hi=%v lo=%v", stats["high20"], stats["low20"])
	}
	if stats["volumeRatio20"] != 2.5 {
		t.Fatalf("volumeRatio20=%v want 2.5", stats["volumeRatio20"])
	}
	if stats["ma60"] != 112.0 {
		t.Fatalf("ma60=%v want 112", stats["ma60"])
	}
	if stats["rsi14"] != 100.0 {
		t.Fatalf("rsi14=%v want 100", stats["rsi14"])
	}
	if stats["annVol20"] == nil || stats["annVol20"] == 0 {
		t.Fatalf("annVol20 should be computed, got %v", stats["annVol20"])
	}
}

func TestCleanContextMatchTerms(t *testing.T) {
	terms := cleanContextMatchTerms("NVDA.US", "英伟达公司")
	if len(terms) != 3 || terms[0] != "NVDA.US" || terms[1] != "NVDA" || terms[2] != "英伟达" {
		t.Fatalf("unexpected terms: %v", terms)
	}
}
