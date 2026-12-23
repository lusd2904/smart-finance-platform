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

// ForwardReturns computes tradable forward returns from next-day open Open[t+1]
// to Close[t+period] so daily post-close factors never assume same-bar Close[t] fills.
func ForwardReturns(open, close [][]float64, period int) [][]float64 {
	rows := len(close)
	out := make([][]float64, rows)
	for t := 0; t < rows; t++ {
		cols := len(close[t])
		out[t] = nans(cols)
		if period <= 0 || t+1 >= rows || t+period >= rows {
			continue
		}
		entryIdx := t + 1
		exitIdx := t + period
		if entryIdx >= len(open) {
			continue
		}
		for j := 0; j < cols; j++ {
			if j >= len(open[entryIdx]) || j >= len(close[exitIdx]) {
				continue
			}
			entry := open[entryIdx][j]
			exit := close[exitIdx][j]
			if math.IsNaN(entry) || math.IsInf(entry, 0) || entry <= 0 ||
				math.IsNaN(exit) || math.IsInf(exit, 0) || exit <= 0 {
				continue
			}
			out[t][j] = (exit - entry) / entry
		}
	}
	return out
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
		if ic == nil {
			ics = append(ics, math.NaN())
		} else {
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
// Student-t p-value for an overlapping-horizon IC series.
// Variance (gamma0), lag autocovariance (paired non-NaN samples only), standard error,
// and degrees of freedom all strictly use the valid finite sample count nValid.
func neweyWestTStat(ics []float64, lag int) (tStat, pVal *float64) {
	n := len(ics)
	if n < 3 {
		return nil, nil
	}
	valid := make([]float64, 0, n)
	isValid := make([]bool, n)
	for i, v := range ics {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			valid = append(valid, v)
			isValid[i] = true
		}
	}
	nValid := len(valid)
	if nValid < 3 {
		return nil, nil
	}
	if lag < 0 {
		lag = 0
	}
	if lag >= nValid-1 {
		lag = nValid - 2
	}
	m := mean(valid)
	res := make([]float64, n)
	for i, v := range ics {
		if isValid[i] {
			res[i] = v - m
		}
	}
	nf := float64(nValid)
	gamma0 := 0.0
	for i, ok := range isValid {
		if ok {
			gamma0 += res[i] * res[i]
		}
	}
	gamma0 /= nf
	lrv := gamma0
	for l := 1; l <= lag; l++ {
		w := 1.0 - float64(l)/float64(lag+1)
		g := 0.0
		for t := l; t < n; t++ {
			if isValid[t] && isValid[t-l] {
				g += res[t] * res[t-l]
			}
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
	p := studentTwoSidedP(math.Abs(t), nValid-1)
	return finitePtr(round4(t)), finitePtr(round4(p))
}

// factorTurnover computes the average daily replacement rate of the top quantile
// (Q5) portfolio in [0, 1]. Lower turnover means more stable factor ranks.
func factorTurnover(factor [][]float64, q, horizon int) *float64 {
	if q < 2 || horizon < 1 || len(factor) <= horizon {
		return nil
	}
	minN := MinCrossSection
	if q > minN {
		minN = q
	}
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
			continue
		}
		if i >= horizon {
			prevTop := topQuantileSet(factor[i-horizon], q, minN)
			if len(prevTop) == 0 {
				continue
			}
			overlap := 0
			for sym := range curTop {
				if _, ok := prevTop[sym]; ok {
					overlap++
				}
			}
			turnSum += 1.0 - float64(overlap)/math.Sqrt(float64(len(curTop)*len(prevTop)))
			turnDays++
		}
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

func EvaluateFactor(factor, open, close [][]float64, periods []int) []HorizonRow {
	if periods == nil {
		periods = Periods
	}
	symCount := 0
	if len(close) > 0 {
		symCount = len(close[0])
	}
	rows := make([]HorizonRow, 0, len(periods))
	for _, p := range periods {
		fwd := ForwardReturns(open, close, p)
		ics := DailyIC(factor, fwd)
		validICs := finiteValues(ics)
		qstats := QuantileMeans(factor, fwd, Quantiles)
		var icMean, icStd *float64
		var ir *float64
		if len(validICs) > 0 {
			m := mean(validICs)
			icMean = finitePtr(round4(m))
			if len(validICs) > 1 {
				s := stdSample(validICs)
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
		bandwidth := int(math.Floor(4 * math.Pow(float64(len(validICs))/100, 2.0/9.0)))
		if bandwidth > lag {
			lag = bandwidth
		}
		tStat, pVal := neweyWestTStat(ics, lag)
		turnover := factorTurnover(factor, Quantiles, p)
		ewmaICIR := ewmaICIR(ics, 20)
		ewmaMult := 1.0
		if ewmaICIR != nil {
			ewmaMult = math.Max(0.5, math.Min(1.5, 1+0.2*(*ewmaICIR)))
		}
		weightMult := ewmaMult
		var pos *float64
		if len(validICs) > 0 {
			c := 0
			for _, v := range validICs {
				if v > 0 {
					c++
				}
			}
			x := round4(float64(c) / float64(len(validICs)))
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
			EWMAICIR:        ewmaICIR,
			WeightMult:      &weightMult,
			ICPositiveRatio: pos,
			SampleDates:     len(validICs),
			SymbolCount:     symCount,
			Quantiles:       qstats,
			Spread:          spread,
			OK:              len(validICs) >= MinICDates && icMean != nil,
		})
	}
	return rows
}

func ewmaICIR(values []float64, halfLife float64) *float64 {
	if halfLife <= 0 {
		return nil
	}
	alpha := 1 - math.Exp(math.Log(0.5)/halfLife)
	mean, variance, initialized := 0.0, 0.0, false
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		if !initialized {
			mean, initialized = value, true
			continue
		}
		delta := value - mean
		mean += alpha * delta
		variance = (1 - alpha) * (variance + alpha*delta*delta)
	}
	if !initialized || variance <= 1e-18 {
		return nil
	}
	return finitePtr(mean / math.Sqrt(variance))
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

func finiteValues(values []float64) []float64 {
	out := make([]float64, 0, len(values))
	for _, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			out = append(out, v)
		}
	}
	return out
}

func topQuantileSet(values []float64, q, minN int) map[int]struct{} {
	valid, indexes := make([]float64, 0, len(values)), make([]int, 0, len(values))
	for i, v := range values {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			valid, indexes = append(valid, v), append(indexes, i)
		}
	}
	out := map[int]struct{}{}
	if len(valid) < minN {
		return out
	}
	for i, rank := range ranks(valid) {
		if int(math.Floor((rank-1)*float64(q)/float64(len(valid)))) >= q-1 {
			out[indexes[i]] = struct{}{}
		}
	}
	return out
}

func studentTwoSidedP(t float64, df int) float64 {
	if df <= 0 {
		return math.NaN()
	}
	x := float64(df) / (float64(df) + t*t)
	return regularizedBeta(x, float64(df)/2, 0.5)
}

func regularizedBeta(x, a, b float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return 1
	}
	bt := math.Exp(logGamma(a+b) - logGamma(a) - logGamma(b) + a*math.Log(x) + b*math.Log1p(-x))
	if x < (a+1)/(a+b+2) {
		return bt * betaFraction(x, a, b) / a
	}
	return 1 - bt*betaFraction(1-x, b, a)/b
}

