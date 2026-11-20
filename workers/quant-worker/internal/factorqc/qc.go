// Package factorqc ports Alphalens-style IC / IR / quantile checks.
package factorqc

import (
	"math"
	"sort"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	qfind "github.com/lusd2904/smart-finance-platform/services/quantfactor/indicators"
)

const (
	EngineVersion   = "alphalens-style-v2"
	MinCrossSection = 8
	MinICDates      = 20
	Quantiles       = 5
)

var Periods = []int{1, 5, 10}

// OHLCVBar is one full daily bar used for panel construction and composite Score.Total QC.
type OHLCVBar struct {
	Date     string
	Open     float64
	High     float64
	Low      float64
	Close    float64
	Volume   float64
	Turnover float64
}

type Panel struct {
	Dates    []string
	Symbols  []string
	Open     [][]float64 // optional [date][symbol], NaN if missing
	High     [][]float64
	Low      [][]float64
	Close    [][]float64 // [date][symbol], NaN if missing
	Volume   [][]float64
	Turnover [][]float64
}

type HorizonRow struct {
	Horizon         int                `json:"horizon"`
	ICMean          *float64           `json:"icMean"`
	ICStd           *float64           `json:"icStd"`
	IR              *float64           `json:"ir"`
	TStat           *float64           `json:"tStat,omitempty"`
	PValue          *float64           `json:"pValue,omitempty"`
	Turnover        *float64           `json:"turnover,omitempty"`
	ICPositiveRatio *float64           `json:"icPositiveRatio"`
	SampleDates     int                `json:"sampleDates"`
	SymbolCount     int                `json:"symbolCount"`
	Quantiles       map[string]float64 `json:"quantiles"`
	Spread          *float64           `json:"spread"`
	OK              bool               `json:"ok"`
}

type Item struct {
	FactorKey   string `json:"factorKey"`
	FactorLabel string `json:"factorLabel"`
	Family      string `json:"family"`
	HorizonRow
}

type Report struct {
	OK          bool   `json:"ok"`
	Engine      string `json:"engine"`
	Market      string `json:"market"`
	AsOf        string `json:"asOf"`
	SymbolCount int    `json:"symbolCount"`
	ItemCount   int    `json:"itemCount"`
	OKCount     int    `json:"okCount"`
	Periods     []int  `json:"periods"`
	Message     string `json:"message"`
	Items       []Item `json:"items"`
	Saved       int    `json:"saved,omitempty"`
}

type Spec struct {
	Key    string
	Label  string
	Family string
	Func   func(p Panel) [][]float64
}

func finitePtr(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	x := v
	return &x
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func KlinesToPanel(symbolKlines map[string][]struct {
	Date   string
	Close  float64
	Volume float64
}) Panel {
	conv := make(map[string][]OHLCVBar, len(symbolKlines))
	for sym, rows := range symbolKlines {
		out := make([]OHLCVBar, len(rows))
		for i, r := range rows {
			out[i] = OHLCVBar{
				Date: r.Date, Open: r.Close, High: r.Close, Low: r.Close,
				Close: r.Close, Volume: r.Volume,
			}
		}
		conv[sym] = out
	}
	return KlinesOHLCVToPanel(conv)
}

// KlinesOHLCVToPanel aligns full OHLCV bars onto a sorted (date x symbol) panel.
func KlinesOHLCVToPanel(symbolKlines map[string][]OHLCVBar) Panel {
	dateSet := map[string]struct{}{}
	symbols := make([]string, 0, len(symbolKlines))
	for sym, rows := range symbolKlines {
		if len(rows) == 0 {
			continue
		}
		symbols = append(symbols, sym)
		for _, r := range rows {
			if r.Date != "" {
				dateSet[r.Date] = struct{}{}
			}
		}
	}
	sort.Strings(symbols)
	dates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)

	nD, nS := len(dates), len(symbols)
	openM := make([][]float64, nD)
	highM := make([][]float64, nD)
	lowM := make([][]float64, nD)
	closeM := make([][]float64, nD)
	volM := make([][]float64, nD)
	turnM := make([][]float64, nD)
	idx := map[string]int{}
	for i, d := range dates {
		idx[d] = i
		openM[i] = nans(nS)
		highM[i] = nans(nS)
		lowM[i] = nans(nS)
		closeM[i] = nans(nS)
		volM[i] = nans(nS)
		turnM[i] = nans(nS)
	}
	symIdx := map[string]int{}
	for i, s := range symbols {
		symIdx[s] = i
	}
	for sym, rows := range symbolKlines {
		j, ok := symIdx[sym]
		if !ok {
			continue
		}
		seen := map[string]struct{}{}
		for _, r := range rows {
			i, ok := idx[r.Date]
			if !ok {
				continue
			}
			if _, dup := seen[r.Date]; dup {
				continue
			}
			seen[r.Date] = struct{}{}
			o, h, l, c := r.Open, r.High, r.Low, r.Close
			if o <= 0 {
				o = c
			}
			if h <= 0 {
				h = math.Max(o, c)
			}
			if l <= 0 {
				l = math.Min(o, c)
			}
			openM[i][j] = o
			highM[i][j] = h
			lowM[i][j] = l
			closeM[i][j] = c
			volM[i][j] = r.Volume
			turnM[i][j] = r.Turnover
		}
	}
	return Panel{
		Dates: dates, Symbols: symbols,
		Open: openM, High: highM, Low: lowM, Close: closeM, Volume: volM, Turnover: turnM,
	}
}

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

