// Package factorqc ports Alphalens-style IC / IR / quantile checks.
package factorqc

// Alphalens-style IC, Newey-West t-stat, quantile spread, and turnover math helpers.

import (
	"math"
	"sort"
)

func nans(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

func pctChange(panel [][]float64, period int) [][]float64 {
	out := make([][]float64, len(panel))
	for i := range panel {
		out[i] = nans(len(panel[i]))
		if i < period {
			continue
		}
		for j := range panel[i] {
			prev := panel[i-period][j]
			cur := panel[i][j]
			if math.IsNaN(prev) || math.IsNaN(cur) || prev == 0 {
				continue
			}
			out[i][j] = (cur - prev) / prev
		}
	}
	return out
}

func shiftNeg(panel [][]float64, period int) [][]float64 {
	out := make([][]float64, len(panel))
	for i := range panel {
		out[i] = nans(len(panel[i]))
		src := i + period
		if src >= len(panel) {
			continue
		}
		copy(out[i], panel[src])
	}
	return out
}

func ForwardReturns(close [][]float64, period int) [][]float64 {
	return shiftNeg(pctChange(close, period), period)
}

func spearman(left, right []float64) *float64 {
	xs, ys := []float64{}, []float64{}
	for i := 0; i < len(left) && i < len(right); i++ {
		if math.IsNaN(left[i]) || math.IsNaN(right[i]) || math.IsInf(left[i], 0) || math.IsInf(right[i], 0) {
			continue
		}
		xs = append(xs, left[i])
		ys = append(ys, right[i])
	}
	if len(xs) < MinCrossSection {
		return nil
	}
	rx := ranks(xs)
	ry := ranks(ys)
	return finitePtr(pearson(rx, ry))
}

// ranks computes standard average ranks (1-based) with proper tie handling.
func ranks(xs []float64) []float64 {
	n := len(xs)
	if n == 0 {
		return nil
	}
	type pair struct {
		i int
		v float64
	}
	ps := make([]pair, n)
	for i, v := range xs {
		ps[i] = pair{i, v}
	}
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].v != ps[j].v {
			return ps[i].v < ps[j].v
		}
		return ps[i].i < ps[j].i
	})
	out := make([]float64, n)
	for i := 0; i < n; {
		j := i + 1
		for j < n && ps[j].v == ps[i].v {
			j++
		}
		avgRank := float64(i+1+j) / 2.0
		for k := i; k < j; k++ {
			out[ps[k].i] = avgRank
		}
		i = j
	}
	return out
}

func pearson(a, b []float64) float64 {
	n := len(a)
	if n != len(b) || n < 2 {
		return math.NaN()
	}
	var ma, mb float64
	for i := 0; i < n; i++ {
		ma += a[i]
		mb += b[i]
	}
	ma /= float64(n)
	mb /= float64(n)
	var num, da, db float64
	for i := 0; i < n; i++ {
		x := a[i] - ma
		y := b[i] - mb
		num += x * y
		da += x * x
		db += y * y
	}
	den := math.Sqrt(da * db)
	if den == 0 {
		return math.NaN()
	}
	return num / den
}

func DailyIC(factor, fwd [][]float64) []float64 {
	ics := []float64{}
	n := len(factor)
	if len(fwd) < n {
		n = len(fwd)
	}
	for i := 0; i < n; i++ {
		ic := spearman(factor[i], fwd[i])
		if ic != nil {
			ics = append(ics, *ic)
		}
	}
	return ics
}

// QuantileMeans performs day-by-day cross-sectional quantile bucketing (Q1..Qq)
// and averages each quantile's daily return and Qq-Q1 long-short spread over time,
// eliminating cross-period pooling look-ahead bias and market beta contamination.
func QuantileMeans(factor, fwd [][]float64, q int) map[string]float64 {
	if q < 2 {
		return map[string]float64{}
	}
	minN := MinCrossSection
	if q > minN {
		minN = q
	}
	days := len(factor)
	if len(fwd) < days {
		days = len(fwd)
	}
	qSums := make([]float64, q)
	qDays := make([]int, q)
	spreadSum := 0.0
	spreadDays := 0

	for i := 0; i < days; i++ {
		cols := len(factor[i])
		if len(fwd[i]) < cols {
			cols = len(fwd[i])
		}
		fVals := make([]float64, 0, cols)
		rVals := make([]float64, 0, cols)
		uniq := map[float64]struct{}{}
		for j := 0; j < cols; j++ {
			fv, rv := factor[i][j], fwd[i][j]
			if math.IsNaN(fv) || math.IsNaN(rv) || math.IsInf(fv, 0) || math.IsInf(rv, 0) {
				continue
			}
			fVals = append(fVals, fv)
			rVals = append(rVals, rv)
			uniq[fv] = struct{}{}
		}
		n := len(fVals)
		if n < minN || len(uniq) < q {
			continue
		}
		rks := ranks(fVals)
		daySums := make([]float64, q)
		dayCounts := make([]int, q)
		for k := 0; k < n; k++ {
			bin := int(math.Floor((rks[k] - 1.0) * float64(q) / float64(n)))
			if bin < 0 {
				bin = 0
			} else if bin >= q {
				bin = q - 1
			}
			daySums[bin] += rVals[k]
			dayCounts[bin]++
		}
		var firstMean, lastMean float64
		hasFirst, hasLast := false, false
		for b := 0; b < q; b++ {
			if dayCounts[b] == 0 {
				continue
			}
			m := daySums[b] / float64(dayCounts[b])
			qSums[b] += m
			qDays[b]++
			if !hasFirst {
				firstMean = m
				hasFirst = true
			}
			lastMean = m
			hasLast = true
		}
		if hasFirst && hasLast {
			spreadSum += lastMean - firstMean
			spreadDays++
		}
	}

	out := map[string]float64{}
	for b := 0; b < q; b++ {
		if qDays[b] == 0 {
			continue
		}
		m := qSums[b] / float64(qDays[b])
		out["q"+itoa(b+1)] = round4(m * 100)
	}
	if spreadDays > 0 {
		out["spread"] = round4((spreadSum / float64(spreadDays)) * 100)
	}
	return out
}

