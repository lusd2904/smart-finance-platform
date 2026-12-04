package quantfactor_test

import (
	"context"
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

func TestAuditHardeningQuantFactor(t *testing.T) {
	// 1. Causal Alpha101 independence from earlier history length (beyond nested 123-bar receptive field)
	bars := make([]quantfactor.Bar, 220)
	p := 100.0
	for i := range bars {
		delta := math.Sin(float64(i)*0.45)*3 + 0.25
		o := p
		c := math.Max(10, p+delta)
		bars[i] = quantfactor.Bar{
			Date:   fmt.Sprintf("2026-%02d-%02d", (i/25)%12+1, (i%25)+1),
			Open:   o,
			High:   math.Max(o, c) + 1.4,
			Low:    math.Min(o, c) - 1.1,
			Close:  c,
			Volume: 1_000_000 + float64((i*53)%400_000),
		}
		p = c
	}
	mLong := quantfactor.ComputeMetrics(bars)
	mShort := quantfactor.ComputeMetrics(bars[90:]) // 130 bars tail (> 60+5+60 nested receptive field)
	if !mLong.OK || !mShort.OK {
		t.Fatalf("ComputeMetrics failed: long=%v short=%v", mLong.OK, mShort.OK)
	}
	for _, k := range []string{"alpha003", "alpha004", "alpha013", "alpha016", "alpha044"} {
		if math.Abs(mLong.Alpha101[k]-mShort.Alpha101[k]) > 1e-6 {
			t.Fatalf("alpha %s leaks full-history state: long=%v short=%v", k, mLong.Alpha101[k], mShort.Alpha101[k])
		}
	}

	// 2. Alpha158 zero-volume/suspended safety (must remain finite without NaN/Inf)
	flat := make([]quantfactor.Bar, 65)
	for i := range flat {
		flat[i] = quantfactor.Bar{Date: fmt.Sprintf("2026-02-%02d", (i%28)+1), Open: 50, High: 50, Low: 50, Close: 50, Volume: 0}
	}
	resFlat := quantfactor.ComputeFromKlines(flat, "balanced", nil, "CN")
	if !resFlat.OK {
		t.Fatalf("flat stock ComputeFromKlines failed: %s", resFlat.Reason)
	}
	for k, v := range resFlat.Metrics.Alpha158 {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("Alpha158[%s] non-finite on flat/suspended stock: %v", k, v)
		}
	}
	for _, tag := range resFlat.Score.Tags {
		if tag == "20日突破" || tag == "60日突破" || tag == "接近20日高点" {
			t.Fatalf("flat/suspended stock must not receive breakout tag %q", tag)
		}
	}
	if resFlat.Score.Breakout > 0 {
		t.Fatalf("flat/suspended stock breakout score should be <= 0, got %v", resFlat.Score.Breakout)
	}

	// 3. CombineFamilies / NormalizeWeights drops unknown keys and prefers canonical keys deterministically
	comp := quantfactor.FamilyScore{
		Profile:     "balanced",
		Trend:       40,
		Momentum:    20,
		RiskPenalty: 0,
		RiskLevel:   "low",
	}
	// Passing huge unknown key "buyThreshold" must not dilute canonical "trend" weight.
	sFiltered := quantfactor.CombineFamilies(comp, map[string]float64{"trend": 1.0, "buyThreshold": 999.0})
	if sFiltered.Total != 90.0 {
		t.Fatalf("CombineFamilies should ignore unknown keys and score 90.0, got %v", sFiltered.Total)
	}
	for iter := 0; iter < 20; iter++ {
		w := quantfactor.NormalizeWeights(map[string]float64{"volume": 0.1, "volumeFlow": 0.9, "trend": 0.1})
		if math.Abs(w["volumeFlow"]-0.9) > 1e-6 || math.Abs(w["trend"]-0.1) > 1e-6 {
			t.Fatalf("NormalizeWeights non-deterministic or alias overwrote canonical: %+v", w)
		}
	}

	// 4. Unknown RiskLevel must fail-closed as high (risk=2), blocking BUY on conservative (MaxRisk="medium")
	decUnknownRisk := quantfactor.DecideSignal(quantfactor.Score{
		Total:          85,
		RiskLevel:      "extreme",
		TrendDirection: "up",
	}, "conservative", nil)
	if decUnknownRisk.Signal == "BUY" {
		t.Fatalf("unknown RiskLevel must fail-closed and block BUY for conservative profile, got %+v", decUnknownRisk)
	}
}

func TestShortHistoryWarmupInScoringAndMergeEvalConfig(t *testing.T) {
	// On 25 bars (just above min=20, below 60-day indicators), 60-day indicators are unready
	// and must not produce "60日突破" or false breakout bonuses from sentinel 0s.
	bars25 := makeTrendBars(25, 100, 1.0)
	m25 := quantfactor.ComputeCoreMetrics(bars25)
	if !m25.OK {
		t.Fatalf("expected 25 bars OK, got %s", m25.Reason)
	}
	comp25 := quantfactor.ExtractFamilyComponents(m25, "balanced", "US")
	for _, tag := range comp25.Tags {
		if tag == "60日突破" || tag == "20/60多头" || tag == "中期趋势顺" {
			t.Fatalf("25 bars must not emit 60/120d tag %q", tag)
		}
	}

	// MergeEvalConfig: nil DB falls back to MarketWeights("HK")
	hkW := quantfactor.LoadActiveModelWeights(context.Background(), nil, "HK")
	if hkW == nil || math.Abs(hkW["reversion"]-0.14) > 1e-6 {
		t.Fatalf("expected HK market fallback weights, got %+v", hkW)
	}
	merged := quantfactor.MergeEvalConfig("balanced", "HK", hkW, map[string]any{"buyThreshold": 66.0})
	if merged["buyThreshold"] != 66.0 {
		t.Fatalf("lost user buyThreshold: %+v", merged)
	}
	wMap, ok := merged["weights"].(map[string]any)
	if !ok || wMap["reversion"] == nil {
		t.Fatalf("expected model weights injected when user weights absent, got %+v", merged)
	}
	// When user sets explicit weights, user weights must win over model weights while preserving custom thresholds.
	custom := map[string]any{"buyThreshold": 68.0, "weights": map[string]any{"trend": 1.0}}
	mergedCustom := quantfactor.MergeEvalConfig("balanced", "HK", hkW, custom)
	cw := quantfactor.MergeProfileConfig("balanced", mergedCustom)
	wantTrend := 1.0 / 1.74 // balanced starts with trend=0.26 + others=0.74; explicit trend=1.0 -> 1.0/1.74
	wantRev := 0.07 / 1.74 // must NOT inject hkW reversion=0.14
	if math.Abs(cw["trend"]-wantTrend) > 1e-6 || math.Abs(cw["reversion"]-wantRev) > 1e-6 {
		t.Fatalf("explicit user weights should override model weights: got %+v", cw)
	}
}

