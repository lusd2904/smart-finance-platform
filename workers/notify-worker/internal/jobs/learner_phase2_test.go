package jobs

import (
	"fmt"
	"math"
	"testing"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func TestLrnCacheFutureVolumeCannotChangePastPool(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	data := &lrnData{bars: map[string][]factor.Bar{}, idx: map[string]map[string]int{}}
	for i := 0; i < 80; i++ {
		sym := fmt.Sprintf("BASE%02d", i)
		data.bars[sym] = makeSynthBars(100, start, 50, .001, 1e7)
	}
	for i := 0; i < 12; i++ {
		sym := fmt.Sprintf("FUTURE%02d", i)
		b := makeSynthBars(100, start, 20, .001, 1e5)
		for j := 75; j < len(b); j++ {
			b[j].Turnover = 1e12
		}
		data.bars[sym] = b
	}
	for day := 0; day < 100; day++ {
		data.dates = append(data.dates, start.AddDate(0, 0, day).Format("2006-01-02"))
	}
	for sym, bars := range data.bars {
		data.idx[sym] = map[string]int{}
		for i, b := range bars {
			data.idx[sym][b.Date] = i
		}
	}
	cache := buildLrnCache(data, "US", 30, "")
	if len(cache.days) == 0 {
		t.Fatal("expected cached days")
	}
	for _, row := range cache.days[0].Rows {
		if len(row.Sym) >= 7 && row.Sym[:7] == "FUTURE" {
			t.Fatalf("future volume changed historical pool: %s on %s", row.Sym, cache.days[0].Date)
		}
	}
}

func TestHoldingReturnCNExitLimitDownDefersOrSkips(t *testing.T) {
	bars := []factor.Bar{
		{Date: "2026-01-01", Open: 10, High: 10.2, Low: 9.8, Close: 10, Volume: 100},
		{Date: "2026-01-02", Open: 10, High: 10.2, Low: 9.9, Close: 10, Volume: 100},
		{Date: "2026-01-03", Close: 10, Volume: 100}, {Date: "2026-01-04", Close: 10, Volume: 100},
		{Date: "2026-01-05", Close: 10, Volume: 100}, {Date: "2026-01-06", Open: 9, High: 9, Low: 9, Close: 9, Volume: 100},
		{Date: "2026-01-07", Open: 9.2, High: 9.4, Low: 9.1, Close: 9.2, Volume: 100},
	}
	r, ok := holdingReturn5dForMarket(bars, 0, "CN")
	if !ok || math.Abs(r+0.08) > 1e-9 {
		t.Fatalf("deferred exit=(%v,%v), want (-0.08,true)", r, ok)
	}
	if _, ok := holdingReturn5dForMarket(bars[:6], 0, "CN"); ok {
		t.Fatal("exit locked at limit-down beyond available window must be skipped")
	}
}

func TestLearnerTradeCostLiquidityAndMarkets(t *testing.T) {
	for _, m := range []string{"US", "HK", "CN"} {
		high, low := learnerTradeCost(m, 1e10), learnerTradeCost(m, 1e6)
		if !(low > high) {
			t.Fatalf("%s low-liquidity cost %.6f must exceed high-liquidity %.6f", m, low, high)
		}
	}
	if math.Abs(learnerTradeCost("US", 1e10)-.0007) > .00002 || math.Abs(learnerTradeCost("HK", 1e10)-.0012) > .00002 || math.Abs(learnerTradeCost("CN", 1e10)-.00075) > .00002 {
		t.Fatal("high-liquidity baselines must match per-market benchmark")
	}
}

func TestLrnMultiSourceWeightsEvaluatedAndMissingCoverageFallsBack(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &lrnData{fundamental: map[string]map[string]float64{}, sent: map[string]map[string]float64{}, flow: map[string]map[string]float64{}}
	cache := &lrnCache{}
	for day := 0; day < 100; day++ {
		dt := start.AddDate(0, 0, day).Format("2006-01-02")
		d.fundamental[dt] = map[string]float64{}
		d.sent[dt] = map[string]float64{}
		d.flow[dt] = map[string]float64{}
		rows := make([]lrnRowPrecomp, 0, 40)
		for i := 0; i < 40; i++ {
			sym := fmt.Sprintf("S%02d", i)
			good := i >= 30
			ret := -.01
			rating := 40.0
			sentiment := -80.0
			flow := -10.0
			if good {
				ret = .03
				rating = 90
				sentiment = 90
				flow = 10
			}
			d.fundamental[dt][sym] = rating
			d.sent[dt][sym] = sentiment
			d.flow[dt][sym] = flow
			rows = append(rows, lrnRowPrecomp{Sym: sym, Comp: factor.FamilyScore{Profile: "balanced", Trend: 10, PriceAction: 10, Momentum: 10, Breakout: 10, VolumeFlow: 10, Reversion: 10, Volatility: 10, Liquidity: 10, RiskLevel: "low"}, Multi: factor.MultiSourceInputs{HasFundamental: true, RatingScore: rating, HasSentiment: true, SentimentScore: sentiment, HasSectorFlow: true, AnomalyScore: flow}, Ret5: ret, DollarVol20: 1e9})
		}
		cache.days = append(cache.days, lrnDayPrecomp{Idx: day, Date: dt, Rows: rows})
	}
	if got := multiSourceCoverageDays(d, cache); got != 100 {
		t.Fatalf("multi-source coverage=%d, want 100", got)
	}
	base := &lrnCand{Name: "active", Weights: copyWeights(lrnPresets["balanced"]), Rule: "legacy"}
	weights := map[string]float64{}
	for _, f := range lrnFactors {
		weights[f] = lrnPresets["balanced"][f] * .84
	}
	weights["fundamental"], weights["sentiment"], weights["sectorFlow"] = .08, .04, .04
	cand := &lrnCand{Name: "multiFundTilt", Weights: weights, Rule: "legacy"}
	lrnEvalCached(d, cache, "US", base, nil)
	lrnEvalCached(d, cache, "US", cand, nil)
	if cand.All.Ex <= base.All.Ex {
		t.Fatalf("multi-source candidate should capture positive alpha: base=%+v candidate=%+v", base.All, cand.All)
	}
	if selected := evaluateCandidates(d, cache, "US", base, []*lrnCand{cand}); selected != cand {
		t.Fatalf("expected qualified multi-source candidate, selected=%v reason=%s", selected, cand.Why)
	}
	dMissing := &lrnData{sent: map[string]map[string]float64{}, fundamental: map[string]map[string]float64{}, flow: map[string]map[string]float64{}}
	if got := multiSourceCoverageDays(dMissing, cache); got != 0 {
		t.Fatalf("missing sources should report zero coverage, got %d", got)
	}
}
