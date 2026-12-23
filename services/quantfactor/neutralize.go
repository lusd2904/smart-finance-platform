package quantfactor

import (
	"math"
	"sort"
	"strings"
)

const (
	ModeCSNeutralV1 = "cs_neutral_v1"
	ModeLegacy      = "legacy"

	QCStatusActive       = "active"
	QCStatusDecayed      = "decayed"
	QCStatusPruned       = "pruned"
	QCStatusInsufficient = "insufficient"

	defaultMADK            = 3.5
	defaultMinCrossSection = 8
)

// AllFactorKeys defines the 11 P5 multi-source factor families (8 technical + 3 multi-source).
var AllFactorKeys = []string{
	"trend", "priceAction", "momentum", "breakout",
	"volumeFlow", "reversion", "volatility", "liquidity",
	"fundamental", "sentiment", "sectorFlow",
}

var allFactorSet = map[string]bool{
	"trend": true, "priceAction": true, "momentum": true, "breakout": true,
	"volumeFlow": true, "reversion": true, "volatility": true, "liquidity": true,
	"fundamental": true, "sentiment": true, "sectorFlow": true,
}

var multiSourceAliases = map[string]string{
	"fund": "fundamental", "rating": "fundamental", "fundamental_score": "fundamental",
	"sent": "sentiment", "news": "sentiment", "sentiment_score": "sentiment",
	"flow": "sectorFlow", "sector": "sectorFlow", "sector_flow": "sectorFlow", "sectorflow": "sectorFlow",
}

var multiSourceMarketWeights = map[string]map[string]float64{
	"US": {
		"trend": 0.1768, "priceAction": 0.0816, "momentum": 0.1088, "breakout": 0.0952,
		"volumeFlow": 0.0748, "reversion": 0.0476, "volatility": 0.0612, "liquidity": 0.0340,
		"fundamental": 0.1200, "sentiment": 0.1200, "sectorFlow": 0.0800,
	},
	"HK": {
		"trend": 0.1768, "priceAction": 0.0816, "momentum": 0.0612, "breakout": 0.0952,
		"volumeFlow": 0.0748, "reversion": 0.0952, "volatility": 0.0612, "liquidity": 0.0340,
		"fundamental": 0.1100, "sentiment": 0.1200, "sectorFlow": 0.0900,
	},
	"CN": {
		"trend": 0.1768, "priceAction": 0.0816, "momentum": 0.0476, "breakout": 0.0748,
		"volumeFlow": 0.0748, "reversion": 0.0476, "volatility": 0.1496, "liquidity": 0.0272,
		"fundamental": 0.1000, "sentiment": 0.1100, "sectorFlow": 0.1100,
	},
}

// MultiSourceInputs aggregates per-symbol fundamental, P4 ABSA sentiment, and sector/heat flow signals.
type MultiSourceInputs struct {
	HasFundamental bool
	RatingScore    float64
	ValuationScore float64
	GrowthScore    float64
	QualityScore   float64
	TargetUpside   float64
	MarketCapB     float64

	HasSentiment    bool
	SentimentScore  float64
	ABSAScore       float64
	TSZScore        float64
	CSRank          float64
	Divergence      float64
	PropagatedScore float64
	ABSASurprise    float64
	ABSANovelty     float64
	HighRiskCount   int

	HasSectorFlow     bool
	SectorChangePct   float64
	SectorHeatScore   float64
	AnomalyScore      float64
	TurnoverZ         float64
	SentMom           float64
	Disagreement      float64
	AnomalyType       string
	CLV               float64
	ChipZ             float64
	NewsResonance     bool
	PiotroskiFScore   float64
	Accruals          float64
	HasQualityMetrics bool
	MicroScore        float64
	HasMicro          bool
	SmartMoneyScore   float64
	HasSmartMoney     bool
	FilingChangeScore float64
	RiskToneDelta     float64
	HasFilingDiff     bool
}

// FactorQCState summarizes rolling QC effectiveness and automatic pruning status for a factor.
type FactorQCState struct {
	FactorKey     string  `json:"factorKey"`
	Horizon       int     `json:"horizon"`
	ICMean        float64 `json:"icMean"`
	RollingICMean float64 `json:"rollingIcMean"`
	TStat         float64 `json:"tStat"`
	FailStreak    int     `json:"failStreak"`
	QCStatus      string  `json:"qcStatus"`
	WeightMult    float64 `json:"weightMult"`
	Reason        string  `json:"statusReason"`
}

// CrossSectionInput is one security observation passed into ScoreCrossSection.
type CrossSectionInput struct {
	Symbol           string
	Market           string
	Industry         string
	MarketCap        float64
	Components       FamilyScore
	Multi            MultiSourceInputs
	PrecomputedMulti any
}

// MultiSourceFamilies carries precomputed channels so upstream QC can avoid an inverse mapping.
type MultiSourceFamilies struct {
	Fundamental *float64
	Sentiment   *float64
	SectorFlow  *float64
}

// CrossSectionOptions configures P5 cross-sectional neutralization & version fallback.
type CrossSectionOptions struct {
	Mode            string  // cs_neutral_v1 (default) | legacy
	MinCrossSection int     // default 8
	StdMethod       string  // hybrid (default) | zscore | rank
	MADK            float64 // default 3.5
}

// CrossSectionOutput carries the P5 score alongside the legacy raw score for comparison.
type CrossSectionOutput struct {
	Symbol       string
	Market       string
	Score        Score
	RawTotal     float64
	MultiCovered int
}

