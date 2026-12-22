package quantfactor

import (
	"math"
	"sort"
	"strings"
)

// DatedReturn associates a daily return with its trading date.
type DatedReturn struct {
	Date string
	Ret  float64
}

// PortfolioCandidate represents one candidate asset entering portfolio construction.
type PortfolioCandidate struct {
	Symbol       string
	Market       string
	Industry     string
	Score        float64
	Volatility   float64       // Annualized volatility (e.g. 0.25 = 25%); computed from Returns if <= 0
	Returns      []float64     // Trailing ~60d daily returns for backward-compatible correlation & vol calculation
	DatedReturns []DatedReturn // Optional returns aligned by trading date
	MaxWeight    float64       // Optional per-candidate single-stock weight cap (<=0 uses PortfolioOptions.MaxSingleWeight)
}

// PortfolioOptions controls correlation deduplication, sector caps, and Risk Parity weighting.
type PortfolioOptions struct {
	MaxPicks          int
	CorrThreshold     float64            // Default 0.75: candidates with maxCorr > threshold are penalized & deferred
	MaxIndustryCount  int                // Max picks per industry before deferring (default 3)
	MaxIndustryWeight float64            // Fraction of GrossExposure capped per industry (default 0.35)
	MinSingleWeight   float64            // Default 0.05
	MaxSingleWeight   float64            // Default 0.25
	GrossExposure     float64            // Total allocated weight target (default 1.0, scaled by Regime)
	PriorHoldings     map[string]float64 // Optional previous-period holdings/weights for rebalance buffer & turnover control
	RebalanceBuffer   float64            // Optional score buffer granted to prior holdings to curb boundary churn
	TurnoverPenalty   float64            // Optional extra score penalty on newly entering symbols relative to prior holdings
}

// PortfolioAllocation is the constructed holding record for a selected candidate.
type PortfolioAllocation struct {
	Symbol        string  `json:"symbol"`
	Market        string  `json:"market"`
	Industry      string  `json:"industry"`
	TargetWeight  float64 `json:"targetWeight"`
	Volatility    float64 `json:"volatility"`
	MaxCorr       float64 `json:"maxCorr"`
	CorrWith      string  `json:"corrWith,omitempty"`
	CorrPenalized bool    `json:"corrPenalized"`
	EffectiveRank int     `json:"effectiveRank"`
	Retained      bool    `json:"retained,omitempty"`
	DownsideVol   float64 `json:"downsideVol,omitempty"`
	CVaR95        float64 `json:"cvar95,omitempty"`
}

// PortfolioResult summarizes constructed portfolio allocations and diversification metrics.
type PortfolioResult struct {
	Allocations       []PortfolioAllocation          `json:"allocations"`
	BySymbol          map[string]PortfolioAllocation `json:"-"`
	GrossExposure     float64                        `json:"grossExposure"`
	AvgPairwiseCorr   float64                        `json:"avgPairwiseCorr"`
	MaxIndustryShare  float64                        `json:"maxIndustryShare"`
	CorrPenalizedCnt  int                            `json:"corrPenalizedCount"`
	TurnoverRate      float64                        `json:"turnoverRate"`
	RetainedCount     int                            `json:"retainedCount"`
	AvgCVaR95         float64                        `json:"avgCvar95,omitempty"`
	EffectiveHoldings float64                        `json:"effectiveHoldings,omitempty"`
	NEff              float64                        `json:"nEff,omitempty"`
}

func tailCorrelation(a, b []float64) (float64, int, bool) {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 15 {
		return 0, n, false
	}
	sa := a[len(a)-n:]
	sb := b[len(b)-n:]
	ma := meanSlice(sa)
	mb := meanSlice(sb)
	var num, da, db float64
	for i := 0; i < n; i++ {
		xa := sa[i] - ma
		xb := sb[i] - mb
		num += xa * xb
		da += xa * xa
		db += xb * xb
	}
	denom := math.Sqrt(da * db)
	if denom <= 1e-12 {
		return 0, n, false
	}
	return num / denom, n, true
}

