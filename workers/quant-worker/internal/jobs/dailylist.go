package jobs

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

type StrategyClient interface {
	Evaluate(ctx context.Context, profile string, userID int, targets []Target) ([]StrategySignal, error)
}

type StrategySignal struct {
	Symbol     string
	Market     string
	Signal     string
	Score      float64
	Confidence int
	Reason     string
	Price      float64
}

type dailyListRiskState struct {
	fx            tradeexec.FxRates
	settings      tradeexec.UserSettings
	account       tradeexec.Account
	positions     []tradeexec.Position
	netAssets     float64
	availableCash float64
	totalMV       float64
	todayOrders   int
	todayNotional float64
	todayBought   map[string]struct{}
	loaded        bool
	loadErr       string
}

func RunDailyListOpen(ctx context.Context, repo *Repo, broker tradeexec.Broker, rdb *redis.Client, keys EncKeys) (map[string]interface{}, error) {
	return runDailyListOpenWithStore(ctx, repo, broker, wrapRedis(rdb), keys, time.Now())
}

func runDailyListOpenWithStore(ctx context.Context, repo *Repo, broker tradeexec.Broker, kv kvStore, keys EncKeys, now time.Time) (map[string]interface{}, error) {
	items, err := repo.ListQueuedItems(ctx)
	if err != nil {
		return nil, err
	}
	halt, haltErr := readHaltFailClosedWithRepo(ctx, kv, repo)
	haltMsg := tradeexec.HaltBlockReason(halt)
	if haltErr != nil && haltMsg == "" {
		haltMsg = "停机状态校验异常(Fail-Closed)，已阻断每日清单开盘委托"
	}

	allowed := map[int]bool{}
	userOrder := []int{}
	byUser := map[int][]DailyItem{}
	for _, it := range items {
		if !tradeexec.IsRegularMarketSessionOpen(it.Market, now) {
			continue
		}
		if _, seen := byUser[it.UserID]; !seen {
			userOrder = append(userOrder, it.UserID)
		}
		byUser[it.UserID] = append(byUser[it.UserID], it)
	}
	var skippedUsers []int
	var done []map[string]interface{}
	for _, uid := range userOrder {
		userItems := byUser[uid]
		settings := repo.LoadSettings(ctx, uid)
		allowed[uid] = settings.AutoTradeEnabled
		if !settings.AutoTradeEnabled {
			skippedUsers = append(skippedUsers, uid)
			continue
		}
		creds, err := repo.LoadCreds(ctx, uid, keys.CredentialKey, keys.JWTSecret, keys.AppEnv)
		if err != nil || !creds.Configured() {
			continue
		}
		// FIX 2026-11-22: 同用户维度加分布式交易锁（带续期与可取消 lockCtx），防止与 auto_trade_scan / stop_loss 并发超买或超限。
		lockCtx, acquired, releaseLock, lockErr := acquireUserTradeLock(ctx, kv, uid, fmt.Sprintf("dl_%d_%d", uid, now.UnixNano()))
		if lockErr != nil || !acquired {
			skippedUsers = append(skippedUsers, uid)
			continue
		}
		done = append(done, executeUserDailyListOpen(lockCtx, repo, broker, kv, creds, uid, userItems, haltMsg, now, releaseLock)...)
	}
	return map[string]interface{}{"count": len(done), "outcomes": done, "skippedUsers": skippedUsers}, nil
}

