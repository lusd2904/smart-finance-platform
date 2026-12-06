package jobs

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestEvalPurgedWalkForwardEnforcesGapAndConsistency(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	base := map[string]float64{}
	cand := map[string]float64{}
	dateToIdx := map[string]int{}
	for i := 0; i < 100; i++ {
		dt := start.AddDate(0, 0, i).Format("2006-01-02")
		dateToIdx[dt] = i
		base[dt] = 0.0002
		cand[dt] = 0.0008
	}
	folds, passCount, lastPass := evalPurgedWalkForward(cand, base, lrnMargin, lrnCVFolds, lrnPurgeDays, lrnEmbargoDays)
	if len(folds) != 4 || passCount != 4 || !lastPass {
		t.Fatalf("expected 4/4 passing folds, got len=%d pass=%d last=%v", len(folds), passCount, lastPass)
	}
	for i := 1; i < len(folds); i++ {
		prevEndIdx := dateToIdx[folds[i-1].EndDate]
		curStartIdx := dateToIdx[folds[i].StartDate]
		gap := curStartIdx - prevEndIdx - 1
		if gap < lrnPurgeDays+lrnEmbargoDays {
			t.Fatalf("fold %d->%d gap=%d < purge+embargo (%d)", i, i+1, gap, lrnPurgeDays+lrnEmbargoDays)
		}
	}

	// If the final fold flips negative while earlier folds passed, lastFoldPass must be false
	candLastBad := make(map[string]float64, len(cand))
	for k, v := range cand {
		candLastBad[k] = v
	}
	for i := 80; i < 100; i++ {
		dt := start.AddDate(0, 0, i).Format("2006-01-02")
		candLastBad[dt] = -0.0020
	}
	_, _, lastPassBad := evalPurgedWalkForward(candLastBad, base, lrnMargin, lrnCVFolds, lrnPurgeDays, lrnEmbargoDays)
	if lastPassBad {
		t.Fatal("expected last fold failure when recent 20 days underperform")
	}
}

func TestDeflatedSharpeAndBenjaminiHochbergFDR(t *testing.T) {
	qs := benjaminiHochbergFDR([]float64{0.01, 0.04, 0.03, 0.50})
	if len(qs) != 4 || math.Abs(qs[0]-0.04) > 1e-4 || math.Abs(qs[1]-0.0533) > 1e-3 || math.Abs(qs[2]-0.0533) > 1e-3 {
		t.Fatalf("unexpected BH-FDR q-values: %v", qs)
	}

	// Mild noisy positive drift across 90 days: DSR must shrink as nTrials increases
	diff := make([]float64, 90)
	for i := range diff {
		diff[i] = 0.0006 + 0.0045*math.Sin(float64(i)*1.3)
	}
	d1 := deflatedSharpeRatio(diff, 1)
	d20 := deflatedSharpeRatio(diff, 20)
	d200 := deflatedSharpeRatio(diff, 200)
	if !(d1 > d20 && d20 > d200) {
		t.Fatalf("expected DSR strictly decreasing with nTrials: d1=%.4f d20=%.4f d200=%.4f", d1, d20, d200)
	}
}

func TestEvaluateCandidatesRejectsMultipleTestingNoise(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	base := &lrnCand{Name: "active", Rule: "item2", series: map[string]float64{}}
	weak := &lrnCand{Name: "weak-trial", Rule: "item2", series: map[string]float64{}}
	others := []*lrnCand{weak}

	for i := 0; i < 100; i++ {
		dt := start.AddDate(0, 0, i).Format("2006-01-02")
		base.series[dt] = 0.0001
		// Marginally beats on full mean (+0.025%/day) but noisy oscillations -> fails tStat/DSR/FDR under 25 trials
		weak.series[dt] = 0.00035 + 0.0030*math.Sin(float64(i)*1.7)
	}
	for k := 0; k < 24; k++ {
		c := &lrnCand{Name: fmt.Sprintf("noise-%02d", k), Rule: "item2", series: map[string]float64{}}
		for i := 0; i < 100; i++ {
			dt := start.AddDate(0, 0, i).Format("2006-01-02")
			c.series[dt] = -0.0001
		}
		others = append(others, c)
	}
	// Populate All stats via lrnStats helper
	fillStat := func(c *lrnCand) {
		vals := make([]float64, 0, 100)
		for i := 0; i < 100; i++ {
			vals = append(vals, c.series[start.AddDate(0, 0, i).Format("2006-01-02")])
		}
		c.All = lrnStats(vals, nil, nil)
		c.H1 = lrnStats(vals[:50], nil, nil)
		c.H2 = lrnStats(vals[50:], nil, nil)
	}
	fillStat(base)
	for _, c := range others {
		fillStat(c)
	}

	best := evaluateCandidates(&lrnData{}, &lrnCache{}, "US", base, others)
	if best != nil || weak.Pass {
		t.Fatalf("expected weak noisy candidate to be rejected under DSR/FDR/CV, got best=%+v weak=%+v", best, weak)
	}
}