func datedCorrelation(a, b []DatedReturn) (float64, int, bool) {
	bm := make(map[string]float64, len(b))
	for _, r := range b {
		date := strings.TrimSpace(r.Date)
		if len(date) >= 10 {
			date = date[:10]
		}
		if date != "" {
			bm[date] = r.Ret
		}
	}
	var x, y []float64
	seenA := make(map[string]struct{}, len(a))
	for _, r := range a {
		date := strings.TrimSpace(r.Date)
		if len(date) >= 10 {
			date = date[:10]
		}
		if date == "" {
			continue
		}
		if _, exists := seenA[date]; exists {
			continue
		}
		seenA[date] = struct{}{}
		if v, ok := bm[date]; ok {
			x = append(x, r.Ret)
			y = append(y, v)
		}
	}
	if len(x) < 15 {
		return 0, len(x), false
	}
	ma, mb := meanSlice(x), meanSlice(y)
	var num, da, db float64
	for i := range x {
		dx, dy := x[i]-ma, y[i]-mb
		num += dx * dy
		da += dx * dx
		db += dy * dy
	}
	denom := math.Sqrt(da * db)
	if denom <= 1e-12 {
		return 0, len(x), false
	}
	return num / denom, len(x), true
}

func candidateReturnSlice(c PortfolioCandidate) []float64 {
	if len(c.DatedReturns) > 0 {
		rets := make([]float64, 0, len(c.DatedReturns))
		for _, d := range c.DatedReturns {
			rets = append(rets, d.Ret)
		}
		return rets
	}
	return c.Returns
}

func downsideAnnualizedVol(rets []float64) float64 {
	if len(rets) < 10 {
		return 0
	}
	var sum float64
	for _, r := range rets {
		if math.IsNaN(r) || math.IsInf(r, 0) {
			continue
		}
		if r < 0 {
			sum += r * r
		}
	}
	return math.Sqrt(252.0 * sum / float64(len(rets)))
}

func historicalCVaR95(rets []float64) float64 {
	if len(rets) < 10 {
		return 0
	}
	clean := make([]float64, 0, len(rets))
	for _, r := range rets {
		if !math.IsNaN(r) && !math.IsInf(r, 0) {
			clean = append(clean, r)
		}
	}
	if len(clean) == 0 {
		return 0
	}
	sort.Float64s(clean)
	tailN := int(math.Ceil(0.05 * float64(len(clean))))
	if tailN < 1 {
		tailN = 1
	}
	return math.Max(0, -meanSlice(clean[:tailN]))
}

func resolveCandidateRiskMetrics(c PortfolioCandidate) (symVol, downsideVol, cvar95, effRisk float64) {
	symVol = resolveCandidateVol(c)
	rets := candidateReturnSlice(c)
	downsideVol = downsideAnnualizedVol(rets)
	cvar95 = historicalCVaR95(rets)
	if len(rets) >= 15 {
		downsideVol = math.Min(math.Max(downsideVol, 0.04), 1.80)
	}
	if len(rets) >= 15 && downsideVol > 0 {
		effRisk = clamp(0.55*downsideVol+0.30*symVol+0.15*(cvar95*math.Sqrt(252)*0.45), 0.06, 1.50)
	} else {
		effRisk = symVol
	}
	return
}

func resolveCandidateVol(c PortfolioCandidate) float64 {
	if c.Volatility > 0 && !math.IsNaN(c.Volatility) && !math.IsInf(c.Volatility, 0) {
		return math.Min(math.Max(c.Volatility, 0.06), 1.50)
	}
	if len(c.DatedReturns) > 0 {
		if len(c.DatedReturns) >= 10 {
			r := make([]float64, 0, len(c.DatedReturns))
			for _, d := range c.DatedReturns {
				r = append(r, d.Ret)
			}
			v := annualizedVol(r)
			if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
				return math.Min(math.Max(v, 0.06), 1.50)
			}
		}
		return 0.25
	}
	if len(c.Returns) >= 10 {
		v := annualizedVol(c.Returns)
		if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
			return math.Min(math.Max(v, 0.06), 1.50)
		}
	}
	return 0.25
}