// neweyWestTStat computes the Newey-West / HAC-adjusted t-statistic and two-sided
// normal p-value approximation for an overlapping-horizon IC series.
func neweyWestTStat(ics []float64, lag int) (tStat, pVal *float64) {
	n := len(ics)
	if n < 3 {
		return nil, nil
	}
	if lag < 0 {
		lag = 0
	}
	if lag >= n-1 {
		lag = n - 2
	}
	m := mean(ics)
	res := make([]float64, n)
	for i, v := range ics {
		res[i] = v - m
	}
	nf := float64(n)
	gamma0 := 0.0
	for _, e := range res {
		gamma0 += e * e
	}
	gamma0 /= nf
	lrv := gamma0
	for l := 1; l <= lag; l++ {
		w := 1.0 - float64(l)/float64(lag+1)
		g := 0.0
		for t := l; t < n; t++ {
			g += res[t] * res[t-l]
		}
		g /= nf
		lrv += 2.0 * w * g
	}
	if lrv <= 0 {
		lrv = gamma0
	}
	if lrv <= 1e-18 {
		return nil, nil
	}
	se := math.Sqrt(lrv / nf)
	if se <= 1e-12 {
		return nil, nil
	}
	t := m / se
	p := math.Erfc(math.Abs(t) / math.Sqrt2)
	return finitePtr(round4(t)), finitePtr(round4(p))
}

// factorTurnover computes the average daily replacement rate of the top quantile
// (Q5) portfolio in [0, 1]. Lower turnover means more stable factor ranks.
func factorTurnover(factor [][]float64, q int) *float64 {
	if q < 2 || len(factor) < 2 {
		return nil
	}
	minN := MinCrossSection
	if q > minN {
		minN = q
	}
	var prevTop map[int]struct{}
	turnSum := 0.0
	turnDays := 0
	for i := range factor {
		cols := len(factor[i])
		vals := make([]float64, 0, cols)
		idxs := make([]int, 0, cols)
		for j, v := range factor[i] {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			vals = append(vals, v)
			idxs = append(idxs, j)
		}
		n := len(vals)
		if n < minN {
			prevTop = nil
			continue
		}
		rks := ranks(vals)
		curTop := map[int]struct{}{}
		for k := 0; k < n; k++ {
			bin := int(math.Floor((rks[k] - 1.0) * float64(q) / float64(n)))
			if bin >= q-1 {
				curTop[idxs[k]] = struct{}{}
			}
		}
		if len(curTop) == 0 {
			prevTop = nil
			continue
		}
		if prevTop != nil && len(prevTop) > 0 {
			overlap := 0
			for sym := range curTop {
				if _, ok := prevTop[sym]; ok {
					overlap++
				}
			}
			turnSum += 1.0 - float64(overlap)/float64(len(curTop))
			turnDays++
		}
		prevTop = curTop
	}
	if turnDays == 0 {
		return nil
	}
	return finitePtr(round4(turnSum / float64(turnDays)))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func EvaluateFactor(factor, close [][]float64, periods []int) []HorizonRow {
	if periods == nil {
		periods = Periods
	}
	symCount := 0
	if len(close) > 0 {
		symCount = len(close[0])
	}
	turnover := factorTurnover(factor, Quantiles)
	rows := make([]HorizonRow, 0, len(periods))
	for _, p := range periods {
		fwd := ForwardReturns(close, p)
		ics := DailyIC(factor, fwd)
		qstats := QuantileMeans(factor, fwd, Quantiles)
		var icMean, icStd *float64
		var ir *float64
		if len(ics) > 0 {
			m := mean(ics)
			icMean = finitePtr(round4(m))
			if len(ics) > 1 {
				s := stdSample(ics)
				icStd = finitePtr(round4(s))
				if s != 0 && math.Abs(s) > 1e-12 {
					v := round4(m / s)
					ir = &v
				}
			}
		}
		lag := p - 1
		if lag < 0 {
			lag = 0
		}
		tStat, pVal := neweyWestTStat(ics, lag)
		var pos *float64
		if len(ics) > 0 {
			c := 0
			for _, v := range ics {
				if v > 0 {
					c++
				}
			}
			x := round4(float64(c) / float64(len(ics)))
			pos = &x
		}
		var spread *float64
		if s, ok := qstats["spread"]; ok {
			spread = &s
		}
		rows = append(rows, HorizonRow{
			Horizon:         p,
			ICMean:          icMean,
			ICStd:           icStd,
			IR:              ir,
			TStat:           tStat,
			PValue:          pVal,
			Turnover:        turnover,
			ICPositiveRatio: pos,
			SampleDates:     len(ics),
			SymbolCount:     symCount,
			Quantiles:       qstats,
			Spread:          spread,
			OK:              len(ics) >= MinICDates && icMean != nil,
		})
	}
	return rows
}

func mean(xs []float64) float64 {
	s := 0.0
	for _, v := range xs {
		s += v
	}
	return s / float64(len(xs))
}

func stdSample(xs []float64) float64 {
	if len(xs) < 2 {
		return math.NaN()
	}
	m := mean(xs)
	s := 0.0
	for _, v := range xs {
		d := v - m
		s += d * d
	}
	return math.Sqrt(s / float64(len(xs)-1))
}
