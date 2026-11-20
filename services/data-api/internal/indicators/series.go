package indicators

import (
	"math"

	qind "github.com/lusd2904/smart-finance-platform/services/quantfactor/indicators"
)

type Bar struct {
	Date   string
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
}

// Calculate delegates indicator time series calculation to quantfactor/indicators O(N) primitives,
// keeping the exact response schema expected by /market/indicators.
func Calculate(bars []Bar) map[string]interface{} {
	n := len(bars)
	if n == 0 {
		return map[string]interface{}{
			"symbol": "", "market": "", "dates": []string{},
			"ma": map[string][]interface{}{}, "ema": map[string][]interface{}{},
			"macd": map[string][]interface{}{}, "rsi": map[string][]interface{}{},
			"kdj": map[string][]interface{}{}, "boll": map[string][]interface{}{},
			"atr": []interface{}{}, "cci": []interface{}{}, "wr": []interface{}{},
			"obv": []interface{}{}, "volMa": map[string][]interface{}{},
		}
	}
	dates := make([]string, n)
	close := make([]float64, n)
	high := make([]float64, n)
	low := make([]float64, n)
	vol := make([]float64, n)
	for i, b := range bars {
		dates[i] = b.Date
		close[i] = b.Close
		high[i] = b.High
		low[i] = b.Low
		vol[i] = b.Volume
	}
	ma5 := qind.RollingMean(close, 5)
	ma10 := qind.RollingMean(close, 10)
	ma20 := qind.RollingMean(close, 20)
	ma30 := qind.RollingMean(close, 30)
	ma60 := qind.RollingMean(close, 60)
	ema12 := qind.EMA(close, 12)
	ema26 := qind.EMA(close, 26)
	macdLine, signal, hist := qind.MACD(close, 12, 26, 9)
	rsi6 := qind.RSI(close, 6)
	rsi12 := qind.RSI(close, 12)
	rsi24 := qind.RSI(close, 24)
	k, d, j := qind.KDJ(high, low, close, 9, 3)
	bollMid, bollUp, bollLow := qind.BOLL(close, 20, 2)
	atr14 := qind.ATR(high, low, close, 14)
	cci14 := cciSeries(high, low, close, 14)
	wr14 := qind.WilliamsR(high, low, close, 14)
	obv := qind.OBV(close, vol)
	volMa5 := qind.RollingMean(vol, 5)
	volMa10 := qind.RollingMean(vol, 10)
	return map[string]interface{}{
		"dates": dates,
		"ma": map[string][]interface{}{
			"ma5": ptrsToNullable(ma5), "ma10": ptrsToNullable(ma10), "ma20": ptrsToNullable(ma20),
			"ma30": ptrsToNullable(ma30), "ma60": ptrsToNullable(ma60),
		},
		"ema":   map[string][]interface{}{"ema12": ptrsToNullable(ema12), "ema26": ptrsToNullable(ema26)},
		"macd":  map[string][]interface{}{"macd": ptrsToNullable(macdLine), "signal": ptrsToNullable(signal), "hist": ptrsToNullable(hist)},
		"rsi":   map[string][]interface{}{"rsi6": ptrsToNullable(rsi6), "rsi12": ptrsToNullable(rsi12), "rsi24": ptrsToNullable(rsi24)},
		"kdj":   map[string][]interface{}{"k": ptrsToNullable(k), "d": ptrsToNullable(d), "j": ptrsToNullable(j)},
		"boll":  map[string][]interface{}{"mid": ptrsToNullable(bollMid), "upper": ptrsToNullable(bollUp), "lower": ptrsToNullable(bollLow)},
		"atr":   ptrsToNullable(atr14),
		"cci":   cci14,
		"wr":    ptrsToNullable(wr14),
		"obv":   ptrsToNullable(obv),
		"volMa": map[string][]interface{}{"volMa5": ptrsToNullable(volMa5), "volMa10": ptrsToNullable(volMa10)},
	}
}

func ptrsToNullable(xs []*float64) []interface{} {
	out := make([]interface{}, len(xs))
	for i, p := range xs {
		if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
			out[i] = nil
		} else {
			out[i] = *p
		}
	}
	return out
}

func cciSeries(high, low, close []float64, length int) []interface{} {
	n := len(close)
	out := make([]interface{}, n)
	if n == 0 || length <= 0 {
		return out
	}
	tp := make([]float64, n)
	for i := 0; i < n; i++ {
		tp[i] = (high[i] + low[i] + close[i]) / 3
	}
	tpMA := qind.RollingMean(tp, length)
	for i := 0; i < n; i++ {
		if i+1 < length || tpMA[i] == nil {
			out[i] = nil
			continue
		}
		ma := *tpMA[i]
		md := 0.0
		for j := i - length + 1; j <= i; j++ {
			md += math.Abs(tp[j] - ma)
		}
		md /= float64(length)
		if md == 0 {
			out[i] = nil
		} else {
			out[i] = math.Round(((tp[i]-ma)/(0.015*md))*100) / 100
		}
	}
	return out
}
