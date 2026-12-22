package jobs

// Phase P6: Purged & Embargoed Walk-Forward CV、Deflated Sharpe Ratio (DSR) 与 Benjamini-Hochberg FDR 多重检验校正。

import (
	"math"
	"sort"
)

const (
	lrnPurgeDays   = 5
	lrnEmbargoDays = 2
	lrnCVFolds     = 4
	lrnMinDSR      = 0.50
	lrnMaxFDR      = 0.10
)

type lrnFoldStat struct {
	Fold        int     `json:"fold"`
	StartDate   string  `json:"startDate"`
	EndDate     string  `json:"endDate"`
	Days        int     `json:"days"`
	Ex          float64 `json:"exNetPct"`
	RefEx       float64 `json:"refExNetPct"`
	Delta       float64 `json:"deltaNetPct"`
	IR          float64 `json:"ir"`
	Hit         float64 `json:"hitPct,omitempty"`
	Pass        bool    `json:"pass"`
	PurgeDays   int     `json:"purgeDays"`
	EmbargoDays int     `json:"embargoDays"`
}

func normalCDF(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		if math.IsInf(x, 1) {
			return 1.0
		}
		if math.IsInf(x, -1) {
			return 0.0
		}
		return 0.5
	}
	return 0.5 * (1.0 + math.Erf(x/math.Sqrt2))
}

// invNormalCDF computes the standard normal inverse CDF via Acklam's rational approximation.
func invNormalCDF(p float64) float64 {
	if math.IsNaN(p) || p <= 1e-12 {
		if p <= 1e-12 {
			p = 1e-12
		} else {
			return 0
		}
	}
	if p >= 1.0-1e-12 {
		p = 1.0 - 1e-12
	}
	a1, a2, a3 := -3.969683028665376e+01, 2.209460984245205e+02, -2.759285104469687e+02
	a4, a5, a6 := 1.383577518672690e+02, -3.066479806614716e+01, 2.506628277459239e+00
	b1, b2, b3 := -5.447609879822406e+01, 1.615858368580409e+02, -1.556989798598866e+02
	b4, b5 := 6.680131188771972e+01, -1.328068155288572e+01
	c1, c2, c3 := -7.784894002430293e-03, -3.223964580411365e-01, -2.400758277161838e+00
	c4, c5, c6 := -2.549732539343734e+00, 4.374664141464968e+00, 2.938163982698783e+00
	d1, d2, d3, d4 := 7.784695709041462e-03, 3.224671290700398e-01, 2.445134137142996e+00, 3.754408661907416e+00

	const pLow = 0.02425
	const pHigh = 1.0 - pLow
	if p < pLow {
		q := math.Sqrt(-2.0 * math.Log(p))
		return (((((c1*q+c2)*q+c3)*q+c4)*q+c5)*q + c6) / ((((d1*q+d2)*q+d3)*q+d4)*q + 1.0)
	}
	if p > pHigh {
		q := math.Sqrt(-2.0 * math.Log(1.0-p))
		return -(((((c1*q+c2)*q+c3)*q+c4)*q+c5)*q + c6) / ((((d1*q+d2)*q+d3)*q+d4)*q + 1.0)
	}
	q := p - 0.5
	r := q * q
	return (((((a1*r+a2)*r+a3)*r+a4)*r+a5)*r + a6) * q / (((((b1*r+b2)*r+b3)*r+b4)*r+b5)*r + 1.0)
}

func oneSidedPValueFromT(tStat float64) float64 {
	if math.IsNaN(tStat) {
		return 1.0
	}
	return r4(math.Min(1.0, math.Max(0.0, 1.0-normalCDF(tStat))))
}

func sharedSortedDates(candSeries, refSeries map[string]float64) []string {
	var dates []string
	for dt := range candSeries {
		if _, ok := refSeries[dt]; ok {
			dates = append(dates, dt)
		}
	}
	sort.Strings(dates)
	return dates
}

