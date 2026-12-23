package quantfactor_test

import (
	"fmt"
	"math"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func TestWinsorizeMADAndNaNPreservation(t *testing.T) {
	xs := []float64{10, 11, 12, 11.5, 10.5, 12.5, math.NaN(), 500}
	out := quantfactor.WinsorizeMAD(xs, 3.5)
	if !math.IsNaN(out[6]) {
		t.Fatal("expected NaN position preserved")
	}
	if out[7] >= 500 || out[7] > 25 {
		t.Fatalf("expected outlier 500 clipped cleanly, got %v", out[7])
	}
	if math.Abs(out[0]-10) > 1e-9 || math.Abs(out[2]-12) > 1e-9 {
		t.Fatalf("normal values should not be altered: %v", out)
	}

	// MAD == 0 (many identical values) must fall back to std instead of clipping valid dispersion
	sparse := []float64{5, 5, 5, 5, 5, 5, 8}
	wSparse := quantfactor.WinsorizeMAD(sparse, 3.5)
	if wSparse[6] < 7.0 {
		t.Fatalf("MAD==0 std fallback should preserve reasonable high value, got %v", wSparse[6])
	}
}

func TestNeutralizeOLSOrthogonalToIndustryAndLogCap(t *testing.T) {
	// Generate synthetic raw signal heavily biased by industry fixed effects and ln(marketCap) + pure alpha
	industries := []string{"Tech", "Tech", "Tech", "Tech", "Finance", "Finance", "Finance", "Finance", "Energy", "Energy", "Energy", "Energy"}
	logCaps := []float64{24, 25, 26, 27, 23, 24, 25, 26, 22, 23, 24, 25}
	pureAlpha := []float64{-3, 1, -1, 3, -2, 2, 0, 0, 1, -2, 3, -2}
	indBias := map[string]float64{"Tech": 20.0, "Finance": -10.0, "Energy": 5.0}

	raw := make([]float64, len(industries))
	for i := range raw {
		raw[i] = indBias[industries[i]] + 4.0*(logCaps[i]-24.5) + pureAlpha[i]
	}

	resid := quantfactor.NeutralizeOLS(raw, industries, logCaps)

	// 1. Mean residual inside each modeled industry must be ~0
	byInd := map[string][]float64{}
	for i, ind := range industries {
		byInd[ind] = append(byInd[ind], resid[i])
	}
	for ind, vals := range byInd {
		s := 0.0
		for _, v := range vals {
			s += v
		}
		if math.Abs(s/float64(len(vals))) > 1e-3 {
			t.Fatalf("industry %s residual mean = %v, want ~0", ind, s/float64(len(vals)))
		}
	}

	// 2. Correlation with logCap must be ~0
	var mx, my float64
	for i := range resid {
		mx += logCaps[i]
		my += resid[i]
	}
	mx /= float64(len(resid))
	my /= float64(len(resid))
	var cov, vx, vy float64
	for i := range resid {
		dx := logCaps[i] - mx
		dy := resid[i] - my
		cov += dx * dy
		vx += dx * dx
		vy += dy * dy
	}
	corr := cov / math.Sqrt(vx*vy)
	if math.Abs(corr) > 1e-3 {
		t.Fatalf("residual still correlated with logCap: corr=%v", corr)
	}
}

func TestNeutralizeOLSRobustToExtremeOutlier(t *testing.T) {
	industries := make([]string, 11)
	logCaps := make([]float64, 11)
	normalAlpha := []float64{-4, -1, 2, -3, 0, 3, -2, 1, 4, 0}
	normalValues := make([]float64, len(normalAlpha))
	for i, alpha := range normalAlpha {
		industries[i] = "Tech"
		logCaps[i] = float64(20 + i)
		normalValues[i] = 100 + 2*(logCaps[i]-25) + alpha
	}
	industries[10] = "Tech"
	logCaps[10] = 29.0
	values := append(append([]float64(nil), normalValues...), 0)
	sigma := sampleStdForTest(normalAlpha)
	values[10] = 100 + 2*(logCaps[10]-25) + 50*sigma

	robust := quantfactor.NeutralizeOLS(values, industries, logCaps)
	cleanReference := ordinaryCapResidualsForTest(normalValues, logCaps[:len(normalValues)])
	ordinary := ordinaryCapResidualsForTest(values, logCaps)
	robustError, ordinaryError := 0.0, 0.0
	robustInversions, ordinaryInversions := 0, 0
	for i := 0; i < len(normalAlpha); i++ {
		for j := i + 1; j < len(normalAlpha); j++ {
			refOrder := cleanReference[i] < cleanReference[j]
			if (robust[i] < robust[j]) != refOrder {
				robustInversions++
			}
			if (ordinary[i] < ordinary[j]) != refOrder {
				ordinaryInversions++
			}
		}
		dRobust := robust[i] - cleanReference[i]
		dOrdinary := ordinary[i] - cleanReference[i]
		robustError += dRobust * dRobust
		ordinaryError += dOrdinary * dOrdinary
	}
	if robustError >= ordinaryError*0.25 {
		t.Fatalf("robust residual error %.3f should be substantially below ordinary OLS %.3f", math.Sqrt(robustError/10), math.Sqrt(ordinaryError/10))
	}
	if robustInversions >= ordinaryInversions {
		t.Fatalf("robust ordering had %d inversions, ordinary OLS had %d", robustInversions, ordinaryInversions)
	}
}

func TestMultiSourceABSABeliefSignals(t *testing.T) {
	base := quantfactor.MultiSourceInputs{
		HasSentiment: true, SentimentScore: 90, ABSAScore: 0.8, TSZScore: 1,
		CSRank: 0.8, Divergence: 1, PropagatedScore: 0.6,
	}
	_, baseScore, _ := quantfactor.ComputeMultiSourceFamilies(base)
	zeroFields := base
	zeroFields.ABSASurprise = 0
	zeroFields.ABSANovelty = 0
	_, zeroScore, _ := quantfactor.ComputeMultiSourceFamilies(zeroFields)
	if math.Float64bits(*baseScore) != math.Float64bits(*zeroScore) {
		t.Fatalf("zero ABSA belief fields changed sentiment: base=%v zero=%v", *baseScore, *zeroScore)
	}

	positive := base
	positive.ABSASurprise = 0.8
	positive.ABSANovelty = 1
	negative := positive
	negative.ABSASurprise = -0.8
	_, positiveScore, _ := quantfactor.ComputeMultiSourceFamilies(positive)
	_, negativeScore, _ := quantfactor.ComputeMultiSourceFamilies(negative)
	if *positiveScore <= *baseScore || *negativeScore >= *baseScore {
		t.Fatalf("surprise direction did not modulate sentiment as expected: base=%v positive=%v negative=%v", *baseScore, *positiveScore, *negativeScore)
	}

	highRisk := positive
	highRisk.HighRiskCount = 1
	_, riskScore, _ := quantfactor.ComputeMultiSourceFamilies(highRisk)
	if *riskScore > 35 {
		t.Fatalf("high-risk sentiment score=%v, want <= 35", *riskScore)
	}
}

func ordinaryCapResidualsForTest(values, caps []float64) []float64 {
	meanX, meanY := 0.0, 0.0
	for i := range values {
		meanX += caps[i]
		meanY += values[i]
	}
	meanX /= float64(len(values))
	meanY /= float64(len(values))
	numerator, denominator := 0.0, 0.0
	for i := range values {
		dx := caps[i] - meanX
		numerator += dx * (values[i] - meanY)
		denominator += dx * dx
	}
	slope := numerator / denominator
	out := make([]float64, len(values))
	for i := range values {
		out[i] = values[i] - (meanY + slope*(caps[i]-meanX))
	}
	return out
}

func sampleStdForTest(values []float64) float64 {
	mean := 0.0
	for _, v := range values {
		mean += v
	}
	mean /= float64(len(values))
	sum := 0.0
	for _, v := range values {
		d := v - mean
		sum += d * d
	}
	return math.Sqrt(sum / float64(len(values)-1))
}

func TestMultiSourceDynamicRenormAndScoreCrossSectionModes(t *testing.T) {
	rows := make([]quantfactor.CrossSectionInput, 10)
	for i := 0; i < 10; i++ {
		ind := "Semiconductor"
		if i%2 == 1 {
			ind = "Bank"
		}
		mcap := 1e10 * float64(i+1)
		comp := quantfactor.FamilyScore{
			Profile:     "balanced",
			Trend:       float64(-20 + i*5),
			PriceAction: float64(-10 + i*3),
			Momentum:    float64(-15 + i*4),
			Breakout:    float64(-8 + i*2),
			VolumeFlow:  float64(-5 + i*2),
			Reversion:   float64(10 - i*2),
			Volatility:  float64(5 + (i % 3)),
			Liquidity:   float64(10 + i),
		}
		multi := quantfactor.MultiSourceInputs{
			HasFundamental:  i < 6, // half uncovered -> must NOT suffer 0 penalty!
			RatingScore:     72 + float64(i),
			ValuationScore:  60,
			GrowthScore:     70,
			QualityScore:    65,
			TargetUpside:    18,
			HasSentiment:    true,
			SentimentScore:  float64(-30 + i*10),
			ABSAScore:       0.4,
			TSZScore:        1.2,
			HasSectorFlow:   true,
			SectorHeatScore: 65,
			AnomalyScore:    30,
		}
		rows[i] = quantfactor.CrossSectionInput{
			Symbol:     fmt.Sprintf("SYM%d", i),
			Market:     "US",
			Industry:   ind,
			MarketCap:  mcap,
			Components: comp,
			Multi:      multi,
		}
	}

	// CS Neutral v1 mode
	resCS := quantfactor.ScoreCrossSection(rows, nil, quantfactor.CrossSectionOptions{Mode: quantfactor.ModeCSNeutralV1})
	if len(resCS) != 10 {
		t.Fatalf("expected 10 outputs, got %d", len(resCS))
	}
	for i, r := range resCS {
		if !r.Score.Neutralized || r.Score.ScoringMode != quantfactor.ModeCSNeutralV1 {
			t.Fatalf("row %d expected neutralized cs_neutral_v1, got %+v", i, r.Score)
		}
		if r.Score.Sentiment == nil || r.Score.SectorFlow == nil {
			t.Fatalf("row %d expected sentiment & sectorFlow populated", i)
		}
		if i >= 6 && r.Score.Fundamental != nil {
			t.Fatalf("row %d without fundamental coverage must keep nil Fundamental", i)
		}
		if r.Score.CSZScore == nil || r.Score.CSPercentile == nil {
			t.Fatalf("row %d missing CSZScore or CSPercentile", i)
		}
	}
	// Top momentum uncovered fundamental row (i=9) must remain near top, proving dynamic re-normalization
	if resCS[9].Score.Total <= resCS[6].Score.Total {
		t.Fatalf("expected SYM9 (%v) > SYM6 (%v) even without fundamental coverage", resCS[9].Score.Total, resCS[6].Score.Total)
	}

	// Legacy switch fallback
	resLeg := quantfactor.ScoreCrossSection(rows, nil, quantfactor.CrossSectionOptions{Mode: quantfactor.ModeLegacy})
	for i, r := range resLeg {
		if r.Score.Neutralized || r.Score.ScoringMode != quantfactor.ModeLegacy {
			t.Fatalf("row %d expected legacy mode, got %+v", i, r.Score)
		}
		if r.Score.Total != r.RawTotal {
			t.Fatalf("row %d legacy total=%v != rawTotal=%v", i, r.Score.Total, r.RawTotal)
		}
	}

	// Small cross-section (< MinCrossSection) automatically falls back to legacy cleanly
	smallRes := quantfactor.ScoreCrossSection(rows[:4], nil, quantfactor.CrossSectionOptions{Mode: quantfactor.ModeCSNeutralV1})
	if smallRes[0].Score.Neutralized || smallRes[0].Score.ScoringMode != quantfactor.ModeLegacy {
		t.Fatalf("expected small cross section to fallback to legacy, got %+v", smallRes[0].Score)
	}
}

func TestApplyQCDynamicWeightsAndFailSafe(t *testing.T) {
	base := quantfactor.DefaultMultiSourceWeights("US")
	states := []quantfactor.FactorQCState{
		{FactorKey: "fam_momentum", Horizon: 5, QCStatus: quantfactor.QCStatusPruned, WeightMult: 0},
		{FactorKey: "fam_reversion", Horizon: 5, QCStatus: quantfactor.QCStatusDecayed, WeightMult: 0.5},
		{FactorKey: "fam_fundamental", Horizon: 5, QCStatus: quantfactor.QCStatusActive, WeightMult: 1.2},
	}
	eff, pruned := quantfactor.ApplyQCDynamicWeights(base, states)
	if len(pruned) != 1 || pruned[0] != "momentum" {
		t.Fatalf("expected pruned=[momentum], got %v", pruned)
	}
	if eff["momentum"] != 0 {
		t.Fatalf("expected momentum weight=0, got %v", eff["momentum"])
	}
	sum := 0.0
	for _, w := range eff {
		sum += w
	}
	if math.Abs(sum-1.0) > 1e-6 {
		t.Fatalf("effective weights sum=%v, want 1.0", sum)
	}

	// If every factor is pruned, fail-safe restores base weights without empty weights
	allPruned := make([]quantfactor.FactorQCState, 0, len(quantfactor.AllFactorKeys))
	for _, k := range quantfactor.AllFactorKeys {
		allPruned = append(allPruned, quantfactor.FactorQCState{FactorKey: "fam_" + k, QCStatus: quantfactor.QCStatusPruned, WeightMult: 0})
	}
	fb, fbPruned := quantfactor.ApplyQCDynamicWeights(base, allPruned)
	if len(fb) == 0 || len(fbPruned) != 0 {
		t.Fatalf("expected fail-safe restore of base weights, got len=%d pruned=%v", len(fb), fbPruned)
	}
}

func TestRiskPenaltyNoDoubleVolatilityDeduction(t *testing.T) {
	m := quantfactor.Metrics{
		OK:           true,
		HistoryCount: 120,
		Values: map[string]float64{
			"latestClose":     100,
			"volatility20":    4.5, // moderately elevated volatility: penalized in Volatility family & riskLevel=medium
			"atr14Percent":    5.0,
			"downsideVol20":   4.2,
			"bollBandwidth20": 15.0,
			"rsi14":           55.0,
			"return20":        5.0,
			"distanceHigh20":  -2.0,
			"maxDrawdown20":   -4.0,
			"maxDrawdown60":   -8.0,
		},
	}
	comp := quantfactor.ExtractFamilyComponents(m, "balanced", "US")
	if comp.RiskPenalty != 0 {
		t.Fatalf("expected moderate volatility NOT to double-deduct RiskPenalty, got %v", comp.RiskPenalty)
	}
	if comp.RiskLevel != "medium" {
		t.Fatalf("expected RiskLevel=medium on elevated volatility, got %q", comp.RiskLevel)
	}
}

func TestScoreCrossSection30StocksNoLowdinCollapse(t *testing.T) {
	industries := []string{"Tech", "Finance", "Healthcare", "Energy", "Consumer"}
	rows := make([]quantfactor.CrossSectionInput, 30)
	for i := 0; i < 30; i++ {
		// 22 stocks with full 11-factor coverage, 8 stocks missing multi-source channels.
		full := i < 22
		rank := float64(i)
		if !full {
			rank = float64(i-22) * 2.8
		}
		// Add orthogonal modulations across dimensions so the 11-factor matrix is well-conditioned.
		f := float64(i)
		comp := quantfactor.FamilyScore{
			Profile:     "balanced",
			Trend:       -35 + rank*3.2 + 4*math.Sin(f*0.7),
			PriceAction: -28 + rank*2.5 + 5*math.Cos(f*1.1),
			Momentum:    -32 + rank*2.9 + 4*math.Sin(f*1.3+0.5),
			Breakout:    -25 + rank*2.4 + 5*math.Cos(f*1.7),
			VolumeFlow:  -22 + rank*2.1 + 4*math.Sin(f*2.1),
			Reversion:   -15 + rank*1.5 + 6*math.Cos(f*2.3),
			Volatility:  -18 + rank*1.8 + 5*math.Sin(f*2.9),
			Liquidity:   -16 + rank*1.6 + 4*math.Cos(f*3.1),
		}
		multi := quantfactor.MultiSourceInputs{}
		if full {
			multi = quantfactor.MultiSourceInputs{
				HasFundamental:  true,
				RatingScore:     32 + rank*2.6 + 3*math.Sin(f*1.9),
				ValuationScore:  35 + rank*2.2,
				GrowthScore:     35 + rank*2.4,
				QualityScore:    40 + rank*2.0,
				TargetUpside:    -15 + rank*2.5,
				HasSentiment:    true,
				SentimentScore:  -60 + rank*6.0,
				ABSAScore:       -60 + rank*5.5 + 8*math.Cos(f*1.5),
				TSZScore:        -1.8 + rank*0.18,
				CSRank:          -0.8 + rank*0.08,
				HasSectorFlow:   true,
				SectorChangePct: -2.8 + rank*0.28 + 0.4*math.Sin(f*2.5),
				SectorHeatScore: 22 + rank*2.6,
				AnomalyScore:    -20 + rank*4.0,
				TurnoverZ:       -1.0 + rank*0.16,
			}
		}
		rows[i] = quantfactor.CrossSectionInput{
			Symbol:     fmt.Sprintf("STK%02d", i),
			Market:     "US",
			Industry:   industries[i%len(industries)],
			MarketCap:  5e9 * math.Pow(1.18, float64(i%10)),
			Components: comp,
			Multi:      multi,
		}
	}

	out := quantfactor.ScoreCrossSection(rows, nil, quantfactor.CrossSectionOptions{Mode: quantfactor.ModeCSNeutralV1})
	if len(out) != 30 {
		t.Fatalf("expected 30 outputs, got %d", len(out))
	}

	fullTotals := make([]float64, 0, 22)
	maxFull := 0.0
	minFull := 100.0
	topFullIdx := 0
	for i := 0; i < 22; i++ {
		tot := out[i].Score.Total
		fullTotals = append(fullTotals, tot)
		if tot > maxFull {
			maxFull = tot
			topFullIdx = i
		}
		if tot < minFull {
			minFull = tot
		}
		if out[i].MultiCovered != 3 {
			t.Fatalf("row %d expected 3 multi-source channels, got %d", i, out[i].MultiCovered)
		}
	}
	for i := 22; i < 30; i++ {
		if out[i].Score.Fundamental != nil || out[i].Score.Sentiment != nil || out[i].Score.SectorFlow != nil {
			t.Fatalf("uncovered row %d should keep nil multi-source channels", i)
		}
	}

	stdFull := sampleStdForTest(fullTotals)
	if stdFull < 6.0 {
		t.Fatalf("full 11-factor stocks collapsed in scale: std=%.3f range=[%.2f, %.2f]", stdFull, minFull, maxFull)
	}
	if minFull >= 48.0 || maxFull <= 62.0 {
		t.Fatalf("full 11-factor stocks range=[%.2f, %.2f] collapsed or cannot breach 62 BUY threshold", minFull, maxFull)
	}
	dec := quantfactor.DecideSignal(out[topFullIdx].Score, "balanced", nil)
	if dec.Signal != "BUY" {
		t.Fatalf("top full-coverage stock (total=%.2f) should trigger BUY, got %+v", out[topFullIdx].Score.Total, dec)
	}
}

func TestApplyQCDynamicWeightsBoundedSimplexNormalization(t *testing.T) {
	base := quantfactor.DefaultMultiSourceWeights("US")

	// 1. Prune 8 of 11 factors: remaining 3 must stay non-negative, <= 0.35, and sum to 1.0.
	states := []quantfactor.FactorQCState{
		{FactorKey: "fam_priceAction", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_momentum", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_breakout", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_volumeFlow", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_reversion", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_volatility", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_sentiment", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_sectorFlow", QCStatus: quantfactor.QCStatusPruned},
		{FactorKey: "fam_trend", QCStatus: quantfactor.QCStatusActive, WeightMult: 1.25},
		{FactorKey: "fam_fundamental", QCStatus: quantfactor.QCStatusActive, WeightMult: 1.20},
		{FactorKey: "fam_liquidity", QCStatus: quantfactor.QCStatusDecayed, WeightMult: 0.25},
	}
	eff, pruned := quantfactor.ApplyQCDynamicWeights(base, states)
	if len(pruned) != 8 || len(eff) != 3 {
		t.Fatalf("expected 8 pruned and 3 active weights, got pruned=%d eff=%v", len(pruned), eff)
	}
	sum := 0.0
	for k, w := range eff {
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			t.Fatalf("weight %s invalid: %v", k, w)
		}
		if w > 0.35+1e-9 {
			t.Fatalf("weight %s=%v exceeded 0.35 cap after normalization", k, w)
		}
		sum += w
	}
	if math.Abs(sum-1.0) > 1e-9 {
		t.Fatalf("bounded QC weights must sum to 1.0, got %.12f (eff=%v)", sum, eff)
	}

	// 2. Duplicate factor keys and NaN/Inf/negative WeightMult must stay bounded and normalized.
	edgeStates := []quantfactor.FactorQCState{
		{FactorKey: "trend", QCStatus: quantfactor.QCStatusActive, WeightMult: math.Inf(1)},
		{FactorKey: "fam_trend", QCStatus: quantfactor.QCStatusActive, WeightMult: 1.25},
		{FactorKey: "fam_momentum", QCStatus: quantfactor.QCStatusDecayed, WeightMult: math.NaN()},
		{FactorKey: "fam_reversion", QCStatus: quantfactor.QCStatusDecayed, WeightMult: -3.0},
	}
	effEdge, _ := quantfactor.ApplyQCDynamicWeights(base, edgeStates)
	sumEdge := 0.0
	for k, w := range effEdge {
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) || w > 0.35+1e-9 {
			t.Fatalf("edge weight %s invalid: %v", k, w)
		}
		sumEdge += w
	}
	if math.Abs(sumEdge-1.0) > 1e-9 {
		t.Fatalf("edge QC weights sum=%.12f, want 1.0", sumEdge)
	}
}
