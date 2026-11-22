package quantfactor_test

import (
	"fmt"
	"math"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/services/quantfactor/indicators"
)

func makeTrendBars(n int, start, step float64) []quantfactor.Bar {
	out := make([]quantfactor.Bar, n)
	p := start
	for i := 0; i < n; i++ {
		o := p
		c := p + step
		hi := math.Max(o, c) * 1.01
		lo := math.Min(o, c) * 0.99
		out[i] = quantfactor.Bar{
			Date:   fmt.Sprintf("2026-%02d-%02d", (i/20)%12+1, i%20+1),
			Open:   o,
			High:   hi,
			Low:    lo,
			Close:  c,
			Volume: 1_000_000 + float64(i)*10_000,
		}
		p = c
	}
	return out
}

func TestWeightsNormalizedToOne(t *testing.T) {
	for _, p := range []string{"conservative", "balanced", "aggressive"} {
		w := quantfactor.MergeWeights(p, nil)
		sum := 0.0
		for _, v := range w {
			sum += v
		}
		if math.Abs(sum-1.0) > 1e-6 {
			t.Fatalf("profile %s weights sum = %f, want 1.0", p, sum)
		}
	}
	for _, m := range []string{"HK", "CN"} {
		w := quantfactor.MarketWeights(m)
		sum := 0.0
		for _, v := range w {
			sum += v
		}
		if math.Abs(sum-1.0) > 1e-6 {
			t.Fatalf("market %s weights sum = %f, want 1.0", m, sum)
		}
	}
	// Legacy sum=1.14 weights and normalized sum=1.00 weights must produce identical scores.
	bars := makeTrendBars(80, 50, 0.5)
	legacy := map[string]float64{"trend": .30, "priceAction": .14, "momentum": .18, "breakout": .16, "volumeFlow": .12, "reversion": .08, "volatility": .10, "liquidity": .06}
	normed := quantfactor.NormalizeWeights(legacy)
	r1 := quantfactor.ComputeCoreFromKlines(bars, "balanced", legacy, "US")
	r2 := quantfactor.ComputeCoreFromKlines(bars, "balanced", normed, "US")
	if r1.Score.Total != r2.Score.Total {
		t.Fatalf("scale drift between legacy (%.2f) and normalized (%.2f)", r1.Score.Total, r2.Score.Total)
	}
}

func TestMetricBugFixes(t *testing.T) {
	// 1. Flat/suspended bars must give RSI = 50 and MFI = 50 (not 100)
	flat := makeTrendBars(40, 100, 0)
	for i := range flat {
		flat[i].High = 100
		flat[i].Low = 100
		flat[i].Open = 100
		flat[i].Close = 100
	}
	mFlat := quantfactor.ComputeCoreMetrics(flat)
	if mFlat.Get("rsi14", -1) != 50 {
		t.Fatalf("flat rsi14 = %v, want 50", mFlat.Get("rsi14", -1))
	}
	if mFlat.Get("mfi14", -1) != 50 {
		t.Fatalf("flat mfi14 = %v, want 50", mFlat.Get("mfi14", -1))
	}

	// 2. Constant -5% daily decline must produce positive downsideVol20 (~5.0), not 0!
	crash := make([]quantfactor.Bar, 35)
	p := 100.0
	for i := range crash {
		crash[i] = quantfactor.Bar{Date: fmt.Sprintf("2026-01-%02d", i+1), Open: p, High: p, Low: p * 0.95, Close: p * 0.95, Volume: 1000}
		p *= 0.95
	}
	mCrash := quantfactor.ComputeCoreMetrics(crash)
	if dv := mCrash.Get("downsideVol20", 0); dv < 4.5 || dv > 5.5 {
		t.Fatalf("constant -5%% decline downsideVol20 = %v, want ~5.0", dv)
	}

	// 3. Breakout distanceHigh20 compares against prior 20-day high (so positive on breakout even with upper shadow)
	up := makeTrendBars(40, 100, 1.0)
	up[39].Close = up[38].High * 1.01 // closes above prior 20-day high
	up[39].High = up[39].Close * 1.02 // with an upper shadow
	mUp := quantfactor.ComputeCoreMetrics(up)
	if dh20 := mUp.Get("distanceHigh20", -99); dh20 <= 0 {
		t.Fatalf("breakout bar should have positive distanceHigh20, got %v", dh20)
	}
	if slope := mUp.Get("maSlope20", 0); slope <= 3.0 {
		t.Fatalf("true 5-day MA20 slope should be > 3%%, got %v", slope)
	}

	// 4. OBV slope must be independent of history start length
	longUp := makeTrendBars(120, 50, 0.5)
	shortUp := longUp[60:]
	obvLong := quantfactor.ComputeCoreMetrics(longUp).Get("obvSlope20", 0)
	obvShort := quantfactor.ComputeCoreMetrics(shortUp).Get("obvSlope20", 0)
	if math.Abs(obvLong-obvShort) > 0.01 {
		t.Fatalf("obvSlope20 depends on history length: long=%v short=%v", obvLong, obvShort)
	}
}

