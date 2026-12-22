package quantfactor

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
)

const SchemaVersion = "quant-factor-v3"

var canonicalFactorSet = map[string]bool{
	"trend":       true,
	"priceAction": true,
	"momentum":    true,
	"breakout":    true,
	"volumeFlow":  true,
	"reversion":   true,
	"volatility":  true,
	"liquidity":   true,
}

// All profile weights are strictly normalized to sum to 1.00.
var profileWeights = map[string]map[string]float64{
	"conservative": {
		"trend": 0.22, "priceAction": 0.13, "momentum": 0.09, "breakout": 0.05,
		"volumeFlow": 0.09, "reversion": 0.18, "volatility": 0.15, "liquidity": 0.09,
	},
	"balanced": {
		"trend": 0.26, "priceAction": 0.12, "momentum": 0.16, "breakout": 0.14,
		"volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.09, "liquidity": 0.05,
	},
	"aggressive": {
		"trend": 0.26, "priceAction": 0.09, "momentum": 0.20, "breakout": 0.22,
		"volumeFlow": 0.12, "reversion": 0.02, "volatility": 0.05, "liquidity": 0.04,
	},
}

// Per-market preset weights (all normalized to sum = 1.00).
var marketWeights = map[string]map[string]float64{
	"HK": {
		"trend": 0.26, "priceAction": 0.12, "momentum": 0.09, "breakout": 0.14,
		"volumeFlow": 0.11, "reversion": 0.14, "volatility": 0.09, "liquidity": 0.05,
	},
	"CN": {
		"trend": 0.26, "priceAction": 0.12, "momentum": 0.07, "breakout": 0.11,
		"volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.22, "liquidity": 0.04,
	},
}

var profileRiskMult = map[string]float64{
	"conservative": 1.35, "balanced": 1.0, "aggressive": 0.7,
}

var weightAliases = map[string]string{
	"volume": "volumeFlow", "volume_flow": "volumeFlow",
	"price_action": "priceAction", "priceaction": "priceAction",
	"value": "reversion", "quality": "liquidity",
}

var marketUSDScale = map[string]float64{
	"US": 1.0,
	"HK": 7.80,
	"CN": 7.20,
}

// MarketWeights returns a normalized copy of the per-market default weights,
// or nil for US (falls back to balanced default).
func MarketWeights(market string) map[string]float64 {
	w, ok := marketWeights[strings.ToUpper(strings.TrimSpace(market))]
	if !ok {
		return nil
	}
	return NormalizeWeights(w)
}

// NormalizeWeights ensures non-negative factor weights sum strictly to 1.0.
// It resolves weightAliases deterministically before canonical keys and drops unknown keys.
// This eliminates scale drift between legacy sum=1.14 configs and sum=1.00 learned weights.
func NormalizeWeights(weights map[string]float64) map[string]float64 {
	if len(weights) == 0 {
		return nil
	}
	cleanVal := func(v float64) float64 {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0
		}
		return v
	}
	keys := make([]string, 0, len(weights))
	for k := range weights {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]float64, len(canonicalFactorSet))
	// Apply aliases first, then canonical keys so canonical names deterministically win.
	for _, k := range keys {
		if mapped, ok := weightAliases[k]; ok && canonicalFactorSet[mapped] {
			out[mapped] = cleanVal(weights[k])
		}
	}
	for _, k := range keys {
		if canonicalFactorSet[k] {
			out[k] = cleanVal(weights[k])
		}
	}

	sum := 0.0
	for _, v := range out {
		sum += v
	}
	if sum <= 0 {
		return MergeWeights("balanced", nil)
	}
	for k, v := range out {
		out[k] = v / sum
	}
	return out
}