func betaFraction(x, a, b float64) float64 {
	const maxIter, eps, tiny = 200, 3e-14, 1e-300
	qab, qap, qam := a+b, a+1, a-1
	c, d := 1.0, 1-qab*x/qap
	if math.Abs(d) < tiny {
		d = tiny
	}
	d = 1 / d
	h := d
	for m := 1; m <= maxIter; m++ {
		mf := float64(m)
		aa := mf * (b - mf) * x / ((qam + 2*mf) * (a + 2*mf))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		h *= d * c
		aa = -(a + mf) * (qab + mf) * x / ((a + 2*mf) * (qap + 2*mf))
		d = 1 + aa*d
		if math.Abs(d) < tiny {
			d = tiny
		}
		c = 1 + aa/c
		if math.Abs(c) < tiny {
			c = tiny
		}
		d = 1 / d
		delta := d * c
		h *= delta
		if math.Abs(delta-1) < eps {
			break
		}
	}
	return h
}

func logGamma(z float64) float64 {
	coeff := []float64{676.5203681218851, -1259.1392167224028, 771.3234287776531, -176.6150291621406, 12.507343278686905, -0.13857109526572012, 9.984369578019572e-6, 1.5056327351493116e-7}
	if z < 0.5 {
		return math.Log(math.Pi) - math.Log(math.Sin(math.Pi*z)) - logGamma(1-z)
	}
	z--
	x := 0.99999999999980993
	for i, v := range coeff {
		x += v / (z + float64(i) + 1)
	}
	t := z + 7.5
	return 0.5*math.Log(2*math.Pi) + (z+0.5)*math.Log(t) - t + math.Log(x)
}

func maskActive(p Panel, values [][]float64) [][]float64 {
	out := make([][]float64, len(values))
	for i := range values {
		out[i] = append([]float64(nil), values[i]...)
		if i < len(p.ActiveMask) {
			for j := range out[i] {
				if j >= len(p.ActiveMask[i]) || !p.ActiveMask[i][j] {
					out[i][j] = math.NaN()
				}
			}
		}
	}
	return out
}
