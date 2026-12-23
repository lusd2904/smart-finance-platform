package quantfactor

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Bar is one daily OHLCV row (time ascending).
type Bar struct {
	Date     string
	Open     float64
	High     float64
	Low      float64
	Close    float64
	Volume   float64
	Turnover float64 // optional; falls back to close*volume when <= 0
}

type Metrics struct {
	OK           bool
	Reason       string
	HistoryCount int
	TradeDate    string
	Values       map[string]float64
	Alpha101     map[string]float64
	Alpha158     map[string]float64
	Alpha101N    int
	Alpha158N    int
}

func (m Metrics) Get(key string, def float64) float64 {
	if m.Values == nil {
		return def
	}
	if v, ok := m.Values[key]; ok {
		return finite(v, def)
	}
	return def
}

// Has reports whether key exists in Values with a finite numeric value (Q3).
func (m Metrics) Has(key string) bool {
	_, ok := m.GetStrict(key)
	return ok
}

// GetStrict returns (val, true) when key exists and is finite AND its indicator
// warmup period (Q3/Q4) is satisfied by HistoryCount, otherwise (0, false).
func (m Metrics) GetStrict(key string) (float64, bool) {
	if m.Values == nil {
		return 0, false
	}
	v, ok := m.Values[key]
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	if minBars, hasMin := metricMinHistory[key]; hasMin && m.HistoryCount < minBars {
		return 0, false
	}
	return v, true
}

// WarmupValid returns per-indicator readiness flags based on HistoryCount (Q4).
func (m Metrics) WarmupValid() map[string]bool {
	out := make(map[string]bool, len(metricMinHistory))
	for k, minBars := range metricMinHistory {
		out[k] = m.HistoryCount >= minBars
	}
	return out
}

var metricMinHistory = map[string]int{
	"ma5": 5, "ma10": 10, "ma20": 20, "ma30": 30, "ma60": 60, "ma120": 120,
	"ema12": 12, "ema26": 26, "macdHist": 35,
	"bollMid20": 20, "bollUpper20": 20, "bollLower20": 20, "bollBandwidth20": 20, "bollPercentB20": 20,
	"vwap20": 20, "vwapDistance20": 20,
	"rsi6": 7, "rsi14": 15, "rsi28": 29,
	"return5": 6, "roc12": 13, "return20": 21, "return60": 61,
	"maSlope20": 25,
	"adx14":     28, "atr14": 15, "atr14Percent": 15,
	"mfi14": 15, "cmf20": 20, "stochK14": 14, "williamsR14": 14, "cci20": 20,
	"distanceHigh20": 20, "distanceHigh60": 60, "pricePosition20": 20, "pricePosition60": 60,
	"volatility5": 6, "volatility20": 21, "volatility60": 61, "downsideVol20": 21,
	"avgVolume5": 5, "avgVolume20": 20, "avgVolume60": 60, "volumeRatio60": 60,
	"maxDrawdown20": 20, "maxDrawdown60": 60,
	"amihudIlliq20": 21, "overnightRet20": 21, "intradayRet20": 20,
	"near52WHigh": 252, "mom120_20": 141,
	"latestClose": 1, "dayChangePercent": 2, "returnVolatilityRatio20": 21, "maSpread20_60": 60,
	"kMid": 1, "upperShadow": 1, "lowerShadow": 1, "distanceLow20": 20, "supportDistance": 20,
	"volumeRatio5": 5, "volumeRatio20": 20, "volumeTrend20": 20, "avgDollarVolume20": 20,
	"obvSlope20": 20, "closeVolumeCorr20": 20,
}

// ComputeMetrics computes all core technical metrics plus Alpha101 & Alpha158.
func ComputeMetrics(bars []Bar) Metrics {
	return computeMetrics(bars, true)
}

// ComputeCoreMetrics computes only the core metrics required by ScoreMetrics
// (skipping 159 Alpha101/Alpha158 factors), giving a major speedup for
// walk-forward backtesting and stock picking.
func ComputeCoreMetrics(bars []Bar) Metrics {
	return computeMetrics(bars, false)
}

