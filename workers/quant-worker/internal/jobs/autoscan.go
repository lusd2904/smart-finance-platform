package jobs

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const minConfidenceDefault = 65

func RunAutoTradeScan(ctx context.Context, repo *Repo, broker tradeexec.Broker, strategy StrategyClient, rdb *redis.Client, keys EncKeys, payload map[string]interface{}) (map[string]interface{}, error) {
	return runAutoTradeScanWithStore(ctx, repo, broker, strategy, wrapRedis(rdb), keys, payload)
}

func runAutoTradeScanWithStore(ctx context.Context, repo *Repo, broker tradeexec.Broker, strategy StrategyClient, kv kvStore, keys EncKeys, payload map[string]interface{}) (map[string]interface{}, error) {
	profile := payloadString(payload, "profile")
	userID := payloadInt(payload, "userId")
	var users []int
	if userID > 0 {
		users = []int{userID}
	} else {
		watch, err1 := repo.DistinctWatchlistUsers(ctx)
		keysUsers, err2 := repo.ListConfiguredUserIDs(ctx)
		if err1 != nil && err2 != nil {
			return nil, fmt.Errorf("query auto scan users: %w / %w", err1, err2)
		}
		users = uniqueInts(watch, keysUsers)
		if len(users) == 0 {
			return map[string]interface{}{"skipped": true, "reason": "no_users", "profile": profile, "userId": userID}, nil
		}
	}
	var last map[string]interface{}
	for _, uid := range users {
		code := repo.BoundProfile(ctx, uid, profile)
		one, err := runWatchlistCycleWithStore(ctx, repo, broker, strategy, kv, keys, uid, code)
		if err != nil {
			return nil, err
		}
		last = one
	}
	if last == nil {
		last = map[string]interface{}{}
	}
	last["profile"] = profile
	last["userId"] = userID
	return last, nil
}

