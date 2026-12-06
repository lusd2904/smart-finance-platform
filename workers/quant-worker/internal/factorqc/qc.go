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

type coreSpecMeta struct {
	Key    string
	Label  string
	Family string
}

var coreFamilySpecs = []coreSpecMeta{
	{"score_total", "综合因子评分 Score.Total", "composite"},
	{"fam_trend", "趋势因子族", "family"},
	{"fam_priceAction", "价型因子族", "family"},
	{"fam_momentum", "动量因子族", "family"},
	{"fam_breakout", "突破因子族", "family"},
	{"fam_volumeFlow", "量能资金因子族", "family"},
	{"fam_reversion", "回归因子族", "family"},
	{"fam_volatility", "波动因子族", "family"},
	{"fam_liquidity", "流动性因子族", "family"},
}

func resolveQCWeights(market string, custom map[string]float64) map[string]float64 {
	if len(custom) > 0 {
		if norm := quantfactor.NormalizeWeights(custom); len(norm) > 0 {
			return norm
		}
	}
	if w := quantfactor.MarketWeights(market); len(w) > 0 {
		return w
	}
	return quantfactor.MergeWeights("balanced", nil)
}

// computeCorePanels evaluates Score.Total and all 8 factor-family sub-scores in one causal pass
// over rolling bars (bar[0..i] only, zero look-ahead) for each symbol in the panel.
func computeCorePanels(p Panel, market string, customWeights map[string]float64) map[string][][]float64 {
	rows := len(p.Close)
	cols := len(p.Symbols)
	panels := make(map[string][][]float64, len(coreFamilySpecs))
	for _, spec := range coreFamilySpecs {
		m := make([][]float64, rows)
		for i := range m {
			m[i] = nans(cols)
		}
		panels[spec.Key] = m
	}
	if rows < 20 || cols == 0 {
		return panels
	}
	weights := resolveQCWeights(market, customWeights)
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
				r := rowIdx[k]
				panels["score_total"][r][j] = res.Score.Total
				panels["fam_trend"][r][j] = res.Score.Trend
				panels["fam_priceAction"][r][j] = res.Score.PriceAction
				panels["fam_momentum"][r][j] = res.Score.Momentum
				panels["fam_breakout"][r][j] = res.Score.Breakout
				panels["fam_volumeFlow"][r][j] = res.Score.VolumeFlow
				panels["fam_reversion"][r][j] = res.Score.Reversion
				panels["fam_volatility"][r][j] = res.Score.Volatility
				panels["fam_liquidity"][r][j] = res.Score.Liquidity
			}
		}
	}
	return panels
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

func volumeRatioPanel(volume [][]float64, window int) [][]float64 {
	ma := rollingMeanCol(volume, window)
	out := make([][]float64, len(volume))
	for i := range volume {
		cols := len(volume[i])
		out[i] = nans(cols)
		for j := 0; j < cols; j++ {
			if !math.IsNaN(volume[i][j]) && !math.IsNaN(ma[i][j]) && ma[i][j] != 0 {
				out[i][j] = volume[i][j] / ma[i][j]
			}
		}
	}
	return out
}

func singleFactorSpecs() []Spec {
	return []Spec{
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
			return volumeRatioPanel(p.Volume, 20)
		}},
		{"cs_mom20", "Alpha101 截面动量 rank", "alpha101Cs", func(p Panel) [][]float64 {
			return rankAxis1(pctChange(p.Close, 20))
		}},
		{"cs_vol_ratio", "Alpha101 截面量比 rank", "alpha101Cs", func(p Panel) [][]float64 {
			return rankAxis1(volumeRatioPanel(p.Volume, 20))
		}},
	}
}

func DefaultSpecs() []Spec {
	return SpecsForMarket("US")
}

func SpecsForMarket(market string) []Spec {
	specs := []Spec{
		{"score_total", "综合因子评分 Score.Total", "composite", func(p Panel) [][]float64 {
			return computeCorePanels(p, market, nil)["score_total"]
		}},
	}
	return append(specs, singleFactorSpecs()...)
}

func ComputeReport(p Panel, market string) Report {
	return ComputeReportWithWeights(p, market, nil)
}

// ComputeReportWithWeights evaluates Score.Total, all 8 core factor families,
// and standard technical/cross-sectional single factors using the given active weights.
func ComputeReportWithWeights(p Panel, market string, weights map[string]float64) Report {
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
	items := make([]Item, 0, (len(coreFamilySpecs)+len(singleFactorSpecs()))*len(Periods))
	corePanels := computeCorePanels(p, market, weights)
	for _, meta := range coreFamilySpecs {
		fac := corePanels[meta.Key]
		for _, row := range EvaluateFactor(fac, p.Close, Periods) {
			items = append(items, Item{
				FactorKey: meta.Key, FactorLabel: meta.Label, Family: meta.Family,
				HorizonRow: row,
			})
		}
	}
	for _, spec := range singleFactorSpecs() {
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
