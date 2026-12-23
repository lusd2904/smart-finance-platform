package quantfactor

import (
	"fmt"
	"math"
	"strings"
)

// RegimeType represents a discrete market volatility & trend state.
type RegimeType string

const (
	RegimeLowVolTrend RegimeType = "low_vol_trend"
	RegimeHighVolChop RegimeType = "high_vol_chop"
	RegimeBear        RegimeType = "bear"
)

// RegimeInput supplies market index closes, breadth, and heat score for regime inference.
type RegimeInput struct {
	IndexCloses  []float64
	BreadthRatio float64  // Fraction of advancing stocks in [0, 1]
	HasBreadth   bool     // True when BreadthRatio comes from real snapshot data
	HeatScore    *float64 // Optional market heat score (0..100)
}

// RegimeState describes the detected market regime and recommended factor/exposure adjustments.
type RegimeState struct {
	Regime             RegimeType         `json:"regime"`
	Label              string             `json:"label"`
	Vol20              float64            `json:"vol20"`
	Vol5               float64            `json:"vol5,omitempty"`
	VolTermRatio       float64            `json:"volTermRatio,omitempty"`
	BreadthDivergence  bool               `json:"breadthDivergence,omitempty"`
	VolPercentile      float64            `json:"volPercentile"`
	AboveMA20          bool               `json:"aboveMa20"`
	AboveMA60          bool               `json:"aboveMa60"`
	MA20Slope          float64            `json:"ma20Slope"`
	Breadth            float64            `json:"breadth"`
	ExposureMultiplier float64            `json:"exposureMultiplier"`
	FactorMultipliers  map[string]float64 `json:"factorMultipliers"`
	Reason             string             `json:"reason"`
}

func annualizedVol(rets []float64) float64 {
	n := len(rets)
	if n < 2 {
		return 0
	}
	mu := meanSlice(rets)
	var sum float64
	for _, r := range rets {
		d := r - mu
		sum += d * d
	}
	return math.Sqrt(sum/float64(n-1)) * math.Sqrt(252.0)
}

func movingAvgTail(closes []float64, endExcl, window int) (float64, bool) {
	if endExcl > len(closes) {
		endExcl = len(closes)
	}
	if endExcl <= 0 || window <= 0 {
		return 0, false
	}
	start := endExcl - window
	if start < 0 {
		start = 0
	}
	sum := 0.0
	cnt := 0
	for i := start; i < endExcl; i++ {
		if closes[i] > 0 && !math.IsNaN(closes[i]) && !math.IsInf(closes[i], 0) {
			sum += closes[i]
			cnt++
		}
	}
	if cnt == 0 {
		return 0, false
	}
	return sum / float64(cnt), true
}