func executeUserDailyListOpen(ctx context.Context, repo *Repo, broker tradeexec.Broker, kv kvStore, creds tradeexec.Creds, uid int, userItems []DailyItem, haltMsg string, now time.Time, releaseLock func()) []map[string]interface{} {
	defer releaseLock()
	// 全局未停机时，检查该用户的用户级停机键（Redis + MySQL 真源 Fail-Closed）。
	itemHalt := haltMsg
	if itemHalt == "" {
		st, uerr := readHaltFailClosedWithRepo(ctx, kv, repo, uid)
		itemHalt = tradeexec.HaltBlockReason(st)
		if uerr != nil && itemHalt == "" {
			itemHalt = "停机状态校验异常(Fail-Closed)，已阻断每日清单开盘委托"
		}
	}
	state := loadUserDailyRiskState(ctx, repo, broker, creds, uid)
	portfolioTargets := map[int64]float64{}
	portfolioSkips := map[int64]string{}
	portfolioExposure := map[int64]float64{}
	if state.loaded && itemHalt == "" {
		byMarket := map[string][]DailyItem{}
		for _, it := range userItems {
			if (it.Status != "queued" && it.Status != "listed") || !tradeexec.IsTradingDay(it.Market, now) ||
				!tradeexec.IsRegularMarketSessionOpen(it.Market, now) ||
				!tradeexec.IsAutoTradeMarket(it.Market, it.Symbol) {
				continue
			}
			// ListQueuedItems SQL 仅读取 side 列（Signal 常为空），优先取 Side 并兼容 Signal。
			side := strings.ToUpper(strings.TrimSpace(it.Side))
			if side == "" {
				side = strings.ToUpper(strings.TrimSpace(it.Signal))
			}
			if side != "" && side != "BUY" {
				continue
			}
			if tradeexec.ShouldSkipDuplicateBuyMarket(it.Symbol, it.Market, state.todayBought) ||
				tradeexec.ShouldSkipHeldBuy(tradeexec.MatchPosition(state.positions, it.Symbol, it.Market)) {
				continue
			}
			if blocked, _ := repo.CheckSentimentGuard(ctx, uid, it.Symbol, it.Market); blocked {
				continue
			}
			mkt := strings.ToUpper(strings.TrimSpace(it.Market))
			if mkt == "" {
				mkt = "US"
			}
			byMarket[mkt] = append(byMarket[mkt], it)
		}
		marketKeys := make([]string, 0, len(byMarket))
		for market := range byMarket {
			marketKeys = append(marketKeys, market)
		}
		sort.Strings(marketKeys)
		for _, market := range marketKeys {
			candidates := byMarket[market]
			inputs := make([]map[string]interface{}, 0, len(candidates))
			for _, it := range candidates {
				inputs = append(inputs, map[string]interface{}{
					"symbol": strings.ToUpper(strings.TrimSpace(it.Symbol)),
					"market": market, "signal": "BUY", "score": float64(it.Score), "confidence": it.Confidence,
				})
			}
			result := ApplyPortfolioRiskOverlay(ctx, repo, inputs, state.positions, state.netAssets, state.availableCash, state.totalMV, state.fx, len(candidates))
			if !result.Applied {
				continue
			}
			kept := map[string]float64{}
			for _, candidate := range result.FilteredCands {
				key := strings.ToUpper(strings.TrimSpace(fmt.Sprint(candidate["symbol"])))
				if target, ok := candidate["portfolioTargetUSD"].(float64); ok && target > 0 {
					kept[key] = target
				}
			}
			for _, skipped := range result.Skipped {
				key := strings.ToUpper(strings.TrimSpace(skipped["symbol"]))
				for _, it := range candidates {
					if strings.ToUpper(strings.TrimSpace(it.Symbol)) == key {
						portfolioSkips[it.ItemID] = skipped["reason"]
					}
				}
			}
			for _, it := range candidates {
				portfolioExposure[it.ItemID] = result.ExposureMultiplier
				key := strings.ToUpper(strings.TrimSpace(it.Symbol))
				if target, ok := kept[key]; ok {
					portfolioTargets[it.ItemID] = target
				} else if _, skipped := portfolioSkips[it.ItemID]; !skipped {
					portfolioSkips[it.ItemID] = "组合风险预算截断：该标的未进入保留名单"
				}
			}
		}
	}
	var outcomes []map[string]interface{}
	for _, it := range userItems {
		if ctx.Err() != nil {
			outcomes = append(outcomes, map[string]interface{}{"itemId": it.ItemID, "ok": false, "message": "交易锁已失效或任务已取消(Fail-Closed)，终止每日清单下单"})
			break
		}
		if reason, skip := portfolioSkips[it.ItemID]; skip {
			claimed, claimErr := repo.ClaimDailyItem(ctx, it.ItemID)
			if claimErr != nil || !claimed {
				message := "每日清单项目抢占失败，未修改项目状态"
				if claimErr != nil {
					message += ": " + claimErr.Error()
				}
				outcomes = append(outcomes, map[string]interface{}{"itemId": it.ItemID, "ok": false, "message": message})
				continue
			}
			it.Status = "skipped"
			it.Error = truncate(reason, 500)
			if err := repo.UpdateDailyItem(ctx, it); err != nil {
				outcomes = append(outcomes, map[string]interface{}{"itemId": it.ItemID, "ok": false, "message": "组合风控已拦截，状态写回失败: " + err.Error()})
				continue
			}
			outcomes = append(outcomes, map[string]interface{}{"itemId": it.ItemID, "ok": false, "message": it.Error})
			continue
		}
		outcomes = append(outcomes, placeOrQueueWithPortfolioRisk(ctx, repo, broker, creds, it, true, itemHalt, now, state, portfolioTargets[it.ItemID], portfolioExposure[it.ItemID]))
	}
	return outcomes
}

