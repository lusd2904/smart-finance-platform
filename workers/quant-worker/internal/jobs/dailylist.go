package jobs

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const maxScanSymbols = 80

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
	halt, haltErr := readHaltFailClosed(ctx, kv)
	haltMsg := tradeexec.HaltBlockReason(halt)
	if haltErr != nil && haltMsg == "" {
		haltMsg = "停机状态校验异常(Fail-Closed)，已阻断每日清单开盘委托"
	}

	allowed := map[int]bool{}
	userRisk := map[int]*dailyListRiskState{}
	var skippedUsers []int
	var done []map[string]interface{}
	for _, it := range items {
		if !tradeexec.IsMarketSessionOpen(it.Market, now) {
			continue
		}
		if _, ok := allowed[it.UserID]; !ok {
			settings := repo.LoadSettings(ctx, it.UserID)
			allowed[it.UserID] = settings.AutoTradeEnabled
			if !settings.AutoTradeEnabled {
				skippedUsers = append(skippedUsers, it.UserID)
			}
		}
		if !allowed[it.UserID] {
			continue
		}
		creds, err := repo.LoadCreds(ctx, it.UserID, keys.CredentialKey, keys.JWTSecret, keys.AppEnv)
		if err != nil || !creds.Configured() {
			continue
		}
		state := userRisk[it.UserID]
		if state == nil {
			state = loadUserDailyRiskState(ctx, repo, broker, creds, it.UserID)
			userRisk[it.UserID] = state
		}
		outcome := placeOrQueueWithRisk(ctx, repo, broker, creds, it, true, haltMsg, now, state)
		done = append(done, outcome)
	}
	return map[string]interface{}{"count": len(done), "outcomes": done, "skippedUsers": skippedUsers}, nil
}