func runWatchlistCycleWithStore(ctx context.Context, repo *Repo, broker tradeexec.Broker, strategy StrategyClient, kv kvStore, keys EncKeys, userID int, profile string) (map[string]interface{}, error) {
	started := time.Now()
	cycleID := fmt.Sprintf("cycle_%s_%s", started.Format("20060102_150405"), uuid.NewString()[:6])

	acquired, releaseLock, lockErr := acquireUserTradeLock(ctx, kv, userID, cycleID)
	if lockErr != nil {
		return nil, lockErr
	}
	if !acquired {
		return map[string]interface{}{
			"ok": true, "skipped": true, "userId": userID, "strategyProfile": profile,
			"message": "该用户存在并发自动交易任务执行中，本次跳过",
		}, nil
	}
	defer releaseLock()

	settings := repo.LoadSettings(ctx, userID)
	cfg := tradeexec.MergeRuntimeConfig(nil)
	cfg["strategy_profile"] = profile
	creds, _ := repo.LoadCreds(ctx, userID, keys.CredentialKey, keys.JWTSecret, keys.AppEnv)

	heat, _ := repo.HeatUniverse(ctx)
	watch, _ := repo.EnabledWatchlist(ctx, userID)
	targets := mergeTargets(heat, watch)
	signals, err := strategy.Evaluate(ctx, profile, userID, targets)
	if err != nil {
		return nil, err
	}
	minConf := asCfgInt(cfg["min_confidence"], minConfidenceDefault)
	var candidates []map[string]interface{}
	var opportunities []map[string]interface{}
	for _, item := range signals {
		decision := strings.ToUpper(strings.TrimSpace(item.Signal))
		conf := item.Confidence
		// SELL exits must never be suppressed by BUY confidence gates.
		isOpp := decision == "SELL" || (decision == "BUY" && conf >= minConf)
		if isOpp && !tradeexec.IsAutoTradeMarket(item.Market, item.Symbol) {
			isOpp = false
		}
		row := map[string]interface{}{
			"symbol": item.Symbol, "market": item.Market, "price": item.Price,
			"signal": decision, "confidence": conf, "reason": item.Reason,
			"isOpportunity": isOpp, "score": map[string]interface{}{"total": item.Score},
		}
		candidates = append(candidates, row)
		if isOpp {
			opportunities = append(opportunities, row)
		}
	}
	sortOpportunities(opportunities)

	shouldExecute := settings.AutoTradeEnabled
	configured := creds.Configured()
	canSubmit, submitBlock := tradeexec.ResolveSubmitPermission(shouldExecute, configured, settings.AutoTradeEnabled)
	halt, haltErr := readHaltFailClosed(ctx, kv, userID) // T1: 全局 + 用户级停机
	var skipped []map[string]string
	if haltErr != nil || tradeexec.HaltBlockReason(halt) != "" {
		haltMsg := tradeexec.HaltBlockReason(halt)
		if haltMsg == "" {
			haltMsg = "停机状态校验异常(Fail-Closed)，已阻断下单"
		}
		canSubmit = false
		submitBlock = haltMsg
		skipped = append(skipped, map[string]string{"symbol": "*", "reason": haltMsg})
	}

	fx := tradeexec.NewFxRates()
	var account tradeexec.Account
	var positions []tradeexec.Position
	var todayOrdersList []tradeexec.Order
	var posErr, ordErr error
	// FIX 2026-11-22 (T4): 风控输入读取失败一律 Fail-Closed（阻断本轮下单），不再按 0 / 空集合继续。
	failClosed := func(reason string) {
		if canSubmit {
			canSubmit = false
			submitBlock = reason
			skipped = append(skipped, map[string]string{"symbol": "*", "reason": reason})
		}
	}
	if configured {
		// Do not query invalid "USDHKD.US"/"USDCNH.US" equities; use FxRates fallback directly.
		acct, aerr := broker.AccountBalance(ctx, creds)
		if aerr == nil {
			account = acct
		} else {
			failClosed("账户资金查询失败(Fail-Closed)，已阻断本轮自动交易")
		}
	}
	netAssets := tradeexec.PickNetAssets(account, fx)
	availableCash := tradeexec.PickAvailableCash(account, fx)
	maxDaily := tradeexec.DailyBuyCap(netAssets, settings.DailyBuyRatio)
	maxPerSymbol := tradeexec.SymbolPositionCap(netAssets, settings.MaxSymbolPositionPct)
	maxDailyOrders := tradeexec.MaxDailyOrdersFromConfig(cfg) // T14
	todayOrders, todayNotional, statsErr := repo.TodayStats(ctx, userID, fx)
	if statsErr != nil {
		failClosed("日内风控统计读取失败(Fail-Closed)，已阻断本轮自动交易")
	}
	todayBought, boughtErr := repo.TodayBought(ctx, userID)
	if boughtErr != nil {
		failClosed("当日已买标的读取失败(Fail-Closed)，已阻断本轮自动交易")
	}

	if canSubmit && len(opportunities) > 0 {
		positions, posErr = broker.Positions(ctx, creds)
		todayOrdersList, ordErr = broker.TodayOrders(ctx, creds)
	}
	totalMV := tradeexec.TotalPositionMarketValue(positions, &fx, nil)
	grossRoom := tradeexec.RemainingGrossRoom(netAssets, totalMV, tradeexec.MaxGrossExposurePct)

	submitted := 0
	var decisions []map[string]interface{}
	var portfolioOverlay PortfolioRiskResult
	maxSymbols := asCfgInt(cfg["max_symbols"], 3)
	if canSubmit && len(opportunities) > 0 {
		validCands := make([]map[string]interface{}, 0, len(opportunities))
		for _, opp := range opportunities {
			symbol := fmt.Sprint(opp["symbol"])
			market := strings.ToUpper(strings.TrimSpace(fmt.Sprint(opp["market"])))
			if market == "" {
				market = "US"
			}
			side := strings.ToUpper(fmt.Sprint(opp["signal"]))

			if inStopLossCooldown(ctx, kv, userID, symbol, market) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "处于止损卖出冷却期，跳过自动交易"})
				continue
			}
			if side == "SELL" {
				if posErr != nil {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "持仓查询失败，跳过卖出"})
					continue
				}
				if ordErr != nil {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "当日委托查询失败，跳过卖出防超卖"})
					continue
				}
				pos := tradeexec.MatchPosition(positions, symbol, market)
				qtyAvail := tradeexec.PositionQuantity(pos) - tradeexec.OpenSellQuantity(todayOrdersList, symbol, market)
				if int(math.Floor(qtyAvail)) <= 0 {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "无可用持仓，跳过卖出"})
					continue
				}
				validCands = append(validCands, opp)
				continue
			}

			// BUY-only pre-filters (never block SELL exits).
			if !tradeexec.IsAutoTradeMarket(market, symbol) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "A股不参与自动交易"})
				continue
			}
			if netAssets <= 0 {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("账户净资产为 0，无法按仓位 %d%% 计算日内买入额度", int(settings.DailyBuyRatio*100))})
				continue
			}
			if reason := tradeexec.CheckDailyLimits(todayOrders, maxDailyOrders, todayNotional, maxDaily); reason != "" {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": reason})
				continue
			}
			if grossRoom < tradeexec.MinTargetAmountUSD {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("总持仓 $%.0f 已达或超过净资产 $%.0f，停止买入", totalMV, netAssets)})
				continue
			}
			if availableCash < tradeexec.MinTargetAmountUSD {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("可用现金不足 ($%.2f)，停止买入", availableCash)})
				continue
			}
			if tradeexec.ShouldSkipDuplicateBuy(symbol, todayBought) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "今日已买入该标的，跳过重复加仓"})
				continue
			}
			pos := tradeexec.MatchPosition(positions, symbol, market)
			if tradeexec.ShouldSkipHeldBuy(pos) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "已持有该标的，跳过重复买入"})
				continue
			}
			if blocked, guardReason := repo.CheckSentimentGuard(ctx, userID, symbol, market); blocked {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": guardReason})
				continue
			}
			validCands = append(validCands, opp)
		}

		portfolioOverlay = ApplyPortfolioRiskOverlay(
			ctx, repo, validCands, positions, netAssets, availableCash, totalMV, fx, maxSymbols,
		)
		if portfolioOverlay.Applied {
			validCands = portfolioOverlay.FilteredCands
			if len(portfolioOverlay.Skipped) > 0 {
				skipped = append(skipped, portfolioOverlay.Skipped...)
			}
		}
		if len(validCands) > maxSymbols {
			validCands = validCands[:maxSymbols]
		}

		// Group quote lookups by market so HK and US symbols never mix under "US".
		priceMap := fetchMarketQuotesMap(ctx, broker, creds, validCands)

		for _, opp := range validCands {
			symbol := fmt.Sprint(opp["symbol"])
			market := strings.ToUpper(strings.TrimSpace(fmt.Sprint(opp["market"])))
			if market == "" {
				market = "US"
			}
			side := strings.ToUpper(fmt.Sprint(opp["signal"]))
			signalPrice, _ := opp["price"].(float64)

			rt := priceMap[symbol+"|"+market]
			if rt <= 0 {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "未能获取券商有效盘中实时报价，为防滑点拒绝下单"})
				continue
			}
			if tradeexec.SlippageExceeded(signalPrice, rt, 0.03) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "实时价偏离信号价过大"})
				continue
			}

			quantity := 0
			if side == "SELL" {
				pos := tradeexec.MatchPosition(positions, symbol, market)
				avail := tradeexec.PositionQuantity(pos) - tradeexec.OpenSellQuantity(todayOrdersList, symbol, market)
				quantity = int(math.Floor(avail))
				if quantity <= 0 {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "无可用持仓，跳过卖出"})
					continue
				}
			} else {
				if reason := tradeexec.CheckDailyLimits(todayOrders, maxDailyOrders, todayNotional, maxDaily); reason != "" {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": reason})
					continue
				}
				if tradeexec.ShouldSkipDuplicateBuy(symbol, todayBought) {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "今日已买入该标的，跳过重复加仓"})
					continue
				}
				pos := tradeexec.MatchPosition(positions, symbol, market)
				existing := tradeexec.ExistingPositionMarketValue(pos, rt, &fx)
				room := tradeexec.SymbolBuyRoom(netAssets, settings.MaxSymbolPositionPct, existing)
				if room < tradeexec.MinTargetAmountUSD {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("已达单标的仓位上限 (%d%% NAV)", int(settings.MaxSymbolPositionPct*100))})
					continue
				}
				remainingDaily := math.Max(0, maxDaily-todayNotional)
				grossRoom = tradeexec.RemainingGrossRoom(netAssets, totalMV, tradeexec.MaxGrossExposurePct)
				target := remainingDaily
				if room < target {
					target = room
				}
				if grossRoom < target {
					target = grossRoom
				}
				if portfolioOverlay.Applied && portfolioOverlay.ExposureMultiplier > 0 && portfolioOverlay.ExposureMultiplier < 1.0 {
					regimeGross := math.Max(0, netAssets*tradeexec.MaxGrossExposurePct*portfolioOverlay.ExposureMultiplier-totalMV)
					if regimeGross < target {
						target = regimeGross
					}
				}
				if pt, ok := opp["portfolioTargetUSD"].(float64); ok && pt > 0 && pt < target {
					target = pt
				}
				if availableCash < target {
					target = availableCash
				}
				if target < tradeexec.MinTargetAmountUSD {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("剩余额度不足 ($%.2f)：日内/单票/总仓位/现金", target)})
					continue
				}
				lot := tradeexec.ResolveLotSize(ctx, broker, creds, symbol, market)
				quantity = tradeexec.BuyQuantityWithLot(target, rt, market, lot, fx)
				if quantity <= 0 {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "可用额度不足以买入 1 手，跳过下单"})
					continue
				}
			}

			orderPrice := tradeexec.CollarLimitPrice(rt, side, market, 0.015)
			if orderPrice <= 0 {
				orderPrice = tradeexec.RoundLimitPrice(rt, market)
			}
			if orderPrice <= 0 {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "委托价无效，跳过下单"})
				continue
			}
			conf, _ := opp["confidence"].(int)
			clientOrderID := fmt.Sprintf("as_%d_%s", userID, uuid.NewString()[:8])
			decision := DecisionRow{
				CycleID: cycleID, UserID: userID, Symbol: symbol, Market: market, Side: side,
				Quantity: quantity, Price: orderPrice, Confidence: conf, Status: "pending",
				Reason: fmt.Sprint(opp["reason"]), Source: "scheduler", Error: "cid=" + clientOrderID,
			}
			// FIX 2026-11-22 (T4): 先落 pending 决策（TodayBought 会把 pending 计入去重），写入失败则不下单。
			decisionID, derr := repo.InsertPendingDecision(ctx, decision)
			if derr != nil {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "决策落库失败(Fail-Closed)，跳过下单"})
				continue
			}
			res := broker.SubmitOrder(tradeexec.WithHaltUserID(ctx, int64(userID)), creds, tradeexec.SubmitReq{
				Symbol: symbol, Side: side, Quantity: float64(quantity), OrderType: "LO", Price: orderPrice, Market: market,
				ClientOrderID: clientOrderID,
			})
			status := "rejected"
			orderID := ""
			errText := res.Message
			// FIX 2026-11-22 (T3): 结果未知（超时 / 连接中断）不视为 rejected：记为 unknown，
			// 与成功一样计入当日已买与名义金额（宁可少买），等待按 Remark=ClientOrderID 对账。
			if res.OK || res.Unknown {
				if res.OK {
					status = "submitted"
					orderID = res.OrderID
					errText = ""
					submitted++
				} else {
					status = "unknown"
					errText = "下单结果未知，待对账(cid=" + clientOrderID + "): " + res.Message
				}
				notionalUSD := fx.OrderNotionalUSD(float64(quantity), orderPrice, market)
				if side == "BUY" {
					todayOrders++
					todayNotional += notionalUSD
					code, _ := tradeexec.ParseSymbolMarket(symbol, market)
					if todayBought == nil {
						todayBought = map[string]struct{}{}
					}
					todayBought[code] = struct{}{}
					totalMV += notionalUSD
					availableCash -= notionalUSD
				} else if side == "SELL" && res.OK {
					// 结果未知的卖单不释放现金 / 仓位额度（宁可少买）
					totalMV = math.Max(0, totalMV-notionalUSD)
					availableCash += notionalUSD
				}
			}
			decision.Status = status
			decision.OrderID = orderID
			decision.Error = errText
			// 结果写回使用独立 context，避免任务 ctx 取消导致决策停留在 pending / 丢失。
			finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if ferr := repo.FinalizeDecision(finCtx, decisionID, decision); ferr != nil {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "决策结果写回失败，请人工核对: " + ferr.Error()})
			}
			finCancel()
			decisions = append(decisions, map[string]interface{}{
				"symbol": symbol, "side": side, "ok": res.OK, "unknown": res.Unknown, "orderId": orderID, "message": res.Message,
			})
		}
	}

	finished := time.Now()
	guard := map[string]interface{}{
		"todayOrdersCount": todayOrders, "maxDailyOrders": maxDailyOrders,
		"todayNotionalAmount": todayNotional, "maxDailyNotionalAmount": maxDaily,
		"maxSymbols": maxSymbols, "maxAmountPerSymbol": maxPerSymbol,
		"netAssets": netAssets, "availableCash": availableCash,
		"autoTradeEnabled": settings.AutoTradeEnabled, "configured": configured,
		"submitAllowed": canSubmit, "submitBlockReason": submitBlock,
	}
	if portfolioOverlay.Applied && portfolioOverlay.Summary != nil {
		guard["portfolioOverlay"] = portfolioOverlay.Summary
		if reg, ok := portfolioOverlay.Summary["regime"]; ok {
			guard["regime"] = reg
		}
	}
	msg := fmt.Sprintf("扫描 %d 标的，机会 %d，提交 %d", len(targets), len(opportunities), submitted)
	_ = repo.InsertRunLog(ctx, RunLog{
		CycleID: cycleID, UserID: userID, Source: "scheduler", Profile: profile,
		TargetCount: len(targets), EvaluatedCount: len(candidates), OpportunityCount: len(opportunities),
		Submitted: submitted, Status: "completed",
		GuardrailJSON: mustJSON(guard), CandidatesJSON: mustJSON(candidates),
		OpportunitiesJSON: mustJSON(opportunities), SkippedJSON: mustJSON(skipped),
		Message: msg, Started: started, Finished: finished,
	})
	return map[string]interface{}{
		"ok": true, "cycleId": cycleID, "source": "scheduler", "strategyProfile": profile,
		"targetCount": len(targets), "evaluatedCount": len(candidates),
		"opportunityCount": len(opportunities), "submittedOrdersCount": submitted,
		"submitAllowed": canSubmit, "message": msg,
		"decisions":       decisions,
		"skippedReasons":  skipped,
		"durationSeconds": finished.Sub(started).Seconds(),
	}, nil
}