func loadUserDailyRiskState(ctx context.Context, repo *Repo, broker tradeexec.Broker, creds tradeexec.Creds, userID int) *dailyListRiskState {
	fx := tradeexec.NewFxRates()
	st := &dailyListRiskState{
		fx:       fx,
		settings: repo.LoadSettings(ctx, userID),
	}
	acct, aerr := broker.AccountBalance(ctx, creds)
	if aerr != nil {
		st.loadErr = "查询账户资金失败(Fail-Closed): " + aerr.Error()
		return st
	}
	pos, perr := broker.Positions(ctx, creds)
	if perr != nil {
		st.loadErr = "查询账户持仓失败(Fail-Closed): " + perr.Error()
		return st
	}
	orders, oerr := broker.TodayOrders(ctx, creds)
	if oerr != nil {
		st.loadErr = "查询当日委托失败(Fail-Closed): " + oerr.Error()
		return st
	}
	posPrices := fetchPositionLastPrices(ctx, broker, creds, pos)
	st.account = acct
	st.positions = pos
	st.netAssets = tradeexec.PickNetAssets(acct, fx)
	st.availableCash = tradeexec.PickAvailableCash(acct, fx)
	st.totalMV = tradeexec.TotalPositionMarketValue(pos, &fx, posPrices)
	// FIX 2026-11-22 (T4) + D1-05: 合并券商当日买单与库内记录，读取失败一律 Fail-Closed。
	exp, eerr := loadMergedTodayExposure(ctx, repo, orders, userID, fx)
	if eerr != nil {
		st.loadErr = "日内风控统计读取失败(Fail-Closed): " + eerr.Error()
		return st
	}
	st.todayOrders = exp.OrderCount
	st.todayNotional = exp.BuyNotionalUSD
	st.todayBought = exp.BoughtSymbols
	if st.todayBought == nil {
		st.todayBought = map[string]struct{}{}
	}
	st.loaded = true
	return st
}

func placeOrQueue(ctx context.Context, repo *Repo, broker tradeexec.Broker, creds tradeexec.Creds, row DailyItem, forceSubmit bool, haltMsg string) map[string]interface{} {
	return placeOrQueueWithRisk(ctx, repo, broker, creds, row, forceSubmit, haltMsg, time.Now(), nil)
}

func placeOrQueueWithRisk(ctx context.Context, repo *Repo, broker tradeexec.Broker, creds tradeexec.Creds, row DailyItem, forceSubmit bool, haltMsg string, now time.Time, state *dailyListRiskState) map[string]interface{} {
	return placeOrQueueWithPortfolioRisk(ctx, repo, broker, creds, row, forceSubmit, haltMsg, now, state, 0, 1)
}

