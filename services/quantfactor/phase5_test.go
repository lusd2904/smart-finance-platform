package quantfactor

import (
	"math"
	"reflect"
	"testing"
	"time"
)

func TestAttachIdioMetrics(t *testing.T) {
	stock, index := make([]Bar, 80), make([]Bar, 80)
	baseDate := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range stock {
		d := baseDate.AddDate(0, 0, i).Format("2006-01-02")
		indexClose := 100 + float64(i)*0.2 + math.Sin(float64(i))*2
		stockClose := 50 + float64(i)*0.15 + math.Sin(float64(i)*0.7)*3
		stock[i] = Bar{Date: d, Close: stockClose}
		index[i] = Bar{Date: d, Close: indexClose}
	}
	want := ComputeIdioMetrics(stock, index)
	if want["ivol60"] <= 0 {
		t.Fatalf("expected non-zero ivol60 for date-aligned bars, got %+v", want)
	}
	m := &Metrics{Values: map[string]float64{"existing": 7}}
	got := AttachIdioMetrics(m, stock, index)
	if !reflect.DeepEqual(got, m.Values) {
		t.Fatalf("returned map is not Metrics.Values")
	}
	for _, key := range []string{"ivol60", "resMom60"} {
		if got[key] != want[key] {
			t.Errorf("%s=%v, want %v", key, got[key], want[key])
		}
	}
	if got["existing"] != 7 {
		t.Fatal("existing metric was changed")
	}
	if got := AttachIdioMetrics(nil, stock, index); got["ivol60"] != want["ivol60"] {
		t.Fatal("nil Metrics should still return computed idio metrics")
	}
	if got := AttachIdioMetrics(&Metrics{}, stock, index); len(got) == 0 {
		t.Fatal("nil Values should still return computed idio metrics")
	}
}

func TestComputeIdioMetricsDateHashAlignment(t *testing.T) {
	baseDate := time.Date(2025, 9, 1, 0, 0, 0, 0, time.UTC)
	const totalDays = 90
	index := make([]Bar, totalDays)
	stock := make([]Bar, 0, totalDays)
	idxPrice := 100.0
	stkPrice := 50.0
	// Generate exact linear beta=1.5 relationship: r_stock = 1.5 * r_index on common dates,
	// while index starts 12 days earlier and stock has a 5-day suspension gap in the middle.
	for i := 0; i < totalDays; i++ {
		d := baseDate.AddDate(0, 0, i).Format("2006-01-02")
		if i > 0 {
			ir := 0.015 * math.Sin(float64(i)*0.37)
			idxPrice *= 1 + ir
		}
		index[i] = Bar{Date: d, Close: idxPrice}
		if i < 12 || (i >= 40 && i < 45) {
			continue
		}
		if len(stock) == 0 {
			stock = append(stock, Bar{Date: d, Close: stkPrice})
		} else {
			// Match exact multi-day cumulative index return across any suspension gap with beta=1.5
			prevDate := stock[len(stock)-1].Date
			var prevIdx float64
			for _, ib := range index {
				if ib.Date == prevDate {
					prevIdx = ib.Close
					break
				}
			}
			cumIdxRet := idxPrice/prevIdx - 1
			stkPrice *= 1 + 1.5*cumIdxRet
			stock = append(stock, Bar{Date: d, Close: stkPrice})
		}
	}

	idio := ComputeIdioMetrics(stock, index)
	if idio["ivol60"] > 1e-6 || math.Abs(idio["resMom60"]) > 1e-6 {
		t.Fatalf("date-aligned pure-beta stock should have ~0 idio vol/mom even with offset & suspension, got %+v", idio)
	}

	// Undated bars must NEVER fall back to blind slice-index alignment.
	undatedStock := make([]Bar, 60)
	undatedIndex := make([]Bar, 60)
	for i := range undatedStock {
		undatedStock[i] = Bar{Close: 50 + float64(i) + math.Sin(float64(i))*3}
		undatedIndex[i] = Bar{Close: 100 + float64(i)*0.5}
	}
	undatedIdio := ComputeIdioMetrics(undatedStock, undatedIndex)
	if undatedIdio["ivol60"] != 0 || undatedIdio["resMom60"] != 0 {
		t.Fatalf("undated bars must not align by slice index, got %+v", undatedIdio)
	}
}

