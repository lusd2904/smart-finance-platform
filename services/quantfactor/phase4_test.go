package quantfactor

import (
	"math"
	"testing"
)

func TestPhase4MultiSourceUnitsRiskAndDivergence(t *testing.T) {
	base := MultiSourceInputs{HasSentiment: true, SentimentScore: 80, ABSAScore: 0.8, PropagatedScore: 0.6, TSZScore: 1}
	_, score, _ := ComputeMultiSourceFamilies(base)
	if score == nil || *score > 30 {
		t.Fatalf("small [-100,100] values were rescaled unexpectedly: %v", score)
	}
	lowRisk, highRisk := base, base
	highRisk.HighRiskCount = 2
	_, low, _ := ComputeMultiSourceFamilies(lowRisk)
	_, high, _ := ComputeMultiSourceFamilies(highRisk)
	if high == nil || low == nil || *high > -5 || *high >= *low {
		t.Fatalf("risk deduction did not apply: low=%v high=%v", low, high)
	}
	goodNews, selloff := base, base
	goodNews.Divergence = 2
	goodNews.TSZScore = 3
	selloff.Divergence = 2
	selloff.TSZScore = 0
	_, good, _ := ComputeMultiSourceFamilies(goodNews)
	_, bad, _ := ComputeMultiSourceFamilies(selloff)
	if good == nil || bad == nil || *good <= *bad {
		t.Fatalf("divergence did not distinguish positive sentiment with a selloff: good=%v bad=%v", good, bad)
	}
}

func TestPhase4PrecomputedFamiliesAndAttribution(t *testing.T) {
	fund, sent, flow := 12.0, -8.0, 20.0
	rows := []CrossSectionInput{{Symbol: "A", Market: "US", Components: FamilyScore{Profile: "balanced", Trend: 10}, PrecomputedMulti: MultiSourceFamilies{Fundamental: &fund, Sentiment: &sent, SectorFlow: &flow}}}
	out := ScoreCrossSection(rows, nil, CrossSectionOptions{Mode: ModeLegacy})
	if len(out) != 1 || out[0].Score.Fundamental == nil || *out[0].Score.Fundamental != fund || out[0].Score.Attribution == nil {
		t.Fatalf("precomputed channels or attribution missing: %+v", out)
	}
}

func TestPhase4LowdinOrthogonalization(t *testing.T) {
	keys := []string{"a", "b", "c"}
	cols := map[string][]float64{"a": {}, "b": {}, "c": {}}
	for i := 0; i < 30; i++ {
		x := math.Sin(float64(i) * 0.31)
		y := math.Cos(float64(i) * 0.31)
		cols["a"] = append(cols["a"], x)
		cols["b"] = append(cols["b"], 0.8*x+0.6*y)
		cols["c"] = append(cols["c"], math.Sin(float64(i)*0.77))
	}
	got := lowdinFactorColumns(cols, keys, 30)
	for i := range keys {
		for j := range keys {
			dot := 0.0
			for r := 0; r < 30; r++ {
				dot += got[keys[i]][r] * got[keys[j]][r] / 30
			}
			want := 0.0
			if i == j {
				want = 1
			}
			if math.Abs(dot-want) > 0.05 {
				t.Fatalf("Lowdin gram[%d,%d]=%.4f want %.1f", i, j, dot, want)
			}
		}
	}
}

func TestPhase4MetricsTurnoverCleaningAndIdio(t *testing.T) {
	bars, index := make([]Bar, 270), make([]Bar, 270)
	for i := range bars {
		close := 100 + float64(i)*0.1
		open := close * 0.999
		high, low := close*1.01, close*0.99
		if i == len(bars)-1 {
			high = close - 2
			low = close + 2
		}
		bars[i] = Bar{Date: string(rune('a' + i%26)), Open: open, High: high, Low: low, Close: close, Volume: 1000, Turnover: 50000}
		idx := 100 + float64(i)*0.08
		index[i] = Bar{Close: idx}
	}
	m := ComputeCoreMetrics(bars)
	if m.Get("upperShadow", -1) != 0 || m.Get("lowerShadow", -1) != 0 {
		t.Fatalf("OHLC bounds not cleaned: upper=%v lower=%v", m.Get("upperShadow", -1), m.Get("lowerShadow", -1))
	}
	if m.Get("avgDollarVolume20", 0) != 50000 || !m.Has("amihudIlliq20") || !m.Has("near52WHigh") || !m.Has("mom120_20") {
		t.Fatalf("new turnover/long-window metrics missing: %+v", m.Values)
	}
	idio := ComputeIdioMetrics(bars, index)
	if idio["ivol60"] < 0 || math.IsNaN(idio["resMom60"]) {
		t.Fatalf("invalid idio metrics: %v", idio)
	}
}

func TestPhase4ERCProjectionJointBoundsAndNEff(t *testing.T) {
	industries := []string{"Tech", "Tech", "Energy", "Finance"}
	preferred := []float64{0.4, 0.3, 0.2, 0.1}
	upper := []float64{0.3, 0.3, 0.3, 0.3}
	w := projectPortfolioWeights(preferred, 0, 0.8, upper, industries, 0.25)
	total := 0.0
	by := map[string]float64{}
	for i, x := range w {
		if x > upper[i]+1e-9 {
			t.Fatalf("upper bound exceeded: %v", w)
		}
		total += x
		by[industries[i]] += x
	}
	if total > 0.8+1e-9 || by["Tech"] > 0.25+1e-9 {
		t.Fatalf("joint projection constraints violated: weights=%v sum=%.4f industries=%v", w, total, by)
	}
	res := ConstructPortfolio([]PortfolioCandidate{{Symbol: "A", Industry: "Tech", Score: 90}, {Symbol: "B", Industry: "Energy", Score: 80}, {Symbol: "C", Industry: "Finance", Score: 70}}, PortfolioOptions{MaxPicks: 3, MinSingleWeight: 0, MaxSingleWeight: 0.5, MaxIndustryWeight: 0.4, GrossExposure: 1})
	if res.NEff <= 0 || res.EffectiveHoldings != res.NEff {
		t.Fatalf("effective holdings diagnostic missing: %+v", res)
	}
}

func TestPhase4AlphaROCWindowAndClamp(t *testing.T) {
	prices := []float64{10, 11, 12, 13, 14}
	a := alpha158(make([]float64, 5), prices, prices, prices, prices, prices)
	if _, ok := a["ROC5"]; ok {
		t.Fatal("ROC5 should require more than five observations")
	}
	prices = append(prices, 15)
	a = alpha158(make([]float64, 6), prices, prices, prices, prices, prices)
	if v, ok := a["ROC5"]; !ok || v <= 0 {
		t.Fatalf("ROC5 did not use a complete prior window: %v %v", v, ok)
	}
	alpha := alpha101([]float64{1}, []float64{100}, []float64{100}, []float64{1000}, []float64{1}, []float64{1}, []float64{1})
	if alpha["alpha101"] != 1 {
		t.Fatalf("alpha101 must clip to [-1,1], got %v", alpha["alpha101"])
	}
}
