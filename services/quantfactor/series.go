package quantfactor

import (
	"math"
	"sort"
)

func finite(v float64, def float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return v
}

func ratio(num, den float64) float64 {
	if den == 0 {
		return 0
	}
	return num / den
}

func last(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	return xs[len(xs)-1]
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// smoothRamp maps v linearly from [x0, x1] into [y0, y1], clamped outside.
// Used to replace brittle step-function cliffs with continuous smooth scores.
func smoothRamp(v, x0, x1, y0, y1 float64) float64 {
	if x1 == x0 {
		return (y0 + y1) / 2
	}
	t := (v - x0) / (x1 - x0)
	if t <= 0 {
		return y0
	}
	if t >= 1 {
		return y1
	}
	return y0 + t*(y1-y0)
}

func roundN(v float64, n int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	p := math.Pow(10, float64(n))
	return math.Round(v*p) / p
}

func rollingMean(xs []float64, length int) float64 {
	if length <= 0 || len(xs) < length {
		return 0
	}
	sum := 0.0
	for i := len(xs) - length; i < len(xs); i++ {
		sum += xs[i]
	}
	return sum / float64(length)
}

func rollingMeanAt(xs []float64, endExcl, length int) float64 {
	if length <= 0 || endExcl < length || endExcl > len(xs) {
		return 0
	}
	sum := 0.0
	for i := endExcl - length; i < endExcl; i++ {
		sum += xs[i]
	}
	return sum / float64(length)
}

func rollingStd(xs []float64, length int) float64 {
	if length <= 1 || len(xs) < length {
		return 0
	}
	mean := rollingMean(xs, length)
	sum := 0.0
	for i := len(xs) - length; i < len(xs); i++ {
		d := xs[i] - mean
		sum += d * d
	}
	return math.Sqrt(sum / float64(length-1))
}

func rollingMin(xs []float64, length int) float64 {
	if len(xs) == 0 {
		return 0
	}
	if length <= 0 || len(xs) < length {
		return minSlice(xs)
	}
	m := xs[len(xs)-length]
	for i := len(xs) - length + 1; i < len(xs); i++ {
		if xs[i] < m {
			m = xs[i]
		}
	}
	return m
}

func rollingMax(xs []float64, length int) float64 {
	if len(xs) == 0 {
		return 0
	}
	if length <= 0 || len(xs) < length {
		return maxSlice(xs)
	}
	m := xs[len(xs)-length]
	for i := len(xs) - length + 1; i < len(xs); i++ {
		if xs[i] > m {
			m = xs[i]
		}
	}
	return m
}

func minSlice(xs []float64) float64 {
	m := xs[0]
	for _, v := range xs[1:] {
		if v < m {
			m = v
		}
	}
	return m
}

func maxSlice(xs []float64) float64 {
	m := xs[0]
	for _, v := range xs[1:] {
		if v > m {
			m = v
		}
	}
	return m
}

func ewmaLast(xs []float64, span int) float64 {
	if len(xs) == 0 || span <= 0 {
		return 0
	}
	alpha := 2.0 / (float64(span) + 1)
	out := xs[0]
	for i := 1; i < len(xs); i++ {
		out = alpha*xs[i] + (1-alpha)*out
	}
	return out
}

// rsiWilder computes standard Wilder-smoothed RSI seeded by the initial SMA of
// gains and losses. Flat/suspended series (avgGain == 0 && avgLoss == 0) return
// neutral 50 instead of falsely reporting 100 (overbought).
func rsiWilder(close []float64, length int) float64 {
	n := len(close)
	if length <= 0 || n < length+1 {
		return 50
	}
	var sumGain, sumLoss float64
	for i := 1; i <= length; i++ {
		d := close[i] - close[i-1]
		if d > 0 {
			sumGain += d
		} else if d < 0 {
			sumLoss -= d
		}
	}
	avgGain := sumGain / float64(length)
	avgLoss := sumLoss / float64(length)
	for i := length + 1; i < n; i++ {
		d := close[i] - close[i-1]
		gain, loss := 0.0, 0.0
		if d > 0 {
			gain = d
		} else if d < 0 {
			loss = -d
		}
		avgGain = (avgGain*float64(length-1) + gain) / float64(length)
		avgLoss = (avgLoss*float64(length-1) + loss) / float64(length)
	}
	if avgGain == 0 && avgLoss == 0 {
		return 50
	}
	if avgLoss == 0 {
		return 100
	}
	rs := avgGain / avgLoss
	return 100 - 100/(1+rs)
}

func periodReturn(close []float64, period int) float64 {
	if len(close) <= period || period <= 0 {
		return 0
	}
	base := close[len(close)-1-period]
	return ratio(close[len(close)-1]-base, base) * 100
}

func pctChange(close []float64) []float64 {
	if len(close) <= 1 {
		return nil
	}
	out := make([]float64, len(close)-1)
	for i := 1; i < len(close); i++ {
		if close[i-1] != 0 {
			out[i-1] = (close[i] - close[i-1]) / close[i-1]
		}
	}
	return out
}

// volatility computes daily return sample std (%) over the last `length` real
// return observations (excluding the artificial 0 placeholder at index 0).
func volatility(close []float64, length int) float64 {
	rets := pctChange(close)
	if len(rets) < 2 {
		return 0
	}
	n := length
	if n > len(rets) {
		n = len(rets)
	}
	if n < 2 {
		return 0
	}
	tail := rets[len(rets)-n:]
	return rollingStd(tail, n) * 100
}

// downsideVol computes true target-0 semi-deviation (%) = sqrt(mean(min(r,0)^2)) * 100.
// Unlike std(negReturns), a stock dropping a constant -5% every day correctly yields 5.0%
// instead of 0.0%.
func downsideVol(close []float64, length int) float64 {
	rets := pctChange(close)
	if len(rets) < 2 {
		return 0
	}
	n := length
	if n > len(rets) {
		n = len(rets)
	}
	if n < 1 {
		return 0
	}
	tail := rets[len(rets)-n:]
	sumSq := 0.0
	for _, r := range tail {
		if r < 0 {
			sumSq += r * r
		}
	}
	return math.Sqrt(sumSq/float64(n)) * 100
}

func maxDrawdown(close []float64, length int) float64 {
	if length > len(close) {
		length = len(close)
	}
	if length == 0 {
		return 0
	}
	window := close[len(close)-length:]
	runMax := window[0]
	minDD := 0.0
	for _, v := range window {
		if v > runMax {
			runMax = v
		}
		if runMax != 0 {
			dd := (v - runMax) / runMax
			if dd < minDD {
				minDD = dd
			}
		}
	}
	return minDD * 100
}

func corrTail(a, b []float64, length int) float64 {
	if len(a) < 2 || len(b) < 2 {
		return 0
	}
	n := length
	if n > len(a) {
		n = len(a)
	}
	if n > len(b) {
		n = len(b)
	}
	if n < 2 {
		return 0
	}
	aa := a[len(a)-n:]
	bb := b[len(b)-n:]
	ma := rollingMean(aa, n)
	mb := rollingMean(bb, n)
	var num, da, db float64
	for i := 0; i < n; i++ {
		x := aa[i] - ma
		y := bb[i] - mb
		num += x * y
		da += x * x
		db += y * y
	}
	den := math.Sqrt(da * db)
	if den == 0 {
		return 0
	}
	return num / den
}

// rank computes average ranks (1-based) properly handling ties.
func rank(xs []float64) []float64 {
	n := len(xs)
	out := make([]float64, n)
	if n == 0 {
		return out
	}
	type pair struct {
		i int
		v float64
	}
	ps := make([]pair, n)
	for i, v := range xs {
		ps[i] = pair{i, v}
	}
	sort.Slice(ps, func(a, b int) bool {
		if ps[a].v != ps[b].v {
			return ps[a].v < ps[b].v
		}
		return ps[a].i < ps[b].i
	})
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

func rollingCorrLast(a, b []float64, window int) float64 {
	return corrTail(a, b, window)
}

func rollingCorrSeries(a, b []float64, window int) []float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	out := make([]float64, n)
	if window < 2 {
		return out
	}
	for i := window - 1; i < n; i++ {
		out[i] = corrTail(a[:i+1], b[:i+1], window)
	}
	return out
}

func rollingCovSeries(a, b []float64, window int) []float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	out := make([]float64, n)
	if window < 2 {
		return out
	}
	for i := window - 1; i < n; i++ {
		out[i] = rollingCovLast(a[:i+1], b[:i+1], window)
	}
	return out
}