func placeOrQueueWithPortfolioRisk(ctx context.Context, repo *Repo, broker tradeexec.Broker, creds tradeexec.Creds, row DailyItem, forceSubmit bool, haltMsg string, now time.Time, state *dailyListRiskState, portfolioTargetUSD, exposureMultiplier float64) map[string]interface{} {
	if (row.Status == "submitted" || row.Status == "filled") && row.OrderID != "" {
		return map[string]interface{}{"itemId": row.ItemID, "ok": true, "idempotent": true, "message": "当日已下单", "orderId": row.OrderID}
	}
	if row.Status == "unknown" {
		return map[string]interface{}{"itemId": row.ItemID, "ok": true, "unknown": true, "idempotent": true, "message": "当日已提交(结果待对账)", "orderId": row.OrderID}
	}
	if row.Status == "skipped" || row.Status == "submitting" {
		msg := row.Error
		if msg == "" {
			if row.Status == "submitting" {
				msg = "正在提交中，跳过重复执行"
			} else {
				msg = "已跳过"
			}
		}
		return map[string]interface{}{"itemId": row.ItemID, "ok": false, "idempotent": row.Status == "submitting", "message": msg}
	}
	if ctx.Err() != nil {
		return map[string]interface{}{"itemId": row.ItemID, "ok": false, "message": "交易锁已失效或任务已取消(Fail-Closed)，跳过下单"}
	}

	claimed, claimErr := repo.ClaimDailyItem(ctx, row.ItemID)
	if claimErr != nil {
		return map[string]interface{}{"itemId": row.ItemID, "ok": false, "message": "抢占任务状态失败: " + claimErr.Error()}
	}
	if !claimed {
		return map[string]interface{}{"itemId": row.ItemID, "ok": false, "idempotent": true, "message": "已被其他任务抢占或状态已变更"}
	}

	skipWith := func(msg string) map[string]interface{} {
		row.Status = "skipped"
		row.Error = truncate(msg, 500)
		sCtx, sCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_ = repo.UpdateDailyItem(sCtx, row)
		sCancel()
		return map[string]interface{}{"itemId": row.ItemID, "ok": false, "message": row.Error}
	}

	if conflict := tradeexec.ValidateSymbolMarketConflict(row.Symbol, row.Market); conflict != "" {
		return skipWith(conflict)
	}
	if !tradeexec.IsTradingDay(row.Market, now) {
		return skipWith("非交易日禁止开仓")
	}
	if !tradeexec.IsRegularMarketSessionOpen(row.Market, now) {
		if !forceSubmit {
			row.Status = "queued"
			row.Error = ""
			qCtx, qCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_ = repo.UpdateDailyItem(qCtx, row)
			qCancel()
			return map[string]interface{}{"itemId": row.ItemID, "ok": true, "queued": true, "message": "已排队至下一常规交易时段开盘"}
		}
		reason := tradeexec.RegularSessionBlockReason(row.Market, now)
		if reason == "" {
			reason = "非市场常规交易时段，禁止日频开仓"
		}
		return skipWith(reason)
	}
	if haltMsg != "" {
		return skipWith(haltMsg)
	}
	if !tradeexec.IsAutoTradeMarket(row.Market, row.Symbol) {
		return skipWith("A股不参与自动交易")
	}

	if state == nil {
		state = loadUserDailyRiskState(ctx, repo, broker, creds, row.UserID)
	}
	if !state.loaded {
		return skipWith(state.loadErr)
	}

	maxDaily := tradeexec.DailyBuyCap(state.netAssets, tradeexec.ClampDailyBuyRatio(state.settings.DailyBuyRatio))
	if reason := tradeexec.CheckDailyLimits(state.todayOrders, tradeexec.DefaultMaxDailyOrders, state.todayNotional, maxDaily); reason != "" { // T14
		return skipWith(reason)
	}
	if tradeexec.ShouldSkipDuplicateBuyMarket(row.Symbol, row.Market, state.todayBought) {
		return skipWith("今日已买入该标的，跳过重复加仓")
	}
	pos := tradeexec.MatchPosition(state.positions, row.Symbol, row.Market)
	if tradeexec.ShouldSkipHeldBuy(pos) {
		return skipWith("已持有该标的，跳过重复买入")
	}
	if blocked, guardReason := repo.CheckSentimentGuard(ctx, row.UserID, row.Symbol, row.Market); blocked {
		return skipWith(guardReason)
	}

	quotes, qerr := broker.RealtimeQuotes(ctx, creds, []string{row.Symbol}, row.Market)
	quoteLast := 0.0
	if qerr == nil {
		quoteLast = tradeexec.QuoteLastForSymbol(quotes, row.Symbol, row.Market, 1)
	}
	if quoteLast <= 0 {
		return skipWith("未能获取有效实时报价，跳过开盘下单")
	}
	if row.Price > 0 && tradeexec.SlippageExceeded(row.Price, quoteLast, 0.03) {
		return skipWith("实时价偏离信号价过大，跳过下单")
	}
	refPrice := quoteLast

	// 先算限价保护价 limitPrice，再按 limitPrice 计算股数与名义金额并做 BuyBlockedReason 终检。
	limitPrice := tradeexec.CollarLimitPrice(refPrice, "buy", row.Market, 0.015)
	if limitPrice <= 0 {
		limitPrice = tradeexec.RoundLimitPrice(refPrice, row.Market)
	}
	if limitPrice <= 0 {
		return skipWith("限价委托价格无效，跳过下单")
	}

	lot := tradeexec.ResolveLotSize(ctx, broker, creds, row.Symbol, row.Market)
	qty := tradeexec.SizeDailyListOrderWithLot(state.account, row.Market, row.Price, limitPrice, lot, state.fx)
	if qty <= 0 {
		return skipWith("仓位不足或无法买入 1 手，跳过下单")
	}

	existing := tradeexec.ExistingPositionMarketValue(pos, refPrice, &state.fx)
	room := tradeexec.SymbolBuyRoom(state.netAssets, state.settings.MaxSymbolPositionPct, existing)
	remainingDaily := math.Max(0, maxDaily-state.todayNotional)
	grossRoom := tradeexec.RemainingGrossRoom(state.netAssets, state.totalMV, tradeexec.MaxGrossExposurePct)
	if exposureMultiplier > 0 && exposureMultiplier < 1 {
		regimeGross := math.Max(0, state.netAssets*tradeexec.MaxGrossExposurePct*exposureMultiplier-state.totalMV)
		grossRoom = math.Min(grossRoom, regimeGross)
	}
	maxBudget := math.Min(remainingDaily, math.Min(room, math.Min(grossRoom, state.availableCash)))
	if portfolioTargetUSD > 0 {
		maxBudget = math.Min(maxBudget, portfolioTargetUSD)
	}
	notionalUSD := state.fx.OrderNotionalUSD(float64(qty), limitPrice, row.Market)
	if notionalUSD > maxBudget {
		qty = tradeexec.BuyQuantityWithLot(maxBudget, limitPrice, row.Market, lot, state.fx)
		if qty <= 0 {
			return skipWith(fmt.Sprintf("剩余风控额度不足 ($%.2f)，跳过下单", maxBudget))
		}
		notionalUSD = state.fx.OrderNotionalUSD(float64(qty), limitPrice, row.Market)
	}
	if reason := tradeexec.BuyBlockedReason(
		notionalUSD, state.netAssets, state.availableCash, state.totalMV, existing,
		state.todayNotional, state.settings.DailyBuyRatio, state.settings.MaxSymbolPositionPct,
	); reason != "" {
		return skipWith(reason)
	}

	if ctx.Err() != nil {
		return skipWith("交易锁已失效或任务已取消(Fail-Closed)，跳过下单")
	}
	clientOrderID := fmt.Sprintf("dl_%d_%d_%d", row.ListID, row.ItemID, now.Unix())
	row.Status = "submitting"
	row.Error = "cid=" + clientOrderID
	preCtx, preCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	preErr := repo.UpdateDailyItem(preCtx, row)
	preCancel()
	if preErr != nil {
		return skipWith("预写 clientOrderID 失败，跳过下单: " + preErr.Error())
	}
	if ctx.Err() != nil {
		return skipWith("交易锁已失效或任务已取消(Fail-Closed)，未提交券商")
	}
	res := broker.SubmitOrder(tradeexec.WithHaltUserID(ctx, int64(row.UserID)), creds, tradeexec.SubmitReq{
		Symbol:        row.Symbol,
		Side:          "buy",
		Quantity:      float64(qty),
		OrderType:     "LO",
		Price:         limitPrice,
		Market:        row.Market,
		ClientOrderID: clientOrderID,
	})
	row.Quantity = qty
	// FIX 2026-11-22 (T3): Unknown（超时 / 连接中断，券商可能已受理）记为 unknown 而非 rejected，
	// 并与成功一样计入当日额度与已买集合；unknown 条目不会再被 ClaimDailyItem 抢占，从而阻止重复下单。
	if res.OK || res.Unknown {
		if res.OK {
			row.Status = "submitted"
			row.OrderID = res.OrderID
			row.Error = ""
		} else {
			row.Status = "unknown"
			row.Error = truncate(fmt.Sprintf("cid=%s 下单结果未知，待对账: %s", clientOrderID, res.Message), 500)
		}
		actualUSD := state.fx.OrderNotionalUSD(float64(qty), limitPrice, row.Market)
		state.todayOrders++
		state.todayNotional += actualUSD
		state.totalMV += actualUSD
		state.availableCash -= actualUSD
		if state.todayBought == nil {
			state.todayBought = map[string]struct{}{}
		}
		if canonical := tradeexec.CanonicalMarketSymbol(row.Symbol, row.Market); canonical != "" {
			state.todayBought[canonical] = struct{}{}
		}
	} else {
		row.Status = "rejected"
		row.Error = truncate(res.Message, 500)
		if row.Error == "" {
			row.Error = "下单失败"
		}
	}
	// 结果写回使用独立 context（任务 ctx 取消时也要落库），失败记入返回信息。
	updCtx, updCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	uerr := repo.UpdateDailyItem(updCtx, row)
	updCancel()
	if uerr != nil {
		return map[string]interface{}{"itemId": row.ItemID, "ok": res.OK, "unknown": res.Unknown, "message": res.Message + "；结果写回失败: " + uerr.Error(), "orderId": row.OrderID}
	}
	return map[string]interface{}{"itemId": row.ItemID, "ok": res.OK, "unknown": res.Unknown, "message": res.Message, "orderId": row.OrderID}
}
