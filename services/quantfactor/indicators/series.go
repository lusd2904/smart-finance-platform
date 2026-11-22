// Package indicators provides unified O(N) technical indicator series shared by
// data-api, market-worker, and analytics services.
package indicators

import "math"

// RollingMean computes O(N) simple moving average via prefix sums.
func RollingMean(xs []float64, length int) []*float64 {
	n := len(xs)
	out := make([]*float64, n)
	if length <= 0 || n == 0 {
		return out
	}
	sum := 0.0
	for i := 0; i < n; i++ {
		sum += xs[i]
		if i >= length {
			sum -= xs[i-length]
		}
		if i+1 >= length {
			out[i] = ptr(round4(sum / float64(length)))
		}
	}
	return out
}

// EMA computes O(N) exponential moving average (alpha = 2/(length+1)).
func EMA(xs []float64, length int) []*float64 {
	n := len(xs)
	out := make([]*float64, n)
	if length <= 0 || n == 0 {
		return out
	}
	alpha := 2.0 / (float64(length) + 1)
	cur := xs[0]
	out[0] = ptr(round4(cur))
	for i := 1; i < n; i++ {
		cur = alpha*xs[i] + (1-alpha)*cur
		out[i] = ptr(round4(cur))
	}
	return out
}

// RSI computes O(N) standard Wilder-smoothed RSI seeded by initial SMA.
// Flat series (avgGain == 0 && avgLoss == 0) yields neutral 50.
func RSI(close []float64, length int) []*float64 {
	n := len(close)
	out := make([]*float64, n)
	if length <= 0 || n <= length {
		return out
	}
	var sumG, sumL float64
	for i := 1; i <= length; i++ {
		d := close[i] - close[i-1]
		if d > 0 {
			sumG += d
		} else if d < 0 {
			sumL -= d
		}
	}
	avgG := sumG / float64(length)
	avgL := sumL / float64(length)
	out[length] = ptr(round2(rsiVal(avgG, avgL)))
	for i := length + 1; i < n; i++ {
		d := close[i] - close[i-1]
		g, l := 0.0, 0.0
		if d > 0 {
			g = d
		} else if d < 0 {
			l = -d
		}
		avgG = (avgG*float64(length-1) + g) / float64(length)
		avgL = (avgL*float64(length-1) + l) / float64(length)
		out[i] = ptr(round2(rsiVal(avgG, avgL)))
	}
	return out
}

func rsiVal(avgG, avgL float64) float64 {
	if avgG == 0 && avgL == 0 {
		return 50
	}
	if avgL == 0 {
		return 100
	}
	return 100 - 100/(1+avgG/avgL)
}

// MACD returns (dif, dea/signal, hist) using standard 12/26/9 EMAs.
func MACD(close []float64, fast, slow, signal int) (dif, dea, hist []*float64) {
	n := len(close)
	dif = make([]*float64, n)
	dea = make([]*float64, n)
	hist = make([]*float64, n)
	if n == 0 || fast <= 0 || slow <= 0 || signal <= 0 {
		return
	}
	eFast := emaRaw(close, fast)
	eSlow := emaRaw(close, slow)
	difRaw := make([]float64, n)
	for i := 0; i < n; i++ {
		difRaw[i] = eFast[i] - eSlow[i]
		dif[i] = ptr(round4(difRaw[i]))
	}
	deaRaw := emaRaw(difRaw, signal)
	for i := 0; i < n; i++ {
		dea[i] = ptr(round4(deaRaw[i]))
		hist[i] = ptr(round4(difRaw[i] - deaRaw[i]))
	}
	return
}

// BOLL computes O(N) Bollinger Bands (using sample std N-1, consistent with quantfactor).
func BOLL(close []float64, length int, mult float64) (mid, upper, lower []*float64) {
	n := len(close)
	mid = make([]*float64, n)
	upper = make([]*float64, n)
	lower = make([]*float64, n)
	if length <= 1 || n < length {
		return
	}
	// FIX 2026-11-22 (Q4b): 以首个价格为偏移量做"平移求和"，避免 sumSq − sum²/n 在价格量级大、
	// 波动小时的灾难性抵消（结果与原公式数学等价）。
	shift := close[0]
	var sum, sumSq float64
	for i := 0; i < n; i++ {
		x := close[i] - shift
		sum += x
		sumSq += x * x
		if i >= length {
			old := close[i-length] - shift
			sum -= old
			sumSq -= old * old
		}
		if i+1 >= length {
			m := shift + sum/float64(length)
			// Numerically safe variance with sample denominator (length-1)
			v := (sumSq - sum*sum/float64(length)) / float64(length-1)
			if v < 0 {
				v = 0
			}
			sd := math.Sqrt(v)
			mid[i] = ptr(round4(m))
			upper[i] = ptr(round4(m + mult*sd))
			lower[i] = ptr(round4(m - mult*sd))
		}
	}
	return
}