func rawCandidateCorrelation(a, b PortfolioCandidate) (float64, int, bool) {
	if len(a.DatedReturns) > 0 && len(b.DatedReturns) > 0 {
		return datedCorrelation(a.DatedReturns, b.DatedReturns)
	}
	return tailCorrelation(a.Returns, b.Returns)
}

func candidateCorrelation(a, b PortfolioCandidate) (float64, bool) {
	rawCorr, n, ok := rawCandidateCorrelation(a, b)
	if !ok {
		return 0, false
	}
	prior := 0.15
	if strings.TrimSpace(a.Industry) != "" && strings.EqualFold(strings.TrimSpace(a.Industry), strings.TrimSpace(b.Industry)) {
		prior = 0.35
	}
	shrink := math.Min(math.Max(12.0/float64(n+12), 0.08), 0.45)
	if math.Abs(rawCorr) >= 0.92 {
		shrink = math.Min(shrink, 0.10)
	}
	return clamp((1.0-shrink)*rawCorr+shrink*prior, -1, 1), true
}

func normalizedSymbol(symbol string) string {
	return strings.ToUpper(strings.TrimSpace(symbol))
}

// ledoitWolfCovariance builds a PSD covariance estimate shrunk toward a
// constant-correlation target. Unequal histories are aligned on their tails.
func ledoitWolfCovariance(series [][]float64) [][]float64 {
	n := len(series)
	if n == 0 {
		return nil
	}
	obs := math.MaxInt
	for _, s := range series {
		if len(s) < obs {
			obs = len(s)
		}
	}
	if obs == math.MaxInt || obs < 2 {
		cov := make([][]float64, n)
		for i := range cov {
			cov[i] = make([]float64, n)
			cov[i][i] = 0.06 * 0.06
		}
		return cov
	}
	aligned := make([][]float64, n)
	mu := make([]float64, n)
	for i, s := range series {
		aligned[i] = s[len(s)-obs:]
		mu[i] = meanSlice(aligned[i])
	}
	cov := make([][]float64, n)
	for i := range cov {
		cov[i] = make([]float64, n)
	}
	for i := 0; i < n; i++ {
		for j := i; j < n; j++ {
			a, b := aligned[i], aligned[j]
			var s float64
			for k := 0; k < obs; k++ {
				s += (a[k] - mu[i]) * (b[k] - mu[j])
			}
			cov[i][j] = s / float64(obs-1)
			cov[j][i] = cov[i][j]
		}
	}
	avgCorr, count := 0.0, 0
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			den := math.Sqrt(math.Max(cov[i][i], 1e-10) * math.Max(cov[j][j], 1e-10))
			if den > 0 {
				avgCorr += cov[i][j] / den
				count++
			}
		}
	}
	if count > 0 {
		avgCorr /= float64(count)
	}
	avgCorr = clamp(avgCorr, -0.95/math.Max(float64(n-1), 1), 0.95)
	target := make([][]float64, n)
	for i := range target {
		target[i] = make([]float64, n)
		for j := range target[i] {
			if i == j {
				target[i][j] = math.Max(cov[i][i], 1e-8)
			} else {
				target[i][j] = avgCorr * math.Sqrt(math.Max(cov[i][i], 1e-8)*math.Max(cov[j][j], 1e-8))
			}
		}
	}
	// Ledoit-Wolf intensity: beta estimates covariance sampling noise, delta is
	// the squared distance to the constant-correlation target.
	delta, beta := 0.0, 0.0
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			d := cov[i][j] - target[i][j]
			delta += d * d
		}
	}
	for k := 0; k < obs; k++ {
		for i := 0; i < n; i++ {
			for j := 0; j < n; j++ {
				x := (aligned[i][k] - mu[i]) * (aligned[j][k] - mu[j])
				d := x - cov[i][j]
				beta += d * d
			}
		}
	}
	if obs > 0 {
		beta /= float64(obs * obs)
	}
	lambda := 1.0
	if delta > 1e-18 {
		lambda = clamp(beta/delta, 0, 1)
	}
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			cov[i][j] = (1-lambda)*cov[i][j] + lambda*target[i][j]
		}
	}
	return cov
}

