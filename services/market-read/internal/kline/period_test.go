package kline

import "testing"

func TestNormalizePeriod(t *testing.T) {
	if NormalizePeriod("1m") != "1min" {
		t.Fatalf("expected 1min")
	}
	if NormalizePeriod("周k") != "weekly" {
		t.Fatalf("expected weekly")
	}
}

func TestDefaultLimitCaps(t *testing.T) {
	n := 9000
	lim := DefaultLimit("daily", &n)
	if lim == nil || *lim != 5000 {
		t.Fatalf("expected cap 5000, got %v", lim)
	}
}

func TestResampleMinuteBars(t *testing.T) {
	o, h, l, c, v := 1.0, 2.0, 0.5, 1.5, 10.0
	bars := []Bar{{
		Date: "2026-09-05 09:31", Open: &o, High: &h, Low: &l, Close: &c, Volume: &v,
	}}
	out := ResampleMinuteBars(bars, "5min")
	if len(out) != 1 {
		t.Fatalf("expected 1 bar, got %d", len(out))
	}
}

func TestResampleDailyWeeklyOrderAndLow(t *testing.T) {
	mk := func(d string, o, h, l, c float64) Bar {
		v := 1.0
		return Bar{Date: d, Open: &o, High: &h, Low: &l, Close: &c, Volume: &v}
	}
	bars := []Bar{
		mk("2026-02-23", 10, 12, 9, 11), mk("2026-02-24", 11, 13, 8, 12),
		mk("2026-03-02", 12, 14, 11, 13), mk("2026-10-26", 20, 22, 19, 21), mk("2026-10-28", 21, 23, 18, 22),
	}
	w := ResampleDailyBars(bars, "W")
	if len(w) != 3 || w[len(w)-1].Date != "2026-10-26" {
		t.Fatalf("weekly order wrong: %+v", w)
	}
	if *w[0].Low != 8 || *w[0].High != 13 || *w[2].Low != 18 || *w[2].Close != 22 {
		t.Fatalf("weekly ohlc wrong: low=%v high=%v", *w[0].Low, *w[0].High)
	}
	m := ResampleDailyBars(bars, "M")
	if len(m) != 3 || *m[0].Low != 8 || m[2].Date != "2026-10-01" || *m[2].Low != 18 {
		t.Fatalf("monthly wrong")
	}

	// Unsorted input & zero close protection
	unsorted := []Bar{
		mk("2026-02-25", 12, 13, 11, 0),
		mk("2026-02-24", 11, 14, 9, 13),
		mk("2026-02-23", 10, 12, 10, 11),
	}
	w2 := ResampleDailyBars(unsorted, "W")
	if len(w2) != 1 || *w2[0].Open != 10 || *w2[0].Close != 13 {
		t.Fatalf("expected sorted open=10 and non-zero close=13, got open=%v close=%v", *w2[0].Open, *w2[0].Close)
	}
}