// evalPurgedWalkForward evaluates candSeries vs refSeries across time folds separated by (purgeDays + embargoDays) gaps.
func evalPurgedWalkForward(
	candSeries, refSeries map[string]float64,
	margin float64,
	nFolds, purgeDays, embargoDays int,
) ([]lrnFoldStat, int, bool) {
	dates := sharedSortedDates(candSeries, refSeries)
	n := len(dates)
	if n < 20 {
		return nil, 0, false
	}
	if nFolds <= 0 {
		nFolds = lrnCVFolds
	}
	if n < 60 && nFolds > 2 {
		nFolds = 2
	}
	if purgeDays < 0 {
		purgeDays = 0
	}
	if embargoDays < 0 {
		embargoDays = 0
	}
	gap := purgeDays + embargoDays
	const minFoldDays = 8

	effFolds := nFolds
	for effFolds > 1 {
		usable := n - (effFolds-1)*gap
		if usable >= effFolds*minFoldDays {
			break
		}
		effFolds--
	}
	if effFolds < 2 {
		return nil, 0, false
	}
	usable := n - (effFolds-1)*gap
	baseLen := usable / effFolds
	rem := usable % effFolds

	folds := make([]lrnFoldStat, 0, effFolds)
	passCount := 0
	lastFoldPass := false
	cur := 0
	for f := 0; f < effFolds; f++ {
		segLen := baseLen
		if f < rem {
			segLen++
		}
		start := cur
		end := start + segLen
		if end > n {
			end = n
		}
		cur = end + gap

		candVals := make([]float64, 0, end-start)
		refVals := make([]float64, 0, end-start)
		for i := start; i < end; i++ {
			dt := dates[i]
			candVals = append(candVals, candSeries[dt])
			refVals = append(refVals, refSeries[dt])
		}
		cs := lrnStats(candVals, nil, nil)
		rs := lrnStats(refVals, nil, nil)
		delta := r4(cs.Ex - rs.Ex)
		pass := delta >= r4(margin*100)
		if pass {
			passCount++
		}
		lastFoldPass = pass
		folds = append(folds, lrnFoldStat{
			Fold:        f + 1,
			StartDate:   dates[start],
			EndDate:     dates[end-1],
			Days:        end - start,
			Ex:          cs.Ex,
			RefEx:       rs.Ex,
			Delta:       delta,
			IR:          cs.IR,
			Pass:        pass,
			PurgeDays:   purgeDays,
			EmbargoDays: embargoDays,
		})
	}
	return folds, passCount, lastFoldPass
}

// deflatedSharpeRatio computes Bailey & Lopez de Prado (2014) DSR probability in [0, 1].
func deflatedSharpeRatio(diffSeries []float64, nTrials int) float64 {
	omega, gamma0 := lrnP4HACVariance(diffSeries, lrnHoldDays-1)
	effN := float64(len(diffSeries))
	if omega > 1e-15 && gamma0 > 0 {
		effN = math.Max(2, math.Min(float64(len(diffSeries)), float64(len(diffSeries))*gamma0/omega))
	}
	return lrnP4DeflatedSharpeRatio(diffSeries, nTrials, 1/math.Max(1, effN-1))
}

func lrnP4Variance(values []float64) float64 {
	if len(values) < 2 {
		return 0
	}
	m, _ := lrnMeanSD(values)
	sum := 0.0
	for _, v := range values {
		d := v - m
		sum += d * d
	}
	return sum / float64(len(values)-1)
}

func lrnP4DeflatedSharpeRatio(diffSeries []float64, nTrials int, trialSharpeVariance float64) float64 {
	return lrnP4DeflatedSharpeRatioWithTrials(diffSeries, nTrials, 0, trialSharpeVariance)
}