func rollingMeanCol(panel [][]float64, window int) [][]float64 {
	out := make([][]float64, len(panel))
	cols := 0
	if len(panel) > 0 {
		cols = len(panel[0])
	}
	for i := range panel {
		out[i] = nans(cols)
		start := i + 1 - window
		if start < 0 {
			start = 0
		}
		for j := 0; j < cols; j++ {
			sum, n := 0.0, 0
			ok := true
			for k := start; k <= i; k++ {
				if math.IsNaN(panel[k][j]) {
					ok = false
					break
				}
				sum += panel[k][j]
				n++
			}
			if ok && n == window {
				out[i][j] = sum / float64(n)
			}
		}
	}
	return out
}

// rsiPanel computes standard Wilder-smoothed RSI (seeded by initial SMA, flat series -> 50)
// using the shared quantfactor/indicators implementation so QC matches production scoring.
func rsiPanel(close [][]float64, length int) [][]float64 {
	rows := len(close)
	cols := 0
	if rows > 0 {
		cols = len(close[0])
	}
	out := make([][]float64, rows)
	for i := range out {
		out[i] = nans(cols)
	}
	if rows == 0 || cols == 0 || length <= 0 {
		return out
	}
	for j := 0; j < cols; j++ {
		seq := make([]float64, 0, rows)
		pos := make([]int, 0, rows)
		for i := 0; i < rows; i++ {
			if j < len(close[i]) && !math.IsNaN(close[i][j]) && !math.IsInf(close[i][j], 0) {
				seq = append(seq, close[i][j])
				pos = append(pos, i)
			}
		}
		rsiSeries := qfind.RSI(seq, length)
		for k, ptr := range rsiSeries {
			if ptr != nil {
				out[pos[k]][j] = *ptr
			}
		}
	}
	return out
}

// scoreTotalPanel evaluates quantfactor Score.Total over rolling point-in-time bars
// (strictly causal: bar[0..i] only, no look-ahead) for each symbol in the panel.
func scoreTotalPanel(p Panel, market string) [][]float64 {
	rows := len(p.Close)
	cols := len(p.Symbols)
	out := make([][]float64, rows)
	for i := range out {
		out[i] = nans(cols)
	}
	if rows < 20 || cols == 0 {
		return out
	}
	weights := quantfactor.MarketWeights(market)
	if weights == nil {
		weights = quantfactor.MergeWeights("balanced", nil)
	}
	const maxWin = 130
	for j := 0; j < cols; j++ {
		bars := make([]quantfactor.Bar, 0, rows)
		rowIdx := make([]int, 0, rows)
		for i := 0; i < rows; i++ {
			c := p.Close[i][j]
			if math.IsNaN(c) || c <= 0 {
				continue
			}
			o, h, l := c, c, c
			if i < len(p.Open) && j < len(p.Open[i]) && !math.IsNaN(p.Open[i][j]) && p.Open[i][j] > 0 {
				o = p.Open[i][j]
			}
			if i < len(p.High) && j < len(p.High[i]) && !math.IsNaN(p.High[i][j]) && p.High[i][j] > 0 {
				h = p.High[i][j]
			}
			if i < len(p.Low) && j < len(p.Low[i]) && !math.IsNaN(p.Low[i][j]) && p.Low[i][j] > 0 {
				l = p.Low[i][j]
			}
			v := 0.0
			if i < len(p.Volume) && j < len(p.Volume[i]) && !math.IsNaN(p.Volume[i][j]) && p.Volume[i][j] > 0 {
				v = p.Volume[i][j]
			}
			turn := 0.0
			if i < len(p.Turnover) && j < len(p.Turnover[i]) && !math.IsNaN(p.Turnover[i][j]) && p.Turnover[i][j] > 0 {
				turn = p.Turnover[i][j]
			}
			d := ""
			if i < len(p.Dates) {
				d = p.Dates[i]
			}
			bars = append(bars, quantfactor.Bar{
				Date: d, Open: o, High: h, Low: l, Close: c, Volume: v, Turnover: turn,
			})
			rowIdx = append(rowIdx, i)
		}
		for k := 19; k < len(bars); k++ {
			start := k + 1 - maxWin
			if start < 0 {
				start = 0
			}
			res := quantfactor.ComputeCoreFromKlines(bars[start:k+1], "balanced", weights, market)
			if res.OK {
				out[rowIdx[k]][j] = res.Score.Total
			}
		}
	}
	return out
}

