package backtest

import (
	"math"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

const (
	Lookback            = 30
	DefaultFee          = 0.0005
	DefaultSlip         = 0.0002
	DefaultRiskFreeRate = 0.02
	// factorWindow：回测逐 bar 计算因子时只取最近 N 根（≥ 核心指标最长回看：MA120 / 52 周高低点 / ADX 等），
	// 把整体复杂度从 O(N²) 降到 O(N·W)（P1）。
	factorWindow = 260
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

type SimOptions struct {
	// LotSize enforces board-lot integer buying when > 1 (Q5b, e.g. 100 for A/H stocks).
	LotSize int
	// LimitMovePct skips order fills on one-tick limit-up/down locked bars when > 0 (Q5c).
	LimitMovePct float64
	// RiskFreeRate annualizes Sharpe excess return (R_p - R_f) when > 0 (Q5d).
	RiskFreeRate float64
	// ShortSampleMinDays avoids misleading CAGR extrapolation when nBars < threshold (Q5d).
	ShortSampleMinDays int
	// WarmupBars skips leading indicator warmup bars when computing return/Sharpe/drawdown/turnover.
	WarmupBars int
}

// LimitMovePctForSymbol returns board-aware daily price-limit thresholds for CN A-shares
// (10% main board, 20% ChiNext/STAR, 30% BSE, 5% ST), or 0 for markets without daily limits (US/HK).
func LimitMovePctForSymbol(market, symbol, name string) float64 {
	if strings.ToUpper(strings.TrimSpace(market)) != "CN" {
		return 0
	}
	code := strings.ToUpper(strings.TrimSpace(symbol))
	if idx := strings.IndexByte(code, '.'); idx > 0 {
		code = code[:idx]
	}
	nm := strings.ToUpper(strings.TrimSpace(name))
	if strings.Contains(nm, "ST") || strings.HasPrefix(code, "ST") || strings.HasPrefix(code, "*ST") {
		return 0.048
	}
	switch {
	case strings.HasPrefix(code, "30"), strings.HasPrefix(code, "688"), strings.HasPrefix(code, "689"):
		return 0.195
	case strings.HasPrefix(code, "8"), strings.HasPrefix(code, "4"), strings.HasPrefix(code, "920"):
		return 0.295
	default:
		return 0.095
	}
}

type TradeDetail struct {
	Date   string  `json:"date"`
	Side   string  `json:"side"`
	Price  float64 `json:"price"`
	Shares float64 `json:"shares"`
	Fee    float64 `json:"fee"`
	Amount float64 `json:"amount"`
	PnlPct float64 `json:"pnlPct,omitempty"`
	Reason string  `json:"reason,omitempty"`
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
	CVaR95          float64       `json:"cvar95,omitempty"`
	SampleWarning   string        `json:"sampleWarning,omitempty"`
	Equity          []EquityPoint `json:"equity"`
	TradeDetails    []TradeDetail `json:"tradeDetails,omitempty"`
}

// SimulateLongOnly executes T-day close signals on T+1 open prices to avoid lookahead bias.
// When volume data is present in klines, bars with Volume <= 0 are treated as suspended and do not trade.
func SimulateLongOnly(klines []Kline, signals []string, initialCapital, feeRate, slippage float64) SimResult {
	return SimulateLongOnlyWithOptions(klines, signals, initialCapital, feeRate, slippage, SimOptions{})
}

// SimulateLongOnlyWithOptions extends SimulateLongOnly with board-lot sizing (Q5b),
// limit-up/down unfilled bar filtering (Q5c), and risk-free / short-sample safeguards (Q5d).
func SimulateLongOnlyWithOptions(klines []Kline, signals []string, initialCapital, feeRate, slippage float64, opts SimOptions) SimResult {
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
	tradeDetails := make([]TradeDetail, 0, 16)
	equityVals := make([]float64, 0, n)
	equitySum := 0.0
	lastClose := 0.0
	// FIX 2026-11-22 (Q5a): 使用"上一个有效 bar"的信号，跳过坏 bar 时不再与信号错位。
	pendingSig := "HOLD"
	warmup := opts.WarmupBars
	if warmup < 0 || warmup >= n {
		warmup = 0
	}
	validIdx := 0
	baseCap := initialCapital
	hasBaseCap := false

	for i := 0; i < n; i++ {
		closePx := klines[i].Close
		if closePx <= 0 {
			continue
		}
		prevValidClose := lastClose
		lastClose = closePx

		// Eliminate lookahead bias: signal generated after the previous valid bar close is filled at bar i open.
		sig := pendingSig
		nextSig := strings.ToUpper(strings.TrimSpace(signals[i]))
		if nextSig == "" {
			nextSig = "HOLD"
		}

		execBase := klines[i].Open
		if execBase <= 0 {
			execBase = closePx
		}
		suspended := hasVolumeData && klines[i].Volume <= 0
		limitBlocked := false
		if opts.LimitMovePct > 0 && prevValidClose > 0 {
			chg := (execBase - prevValidClose) / prevValidClose
			oneTick := klines[i].High > 0 && klines[i].Low > 0 && math.Abs(klines[i].High-klines[i].Low) <= 1e-9
			if sig == "BUY" && (chg >= opts.LimitMovePct || (oneTick && chg >= opts.LimitMovePct*0.95)) {
				limitBlocked = true
			} else if sig == "SELL" && (chg <= -opts.LimitMovePct || (oneTick && chg <= -opts.LimitMovePct*0.95)) {
				limitBlocked = true
			}
		}

		if !suspended && !limitBlocked {
			if sig == "BUY" && pos <= 0 && cash > 0 {
				execPrice := execBase * (1 + slippage)
				costPerShare := execPrice * (1 + feeRate)
				if costPerShare > 0 {
					bought := cash / costPerShare
					if opts.LotSize > 1 {
						lots := int(math.Floor(bought / float64(opts.LotSize)))
						bought = float64(lots * opts.LotSize)
					}
					if bought > 0 {
						spent := bought * costPerShare
						pos = bought
						netBuyCost = spent
						totalTradedNotional += bought * execPrice
						cash -= spent
						if cash < 0 {
							cash = 0
						}
						trades++
						tradeDetails = append(tradeDetails, TradeDetail{
							Date:   klines[i].Date,
							Side:   "BUY",
							Price:  round4(execPrice),
							Shares: round2(bought),
							Fee:    round2(bought * execPrice * feeRate),
							Amount: round2(spent),
							Reason: "策略买入信号",
						})
					}
				}
			} else if sig == "SELL" && pos > 0 {
				execPrice := execBase * (1 - slippage)
				sellNotional := pos * execPrice
				netProceeds := sellNotional * (1 - feeRate)
				pnlPct := 0.0
				if netBuyCost > 0 {
					pnlPct = round2((netProceeds/netBuyCost - 1) * 100)
				}
				cash += netProceeds
				roundTrips++
				if netProceeds > netBuyCost {
					winning++
				}
				totalTradedNotional += sellNotional
				tradeDetails = append(tradeDetails, TradeDetail{
					Date:   klines[i].Date,
					Side:   "SELL",
					Price:  round4(execPrice),
					Shares: round2(pos),
					Fee:    round2(sellNotional * feeRate),
					Amount: round2(netProceeds),
					PnlPct: pnlPct,
					Reason: "策略卖出信号",
				})
				pos = 0
				netBuyCost = 0
				trades++
			}
		}
		// Keep unfilled pending SELL active across suspension / limit-down lockouts unless explicitly overridden by BUY.
		if sig == "SELL" && pos > 0 && (suspended || limitBlocked) && nextSig != "BUY" {
			pendingSig = "SELL"
		} else {
			pendingSig = nextSig
		}

		equity := cash + pos*closePx
		if validIdx >= warmup {
			if !hasBaseCap {
				baseCap = equity
				peak = equity
				hasBaseCap = true
			}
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
		}
		validIdx++
		equityCurve = append(equityCurve, EquityPoint{
			Date: klines[i].Date, Equity: round2(equity), Signal: sig,
		})
	}

	finalEquity := cash + pos*lastClose
	if len(equityVals) == 0 {
		finalEquity = initialCapital
	}
	if !hasBaseCap || baseCap <= 0 {
		baseCap = initialCapital
	}
	winRate := 0.0
	if roundTrips > 0 {
		winRate = round2(float64(winning) / float64(roundTrips) * 100)
	}
	returnPct := 0.0
	if baseCap > 0 {
		returnPct = round2((finalEquity/baseCap - 1) * 100)
	}

	cagr := 0.0
	nBars := len(equityVals)
	sampleWarning := ""
	if nBars > 0 && baseCap > 0 {
		if finalEquity <= 0 {
			cagr = -100
		} else if opts.ShortSampleMinDays > 0 && nBars < opts.ShortSampleMinDays {
			// Q5d: 短样本不做年度外推，避免几天收益被放大成失真高年化。
			cagr = returnPct
			sampleWarning = "样本天数较短，年化收益未作外推"
		} else {
			years := float64(nBars) / 252.0
			cagr = (math.Pow(finalEquity/baseCap, 1.0/years) - 1.0) * 100.0
		}
	}

	rfAnnual := opts.RiskFreeRate
	if rfAnnual <= 0 {
		rfAnnual = DefaultRiskFreeRate
	}
	sharpe, sortino := riskAdjustedRatiosWithRF(equityVals, rfAnnual)
	evalRets := dailyReturnsFromEquity(equityVals)
	_, cvar95 := HistoricalVaRCVaR95(evalRets)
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
		CVaR95:          round4(cvar95),
		SampleWarning:   sampleWarning,
		Equity:          equityCurve,
		TradeDetails:    tradeDetails,
	}
}

func dailyReturnsFromEquity(equityVals []float64) []float64 {
	if len(equityVals) < 2 {
		return nil
	}
	rets := make([]float64, 0, len(equityVals)-1)
	for i := 1; i < len(equityVals); i++ {
		if equityVals[i-1] > 0 {
			rets = append(rets, equityVals[i]/equityVals[i-1]-1.0)
		}
	}
	return rets
}

// HistoricalVaRCVaR95 computes 95% daily historical VaR and CVaR (Expected Shortfall)
// as non-negative loss ratios (e.g. 0.0325 = 3.25% expected tail loss), aligned with
// quantfactor and watchlist risk metrics.
func HistoricalVaRCVaR95(rets []float64) (var95, cvar95 float64) {
	clean := make([]float64, 0, len(rets))
	for _, r := range rets {
		if !math.IsNaN(r) && !math.IsInf(r, 0) {
			clean = append(clean, r)
		}
	}
	if len(clean) == 0 {
		return 0, 0
	}
	sort.Float64s(clean)
	tailN := int(math.Ceil(0.05 * float64(len(clean))))
	if tailN < 1 {
		tailN = 1
	}
	if tailN > len(clean) {
		tailN = len(clean)
	}
	var95 = math.Max(0, -clean[tailN-1])
	sum := 0.0
	for _, v := range clean[:tailN] {
		sum += v
	}
	cvar95 = math.Max(0, -sum/float64(tailN))
	return var95, cvar95
}

func riskAdjustedRatiosWithRF(equityVals []float64, riskFreeAnnual float64) (sharpe, sortino float64) {
	if len(equityVals) < 3 {
		return 0, 0
	}
	rfDaily := 0.0
	if riskFreeAnnual > 0 {
		rfDaily = riskFreeAnnual / 252.0
	}
	rets := dailyReturnsFromEquity(equityVals)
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
		if r < rfDaily {
			ex := r - rfDaily
			downSum += ex * ex
		}
	}
	std := math.Sqrt(varSum / float64(m-1))
	if std > 0 {
		sharpe = round4((mean - rfDaily) / std * math.Sqrt(252.0))
	}
	downDev := math.Sqrt(downSum / float64(m))
	if downDev > 0 {
		sortino = round4((mean - rfDaily) / downDev * math.Sqrt(252.0))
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
		lo := i + 1 - factorWindow
		if lo < 0 {
			lo = 0
		}
		res := quantfactor.ComputeCoreFromKlines(fbars[lo:i+1], profile, mergedWeights, market)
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
