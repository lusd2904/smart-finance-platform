// Package indicators provides unified O(N) technical indicator series shared by
// data-api, market-worker, and analytics services.
package indicators

import "math"

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// RollingMean computes O(N) simple moving average via sliding sums,
// breaking and recovering cleanly across non-finite (NaN/Inf) points.
func RollingMean(xs []float64, length int) []*float64 {
	n := len(xs)
	out := make([]*float64, n)
	if length <= 0 || n == 0 {
		return out
	}
	sum := 0.0
	validRun := 0
	for i := 0; i < n; i++ {
		if !isFinite(xs[i]) {
			sum = 0
			validRun = 0
			continue
		}
		sum += xs[i]
		validRun++
		if validRun > length {
			sum -= xs[i-length]
		}
		if validRun >= length {
			out[i] = ptr(round4(sum / float64(length)))
		}
	}
	return out
}

// EMA computes O(N) exponential moving average (alpha = 2/(length+1)),
// resetting cleanly if a non-finite value appears.
func EMA(xs []float64, length int) []*float64 {
	n := len(xs)
	out := make([]*float64, n)
	if length <= 0 || n == 0 {
		return out
	}
	alpha := 2.0 / (float64(length) + 1)
	cur := 0.0
	hasCur := false
	for i := 0; i < n; i++ {
		if !isFinite(xs[i]) {
			hasCur = false
			continue
		}
		if !hasCur {
			cur = xs[i]
			hasCur = true
		} else {
			cur = alpha*xs[i] + (1-alpha)*cur
		}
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
	run := 0
	if isFinite(close[0]) {
		run = 1
	}
	var sumG, sumL, avgG, avgL float64
	seeded := false
	for i := 1; i < n; i++ {
		if !isFinite(close[i]) {
			run = 0
			seeded = false
			sumG = 0
			sumL = 0
			continue
		}
		if run == 0 {
			run = 1
			continue
		}
		d := close[i] - close[i-1]
		g, l := 0.0, 0.0
		if d > 0 {
			g = d
		} else if d < 0 {
			l = -d
		}
		run++
		if !seeded {
			sumG += g
			sumL += l
			if run == length+1 {
				avgG = sumG / float64(length)
				avgL = sumL / float64(length)
				seeded = true
				out[i] = ptr(round2(rsiVal(avgG, avgL)))
			}
			continue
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
		if isFinite(eFast[i]) && isFinite(eSlow[i]) {
			difRaw[i] = eFast[i] - eSlow[i]
			dif[i] = ptr(round4(difRaw[i]))
		} else {
			difRaw[i] = math.NaN()
		}
	}
	deaRaw := emaRaw(difRaw, signal)
	for i := 0; i < n; i++ {
		if isFinite(difRaw[i]) && isFinite(deaRaw[i]) {
			dea[i] = ptr(round4(deaRaw[i]))
			hist[i] = ptr(round4(difRaw[i] - deaRaw[i]))
		}
	}
	return
}

// BOLL computes Bollinger Bands (using sample std N-1, consistent with quantfactor)
// directly per window close[i-length+1 : i+1] to eliminate sliding cancellation/drift.
func BOLL(close []float64, length int, mult float64) (mid, upper, lower []*float64) {
	n := len(close)
	mid = make([]*float64, n)
	upper = make([]*float64, n)
	lower = make([]*float64, n)
	if length <= 1 || n < length {
		return
	}
	for i := length - 1; i < n; i++ {
		win := close[i-length+1 : i+1]
		sum := 0.0
		valid := true
		for _, v := range win {
			if !isFinite(v) {
				valid = false
				break
			}
			sum += v
		}
		if !valid {
			continue
		}
		m := sum / float64(length)
		var sq float64
		for _, v := range win {
			d := v - m
			sq += d * d
		}
		sd := math.Sqrt(sq / float64(length-1))
		mid[i] = ptr(round4(m))
		upper[i] = ptr(round4(m + mult*sd))
		lower[i] = ptr(round4(m - mult*sd))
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
	trValid := make([]bool, n)
	for i := 0; i < n; i++ {
		if !isFinite(high[i]) || !isFinite(low[i]) || !isFinite(close[i]) {
			continue
		}
		if i == 0 {
			tr[0] = high[0] - low[0]
			trValid[0] = true
			continue
		}
		if !isFinite(close[i-1]) {
			continue
		}
		hl := high[i] - low[i]
		hc := math.Abs(high[i] - close[i-1])
		lc := math.Abs(low[i] - close[i-1])
		tr[i] = math.Max(hl, math.Max(hc, lc))
		trValid[i] = true
	}
	sum := 0.0
	validRun := 0
	seeded := false
	cur := 0.0
	for i := 0; i < n; i++ {
		if !trValid[i] {
			sum = 0
			validRun = 0
			seeded = false
			continue
		}
		validRun++
		if !seeded {
			sum += tr[i]
			if validRun == length {
				cur = sum / float64(length)
				seeded = true
				out[i] = ptr(round4(cur))
			}
			continue
		}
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
		if i+1 < length || !isFinite(close[i]) || !isFinite(rMax[i]) || !isFinite(rMin[i]) {
			k, d = 50.0, 50.0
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
		if !isFinite(close[i]) || !isFinite(rMax[i]) || !isFinite(rMin[i]) {
			continue
		}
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
	prevClose := 0.0
	hasPrev := false
	for i := 0; i < n; i++ {
		if !isFinite(close[i]) {
			hasPrev = false
			continue
		}
		if !hasPrev {
			prevClose = close[i]
			hasPrev = true
			out[i] = ptr(round2(acc))
			continue
		}
		v := 0.0
		if i < len(volume) && isFinite(volume[i]) && volume[i] > 0 {
			v = volume[i]
		}
		if close[i] > prevClose {
			acc += v
		} else if close[i] < prevClose {
			acc -= v
		}
		prevClose = close[i]
		out[i] = ptr(round2(acc))
	}
	return out
}

func rollingMaxSeries(xs []float64, w int) []float64 {
	n := len(xs)
	out := make([]float64, n)
	dq := make([]int, 0, w)
	badUntil := -1
	for i := 0; i < n; i++ {
		if !isFinite(xs[i]) {
			dq = dq[:0]
			badUntil = i + w
			out[i] = math.NaN()
			continue
		}
		for len(dq) > 0 && dq[0] <= i-w {
			dq = dq[1:]
		}
		for len(dq) > 0 && xs[dq[len(dq)-1]] <= xs[i] {
			dq = dq[:len(dq)-1]
		}
		dq = append(dq, i)
		if i < badUntil || i+1 < w {
			out[i] = math.NaN()
		} else {
			out[i] = xs[dq[0]]
		}
	}
	return out
}

func rollingMinSeries(xs []float64, w int) []float64 {
	n := len(xs)
	out := make([]float64, n)
	dq := make([]int, 0, w)
	badUntil := -1
	for i := 0; i < n; i++ {
		if !isFinite(xs[i]) {
			dq = dq[:0]
			badUntil = i + w
			out[i] = math.NaN()
			continue
		}
		for len(dq) > 0 && dq[0] <= i-w {
			dq = dq[1:]
		}
		for len(dq) > 0 && xs[dq[len(dq)-1]] >= xs[i] {
			dq = dq[:len(dq)-1]
		}
		dq = append(dq, i)
		if i < badUntil || i+1 < w {
			out[i] = math.NaN()
		} else {
			out[i] = xs[dq[0]]
		}
	}
	return out
}

func emaRaw(xs []float64, length int) []float64 {
	out := make([]float64, len(xs))
	if len(xs) == 0 {
		return out
	}
	alpha := 2.0 / (float64(length) + 1)
	cur := 0.0
	hasCur := false
	for i := 0; i < len(xs); i++ {
		if !isFinite(xs[i]) {
			out[i] = math.NaN()
			hasCur = false
			continue
		}
		if !hasCur {
			cur = xs[i]
			hasCur = true
		} else {
			cur = alpha*xs[i] + (1-alpha)*cur
		}
		out[i] = cur
	}
	return out
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
func ptr(v float64) *float64   { return &v }