func isFinitePositive(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func amihudIlliquidity(close, turnover []float64, window int) float64 {
	if len(close) < 2 {
		return 0
	}
	start := len(close) - window
	if start < 1 {
		start = 1
	}
	sum, count := 0.0, 0
	for i := start; i < len(close); i++ {
		if turnover[i] > 0 && close[i-1] > 0 {
			sum += math.Abs(close[i]/close[i-1]-1) / turnover[i]
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count) * 1e6
}

func overnightReturn(bars []Bar, window int) float64 {
	start := len(bars) - window
	if start < 1 {
		start = 1
	}
	sum, count := 0.0, 0
	for i := start; i < len(bars); i++ {
		if bars[i-1].Close > 0 {
			sum += bars[i].Open/bars[i-1].Close - 1
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

func intradayReturn(bars []Bar, window int) float64 {
	start := len(bars) - window
	if start < 0 {
		start = 0
	}
	sum, count := 0.0, 0
	for i := start; i < len(bars); i++ {
		if bars[i].Open > 0 {
			sum += bars[i].Close/bars[i].Open - 1
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

func momentumExcludingRecent(close []float64, lookback, skip int) float64 {
	if len(close) <= lookback {
		return 0
	}
	from := close[len(close)-1-lookback]
	to := close[len(close)-1-skip]
	if from <= 0 {
		return 0
	}
	return (to/from - 1) * 100
}

func normBarDate(raw string) string {
	d := strings.TrimSpace(raw)
	if len(d) >= 10 {
		d = d[:10]
	}
	return d
}

// ComputeIdioMetrics estimates idiosyncratic volatility and residual momentum against an index.
// Stock and index bars are strictly aligned on common trading dates via hash intersection
// (never by raw slice index) so suspensions or mismatched history lengths cannot corrupt beta.
func ComputeIdioMetrics(stockBars, indexBars []Bar) map[string]float64 {
	out := map[string]float64{"ivol60": 0, "resMom60": 0}
	if len(stockBars) < 21 || len(indexBars) < 21 {
		return out
	}

	idxCloseByDate := make(map[string]float64, len(indexBars))
	for _, b := range indexBars {
		d := normBarDate(b.Date)
		if d == "" || !isFinitePositive(b.Close) {
			continue
		}
		idxCloseByDate[d] = b.Close
	}
	if len(idxCloseByDate) < 21 {
		return out
	}

	type alignedClose struct {
		date   string
		sClose float64
		iClose float64
	}
	seenStock := make(map[string]int, len(stockBars))
	common := make([]alignedClose, 0, minInt(len(stockBars), len(idxCloseByDate)))
	inOrder := true
	prevDate := ""
	for _, b := range stockBars {
		d := normBarDate(b.Date)
		if d == "" || !isFinitePositive(b.Close) {
			continue
		}
		iClose, ok := idxCloseByDate[d]
		if !ok {
			continue
		}
		if pos, exists := seenStock[d]; exists {
			common[pos].sClose = b.Close
			common[pos].iClose = iClose
			continue
		}
		seenStock[d] = len(common)
		if prevDate != "" && d < prevDate {
			inOrder = false
		}
		prevDate = d
		common = append(common, alignedClose{date: d, sClose: b.Close, iClose: iClose})
	}
	if len(common) < 21 {
		return out
	}
	if !inOrder {
		sort.Slice(common, func(i, j int) bool { return common[i].date < common[j].date })
	}

	sr := make([]float64, 0, len(common)-1)
	ir := make([]float64, 0, len(common)-1)
	for i := 1; i < len(common); i++ {
		if common[i-1].sClose > 0 && common[i-1].iClose > 0 {
			sr = append(sr, common[i].sClose/common[i-1].sClose-1)
			ir = append(ir, common[i].iClose/common[i-1].iClose-1)
		}
	}
	if len(sr) < 20 {
		return out
	}
	start := len(sr) - 60
	if start < 0 {
		start = 0
	}
	betaNum, betaDen := 0.0, 0.0
	sm, im := meanSlice(sr), meanSlice(ir)
	for i := range sr {
		dx := ir[i] - im
		betaNum += dx * (sr[i] - sm)
		betaDen += dx * dx
	}
	beta := 0.0
	if betaDen > 0 {
		beta = betaNum / betaDen
	}
	resid := make([]float64, 0, len(sr)-start)
	for i := start; i < len(sr); i++ {
		resid = append(resid, sr[i]-beta*ir[i])
	}
	out["ivol60"] = annualizedVol(resid)
	if len(resid) >= 20 {
		out["resMom60"] = meanSlice(resid) * math.Min(float64(len(resid)), 60)
	}
	return out
}

// AttachIdioMetrics computes index-relative metrics and stores finite values on m.
// The returned map is the same map attached to m when m.Values is available.
func AttachIdioMetrics(m *Metrics, stockBars, indexBars []Bar) map[string]float64 {
	values := ComputeIdioMetrics(stockBars, indexBars)
	if m == nil || m.Values == nil {
		return values
	}
	for _, key := range []string{"ivol60", "resMom60"} {
		if value, ok := values[key]; ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
			m.Values[key] = value
		}
	}
	return m.Values
}

func computeMetrics(bars []Bar, includeAlphas bool) Metrics {
	cleanBars := make([]Bar, 0, len(bars))
	for _, b := range bars {
		if !isFinitePositive(b.Close) {
			continue
		}
		o := b.Close
		if isFinitePositive(b.Open) {
			o = b.Open
		}
		h := math.Max(o, b.Close)
		l := math.Min(o, b.Close)
		if isFinitePositive(b.High) {
			h = math.Max(h, b.High)
		}
		if isFinitePositive(b.Low) {
			l = math.Min(l, b.Low)
		}
		vol := 0.0
		if isFinitePositive(b.Volume) {
			vol = b.Volume
		}
		rawTurnover := 0.0
		if isFinitePositive(b.Turnover) {
			rawTurnover = b.Turnover
		}
		cleanBars = append(cleanBars, Bar{
			Date:     b.Date,
			Open:     o,
			High:     h,
			Low:      l,
			Close:    b.Close,
			Volume:   vol,
			Turnover: rawTurnover,
		})
	}
	n := len(cleanBars)
	if n < 20 {
		return Metrics{OK: false, Reason: fmt.Sprintf("K线数据不足（%d<20），无法计算因子", n), HistoryCount: n}
	}
	close := make([]float64, n)
	high := make([]float64, n)
	low := make([]float64, n)
	open := make([]float64, n)
	volume := make([]float64, n)
	typical := make([]float64, n)
	dollar := make([]float64, n)
	for i, b := range cleanBars {
		close[i] = b.Close
		high[i] = b.High
		low[i] = b.Low
		open[i] = b.Open
		volume[i] = b.Volume
		typical[i] = (b.High + b.Low + b.Close) / 3
		if isFinitePositive(b.Turnover) {
			dollar[i] = b.Turnover
		} else {
			dollar[i] = b.Close * b.Volume
		}
	}

	latestClose := finite(close[n-1], 0)
	prevClose := latestClose
	if n > 1 {
		prevClose = finite(close[n-2], latestClose)
	}
	ma := func(length int) float64 {
		if n < length {
			return 0
		}
		return finite(rollingMean(close, length), 0)
	}
	ma5, ma10, ma20, ma30 := ma(5), ma(10), ma(20), ma(30)
	ma60, ma120 := ma(60), ma(120)
	ema12 := finite(ewmaLast(close, 12), 0)
	ema26 := finite(ewmaLast(close, 26), 0)

	bollMid := ma20
	bollStd := finite(rollingStd(close, 20), 0)
	bollUpper := bollMid + 2*bollStd
	bollLower := bollMid - 2*bollStd
	bollBW := ratio(bollUpper-bollLower, bollMid) * 100
	bollB := 50.0
	if bollUpper != bollLower {
		bollB = ratio(latestClose-bollLower, bollUpper-bollLower) * 100
	}

	high20 := finite(rollingMax(high, 20), 0)
	low20 := finite(rollingMin(low, 20), 0)
	high60, low60 := high20, low20
	if n >= 60 {
		high60 = finite(rollingMax(high, 60), 0)
		low60 = finite(rollingMin(low, 60), 0)
	}
	pp20 := 50.0
	if high20 != low20 {
		pp20 = ratio(latestClose-low20, high20-low20) * 100
	}
	pp60 := 50.0
	if high60 != low60 {
		pp60 = ratio(latestClose-low60, high60-low60) * 100
	}
	// Breakout distance compares today's close against PRIOR N-day high (excluding today)
	// so genuine breakouts with small upper shadows are not misclassified as non-breakouts.
	prevHigh20 := high20
	if n > 1 {
		prevHigh20 = finite(rollingMax(high[:n-1], 20), high20)
	}
	prevHigh60 := prevHigh20
	if n > 60 {
		prevHigh60 = finite(rollingMax(high[:n-1], 60), high60)
	} else if n > 1 {
		prevHigh60 = finite(rollingMax(high[:n-1], n-1), high60)
	}
	dh20 := ratio(latestClose-prevHigh20, prevHigh20) * 100
	dh60 := ratio(latestClose-prevHigh60, prevHigh60) * 100
	dl20 := ratio(latestClose-low20, low20) * 100

	avgVol5 := finite(rollingMean(volume, 5), 0)
	avgVol20 := finite(rollingMean(volume, 20), 0)
	avgVol60 := avgVol20
	if n >= 60 {
		avgVol60 = finite(rollingMean(volume, 60), 0)
	}
	latestVol := finite(volume[n-1], 0)
	vr5 := ratio(latestVol, avgVol5)
	vr20 := ratio(latestVol, avgVol20)
	vr60 := ratio(latestVol, avgVol60)
	volTrend20 := ratio(avgVol5-avgVol20, avgVol20) * 100

	avgDollar20 := finite(rollingMean(dollar, 20), 0)
	cvCorr := finite(corrTail(close, volume, 20), 0)

	volSum20 := 0.0
	tvSum20 := 0.0
	for i := n - 20; i < n; i++ {
		volSum20 += volume[i]
		tvSum20 += barVWAP(cleanBars[i]) * volume[i]
	}
	vwap20 := latestClose
	if volSum20 > 0 {
		vwap20 = ratio(tvSum20, volSum20)
	}
	vwapDist := 0.0
	if vwap20 != 0 {
		vwapDist = ratio(latestClose-vwap20, vwap20) * 100
	}

	latestOpen := finite(open[n-1], 0)
	kMid := ratio(latestClose-latestOpen, latestOpen) * 100
	upperShadow := math.Max(0, ratio(finite(high[n-1], 0)-math.Max(latestOpen, latestClose), latestClose)*100)
	lowerShadow := math.Max(0, ratio(math.Min(latestOpen, latestClose)-finite(low[n-1], 0), latestClose)*100)

	atr14 := atrWilder(high, low, close, 14)
	atrPct := ratio(atr14, latestClose) * 100
	vol20 := volatility(close, 20)
	ret20 := periodReturn(close, 20)
	// Scale 20-day return against sqrt(20)*dailyVol so ratio is dimensionless Sharpe-like.
	retVolRatio := ratio(ret20, vol20*math.Sqrt(20))

	// True 5-day slope of MA20: (MA20[t] - MA20[t-5]) / MA20[t-5] * 100.
	maSlope := 0.0
	if n >= 25 {
		ma20Prev5 := finite(rollingMeanAt(close, n-5, 20), 0)
		if ma20Prev5 != 0 {
			maSlope = ratio(ma20-ma20Prev5, ma20Prev5) * 100
		}
	}

	vals := map[string]float64{
		"latestClose":             roundN(latestClose, 4),
		"dayChangePercent":        roundN(ratio(latestClose-prevClose, prevClose)*100, 2),
		"ma5":                     roundN(ma5, 4),
		"ma10":                    roundN(ma10, 4),
		"ma20":                    roundN(ma20, 4),
		"ma30":                    roundN(ma30, 4),
		"ma60":                    roundN(ma60, 4),
		"ma120":                   roundN(ma120, 4),
		"ema12":                   roundN(ema12, 4),
		"ema26":                   roundN(ema26, 4),
		"return5":                 roundN(periodReturn(close, 5), 2),
		"return20":                roundN(ret20, 2),
		"return60":                roundN(periodReturn(close, 60), 2),
		"returnVolatilityRatio20": roundN(retVolRatio, 2),
		"maSlope20":               roundN(maSlope, 2),
		"maSpread20_60":           roundN(ratio(ma20-ma60, ma60)*100, 2),
		"adx14":                   roundN(adx(high, low, close, 14), 2),
		"macdHist":                roundN(macdHist(close), 4),
		"kMid":                    roundN(kMid, 2),
		"upperShadow":             roundN(upperShadow, 2),
		"lowerShadow":             roundN(lowerShadow, 2),
		"pricePosition20":         roundN(pp20, 2),
		"pricePosition60":         roundN(pp60, 2),
		"bollMid20":               roundN(bollMid, 4),
		"bollUpper20":             roundN(bollUpper, 4),
		"bollLower20":             roundN(bollLower, 4),
		"bollBandwidth20":         roundN(bollBW, 2),
		"bollPercentB20":          roundN(bollB, 2),
		"vwap20":                  roundN(vwap20, 4),
		"vwapDistance20":          roundN(vwapDist, 2),
		"rsi6":                    roundN(rsiWilder(close, 6), 2),
		"rsi14":                   roundN(rsiWilder(close, 14), 2),
		"rsi28":                   roundN(rsiWilder(close, 28), 2),
		"roc12":                   roundN(periodReturn(close, 12), 2),
		"stochK14":                roundN(stochK(high, low, close, 14), 2),
		"williamsR14":             roundN(williamsR(high, low, close, 14), 2),
		"cci20":                   roundN(cci(high, low, close, 20), 2),
		"distanceHigh20":          roundN(dh20, 2),
		"distanceHigh60":          roundN(dh60, 2),
		"distanceLow20":           roundN(dl20, 2),
		"supportDistance":         roundN(math.Abs(dl20), 2),
		"avgVolume5":              roundN(avgVol5, 2),
		"avgVolume20":             roundN(avgVol20, 2),
		"avgVolume60":             roundN(avgVol60, 2),
		"volumeRatio5":            roundN(vr5, 2),
		"volumeRatio20":           roundN(vr20, 2),
		"volumeRatio60":           roundN(vr60, 2),
		"volumeTrend20":           roundN(volTrend20, 2),
		"avgDollarVolume20":       roundN(avgDollar20, 2),
		"amihudIlliq20":           roundN(amihudIlliquidity(close, dollar, 20), 8),
		"obvSlope20":              roundN(obvSlopeNormalized(close, volume, 20), 2),
		"mfi14":                   roundN(mfi(cleanBars, 14), 2),
		"cmf20":                   roundN(cmf(high, low, close, volume, 20), 4),
		"closeVolumeCorr20":       roundN(cvCorr, 4),
		"volatility5":             roundN(volatility(close, 5), 2),
		"volatility20":            roundN(vol20, 2),
		"volatility60":            roundN(volatility(close, 60), 2),
		"atr14":                   roundN(atr14, 4),
		"atr14Percent":            roundN(atrPct, 2),
		"downsideVol20":           roundN(downsideVol(close, 20), 2),
		"maxDrawdown20":           roundN(maxDrawdown(close, 20), 2),
		"maxDrawdown60":           roundN(maxDrawdown(close, 60), 2),
		"overnightRet20":          roundN(overnightReturn(cleanBars, 20)*100, 6),
		"intradayRet20":           roundN(intradayReturn(cleanBars, 20)*100, 6),
		"near52WHigh":             roundN(ratio(latestClose, finite(rollingMax(high, minInt(n, 252)), latestClose)), 6),
		"mom120_20":               roundN(momentumExcludingRecent(close, 140, 20), 6),
	}

	var a101, a158 map[string]float64
	if includeAlphas {
		a101, a158 = computeAlphas(cleanBars)
	}
	return Metrics{
		OK:           true,
		HistoryCount: n,
		TradeDate:    cleanBars[n-1].Date,
		Values:       vals,
		Alpha101:     a101,
		Alpha158:     a158,
		Alpha101N:    len(a101),
		Alpha158N:    len(a158),
	}
}

// atrWilder uses Wilder's RMA smoothing seeded by the first `length` true ranges.
func atrWilder(high, low, close []float64, length int) float64 {
	n := len(close)
	if n < 2 || length <= 0 {
		return 0
	}
	tr := make([]float64, n)
	tr[0] = high[0] - low[0]
	for i := 1; i < n; i++ {
		hl := high[i] - low[i]
		hc := math.Abs(high[i] - close[i-1])
		lc := math.Abs(low[i] - close[i-1])
		tr[i] = math.Max(hl, math.Max(hc, lc))
	}
	if n < length {
		return finite(rollingMean(tr, n), 0)
	}
	sum := 0.0
	for i := 0; i < length; i++ {
		sum += tr[i]
	}
	val := sum / float64(length)
	for i := length; i < n; i++ {
		val = (val*float64(length-1) + tr[i]) / float64(length)
	}
	return finite(val, 0)
}

func adx(high, low, close []float64, length int) float64 {
	n := len(close)
	if n < length*2 {
		return 0
	}
	plusDM := make([]float64, n)
	minusDM := make([]float64, n)
	tr := make([]float64, n)
	for i := 1; i < n; i++ {
		up := high[i] - high[i-1]
		down := low[i-1] - low[i]
		if up > down && up > 0 {
			plusDM[i] = up
		}
		if down > up && down > 0 {
			minusDM[i] = down
		}
		hl := high[i] - low[i]
		hc := math.Abs(high[i] - close[i-1])
		lc := math.Abs(low[i] - close[i-1])
		tr[i] = math.Max(hl, math.Max(hc, lc))
	}
	smooth := func(xs []float64) []float64 {
		out := make([]float64, n)
		sum := 0.0
		for i := 1; i <= length && i < n; i++ {
			sum += xs[i]
		}
		if length < n {
			out[length] = sum
		}
		for i := length + 1; i < n; i++ {
			out[i] = out[i-1] - out[i-1]/float64(length) + xs[i]
		}
		return out
	}
	trS := smooth(tr)
	pS := smooth(plusDM)
	mS := smooth(minusDM)
	dx := make([]float64, n)
	for i := length; i < n; i++ {
		if trS[i] == 0 {
			continue
		}
		pDI := 100 * pS[i] / trS[i]
		mDI := 100 * mS[i] / trS[i]
		den := pDI + mDI
		if den == 0 {
			continue
		}
		dx[i] = 100 * math.Abs(pDI-mDI) / den
	}
	// Wilder smooth DX starting from index 2*length-1
	start := 2*length - 1
	if start >= n {
		return finite(rollingMean(dx, length), 0)
	}
	sum := 0.0
	for i := length; i <= start; i++ {
		sum += dx[i]
	}
	val := sum / float64(length)
	for i := start + 1; i < n; i++ {
		val = (val*float64(length-1) + dx[i]) / float64(length)
	}
	return finite(val, 0)
}

func macdHist(close []float64) float64 {
	ema12 := ewmaSeries(close, 12)
	ema26 := ewmaSeries(close, 26)
	dif := make([]float64, len(close))
	for i := range close {
		dif[i] = ema12[i] - ema26[i]
	}
	dea := ewmaSeries(dif, 9)
	return finite(last(dif)-last(dea), 0)
}

func ewmaSeries(xs []float64, span int) []float64 {
	out := make([]float64, len(xs))
	if len(xs) == 0 || span <= 0 {
		return out
	}
	alpha := 2.0 / (float64(span) + 1)
	out[0] = xs[0]
	for i := 1; i < len(xs); i++ {
		out[i] = alpha*xs[i] + (1-alpha)*out[i-1]
	}
	return out
}

func stochK(high, low, close []float64, length int) float64 {
	lo := rollingMin(low, length)
	hi := rollingMax(high, length)
	if hi == lo {
		return 50
	}
	return finite(ratio(last(close)-lo, hi-lo)*100, 50)
}

func williamsR(high, low, close []float64, length int) float64 {
	lo := rollingMin(low, length)
	hi := rollingMax(high, length)
	if hi == lo {
		return -50
	}
	return finite(ratio(hi-last(close), hi-lo)*-100, -50)
}

func cci(high, low, close []float64, length int) float64 {
	n := len(close)
	if n < length {
		return 0
	}
	tp := make([]float64, n)
	for i := 0; i < n; i++ {
		tp[i] = (high[i] + low[i] + close[i]) / 3
	}
	sma := rollingMean(tp, length)
	win := tp[n-length:]
	mad := 0.0
	for _, v := range win {
		mad += math.Abs(v - sma)
	}
	mad /= float64(length)
	return finite(ratio(tp[n-1]-sma, 0.015*mad), 0)
}

// obvSlopeNormalized computes net signed volume over the last `length` bars
// divided by total volume in the same window (% in [-100, +100]).
// It is completely independent of the history start offset and immune to zero-crossing explosions.
func obvSlopeNormalized(close, volume []float64, length int) float64 {
	n := len(close)
	if n <= length || length <= 0 {
		return 0
	}
	var netVol, totVol float64
	for i := n - length; i < n; i++ {
		v := volume[i]
		if v < 0 {
			v = 0
		}
		netVol += sign(close[i]-close[i-1]) * v
		totVol += v
	}
	if totVol <= 0 {
		return 0
	}
	return ratio(netVol, totVol) * 100
}

func mfi(bars []Bar, length int) float64 {
	n := len(bars)
	if n < length+1 {
		return 50
	}
	useTurnover := true
	for i := n - length; i < n; i++ {
		if !isFinitePositive(bars[i].Turnover) {
			useTurnover = false
			break
		}
	}
	var pos, neg float64
	for i := n - length; i < n; i++ {
		tp := (bars[i].High + bars[i].Low + bars[i].Close) / 3
		prev := (bars[i-1].High + bars[i-1].Low + bars[i-1].Close) / 3
		mf := tp * bars[i].Volume
		if useTurnover {
			mf = bars[i].Turnover
		}
		if tp > prev {
			pos += mf
		} else if tp < prev {
			neg += mf
		}
	}
	if pos == 0 && neg == 0 {
		return 50
	}
	if neg == 0 {
		return 100
	}
	return 100 - 100/(1+pos/neg)
}

func cmf(high, low, close, volume []float64, length int) float64 {
	n := len(close)
	if n < length {
		return 0
	}
	var mfvSum, volSum float64
	for i := n - length; i < n; i++ {
		hl := high[i] - low[i]
		if hl > 0 {
			mfm := ((close[i] - low[i]) - (high[i] - close[i])) / hl
			mfvSum += mfm * volume[i]
		}
		volSum += volume[i]
	}
	return finite(ratio(mfvSum, volSum), 0)
}