func inStopLossCooldown(ctx context.Context, kv kvStore, userID int, symbol, market string) bool {
	if kv == nil {
		return false
	}
	n, err := kv.Exists(ctx, stopLossCooldownKey(userID, symbol, market)).Result()
	return err == nil && n > 0
}

func fetchMarketQuotesMap(ctx context.Context, broker tradeexec.Broker, creds tradeexec.Creds, cands []map[string]interface{}) map[string]float64 {
	byMkt := map[string][]map[string]interface{}{}
	needByMkt := map[string][]string{}
	seenByMkt := map[string]map[string]struct{}{}
	for _, opp := range cands {
		sym := fmt.Sprint(opp["symbol"])
		mkt := strings.ToUpper(strings.TrimSpace(fmt.Sprint(opp["market"])))
		if mkt == "" {
			mkt = "US"
		}
		byMkt[mkt] = append(byMkt[mkt], opp)
		lb := tradeexec.ToLongbridgeSymbol(sym, mkt)
		if lb == "" {
			continue
		}
		if seenByMkt[mkt] == nil {
			seenByMkt[mkt] = map[string]struct{}{}
		}
		if _, ok := seenByMkt[mkt][lb]; !ok {
			seenByMkt[mkt][lb] = struct{}{}
			needByMkt[mkt] = append(needByMkt[mkt], lb)
		}
	}
	mkts := make([]string, 0, len(needByMkt))
	for mkt := range needByMkt {
		mkts = append(mkts, mkt)
	}
	sort.Strings(mkts)

	priceMap := map[string]float64{}
	for _, mkt := range mkts {
		need := needByMkt[mkt]
		if len(need) == 0 {
			continue
		}
		quotes, qerr := broker.RealtimeQuotes(ctx, creds, need, mkt)
		if qerr != nil {
			continue
		}
		group := byMkt[mkt]
		for _, opp := range group {
			sym := fmt.Sprint(opp["symbol"])
			priceMap[sym+"|"+mkt] = tradeexec.QuoteLastForSymbol(quotes, sym, mkt, len(group))
		}
	}
	return priceMap
}

