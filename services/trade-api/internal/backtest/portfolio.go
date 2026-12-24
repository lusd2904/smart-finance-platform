package backtest

import (
	"fmt"
	"math"
	"sort"
	"strings"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

// PortfolioAssetInput holds one asset's metadata and forward-adjusted daily bars.
type PortfolioAssetInput struct {
	Symbol   string
	Market   string
	Name     string
	Industry string
	LotSize  int
	Bars     []Kline
}

// PortfolioWarmupDays is the leading indicator warmup window excluded from portfolio
// equity curve and performance metrics.
const PortfolioWarmupDays = 20

// PortfolioRequest configures multi-asset portfolio backtest simulation.
type PortfolioRequest struct {
	Days           int     `json:"days"`
	Profile        string  `json:"profile"`
	RebalanceDays  int     `json:"rebalanceDays"`
	InitialCapital float64 `json:"initialCapital"`
	SlippageBps    float64 `json:"slippageBps"`
	RiskFreeRate   float64 `json:"riskFreeRate,omitempty"`
	UseRegime      bool    `json:"useRegime"`
	UseRiskParity  bool    `json:"useRiskParity"`
}

// SlippageSensitivityPoint shows performance under varying baseline slippage bps.
type SlippageSensitivityPoint struct {
	SlippageBps     float64 `json:"slippageBps"`
	ReturnPct       float64 `json:"returnPct"`
	AnnualReturnPct float64 `json:"annualReturnPct"`
	Sharpe          float64 `json:"sharpe"`
	MaxDrawdown     float64 `json:"maxDrawdown"`
	TotalCostPct    float64 `json:"totalCostPct"`
}

// PortfolioEquityPoint represents one day's NAV vs benchmark and exposure state.
type PortfolioEquityPoint struct {
	Date      string  `json:"date"`
	Equity    float64 `json:"equity"`
	Benchmark float64 `json:"benchmark"`
	CashRatio float64 `json:"cashRatio"`
	Regime    string  `json:"regime"`
	Drawdown  float64 `json:"drawdown"`
}

// PortfolioHoldingStat summarizes per-asset ending weight and execution stats.
type PortfolioHoldingStat struct {
	Symbol      string  `json:"symbol"`
	Market      string  `json:"market"`
	Industry    string  `json:"industry"`
	FinalWeight float64 `json:"finalWeight"`
	Trades      int     `json:"trades"`
	AvgSlipBps  float64 `json:"avgSlipBps"`
}

// PortfolioSimResult is the full portfolio backtest output.
type PortfolioSimResult struct {
	OK                 bool                       `json:"ok"`
	Message            string                     `json:"message"`
	Days               int                        `json:"days"`
	Trades             int                        `json:"trades"`
	ReturnPct          float64                    `json:"returnPct"`
	AnnualReturnPct    float64                    `json:"annualReturnPct"`
	BenchmarkReturnPct float64                    `json:"benchmarkReturnPct"`
	FinalEquity        float64                    `json:"finalEquity"`
	MaxDrawdown        float64                    `json:"maxDrawdown"`
	Sharpe             float64                    `json:"sharpe"`
	Sortino            float64                    `json:"sortino"`
	Calmar             float64                    `json:"calmar"`
	Alpha              float64                    `json:"alpha"`
	Beta               *float64                   `json:"beta"`
	InformationRatio   float64                    `json:"informationRatio"`
	AnnualTurnover     float64                    `json:"annualTurnover"`
	CVaR95             float64                    `json:"cvar95,omitempty"`
	TotalCostUSD       float64                    `json:"totalCostUsd"`
	AvgSlippageBps     float64                    `json:"avgSlippageBps"`
	SkippedLimitDays   int                        `json:"skippedLimitDays"`
	SkippedSuspendDays int                        `json:"skippedSuspendDays"`
	EquityCurve        []PortfolioEquityPoint     `json:"equityCurve"`
	Holdings           []PortfolioHoldingStat     `json:"holdings"`
	Sensitivity        []SlippageSensitivityPoint `json:"sensitivity"`
}

func normalizePortfolioReq(req PortfolioRequest) PortfolioRequest {
	if req.Days <= 0 {
		req.Days = 180
	} else if req.Days < 40 {
		req.Days = 40
	} else if req.Days > 1000 {
		req.Days = 1000
	}
	if req.RebalanceDays <= 0 {
		req.RebalanceDays = 5
	} else if req.RebalanceDays > 60 {
		req.RebalanceDays = 60
	}
	if req.InitialCapital <= 0 {
		req.InitialCapital = 100000
	}
	if req.SlippageBps < 0 {
		req.SlippageBps = 0
	} else if req.SlippageBps > 200 {
		req.SlippageBps = 200
	}
	if req.RiskFreeRate <= 0 {
		req.RiskFreeRate = DefaultRiskFreeRate
	}
	return req
}

func portfolioLotSize(market string, custom int) int {
	if custom > 1 {
		return custom
	}
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "CN", "HK":
		return 100
	default:
		return 1
	}
}