func ercCoordinateDescent(cov [][]float64, budgets []float64, iterations int) []float64 {
	n := len(cov)
	if n == 0 {
		return nil
	}
	w := make([]float64, n)
	sumB := 0.0
	for _, b := range budgets {
		sumB += math.Max(b, 0.01)
	}
	for i, b := range budgets {
		w[i] = math.Max(b, 0.01) / sumB
	}
	for it := 0; it < iterations; it++ {
		maxChange := 0.0
		for i := range w {
			a := math.Max(cov[i][i], 1e-10)
			b := 0.0
			for j := range w {
				if j != i {
					b += cov[i][j] * w[j]
				}
			}
			budget := math.Max(budgets[i], 0.01) / sumB
			updated := (-b + math.Sqrt(b*b+4*a*budget)) / (2 * a)
			if math.IsNaN(updated) || math.IsInf(updated, 0) || updated <= 0 {
				updated = w[i]
			}
			maxChange = math.Max(maxChange, math.Abs(updated-w[i]))
			w[i] = updated
		}
		if maxChange < 1e-9 {
			break
		}
	}
	s := 0.0
	for _, x := range w {
		s += x
	}
	if s > 0 {
		for i := range w {
			w[i] /= s
		}
	}
	return w
}

// projectPortfolioWeights finds a feasible allocation under the joint name,
// industry and gross constraints. Any infeasible remainder stays in cash.
func projectPortfolioWeights(preferred []float64, lower, target float64, upper []float64, industries []string, industryCap float64) []float64 {
	n := len(preferred)
	out := make([]float64, n)
	if n == 0 || target <= 0 {
		return out
	}
	if lower < 0 {
		lower = 0
	}
	for i := range out {
		out[i] = lower
	}
	group := func(i int) string {
		if i < len(industries) && strings.TrimSpace(industries[i]) != "" {
			return strings.TrimSpace(industries[i])
		}
		return "__OTHER__"
	}
	groupSum := map[string]float64{}
	for i := range out {
		groupSum[group(i)] += out[i]
	}
	base := 0.0
	for _, w := range out {
		base += w
	}
	if base > target {
		for i := range out {
			out[i] = 0
		}
		clear(groupSum)
		base = 0
	}
	remaining := target - base
	for pass := 0; pass < n+2 && remaining > 1e-10; pass++ {
		weightSum := 0.0
		for i := range out {
			if out[i] < upper[i]-1e-12 && groupSum[group(i)] < industryCap-1e-12 {
				weightSum += math.Max(preferred[i], 1e-12)
			}
		}
		if weightSum == 0 {
			break
		}
		added := 0.0
		for i := range out {
			g := group(i)
			if out[i] >= upper[i]-1e-12 || groupSum[g] >= industryCap-1e-12 {
				continue
			}
			proposal := remaining * math.Max(preferred[i], 1e-12) / weightSum
			room := math.Min(upper[i]-out[i], industryCap-groupSum[g])
			inc := math.Min(proposal, room)
			if inc > 0 {
				out[i] += inc
				groupSum[g] += inc
				added += inc
			}
		}
		if added <= 1e-12 {
			break
		}
		remaining -= added
	}
	return out
}

