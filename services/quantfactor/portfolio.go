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
}

// PortfolioOptions controls correlation deduplication, sector caps, and Risk Parity weighting.
type PortfolioOptions struct {
	MaxPicks          int
	CorrThreshold     float64 // Default 0.75: candidates with maxCorr > threshold are penalized & deferred
	MaxIndustryCount  int     // Max picks per industry before deferring (default 3)
	MaxIndustryWeight float64 // Fraction of GrossExposure capped per industry (default 0.35)
	MinSingleWeight   float64 // Default 0.05
	MaxSingleWeight   float64 // Default 0.25
	GrossExposure     float64 // Total allocated weight target (default 1.0, scaled by Regime)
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
}

// PortfolioResult summarizes constructed portfolio allocations and diversification metrics.
type PortfolioResult struct {
	Allocations      []PortfolioAllocation          `json:"allocations"`
	BySymbol         map[string]PortfolioAllocation `json:"-"`
	GrossExposure    float64                        `json:"grossExposure"`
	AvgPairwiseCorr  float64                        `json:"avgPairwiseCorr"`
	MaxIndustryShare float64                        `json:"maxIndustryShare"`
	CorrPenalizedCnt int                            `json:"corrPenalizedCount"`
}

func tailCorrelation(a, b []float64) (float64, bool) {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 15 {
		return 0, false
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
		return 0, false
	}
	return num / denom, true
}

func datedCorrelation(a, b []DatedReturn) (float64, bool) {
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
		return 0, false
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
		return 0, false
	}
	return num / denom, true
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

func candidateCorrelation(a, b PortfolioCandidate) (float64, bool) {
	if len(a.DatedReturns) > 0 && len(b.DatedReturns) > 0 {
		return datedCorrelation(a.DatedReturns, b.DatedReturns)
	}
	return tailCorrelation(a.Returns, b.Returns)
}

// ConstructPortfolio builds an industry-capped, correlation-deduplicated Risk Parity portfolio.
func ConstructPortfolio(cands []PortfolioCandidate, opts PortfolioOptions) PortfolioResult {
	res := PortfolioResult{BySymbol: map[string]PortfolioAllocation{}}
	if len(cands) == 0 {
		return res
	}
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

	sorted := append([]PortfolioCandidate(nil), cands...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Score != sorted[j].Score {
			return sorted[i].Score > sorted[j].Score
		}
		return sorted[i].Symbol < sorted[j].Symbol
	})

	type selectedItem struct {
		cand          PortfolioCandidate
		vol           float64
		maxCorr       float64
		corrWith      string
		corrPenalized bool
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
		vol := resolveCandidateVol(c)
		mc, cw := maxCorrWithSelected(c)
		corrPen := mc > opts.CorrThreshold
		indFull := ind != "" && indCnt[ind] >= opts.MaxIndustryCount
		if len(selected) >= opts.MaxPicks {
			break
		}
		if corrPen || indFull {
			deferred = append(deferred, selectedItem{
				cand: c, vol: vol, maxCorr: mc, corrWith: cw, corrPenalized: corrPen,
			})
			continue
		}
		if ind != "" {
			indCnt[ind]++
		}
		selected = append(selected, selectedItem{
			cand: c, vol: vol, maxCorr: mc, corrWith: cw, corrPenalized: false,
		})
	}

	for _, item := range deferred {
		if len(selected) >= opts.MaxPicks {
			break
		}
		mc, cw := maxCorrWithSelected(item.cand)
		item.maxCorr = mc
		item.corrWith = cw
		item.corrPenalized = mc > opts.CorrThreshold
		selected = append(selected, item)
	}

	n := len(selected)
	if n == 0 {
		return res
	}

	// Risk Parity 初始权重（1 / volatility），高相关补位标的额外 0.65x 惩罚
	relW := make([]float64, n)
	var sumW float64
	for i := range selected {
		w := 1.0 / math.Max(selected[i].vol, 0.06)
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

	// 检查各行业是否足以在 MaxIndustryWeight 内把全权重分散完毕，避免无可分散对象时死循环
	distinctNonEmptyInd := map[string]bool{}
	for _, it := range selected {
		ind := strings.TrimSpace(it.cand.Industry)
		if ind == "" {
			ind = "__OTHER_" + it.cand.Symbol
		}
		distinctNonEmptyInd[ind] = true
	}
	canEnforceIndCap := len(distinctNonEmptyInd) >= int(math.Ceil(1.0/opts.MaxIndustryWeight)) && len(selected) > 1

	// 迭代投影到单票上下界与行业权重上限，严格保持 sum(relW) == 1.0
	for iter := 0; iter < 12; iter++ {
		// 1. 单票裁剪 + 归一化
		minBound := math.Min(opts.MinSingleWeight, 1.0/float64(n))
		maxBound := math.Max(opts.MaxSingleWeight, 1.0/float64(n))
		s := 0.0
		for i := range relW {
			if relW[i] < minBound {
				relW[i] = minBound
			}
			if relW[i] > maxBound {
				relW[i] = maxBound
			}
			s += relW[i]
		}
		if s > 0 {
			for i := range relW {
				relW[i] /= s
			}
		}

		// 2. 行业权重封顶与向未超限行业重分配
		if !canEnforceIndCap {
			continue
		}
		indSum := map[string]float64{}
		for i, it := range selected {
			ind := strings.TrimSpace(it.cand.Industry)
			if ind != "" {
				indSum[ind] += relW[i]
			}
		}
		excess := 0.0
		underSum := 0.0
		for i, it := range selected {
			ind := strings.TrimSpace(it.cand.Industry)
			if ind != "" && indSum[ind] > opts.MaxIndustryWeight+1e-9 {
				ratio := opts.MaxIndustryWeight / indSum[ind]
				cut := relW[i] * (1.0 - ratio)
				relW[i] *= ratio
				excess += cut
			} else {
				underSum += relW[i]
			}
		}
		if excess > 1e-9 && underSum > 1e-9 {
			for i, it := range selected {
				ind := strings.TrimSpace(it.cand.Industry)
				if ind == "" || indSum[ind] <= opts.MaxIndustryWeight+1e-9 {
					relW[i] += excess * (relW[i] / underSum)
				}
			}
		}
	}

	// 计算最终组合目标权重与行业聚集度指标
	indFinal := map[string]float64{}
	allocs := make([]PortfolioAllocation, n)
	gross := 0.0
	for i, it := range selected {
		tw := roundN(relW[i]*opts.GrossExposure, 4)
		gross += tw
		ind := strings.TrimSpace(it.cand.Industry)
		if ind != "" {
			indFinal[ind] += relW[i]
		}
		alloc := PortfolioAllocation{
			Symbol:        it.cand.Symbol,
			Market:        it.cand.Market,
			Industry:      it.cand.Industry,
			TargetWeight:  tw,
			Volatility:    roundN(it.vol, 4),
			MaxCorr:       roundN(it.maxCorr, 4),
			CorrWith:      it.corrWith,
			CorrPenalized: it.corrPenalized,
			EffectiveRank: i + 1,
		}
		allocs[i] = alloc
		res.BySymbol[it.cand.Symbol] = alloc
	}

	var pairSum float64
	pairCnt := 0
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if c, ok := candidateCorrelation(selected[i].cand, selected[j].cand); ok {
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
	if pairCnt > 0 {
		res.AvgPairwiseCorr = roundN(pairSum/float64(pairCnt), 4)
	}
	res.MaxIndustryShare = roundN(maxInd, 4)
	return res
}