// DefaultMultiSourceWeights returns a normalized 11-family weight map for the target market.
func DefaultMultiSourceWeights(market string) map[string]float64 {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if w, ok := multiSourceMarketWeights[mkt]; ok {
		return NormalizeAllWeights(w)
	}
	return NormalizeAllWeights(multiSourceMarketWeights["US"])
}

// NormalizeAllWeights normalizes arbitrary weights across all 11 P5 factor families to sum = 1.0.
func NormalizeAllWeights(weights map[string]float64) map[string]float64 {
	if len(weights) == 0 {
		return copyFloatMap(multiSourceMarketWeights["US"])
	}
	keys := make([]string, 0, len(weights))
	for k := range weights {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]float64, len(AllFactorKeys))
	resolveAlias := func(k string) string {
		if m, ok := weightAliases[k]; ok {
			return m
		}
		if m, ok := multiSourceAliases[strings.ToLower(strings.TrimSpace(k))]; ok {
			return m
		}
		return k
	}
	clean := func(v float64) float64 {
		if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0
		}
		return v
	}
	for _, k := range keys {
		canon := resolveAlias(k)
		if canon != k && allFactorSet[canon] {
			out[canon] = clean(weights[k])
		}
	}
	for _, k := range keys {
		if allFactorSet[k] {
			out[k] = clean(weights[k])
		}
	}
	sum := 0.0
	for _, v := range out {
		sum += v
	}
	if sum <= 0 {
		return copyFloatMap(multiSourceMarketWeights["US"])
	}
	for k, v := range out {
		out[k] = v / sum
	}
	return out
}

// CanonicalFactorKey strips optional "fam_" QC prefix and maps aliases to one of AllFactorKeys.
func CanonicalFactorKey(key string) (string, bool) {
	k := strings.TrimSpace(key)
	k = strings.TrimPrefix(k, "fam_")
	if m, ok := weightAliases[k]; ok {
		k = m
	}
	if m, ok := multiSourceAliases[strings.ToLower(k)]; ok {
		k = m
	}
	return k, allFactorSet[k]
}

// ComputeMultiSourceFamilies converts multi-source inputs into standardized [-50, +50] family scores.
// Uncovered channels remain nil so downstream cross-sectional scoring never penalizes missing coverage.
func ComputeMultiSourceFamilies(in MultiSourceInputs) (fundamental, sentiment, sectorFlow *float64) {
	if in.HasFundamental {
		f := smoothRamp(clamp(in.RatingScore, 0, 100), 30, 85, -35, 35)
		subSum, subN := 0.0, 0
		for _, rawSub := range []float64{in.ValuationScore, in.GrowthScore, in.QualityScore} {
			sub := clamp(rawSub, 0, 100)
			if sub > 0 && !math.IsNaN(sub) && !math.IsInf(sub, 0) {
				subSum += sub - 50.0
				subN++
			}
		}
		if subN > 0 {
			f = f*0.65 + (subSum/float64(subN))*0.55
		}
		if in.TargetUpside != 0 && !math.IsNaN(in.TargetUpside) && !math.IsInf(in.TargetUpside, 0) {
			f += smoothRamp(in.TargetUpside, -25, 45, -10, 10)
		}
		if in.HasQualityMetrics {
			f += clamp((finite(in.PiotroskiFScore, 4.5)-4.5)*2.0, -8, 9)
			if in.Accruals > 0.10 && isFinite(in.Accruals) {
				f -= math.Min(12, (in.Accruals-0.10)*80)
			}
		}
		if in.HasFilingDiff {
			delta := finite(in.RiskToneDelta, 0)
			// Positive deltas mean risk language increased and should lower the score.
			filingAdjustment := clamp(-delta*0.25, -10, 4)
			if delta >= 3 {
				filingAdjustment -= math.Min(5, 2+(delta-3)*0.5)
			}
			if in.FilingChangeScore > 0 && delta >= 0 {
				filingAdjustment -= math.Min(2, clamp(in.FilingChangeScore, 0, 100)*0.02)
			}
			f += clamp(filingAdjustment, -10, 4)
		}
		v := roundN(clamp(f, -50, 50), 2)
		fundamental = &v
	}

	if in.HasSentiment {
		absa100 := clamp(finite(in.ABSAScore, 0), -100, 100)
		prop100 := clamp(finite(in.PropagatedScore, 0), -100, 100)
		sentBase := clamp(finite(in.SentimentScore, 0), -100, 100)
		// SentimentScore is an aggregate; prefer source-level scores when available to
		// avoid counting the same ABSA/propagated information twice.
		if absa100 != 0 || prop100 != 0 {
			sentBase = 0
		}
		s := sentBase*0.21 +
			absa100*0.50*0.28 +
			clamp(in.TSZScore*12.0, -25, 25)*0.22 +
			clamp(in.CSRank*35.0, -35, 35)*0.16 +
			prop100*0.45*0.18 +
			divergenceAdjustment(in.TSZScore, in.Divergence)
		if in.SentMom != 0 && isFinite(in.SentMom) {
			s += clamp(in.SentMom*0.25, -6, 6)
		}
		if in.Disagreement >= 0.45 && isFinite(in.Disagreement) {
			s *= 1 - 0.3*clamp(in.Disagreement, 0, 1)
		}
		if in.ABSANovelty > 0 || in.ABSASurprise != 0 {
			s += 12.0 * math.Tanh(finite(in.ABSASurprise, 0)/1.5) * clamp(finite(in.ABSANovelty, 0), 0, 1)
		}
		if in.HighRiskCount > 0 {
			s = math.Min(s-15.0*float64(in.HighRiskCount), -5.0)
		}
		v := roundN(clamp(s, -50, 50), 2)
		sentiment = &v
	}

	if in.HasSectorFlow {
		sf := smoothRamp(in.SectorChangePct, -3.5, 3.5, -18, 18) +
			smoothRamp(in.SectorHeatScore, 20, 80, -10, 12) +
			smoothRamp(in.AnomalyScore, -30, 80, -8, 12) +
			smoothRamp(in.TurnoverZ, -1.5, 3.0, -6, 8)
		switch in.AnomalyType {
		case "stalling_distribution":
			sf -= 8
		case "panic_selloff":
			sf -= 5
		case "breakout_up":
			sf += 4
			if in.NewsResonance {
				sf += 3
			}
		case "panic_absorption":
			sf += 3
		}
		sf += clamp(finite(in.CLV, 0)*4, -4, 4) + clamp(finite(in.ChipZ, 0)*2.5, -5, 5)
		if in.HasMicro {
			sf += 0.25 * clamp(finite(in.MicroScore, 0), -50, 50)
		}
		if in.HasSmartMoney {
			sf += 0.30 * clamp(finite(in.SmartMoneyScore, 0), -50, 50)
		}
		v := roundN(clamp(sf, -50, 50), 2)
		sectorFlow = &v
	}
	return fundamental, sentiment, sectorFlow
}

