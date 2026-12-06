package jobs

import (
	"fmt"
	"math"
	"testing"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func makeSynthBars(n int, startDate time.Time, basePrice, drift, dailyDollarVol float64) []factor.Bar {
	bars := make([]factor.Bar, 0, n)
	px := basePrice
	for i := 0; i < n; i++ {
		dt := startDate.AddDate(0, 0, i).Format("2006-01-02")
		open := px * (1 + 0.001*float64((i%3)-1))
		closePx := px * (1 + drift + 0.004*math.Sin(float64(i)*0.4))
		if closePx <= 1 {
			closePx = 1
		}
		hi := math.Max(open, closePx) * 1.01
		lo := math.Min(open, closePx) * 0.99
		vol := dailyDollarVol / closePx
		bars = append(bars, factor.Bar{
			Date: dt, Open: open, High: hi, Low: lo, Close: closePx, Volume: vol,
		})
		px = closePx
	}
	return bars
}

func TestLrnPresetsNormalizedToOne(t *testing.T) {
	for name, w := range lrnPresets {
		sum := 0.0
		for _, f := range lrnFactors {
			v, ok := w[f]
			if !ok || v <= 0 {
				t.Fatalf("preset %s missing/non-positive factor %s: %v", name, f, w)
			}
			sum += v
		}
		if math.Abs(sum-1.0) > 1e-9 {
			t.Fatalf("preset %s sum=%.12f != 1.0", name, sum)
		}
	}
}

func TestStepTowardNormalizedAndCapped(t *testing.T) {
	act := lrnPresets["balanced"]
	for name, tgt := range lrnPresets {
		got := stepToward(act, tgt)
		sum := 0.0
		for _, f := range lrnFactors {
			sum += got[f]
			if got[f] < 0.0199 {
				t.Fatalf("%s factor %s below floor: %v", name, f, got[f])
			}
		}
		if math.Abs(sum-1.0) > 1e-9 {
			t.Fatalf("%s stepped sum=%.12f != 1.0", name, sum)
		}
		if md := maxDiff(got, act); md > lrnStepCap+1e-9 {
			t.Fatalf("%s maxDiff=%.6f exceeds lrnStepCap=%.2f", name, md, lrnStepCap)
		}
	}
	// Perturbation candidate also stays normalized and capped
	pert := copyWeights(act)
	pert["momentum"] += 0.04
	got := stepToward(act, pert)
	sum := 0.0
	for _, f := range lrnFactors {
		sum += got[f]
	}
	if math.Abs(sum-1.0) > 1e-9 || maxDiff(got, act) > lrnStepCap+1e-9 {
		t.Fatalf("perturb failed normalization/cap: sum=%v md=%v", sum, maxDiff(got, act))
	}
}

func TestHoldingReturn5dOpenAndFallback(t *testing.T) {
	bars := []factor.Bar{
		{Date: "2026-01-01", Open: 100, Close: 100},
		{Date: "2026-01-02", Open: 105, Close: 102}, // T+1 Open = 105
		{Date: "2026-01-03", Open: 106, Close: 107},
		{Date: "2026-01-04", Open: 108, Close: 109},
		{Date: "2026-01-05", Open: 110, Close: 112},
		{Date: "2026-01-06", Open: 113, Close: 126}, // T+5 Close = 126 => 126/105 - 1 = 0.20
	}
	r, ok := holdingReturn5d(bars, 0)
	if !ok || math.Abs(r-0.20) > 1e-9 {
		t.Fatalf("got (%.6f, %v), want (0.20, true)", r, ok)
	}
	// Missing T+1 Open falls back to T+1 Close (102) => 126/102 - 1
	bars[1].Open = 0
	r2, ok2 := holdingReturn5d(bars, 0)
	want := 126.0/102.0 - 1.0
	if !ok2 || math.Abs(r2-want) > 1e-9 {
		t.Fatalf("fallback got (%.6f, %v), want (%.6f, true)", r2, ok2, want)
	}
}

func TestLrnCacheRollingTop80NoLookAhead(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	nDays := 160
	d := &lrnData{
		bars: map[string][]factor.Bar{},
		idx:  map[string]map[string]int{},
		sent: map[string]map[string]float64{},
	}
	// Index symbol should be skipped
	d.bars["^GSPC"] = makeSynthBars(nDays, start, 5000, 0.001, 1e12)

	// 80 liquid symbols (Turnover=0 -> falls back to Close*Volume = 1e7)
	for i := 0; i < 80; i++ {
		sym := fmt.Sprintf("LIQ%02d", i)
		d.bars[sym] = makeSynthBars(nDays, start, 50+float64(i%10), 0.001, 1e7)
	}
	// 20 illiquid symbols before day 110 (1e5), exploding to 1e9 AFTER day 110
	for i := 0; i < 20; i++ {
		sym := fmt.Sprintf("LATE%02d", i)
		b := makeSynthBars(nDays, start, 30, 0.001, 1e5)
		for k := 110; k < nDays; k++ {
			b[k].Turnover = 1e9
		}
		d.bars[sym] = b
	}
	for k := 0; k < nDays; k++ {
		d.dates = append(d.dates, start.AddDate(0, 0, k).Format("2006-01-02"))
	}
	for sym, b := range d.bars {
		d.idx[sym] = map[string]int{}
		for i, x := range b {
			d.idx[sym][x.Date] = i
		}
	}

	cache := buildLrnCache(d, "US", 120, "")
	if len(cache.days) == 0 {
		t.Fatal("expected non-empty precomputed cache")
	}
	dayEarly := cache.days[0] // ~day 60 (< 110)
	if len(dayEarly.Rows) != lrnPoolCap {
		t.Fatalf("expected pool cap %d on early day, got %d", lrnPoolCap, len(dayEarly.Rows))
	}
	for _, r := range dayEarly.Rows {
		if r.Sym == "^GSPC" {
			t.Fatal("index symbol leaked into pool")
		}
		if len(r.Sym) >= 4 && r.Sym[:4] == "LATE" {
			t.Fatalf("look-ahead leak: %s entered pool on %s before its volume spike", r.Sym, dayEarly.Date)
		}
	}
	// Late day (after day 130, so trailing 20d includes 1e9) must include LATE symbols
	dayLate := cache.days[len(cache.days)-1]
	lateCount := 0
	for _, r := range dayLate.Rows {
		if len(r.Sym) >= 4 && r.Sym[:4] == "LATE" {
			lateCount++
		}
	}
	if lateCount != 20 {
		t.Fatalf("expected all 20 LATE symbols in pool by %s, got %d", dayLate.Date, lateCount)
	}
}

func TestPrecompCacheMatchesDirectScore(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	bars := makeSynthBars(90, start, 100, 0.002, 5e7)
	w := lrnPresets["pullbackA"]
	m := factor.ComputeCoreMetrics(bars)
	if !m.OK {
		t.Fatal(m.Reason)
	}
	comp := factor.ExtractFamilyComponents(m, "balanced", "HK")
	cachedScore := factor.CombineFamilies(comp, w)
	directRes := factor.ComputeCoreFromKlines(bars, "balanced", w, "HK")
	if !directRes.OK {
		t.Fatal(directRes.Reason)
	}
	if math.Abs(cachedScore.Total-directRes.Score.Total) > 1e-9 {
		t.Fatalf("cached score %.6f != direct score %.6f", cachedScore.Total, directRes.Score.Total)
	}
}

func TestRuleSwitchEvaluatesOnSameSentimentCoveredSubset(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := &lrnData{sent: map[string]map[string]float64{}}
	cache := &lrnCache{}

	// 100 days total: first 50 days have no sentiment coverage; last 50 days (>= lrnMinRule=40) have sentiment.
	// S00..S09 have slightly lower factorScore (58, HOLD) than S10..S39 (60, HOLD), so legacy always picks S10..S19.
	// On the 50 sentiment-covered days, S00..S09 have +95 sentiment (item2 pickScore=68.5 -> picked!) and positive Ret5 (+0.04),
	// while S10..S39 have -80 sentiment (item2 pickScore=47.5) and flat/negative Ret5 (-0.01).
	for dayIdx := 0; dayIdx < 100; dayIdx++ {
		dt := start.AddDate(0, 0, dayIdx).Format("2006-01-02")
		rows := make([]lrnRowPrecomp, 0, 40)
		covered := dayIdx >= 50
		if covered {
			d.sent[dt] = map[string]float64{}
		}
		for i := 0; i < 40; i++ {
			sym := fmt.Sprintf("S%02d", i)
			fVal := 10.0 // factorScore = 60, HOLD
			ret5 := -0.01 - 0.002*math.Sin(float64(dayIdx))
			if i < 10 {
				fVal = 8.0 // factorScore = 58, HOLD (so legacy ignores S00..S09)
				if covered {
					ret5 = 0.04 + 0.005*math.Cos(float64(dayIdx))
				}
			}
			if covered {
				if i < 10 {
					d.sent[dt][sym] = 95.0
				} else {
					d.sent[dt][sym] = -80.0
				}
			}
			rows = append(rows, lrnRowPrecomp{
				Sym: sym,
				Comp: factor.FamilyScore{
					Profile: "balanced", Trend: fVal, PriceAction: fVal, Momentum: fVal, Breakout: fVal,
					VolumeFlow: fVal, Reversion: fVal, Volatility: fVal, Liquidity: fVal,
					TrendDirection: "sideways", RiskLevel: "low",
				},
				Ret5: ret5,
			})
		}
		cache.days = append(cache.days, lrnDayPrecomp{Date: dt, Rows: rows})
	}

	base := &lrnCand{Name: "active", Weights: copyWeights(lrnPresets["balanced"]), Rule: "legacy"}
	cand := &lrnCand{Name: "rule:item2", Weights: copyWeights(lrnPresets["balanced"]), Rule: "item2"}
	lrnEvalCached(d, cache, "US", base, nil)
	lrnEvalCached(d, cache, "US", cand, nil)

	best := evaluateCandidates(d, cache, "US", base, []*lrnCand{cand})
	if best == nil || !cand.Pass {
		t.Fatalf("expected item2 rule switch to pass on sentiment-covered subset; why=%q cand=%+v", cand.Why, cand.All)
	}
	if cand.All.Days != 50 {
		t.Fatalf("expected cand evaluated on 50 covered days, got %d", cand.All.Days)
	}
	if cand.TStat < lrnMinTStat {
		t.Fatalf("expected tStat >= %.2f, got %.4f", lrnMinTStat, cand.TStat)
	}

	// Verify insufficient coverage (< lrnMinRule) is rejected
	dLow := &lrnData{sent: map[string]map[string]float64{}}
	for dayIdx := 50; dayIdx < 65; dayIdx++ {
		dt := cache.days[dayIdx].Date
		dLow.sent[dt] = d.sent[dt]
	}
	candLow := &lrnCand{Name: "rule:item2", Weights: copyWeights(lrnPresets["balanced"]), Rule: "item2"}
	lrnEvalCached(dLow, cache, "US", candLow, nil)
	if got := evaluateCandidates(dLow, cache, "US", base, []*lrnCand{candLow}); got != nil {
		t.Fatalf("expected rejection with only 15 covered days, got %+v", got)
	}
}

func TestPairedNeweyWestTStat(t *testing.T) {
	ref := map[string]float64{}
	cand := map[string]float64{}
	for i := 0; i < 80; i++ {
		dt := fmt.Sprintf("2026-01-%02d", i+1)
		ref[dt] = 0.001
		cand[dt] = 0.001
	}
	if ts := pairedNeweyWestTStat(cand, ref, 4); ts != 0 {
		t.Fatalf("identical series should have tStat=0, got %v", ts)
	}
	for i := 0; i < 80; i++ {
		dt := fmt.Sprintf("2026-01-%02d", i+1)
		cand[dt] = 0.001 + 0.0005 + 0.0001*math.Sin(float64(i))
	}
	if ts := pairedNeweyWestTStat(cand, ref, 4); ts < lrnMinTStat {
		t.Fatalf("consistent outperformance should have tStat >= 1.5, got %v", ts)
	}
	// Constant strictly positive diff (zero variance) should be positive significant, not 0
	for i := 0; i < 80; i++ {
		dt := fmt.Sprintf("2026-01-%02d", i+1)
		cand[dt] = 0.002
	}
	if ts := pairedNeweyWestTStat(cand, ref, 4); ts < lrnMinTStat {
		t.Fatalf("zero-variance positive diff should have high tStat, got %v", ts)
	}
}

func TestDemoteCooldownAndMarketLocalTimezone(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if !inDemoteCooldown(now.Add(-27*24*time.Hour), now) {
		t.Fatal("27 days since demotion should still be in 28d cooldown")
	}
	if inDemoteCooldown(now.Add(-28*24*time.Hour), now) {
		t.Fatal("28 days since demotion should have exited cooldown")
	}
	if inDemoteCooldown(time.Time{}, now) {
		t.Fatal("zero demotion time should not be in cooldown")
	}

	// 2026-11-11 02:00 UTC is 2026-11-10 21:00 EST (US) and 2026-11-11 10:00 CST/HKT
	utcTs := time.Date(2026, 11, 11, 2, 0, 0, 0, time.UTC)
	if got := activationTradeDate(utcTs, "US"); got != "2026-11-10" {
		t.Fatalf("US activation date got %s want 2026-11-10", got)
	}
	if got := activationTradeDate(utcTs, "HK"); got != "2026-11-11" {
		t.Fatalf("HK activation date got %s want 2026-11-11", got)
	}
	if got := activationTradeDate(utcTs, "CN"); got != "2026-11-11" {
		t.Fatalf("CN activation date got %s want 2026-11-11", got)
	}
}

func TestLrnEvalBuyPriorityBeforeHigherHoldPickScore(t *testing.T) {
	// 10 BUY symbols (factorScore=63, sent=0 -> pickScore=59.75, Ret5=+0.05)
	// 20 HOLD symbols (factorScore=60, sent=+100 -> pickScore=70.00, Ret5=-0.05)
	// BUY-first ordering picks the 10 BUY symbols (ex > 0), whereas pickScore-only would pick HOLD (ex < 0).
	rows := make([]lrnRowPrecomp, 0, 30)
	sentDay := map[string]float64{}
	for i := 0; i < 10; i++ {
		sym := fmt.Sprintf("BUY%02d", i)
		rows = append(rows, lrnRowPrecomp{
			Sym: sym,
			Comp: factor.FamilyScore{
				Profile: "balanced", Trend: 13, PriceAction: 13, Momentum: 13, Breakout: 13,
				VolumeFlow: 13, Reversion: 13, Volatility: 13, Liquidity: 13,
				TrendDirection: "up", RiskLevel: "low",
			},
			Ret5: 0.05,
		})
		sentDay[sym] = 0.0 // normalized 50 => pickScore = 0.75*63 + 0.25*50 = 59.75
	}
	for i := 0; i < 20; i++ {
		sym := fmt.Sprintf("HLD%02d", i)
		rows = append(rows, lrnRowPrecomp{
			Sym: sym,
			Comp: factor.FamilyScore{
				Profile: "balanced", Trend: 10, PriceAction: 10, Momentum: 10, Breakout: 10,
				VolumeFlow: 10, Reversion: 10, Volatility: 10, Liquidity: 10,
				TrendDirection: "sideways", RiskLevel: "low",
			},
			Ret5: -0.05,
		})
		sentDay[sym] = 100.0 // normalized 100 => pickScore = 0.75*60 + 0.25*100 = 70.00
	}
	d := &lrnData{sent: map[string]map[string]float64{"2026-06-01": sentDay}}
	cache := &lrnCache{days: []lrnDayPrecomp{{Date: "2026-06-01", Rows: rows}}}
	cand := &lrnCand{Name: "test", Weights: copyWeights(lrnPresets["balanced"]), Rule: "item2"}
	lrnEvalCached(d, cache, "US", cand, nil)
	if cand.All.Days != 1 || cand.All.Ex <= 0 {
		t.Fatalf("expected positive excess from BUY priority ordering, got %+v", cand.All)
	}
}

func TestLrnCostAlignedAndHoldingUntradableFilter(t *testing.T) {
	if math.Abs(2*lrnCost["US"]*100-0.14) > 1e-6 || math.Abs(2*lrnCost["HK"]*100-0.24) > 1e-6 || math.Abs(2*lrnCost["CN"]*100-0.15) > 1e-6 {
		t.Fatalf("2*lrnCost should match algo.py BT_COST_PCT: %+v", lrnCost)
	}

	// Suspended T+1 bar (Volume=0, High=Low>0) -> skipped
	suspBars := []factor.Bar{
		{Date: "2026-01-01", Open: 10, High: 10.2, Low: 9.8, Close: 10, Volume: 1000},
		{Date: "2026-01-02", Open: 10, High: 10.0, Low: 10.0, Close: 10, Volume: 0},
		{Date: "2026-01-03", Open: 10, High: 10.5, Low: 9.9, Close: 10.4, Volume: 1000},
		{Date: "2026-01-04", Open: 10.4, High: 10.6, Low: 10.1, Close: 10.5, Volume: 1000},
		{Date: "2026-01-05", Open: 10.5, High: 10.8, Low: 10.2, Close: 10.7, Volume: 1000},
		{Date: "2026-01-06", Open: 10.7, High: 11.2, Low: 10.6, Close: 11.0, Volume: 1000},
	}
	if _, ok := holdingReturn5dForMarket(suspBars, 0, "US"); ok {
		t.Fatal("suspended T+1 bar should be skipped")
	}

	// CN one-line limit-up T+1 bar -> skipped for CN, allowed for US
	cnLimitBars := []factor.Bar{
		{Date: "2026-01-01", Open: 10, High: 10.1, Low: 9.9, Close: 10.0, Volume: 1000},
		{Date: "2026-01-02", Open: 11.0, High: 11.0, Low: 11.0, Close: 11.0, Volume: 500},
		{Date: "2026-01-03", Open: 11.2, High: 11.5, Low: 11.1, Close: 11.4, Volume: 1000},
		{Date: "2026-01-04", Open: 11.4, High: 11.6, Low: 11.2, Close: 11.5, Volume: 1000},
		{Date: "2026-01-05", Open: 11.5, High: 11.8, Low: 11.3, Close: 11.7, Volume: 1000},
		{Date: "2026-01-06", Open: 11.7, High: 12.1, Low: 11.6, Close: 12.0, Volume: 1000},
	}
	if _, ok := holdingReturn5dForMarket(cnLimitBars, 0, "CN"); ok {
		t.Fatal("CN one-line limit-up T+1 bar should be skipped")
	}
	if _, ok := holdingReturn5dForMarket(cnLimitBars, 0, "US"); !ok {
		t.Fatal("US should allow gap-up T+1 bar with volume > 0")
	}
}