type Score struct {
	FactorVersion   string             `json:"factorVersion"`
	StrategyProfile string             `json:"strategyProfile"`
	Total           float64            `json:"total"`
	Trend           float64            `json:"trend"`
	PriceAction     float64            `json:"priceAction"`
	Momentum        float64            `json:"momentum"`
	Breakout        float64            `json:"breakout"`
	VolumeFlow      float64            `json:"volumeFlow"`
	Reversion       float64            `json:"reversion"`
	Volatility      float64            `json:"volatility"`
	Liquidity       float64            `json:"liquidity"`
	Fundamental     *float64           `json:"fundamental,omitempty"`
	Sentiment       *float64           `json:"sentiment,omitempty"`
	SectorFlow      *float64           `json:"sectorFlow,omitempty"`
	RiskPenalty     float64            `json:"riskPenalty"`
	RiskLevel       string             `json:"riskLevel"`
	TrendDirection  string             `json:"trendDirection"`
	ScoringMode     string             `json:"scoringMode,omitempty"`
	CSZScore        *float64           `json:"csZScore,omitempty"`
	CSPercentile    *float64           `json:"csPercentile,omitempty"`
	Neutralized     bool               `json:"neutralized,omitempty"`
	Tags            []string           `json:"tags"`
	Attribution     map[string]float64 `json:"attribution,omitempty"`
}

// ScoreBreakdown is kept as an alias for callers that use the breakdown name.
type ScoreBreakdown = Score

// FamilyScore stores precomputed weight-independent family sub-scores
// (each standardized to [-50, +50]) plus risk penalty, allowing walk-forward
// learners to test arbitrary weight vectors via pure dot products.
type FamilyScore struct {
	Profile        string
	Trend          float64
	PriceAction    float64
	Momentum       float64
	Breakout       float64
	VolumeFlow     float64
	Reversion      float64
	Volatility     float64
	Liquidity      float64
	RiskPenalty    float64
	RiskLevel      string
	TrendDirection string
	Tags           []string
}

func NormalizeProfile(profile string) string {
	switch strings.ToLower(strings.TrimSpace(profile)) {
	case "conservative", "balanced", "aggressive":
		return strings.ToLower(strings.TrimSpace(profile))
	default:
		return "balanced"
	}
}

