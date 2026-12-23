package jobs

import (
	"fmt"
	"math"
	"testing"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func TestLrnP4NormalizeRetainsElevenDimensions(t *testing.T) {
	w := map[string]float64{"trend": .1, "priceAction": .1, "momentum": .1, "breakout": .1, "volumeFlow": .1, "reversion": .1, "volatility": .1, "liquidity": .1, "fundamental": .1, "sentiment": .1, "sectorFlow": .1}
	n := lrnP4NormalizeWeights(w)
	if len(n) != 11 {
		t.Fatalf("normalized dimensions=%d, want 11: %v", len(n), n)
	}
	for k, v := range w {
		want := v / 1.1
		if math.Abs(n[k]-want) > 1e-9 {
			t.Fatalf("weight %s normalized incorrectly: got %v want %v", k, n[k], want)
		}
	}
}

func TestLrnP4ResearchScaleNormalization(t *testing.T) {
	if got := lrnP4ScaleTotal(24); math.Abs(got-80) > 1e-9 {
		t.Fatalf("total score scale=%v, want 80", got)
	}
	if got := lrnP4ScaleSubscore(4.2); math.Abs(got-84) > 1e-9 {
		t.Fatalf("subscore scale=%v, want 84", got)
	}
	if got := lrnP4ScaleUpside(.25); math.Abs(got-25) > 1e-9 {
		t.Fatalf("target upside scale=%v, want 25", got)
	}
}

func TestLrnP4MissingMultiSourceRenormalizesDuringEvaluation(t *testing.T) {
	cache := &lrnCache{}
	for day := 0; day < 32; day++ {
		rows := make([]lrnRowPrecomp, 30)
		for i := range rows {
			comp := factor.FamilyScore{Trend: 10, PriceAction: 10, Momentum: 10, Breakout: 10, VolumeFlow: 10, Reversion: 10, Volatility: 10, Liquidity: 10, RiskLevel: "low"}
			rows[i] = lrnRowPrecomp{Sym: fmt.Sprintf("S%02d", i), Comp: comp, Ret5: .01, DollarVol20: 1e9}
		}
		cache.days = append(cache.days, lrnDayPrecomp{Idx: day, Date: shiftDate("2026-01-01", day), Rows: rows})
	}
	w := map[string]float64{"trend": .2, "priceAction": .1, "momentum": .2, "breakout": .1, "volumeFlow": .1, "reversion": .1, "volatility": .1, "liquidity": .1, "fundamental": .04, "sentiment": .03, "sectorFlow": .03}
	c := &lrnCand{Weights: w, Rule: "legacy"}
	lrnEvalCached(&lrnData{sent: map[string]map[string]float64{}}, cache, "US", c, nil)
	if c.All.Days != 32 || len(c.series) != 32 {
		t.Fatalf("missing-source evaluation skipped dates: days=%d series=%d", c.All.Days, len(c.series))
	}
	techWeights := map[string]float64{}
	for key, value := range w {
		if key != "fundamental" && key != "sentiment" && key != "sectorFlow" {
			techWeights[key] = value
		}
	}
	tech := &lrnCand{Weights: techWeights, Rule: "legacy"}
	lrnEvalCached(&lrnData{sent: map[string]map[string]float64{}}, cache, "US", tech, nil)
	for date, value := range c.series {
		if math.Abs(value-tech.series[date]) > 1e-10 {
			t.Fatalf("missing-source weights were not renormalized on %s: multi=%v tech=%v", date, value, tech.series[date])
		}
	}
}

func TestLrnP4SingleTicketCostMean(t *testing.T) {
	dvs := []float64{1e6, 1e8, 1e10}
	meanCost := 0.0
	for _, dv := range dvs {
		meanCost += learnerTradeCost("US", dv) / float64(len(dvs))
	}
	meanDV := (dvs[0] + dvs[1] + dvs[2]) / 3
	if math.Abs(meanCost-learnerTradeCost("US", meanDV)) < 1e-7 {
		t.Fatal("test liquidity values must expose Jensen effect")
	}
	if !(meanCost > learnerTradeCost("US", meanDV)) {
		t.Fatalf("mean per-ticket cost=%v should exceed cost at mean volume=%v", meanCost, learnerTradeCost("US", meanDV))
	}
}

func TestLrnP4EvaluationChargesMeanPerTicketCost(t *testing.T) {
	rows := make([]lrnRowPrecomp, 30)
	meanReturn, pickedReturn, pickedCost := 0.0, 0.0, 0.0
	for i := range rows {
		r := .01 + float64(i)*.001
		dv := 1e6 + float64(i)*1e8
		rows[i] = lrnRowPrecomp{Sym: fmt.Sprintf("S%02d", i), Comp: factor.FamilyScore{Trend: 10, PriceAction: 10, Momentum: 10, Breakout: 10, VolumeFlow: 10, Reversion: 10, Volatility: 10, Liquidity: 10}, Ret5: r, DollarVol20: dv}
		meanReturn += r / float64(len(rows))
		if i < lrnTopN {
			pickedReturn += r / float64(lrnTopN)
			pickedCost += learnerTradeCost("US", dv) / float64(lrnTopN)
		}
	}
	cache := &lrnCache{days: []lrnDayPrecomp{{Date: "2026-01-01", Rows: rows}}}
	c := &lrnCand{Weights: copyWeights(lrnPresets["balanced"]), Rule: "legacy"}
	lrnEvalCached(&lrnData{sent: map[string]map[string]float64{}}, cache, "US", c, nil)
	want := (pickedReturn - meanReturn - 2*pickedCost) / float64(lrnHoldDays)
	if got := c.series["2026-01-01"]; math.Abs(got-want) > 1e-12 {
		t.Fatalf("evaluation net return=%v, want per-ticket cost result %v", got, want)
	}
}

func TestLrnP4DSRUsesHACAndTrialVariance(t *testing.T) {
	independent := make([]float64, 80)
	clustered := make([]float64, 80)
	for i := range independent {
		if i%2 == 0 {
			independent[i] = .01
		} else {
			independent[i] = -.008
		}
		if (i/10)%2 == 0 {
			clustered[i] = .01
		} else {
			clustered[i] = -.008
		}
	}
	if v, _ := lrnP4HACVariance(clustered, 4); v <= 0 {
		t.Fatal("expected positive HAC long-run variance")
	}
	base := lrnP4DeflatedSharpeRatio(independent, 20, 0)
	deflated := lrnP4DeflatedSharpeRatio(independent, 20, .25)
	if !(deflated < base) {
		t.Fatalf("trial Sharpe variance did not deflate DSR: base=%v variance-adjusted=%v", base, deflated)
	}
	if lrnP4DeflatedSharpeRatio(clustered, 20, 0) == base {
		t.Fatal("overlap HAC correction should change DSR for clustered returns")
	}
}

func TestLrnP4MonitorUsesOnlySharedDates(t *testing.T) {
	active := map[string]float64{"2026-01-01": .001, "2026-01-02": -.004, "2026-01-03": -.003}
	previous := map[string]float64{"2026-01-02": .001, "2026-01-03": .001, "2026-01-04": .2}
	dates := sharedSortedDates(active, previous)
	if len(dates) != 2 || dates[0] != "2026-01-02" || dates[1] != "2026-01-03" {
		t.Fatalf("monitor pair dates=%v", dates)
	}
	if pairedNeweyWestTStat(active, previous, lrnHoldDays-1) >= 0 {
		t.Fatal("expected active to underperform on shared dates")
	}
}

func TestLrnP4EWMAAndThompsonExplorationAreStable(t *testing.T) {
	cache := &lrnCache{}
	for day := 0; day < 45; day++ {
		rows := make([]lrnRowPrecomp, 20)
		for i := range rows {
			ret := -.01
			if i >= 10 {
				ret = .02
			}
			score := float64(i)
			rows[i] = lrnRowPrecomp{Sym: fmt.Sprintf("S%02d", i), Comp: factor.FamilyScore{Trend: score, PriceAction: 10 - score, Momentum: score, Breakout: score, VolumeFlow: score, Reversion: score, Volatility: score, Liquidity: score}, Multi: factor.MultiSourceInputs{HasFundamental: true, RatingScore: score, HasSentiment: true, SentimentScore: score, HasSectorFlow: true, AnomalyScore: score}, Ret5: ret}
		}
		cache.days = append(cache.days, lrnDayPrecomp{Idx: day, Date: shiftDate("2026-01-01", day), Rows: rows})
	}
	prior := factor.DefaultMultiSourceWeights("US")
	ewma := lrnP4ExploreWeights(cache, prior, 0)
	if len(ewma) != 1 {
		t.Fatalf("EWMA candidate count=%d", len(ewma))
	}
	if maxDiff(lrnP4NormalizeWeights(prior), ewma[0]) > lrnStepCap+1e-8 {
		t.Fatal("EWMA candidate exceeded per-factor step cap")
	}
	a, b := lrnP4ExploreWeights(cache, prior, 12345), lrnP4ExploreWeights(cache, prior, 12345)
	if len(a) < 2 || len(a) > 3 || len(a) != len(b) {
		t.Fatalf("Thompson exploration arm count=%d", len(a))
	}
	for i := range a {
		for key, value := range a[i] {
			if math.Abs(b[i][key]-value) > 1e-12 {
				t.Fatalf("fixed Thompson seed changed %s: got %v want %v", key, b[i][key], value)
			}
		}
		if len(a[i]) != len(b[i]) {
			t.Fatal("fixed Thompson seed changed candidate dimensions")
		}
	}
}

func TestLrnPromoteNeverDowngradesToLegacyAndSeedNotFixed(t *testing.T) {
	techOnly := map[string]float64{"trend": 0.3, "momentum": 0.7}
	multi := factor.DefaultMultiSourceWeights("US")
	for _, mode := range []string{factor.ModeCSNeutralV1, factor.ModeLegacy, ""} {
		if got := lrnResolvePromotedScoringMode(mode, techOnly); got == factor.ModeLegacy {
			t.Fatalf("lrnResolvePromotedScoringMode(%q, techOnly) = %q, must never downgrade to ModeLegacy", mode, got)
		}
		if got := lrnResolvePromotedScoringMode(mode, multi); got != factor.ModeCSNeutralV1 {
			t.Fatalf("lrnResolvePromotedScoringMode(%q, multi) = %q, want %q", mode, got, factor.ModeCSNeutralV1)
		}
	}
	s1, s2 := lrnCryptoSeed(), lrnCryptoSeed()
	if s1 == 0 || s2 == 0 || s1 == 0x4c524e5034 || s2 == 0x4c524e5034 {
		t.Fatalf("invalid crypto Thompson seeds: %d %d", s1, s2)
	}
	if s1 == s2 {
		if s3 := lrnCryptoSeed(); s3 == s1 {
			t.Fatalf("Thompson seed appears constant: %d", s1)
		}
	}
}