func precomputedFamilies(v any) (fundamental, sentiment, sectorFlow *float64, ok bool) {
	switch x := v.(type) {
	case MultiSourceFamilies:
		return x.Fundamental, x.Sentiment, x.SectorFlow, true
	case *MultiSourceFamilies:
		if x != nil {
			return x.Fundamental, x.Sentiment, x.SectorFlow, true
		}
	case map[string]float64:
		f, fok := x["fundamental"]
		s, sok := x["sentiment"]
		sf, sfok := x["sectorFlow"]
		var fp, sp, sfp *float64
		if fok {
			fp = &f
		}
		if sok {
			sp = &s
		}
		if sfok {
			sfp = &sf
		}
		return fp, sp, sfp, true
	case map[string]*float64:
		return x["fundamental"], x["sentiment"], x["sectorFlow"], true
	case map[string]any:
		get := func(key string) *float64 {
			if v, exists := x[key]; exists {
				switch n := v.(type) {
				case float64:
					return &n
				case *float64:
					return n
				}
			}
			return nil
		}
		return get("fundamental"), get("sentiment"), get("sectorFlow"), true
	}
	return nil, nil, nil, false
}

func divergenceAdjustment(sentZ, divergence float64) float64 {
	if !isFinite(sentZ) || !isFinite(divergence) {
		return 0
	}
	if divergence <= 0 {
		return 1.5 * math.Tanh(-divergence/2.5)
	}
	retZ := sentZ - divergence
	penalty := 2.0
	if sentZ > 0 && retZ < 0 {
		penalty = 5.0
	} else if sentZ > 0 {
		penalty = 1.25
	}
	return -penalty * math.Tanh(divergence/2.5)
}

// CombineWithMultiSource combines single-symbol 8 technical families with available
// multi-source signals using normalized 11-family weights (including QC pruned/decayed adjustments).
func CombineWithMultiSource(comp FamilyScore, multi MultiSourceInputs, weights map[string]float64) Score {
	eff := NormalizeAllWeights(weights)
	sc := CombineFamilies(comp, extractCoreWeights(eff))
	fund, sent, sflow := ComputeMultiSourceFamilies(multi)
	sc.Fundamental = fund
	sc.Sentiment = sent
	sc.SectorFlow = sflow
	sc.ScoringMode = ModeLegacy
	if fund == nil && sent == nil && sflow == nil {
		// Recompute weighted total across active technical weights cleanly in case some technical family was pruned.
		wSum, weighted := 0.0, 0.0
		for _, k := range canonicalKeysSorted() {
			if wk := eff[k]; wk > 0 {
				wSum += wk
				weighted += wk * extractFactorRawValue(comp, nil, nil, nil, k)
			}
		}
		if wSum > 0 {
			sc.Total = roundN(clamp(50.0+weighted/wSum-comp.RiskPenalty, 0, 100), 2)
		}
		return sc
	}
	wSum, weighted := 0.0, 0.0
	for _, k := range AllFactorKeys {
		wk := eff[k]
		if wk <= 0 {
			continue
		}
		v := extractFactorRawValue(comp, fund, sent, sflow, k)
		if !isFinite(v) {
			continue
		}
		wSum += wk
		weighted += wk * v
	}
	if wSum > 0 {
		sc.Total = roundN(clamp(50.0+weighted/wSum-comp.RiskPenalty, 0, 100), 2)
	}
	return sc
}

func combineWithPrecomputed(comp FamilyScore, multi MultiSourceInputs, pre any, weights map[string]float64) Score {
	if pre == nil {
		return CombineWithMultiSource(comp, multi, weights)
	}
	f, s, sf, ok := precomputedFamilies(pre)
	if !ok {
		return CombineWithMultiSource(comp, multi, weights)
	}
	eff := NormalizeAllWeights(weights)
	sc := CombineFamilies(comp, extractCoreWeights(eff))
	sc.Fundamental, sc.Sentiment, sc.SectorFlow = f, s, sf
	weighted, wsum := 0.0, 0.0
	for _, key := range AllFactorKeys {
		if eff[key] <= 0 {
			continue
		}
		v := extractFactorRawValue(comp, f, s, sf, key)
		if isFinite(v) {
			weighted += eff[key] * v
			wsum += eff[key]
		}
	}
	if wsum > 0 {
		sc.Total = roundN(clamp(50+weighted/wsum-comp.RiskPenalty, 0, 100), 2)
	}
	sc.ScoringMode = ModeLegacy
	return sc
}