func rankAxis1(panel [][]float64) [][]float64 {
	out := make([][]float64, len(panel))
	for i, row := range panel {
		out[i] = nans(len(row))
		vals := []float64{}
		idx := []int{}
		for j, v := range row {
			if math.IsNaN(v) {
				continue
			}
			vals = append(vals, v)
			idx = append(idx, j)
		}
		if len(vals) < 2 {
			continue
		}
		r := ranks(vals)
		n := float64(len(vals))
		for k, j := range idx {
			out[i][j] = r[k] / n
		}
	}
	return out
}

func DefaultSpecs() []Spec {
	return SpecsForMarket("US")
}

func SpecsForMarket(market string) []Spec {
	return []Spec{
		{"score_total", "综合因子评分 Score.Total", "composite", func(p Panel) [][]float64 {
			return scoreTotalPanel(p, market)
		}},
		{"mom20", "20日动量", "momentum", func(p Panel) [][]float64 { return pctChange(p.Close, 20) }},
		{"reversal5", "5日反转", "reversion", func(p Panel) [][]float64 {
			m := pctChange(p.Close, 5)
			for i := range m {
				for j := range m[i] {
					if !math.IsNaN(m[i][j]) {
						m[i][j] = -m[i][j]
					}
				}
			}
			return m
		}},
		{"rsi14", "RSI14", "momentum", func(p Panel) [][]float64 { return rsiPanel(p.Close, 14) }},
		{"ma_spread", "均线差 MA20/MA60", "trend", func(p Panel) [][]float64 {
			ma20 := rollingMeanCol(p.Close, 20)
			ma60 := rollingMeanCol(p.Close, 60)
			out := make([][]float64, len(p.Close))
			for i := range p.Close {
				out[i] = nans(len(p.Symbols))
				for j := range p.Symbols {
					if !math.IsNaN(ma20[i][j]) && !math.IsNaN(ma60[i][j]) && ma60[i][j] != 0 {
						out[i][j] = ma20[i][j]/ma60[i][j] - 1
					}
				}
			}
			return out
		}},
		{"vol_ratio20", "量比20", "volumeFlow", func(p Panel) [][]float64 {
			ma := rollingMeanCol(p.Volume, 20)
			out := make([][]float64, len(p.Volume))
			for i := range p.Volume {
				out[i] = nans(len(p.Symbols))
				for j := range p.Symbols {
					if !math.IsNaN(p.Volume[i][j]) && !math.IsNaN(ma[i][j]) && ma[i][j] != 0 {
						out[i][j] = p.Volume[i][j] / ma[i][j]
					}
				}
			}
			return out
		}},
		{"cs_mom20", "Alpha101 截面动量 rank", "alpha101Cs", func(p Panel) [][]float64 {
			return rankAxis1(pctChange(p.Close, 20))
		}},
		{"cs_vol_ratio", "Alpha101 截面量比 rank", "alpha101Cs", func(p Panel) [][]float64 {
			ma := rollingMeanCol(p.Volume, 20)
			ratio := make([][]float64, len(p.Volume))
			for i := range p.Volume {
				ratio[i] = nans(len(p.Symbols))
				for j := range p.Symbols {
					if !math.IsNaN(p.Volume[i][j]) && !math.IsNaN(ma[i][j]) && ma[i][j] != 0 {
						ratio[i][j] = p.Volume[i][j] / ma[i][j]
					}
				}
			}
			return rankAxis1(ratio)
		}},
	}
}

func ComputeReport(p Panel, market string) Report {
	if len(p.Symbols) < MinCrossSection {
		return Report{
			OK: false, Engine: EngineVersion, Market: market,
			Message:     "截面标的不足（需至少 8 只，当前 " + itoa(len(p.Symbols)) + "）",
			Items:       []Item{},
			SymbolCount: len(p.Symbols),
		}
	}
	asOf := ""
	if len(p.Dates) > 0 {
		asOf = p.Dates[len(p.Dates)-1]
	}
	items := []Item{}
	for _, spec := range SpecsForMarket(market) {
		fac := spec.Func(p)
		for _, row := range EvaluateFactor(fac, p.Close, Periods) {
			items = append(items, Item{
				FactorKey: spec.Key, FactorLabel: spec.Label, Family: spec.Family,
				HorizonRow: row,
			})
		}
	}
	okCount := 0
	for _, it := range items {
		if it.OK {
			okCount++
		}
	}
	msg := "质检完成"
	if okCount == 0 {
		msg = "样本日期不足，IC 结果仅供参考"
	}
	return Report{
		OK: okCount > 0, Engine: EngineVersion, Market: market, AsOf: asOf,
		SymbolCount: len(p.Symbols), ItemCount: len(items), OKCount: okCount,
		Periods: Periods, Message: msg, Items: items,
	}
}