// ATR computes O(N) Wilder-smoothed Average True Range.
func ATR(high, low, close []float64, length int) []*float64 {
	n := len(close)
	out := make([]*float64, n)
	// Q4c: high / low / close 长度不一致时直接返回空序列，避免越界 panic。
	if length <= 0 || n < length || len(high) != n || len(low) != n {
		return out
	}
	tr := make([]float64, n)
	tr[0] = high[0] - low[0]
	for i := 1; i < n; i++ {
		hl := high[i] - low[i]
		hc := math.Abs(high[i] - close[i-1])
		lc := math.Abs(low[i] - close[i-1])
		tr[i] = math.Max(hl, math.Max(hc, lc))
	}
	sum := 0.0
	for i := 0; i < length; i++ {
		sum += tr[i]
	}
	cur := sum / float64(length)
	out[length-1] = ptr(round4(cur))
	for i := length; i < n; i++ {
		cur = (cur*float64(length-1) + tr[i]) / float64(length)
		out[i] = ptr(round4(cur))
	}
	return out
}

// KDJ computes O(N) KDJ using monotonic deques for rolling high/low,
// honoring the signal smoothing period (default 3) and standard initial K=D=50.
func KDJ(high, low, close []float64, length, signal int) (kOut, dOut, jOut []*float64) {
	n := len(close)
	kOut = make([]*float64, n)
	dOut = make([]*float64, n)
	jOut = make([]*float64, n)
	if length <= 0 || n == 0 || len(high) != n || len(low) != n { // Q4c
		return
	}
	if signal <= 0 {
		signal = 3
	}
	rMax := rollingMaxSeries(high, length)
	rMin := rollingMinSeries(low, length)
	alpha := 1.0 / float64(signal)
	k, d := 50.0, 50.0
	for i := 0; i < n; i++ {
		if i+1 < length {
			continue
		}
		rsv := 50.0
		if span := rMax[i] - rMin[i]; span > 0 {
			rsv = (close[i] - rMin[i]) / span * 100
		}
		k = (1-alpha)*k + alpha*rsv
		d = (1-alpha)*d + alpha*k
		j := 3*k - 2*d
		kOut[i] = ptr(round2(k))
		dOut[i] = ptr(round2(d))
		jOut[i] = ptr(round2(j))
	}
	return
}

// WilliamsR computes O(N) Williams %R via monotonic deques.
func WilliamsR(high, low, close []float64, length int) []*float64 {
	n := len(close)
	out := make([]*float64, n)
	if length <= 0 || n == 0 || len(high) != n || len(low) != n { // Q4c
		return out
	}
	rMax := rollingMaxSeries(high, length)
	rMin := rollingMinSeries(low, length)
	for i := length - 1; i < n; i++ {
		if span := rMax[i] - rMin[i]; span > 0 {
			out[i] = ptr(round2(-100 * (rMax[i] - close[i]) / span))
		} else {
			out[i] = ptr(-50.0)
		}
	}
	return out
}

// OBV computes O(N) On-Balance Volume starting from 0.
func OBV(close, volume []float64) []*float64 {
	n := len(close)
	out := make([]*float64, n)
	if n == 0 {
		return out
	}
	acc := 0.0
	out[0] = ptr(0)
	for i := 1; i < n; i++ {
		v := 0.0
		if i < len(volume) && volume[i] > 0 {
			v = volume[i]
		}
		if close[i] > close[i-1] {
			acc += v
		} else if close[i] < close[i-1] {
			acc -= v
		}
		out[i] = ptr(round2(acc))
	}
	return out
}

func rollingMaxSeries(xs []float64, w int) []float64 {
	n := len(xs)
	out := make([]float64, n)
	dq := make([]int, 0, w)
	for i := 0; i < n; i++ {
		for len(dq) > 0 && dq[0] <= i-w {
			dq = dq[1:]
		}
		for len(dq) > 0 && xs[dq[len(dq)-1]] <= xs[i] {
			dq = dq[:len(dq)-1]
		}
		dq = append(dq, i)
		out[i] = xs[dq[0]]
	}
	return out
}

func rollingMinSeries(xs []float64, w int) []float64 {
	n := len(xs)
	out := make([]float64, n)
	dq := make([]int, 0, w)
	for i := 0; i < n; i++ {
		for len(dq) > 0 && dq[0] <= i-w {
			dq = dq[1:]
		}
		for len(dq) > 0 && xs[dq[len(dq)-1]] >= xs[i] {
			dq = dq[:len(dq)-1]
		}
		dq = append(dq, i)
		out[i] = xs[dq[0]]
	}
	return out
}

func emaRaw(xs []float64, length int) []float64 {
	out := make([]float64, len(xs))
	if len(xs) == 0 {
		return out
	}
	alpha := 2.0 / (float64(length) + 1)
	out[0] = xs[0]
	for i := 1; i < len(xs); i++ {
		out[i] = alpha*xs[i] + (1-alpha)*out[i-1]
	}
	return out
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
func ptr(v float64) *float64   { return &v }