func TestAlphaBugFixesAndSellConfidence(t *testing.T) {
	// Alternating bars ensure non-trivial rolling covariances and correlations.
	bars := make([]quantfactor.Bar, 90)
	p := 100.0
	for i := range bars {
		delta := math.Sin(float64(i)*0.4)*3 + 0.3
		o := p
		c := math.Max(10, p+delta)
		bars[i] = quantfactor.Bar{
			Date:   fmt.Sprintf("2026-%02d-%02d", (i/25)+1, (i%25)+1),
			Open:   o,
			High:   math.Max(o, c) + 1.5,
			Low:    math.Min(o, c) - 1.2,
			Close:  c,
			Volume: 1_000_000 + float64((i*37)%500_000),
		}
		p = c
	}
	m := quantfactor.ComputeMetrics(bars)
	if !m.OK {
		t.Fatalf("ComputeMetrics failed: %s", m.Reason)
	}
	if _, hasBogusSum := m.Alpha158["SUM60"]; hasBogusSum {
		t.Fatal("bogus SUM60 should be removed from Alpha158")
	}
	if m.Alpha101["alpha013"] == -1.0 && m.Alpha101["alpha016"] == -1.0 {
		t.Fatalf("alpha013/016 still stuck at constant -1: %v %v", m.Alpha101["alpha013"], m.Alpha101["alpha016"])
	}

	// Verify ExtractFamilyComponents + CombineFamilies matches ScoreMetrics exactly.
	comp := quantfactor.ExtractFamilyComponents(m, "balanced", "US")
	sDirect := quantfactor.ScoreMetrics(m, "balanced", nil, "US")
	sFast := quantfactor.CombineFamilies(comp, nil)
	if sDirect.Total != sFast.Total {
		t.Fatalf("fast combine mismatch: %v vs %v", sFast.Total, sDirect.Total)
	}

	// Verify SELL decision yields high conviction (>= 65) when score is weak (<= 35).
	dec := quantfactor.DecideSignal(quantfactor.Score{Total: 30, TrendDirection: "down", RiskLevel: "high"}, "balanced", nil)
	if dec.Signal != "SELL" || dec.Confidence < 65 {
		t.Fatalf("expected high-conviction SELL, got %+v", dec)
	}
}

func TestCrossSectionPerMarketAndIndicators(t *testing.T) {
	rows := []quantfactor.CSRow{
		{Symbol: "AAPL", Market: "US", Return20: 10},
		{Symbol: "MSFT", Market: "US", Return20: 10},
		{Symbol: "NVDA", Market: "US", Return20: 20},
		{Symbol: "600519", Market: "CN", Return20: 5},
		{Symbol: "000858", Market: "CN", Return20: 15},
		{Symbol: "300750", Market: "CN", Return20: 25},
	}
	quantfactor.AttachCrossSection(rows)
	// Tied US rows AAPL & MSFT must receive identical average rank (1.5 / 3 = 0.5)
	if rows[0].AlphaCs["csMom20"] != 0.5 || rows[1].AlphaCs["csMom20"] != 0.5 {
		t.Fatalf("tied average rank failed: %v %v", rows[0].AlphaCs["csMom20"], rows[1].AlphaCs["csMom20"])
	}
	// CN top stock 300750 must get rank 1.0 within CN independently of US
	if rows[5].AlphaCs["csMom20"] != 1.0 {
		t.Fatalf("CN independent rank failed: %v", rows[5].AlphaCs["csMom20"])
	}

	// O(N) indicators sanity check
	xs := []float64{10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24}
	rsi := indicators.RSI(xs, 14)
	if rsi[14] == nil || *rsi[14] != 100 {
		t.Fatalf("monotone up RSI14 = %v, want 100", rsi[14])
	}
	k, d, j := indicators.KDJ(xs, xs, xs, 9, 3)
	if k[14] == nil || d[14] == nil || j[14] == nil {
		t.Fatal("KDJ should be populated")
	}
}

func TestMetricWarmupStrict(t *testing.T) {
	// Q3/Q4: GetStrict and WarmupValid enforce minimum history length while distinguishing real 0 from unready.
	bars := makeTrendBars(130, 50, 0.5)
	m := quantfactor.ComputeCoreMetrics(bars)
	shortM := quantfactor.ComputeCoreMetrics(bars[:25])
	if !shortM.OK {
		t.Fatalf("expected 25 bars to compute base metrics, got reason=%s", shortM.Reason)
	}
	if _, ok := shortM.GetStrict("ma60"); ok {
		t.Fatal("ma60 must report unready on 25 bars")
	}
	if !shortM.WarmupValid()["ma20"] || shortM.WarmupValid()["ma120"] {
		t.Fatalf("unexpected WarmupValid on 25 bars: %+v", shortM.WarmupValid())
	}
	if v, ok := m.GetStrict("ma120"); !ok || v <= 0 {
		t.Fatalf("ma120 should be valid on full bar slice, got v=%v ok=%v", v, ok)
	}
}