func tradeFeeForMarket(market, side string, notional float64) float64 {
	if notional <= 0 {
		return 0
	}
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "CN":
		fee := math.Max(5.0, notional*0.00025)
		if strings.EqualFold(side, "SELL") {
			fee += notional * 0.0005 // A股卖出印花税 0.05%
		}
		return fee
	case "HK":
		// 港股双边印花税 0.1% + 佣金 0.03%（最低15）
		return math.Max(15.0, notional*0.0003) + notional*0.001
	default:
		return math.Max(1.0, notional*0.0001)
	}
}

func impactSlippageBps(baseBps, notional, barTurnover float64) float64 {
	if notional <= 0 {
		return baseBps
	}
	if barTurnover < 1.0 {
		barTurnover = math.Max(notional*20, 1.0)
	}
	impact := 100.0 * math.Sqrt(notional/barTurnover)
	if impact > 50.0 {
		impact = 50.0
	}
	return baseBps + impact
}

// SimulatePortfolio executes a leak-free multi-asset portfolio backtest (T close -> T+1 open),
// modeling suspensions, limit-up/down locks, lot sizes, stamp duty, market-impact slippage,
// Regime scaling, Risk Parity weights, benchmark attribution, and 4-point slippage sensitivity.
func SimulatePortfolio(assets []PortfolioAssetInput, benchmark []Kline, req PortfolioRequest) PortfolioSimResult {
	req = normalizePortfolioReq(req)
	if len(assets) == 0 {
		return PortfolioSimResult{OK: false, Message: "组合标的不能为空"}
	}

	res := runPortfolioOnce(assets, benchmark, req)
	if !res.OK {
		return res
	}

	bpsLevels := []float64{0, 5, 15, 30}
	sens := make([]SlippageSensitivityPoint, 0, len(bpsLevels))
	for _, bps := range bpsLevels {
		rCopy := req
		rCopy.SlippageBps = bps
		sim := runPortfolioOnce(assets, benchmark, rCopy)
		costPct := 0.0
		if req.InitialCapital > 0 {
			costPct = round4(sim.TotalCostUSD / req.InitialCapital * 100)
		}
		sens = append(sens, SlippageSensitivityPoint{
			SlippageBps:     bps,
			ReturnPct:       sim.ReturnPct,
			AnnualReturnPct: sim.AnnualReturnPct,
			Sharpe:          sim.Sharpe,
			MaxDrawdown:     sim.MaxDrawdown,
			TotalCostPct:    costPct,
		})
	}
	res.Sensitivity = sens
	return res
}