func lrnP4DeflatedSharpeRatioWithTrials(diffSeries []float64, nTrials int, trialSharpeMean, trialSharpeVariance float64) float64 {
	t := len(diffSeries)
	if t < 5 {
		return 0
	}
	if nTrials < 1 {
		nTrials = 1
	}
	mu, sd := lrnMeanSD(diffSeries)
	omega, gamma0 := lrnP4HACVariance(diffSeries, lrnHoldDays-1)
	effN := float64(t)
	if omega > 1e-15 && gamma0 > 0 {
		effN = math.Max(2, math.Min(float64(t), float64(t)*gamma0/omega))
	}
	trialSE := math.Sqrt(math.Max(0, trialSharpeVariance))
	if sd <= 1e-12 {
		if mu <= 1e-12 {
			return 0
		}
		sr0 := 0.0
		if nTrials > 1 {
			const euler = 0.5772156649015329
			z1 := invNormalCDF(1.0 - 1.0/float64(nTrials))
			z2 := invNormalCDF(1.0 - 1.0/(float64(nTrials)*math.E))
			sr0 = trialSharpeMean + trialSE*((1.0-euler)*z1+euler*z2)
		}
		se := 1.0 / math.Sqrt(math.Max(1, effN-1))
		return r4(normalCDF((10.0 - sr0) / se))
	}
	sr := mu / sd
	g3, g4 := 0.0, 0.0
	for _, x := range diffSeries {
		z := (x - mu) / sd
		z2 := z * z
		g3 += z2 * z
		g4 += z2 * z2
	}
	g3 /= float64(t)
	g4 /= float64(t)
	numer := math.Max(0.05, 1.0-g3*sr+((g4-1.0)/4.0)*sr*sr)
	se := math.Sqrt(numer / math.Max(1, effN-1))
	sr0 := 0.0
	if nTrials > 1 {
		const euler = 0.5772156649015329
		z1 := invNormalCDF(1.0 - 1.0/float64(nTrials))
		z2 := invNormalCDF(1.0 - 1.0/(float64(nTrials)*math.E))
		sr0 = trialSharpeMean + trialSE*((1.0-euler)*z1+euler*z2)
	}
	return r4(math.Min(1.0, math.Max(0.0, normalCDF((sr-sr0)/math.Max(se, 1e-12)))))
}

func lrnP4HACVariance(values []float64, lag int) (float64, float64) {
	if len(values) == 0 {
		return 0, 0
	}
	mu, _ := lrnMeanSD(values)
	gamma0 := 0.0
	for _, v := range values {
		d := v - mu
		gamma0 += d * d
	}
	gamma0 /= float64(len(values))
	omega := gamma0
	for k := 1; k <= lag && k < len(values); k++ {
		g := 0.0
		for i := k; i < len(values); i++ {
			g += (values[i] - mu) * (values[i-k] - mu)
		}
		g /= float64(len(values))
		omega += 2 * (1 - float64(k)/float64(lag+1)) * g
	}
	return math.Max(omega, 1e-15), gamma0
}

// benjaminiHochbergFDR computes BH-adjusted q-values preserving input slice order.
func benjaminiHochbergFDR(pValues []float64) []float64 {
	m := len(pValues)
	if m == 0 {
		return nil
	}
	type pair struct {
		idx int
		p   float64
	}
	items := make([]pair, m)
	for i, p := range pValues {
		if math.IsNaN(p) || p > 1.0 {
			p = 1.0
		} else if p < 0.0 {
			p = 0.0
		}
		items[i] = pair{idx: i, p: p}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].p != items[j].p {
			return items[i].p < items[j].p
		}
		return items[i].idx < items[j].idx
	})
	qSorted := make([]float64, m)
	prevMin := 1.0
	for k := m - 1; k >= 0; k-- {
		rawQ := items[k].p * float64(m) / float64(k+1)
		if rawQ < prevMin {
			prevMin = rawQ
		}
		qSorted[k] = r4(math.Max(0.0, math.Min(1.0, prevMin)))
	}
	out := make([]float64, m)
	for k, it := range items {
		out[it.idx] = qSorted[k]
	}
	return out
}