func canonicalKeysSorted() []string {
	return AllFactorKeys[:8]
}

// ApplyQCDynamicWeights adjusts base weights using rolling factor QC statuses:
// pruned -> weight 0; decayed -> multiplied by clamped [0.25, 0.85]; active -> clamped [1.0, 1.25].
// If every factor would be zeroed out, it fail-safes back to baseWeights.
func ApplyQCDynamicWeights(baseWeights map[string]float64, states []FactorQCState) (map[string]float64, []string) {
	eff := NormalizeAllWeights(baseWeights)
	if len(states) == 0 {
		return eff, nil
	}
	baseCopy := copyFloatMap(eff)
	prunedSet := map[string]bool{}
	for _, st := range states {
		canon, ok := CanonicalFactorKey(st.FactorKey)
		if !ok {
			continue
		}
		curW, exists := eff[canon]
		if !exists || curW <= 0 {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(st.QCStatus)) {
		case QCStatusPruned:
			eff[canon] = 0
			prunedSet[canon] = true
		case QCStatusDecayed:
			m := st.WeightMult
			if m <= 0 || math.IsNaN(m) {
				m = 0.5
			}
			eff[canon] = curW * clamp(m, 0.25, 0.85)
		case QCStatusActive:
			m := st.WeightMult
			if m <= 0 || math.IsNaN(m) {
				m = 1.0
			}
			eff[canon] = curW * clamp(m, 1.0, 1.25)
		}
	}
	sum := 0.0
	for _, v := range eff {
		if v > 0 {
			sum += v
		}
	}
	if sum <= 0 {
		return baseCopy, nil
	}
	for k, v := range eff {
		if v <= 0 {
			delete(eff, k)
		} else {
			eff[k] = v / sum
		}
	}
	pruned := make([]string, 0, len(prunedSet))
	for k := range prunedSet {
		pruned = append(pruned, k)
	}
	sort.Strings(pruned)
	return eff, pruned
}

// WinsorizeMAD clips cross-sectional outliers outside med ± k * 1.4826 * MAD,
// preserving NaN/Inf positions in place.
func WinsorizeMAD(xs []float64, k float64) []float64 {
	out := make([]float64, len(xs))
	copy(out, xs)
	if k <= 0 {
		k = defaultMADK
	}
	vals := make([]float64, 0, len(xs))
	for _, v := range xs {
		if isFinite(v) {
			vals = append(vals, v)
		}
	}
	if len(vals) < 3 {
		return out
	}
	med := median(vals)
	devs := make([]float64, len(vals))
	for i, v := range vals {
		devs[i] = math.Abs(v - med)
	}
	scale := 1.4826 * median(devs)
	if scale <= 1e-12 {
		scale = sampleStd(vals)
		if scale <= 1e-12 {
			return out
		}
	}
	lo := med - k*scale
	hi := med + k*scale
	for i, v := range out {
		if isFinite(v) {
			out[i] = clamp(v, lo, hi)
		}
	}
	return out
}

// NeutralizeOLS regresses cross-sectional values against standardized ln(marketCap)
// and industry dummy variables via ridge-regularized OLS (λ=1e-6), returning residual alpha.
func NeutralizeOLS(values []float64, industries []string, logCaps []float64) []float64 {
	return neutralizeOLS(values, industries, logCaps, true)
}