func rollingCovLast(a, b []float64, window int) float64 {
	if len(a) < 2 || len(b) < 2 {
		return 0
	}
	n := window
	if n > len(a) {
		n = len(a)
	}
	if n > len(b) {
		n = len(b)
	}
	if n < 2 {
		return 0
	}
	aa := a[len(a)-n:]
	bb := b[len(b)-n:]
	ma := rollingMean(aa, n)
	mb := rollingMean(bb, n)
	var sum float64
	for i := 0; i < n; i++ {
		sum += (aa[i] - ma) * (bb[i] - mb)
	}
	return sum / float64(n-1)
}

// tsRankLast computes mid-rank percentile of the last observation within a fixed window.
func tsRankLast(xs []float64, window int) float64 {
	if len(xs) == 0 || window <= 0 {
		return 0
	}
	n := window
	if n > len(xs) {
		n = len(xs)
	}
	win := xs[len(xs)-n:]
	lastV := win[len(win)-1]
	if math.IsNaN(lastV) || math.IsInf(lastV, 0) {
		return 0
	}
	less, equal := 0, 0
	for _, v := range win {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if v < lastV {
			less++
		} else if v == lastV {
			equal++
		}
	}
	if less+equal == 0 {
		return 0
	}
	return (float64(less) + 0.5*float64(equal)) / float64(less+equal)
}