func loadUserDailyRiskState(ctx context.Context, repo *Repo, broker tradeexec.Broker, creds tradeexec.Creds, userID int) *dailyListRiskState {
	fx := tradeexec.NewFxRates()
	st := &dailyListRiskState{
		fx:       fx,
		settings: repo.LoadSettings(ctx, userID),
	}
	acct, aerr := broker.AccountBalance(ctx, creds)
	if aerr != nil {
		st.loadErr = "查询账户资金失败: " + aerr.Error()
		return st
	}
	pos, perr := broker.Positions(ctx, creds)
	if perr != nil {
		st.loadErr = "查询账户持仓失败: " + perr.Error()
		return st
	}
	st.account = acct
	st.positions = pos
	st.netAssets = tradeexec.PickNetAssets(acct, fx)
	st.availableCash = tradeexec.PickAvailableCash(acct, fx)
	st.totalMV = tradeexec.TotalPositionMarketValue(pos, &fx, nil)
	st.todayOrders, st.todayNotional, _ = repo.TodayStats(ctx, userID, fx)
	st.todayBought, _ = repo.TodayBought(ctx, userID)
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
	if (row.Status == "submitted" || row.Status == "filled") && row.OrderID != "" {
		return map[string]interface{}{"itemId": row.ItemID, "ok": true, "idempotent": true, "message": "当日已下单", "orderId": row.OrderID}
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
		_ = repo.UpdateDailyItem(ctx, row)
		return map[string]interface{}{"itemId": row.ItemID, "ok": false, "message": row.Error}
	}

	if !tradeexec.IsTradingDay(row.Market, now) {
		return skipWith("非交易日禁止开仓")
	}
	if !forceSubmit && !tradeexec.IsMarketSessionOpen(row.Market, now) {
		row.Status = "queued"
		row.Error = ""
		_ = repo.UpdateDailyItem(ctx, row)
		return map[string]interface{}{"itemId": row.ItemID, "ok": true, "queued": true, "message": "已排队至下一交易日开盘"}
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

	maxDaily := tradeexec.DailyBuyCap(state.netAssets, state.settings.DailyBuyRatio)
	if reason := tradeexec.CheckDailyLimits(state.todayOrders, 10, state.todayNotional, maxDaily); reason != "" {
		return skipWith(reason)
	}
	if tradeexec.ShouldSkipDuplicateBuy(row.Symbol, state.todayBought) {
		return skipWith("今日已买入该标的，跳过重复加仓")
	}
	pos := tradeexec.MatchPosition(state.positions, row.Symbol, row.Market)
	if tradeexec.ShouldSkipHeldBuy(pos) {
		return skipWith("已持有该标的，跳过重复买入")
	}

	quotes, qerr := broker.RealtimeQuotes(ctx, creds, []string{row.Symbol}, row.Market)
	quoteLast := 0.0
	if qerr == nil {
		quoteLast = tradeexec.QuoteLastForSymbol(quotes, row.Symbol, row.Market, 1)
	}
	if quoteLast <= 0 && row.Price <= 0 {
		return skipWith("未能获取有效实时报价，跳过开盘下单")
	}
	if row.Price > 0 && quoteLast > 0 && tradeexec.SlippageExceeded(row.Price, quoteLast, 0.03) {
		return skipWith("实时价偏离信号价过大，跳过下单")
	}
	refPrice := quoteLast
	if refPrice <= 0 {
		refPrice = row.Price
	}

	qty := tradeexec.SizeDailyListOrder(state.account, row.Market, row.Price, quoteLast, state.fx)
	if qty <= 0 {
		return skipWith("仓位不足或无法买入 1 手，跳过下单")
	}

	existing := tradeexec.ExistingPositionMarketValue(pos, refPrice, &state.fx)
	room := tradeexec.SymbolBuyRoom(state.netAssets, state.settings.MaxSymbolPositionPct, existing)
	remainingDaily := math.Max(0, maxDaily-state.todayNotional)
	grossRoom := tradeexec.RemainingGrossRoom(state.netAssets, state.totalMV, tradeexec.MaxGrossExposurePct)
	maxBudget := math.Min(remainingDaily, math.Min(room, math.Min(grossRoom, state.availableCash)))
	notionalUSD := state.fx.OrderNotionalUSD(float64(qty), refPrice, row.Market)
	if notionalUSD > maxBudget {
		qty = tradeexec.BuyQuantityFromUSD(maxBudget, refPrice, row.Market, state.fx)
		if qty <= 0 {
			return skipWith(fmt.Sprintf("剩余风控额度不足 ($%.2f)，跳过下单", maxBudget))
		}
		notionalUSD = state.fx.OrderNotionalUSD(float64(qty), refPrice, row.Market)
	}
	if reason := tradeexec.BuyBlockedReason(
		notionalUSD, state.netAssets, state.availableCash, state.totalMV, existing,
		state.todayNotional, state.settings.DailyBuyRatio, state.settings.MaxSymbolPositionPct,
	); reason != "" {
		return skipWith(reason)
	}

	limitPrice := tradeexec.CollarLimitPrice(refPrice, "buy", row.Market, 0.015)
	if limitPrice <= 0 {
		return skipWith("限价委托价格无效，跳过下单")
	}

	res := broker.SubmitOrder(ctx, creds, tradeexec.SubmitReq{
		Symbol:        row.Symbol,
		Side:          "buy",
		Quantity:      float64(qty),
		OrderType:     "LO",
		Price:         limitPrice,
		Market:        row.Market,
		ClientOrderID: fmt.Sprintf("dl_%d_%d", row.ItemID, now.Unix()),
	})
	row.Quantity = qty
	if res.OK {
		row.Status = "submitted"
		row.OrderID = res.OrderID
		row.Error = ""
		actualUSD := state.fx.OrderNotionalUSD(float64(qty), limitPrice, row.Market)
		state.todayOrders++
		state.todayNotional += actualUSD
		state.totalMV += actualUSD
		state.availableCash -= actualUSD
		code, _ := tradeexec.ParseSymbolMarket(row.Symbol, row.Market)
		state.todayBought[code] = struct{}{}
	} else {
		row.Status = "rejected"
		row.Error = truncate(res.Message, 500)
		if row.Error == "" {
			row.Error = "下单失败"
		}
	}
	_ = repo.UpdateDailyItem(ctx, row)
	return map[string]interface{}{"itemId": row.ItemID, "ok": res.OK, "message": res.Message, "orderId": row.OrderID}
}

func RunDailyListScan(ctx context.Context, repo *Repo, strategy StrategyClient, payload map[string]interface{}) (map[string]interface{}, error) {
	profile := payloadString(payload, "profile")
	userID := payloadInt(payload, "userId")
	now := time.Now()
	if userID > 0 {
		code := repo.BoundProfile(ctx, userID, profile)
		return scanUser(ctx, repo, strategy, userID, code, now)
	}
	if !tradeexec.IsTradingDay("CN", now) && !tradeexec.IsTradingDay("HK", now) && !tradeexec.IsTradingDay("US", now) {
		return map[string]interface{}{"skipped": true, "reason": "non_trading_day", "message": "全市场非交易日跳过"}, nil
	}
	users, err := repo.DistinctWatchlistUsers(ctx)
	if err != nil {
		return nil, err
	}
	var results []map[string]interface{}
	for _, uid := range users {
		code := repo.BoundProfile(ctx, uid, profile)
		one, err := scanUser(ctx, repo, strategy, uid, code, now)
		if err != nil {
			results = append(results, map[string]interface{}{"userId": uid, "error": err.Error()})
			continue
		}
		results = append(results, one)
	}
	return map[string]interface{}{"skipped": false, "userCount": len(users), "results": results}, nil
}

func scanUser(ctx context.Context, repo *Repo, strategy StrategyClient, userID int, profile string, now time.Time) (map[string]interface{}, error) {
	scanDate := tradeexec.TodayCN(now).Format("2006-01-02")
	defaultTradeDate := tradeexec.NextCNTradingDay(tradeexec.TodayCN(now)).Format("2006-01-02")
	watch, err := repo.EnabledWatchlist(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(watch) > maxScanSymbols {
		watch = watch[:maxScanSymbols]
	}
	if len(watch) == 0 {
		id, err := repo.UpsertDailyList(ctx, userID, scanDate, defaultTradeDate, profile, "empty", "自选为空，未生成清单", 0)
		if err != nil {
			return nil, err
		}
		_ = repo.ReplaceDailyItems(ctx, id, nil)
		return map[string]interface{}{"listId": id, "userId": userID, "status": "empty", "itemCount": 0}, nil
	}
	var activeWatch []Target
	for _, w := range watch {
		if tradeexec.IsTradingDay(w.Market, now) {
			activeWatch = append(activeWatch, w)
		}
	}
	if len(activeWatch) == 0 {
		id, err := repo.UpsertDailyList(ctx, userID, scanDate, defaultTradeDate, profile, "skipped", "自选标的所属市场今日均非交易日，不生成可交易清单", 0)
		if err != nil {
			return nil, err
		}
		_ = repo.ReplaceDailyItems(ctx, id, nil)
		return map[string]interface{}{"listId": id, "userId": userID, "status": "skipped", "itemCount": 0}, nil
	}
	listTradeDate := tradeexec.NextTradingDay(activeWatch[0].Market, now).Format("2006-01-02")
	signals, err := strategy.Evaluate(ctx, profile, userID, activeWatch)
	if err != nil {
		return nil, err
	}
	nameMap := map[string]string{}
	for _, t := range activeWatch {
		nameMap[t.Symbol+"|"+t.Market] = t.Name
	}
	var buys []DailyItem
	for _, sig := range signals {
		if strings.ToUpper(sig.Signal) != "BUY" {
			continue
		}
		symbol := strings.ToUpper(sig.Symbol)
		market := strings.ToUpper(sig.Market)
		if market == "" {
			market = "US"
		}
		itemTradeDate := tradeexec.NextTradingDay(market, now).Format("2006-01-02")
		buys = append(buys, DailyItem{
			UserID: userID, TradeDate: itemTradeDate, Symbol: symbol, Market: market,
			Name: nameMap[symbol+"|"+market], Signal: "BUY", Score: sig.Score,
			Confidence: sig.Confidence, Reason: sig.Reason, Status: "listed", Side: "BUY", Price: sig.Price,
		})
	}
	if len(buys) == 0 {
		id, err := repo.UpsertDailyList(ctx, userID, scanDate, listTradeDate, profile, "empty", "策略无买入标的，静默不生成可交易清单", 0)
		if err != nil {
			return nil, err
		}
		_ = repo.ReplaceDailyItems(ctx, id, nil)
		return map[string]interface{}{"listId": id, "userId": userID, "status": "empty", "itemCount": 0}, nil
	}
	id, err := repo.UpsertDailyList(ctx, userID, scanDate, listTradeDate, profile, "open",
		"已生成 "+itoa(len(buys))+" 只次日标的", len(buys))
	if err != nil {
		return nil, err
	}
	_ = repo.ReplaceDailyItems(ctx, id, buys)
	return map[string]interface{}{"listId": id, "userId": userID, "status": "open", "itemCount": len(buys)}, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