func runPortfolioOnce(assets []PortfolioAssetInput, benchmark []Kline, req PortfolioRequest) PortfolioSimResult {
	dateSet := map[string]struct{}{}
	barByAssetDate := make([]map[string]Kline, len(assets))
	for i, a := range assets {
		m := make(map[string]Kline, len(a.Bars))
		for _, b := range a.Bars {
			if b.Date == "" || b.Close <= 0 {
				continue
			}
			m[b.Date] = b
			dateSet[b.Date] = struct{}{}
		}
		barByAssetDate[i] = m
	}
	if len(dateSet) < 30 {
		return PortfolioSimResult{OK: false, Message: "组合标的可用历史日线不足 30 个交易日"}
	}

	dates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)

	warmup := PortfolioWarmupDays
	if len(dates) > req.Days+warmup {
		dates = dates[len(dates)-(req.Days+warmup):]
	}
	benchMap := make(map[string]Kline, len(benchmark))
	for _, b := range benchmark {
		if b.Date != "" && b.Close > 0 {
			benchMap[b.Date] = b
		}
	}

	// 前向预填每个资产截至窗口前为止的最新收盘历史切片（严格按时间步追加，杜绝未来函数）
	nAssets := len(assets)
	shares := make([]int, nAssets)
	lastClose := make([]float64, nAssets)
	prevClose := make([]float64, nAssets)
	histCloses := make([][]float64, nAssets)
	histRets := make([][]float64, nAssets)
	assetTrades := make([]int, nAssets)
	assetSlipSum := make([]float64, nAssets)
	assetSlipCnt := make([]int, nAssets)

	// 窗口开始前先预置历史收盘价，只取 window[0] 严格之前的 K 线作预热
	startDate := dates[0]
	for i, a := range assets {
		sorted := make([]Kline, 0, len(a.Bars))
		for _, b := range a.Bars {
			if b.Date != "" && b.Date < startDate && b.Close > 0 {
				sorted = append(sorted, b)
			}
		}
		sort.Slice(sorted, func(x, y int) bool { return sorted[x].Date < sorted[y].Date })
		if len(sorted) > 70 {
			sorted = sorted[len(sorted)-70:]
		}
		for idx, b := range sorted {
			histCloses[i] = append(histCloses[i], b.Close)
			if idx > 0 && sorted[idx-1].Close > 0 {
				histRets[i] = append(histRets[i], b.Close/sorted[idx-1].Close-1.0)
			}
			lastClose[i] = b.Close
			prevClose[i] = b.Close
		}
	}

	benchHist := make([]float64, 0, len(dates)+70)
	for _, b := range benchmark {
		if b.Date != "" && b.Date < startDate && b.Close > 0 {
			benchHist = append(benchHist, b.Close)
		}
	}

	cash := req.InitialCapital
	peakEquity := req.InitialCapital
	maxDD := 0.0
	pendingWeights := make(map[int]float64)
	hasPending := false

	totalTrades := 0
	totalCost := 0.0
	totalNotional := 0.0
	totalSlipWeighted := 0.0
	skippedLimit := 0
	skippedSuspend := 0

	evalCap := len(dates) - warmup
	if evalCap < 0 {
		evalCap = 0
	}
	equityCurve := make([]PortfolioEquityPoint, 0, evalCap)
	portRets := make([]float64, 0, evalCap)
	benchRets := make([]float64, 0, evalCap)
	benchValid := make([]bool, 0, evalCap)
	equitySum := 0.0
	prevEquity := req.InitialCapital
	prevBench := 0.0
	benchStartVal := 0.0
	hasBenchData := false

	for t, d := range dates {
		// 1) T+1 Open 执行昨天收盘后生成的新目标权重
		if hasPending && t > 0 {
			// 先估值今日开盘前组合净值（停牌标的沿用昨日收盘价）
			estEquity := cash
			for i := range assets {
				px := lastClose[i]
				if b, ok := barByAssetDate[i][d]; ok && b.Open > 0 {
					px = b.Open
				}
				if shares[i] > 0 && px > 0 {
					estEquity += float64(shares[i]) * px
				}
			}

			// 计算每个资产的目标股数与差额
			type orderPlan struct {
				idx         int
				deltaShares int
				bar         Kline
				limitPct    float64
			}
			sells := make([]orderPlan, 0, nAssets)
			buys := make([]orderPlan, 0, nAssets)

			for i, a := range assets {
				b, tradedToday := barByAssetDate[i][d]
				if !tradedToday || b.Open <= 0 || b.Close <= 0 {
					if pendingWeights[i] > 0 || shares[i] > 0 {
						skippedSuspend++
					}
					continue
				}
				targetVal := estEquity * pendingWeights[i]
				lot := portfolioLotSize(a.Market, a.LotSize)
				targetShares := int(math.Floor(targetVal/b.Open/float64(lot))) * lot
				delta := targetShares - shares[i]
				if delta == 0 {
					continue
				}
				lp := LimitMovePctForSymbol(a.Market, a.Symbol, a.Name)
				if delta < 0 {
					sells = append(sells, orderPlan{idx: i, deltaShares: delta, bar: b, limitPct: lp})
				} else {
					buys = append(buys, orderPlan{idx: i, deltaShares: delta, bar: b, limitPct: lp})
				}
			}

			// 先卖后买释放现金
			for _, sp := range sells {
				pc := prevClose[sp.idx]
				if sp.limitPct > 0 && pc > 0 {
					limDn := pc * (1.0 - sp.limitPct + 0.0015)
					if sp.bar.Open <= limDn && sp.bar.High <= limDn {
						skippedLimit++
						continue
					}
				}
				qty := -sp.deltaShares
				if qty > shares[sp.idx] {
					qty = shares[sp.idx]
				}
				if qty <= 0 {
					continue
				}
				rawNotional := float64(qty) * sp.bar.Open
				barTurn := sp.bar.Close * sp.bar.Volume
				slipBps := impactSlippageBps(req.SlippageBps, rawNotional, barTurn)
				fillPx := sp.bar.Open * (1.0 - slipBps/10000.0)
				notional := float64(qty) * fillPx
				fee := tradeFeeForMarket(assets[sp.idx].Market, "SELL", notional)
				cash += notional - fee
				shares[sp.idx] -= qty
				totalTrades++
				assetTrades[sp.idx]++
				totalCost += fee + (rawNotional - notional)
				totalNotional += rawNotional
				totalSlipWeighted += slipBps * rawNotional
				assetSlipSum[sp.idx] += slipBps
				assetSlipCnt[sp.idx]++
			}

			for _, bp := range buys {
				pc := prevClose[bp.idx]
				if bp.limitPct > 0 && pc > 0 {
					limUp := pc * (1.0 + bp.limitPct - 0.0015)
					if bp.bar.Open >= limUp && bp.bar.Low >= limUp {
						skippedLimit++
						continue
					}
				}
				lot := portfolioLotSize(assets[bp.idx].Market, assets[bp.idx].LotSize)
				qty := bp.deltaShares
				barTurn := bp.bar.Close * bp.bar.Volume
				estSlip := impactSlippageBps(req.SlippageBps, float64(qty)*bp.bar.Open, barTurn)
				estFill := bp.bar.Open * (1.0 + estSlip/10000.0)
				estFee := tradeFeeForMarket(assets[bp.idx].Market, "BUY", float64(qty)*estFill)
				if float64(qty)*estFill+estFee > cash {
					maxQty := int(math.Floor((cash*0.995)/(estFill*float64(lot)))) * lot
					qty = maxQty
				}
				if qty <= 0 {
					continue
				}
				rawNotional := float64(qty) * bp.bar.Open
				slipBps := impactSlippageBps(req.SlippageBps, rawNotional, barTurn)
				fillPx := bp.bar.Open * (1.0 + slipBps/10000.0)
				notional := float64(qty) * fillPx
				fee := tradeFeeForMarket(assets[bp.idx].Market, "BUY", notional)
				if notional+fee > cash {
					continue
				}
				cash -= notional + fee
				shares[bp.idx] += qty
				totalTrades++
				assetTrades[bp.idx]++
				totalCost += fee + (notional - rawNotional)
				totalNotional += rawNotional
				totalSlipWeighted += slipBps * rawNotional
				assetSlipSum[bp.idx] += slipBps
				assetSlipCnt[bp.idx]++
			}
			hasPending = false
		}

		// 2) T 日收盘盯市 + 追加截至 T 日为止的历史（严防未来函数）
		posVal := 0.0
		for i := range assets {
			if b, ok := barByAssetDate[i][d]; ok && b.Close > 0 {
				if lastClose[i] > 0 {
					histRets[i] = append(histRets[i], b.Close/lastClose[i]-1.0)
				}
				histCloses[i] = append(histCloses[i], b.Close)
				if len(histCloses[i]) > 90 {
					histCloses[i] = histCloses[i][len(histCloses[i])-90:]
				}
				if len(histRets[i]) > 60 {
					histRets[i] = histRets[i][len(histRets[i])-60:]
				}
				prevClose[i] = b.Close
				lastClose[i] = b.Close
			}
			if shares[i] > 0 && lastClose[i] > 0 {
				posVal += float64(shares[i]) * lastClose[i]
			}
		}

		benchToday := false
		if bb, ok := benchMap[d]; ok && bb.Close > 0 {
			benchToday = true
			benchHist = append(benchHist, bb.Close)
			if len(benchHist) > 120 {
				benchHist = benchHist[len(benchHist)-120:]
			}
		}
		curBench := prevBench
		if len(benchHist) > 0 {
			curBench = benchHist[len(benchHist)-1]
		}

		// 前 20 日预热期仅积累因子/波动率历史，不计入收益曲线、回撤和绩效指标。
		if t < warmup {
			prevBench = curBench
			continue
		}

		equity := cash + posVal
		if t == warmup {
			peakEquity = equity
			maxDD = 0.0
			if curBench > 0 {
				benchStartVal = curBench
			}
		}
		if benchToday {
			hasBenchData = true
			if benchStartVal <= 0 && curBench > 0 {
				benchStartVal = curBench
			}
		}

		if equity > peakEquity {
			peakEquity = equity
		}
		dd := 0.0
		if peakEquity > 0 {
			dd = equity/peakEquity - 1.0
		}
		if dd < maxDD {
			maxDD = dd
		}

		benchEquity := req.InitialCapital
		if benchStartVal > 0 && curBench > 0 {
			benchEquity = req.InitialCapital * (curBench / benchStartVal)
		}

		if t > warmup && prevEquity > 0 {
			portRets = append(portRets, equity/prevEquity-1.0)
			if benchToday && prevBench > 0 && curBench > 0 {
				benchRets = append(benchRets, curBench/prevBench-1.0)
				benchValid = append(benchValid, true)
			} else {
				benchRets = append(benchRets, 0)
				benchValid = append(benchValid, false)
			}
		}
		prevEquity = equity
		prevBench = curBench
		equitySum += equity

		// 3) 市场 Regime 识别（默认全市场均价序列兜底）与换仓日生成 T+1 目标权重
		regimeLabel := string(factor.RegimeLowVolTrend)
		expMult := 1.0
		if req.UseRegime {
			idxSeries := benchHist
			if len(idxSeries) < 25 {
				idxSeries = syntheticEqualIndex(histCloses)
			}
			if len(idxSeries) >= 20 {
				reg := factor.DetectRegime(factor.RegimeInput{IndexCloses: idxSeries})
				regimeLabel = string(reg.Regime)
				if reg.ExposureMultiplier > 0 && reg.ExposureMultiplier <= 1.0 {
					expMult = reg.ExposureMultiplier
				}
			}
		}

		cashRatio := 1.0
		if equity > 0 {
			cashRatio = cash / equity
		}
		equityCurve = append(equityCurve, PortfolioEquityPoint{
			Date:      d,
			Equity:    round2(equity),
			Benchmark: round2(benchEquity),
			CashRatio: round4(cashRatio),
			Regime:    regimeLabel,
			Drawdown:  round4(dd * 100),
		})

		// 每个调仓周期或首日准备下一交易日权重
		if (t-warmup)%req.RebalanceDays == 0 {
			nextW := computeTargetPortfolioWeights(assets, histCloses, histRets, expMult, req.UseRiskParity)
			if len(nextW) > 0 {
				pendingWeights = nextW
				hasPending = true
			}
		}
	}

	if len(equityCurve) == 0 {
		return PortfolioSimResult{OK: false, Message: "剔除预热期后可用交易日不足"}
	}

	nDays := len(equityCurve)
	startEq := equityCurve[0].Equity
	if startEq <= 0 {
		startEq = req.InitialCapital
	}
	finalEq := equityCurve[nDays-1].Equity
	retPct := round4((finalEq/startEq - 1.0) * 100)
	annRet := 0.0
	if nDays > 1 && finalEq > 0 {
		annRet = round4((math.Pow(finalEq/startEq, 252.0/float64(nDays)) - 1.0) * 100)
	}
	benchRet := 0.0
	if hasBenchData && req.InitialCapital > 0 {
		benchRet = round4((equityCurve[nDays-1].Benchmark/req.InitialCapital - 1.0) * 100)
	}

	sharpe, sortino, alpha, beta, infoRatio := computePortfolioStats(portRets, benchRets, benchValid, req.RiskFreeRate)
	_, cvar95 := HistoricalVaRCVaR95(portRets)
	mddPct := round4(math.Abs(maxDD) * 100)
	calmar := 0.0
	if mddPct > 0.01 {
		calmar = round4(annRet / mddPct)
	}
	annTurnover := 0.0
	if nDays > 0 && equitySum > 0 {
		avgEquity := equitySum / float64(nDays)
		if avgEquity > 0 {
			annTurnover = round4((totalNotional / avgEquity) * (252.0 / float64(nDays)))
		}
	}
	avgSlip := 0.0
	if totalNotional > 0 {
		avgSlip = round4(totalSlipWeighted / totalNotional)
	}

	holdings := make([]PortfolioHoldingStat, 0, nAssets)
	for i, a := range assets {
		fw := 0.0
		if finalEq > 0 && shares[i] > 0 && lastClose[i] > 0 {
			fw = round4((float64(shares[i]) * lastClose[i]) / finalEq)
		}
		avgS := 0.0
		if assetSlipCnt[i] > 0 {
			avgS = round4(assetSlipSum[i] / float64(assetSlipCnt[i]))
		}
		holdings = append(holdings, PortfolioHoldingStat{
			Symbol:      a.Symbol,
			Market:      a.Market,
			Industry:    a.Industry,
			FinalWeight: fw,
			Trades:      assetTrades[i],
			AvgSlipBps:  avgS,
		})
	}

	msg := fmt.Sprintf("组合回测 %d 交易日 / %d 标的：总收益 %.2f%%，基准 %.2f%%，Sharpe %.2f，MaxDD %.2f%%",
		nDays, nAssets, retPct, benchRet, sharpe, mddPct)

	return PortfolioSimResult{
		OK:                 true,
		Message:            msg,
		Days:               nDays,
		Trades:             totalTrades,
		ReturnPct:          retPct,
		AnnualReturnPct:    annRet,
		BenchmarkReturnPct: benchRet,
		FinalEquity:        round2(finalEq),
		MaxDrawdown:        mddPct,
		Sharpe:             sharpe,
		Sortino:            sortino,
		Calmar:             calmar,
		Alpha:              alpha,
		Beta:               beta,
		InformationRatio:   infoRatio,
		AnnualTurnover:     annTurnover,
		CVaR95:             round4(cvar95),
		TotalCostUSD:       round2(totalCost),
		AvgSlippageBps:     avgSlip,
		SkippedLimitDays:   skippedLimit,
		SkippedSuspendDays: skippedSuspend,
		EquityCurve:        equityCurve,
		Holdings:           holdings,
	}
}