func TestAlphaVWAPBoundsAndTurnoverFallback(t *testing.T) {
	baseDate := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	makeBars := func(turnoverFn func(o, h, l, c, v float64) float64) []Bar {
		out := make([]Bar, 30)
		for i := range out {
			c := 10.0 + float64(i)*0.05
			o := c - 0.1
			h := c + 0.3
			l := c - 0.3
			vol := 10000.0
			out[i] = Bar{
				Date:     baseDate.AddDate(0, 0, i).Format("2006-01-02"),
				Open:     o,
				High:     h,
				Low:      l,
				Close:    c,
				Volume:   vol,
				Turnover: turnoverFn(o, h, l, c, vol),
			}
		}
		return out
	}

	// 1. Valid Turnover/Volume inside [low, high] is used directly.
	validBars := makeBars(func(_, h, _, _, v float64) float64 { return (h - 0.05) * v })
	mValid := ComputeMetrics(validBars)
	lastValid := validBars[len(validBars)-1]
	wantVWAPRatio := roundN((lastValid.High-0.05)/lastValid.Close, 6)
	if math.Abs(mValid.Alpha158["VWAP0"]-wantVWAPRatio) > 1e-5 {
		t.Fatalf("expected valid Turnover/Volume VWAP0=%v, got %v", wantVWAPRatio, mValid.Alpha158["VWAP0"])
	}
	if mValid.Get("avgDollarVolume20", 0) <= 0 || math.Abs(mValid.Get("avgDollarVolume20", 0)-(validBars[len(validBars)-1].Turnover+validBars[len(validBars)-20].Turnover)/2) > 5000 {
		t.Fatalf("expected avgDollarVolume20 to prioritize Bar.Turnover, got %v", mValid.Get("avgDollarVolume20", 0))
	}

	// 2. A-share lot/share 100x unit mismatch (Turnover/Volume = 100*Close >> High) must safely fall back to typical price (H+L+C)/3.
	badUnitBars := makeBars(func(_, _, _, c, v float64) float64 { return c * v * 100.0 })
	mBad := ComputeMetrics(badUnitBars)
	lastBad := badUnitBars[len(badUnitBars)-1]
	typical := (lastBad.High + lastBad.Low + lastBad.Close) / 3
	wantFallbackRatio := roundN(typical/lastBad.Close, 6)
	if math.Abs(mBad.Alpha158["VWAP0"]-wantFallbackRatio) > 1e-5 {
		t.Fatalf("100x lot/share mismatch must fallback to typical price: VWAP0=%v want %v", mBad.Alpha158["VWAP0"], wantFallbackRatio)
	}
	if math.Abs(mBad.Alpha101["alpha041"]) > 0.2 {
		t.Fatalf("100x lot/share mismatch corrupted alpha041=%v", mBad.Alpha101["alpha041"])
	}

	// 3. Missing Turnover (<=0) falls back to Close*Volume for avgDollarVolume20 and typical price for VWAP0.
	noTurnoverBars := makeBars(func(_, _, _, _, _ float64) float64 { return 0 })
	mZero := ComputeMetrics(noTurnoverBars)
	if math.Abs(mZero.Alpha158["VWAP0"]-wantFallbackRatio) > 1e-5 {
		t.Fatalf("missing turnover must fallback to typical price: VWAP0=%v want %v", mZero.Alpha158["VWAP0"], wantFallbackRatio)
	}
	if mZero.Get("avgDollarVolume20", 0) <= 0 {
		t.Fatalf("missing turnover must fallback to Close*Volume for avgDollarVolume20, got %v", mZero.Get("avgDollarVolume20", 0))
	}
}

