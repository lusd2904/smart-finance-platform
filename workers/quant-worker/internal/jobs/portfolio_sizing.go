package jobs

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

// PortfolioRiskResult summarizes Regime + Correlation + Industry Cap + Risk Parity overlay decisions.
type PortfolioRiskResult struct {
	Applied            bool
	Regime             factor.RegimeState
	ExposureMultiplier float64
	FilteredCands      []map[string]interface{}
	Skipped            []map[string]string
	Summary            map[string]interface{}
}

type portfolioRiskHook interface {
	LoadIndustriesByMarket(ctx context.Context, market string, symbols []string) map[string]string
	LoadDailyBars(ctx context.Context, market, symbol string, limit int) ([]factor.Bar, error)
}

func (r *Repo) portfolioHook() portfolioRiskHook {
	if r != nil && r.mock != nil {
		if h, ok := r.mock.(portfolioRiskHook); ok {
			return h
		}
	}
	return nil
}

// LoadIndustriesByMarket reads symbol industries from market_symbol_industry; unknown symbols are absent (never misblocked).
func (r *Repo) LoadIndustriesByMarket(ctx context.Context, market string, symbols []string) map[string]string {
	if h := r.portfolioHook(); h != nil {
		return h.LoadIndustriesByMarket(ctx, market, symbols)
	}
	out := map[string]string{}
	if r == nil || r.DB == nil || len(symbols) == 0 {
		return out
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	holders := strings.TrimSuffix(strings.Repeat("?,", len(symbols)), ",")
	args := make([]interface{}, 0, len(symbols)+1)
	args = append(args, mkt)
	for _, s := range symbols {
		args = append(args, strings.TrimSpace(s))
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT symbol, IFNULL(industry, '')
FROM market_symbol_industry
WHERE market = ? AND symbol IN (`+holders+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym, ind string
		if rows.Scan(&sym, &ind) == nil {
			ind = strings.TrimSpace(ind)
			if sym != "" && ind != "" {
				out[strings.ToUpper(strings.TrimSpace(sym))] = ind
			}
		}
	}
	return out
}

func trailingReturnsFromBars(bars []factor.Bar) []float64 {
	if len(bars) < 2 {
		return nil
	}
	start := len(bars) - 61
	if start < 0 {
		start = 0
	}
	sub := bars[start:]
	rets := make([]float64, 0, len(sub)-1)
	for i := 1; i < len(sub); i++ {
		if sub[i-1].Close > 0 && sub[i].Close > 0 {
			rets = append(rets, sub[i].Close/sub[i-1].Close-1.0)
		}
	}
	return rets
}

func datedReturnsFromBars(bars []factor.Bar) []factor.DatedReturn {
	if len(bars) < 2 {
		return nil
	}
	start := len(bars) - 61
	if start < 0 {
		start = 0
	}
	out := make([]factor.DatedReturn, 0, len(bars)-start-1)
	for i := start + 1; i < len(bars); i++ {
		if bars[i-1].Close > 0 && bars[i].Close > 0 {
			out = append(out, factor.DatedReturn{Date: bars[i].Date, Ret: bars[i].Close/bars[i-1].Close - 1})
		}
	}
	return out
}

func extractScore(opp map[string]interface{}) float64 {
	if value, ok := opp["score"].(float64); ok {
		return value
	}
	if score, ok := opp["score"].(map[string]interface{}); ok {
		if value, ok := score["total"].(float64); ok {
			return value
		}
	}
	return 0
}

func pearsonTailCorr(a, b []float64) (float64, bool) {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 15 {
		return 0, false
	}
	sa := a[len(a)-n:]
	sb := b[len(b)-n:]
	var ma, mb float64
	for i := 0; i < n; i++ {
		ma += sa[i]
		mb += sb[i]
	}
	ma /= float64(n)
	mb /= float64(n)
	var num, da, db float64
	for i := 0; i < n; i++ {
		xa := sa[i] - ma
		xb := sb[i] - mb
		num += xa * xb
		da += xa * xa
		db += xb * xb
	}
	den := math.Sqrt(da * db)
	if den <= 1e-12 {
		return 0, false
	}
	return num / den, true
}

// ApplyPortfolioRiskOverlay applies market regime scaling, corr>0.75 deduplication,
// real industry exposure caps (<=35%), and Risk Parity budget caps to BUY candidates.
// Returns Applied=false without changing candidates when neither real DB nor portfolioRiskHook is present.
func ApplyPortfolioRiskOverlay(
	ctx context.Context,
	repo *Repo,
	cands []map[string]interface{},
	positions []tradeexec.Position,
	netAssets, availableCash, totalMV float64,
	fx tradeexec.FxRates,
	maxBuySymbols int,
) PortfolioRiskResult {
	out := PortfolioRiskResult{
		Applied:            false,
		ExposureMultiplier: 1.0,
		FilteredCands:      cands,
	}
	if repo == nil || (repo.DB == nil && repo.portfolioHook() == nil) || len(cands) == 0 {
		return out
	}

	// 分离 SELL（不拦截卖出）与 BUY 候选，同时收集各市场股票代码
	sellCands := make([]map[string]interface{}, 0)
	buyCands := make([]map[string]interface{}, 0, len(cands))
	symsByMkt := map[string][]string{}
	addMktSym := func(mkt, sym string) {
		m := strings.ToUpper(strings.TrimSpace(mkt))
		if m == "" {
			m = "US"
		}
		s := strings.TrimSpace(sym)
		if s == "" {
			return
		}
		symsByMkt[m] = append(symsByMkt[m], s)
	}
	for _, opp := range cands {
		side := strings.ToUpper(strings.TrimSpace(fmt.Sprint(opp["signal"])))
		if side != "BUY" {
			sellCands = append(sellCands, opp)
			continue
		}
		buyCands = append(buyCands, opp)
		addMktSym(fmt.Sprint(opp["market"]), fmt.Sprint(opp["symbol"]))
	}
	if len(buyCands) == 0 {
		return out
	}
	sort.SliceStable(buyCands, func(i, j int) bool {
		si, sj := extractScore(buyCands[i]), extractScore(buyCands[j])
		if si != sj {
			return si > sj
		}
		mi, mj := strings.ToUpper(strings.TrimSpace(fmt.Sprint(buyCands[i]["market"]))), strings.ToUpper(strings.TrimSpace(fmt.Sprint(buyCands[j]["market"])))
		if mi != mj {
			return mi < mj
		}
		return strings.ToUpper(strings.TrimSpace(fmt.Sprint(buyCands[i]["symbol"]))) < strings.ToUpper(strings.TrimSpace(fmt.Sprint(buyCands[j]["symbol"])))
	})

	// 汇总当前持仓行业敞口与近 60 日收益率
	heldSyms := make([]struct {
		sym string
		mkt string
		mv  float64
	}, 0, len(positions))
	for _, p := range positions {
		q := tradeexec.PositionQuantity(&p)
		if q <= 0 {
			continue
		}
		sym, mkt := tradeexec.ParseSymbolMarket(p.Symbol, "US")
		mvUSD := tradeexec.ExistingPositionMarketValue(&p, p.LastPrice, &fx)
		addMktSym(mkt, sym)
		heldSyms = append(heldSyms, struct {
			sym string
			mkt string
			mv  float64
		}{sym: sym, mkt: mkt, mv: mvUSD})
	}

	// 加载行业映射
	indByKey := map[string]string{}
	for mkt, syms := range symsByMkt {
		mInd := repo.LoadIndustriesByMarket(ctx, mkt, syms)
		for k, v := range mInd {
			indByKey[mkt+":"+strings.ToUpper(k)] = v
		}
	}

	indHeldMV := map[string]float64{}
	heldRets := map[string][]float64{}
	for _, h := range heldSyms {
		key := h.mkt + ":" + strings.ToUpper(h.sym)
		if ind := indByKey[key]; ind != "" {
			indHeldMV[ind] += h.mv
		}
		if bars, err := repo.LoadDailyBars(ctx, h.mkt, h.sym, 70); err == nil && len(bars) >= 16 {
			heldRets[h.mkt+":"+strings.ToUpper(h.sym)] = trailingReturnsFromBars(bars)
		}
	}

	// 检测市场 Regime（按主市场指数日 K）
	primaryMkt := strings.ToUpper(strings.TrimSpace(fmt.Sprint(buyCands[0]["market"])))
	if primaryMkt == "" {
		primaryMkt = "US"
	}
	idxMap := map[string][]string{
		"US": {"^GSPC", "^IXIC"},
		"HK": {"^HSI"},
		"CN": {"000300.SH", "000001.SH"},
	}
	var idxCloses []float64
	for _, idxSym := range idxMap[primaryMkt] {
		if bars, err := repo.LoadDailyBars(ctx, primaryMkt, idxSym, 140); err == nil && len(bars) >= 25 {
			for _, b := range bars {
				if b.Close > 0 {
					idxCloses = append(idxCloses, b.Close)
				}
			}
			if len(idxCloses) >= 25 {
				break
			}
		}
	}
	var regime factor.RegimeState
	expMult := 1.0
	hasRegimeData := len(idxCloses) >= 25
	if hasRegimeData {
		regime = factor.DetectRegime(factor.RegimeInput{IndexCloses: idxCloses})
		if regime.ExposureMultiplier > 0 && regime.ExposureMultiplier <= 1.0 {
			expMult = regime.ExposureMultiplier
		}
	}

	// 逐个拉取 BUY 候选 K 线与过滤高相关/超行业上限标的
	refEquity := math.Max(netAssets, totalMV)
	if refEquity <= 0 {
		refEquity = 100000
	}
	indCapUSD := refEquity * 0.35

	candRets := map[string][]float64{}
	candDatedRets := map[string][]factor.DatedReturn{}
	hasAnyBars := false
	for _, opp := range buyCands {
		sym := strings.TrimSpace(fmt.Sprint(opp["symbol"]))
		mkt := strings.ToUpper(strings.TrimSpace(fmt.Sprint(opp["market"])))
		if mkt == "" {
			mkt = "US"
		}
		if bars, err := repo.LoadDailyBars(ctx, mkt, sym, 70); err == nil && len(bars) >= 16 {
			key := mkt + ":" + strings.ToUpper(sym)
			candRets[key] = trailingReturnsFromBars(bars)
			candDatedRets[key] = datedReturnsFromBars(bars)
			hasAnyBars = true
		}
	}
	if !hasRegimeData && !hasAnyBars && len(indByKey) == 0 {
		return out
	}

	const corrLimit = 0.75
	keptBuys := make([]map[string]interface{}, 0, len(buyCands))
	keptRets := map[string][]float64{}
	pCands := make([]factor.PortfolioCandidate, 0, len(buyCands))
	skipped := make([]map[string]string, 0)

	for _, opp := range buyCands {
		sym := strings.TrimSpace(fmt.Sprint(opp["symbol"]))
		mkt := strings.ToUpper(strings.TrimSpace(fmt.Sprint(opp["market"])))
		if mkt == "" {
			mkt = "US"
		}
		ind := indByKey[mkt+":"+strings.ToUpper(sym)]

		// 1) 真实行业敞口上限校验（行业未知不误杀）
		if ind != "" && indHeldMV[ind] >= indCapUSD {
			skipped = append(skipped, map[string]string{
				"symbol": sym,
				"reason": fmt.Sprintf("行业 %s 现有持仓敞口 $%.0f 已达总资产 35%% 上限 ($%.0f)", ind, indHeldMV[ind], indCapUSD),
			})
			continue
		}

		// 2) 相关性去重（与现有持仓 + 已保留候选比较，corr > 0.75 去重跳过）
		key := mkt + ":" + strings.ToUpper(sym)
		rets := candRets[key]
		dupWith := ""
		dupCorr := 0.0
		for hSym, hr := range heldRets {
			if c, ok := pearsonTailCorr(rets, hr); ok && c > corrLimit {
				dupWith = hSym
				dupCorr = c
				break
			}
		}
		if dupWith == "" {
			for kSym, kr := range keptRets {
				if c, ok := pearsonTailCorr(rets, kr); ok && c > corrLimit {
					dupWith = kSym
					dupCorr = c
					break
				}
			}
		}
		if dupWith != "" {
			skipped = append(skipped, map[string]string{
				"symbol": sym,
				"reason": fmt.Sprintf("与 %s 近60日收益率相关性 %.2f (>%.2f)，相关性去重跳过", dupWith, dupCorr, corrLimit),
			})
			continue
		}

		keptRets[key] = rets
		keptBuys = append(keptBuys, opp)
		scoreVal := extractScore(opp)
		if scoreVal <= 0 {
			conf, _ := opp["confidence"].(int)
			scoreVal = float64(conf)
		}
		maxWeight, _ := opp["maxWeight"].(float64)
		pCands = append(pCands, factor.PortfolioCandidate{
			Symbol:       key,
			Market:       mkt,
			Industry:     ind,
			Score:        scoreVal,
			Returns:      rets,
			DatedReturns: candDatedRets[key],
			MaxWeight:    maxWeight,
		})
	}

	if maxBuySymbols <= 0 {
		maxBuySymbols = len(pCands)
	}
	priorHoldings := map[string]float64{}
	if netAssets > 0 {
		for _, p := range positions {
			if tradeexec.PositionQuantity(&p) <= 0 {
				continue
			}
			sym, mkt := tradeexec.ParseSymbolMarket(p.Symbol, "US")
			mv := tradeexec.ExistingPositionMarketValue(&p, p.LastPrice, &fx)
			if mv > 0 {
				priorHoldings[mkt+":"+strings.ToUpper(sym)] += mv / netAssets
			}
		}
	}
	pRes := factor.ConstructPortfolio(pCands, factor.PortfolioOptions{
		MaxPicks:          maxBuySymbols,
		CorrThreshold:     corrLimit,
		MaxIndustryCount:  2,
		MaxIndustryWeight: 0.35,
		MinSingleWeight:   0.08,
		MaxSingleWeight:   0.45,
		GrossExposure:     expMult,
		PriorHoldings:     priorHoldings,
		RebalanceBuffer:   0.02,
		TurnoverPenalty:   0.01,
	})

	cashScaled := math.Max(0, availableCash)
	grossRoom := math.Max(0, refEquity*tradeexec.MaxGrossExposurePct*expMult-totalMV)
	deployable := math.Min(cashScaled, grossRoom)

	allocBySym := map[string]factor.PortfolioAllocation{}
	for _, al := range pRes.Allocations {
		allocBySym[al.Symbol] = al
	}

	finalBuys := make([]map[string]interface{}, 0, len(keptBuys))
	for _, opp := range keptBuys {
		sym := strings.TrimSpace(fmt.Sprint(opp["symbol"]))
		mkt := strings.ToUpper(strings.TrimSpace(fmt.Sprint(opp["market"])))
		if mkt == "" {
			mkt = "US"
		}
		key := mkt + ":" + strings.ToUpper(sym)
		al, ok := allocBySym[key]
		if !ok {
			continue
		}
		cloned := make(map[string]interface{}, len(opp)+3)
		for k, v := range opp {
			cloned[k] = v
		}
		share := 0.0
		if pRes.GrossExposure > 0 {
			share = al.TargetWeight / pRes.GrossExposure
		}
		targetUSD := deployable * share
		ind := indByKey[mkt+":"+strings.ToUpper(sym)]
		if ind != "" {
			roomInd := math.Max(0, indCapUSD-indHeldMV[ind])
			if targetUSD > roomInd {
				targetUSD = roomInd
			}
			indHeldMV[ind] += targetUSD
		}
		cloned["portfolioTargetUSD"] = math.Round(targetUSD*100) / 100
		cloned["portfolioWeight"] = al.TargetWeight
		cloned["portfolioVol"] = al.Volatility
		finalBuys = append(finalBuys, cloned)
	}

	merged := make([]map[string]interface{}, 0, len(sellCands)+len(finalBuys))
	merged = append(merged, sellCands...)
	merged = append(merged, finalBuys...)
	// 保持 SELL 优先、BUY 按原始顺序或 Risk Parity 序号排序
	sort.SliceStable(merged, func(i, j int) bool {
		si := strings.ToUpper(strings.TrimSpace(fmt.Sprint(merged[i]["signal"])))
		sj := strings.ToUpper(strings.TrimSpace(fmt.Sprint(merged[j]["signal"])))
		if si != sj {
			return si == "SELL"
		}
		return false
	})

	summary := map[string]interface{}{
		"applied":            true,
		"exposureMultiplier": expMult,
		"keptBuys":           len(finalBuys),
		"skippedCount":       len(skipped),
		"avgPairwiseCorr":    pRes.AvgPairwiseCorr,
		"maxIndustryShare":   pRes.MaxIndustryShare,
	}
	if hasRegimeData {
		summary["regime"] = string(regime.Regime)
		summary["regimeLabel"] = regime.Label
		summary["regimeVol20"] = regime.Vol20
	}

	return PortfolioRiskResult{
		Applied:            true,
		Regime:             regime,
		ExposureMultiplier: expMult,
		FilteredCands:      merged,
		Skipped:            skipped,
		Summary:            summary,
	}
}