// rollingTsRankSeries computes a causal (zero look-ahead) rolling mid-rank series
// using only [max(0, i-window+1)..i] at each step i, decoupling factor values from
// total fetch history length.
func rollingTsRankSeries(xs []float64, window int) []float64 {
	n := len(xs)
	out := make([]float64, n)
	if n == 0 || window <= 0 {
		return out
	}
	for i := 0; i < n; i++ {
		out[i] = tsRankLast(xs[:i+1], window)
	}
	return out
}

// tsRankValidTail trims leading warmup indices before evaluating tsRankLast so
// uninitialized 0 placeholders do not skew short-history percentiles.
func tsRankValidTail(xs []float64, warmup, window int) float64 {
	if warmup < 0 {
		warmup = 0
	}
	if len(xs) <= warmup {
		return 0
	}
	return tsRankLast(xs[warmup:], window)
}

func argMaxLast(xs []float64, window int) float64 {
	if len(xs) == 0 {
		return 0
	}
	n := window
	if n > len(xs) {
		n = len(xs)
	}
	win := xs[len(xs)-n:]
	idx := 0
	m := win[0]
	for i, v := range win {
		if v > m {
			m = v
			idx = i
		}
	}
	return float64(idx)
}

func argMinLast(xs []float64, window int) float64 {
	if len(xs) == 0 {
		return 0
	}
	n := window
	if n > len(xs) {
		n = len(xs)
	}
	win := xs[len(xs)-n:]
	idx := 0
	m := win[0]
	for i, v := range win {
		if v < m {
			m = v
			idx = i
		}
	}
	return float64(idx)
}

func slopeLast(xs []float64, window int) float64 {
	if len(xs) < 3 {
		return 0
	}
	n := window
	if n > len(xs) {
		n = len(xs)
	}
	if n < 3 {
		return 0
	}
	win := xs[len(xs)-n:]
	meanX := float64(n-1) / 2.0
	meanY := rollingMean(win, n)
	var num, den float64
	for i := 0; i < n; i++ {
		x := float64(i) - meanX
		y := win[i] - meanY
		num += x * y
		den += x * x
	}
	if den == 0 {
		return 0
	}
	return num / den
}

func rsquareLast(xs []float64, window int) float64 {
	if len(xs) < 3 {
		return 0
	}
	n := window
	if n > len(xs) {
		n = len(xs)
	}
	if n < 3 {
		return 0
	}
	win := xs[len(xs)-n:]
	meanX := float64(n-1) / 2.0
	meanY := rollingMean(win, n)
	var xy, xx, yy float64
	for i := 0; i < n; i++ {
		x := float64(i) - meanX
		y := win[i] - meanY
		xy += x * y
		xx += x * x
		yy += y * y
	}
	den := xx * yy
	if den <= 0 {
		return 0
	}
	return (xy * xy) / den
}

func sign(v float64) float64 {
	if v > 0 {
		return 1
	}
	if v < 0 {
		return -1
	}
	return 0
}

func delay(xs []float64, period int) float64 {
	if period < 0 || len(xs) <= period {
		return 0
	}
	return xs[len(xs)-1-period]
}

func delta(xs []float64, period int) float64 {
	if period < 0 || len(xs) <= period {
		return 0
	}
	return xs[len(xs)-1] - xs[len(xs)-1-period]
}