// ConstructPortfolio builds an industry-capped, correlation-deduplicated Risk Parity portfolio.
func ConstructPortfolio(cands []PortfolioCandidate, opts PortfolioOptions) PortfolioResult {
	res := PortfolioResult{BySymbol: map[string]PortfolioAllocation{}}
	if opts.MaxPicks <= 0 || opts.MaxPicks > len(cands) {
		opts.MaxPicks = len(cands)
	}
	if opts.CorrThreshold <= 0 {
		opts.CorrThreshold = 0.75
	}
	if opts.MaxIndustryCount <= 0 {
		opts.MaxIndustryCount = 3
	}
	if opts.MaxIndustryWeight <= 0 || opts.MaxIndustryWeight > 1 {
		opts.MaxIndustryWeight = 0.35
	}
	if opts.MinSingleWeight < 0 {
		opts.MinSingleWeight = 0.02
	}
	if opts.MaxSingleWeight <= 0 || opts.MaxSingleWeight > 1 {
		opts.MaxSingleWeight = 0.25
	}
	if opts.GrossExposure <= 0 {
		opts.GrossExposure = 1.0
	}

	prior := make(map[string]float64, len(opts.PriorHoldings))
	for symbol, weight := range opts.PriorHoldings {
		if weight > 0 && !math.IsNaN(weight) && !math.IsInf(weight, 0) {
			if normalized := normalizedSymbol(symbol); normalized != "" {
				prior[normalized] += weight
			}
		}
	}
	priorEnabled := len(prior) > 0
	bufferEnabled := priorEnabled && (opts.RebalanceBuffer > 0 || opts.TurnoverPenalty > 0)
	priorWeightSum := 0.0
	allUnitWeights := priorEnabled
	for _, weight := range prior {
		priorWeightSum += weight
		if math.Abs(weight-1) > 1e-9 {
			allUnitWeights = false
		}
	}
	if allUnitWeights {
		priorWeightSum = opts.GrossExposure
	}
	priorWeights := make(map[string]float64, len(prior))
	if allUnitWeights && len(prior) > 0 {
		equalWeight := opts.GrossExposure / float64(len(prior))
		for symbol := range prior {
			priorWeights[symbol] = equalWeight
		}
	} else {
		for symbol, weight := range prior {
			priorWeights[symbol] = weight
		}
	}
	calculateTurnover := func() {
		if !priorEnabled || priorWeightSum <= 0 {
			return
		}
		newWeights := make(map[string]float64, len(res.BySymbol))
		for symbol, alloc := range res.BySymbol {
			newWeights[normalizedSymbol(symbol)] = alloc.TargetWeight
		}
		var turnover float64
		for symbol, weight := range priorWeights {
			turnover += math.Abs(weight - newWeights[symbol])
		}
		for symbol, weight := range newWeights {
			if _, held := priorWeights[symbol]; !held {
				turnover += math.Abs(weight)
			}
		}
		denom := math.Max(res.GrossExposure, priorWeightSum)
		if denom > 0 {
			res.TurnoverRate = math.Min(math.Max(roundN(0.5*turnover/denom, 4), 0), 1)
		}
	}
	if len(cands) == 0 {
		calculateTurnover()
		return res
	}

	sorted := append([]PortfolioCandidate(nil), cands...)
	sort.SliceStable(sorted, func(i, j int) bool {
		adjustedScore := func(c PortfolioCandidate) float64 {
			score := c.Score
			if !bufferEnabled {
				return score
			}
			if _, held := prior[normalizedSymbol(c.Symbol)]; held {
				return score + opts.RebalanceBuffer
			}
			return score - opts.TurnoverPenalty
		}
		ai, aj := adjustedScore(sorted[i]), adjustedScore(sorted[j])
		if ai != aj {
			return ai > aj
		}
		return sorted[i].Symbol < sorted[j].Symbol
	})

	type selectedItem struct {
		cand             PortfolioCandidate
		vol              float64
		downsideVol      float64
		cvar95           float64
		effRisk          float64
		maxCorr          float64
		corrWith         string
		corrPenalized    bool
		industryDeferred bool
	}

	selected := make([]selectedItem, 0, opts.MaxPicks)
	deferred := make([]selectedItem, 0)
	indCnt := map[string]int{}

	maxCorrWithSelected := func(c PortfolioCandidate) (float64, string) {
		bestC := 0.0
		bestSym := ""
		for _, sel := range selected {
			corr, ok := candidateCorrelation(c, sel.cand)
			if ok && corr > bestC {
				bestC = corr
				bestSym = sel.cand.Symbol
			}
		}
		return bestC, bestSym
	}

	for _, c := range sorted {
		ind := strings.TrimSpace(c.Industry)
		vol, downsideVol, cvar95, effRisk := resolveCandidateRiskMetrics(c)
		mc, cw := maxCorrWithSelected(c)
		corrPen := mc > opts.CorrThreshold
		indFull := ind != "" && indCnt[ind] >= opts.MaxIndustryCount
		if len(selected) >= opts.MaxPicks {
			break
		}
		if corrPen || indFull {
			deferred = append(deferred, selectedItem{
				cand: c, vol: vol, downsideVol: downsideVol, cvar95: cvar95, effRisk: effRisk, maxCorr: mc, corrWith: cw, corrPenalized: corrPen, industryDeferred: indFull,
			})
			continue
		}
		if ind != "" {
			indCnt[ind]++
		}
		selected = append(selected, selectedItem{
			cand: c, vol: vol, downsideVol: downsideVol, cvar95: cvar95, effRisk: effRisk, maxCorr: mc, corrWith: cw, corrPenalized: false,
		})
	}

	for _, item := range deferred {
		if len(selected) >= opts.MaxPicks {
			break
		}
		if item.industryDeferred {
			ind := strings.TrimSpace(item.cand.Industry)
			if ind != "" && indCnt[ind] >= opts.MaxIndustryCount {
				continue
			}
		}
		mc, cw := maxCorrWithSelected(item.cand)
		item.maxCorr = mc
		item.corrWith = cw
		item.corrPenalized = mc > opts.CorrThreshold
		selected = append(selected, item)
		if ind := strings.TrimSpace(item.cand.Industry); ind != "" {
			indCnt[ind]++
		}
	}

	n := len(selected)
	if n == 0 {
		calculateTurnover()
		return res
	}

	// Risk Parity 初始权重（1 / effective tail risk），高相关补位标的额外 0.65x 惩罚
	relW := make([]float64, n)
	var sumW float64
	for i := range selected {
		w := 1.0 / math.Max(selected[i].effRisk, 0.06)
		if selected[i].corrPenalized {
			w *= 0.65
			res.CorrPenalizedCnt++
		}
		relW[i] = w
		sumW += w
	}
	if sumW > 0 {
		for i := range relW {
			relW[i] /= sumW
		}
	}
	returns := make([][]float64, n)
	budgets := make([]float64, n)
	for i, it := range selected {
		returns[i] = candidateReturnSlice(it.cand)
		budgets[i] = math.Max(0.05, (1.0+0.01*clamp(it.cand.Score-50, -30, 30))/math.Max(it.effRisk, 0.06))
	}
	if cov := ledoitWolfCovariance(returns); len(cov) == n {
		relW = ercCoordinateDescent(cov, budgets, 80)
	}

	// 检查各行业是否足以在 MaxIndustryWeight 内把全权重分散完毕，避免无可分散对象时死循环
	distinctNonEmptyInd := map[string]bool{}
	for _, it := range selected {
		ind := strings.TrimSpace(it.cand.Industry)
		if ind == "" {
			ind = "__OTHER_" + it.cand.Symbol
		}
		distinctNonEmptyInd[ind] = true
	}
	canEnforceIndCap := opts.MaxIndustryWeight < 1

	minBound := math.Min(opts.MinSingleWeight, 1.0/float64(n))
	maxBound := opts.MaxSingleWeight
	if maxBound <= 0 {
		maxBound = 0.25
	}
	upperBounds := make([]float64, n)
	upperSum := 0.0
	for _, it := range selected {
		if it.cand.MaxWeight > 0 && it.cand.MaxWeight < minBound {
			minBound = it.cand.MaxWeight
		}
	}
	for i := range selected {
		upperBounds[i] = maxBound
		if selected[i].cand.MaxWeight > 0 && selected[i].cand.MaxWeight < maxBound {
			upperBounds[i] = selected[i].cand.MaxWeight
		}
		upperSum += upperBounds[i]
	}
	capacity := upperSum
	if canEnforceIndCap {
		industryCounts := make(map[string]int, len(distinctNonEmptyInd))
		for _, it := range selected {
			ind := strings.TrimSpace(it.cand.Industry)
			if ind == "" {
				ind = "__OTHER_" + it.cand.Symbol
			}
			industryCounts[ind]++
		}
		indCap := 0.0
		for _, count := range industryCounts {
			indCap += math.Min(float64(count)*maxBound, opts.MaxIndustryWeight)
		}
		if indCap > 0 && indCap < capacity {
			capacity = indCap
		}
	}
	if capacity > 1 {
		capacity = 1
	}

	industryCap := 1.0
	if canEnforceIndCap {
		industryCap = opts.MaxIndustryWeight
	}
	industries := make([]string, n)
	for i, it := range selected {
		industries[i] = it.cand.Industry
	}
	targetGross := opts.GrossExposure * capacity
	for i := range upperBounds {
		upperBounds[i] *= opts.GrossExposure
	}
	minAbsolute := minBound * opts.GrossExposure
	industryCapAbsolute := industryCap * opts.GrossExposure
	industryCount := map[string]int{}
	for _, ind := range industries {
		key := strings.TrimSpace(ind)
		if key == "" {
			key = "__OTHER__"
		}
		industryCount[key]++
	}
	for _, count := range industryCount {
		minAbsolute = math.Min(minAbsolute, industryCapAbsolute/float64(count))
	}
	if minAbsolute*float64(n) > targetGross {
		minAbsolute = 0
	}
	targetWeights := projectPortfolioWeights(relW, minAbsolute, targetGross, upperBounds, industries, industryCapAbsolute)

	// 计算最终组合目标权重与行业聚集度指标
	indFinal := map[string]float64{}
	allocs := make([]PortfolioAllocation, n)
	gross := 0.0
	for i, it := range selected {
		tw := targetWeights[i]
		gross += tw
		ind := strings.TrimSpace(it.cand.Industry)
		if ind != "" {
			indFinal[ind] += tw / math.Max(opts.GrossExposure, 1e-12)
		}
		alloc := PortfolioAllocation{
			Symbol:        it.cand.Symbol,
			Market:        it.cand.Market,
			Industry:      it.cand.Industry,
			TargetWeight:  tw,
			Volatility:    roundN(it.vol, 4),
			DownsideVol:   roundN(it.downsideVol, 4),
			CVaR95:        roundN(it.cvar95, 4),
			MaxCorr:       roundN(it.maxCorr, 4),
			CorrWith:      it.corrWith,
			CorrPenalized: it.corrPenalized,
			EffectiveRank: i + 1,
		}
		if priorEnabled {
			_, alloc.Retained = prior[normalizedSymbol(it.cand.Symbol)]
			if alloc.Retained {
				res.RetainedCount++
			}
		}
		allocs[i] = alloc
		res.BySymbol[it.cand.Symbol] = alloc
	}

	var pairSum float64
	pairCnt := 0
	// 保留平均相关性的原始统计口径；收缩估计用于筛选与惩罚。
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if c, _, ok := rawCandidateCorrelation(selected[i].cand, selected[j].cand); ok {
				pairSum += c
				pairCnt++
			}
		}
	}
	maxInd := 0.0
	for _, w := range indFinal {
		if w > maxInd {
			maxInd = w
		}
	}

	res.Allocations = allocs
	res.GrossExposure = roundN(gross, 4)
	neff := 0.0
	for _, w := range targetWeights {
		if w > 0 {
			neff += (w / gross) * (w / gross)
		}
	}
	if neff > 0 {
		neff = 1 / neff
		res.EffectiveHoldings = roundN(neff, 4)
		res.NEff = res.EffectiveHoldings
	}
	if pairCnt > 0 {
		res.AvgPairwiseCorr = roundN(pairSum/float64(pairCnt), 4)
	}
	res.MaxIndustryShare = roundN(maxInd, 4)
	if gross > 0 {
		var cvarSum float64
		for _, alloc := range allocs {
			cvarSum += alloc.TargetWeight * alloc.CVaR95
		}
		res.AvgCVaR95 = roundN(cvarSum/gross, 4)
	}
	calculateTurnover()
	return res
}
