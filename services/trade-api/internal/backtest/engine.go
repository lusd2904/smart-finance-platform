package backtest

import (
	"math"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

const (
	Lookback    = 30
	DefaultFee  = 0.0005
	DefaultSlip = 0.0002
)

type Kline struct {
	Date   string
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
}

type EquityPoint struct {
	Date   string  `json:"date"`
	Equity float64 `json:"equity"`
	Signal string  `json:"signal"`
}

type SimResult struct {
	OK              bool          `json:"ok"`
	Trades          int           `json:"trades"`
	RoundTrips      int           `json:"roundTrips"`
	ReturnPct       float64       `json:"returnPct"`
	AnnualReturnPct float64       `json:"annualReturnPct"`
	FinalEquity     float64       `json:"finalEquity"`
	MaxDrawdown     float64       `json:"maxDrawdown"`
	WinRate         float64       `json:"winRate"`
	Sharpe          float64       `json:"sharpe"`
	Sortino         float64       `json:"sortino"`
	Calmar          float64       `json:"calmar"`
	Turnover        float64       `json:"turnover"`
	Equity          []EquityPoint `json:"equity"`
}

// SimulateLongOnly executes T-day close signals on T+1 open prices to avoid lookahead bias.
// When volume data is present in klines, bars with Volume <= 0 are treated as suspended and do not trade.
func SimulateLongOnly(klines []Kline, signals []string, initialCapital, feeRate, slippage float64) SimResult {
	if initialCapital <= 0 {
		initialCapital = 100000
	}
	if feeRate < 0 {
		feeRate = DefaultFee
	}
	if slippage < 0 {
		slippage = DefaultSlip
	}
	n := len(klines)
	if len(signals) < n {
		n = len(signals)
	}
	hasVolumeData := false
	for i := 0; i < n; i++ {
		if klines[i].Volume > 0 {
			hasVolumeData = true
			break
		}
	}

	cash := initialCapital
	pos := 0.0
	trades := 0
	roundTrips := 0
	winning := 0
	netBuyCost := 0.0
	totalTradedNotional := 0.0
	peak := initialCapital
	maxDD := 0.0
	equityCurve := make([]EquityPoint, 0, n)
	equityVals := make([]float64, 0, n)
	equitySum := 0.0
	lastClose := 0.0

	for i := 0; i < n; i++ {
		closePx := klines[i].Close
		if closePx <= 0 {
			continue
		}
		lastClose = closePx

		// Eliminate lookahead bias: signal generated after bar i-1 close is filled at bar i open.
		sig := "HOLD"
		if i > 0 {
			sig = strings.ToUpper(strings.TrimSpace(signals[i-1]))
			if sig == "" {
				sig = "HOLD"
			}
		}

		execBase := klines[i].Open
		if execBase <= 0 {
			execBase = closePx
		}
		suspended := hasVolumeData && klines[i].Volume <= 0

		if !suspended {
			if sig == "BUY" && pos <= 0 && cash > 0 {
				execPrice := execBase * (1 + slippage)
				costPerShare := execPrice * (1 + feeRate)
				if costPerShare > 0 {
					pos = cash / costPerShare
					netBuyCost = cash
					totalTradedNotional += pos * execPrice
					cash = 0
					trades++
				}
			} else if sig == "SELL" && pos > 0 {
				execPrice := execBase * (1 - slippage)
				sellNotional := pos * execPrice
				netProceeds := sellNotional * (1 - feeRate)
				cash = netProceeds
				roundTrips++
				if netProceeds > netBuyCost {
					winning++
				}
				totalTradedNotional += sellNotional
				pos = 0
				netBuyCost = 0
				trades++
			}
		}

		equity := cash + pos*closePx
		if equity > peak {
			peak = equity
		}
		if peak > 0 {
			dd := (peak - equity) / peak
			if dd > maxDD {
				maxDD = dd
			}
		}
		equityVals = append(equityVals, equity)
		equitySum += equity
		equityCurve = append(equityCurve, EquityPoint{
			Date: klines[i].Date, Equity: round2(equity), Signal: sig,
		})
	}

	finalEquity := cash + pos*lastClose
	if len(equityVals) == 0 {
		finalEquity = initialCapital
	}
	winRate := 0.0
	if roundTrips > 0 {
		winRate = round2(float64(winning) / float64(roundTrips) * 100)
	}
	returnPct := 0.0
	if initialCapital > 0 {
		returnPct = round2((finalEquity/initialCapital - 1) * 100)
	}

	cagr := 0.0
	nBars := len(equityVals)
	if nBars > 0 && initialCapital > 0 {
		if finalEquity <= 0 {
			cagr = -100
		} else {
			years := float64(nBars) / 252.0
			cagr = (math.Pow(finalEquity/initialCapital, 1.0/years) - 1.0) * 100.0
		}
	}

	sharpe, sortino := riskAdjustedRatios(equityVals)
	calmar := 0.0
	if maxDD > 0 {
		calmar = round4(cagr / (maxDD * 100.0))
	}
	turnover := 0.0
	if nBars > 0 && equitySum > 0 {
		avgEquity := equitySum / float64(nBars)
		if avgEquity > 0 {
			turnover = round4(totalTradedNotional / avgEquity)
		}
	}

	return SimResult{
		OK:              true,
		Trades:          trades,
		RoundTrips:      roundTrips,
		ReturnPct:       returnPct,
		AnnualReturnPct: round2(cagr),
		FinalEquity:     round2(finalEquity),
		MaxDrawdown:     round2(maxDD * 100),
		WinRate:         winRate,
		Sharpe:          sharpe,
		Sortino:         sortino,
		Calmar:          calmar,
		Turnover:        turnover,
		Equity:          equityCurve,
	}
}

func riskAdjustedRatios(equityVals []float64) (sharpe, sortino float64) {
	if len(equityVals) < 3 {
		return 0, 0
	}
	rets := make([]float64, 0, len(equityVals)-1)
	for i := 1; i < len(equityVals); i++ {
		if equityVals[i-1] > 0 {
			rets = append(rets, equityVals[i]/equityVals[i-1]-1.0)
		}
	}
	m := len(rets)
	if m < 2 {
		return 0, 0
	}
	sum := 0.0
	for _, r := range rets {
		sum += r
	}
	mean := sum / float64(m)

	varSum := 0.0
	downSum := 0.0
	for _, r := range rets {
		d := r - mean
		varSum += d * d
		if r < 0 {
			downSum += r * r
		}
	}
	std := math.Sqrt(varSum / float64(m-1))
	if std > 0 {
		sharpe = round4(mean / std * math.Sqrt(252.0))
	}
	downDev := math.Sqrt(downSum / float64(m))
	if downDev > 0 {
		sortino = round4(mean / downDev * math.Sqrt(252.0))
	}
	return sharpe, sortino
}

// FactorSignals generates daily signals using the unified 8-family quantfactor engine.
func FactorSignals(klines []Kline, profile string, weights map[string]float64) []string {
	return FactorSignalsForMarket(klines, profile, "US", weights, nil)
}

// FactorSignalsForMarket generates daily signals using quantfactor with explicit market and profile config.
func FactorSignalsForMarket(klines []Kline, profile, market string, weights map[string]float64, customCfg map[string]any) []string {
	out := make([]string, len(klines))
	for i := range out {
		out[i] = "HOLD"
	}
	if len(klines) < 20 {
		return out
	}

	profile = quantfactor.NormalizeProfile(profile)
	var mergedWeights map[string]float64
	if len(weights) > 0 {
		mergedWeights = quantfactor.MergeWeights(profile, weights)
	} else if customCfg != nil {
		mergedWeights = quantfactor.MergeProfileConfig(profile, customCfg)
	} else {
		mergedWeights = quantfactor.MergeWeights(profile, nil)
	}

	fbars := toQuantBars(klines)
	start := Lookback
	if len(fbars) <= start {
		start = 20
	}
	for i := start; i < len(fbars); i++ {
		res := quantfactor.ComputeCoreFromKlines(fbars[:i+1], profile, mergedWeights, market)
		if !res.OK {
			continue
		}
		dec := quantfactor.DecideSignal(res.Score, profile, customCfg)
		out[i] = dec.Signal
	}
	return out
}

func toQuantBars(klines []Kline) []quantfactor.Bar {
	bars := make([]quantfactor.Bar, len(klines))
	for i, k := range klines {
		openPx := k.Open
		if openPx <= 0 {
			openPx = k.Close
		}
		highPx := k.High
		if highPx <= 0 {
			highPx = math.Max(openPx, k.Close)
		}
		lowPx := k.Low
		if lowPx <= 0 {
			lowPx = math.Min(openPx, k.Close)
		}
		vol := k.Volume
		if vol < 0 {
			vol = 0
		}
		bars[i] = quantfactor.Bar{
			Date:   k.Date,
			Open:   openPx,
			High:   highPx,
			Low:    lowPx,
			Close:  k.Close,
			Volume: vol,
		}
	}
	return bars
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