func neutralizeOLS(values []float64, industries []string, logCaps []float64, includeIndustries bool) []float64 {
	out := make([]float64, len(values))
	copy(out, values)

	validIdx := make([]int, 0, len(values))
	for i, v := range values {
		if isFinite(v) {
			validIdx = append(validIdx, i)
		}
	}
	n := len(validIdx)
	if n == 0 {
		return out
	}
	if n < 6 {
		return centerValid(out, validIdx)
	}

	// Standardize ln(marketCap) across finite cap entries; missing caps default to 0 (mean).
	var capVals []float64
	hasCap := make([]bool, len(values))
	for _, i := range validIdx {
		if i < len(logCaps) && isFinite(logCaps[i]) && logCaps[i] > 0 {
			capVals = append(capVals, logCaps[i])
			hasCap[i] = true
		}
	}
	capMean, capStd := 0.0, 0.0
	useCap := false
	if len(capVals) >= 4 {
		capMean = meanSlice(capVals)
		capStd = sampleStd(capVals)
		useCap = capStd > 1e-12
	}

	// Collect industries with at least 2 occurrences; drop the largest industry as OLS reference.
	indCounts := map[string]int{}
	indByRow := make(map[int]string, n)
	for _, i := range validIdx {
		if i < len(industries) {
			ind := normIndustry(industries[i])
			if ind != "" {
				indCounts[ind]++
				indByRow[i] = ind
			}
		}
	}
	type indCount struct {
		name string
		cnt  int
	}
	var cands []indCount
	otherCount := 0
	if includeIndustries {
		for _, i := range validIdx {
			ind := indByRow[i]
			if ind == "" || indCounts[ind] == 1 {
				otherCount++
				indByRow[i] = "__OTHER__"
			}
		}
		for name, cnt := range indCounts {
			if cnt >= 2 {
				cands = append(cands, indCount{name: name, cnt: cnt})
			}
		}
		if otherCount > 0 {
			cands = append(cands, indCount{name: "__OTHER__", cnt: otherCount})
		}
	}
	sort.Slice(cands, func(a, b int) bool {
		if cands[a].cnt != cands[b].cnt {
			return cands[a].cnt > cands[b].cnt
		}
		return cands[a].name < cands[b].name
	})
	maxPredictors := n/2 - 2
	if maxPredictors < 0 {
		maxPredictors = 0
	}
	var activeInds []string
	if includeIndustries && len(cands) >= 2 && maxPredictors > 0 {
		ref := cands[0].name
		if ref == "__OTHER__" {
			for _, c := range cands[1:] {
				if c.name != "__OTHER__" {
					ref = c.name
					break
				}
			}
		}
		for _, c := range cands {
			if c.name == ref {
				continue
			}
			if len(activeInds) >= maxPredictors {
				break
			}
			activeInds = append(activeInds, c.name)
		}
	}
	indCol := make(map[string]int, len(activeInds))
	colOffset := 1
	if useCap {
		colOffset = 2
	}
	for k, name := range activeInds {
		indCol[name] = colOffset + k
	}
	p := colOffset + len(activeInds)
	if p <= 1 {
		return centerValid(out, validIdx)
	}

	// Build design matrix X (n x p) and response y (n).
	xMat := make([][]float64, n)
	yVec := make([]float64, n)
	for r, idx := range validIdx {
		row := make([]float64, p)
		row[0] = 1.0
		if useCap && hasCap[idx] {
			row[1] = (logCaps[idx] - capMean) / capStd
		}
		if idx < len(industries) {
			if col, ok := indCol[indByRow[idx]]; ok {
				row[col] = 1.0
			}
		}
		xMat[r] = row
		yVec[r] = values[idx]
	}

	fit := func(weights []float64) ([]float64, bool) {
		xtx := make([][]float64, p)
		xty := make([]float64, p)
		for i := 0; i < p; i++ {
			xtx[i] = make([]float64, p)
		}
		for r := 0; r < n; r++ {
			w := 1.0
			if weights != nil {
				w = weights[r]
			}
			xr := xMat[r]
			yr := yVec[r]
			for i := 0; i < p; i++ {
				if xr[i] == 0 {
					continue
				}
				xty[i] += w * xr[i] * yr
				for j := i; j < p; j++ {
					if xr[j] != 0 {
						xtx[i][j] += w * xr[i] * xr[j]
					}
				}
			}
		}
		for i := 0; i < p; i++ {
			for j := 0; j < i; j++ {
				xtx[i][j] = xtx[j][i]
			}
			if i > 0 {
				xtx[i][i] += 1e-6
			}
		}
		return solveLinear(xtx, xty)
	}
	residuals := func(beta []float64) []float64 {
		rs := make([]float64, n)
		for r := 0; r < n; r++ {
			pred := 0.0
			for j := 0; j < p; j++ {
				pred += xMat[r][j] * beta[j]
			}
			rs[r] = yVec[r] - pred
		}
		return rs
	}

	beta, ok := fit(nil)
	if !ok {
		return centerValid(out, validIdx)
	}
	var finalWeights []float64
	if n >= 10 && n-p >= 5 {
		for iter := 0; iter < 2; iter++ {
			rs := residuals(beta)
			med := median(append([]float64(nil), rs...))
			dev := make([]float64, len(rs))
			maxDev := 0.0
			for i, r := range rs {
				d := math.Abs(r - med)
				dev[i] = d
				if d > maxDev {
					maxDev = d
				}
			}
			scale := math.Max(1.4826*median(dev), 1e-6)
			if scale <= 1.000001e-6 {
				sd := sampleStd(rs)
				if sd > 1e-6 {
					scale = sd
				} else {
					break
				}
			}
			if maxDev <= 2.8*scale {
				break
			}
			delta := 1.8 * scale
			weights := make([]float64, n)
			for i, r := range rs {
				d := math.Abs(r - med)
				weights[i] = 1
				if d > delta {
					weights[i] = delta / d
				}
			}
			finalWeights = weights
			updated, fitOK := fit(weights)
			if !fitOK {
				break
			}
			beta = updated
		}
	}
	finalResiduals := residuals(beta)
	resSum, weightSum := 0.0, 0.0
	for r, idx := range validIdx {
		resid := finalResiduals[r]
		out[idx] = resid
		w := 1.0
		if finalWeights != nil {
			w = finalWeights[r]
		}
		resSum += w * resid
		weightSum += w
	}
	meanResid := resSum / weightSum
	for _, idx := range validIdx {
		out[idx] -= meanResid
	}
	return out
}

// CrossSectionStandardize converts cross-sectional residuals onto [-50, +50] via zscore, rank, or hybrid blend.
func CrossSectionStandardize(xs []float64, method string) []float64 {
	out := make([]float64, len(xs))
	copy(out, xs)

	validIdx := make([]int, 0, len(xs))
	validVals := make([]float64, 0, len(xs))
	for i, v := range xs {
		if isFinite(v) {
			validIdx = append(validIdx, i)
			validVals = append(validVals, v)
		}
	}
	n := len(validVals)
	if n == 0 {
		return out
	}
	if n < 2 {
		for _, idx := range validIdx {
			out[idx] = 0
		}
		return out
	}

	m := meanSlice(validVals)
	sd := sampleStd(validVals)
	rks := avgRanks(validVals)

	mode := strings.ToLower(strings.TrimSpace(method))
	if mode == "" {
		mode = "hybrid"
	}
	nf := float64(n)
	for k, idx := range validIdx {
		zMapped := 0.0
		if sd > 1e-12 {
			z := clamp((validVals[k]-m)/sd, -3.0, 3.0)
			zMapped = (z / 3.0) * 50.0
		}
		pctCentered := 0.0
		if nf > 1 {
			pctCentered = ((rks[k]-1.0)/(nf-1.0) - 0.5) * 100.0
		}
		var val float64
		switch mode {
		case "zscore":
			val = zMapped
		case "rank":
			val = pctCentered
		default:
			val = 0.60*zMapped + 0.40*pctCentered
		}
		out[idx] = clamp(val, -50.0, 50.0)
	}
	return out
}