func TestIdioScoreMetricsAreOptionalAndBounded(t *testing.T) {
	base := Metrics{HistoryCount: 80, Values: map[string]float64{
		"latestClose": 100, "ma20": 100, "ma60": 100, "volatility20": 2,
		"atr14Percent": 2, "bollBandwidth20": 10, "downsideVol20": 1,
	}}
	plain := ExtractFamilyComponents(base, "balanced", "US")
	withIdio := base
	withIdio.Values = map[string]float64{
		"latestClose": 100, "ma20": 100, "ma60": 100, "volatility20": 2,
		"atr14Percent": 2, "bollBandwidth20": 10, "downsideVol20": 1,
		"ivol60": 0.10, "resMom60": 0.10,
	}
	boosted := ExtractFamilyComponents(withIdio, "balanced", "US")
	if boosted.Volatility <= plain.Volatility || boosted.Momentum <= plain.Momentum {
		t.Fatalf("low idio vol / positive residual momentum should increase scores: plain=%+v boosted=%+v", plain, boosted)
	}
	withIdio.Values["ivol60"] = 5
	withIdio.Values["resMom60"] = 10
	bounded := ExtractFamilyComponents(withIdio, "balanced", "US")
	if bounded.Volatility < -50 || bounded.Volatility > 50 || bounded.Momentum < -50 || bounded.Momentum > 50 {
		t.Fatalf("idio-adjusted family escaped bounds: %+v", bounded)
	}
}