func MergeWeights(profile string, custom map[string]float64) map[string]float64 {
	key := NormalizeProfile(profile)
	out := map[string]float64{}
	for k, v := range profileWeights[key] {
		out[k] = v
	}
	if len(custom) > 0 {
		keys := make([]string, 0, len(custom))
		for k := range custom {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, name := range keys {
			if mapped, ok := weightAliases[name]; ok {
				if _, exists := out[mapped]; exists {
					out[mapped] = custom[name]
				}
			}
		}
		for _, name := range keys {
			if _, exists := out[name]; exists {
				out[name] = custom[name]
			}
		}
	}
	return NormalizeWeights(out)
}

func floatFromProfileVal(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

// MergeProfileConfig accepts the plat_strategy_profile JSON shape
// ({weights:{...}, buyThreshold, sellThreshold, max_risk}).
func MergeProfileConfig(profile string, cfg map[string]any) map[string]float64 {
	key := NormalizeProfile(profile)
	out := map[string]float64{}
	for k, v := range profileWeights[key] {
		out[k] = v
	}
	if cfg == nil {
		return NormalizeWeights(out)
	}
	raw := cfg
	if nested, ok := cfg["weights"].(map[string]any); ok {
		raw = nested
	}
	if len(raw) > 0 {
		keys := make([]string, 0, len(raw))
		for k := range raw {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, name := range keys {
			if mapped, ok := weightAliases[name]; ok {
				if _, exists := out[mapped]; exists {
					if fv, okF := floatFromProfileVal(raw[name]); okF {
						out[mapped] = fv
					}
				}
			}
		}
		for _, name := range keys {
			if _, exists := out[name]; exists {
				if fv, okF := floatFromProfileVal(raw[name]); okF {
					out[name] = fv
				}
			}
		}
	}
	return NormalizeWeights(out)
}

// ExtractFamilyComponents computes all 8 standardized family sub-scores
// (each normalized into [-50, +50] so nominal weights reflect actual contribution)
// using smooth continuous ramps instead of high-turnover step cliffs.
func ExtractFamilyComponents(m Metrics, profile, market string) FamilyScore {
	profile = NormalizeProfile(profile)
	g := func(k string, d float64) float64 { return m.Get(k, d) }
	gs := func(k string) (float64, bool) { return m.GetStrict(k) }

	latestClose, _ := gs("latestClose")
	if latestClose == 0 {
		latestClose = g("latestClose", 0)
	}
	ma5, okMA5 := gs("ma5")
	ma10, okMA10 := gs("ma10")
	ma20, okMA20 := gs("ma20")
	ma30, okMA30 := gs("ma30")
	ma60, okMA60 := gs("ma60")
	ma120, okMA120 := gs("ma120")
	ema12, okEMA12 := gs("ema12")
	ema26, okEMA26 := gs("ema26")
	rsi6, okRSI6 := gs("rsi6")
	rsi14, okRSI14 := gs("rsi14")
	rsi28, okRSI28 := gs("rsi28")
	if !okRSI14 {
		rsi14 = 50
	}
	tags := []string{}

	// 1. Trend (raw ~ [-50, +50])
	trend := 0.0
	if latestClose > 0 && okMA20 && ma20 > 0 {
		dist20 := (latestClose - ma20) / ma20 * 100
		trend += smoothRamp(dist20, -6, 6, -10, 10)
		if dist20 >= 0 {
			tags = append(tags, "站上20日线")
		}
	}
	if okMA5 && okMA10 && ma5 > 0 && ma10 > 0 {
		trend += smoothRamp((ma5-ma10)/ma10*100, -3, 3, -4, 4)
	}
	if okMA20 && okMA60 && ma20 > 0 && ma60 > 0 {
		sp := (ma20 - ma60) / ma60 * 100
		trend += smoothRamp(sp, -8, 8, -10, 10)
		if sp >= 0 {
			tags = append(tags, "20/60多头")
		}
	}
	if okMA60 && okMA120 && ma60 > 0 && ma120 > 0 {
		sp := (ma60 - ma120) / ma120 * 100
		trend += smoothRamp(sp, -10, 10, -5, 5)
		if sp >= 0 {
			tags = append(tags, "中期趋势顺")
		}
	}
	if okMA20 && okMA30 && ma20 > 0 && ma30 > 0 {
		trend += smoothRamp((ma20-ma30)/ma30*100, -4, 4, -3, 3)
	}
	if okEMA12 && okEMA26 && ema12 > 0 && ema26 > 0 {
		trend += smoothRamp((ema12-ema26)/ema26*100, -4, 4, -4, 4)
	}
	if ret20, ok := gs("return20"); ok {
		trend += smoothRamp(ret20, -18, 18, -6, 6)
	}
	if ret60, ok := gs("return60"); ok {
		trend += smoothRamp(ret60, -30, 30, -5, 5)
	}
	if slope20, ok := gs("maSlope20"); ok {
		trend += smoothRamp(slope20, -5, 5, -5, 5)
	}
	if adx14, ok := gs("adx14"); ok && adx14 >= 20 {
		// ADX measures trend strength; sign follows trend direction
		dirSign := 1.0
		if trend < 0 {
			dirSign = -1.0
		}
		trend += dirSign * smoothRamp(adx14, 20, 40, 0, 4)
		if adx14 >= 25 && dirSign > 0 {
			tags = append(tags, "ADX趋势确认")
		}
	}
	if mh, ok := gs("macdHist"); ok {
		atr := g("atr14", 0)
		mhNorm := mh
		if atr > 0 {
			mhNorm = mh / atr
		}
		trend += smoothRamp(mhNorm, -2.0, 2.0, -4.0, 4.0)
		if mhNorm > 0 {
			tags = append(tags, "MACD偏多")
		}
	}
	trend = clamp(trend, -50, 50)

	// 2. PriceAction (raw ~ [-25, +25] -> scaled x2 to [-50, +50])
	pa := 0.0
	if pp20, ok := gs("pricePosition20"); ok {
		if pp20 <= 90 {
			pa += smoothRamp(pp20, 15, 85, -6, 7)
		} else {
			pa += smoothRamp(pp20, 90, 100, 7, 3)
		}
	}
	if pp60, ok := gs("pricePosition60"); ok {
		pa += smoothRamp(pp60, 20, 85, -4, 5)
	}
	kMid := g("kMid", 0)
	pa += smoothRamp(kMid, -3, 3, -4, 5)
	if g("lowerShadow", 0) >= g("upperShadow", 0)*1.4 && kMid >= -1 {
		pa += 4
		tags = append(tags, "下影承接")
	}
	if g("upperShadow", 0) >= 3 && kMid < 0 {
		pa -= 5
	}
	bollB, okBollB := gs("bollPercentB20")
	if okBollB {
		if bollB <= 90 {
			pa += smoothRamp(bollB, 15, 80, -3, 4)
		} else {
			pa += smoothRamp(bollB, 90, 120, 4, -5)
		}
	}
	if vwapDist, ok := gs("vwapDistance20"); ok {
		pa += smoothRamp(vwapDist, -8, 8, -4, 4)
	}
	priceAction := clamp(pa*1.8, -50, 50)

	// 3. Momentum (removed duplicate williamsR14 == stochK14-100; scaled to [-50, +50])
	mom := 0.0
	if roc12, ok := gs("roc12"); ok {
		mom += smoothRamp(roc12, -14, 14, -8, 8)
	}
	if mom120, ok := gs("mom120_20"); ok {
		mom += smoothRamp(mom120, -30, 30, -7, 7)
	}
	if nearHigh, ok := gs("near52WHigh"); ok {
		mom += smoothRamp(nearHigh, 0.70, 1.0, -4, 5)
	}
	if _, okVol20 := gs("volatility20"); okVol20 {
		mom += smoothRamp(g("returnVolatilityRatio20", 0), -1.5, 1.5, -8, 8)
	}
	if okRSI14 {
		if rsi14 <= 72 {
			mom += smoothRamp(rsi14, 30, 68, -6, 8)
			if rsi14 >= 52 {
				tags = append(tags, "RSI强势区")
			}
		} else {
			mom += smoothRamp(rsi14, 72, 86, 8, -7)
		}
	}
	if okRSI6 && okRSI14 && okRSI28 {
		if rsi6 >= rsi14 && rsi14 >= rsi28 && rsi14 >= 50 {
			mom += 5
		} else if rsi6 < rsi14 && rsi14 < rsi28 && rsi14 < 48 {
			mom -= 4
		}
	}
	if stoch, ok := gs("stochK14"); ok {
		if stoch <= 82 {
			mom += smoothRamp(stoch, 20, 78, -4, 5)
		} else {
			mom += smoothRamp(stoch, 82, 98, 5, -5)
		}
	}
	if cciV, ok := gs("cci20"); ok {
		if cciV <= 180 {
			mom += smoothRamp(cciV, -180, 140, -5, 5)
		} else {
			mom += smoothRamp(cciV, 180, 260, 5, -5)
		}
	}
	if resMom60, ok := gs("resMom60"); ok {
		mom += smoothRamp(resMom60, -0.12, 0.12, -6, 6)
	}
	momentum := clamp(mom*1.4, -50, 50)

	// 4. Breakout (scaled to [-50, +50])
	brk := 0.0
	dh20, okDH20 := gs("distanceHigh20")
	dh60, okDH60 := gs("distanceHigh60")
	vr20, _ := gs("volumeRatio20")
	bollBW, okBW := gs("bollBandwidth20")
	if okDH20 && vr20 > 0 && okBW && bollBW > 0 {
		brk += smoothRamp(dh20, -12, 2, -10, 14)
	}
	if okDH60 && vr20 > 0 && okBW && bollBW > 0 {
		brk += smoothRamp(dh60, -18, 2, -6, 10)
	}
	if okDH20 && dh20 > 0 && vr20 > 0 && bollBW > 0 {
		tags = append(tags, "20日突破")
	} else if okDH20 && dh20 >= -2 && dh20 < 0 && vr20 > 0 && bollBW > 0 {
		tags = append(tags, "接近20日高点")
	}
	if okDH60 && dh60 > 0 && vr20 > 0 && bollBW > 0 {
		tags = append(tags, "60日突破")
	}
	brk += smoothRamp(vr20, 0.5, 2.0, -5, 10)
	if vr20 >= 1.5 {
		tags = append(tags, "明显放量")
	} else if vr20 >= 1.15 {
		tags = append(tags, "温和放量")
	}
	if vr60, ok := gs("volumeRatio60"); ok {
		brk += smoothRamp(vr60, 0.6, 1.8, -2, 4)
	}
	if g("dayChangePercent", 0) > 0 && okDH20 && dh20 >= -3 && vr20 > 0 && bollBW > 0 {
		brk += smoothRamp(g("dayChangePercent", 0), 0, 5, 0, 4)
	}
	if okDH20 && dh20 > 0 && vr20 > 0 && bollBW > 0 && bollBW <= 10 {
		brk += 4
	}
	breakout := clamp(brk*1.15, -50, 50)

	// 5. VolumeFlow (scaled to [-50, +50])
	vf := 0.0
	if vr5, ok := gs("volumeRatio5"); ok {
		if g("dayChangePercent", 0) > 0 {
			vf += smoothRamp(vr5, 0.8, 1.8, 0, 6)
		} else if g("dayChangePercent", 0) < -1 {
			vf -= smoothRamp(vr5, 1.0, 2.0, 0, 5)
		}
	}
	obvS := g("obvSlope20", 0)
	vf += smoothRamp(obvS, -40, 40, -8, 10)
	if obvS > 10 {
		tags = append(tags, "OBV走强")
	}
	if mfiV, ok := gs("mfi14"); ok {
		if mfiV <= 75 {
			vf += smoothRamp(mfiV, 20, 70, -5, 6)
		} else {
			vf += smoothRamp(mfiV, 75, 92, 6, -5)
		}
	}
	if cmfV, ok := gs("cmf20"); ok {
		vf += smoothRamp(cmfV, -0.18, 0.18, -7, 7)
		if cmfV > 0.05 {
			tags = append(tags, "资金流入")
		}
	}
	vf += smoothRamp(g("closeVolumeCorr20", 0), -0.8, 0.8, -5, 5)
	volumeFlow := clamp(vf*1.5, -50, 50)

	// 6. Reversion (scaled to [-50, +50]; focuses on pullback/oversold bounce without clashing with deep crashes)
	rev := 0.0
	support := g("supportDistance", 100)
	if okRSI14 && rsi14 >= 26 && rsi14 <= 48 && support <= 6 {
		rev += smoothRamp(support, 6, 0, 2, 12)
		tags = append(tags, "支撑回升")
	}
	if okRSI14 && rsi14 < 38 && g("dayChangePercent", 0) > 0 {
		rev += smoothRamp(38-rsi14, 0, 15, 2, 10)
		tags = append(tags, "RSI低位反弹")
	}
	if latestClose > 0 && okMA20 && ma20 > 0 {
		dist20 := (latestClose - ma20) / ma20 * 100
		if dist20 < 0 && dist20 > -9 {
			rev += smoothRamp(dist20, -9, 0, 1, 6)
		} else if dist20 > 12 {
			rev -= smoothRamp(dist20, 12, 24, 0, 8)
		}
	}
	if okBollB && bollB <= 22 && g("dayChangePercent", 0) > 0 {
		rev += smoothRamp(22-bollB, 0, 22, 2, 9)
		tags = append(tags, "布林下轨反弹")
	}
	if ret5, okRet5 := gs("return5"); okRet5 && g("distanceLow20", 0) <= 5 && ret5 > 0 {
		rev += 5
	}
	reversion := clamp(rev*1.3, -50, 50)

	// 7. Volatility (low/moderate controlled volatility rewarded symmetrically in [-50, +50])
	vol := 0.0
	vol20, okVol20 := gs("volatility20")
	atrPct, okATR := gs("atr14Percent")
	bandwidth := bollBW
	if okVol20 && vol20 > 0 {
		if vol20 <= 2.2 {
			vol += smoothRamp(vol20, 0.4, 2.2, 10, 12)
		} else {
			vol += smoothRamp(vol20, 2.2, 6.0, 12, -16)
		}
	}
	if okATR && atrPct > 0 {
		if atrPct <= 2.8 {
			vol += smoothRamp(atrPct, 0.4, 2.8, 7, 8)
		} else {
			vol += smoothRamp(atrPct, 2.8, 7.0, 8, -12)
		}
	}
	if okBW && bandwidth > 0 {
		if bandwidth <= 16 {
			vol += smoothRamp(bandwidth, 3, 16, 4, 6)
		} else {
			vol += smoothRamp(bandwidth, 16, 35, 6, -8)
		}
	}
	if okVol20 && vol20 > 0 {
		if dvol, ok := gs("downsideVol20"); ok {
			vol += smoothRamp(dvol, 1.0, 4.5, 6, -10)
		}
	}
	if ivol60, ok := gs("ivol60"); ok {
		vol += smoothRamp(ivol60, 0.15, 0.55, 6, -6)
	}
	volatility := clamp(vol*1.3, -50, 50)

	// 8. Liquidity (currency-normalized to USD before log-scoring, standardized to [-50, +50])
	liq := 0.0
	fxDiv := marketUSDScale[strings.ToUpper(strings.TrimSpace(market))]
	if fxDiv <= 0 {
		fxDiv = 1.0
	}
	advUSD := g("avgDollarVolume20", 0) / fxDiv
	if advUSD > 0 {
		logAdv := math.Log10(advUSD)
		// $100k (5.0) -> -15; $5M (6.7) -> +8; $100M+ (8.0) -> +22
		liq += smoothRamp(logAdv, 5.0, 8.2, -15, 22)
	} else if avgVol20, ok := gs("avgVolume20"); ok && avgVol20 > 0 {
		liq += 2
	}
	liq += smoothRamp(g("volumeTrend20", 0), -30, 50, -6, 10)
	if vwapDist, ok := gs("vwapDistance20"); ok {
		liq += smoothRamp(abs(vwapDist), 12, 0, -5, 8)
	}
	if illiq, ok := gs("amihudIlliq20"); ok && illiq > 0 {
		liq += smoothRamp(math.Log10(illiq), -8, -3, 8, -8)
	}
	liquidity := clamp(liq*1.25, -50, 50)

	// Tail Risk Penalty (deduplicated from Volatility family: moderate volatility only adjusts riskLevel;
	// RiskPenalty focuses on extreme black-swan volatility spikes, overbought exhaustion, crashes, and deep drawdowns)
	riskPenalty := 0.0
	riskLevel := "low"
	if (okVol20 && vol20 >= 6.5) || (okATR && atrPct >= 7.5) {
		vOver := 0.0
		if okVol20 {
			vOver = vol20 - 6.5
		}
		aOver := 0.0
		if okATR {
			aOver = atrPct - 7.5
		}
		riskPenalty += smoothRamp(math.Max(vOver, aOver), 0, 3.0, 4, 10)
		riskLevel = "high"
	} else if (okVol20 && vol20 >= 5.5) || (okATR && atrPct >= 6.2) {
		riskLevel = "high"
	} else if (okVol20 && vol20 >= 4.0) || (okATR && atrPct >= 4.8) {
		riskLevel = "medium"
	}
	if okRSI14 && rsi14 >= 80 {
		riskPenalty += smoothRamp(rsi14, 80, 92, 2, 9)
		if riskLevel == "low" {
			riskLevel = "medium"
		}
	}
	ret20, okRet20 := gs("return20")
	if (okRet20 && ret20 <= -12) || (okDH20 && dh20 <= -18) {
		sev := 0.0
		if okRet20 {
			sev = math.Max(sev, (-12-ret20)/10)
		}
		if okDH20 {
			sev = math.Max(sev, (-18-dh20)/12)
		}
		riskPenalty += smoothRamp(sev, 0, 1.5, 4, 12)
		riskLevel = "high"
	}
	mdd20, okMDD20 := gs("maxDrawdown20")
	mdd60, okMDD60 := gs("maxDrawdown60")
	if (okMDD20 && mdd20 <= -14) || (okMDD60 && mdd60 <= -22) {
		sev := 0.0
		if okMDD20 {
			sev = math.Max(sev, (-14-mdd20)/10)
		}
		if okMDD60 {
			sev = math.Max(sev, (-22-mdd60)/15)
		}
		riskPenalty += smoothRamp(sev, 0, 1.5, 3, 9)
		riskLevel = "high"
	}
	if dvol, ok := gs("downsideVol20"); ok && dvol >= 5.0 {
		if riskLevel == "low" {
			riskLevel = "medium"
		}
	}
	riskPenalty *= profileRiskMult[profile]

	dir := "sideways"
	if trend+momentum*0.35 >= 14 {
		dir = "up"
	} else if trend <= -10 {
		dir = "down"
	}
	if len(tags) == 0 {
		tags = []string{"持续观察"}
	}
	return FamilyScore{
		Profile:        profile,
		Trend:          trend,
		PriceAction:    priceAction,
		Momentum:       momentum,
		Breakout:       breakout,
		VolumeFlow:     volumeFlow,
		Reversion:      reversion,
		Volatility:     volatility,
		Liquidity:      liquidity,
		RiskPenalty:    riskPenalty,
		RiskLevel:      riskLevel,
		TrendDirection: dir,
		Tags:           tags,
	}
}

// CombineFamilies computes the final 0..100 Score from precomputed FamilyScore and
// any weight vector (automatically normalized to sum = 1.0).
func CombineFamilies(comp FamilyScore, weights map[string]float64) Score {
	w := NormalizeWeights(weights)
	if w == nil {
		w = MergeWeights(comp.Profile, nil)
	}
	weighted := comp.Trend*w["trend"] +
		comp.PriceAction*w["priceAction"] +
		comp.Momentum*w["momentum"] +
		comp.Breakout*w["breakout"] +
		comp.VolumeFlow*w["volumeFlow"] +
		comp.Reversion*w["reversion"] +
		comp.Volatility*w["volatility"] +
		comp.Liquidity*w["liquidity"]
	rawTotal := 50 + weighted - comp.RiskPenalty
	total := roundN(clamp(rawTotal, 0, 100), 2)
	return Score{
		FactorVersion:   SchemaVersion,
		StrategyProfile: comp.Profile,
		Total:           total,
		Trend:           roundN(comp.Trend, 2),
		PriceAction:     roundN(comp.PriceAction, 2),
		Momentum:        roundN(comp.Momentum, 2),
		Breakout:        roundN(comp.Breakout, 2),
		VolumeFlow:      roundN(comp.VolumeFlow, 2),
		Reversion:       roundN(comp.Reversion, 2),
		Volatility:      roundN(comp.Volatility, 2),
		Liquidity:       roundN(comp.Liquidity, 2),
		RiskPenalty:     roundN(comp.RiskPenalty, 2),
		RiskLevel:       comp.RiskLevel,
		TrendDirection:  comp.TrendDirection,
		Tags:            comp.Tags,
		Attribution: map[string]float64{
			"trend": roundN(comp.Trend*w["trend"], 4), "priceAction": roundN(comp.PriceAction*w["priceAction"], 4),
			"momentum": roundN(comp.Momentum*w["momentum"], 4), "breakout": roundN(comp.Breakout*w["breakout"], 4),
			"volumeFlow": roundN(comp.VolumeFlow*w["volumeFlow"], 4), "reversion": roundN(comp.Reversion*w["reversion"], 4),
			"volatility": roundN(comp.Volatility*w["volatility"], 4), "liquidity": roundN(comp.Liquidity*w["liquidity"], 4),
		},
	}
}

func ScoreMetrics(m Metrics, profile string, weights map[string]float64, market ...string) Score {
	mkt := "US"
	if len(market) > 0 && strings.TrimSpace(market[0]) != "" {
		mkt = market[0]
	}
	comp := ExtractFamilyComponents(m, profile, mkt)
	return CombineFamilies(comp, weights)
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

type Result struct {
	OK      bool
	Reason  string
	Metrics Metrics
	Score   Score
}

func ComputeFromKlines(bars []Bar, profile string, weights map[string]float64, market ...string) Result {
	m := ComputeMetrics(bars)
	if !m.OK {
		return Result{OK: false, Reason: m.Reason, Metrics: m}
	}
	return Result{OK: true, Metrics: m, Score: ScoreMetrics(m, profile, weights, market...)}
}

// ComputeCoreFromKlines skips Alpha101/Alpha158 for high-speed scoring/backtesting.
func ComputeCoreFromKlines(bars []Bar, profile string, weights map[string]float64, market ...string) Result {
	m := ComputeCoreMetrics(bars)
	if !m.OK {
		return Result{OK: false, Reason: m.Reason, Metrics: m}
	}
	return Result{OK: true, Metrics: m, Score: ScoreMetrics(m, profile, weights, market...)}
}