func syntheticEqualIndex(histCloses [][]float64) []float64 {
	minLen := 1000
	valid := 0
	for _, cs := range histCloses {
		if len(cs) >= 20 {
			valid++
			if len(cs) < minLen {
				minLen = len(cs)
			}
		}
	}
	if valid == 0 || minLen < 20 {
		return nil
	}
	out := make([]float64, minLen)
	for _, cs := range histCloses {
		if len(cs) < minLen {
			continue
		}
		tail := cs[len(cs)-minLen:]
		base := tail[0]
		if base <= 0 {
			continue
		}
		for i := 0; i < minLen; i++ {
			out[i] += tail[i] / base * 100.0
		}
	}
	return out
}

func computeTargetPortfolioWeights(assets []PortfolioAssetInput, histCloses [][]float64, histRets [][]float64, grossExposure float64, useRP bool) map[int]float64 {
	idxMap := make(map[string]int, len(assets))
	cands := make([]factor.PortfolioCandidate, 0, len(assets))
	for i, a := range assets {
		cs := histCloses[i]
		if len(cs) < 15 {
			continue
		}
		last := cs[len(cs)-1]
		prev20 := cs[0]
		if len(cs) > 20 {
			prev20 = cs[len(cs)-21]
		}
		mom20 := (last - prev20) / math.Max(prev20, 1e-6)
		// MA20 趋势信号
		sum20, cnt20 := 0.0, 0
		start := len(cs) - 20
		if start < 0 {
			start = 0
		}
		for k := start; k < len(cs); k++ {
			sum20 += cs[k]
			cnt20++
		}
		ma20 := sum20 / float64(cnt20)
		trendScore := 50.0 + mom20*150.0
		if last > ma20 {
			trendScore += 15.0
		} else {
			trendScore -= 10.0
		}
		idxMap[a.Symbol] = i
		cands = append(cands, factor.PortfolioCandidate{
			Symbol:   a.Symbol,
			Market:   a.Market,
			Industry: a.Industry,
			Score:    trendScore,
			Returns:  histRets[i],
		})
	}
	if len(cands) == 0 {
		return nil
	}
	out := make(map[int]float64, len(assets))
	if !useRP {
		w := grossExposure / float64(len(cands))
		for _, c := range cands {
			if idx, ok := idxMap[c.Symbol]; ok {
				out[idx] = w
			}
		}
		return out
	}

	pRes := factor.ConstructPortfolio(cands, factor.PortfolioOptions{
		MaxPicks:          len(cands),
		CorrThreshold:     0.75,
		MaxIndustryCount:  4,
		MaxIndustryWeight: 0.40,
		MinSingleWeight:   0.04,
		MaxSingleWeight:   0.35,
		GrossExposure:     grossExposure,
	})
	for _, al := range pRes.Allocations {
		if idx, ok := idxMap[al.Symbol]; ok {
			out[idx] = al.TargetWeight
		}
	}
	return out
}