// ScoreCrossSection evaluates per-market cross-sectional MAD -> Industry/LogCap OLS -> Hybrid standardization.
// Markets are always scored independently; tiny cross-sections (< MinCrossSection) or Mode="legacy" degrade cleanly.
func ScoreCrossSection(rows []CrossSectionInput, weights map[string]float64, opts CrossSectionOptions) []CrossSectionOutput {
	out := make([]CrossSectionOutput, len(rows))
	if len(rows) == 0 {
		return out
	}
	mode := strings.TrimSpace(opts.Mode)
	if mode == "" {
		mode = ModeCSNeutralV1
	}
	minCS := opts.MinCrossSection
	if minCS <= 0 {
		minCS = defaultMinCrossSection
	}
	madK := opts.MADK
	if madK <= 0 {
		madK = defaultMADK
	}

	byMkt := map[string][]int{}
	for i, r := range rows {
		mkt := strings.ToUpper(strings.TrimSpace(r.Market))
		if mkt == "" {
			mkt = "US"
		}
		byMkt[mkt] = append(byMkt[mkt], i)
	}

	for mkt, idxs := range byMkt {
		mktWeights := NormalizeAllWeights(weights)
		if len(weights) == 0 {
			mktWeights = DefaultMultiSourceWeights(mkt)
		}
		rawScores := make([]Score, len(idxs))
		fundPtrs := make([]*float64, len(idxs))
		sentPtrs := make([]*float64, len(idxs))
		flowPtrs := make([]*float64, len(idxs))
		multiCov := make([]int, len(idxs))

		for pos, origIdx := range idxs {
			r := rows[origIdx]
			f, s, sf := ComputeMultiSourceFamilies(r.Multi)
			if pf, ps, pflow, ok := precomputedFamilies(r.PrecomputedMulti); ok {
				f, s, sf = pf, ps, pflow
			}
			rawScores[pos] = combineWithPrecomputed(r.Components, r.Multi, r.PrecomputedMulti, mktWeights)
			fundPtrs[pos] = f
			sentPtrs[pos] = s
			flowPtrs[pos] = sf
			if f != nil {
				multiCov[pos]++
			}
			if s != nil {
				multiCov[pos]++
			}
			if sf != nil {
				multiCov[pos]++
			}
		}

		if strings.EqualFold(mode, ModeLegacy) || len(idxs) < minCS {
			for pos, origIdx := range idxs {
				sc := combineWithPrecomputed(rows[origIdx].Components, rows[origIdx].Multi, rows[origIdx].PrecomputedMulti, mktWeights)
				sc.Fundamental = fundPtrs[pos]
				sc.Sentiment = sentPtrs[pos]
				sc.SectorFlow = flowPtrs[pos]
				sc.ScoringMode = ModeLegacy
				sc.Neutralized = false
				out[origIdx] = CrossSectionOutput{
					Symbol:       rows[origIdx].Symbol,
					Market:       mkt,
					Score:        sc,
					RawTotal:     rawScores[pos].Total,
					MultiCovered: multiCov[pos],
				}
			}
			continue
		}

		// Collect industry & ln(marketCap) vectors for OLS neutralization.
		industries := make([]string, len(idxs))
		logCaps := make([]float64, len(idxs))
		for pos, origIdx := range idxs {
			industries[pos] = rows[origIdx].Industry
			mcap := rows[origIdx].MarketCap
			if mcap <= 0 && rows[origIdx].Multi.MarketCapB > 0 {
				mcap = rows[origIdx].Multi.MarketCapB * 1e9
			}
			if mcap > 1 && isFinite(mcap) {
				logCaps[pos] = math.Log(mcap)
			} else {
				logCaps[pos] = math.NaN()
			}
		}

		// Standardize each of the 11 factor families independently across this market.
		stdCols := make(map[string][]float64, len(AllFactorKeys))
		for _, key := range AllFactorKeys {
			col := make([]float64, len(idxs))
			validCnt := 0
			for pos, origIdx := range idxs {
				v := extractFactorRawValue(rows[origIdx].Components, fundPtrs[pos], sentPtrs[pos], flowPtrs[pos], key)
				col[pos] = v
				if isFinite(v) {
					validCnt++
				}
			}
			if validCnt >= 3 {
				win := WinsorizeMAD(col, madK)
				var resid []float64
				if key != "sectorFlow" {
					resid = NeutralizeOLS(win, industries, logCaps)
				} else {
					resid = neutralizeOLS(win, industries, logCaps, false)
				}
				stdCols[key] = CrossSectionStandardize(resid, opts.StdMethod)
			} else {
				stdCols[key] = make([]float64, len(col))
				for i := range col {
					stdCols[key][i] = math.NaN()
				}
			}
		}
		stdCols = lowdinFactorColumns(stdCols, AllFactorKeys, len(idxs))

		totals := make([]float64, len(idxs))
		for pos := range idxs {
			wSum, weighted := 0.0, 0.0
			for _, key := range AllFactorKeys {
				wk := mktWeights[key]
				if wk <= 0 {
					continue
				}
				v := stdCols[key][pos]
				if !isFinite(v) {
					continue
				}
				wSum += wk
				weighted += wk * v
			}
			netFamily := 0.0
			if wSum > 0 {
				netFamily = weighted / wSum
			}
			pen := math.Min(rows[idxs[pos]].Components.RiskPenalty*0.75, 18.0)
			totals[pos] = roundN(clamp(50.0+netFamily-pen, 0, 100), 2)
		}

		tMean := meanSlice(totals)
		tStd := sampleStd(totals)
		tRanks := avgRanks(totals)
		nF := float64(len(totals))

		for pos, origIdx := range idxs {
			sc := rawScores[pos]
			sc.Total = totals[pos]
			sc.Trend = roundFinite(stdCols["trend"][pos], sc.Trend)
			sc.PriceAction = roundFinite(stdCols["priceAction"][pos], sc.PriceAction)
			sc.Momentum = roundFinite(stdCols["momentum"][pos], sc.Momentum)
			sc.Breakout = roundFinite(stdCols["breakout"][pos], sc.Breakout)
			sc.VolumeFlow = roundFinite(stdCols["volumeFlow"][pos], sc.VolumeFlow)
			sc.Reversion = roundFinite(stdCols["reversion"][pos], sc.Reversion)
			sc.Volatility = roundFinite(stdCols["volatility"][pos], sc.Volatility)
			sc.Liquidity = roundFinite(stdCols["liquidity"][pos], sc.Liquidity)
			sc.Fundamental = finiteRoundPtr(stdCols["fundamental"][pos])
			sc.Sentiment = finiteRoundPtr(stdCols["sentiment"][pos])
			sc.SectorFlow = finiteRoundPtr(stdCols["sectorFlow"][pos])
			sc.Attribution = make(map[string]float64, len(AllFactorKeys))
			attrWeight := 0.0
			for _, key := range AllFactorKeys {
				if isFinite(stdCols[key][pos]) && mktWeights[key] > 0 {
					attrWeight += mktWeights[key]
				}
			}
			for _, key := range AllFactorKeys {
				v := stdCols[key][pos]
				if isFinite(v) && mktWeights[key] > 0 {
					sc.Attribution[key] = roundN(v*mktWeights[key]/math.Max(attrWeight, 1e-12), 4)
				}
			}
			sc.ScoringMode = ModeCSNeutralV1
			sc.Neutralized = true
			if tr := stdCols["trend"][pos]; isFinite(tr) {
				sc.TrendDirection = "flat"
				if tr > 5 {
					sc.TrendDirection = "up"
				} else if tr < -5 {
					sc.TrendDirection = "down"
				}
			}
			if tStd > 1e-12 {
				z := roundN((totals[pos]-tMean)/tStd, 4)
				sc.CSZScore = &z
			}
			if nF > 1 {
				pct := roundN(tRanks[pos]/nF, 4)
				sc.CSPercentile = &pct
			}
			out[origIdx] = CrossSectionOutput{
				Symbol:       rows[origIdx].Symbol,
				Market:       mkt,
				Score:        sc,
				RawTotal:     rawScores[pos].Total,
				MultiCovered: multiCov[pos],
			}
		}
	}
	return out
}

