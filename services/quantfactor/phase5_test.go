package quantfactor

import (
	"math"
	"reflect"
	"testing"
)

func TestAttachIdioMetrics(t *testing.T) {
	stock, index := make([]Bar, 80), make([]Bar, 80)
	for i := range stock {
		indexClose := 100 + float64(i)*0.2 + math.Sin(float64(i))*2
		stockClose := 50 + float64(i)*0.15 + math.Sin(float64(i)*0.7)*3
		stock[i] = Bar{Close: stockClose}
		index[i] = Bar{Close: indexClose}
	}
	want := ComputeIdioMetrics(stock, index)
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