// DetectRegime infers whether the market is in a low-vol trend, high-vol chop, or bear regime.
func DetectRegime(in RegimeInput) RegimeState {
	clean := make([]float64, 0, len(in.IndexCloses))
	for _, p := range in.IndexCloses {
		if p > 0 && !math.IsNaN(p) && !math.IsInf(p, 0) {
			clean = append(clean, p)
		}
	}

	var rets []float64
	for i := 1; i < len(clean); i++ {
		rets = append(rets, clean[i]/clean[i-1]-1.0)
	}

	vol20 := 0.16
	volPct := 0.45
	if len(rets) >= 20 {
		vol20 = annualizedVol(rets[len(rets)-20:])
		if len(rets) >= 35 {
			start := len(rets) - 120
			if start < 0 {
				start = 0
			}
			histVols := make([]float64, 0, len(rets)-start)
			lessEq := 0
			for end := start + 20; end <= len(rets); end++ {
				v := annualizedVol(rets[end-20 : end])
				histVols = append(histVols, v)
				if v <= vol20+1e-9 {
					lessEq++
				}
			}
			if len(histVols) > 0 {
				volPct = float64(lessEq) / float64(len(histVols))
			}
		} else {
			volPct = math.Min(1.0, math.Max(0.0, (vol20-0.10)/0.25))
		}
	}

	aboveMA20, aboveMA60 := true, true
	ma20Slope := 0.0
	if len(clean) >= 20 {
		last := clean[len(clean)-1]
		ma20, ok20 := movingAvgTail(clean, len(clean), 20)
		ma20Prev, okPrev := movingAvgTail(clean, len(clean)-5, 20)
		ma60Win := 60
		if len(clean) < ma60Win {
			ma60Win = len(clean)
		}
		ma60, ok60 := movingAvgTail(clean, len(clean), ma60Win)
		if ok20 && ma20 > 0 {
			aboveMA20 = last >= ma20
			if okPrev && ma20Prev > 0 {
				ma20Slope = (ma20 - ma20Prev) / ma20Prev
			}
		}
		if ok60 && ma60 > 0 {
			aboveMA60 = last >= ma60
		}
	} else if in.HasBreadth {
		aboveMA20 = in.BreadthRatio >= 0.48
		aboveMA60 = in.BreadthRatio >= 0.40
	} else if in.HeatScore != nil {
		aboveMA20 = *in.HeatScore >= 45
		aboveMA60 = *in.HeatScore >= 38
	}

	breadth := 0.50
	if in.HasBreadth {
		breadth = math.Min(1.0, math.Max(0.0, in.BreadthRatio))
	}

	regime := RegimeLowVolTrend
	label := "低波趋势"
	mults := map[string]float64{
		"trend": 1.15, "momentum": 1.15, "breakout": 1.15, "reversion": 0.85,
	}
	regimeCap := 1.00

	isBear := (!aboveMA20 && !aboveMA60) ||
		(!aboveMA60 && ma20Slope < -0.003) ||
		(in.HasBreadth && breadth < 0.36 && !aboveMA20) ||
		(in.HeatScore != nil && *in.HeatScore < 35 && !aboveMA20)

	isHighVol := !isBear && ((volPct >= 0.72 && vol20 >= 0.16) || vol20 >= 0.25 || (in.HasBreadth && breadth < 0.45 && !aboveMA20))

	switch {
	case isBear:
		regime = RegimeBear
		label = "弱势熊市"
		regimeCap = 0.50
		mults = map[string]float64{
			"momentum": 0.65, "breakout": 0.65, "volatility": 1.35, "fundamental": 1.35, "reversion": 1.15,
		}
	case isHighVol:
		regime = RegimeHighVolChop
		label = "高波震荡"
		regimeCap = 0.85
		mults = map[string]float64{
			"reversion": 1.30, "volatility": 1.30, "momentum": 0.80, "breakout": 0.80, "liquidity": 1.15,
		}
	}

	st := RegimeState{
		Regime:            regime,
		Label:             label,
		Vol20:             roundN(vol20, 4),
		VolPercentile:     roundN(volPct, 4),
		AboveMA20:         aboveMA20,
		AboveMA60:         aboveMA60,
		MA20Slope:         roundN(ma20Slope, 4),
		Breadth:           roundN(breadth, 4),
		FactorMultipliers: mults,
	}

	if len(rets) >= 5 {
		st.Vol5 = roundN(annualizedVol(rets[len(rets)-5:]), 4)
	}
	if len(rets) >= 20 && st.Vol20 > 0 {
		st.VolTermRatio = roundN(st.Vol5/math.Max(st.Vol20, 0.05), 3)
	}
	volPulse := st.Regime != RegimeBear && st.VolTermRatio >= 1.60 && st.Vol5 >= 0.26
	if st.AboveMA20 && in.HasBreadth && in.BreadthRatio > 0 && in.BreadthRatio < 0.30 {
		st.BreadthDivergence = true
		for _, factor := range []string{"volatility", "liquidity"} {
			multiplier := st.FactorMultipliers[factor]
			if multiplier <= 0 {
				multiplier = 1.0
			}
			st.FactorMultipliers[factor] = roundN(multiplier*1.10, 2)
		}
	}

	// Single unified continuous exposure model blending trend, volatility targeting (sigma_target / sigma_realized),
	// market breadth, breadth top-divergence, and short-term volatility pulse, bounded by regimeCap.
	trendSignal := sigmoid(7.0*(0.55*boolScore(st.AboveMA20)+0.45*boolScore(st.AboveMA60)-0.5) + 22*st.MA20Slope)
	volScale := clamp(0.16/math.Max(st.Vol20, 0.08), 0.35, 1.20)
	breadthScale := 0.72 + 0.28*sigmoid(10*(st.Breadth-0.45))
	topDamp := 1.0
	if st.BreadthDivergence {
		topDamp = 1.0 - 0.22*sigmoid(16*(0.30-st.Breadth))
	}
	pulseDamp := 1.0
	if volPulse {
		pulseDamp = 1.0 - 0.18*sigmoid(8*(st.VolTermRatio-1.60))
	}
	continuous := 0.30 + 0.70*0.97*trendSignal*volScale*breadthScale*topDamp*pulseDamp
	st.ExposureMultiplier = roundN(clamp(math.Min(continuous, regimeCap), 0.30, 1.00), 2)

	// Build Reason strictly from the final computed ExposureMultiplier and active triggers.
	expPct := st.ExposureMultiplier * 100
	switch st.Regime {
	case RegimeBear:
		st.Reason = fmt.Sprintf("跌破均线压制(MA20=%v,MA60=%v,斜率%.2f%%)，收缩总仓位至%.0f%%并强化低波与基本面防守",
			aboveMA20, aboveMA60, ma20Slope*100, expPct)
	case RegimeHighVolChop:
		st.Reason = fmt.Sprintf("20日波动 %.1f%%(分位%.0f%%)偏高，降仓至%.0f%%并提高反转与低波防御暴露",
			vol20*100, volPct*100, expPct)
	default:
		st.Reason = fmt.Sprintf("指数站在均线之上且年化波动 %.1f%%(分位%.0f%%)，处于低波顺势区间，目标仓位%.0f%%",
			vol20*100, volPct*100, expPct)
	}
	if volPulse {
		st.Reason += "；短端波动率快速放大(Vol5/Vol20倒挂)"
	}
	if st.BreadthDivergence {
		st.Reason += "；指数-市场广度顶背离"
	}

	return st
}

func sigmoid(x float64) float64 {
	if x >= 0 {
		z := math.Exp(-x)
		return 1 / (1 + z)
	}
	z := math.Exp(x)
	return z / (1 + z)
}

func boolScore(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

// ApplyRegimeToWeights scales factor weights by regime multipliers and re-normalizes across all keys.
func ApplyRegimeToWeights(base map[string]float64, st RegimeState) map[string]float64 {
	if len(base) == 0 {
		return nil
	}
	scaled := make(map[string]float64, len(base))
	for k, v := range base {
		if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		mult := 1.0
		for mk, mv := range st.FactorMultipliers {
			if strings.EqualFold(k, mk) && mv > 0 {
				mult = mv
				break
			}
		}
		scaled[k] = v * mult
	}
	if len(scaled) == 0 {
		return NormalizeAllWeights(base)
	}
	return NormalizeAllWeights(scaled)
}