func extractCoreWeights(all map[string]float64) map[string]float64 {
	core := make(map[string]float64, len(canonicalFactorSet))
	for k := range canonicalFactorSet {
		if all[k] > 0 {
			core[k] = all[k]
		}
	}
	return NormalizeWeights(core)
}

func extractFactorRawValue(comp FamilyScore, fund, sent, sflow *float64, key string) float64 {
	switch key {
	case "trend":
		return comp.Trend
	case "priceAction":
		return comp.PriceAction
	case "momentum":
		return comp.Momentum
	case "breakout":
		return comp.Breakout
	case "volumeFlow":
		return comp.VolumeFlow
	case "reversion":
		return comp.Reversion
	case "volatility":
		return comp.Volatility
	case "liquidity":
		return comp.Liquidity
	case "fundamental":
		if fund != nil {
			return *fund
		}
		return math.NaN()
	case "sentiment":
		if sent != nil {
			return *sent
		}
		return math.NaN()
	case "sectorFlow":
		if sflow != nil {
			return *sflow
		}
		return math.NaN()
	default:
		return math.NaN()
	}
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func roundFinite(v, fallback float64) float64 {
	if !isFinite(v) {
		return fallback
	}
	return roundN(v, 2)
}

func finiteRoundPtr(v float64) *float64 {
	if !isFinite(v) {
		return nil
	}
	r := roundN(v, 2)
	return &r
}

func copyFloatMap(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// lowdinFactorColumns applies Z (Z'Z/N)^(-1/2) when a complete, well-conditioned
// cross section is available. Missing multi-source channels remain NaN.
func lowdinFactorColumns(cols map[string][]float64, keys []string, n int) map[string][]float64 {
	if n < 20 || len(keys) == 0 {
		return cols
	}
	complete := make([]int, 0, n)
	for i := 0; i < n; i++ {
		ok := true
		for _, k := range keys {
			if i >= len(cols[k]) || !isFinite(cols[k][i]) {
				ok = false
				break
			}
		}
		if ok {
			complete = append(complete, i)
		}
	}
	if len(complete) < 20 {
		return cols
	}
	d := len(keys)
	g := make([][]float64, d)
	for i := range g {
		g[i] = make([]float64, d)
	}
	for _, row := range complete {
		for i := 0; i < d; i++ {
			for j := 0; j < d; j++ {
				g[i][j] += cols[keys[i]][row] * cols[keys[j]][row] / float64(len(complete))
			}
		}
	}
	evals, evecs, ok := jacobiSymmetric(g)
	if !ok {
		return cols
	}
	minEig, maxEig := math.Inf(1), 0.0
	for _, v := range evals {
		if v <= 1e-8 || math.IsNaN(v) || math.IsInf(v, 0) {
			return cols
		}
		minEig = math.Min(minEig, v)
		maxEig = math.Max(maxEig, v)
	}
	if maxEig/minEig > 1e6 {
		return cols
	}
	inv := make([][]float64, d)
	for i := range inv {
		inv[i] = make([]float64, d)
	}
	for i := 0; i < d; i++ {
		for j := 0; j < d; j++ {
			for k := 0; k < d; k++ {
				inv[i][j] += evecs[i][k] * (1 / math.Sqrt(evals[k])) * evecs[j][k]
			}
		}
	}
	out := make(map[string][]float64, len(cols))
	for k, v := range cols {
		out[k] = append([]float64(nil), v...)
	}
	for _, row := range complete {
		for i, key := range keys {
			v := 0.0
			for j, key2 := range keys {
				v += cols[key2][row] * inv[j][i]
			}
			out[key][row] = clamp(v, -50, 50)
		}
	}
	return out
}

func jacobiSymmetric(a [][]float64) ([]float64, [][]float64, bool) {
	n := len(a)
	if n == 0 {
		return nil, nil, false
	}
	v := make([][]float64, n)
	for i := range v {
		v[i] = make([]float64, n)
		v[i][i] = 1
	}
	for iter := 0; iter < 100*n*n; iter++ {
		p, q, max := 0, 1, 0.0
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				if math.Abs(a[i][j]) > max {
					max = math.Abs(a[i][j])
					p, q = i, j
				}
			}
		}
		if max < 1e-10 {
			break
		}
		phi := 0.5 * math.Atan2(2*a[p][q], a[q][q]-a[p][p])
		c, s := math.Cos(phi), math.Sin(phi)
		app, aqq, apq := a[p][p], a[q][q], a[p][q]
		a[p][p] = c*c*app - 2*s*c*apq + s*s*aqq
		a[q][q] = s*s*app + 2*s*c*apq + c*c*aqq
		a[p][q], a[q][p] = 0, 0
		for k := 0; k < n; k++ {
			if k != p && k != q {
				akp, akq := a[k][p], a[k][q]
				a[k][p] = c*akp - s*akq
				a[p][k] = a[k][p]
				a[k][q] = s*akp + c*akq
				a[q][k] = a[k][q]
			}
			vkp, vkq := v[k][p], v[k][q]
			v[k][p] = c*vkp - s*vkq
			v[k][q] = s*vkp + c*vkq
		}
	}
	e := make([]float64, n)
	for i := range e {
		e[i] = a[i][i]
		if math.IsNaN(e[i]) || math.IsInf(e[i], 0) {
			return nil, nil, false
		}
	}
	return e, v, true
}

