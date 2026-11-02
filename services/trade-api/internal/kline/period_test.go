package kline

import "testing"

func mkBar(d string, o, h, l, c float64) Bar {
	v := 1.0
	return Bar{Date: d, Open: &o, High: &h, Low: &l, Close: &c, Volume: &v}
}

func TestNormalizePeriod(t *testing.T) {
	if NormalizePeriod("1m") != "1min" || NormalizePeriod("周k") != "weekly" {
		t.Fatalf("normalize wrong")
	}
}

func TestWeekKeyZeroPadded(t *testing.T) {
	if got := fmtWeek(2026, 9); got != "2026W09" {
		t.Fatalf("expected 2026W09, got %s", got)
	}
	if got := fmtWeek(2026, 43); got != "2026W43" {
		t.Fatalf("expected 2026W43, got %s", got)
	}
}

func TestResampleDailyWeeklyOrderAndLow(t *testing.T) {
	bars := []Bar{
		mkBar("2026-02-23", 10, 12, 9, 11), mkBar("2026-02-24", 11, 13, 8, 12),
		mkBar("2026-03-02", 12, 14, 11, 13), mkBar("2026-10-26", 20, 22, 19, 21), mkBar("2026-10-28", 21, 23, 18, 22),
	}
	w := ResampleDailyBars(bars, "W")
	if len(w) != 3 || w[len(w)-1].Date != "2026-10-26" {
		t.Fatalf("weekly order wrong: %+v", w)
	}
	if *w[0].Low != 8 || *w[0].High != 13 || *w[0].Open != 10 || *w[2].Low != 18 || *w[2].Close != 22 {
		t.Fatalf("weekly ohlc wrong: low=%v high=%v", *w[0].Low, *w[0].High)
	}
	m := ResampleDailyBars(bars, "M")
	if len(m) != 3 || *m[0].Low != 8 || m[2].Date != "2026-10-01" || *m[2].Low != 18 {
		t.Fatalf("monthly wrong")
	}
}

func TestResampleDailyIgnoresZeroPrices(t *testing.T) {
	bars := []Bar{
		mkBar("2026-10-26", 0, 0, 0, 20), mkBar("2026-10-27", 20, 22, 19, 21),
		{Date: "2026-10-28"}, mkBar("2026-10-29", 21, 23, 18, 22),
	}
	w := ResampleDailyBars(bars, "W")
	if len(w) != 1 || *w[0].Low != 18 || *w[0].High != 23 || *w[0].Open != 20 {
		t.Fatalf("zero prices not ignored: o=%v h=%v l=%v", *w[0].Open, *w[0].High, *w[0].Low)
	}
}

func TestResampleMinuteBarsLow(t *testing.T) {
	bars := []Bar{
		mkBar("2026-09-05 09:30", 10, 11, 9.5, 10.5), mkBar("2026-09-05 09:31", 10.5, 12, 9, 11),
		mkBar("2026-09-05 09:32", 0, 0, 0, 11), mkBar("2026-09-05 09:35", 11, 11.5, 10.8, 11.2),
	}
	out := ResampleMinuteBars(bars, "5min")
	if len(out) != 2 {
		t.Fatalf("expected 2 bars, got %d", len(out))
	}
	if *out[0].Low != 9 || *out[0].High != 12 || *out[0].Open != 10 || *out[0].Close != 11 {
		t.Fatalf("5min ohlc wrong: o=%v h=%v l=%v c=%v", *out[0].Open, *out[0].High, *out[0].Low, *out[0].Close)
	}
	if out[1].Date != "2026-09-05 09:35" || *out[1].Low != 10.8 {
		t.Fatalf("second bucket wrong")
	}
}