func mergeTargets(parts ...[]Target) []Target {
	seen := map[string]struct{}{}
	var out []Target
	for _, part := range parts {
		for _, t := range part {
			if t.Symbol == "" || !tradeexec.IsAutoTradeMarket(t.Market, t.Symbol) {
				continue
			}
			code, mkt := tradeexec.ParseSymbolMarket(t.Symbol, t.Market)
			key := strings.ToUpper(code) + "|" + mkt
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, Target{Symbol: code, Market: mkt, Name: t.Name})
		}
	}
	return out
}

func sortOpportunities(rows []map[string]interface{}) {
	for i := 0; i < len(rows); i++ {
		for j := i + 1; j < len(rows); j++ {
			if oppKey(rows[j]) > oppKey(rows[i]) {
				rows[i], rows[j] = rows[j], rows[i]
			}
		}
	}
}

func oppKey(row map[string]interface{}) float64 {
	conf := 0.0
	switch v := row["confidence"].(type) {
	case int:
		conf = float64(v)
	case float64:
		conf = v
	}
	score := 0.0
	if m, ok := row["score"].(map[string]interface{}); ok {
		switch v := m["total"].(type) {
		case float64:
			score = v
		case int:
			score = float64(v)
		}
	}
	return conf*1e6 + score
}

func asCfgInt(v interface{}, fallback int) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	default:
		return fallback
	}
}