func TestMultiSourceOrthogonalSignals(t *testing.T) {
	baseInput := MultiSourceInputs{HasFundamental: true, RatingScore: 60, HasSentiment: true, SentimentScore: 60, HasSectorFlow: true, SectorHeatScore: 55}
	baseFund, baseSent, baseFlow := ComputeMultiSourceFamilies(baseInput)
	zeroInput := baseInput
	zeroFund, zeroSent, zeroFlow := ComputeMultiSourceFamilies(zeroInput)
	if !reflect.DeepEqual(baseFund, zeroFund) || !reflect.DeepEqual(baseSent, zeroSent) || !reflect.DeepEqual(baseFlow, zeroFlow) {
		t.Fatal("zero-valued optional orthogonal signals changed legacy scores")
	}
	ignored := baseInput
	ignored.MicroScore, ignored.SmartMoneyScore = 50, 50
	ignored.PiotroskiFScore, ignored.Accruals = 10, 1
	ignored.FilingChangeScore, ignored.RiskToneDelta = 100, -100
	ignoredFlowFund, ignoredSent, ignoredFlow := ComputeMultiSourceFamilies(ignored)
	if !reflect.DeepEqual(baseFund, ignoredFlowFund) || !reflect.DeepEqual(baseSent, ignoredSent) || !reflect.DeepEqual(baseFlow, ignoredFlow) {
		t.Fatal("Has*=false optional channels should be ignored")
	}
	base := func(ptr *float64) float64 {
		if ptr == nil {
			return 0
		}
		return *ptr
	}

	positiveSent := baseInput
	positiveSent.SentMom = 100
	positiveSent.Disagreement = 0.45
	_, sentUp, _ := ComputeMultiSourceFamilies(positiveSent)
	negativeSent := baseInput
	negativeSent.SentMom = -100
	_, sentDown, _ := ComputeMultiSourceFamilies(negativeSent)
	if base(sentUp) <= base(baseSent) || base(sentDown) >= base(baseSent) {
		t.Fatal("SentMom direction was not reflected in sentiment")
	}
	highDisagreement := baseInput
	highDisagreement.Disagreement = 1
	_, compressed, _ := ComputeMultiSourceFamilies(highDisagreement)
	if math.Abs(base(compressed)) >= math.Abs(base(baseSent)) {
		t.Fatal("high disagreement should compress sentiment toward zero")
	}

	flowFor := func(in MultiSourceInputs) float64 { _, _, v := ComputeMultiSourceFamilies(in); return base(v) }
	for _, scenario := range []struct {
		name      string
		change    func(*MultiSourceInputs)
		direction int
	}{
		{"stalling distribution", func(in *MultiSourceInputs) { in.AnomalyType = "stalling_distribution" }, -1},
		{"panic selloff", func(in *MultiSourceInputs) { in.AnomalyType = "panic_selloff" }, -1},
		{"breakout", func(in *MultiSourceInputs) { in.AnomalyType = "breakout_up" }, 1},
		{"panic absorption", func(in *MultiSourceInputs) { in.AnomalyType = "panic_absorption" }, 1},
		{"CLV", func(in *MultiSourceInputs) { in.CLV = 1 }, 1},
		{"ChipZ", func(in *MultiSourceInputs) { in.ChipZ = 1 }, 1},
		{"micro score", func(in *MultiSourceInputs) { in.HasMicro = true; in.MicroScore = 20 }, 1},
		{"smart money", func(in *MultiSourceInputs) { in.HasSmartMoney = true; in.SmartMoneyScore = 20 }, 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			in := baseInput
			scenario.change(&in)
			got := flowFor(in)
			if scenario.direction > 0 && got <= base(baseFlow) || scenario.direction < 0 && got >= base(baseFlow) {
				t.Fatalf("signal direction not reflected: base=%v got=%v", base(baseFlow), got)
			}
		})
	}
	resonant := baseInput
	resonant.AnomalyType, resonant.NewsResonance = "breakout_up", true
	if flowFor(resonant) <= flowFor(MultiSourceInputs{HasSectorFlow: true, SectorHeatScore: 55, AnomalyType: "breakout_up"}) {
		t.Fatal("news resonance should strengthen breakout flow")
	}

	quality := baseInput
	quality.HasQualityMetrics, quality.PiotroskiFScore = true, 8
	qualityUp, _, _ := ComputeMultiSourceFamilies(quality)
	quality.PiotroskiFScore = 2
	qualityDown, _, _ := ComputeMultiSourceFamilies(quality)
	if base(qualityUp) <= base(baseFund) || base(qualityDown) >= base(baseFund) {
		t.Fatal("Piotroski score direction not reflected in fundamental")
	}
	quality.PiotroskiFScore, quality.Accruals = 8, 1
	accrualPenalty, _, _ := ComputeMultiSourceFamilies(quality)
	if base(accrualPenalty) >= base(qualityUp) {
		t.Fatal("high accruals should reduce fundamental score")
	}
	filing := baseInput
	filing.HasFilingDiff, filing.RiskToneDelta = true, -20
	filingRiskDown, _, _ := ComputeMultiSourceFamilies(filing)
	filing.RiskToneDelta = 20
	filingRiskUp, _, _ := ComputeMultiSourceFamilies(filing)
	if base(filingRiskUp) >= base(filingRiskDown) || base(filingRiskDown) <= base(baseFund) || base(filingRiskUp) >= base(baseFund) {
		t.Fatal("increased filing risk should score below decreased filing risk")
	}
	filing.RiskToneDelta = 3
	filingRiskSpike, _, _ := ComputeMultiSourceFamilies(filing)
	filing.RiskToneDelta = 2.99
	filingRiskNormal, _, _ := ComputeMultiSourceFamilies(filing)
	if base(filingRiskSpike) >= base(filingRiskNormal) {
		t.Fatal("filing risk spike should receive an extra penalty")
	}
	filing.RiskToneDelta, filing.FilingChangeScore = 1, 100
	changedFiling, _, _ := ComputeMultiSourceFamilies(filing)
	filing.FilingChangeScore = 0
	filingWithoutChange, _, _ := ComputeMultiSourceFamilies(filing)
	if base(changedFiling) >= base(filingWithoutChange) {
		t.Fatal("large filing change should modestly increase caution")
	}

	maxFlow := baseInput
	maxFlow.AnomalyType, maxFlow.NewsResonance = "breakout_up", true
	maxFlow.CLV, maxFlow.ChipZ = 100, 100
	maxFlow.HasMicro, maxFlow.MicroScore = true, 100
	maxFlow.HasSmartMoney, maxFlow.SmartMoneyScore = true, 100
	_, _, capped := ComputeMultiSourceFamilies(maxFlow)
	if base(capped) > 50 || base(capped) < -50 {
		t.Fatalf("sector flow exceeded clamp: %v", base(capped))
	}
	maxQuality := baseInput
	maxQuality.HasQualityMetrics, maxQuality.PiotroskiFScore, maxQuality.Accruals = true, 100, -100
	maxQuality.HasFilingDiff, maxQuality.FilingChangeScore, maxQuality.RiskToneDelta = true, 100, 100
	qualityCap, _, _ := ComputeMultiSourceFamilies(maxQuality)
	if base(qualityCap) > 50 || base(qualityCap) < -50 {
		t.Fatalf("fundamental escaped clamp: %v", base(qualityCap))
	}
	maxSentiment := baseInput
	maxSentiment.SentMom, maxSentiment.Disagreement = 1e6, 100
	_, sentimentCap, _ := ComputeMultiSourceFamilies(maxSentiment)
	if base(sentimentCap) > 50 || base(sentimentCap) < -50 {
		t.Fatalf("sentiment escaped clamp: %v", base(sentimentCap))
	}
}
