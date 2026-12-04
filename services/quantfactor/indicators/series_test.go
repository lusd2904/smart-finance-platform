package indicators_test

import (
	"math"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor/indicators"
)

func TestIndicatorsNaNRecoveryAndLengthMismatch(t *testing.T) {
	xs := make([]float64, 45)
	for i := range xs {
		xs[i] = 100 + float64(i)*0.5
	}
	xs[15] = math.NaN()
	xs[20] = math.Inf(1)

	ma := indicators.RollingMean(xs, 5)
	if ma[15] != nil || ma[19] != nil {
		t.Fatalf("RollingMean should stay nil inside NaN contamination window: idx15=%v idx19=%v", ma[15], ma[19])
	}
	if ma[25] == nil || math.IsNaN(*ma[25]) {
		t.Fatalf("RollingMean should recover after 5 valid bars: idx25=%v", ma[25])
	}

	ema := indicators.EMA(xs, 5)
	if ema[15] != nil || ema[20] != nil {
		t.Fatal("EMA must emit nil on non-finite points")
	}
	if ema[44] == nil || math.IsNaN(*ema[44]) {
		t.Fatalf("EMA should recover cleanly, got %v", ema[44])
	}

	rsi := indicators.RSI(xs, 14)
	if rsi[20] != nil || rsi[34] != nil {
		t.Fatalf("RSI should reset across Inf and require warmup after gap: idx20=%v idx34=%v", rsi[20], rsi[34])
	}
	if rsi[35] == nil || *rsi[35] != 100 {
		t.Fatalf("RSI should recover to 100 on monotone uptrend after gap, got %v", rsi[35])
	}

	dif, dea, hist := indicators.MACD(xs, 12, 26, 9)
	if dif[15] != nil || dea[15] != nil || hist[15] != nil {
		t.Fatal("MACD must emit nil at NaN bar")
	}
	if dif[44] == nil || dea[44] == nil || hist[44] == nil {
		t.Fatalf("MACD must recover after NaN/Inf, got dif=%v dea=%v hist=%v", dif[44], dea[44], hist[44])
	}

	high := make([]float64, len(xs))
	low := make([]float64, len(xs))
	copy(high, xs)
	copy(low, xs)
	for i := range xs {
		if !math.IsNaN(xs[i]) && !math.IsInf(xs[i], 0) {
			high[i] = xs[i] + 2
			low[i] = xs[i] - 2
		}
	}
	atr := indicators.ATR(high, low, xs, 5)
	if atr[15] != nil || atr[20] != nil || atr[44] == nil {
		t.Fatalf("ATR recovery mismatch: idx15=%v idx20=%v idx44=%v", atr[15], atr[20], atr[44])
	}
	k, d, j := indicators.KDJ(high, low, xs, 9, 3)
	if k[20] != nil || k[44] == nil || d[44] == nil || j[44] == nil {
		t.Fatalf("KDJ recovery mismatch: k20=%v k44=%v", k[20], k[44])
	}
	wr := indicators.WilliamsR(high, low, xs, 9)
	if wr[20] != nil || wr[44] == nil {
		t.Fatalf("WilliamsR recovery mismatch: wr20=%v wr44=%v", wr[20], wr[44])
	}
	vol := make([]float64, len(xs))
	for i := range vol {
		vol[i] = 1000
	}
	obv := indicators.OBV(xs, vol)
	if obv[15] != nil || obv[20] != nil || obv[44] == nil {
		t.Fatalf("OBV recovery mismatch: obv15=%v obv44=%v", obv[15], obv[44])
	}

	// Length mismatch must return nil-filled slices without panic
	if got := indicators.ATR(high[:10], low, xs, 5); len(got) != len(xs) || got[len(xs)-1] != nil {
		t.Fatal("ATR length mismatch failed")
	}
	if k2, _, _ := indicators.KDJ(high[:10], low, xs, 9, 3); len(k2) != len(xs) || k2[len(xs)-1] != nil {
		t.Fatal("KDJ length mismatch failed")
	}
	if wr2 := indicators.WilliamsR(high, low[:10], xs, 9); len(wr2) != len(xs) || wr2[len(xs)-1] != nil {
		t.Fatal("WilliamsR length mismatch failed")
	}
}

func TestBOLLLongSeriesPrecision(t *testing.T) {
	// Start high at 10000 and climb steeply so sliding close[0] shift would suffer precision loss;
	// direct per-window variance must remain exact at flat plateaus.
	n := 300
	xs := make([]float64, n)
	for i := 0; i < 200; i++ {
		xs[i] = 1e6 + float64(i)*1000
	}
	for i := 200; i < n; i++ {
		xs[i] = 10000.0
	}
	mid, upper, lower := indicators.BOLL(xs, 20, 2)
	if mid[n-1] == nil || *mid[n-1] != 10000.0 || *upper[n-1] != 10000.0 || *lower[n-1] != 10000.0 {
		t.Fatalf("BOLL long series precision drift: mid=%v upper=%v lower=%v", mid[n-1], upper[n-1], lower[n-1])
	}
}