func computePortfolioStats(portRets, benchRets []float64, benchValid []bool, riskFreeAnnual float64) (sharpe, sortino, alpha float64, beta *float64, ir float64) {
	n := len(portRets)
	if n < 5 {
		return 0, 0, 0, nil, 0
	}
	if riskFreeAnnual <= 0 {
		riskFreeAnnual = DefaultRiskFreeRate
	}
	rfDaily := riskFreeAnnual / 252.0

	meanP := 0.0
	for i := 0; i < n; i++ {
		meanP += portRets[i]
	}
	meanP /= float64(n)

	var sumSqP, sumSqDown float64
	for i := 0; i < n; i++ {
		dp := portRets[i] - meanP
		sumSqP += dp * dp
		if portRets[i] < rfDaily {
			ex := portRets[i] - rfDaily
			sumSqDown += ex * ex
		}
	}

	volP := math.Sqrt(sumSqP / float64(n-1))
	if volP > 1e-12 {
		sharpe = round4(((meanP - rfDaily) / volP) * math.Sqrt(252.0))
	}
	downDev := math.Sqrt(sumSqDown / float64(n))
	if downDev > 1e-12 {
		sortino = round4(((meanP - rfDaily) / downDev) * math.Sqrt(252.0))
	}

	// Only compute Beta / Alpha / IR when valid benchmark returns exist.
	alignedP := make([]float64, 0, n)
	alignedB := make([]float64, 0, n)
	for i := 0; i < n && i < len(benchRets); i++ {
		if len(benchValid) == 0 || (i < len(benchValid) && benchValid[i]) {
			alignedP = append(alignedP, portRets[i])
			alignedB = append(alignedB, benchRets[i])
		}
	}
	nb := len(alignedB)
	if nb < 5 {
		return sharpe, sortino, 0, nil, 0
	}
	meanAP, meanAB := 0.0, 0.0
	for i := 0; i < nb; i++ {
		meanAP += alignedP[i]
		meanAB += alignedB[i]
	}
	meanAP /= float64(nb)
	meanAB /= float64(nb)

	var sumSqB, covPB, sumEx float64
	for i := 0; i < nb; i++ {
		dp := alignedP[i] - meanAP
		db := alignedB[i] - meanAB
		sumSqB += db * db
		covPB += dp * db
		sumEx += alignedP[i] - alignedB[i]
	}
	if sumSqB <= 1e-12 {
		return sharpe, sortino, 0, nil, 0
	}
	bVal := round4(covPB / sumSqB)
	beta = &bVal
	alpha = round4((((meanAP - rfDaily) - bVal*(meanAB-rfDaily)) * 252.0) * 100)
	meanEx := sumEx / float64(nb)
	varEx := 0.0
	for i := 0; i < nb; i++ {
		d := (alignedP[i] - alignedB[i]) - meanEx
		varEx += d * d
	}
	te := math.Sqrt(varEx / float64(nb-1))
	if te > 1e-12 {
		ir = round4((meanEx / te) * math.Sqrt(252.0))
	}
	return sharpe, sortino, alpha, beta, ir
}