func normIndustry(s string) string {
	t := strings.TrimSpace(s)
	switch strings.ToLower(t) {
	case "", "--", "unknown", "other", "未分类":
		return ""
	}
	return t
}

func centerValid(out []float64, validIdx []int) []float64 {
	sum := 0.0
	for _, idx := range validIdx {
		sum += out[idx]
	}
	m := sum / float64(len(validIdx))
	for _, idx := range validIdx {
		out[idx] -= m
	}
	return out
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	cp := make([]float64, len(xs))
	copy(cp, xs)
	sort.Float64s(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2.0
}

func meanSlice(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	sum := 0.0
	for _, v := range xs {
		sum += v
	}
	return sum / float64(len(xs))
}

func sampleStd(xs []float64) float64 {
	if len(xs) < 2 {
		return 0
	}
	m := meanSlice(xs)
	sum := 0.0
	for _, v := range xs {
		d := v - m
		sum += d * d
	}
	return math.Sqrt(sum / float64(len(xs)-1))
}

func avgRanks(xs []float64) []float64 {
	n := len(xs)
	if n == 0 {
		return nil
	}
	type pair struct {
		idx int
		val float64
	}
	ps := make([]pair, n)
	for i, v := range xs {
		ps[i] = pair{idx: i, val: v}
	}
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].val != ps[j].val {
			return ps[i].val < ps[j].val
		}
		return ps[i].idx < ps[j].idx
	})
	out := make([]float64, n)
	for i := 0; i < n; {
		j := i + 1
		for j < n && ps[j].val == ps[i].val {
			j++
		}
		avg := float64(i+1+j) / 2.0
		for k := i; k < j; k++ {
			out[ps[k].idx] = avg
		}
		i = j
	}
	return out
}

func solveLinear(a [][]float64, b []float64) ([]float64, bool) {
	n := len(b)
	if n == 0 || len(a) != n {
		return nil, false
	}
	mat := make([][]float64, n)
	rhs := make([]float64, n)
	for i := 0; i < n; i++ {
		mat[i] = make([]float64, n)
		copy(mat[i], a[i])
		rhs[i] = b[i]
	}
	for col := 0; col < n; col++ {
		piv := col
		maxAbs := math.Abs(mat[col][col])
		for row := col + 1; row < n; row++ {
			if v := math.Abs(mat[row][col]); v > maxAbs {
				maxAbs = v
				piv = row
			}
		}
		if maxAbs < 1e-12 || math.IsNaN(maxAbs) {
			return nil, false
		}
		if piv != col {
			mat[col], mat[piv] = mat[piv], mat[col]
			rhs[col], rhs[piv] = rhs[piv], rhs[col]
		}
		diag := mat[col][col]
		for j := col; j < n; j++ {
			mat[col][j] /= diag
		}
		rhs[col] /= diag
		for row := 0; row < n; row++ {
			if row == col {
				continue
			}
			f := mat[row][col]
			if f == 0 {
				continue
			}
			for j := col; j < n; j++ {
				mat[row][j] -= f * mat[col][j]
			}
			rhs[row] -= f * rhs[col]
		}
	}
	return rhs, true
}
