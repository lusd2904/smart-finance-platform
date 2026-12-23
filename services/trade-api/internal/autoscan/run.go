package autoscan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/platform"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const (
	minConfidenceDefault = 65
	maxCustomSymbols     = 50
	userLockTTL          = 60 * time.Second
	unlockLuaScript      = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
	renewLuaScript       = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) else return 0 end`
)

// autoscanLockRenewInterval controls the lock-renewal cadence (overridable in unit tests).
var autoscanLockRenewInterval = userLockTTL / 3

type pendingDecisionStore interface {
	InsertPendingDecision(ctx context.Context, userID int, cycleID, symbol, market, side string, qty int, price float64, confidence int, reason, source, errText string) (int64, error)
	FinalizeDecision(ctx context.Context, decisionID int64, userID int, cycleID, symbol, market, side string, qty int, price float64, confidence int, status, reason, source, orderID, errText string) error
}

type sentimentGuardStore interface {
	CheckSentimentGuard(ctx context.Context, userID int, symbol, market string) (bool, string)
}

type haltStateStore interface {
	ReadHaltState(ctx context.Context, haltKey string) (sharedhalt.State, bool, error)
}

type localExposureStore interface {
	LoadTodayLocalBuyRecords(ctx context.Context, userID int) ([]tradeexec.LocalBuyRecord, error)
}

func acquireAutoscanUserLock(ctx context.Context, rdb *redis.Client, userID int, lockToken string) (context.Context, bool, func(), error) {
	lockKey := fmt.Sprintf("sfp:trade:lock:user:%d", userID)
	locked, err := rdb.SetNX(ctx, lockKey, lockToken, userLockTTL).Result()
	if err != nil || !locked {
		return ctx, false, func() {}, err
	}
	lockCtx, cancel := context.WithCancel(ctx)
	stopCh := make(chan struct{})
	interval := autoscanLockRenewInterval
	if interval <= 0 {
		interval = userLockTTL / 3
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		failCount := 0
		for {
			select {
			case <-stopCh:
				return
			case <-lockCtx.Done():
				return
			case <-ticker.C:
				rCtx, rCancel := context.WithTimeout(context.Background(), 2*time.Second)
				val, rerr := rdb.Eval(rCtx, renewLuaScript, []string{lockKey}, lockToken, userLockTTL.Milliseconds()).Int64()
				rCancel()
				if rerr == nil {
					if val != 1 {
						cancel()
						return
					}
					failCount = 0
					continue
				}
				failCount++
				if failCount >= 2 {
					cancel()
					return
				}
			}
		}
	}()
	var once sync.Once
	release := func() {
		once.Do(func() {
			close(stopCh)
			wg.Wait()
			cancel()
			uCtx, uCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer uCancel()
			_, _ = rdb.Eval(uCtx, unlockLuaScript, []string{lockKey}, lockToken).Result()
		})
	}
	return lockCtx, true, release, nil
}

type Keys struct {
	CredentialKey string
	JWTSecret     string
	AppEnv        string
}

// KlineSource queries historical daily bars in batch per market.
type KlineSource interface {
	QueryDailyMany(ctx context.Context, market string, symbols []string, start string, limit int) (map[string][]klineread.Bar, error)
}

// ProfileConfigLoader resolves custom strategy thresholds and factor weights.
type ProfileConfigLoader interface {
	GetStrategyProfileConfig(ctx context.Context, userID int, code string) map[string]interface{}
}

// StrategyEvaluator computes 8-family quantfactor signals locally without remote HTTP calls.
type StrategyEvaluator struct {
	DB       *sql.DB
	Klines   KlineSource
	Profiles ProfileConfigLoader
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

type StrategyRunner interface {
	Evaluate(ctx context.Context, profile string, userID int, targets []platform.Target) ([]StrategySignal, error)
}

type CycleStore interface {
	BoundProfile(ctx context.Context, userID int, override string) string
	LoadSettings(ctx context.Context, userID int) (tradeexec.UserSettings, error)
	LoadCreds(ctx context.Context, userID int, credentialKey, jwtSecret, appEnv string) (tradeexec.Creds, error)
	HeatUniverse(ctx context.Context) ([]platform.Target, error)
	EnabledWatchlist(ctx context.Context, userID int) ([]platform.Target, error)
	TodayStats(ctx context.Context, userID int) (int, float64, error)
	TodayBought(ctx context.Context, userID int) (map[string]struct{}, error)
	InsertDecision(ctx context.Context, userID int, cycleID, symbol, market, side string, qty int, price float64, confidence int, status, reason, source, orderID, errText string) error
	InsertRunLog(ctx context.Context, userID int, row map[string]interface{}) error
}

func (s *StrategyEvaluator) Evaluate(ctx context.Context, profile string, userID int, targets []platform.Target) ([]StrategySignal, error) {
	if s == nil || s.Klines == nil {
		return nil, fmt.Errorf("strategy evaluator kline source is not configured")
	}
	if len(targets) == 0 {
		return nil, nil
	}
	profile = quantfactor.NormalizeProfile(profile)
	var customCfg map[string]interface{}
	if s.Profiles != nil {
		customCfg = s.Profiles.GetStrategyProfileConfig(ctx, userID, profile)
	}

	byMarket := map[string][]string{}
	seen := map[string]struct{}{}
	for _, t := range targets {
		code, mkt := tradeexec.ParseSymbolMarket(t.Symbol, t.Market)
		if code == "" {
			continue
		}
		key := mkt + "|" + code
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		byMarket[mkt] = append(byMarket[mkt], code)
	}

	barsByMarket := map[string]map[string][]klineread.Bar{}
	modelWeightsByMkt := map[string]map[string]float64{}
	for mkt, syms := range byMarket {
		grouped, err := s.Klines.QueryDailyMany(ctx, mkt, syms, "-2y", 260)
		if err != nil {
			return nil, err
		}
		barsByMarket[mkt] = grouped
		modelWeightsByMkt[mkt] = quantfactor.LoadActiveModelWeights(ctx, s.DB, mkt)
	}

	signals := make([]StrategySignal, 0, len(targets))
	for _, t := range targets {
		code, mkt := tradeexec.ParseSymbolMarket(t.Symbol, t.Market)
		if code == "" {
			continue
		}
		rawBars := barsByMarket[mkt][code]
		if len(rawBars) == 0 {
			rawBars = barsByMarket[mkt][t.Symbol]
		}
		qbars := toQuantBars(rawBars)
		evalCfg := quantfactor.MergeEvalConfig(profile, mkt, modelWeightsByMkt[mkt], customCfg)
		res := quantfactor.EvaluateSymbol(code, mkt, profile, qbars, evalCfg)
		if !res.OK {
			signals = append(signals, StrategySignal{
				Symbol: code,
				Market: mkt,
				Signal: "HOLD",
				Reason: res.Reason,
			})
			continue
		}
		price := 0.0
		if res.Price != nil {
			price = *res.Price
		}
		signals = append(signals, StrategySignal{
			Symbol:     code,
			Market:     mkt,
			Signal:     strings.ToUpper(res.Signal),
			Score:      res.Score,
			Confidence: res.Confidence,
			Reason:     res.Reason,
			Price:      price,
		})
	}
	return signals, nil
}

func toQuantBars(bars []klineread.Bar) []quantfactor.Bar {
	out := make([]quantfactor.Bar, 0, len(bars))
	for _, b := range bars {
		if b.Close == nil || *b.Close <= 0 {
			continue
		}
		c := *b.Close
		o := c
		if b.Open != nil && *b.Open > 0 {
			o = *b.Open
		}
		h := math.Max(o, c)
		if b.High != nil && *b.High > 0 {
			h = *b.High
		}
		l := math.Min(o, c)
		if b.Low != nil && *b.Low > 0 {
			l = *b.Low
		}
		v := 0.0
		if b.Volume != nil && *b.Volume > 0 {
			v = *b.Volume
		}
		out = append(out, quantfactor.Bar{
			Date: b.Date, Open: o, High: h, Low: l, Close: c, Volume: v,
		})
	}
	return out
}

type RunInput struct {
	UserID        int
	Profile       string
	Source        string
	Execute       *bool
	CustomSymbols []platform.Target
	CustomConfig  map[string]interface{}
}

func RunWatchlistCycle(ctx context.Context, repo *platform.Repo, broker tradeexec.Broker, strategy *StrategyEvaluator, rdb *redis.Client, keys Keys, in RunInput) (map[string]interface{}, error) {
	var runner StrategyRunner
	if strategy != nil {
		if strategy.Profiles == nil && repo != nil {
			cp := *strategy
			cp.Profiles = repo
			runner = &cp
		} else {
			runner = strategy
		}
	}
	return runWatchlistCycle(ctx, repo, broker, runner, rdb, keys, in)
}

func runWatchlistCycle(ctx context.Context, store CycleStore, broker tradeexec.Broker, strategy StrategyRunner, rdb *redis.Client, keys Keys, in RunInput) (map[string]interface{}, error) {
	started := time.Now().UTC()
	userID := in.UserID
	if userID <= 0 {
		return nil, fmt.Errorf("无法识别用户，禁止执行自动扫描")
	}
	if len(in.CustomSymbols) > maxCustomSymbols {
		return nil, fmt.Errorf("单次自动扫描标的数不能超过 %d 个", maxCustomSymbols)
	}
	profile := store.BoundProfile(ctx, userID, in.Profile)
	settings, setErr := store.LoadSettings(ctx, userID)
	if setErr != nil {
		return nil, fmt.Errorf("加载自动交易配置失败(Fail-Closed): %w", setErr)
	}
	cycleID := fmt.Sprintf("cycle_%s_%s", started.Format("20060102_150405"), uuid.NewString()[:6])
	cfg := tradeexec.MergeRuntimeConfig(in.CustomConfig)
	cfg["strategy_profile"] = profile
	creds, credsErr := store.LoadCreds(ctx, userID, keys.CredentialKey, keys.JWTSecret, keys.AppEnv)
	if credsErr != nil {
		return nil, fmt.Errorf("加载券商凭据失败(Fail-Closed): %w", credsErr)
	}

	targets := resolveTargets(ctx, store, userID, in.CustomSymbols)
	if len(targets) == 0 {
		msg := fmt.Sprintf("用户 %d 扫描池为空（美/港热度 Top50 且无可用自选）。A 股不参与自动交易。", userID)
		finished := time.Now().UTC()
		_ = store.InsertRunLog(ctx, userID, map[string]interface{}{
			"cycle_id": cycleID, "source": in.Source, "strategy_profile": profile,
			"target_count": 0, "evaluated_count": 0, "opportunity_count": 0, "submitted_orders_count": 0,
			"status": "skipped", "message": msg, "started_at": started, "finished_at": finished,
			"guardrail_snapshot": "{}", "candidates_snapshot": "[]", "opportunities_snapshot": "[]", "skipped_reasons": mustJSON([]map[string]string{{"symbol": "*", "reason": msg}}),
		})
		return map[string]interface{}{
			"ok": true, "cycleId": cycleID, "source": in.Source, "submittedOrdersCount": 0,
			"message": msg, "candidates": []interface{}{}, "opportunities": []interface{}{},
			"skippedReasons": []map[string]string{{"symbol": "*", "reason": msg}},
		}, nil
	}

	signals, err := strategy.Evaluate(ctx, profile, userID, targets)
	if err != nil {
		return nil, err
	}
	minConf := asCfgInt(cfg["min_confidence"], minConfidenceDefault)
	candidates := make([]map[string]interface{}, 0, len(signals))
	opportunities := make([]map[string]interface{}, 0)
	for _, item := range signals {
		decision := strings.ToUpper(item.Signal)
		conf := item.Confidence
		// SELL 属风险退出/减仓操作，与 quant-worker 保持一致，不受买入置信度门槛限制。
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
	if in.Execute != nil {
		shouldExecute = *in.Execute
	}
	configured := creds.Configured()
	canSubmit, submitBlock := tradeexec.ResolveSubmitPermission(shouldExecute, configured, settings.AutoTradeEnabled)
	var dbHaltRead sharedhalt.DBReadFunc
	if hs, ok := store.(haltStateStore); ok {
		dbHaltRead = hs.ReadHaltState
	}
	haltState := readHalt(ctx, rdb, dbHaltRead, userID)
	haltMsg := tradeexec.HaltBlockReason(haltState)
	skipped := make([]map[string]string, 0)
	if haltMsg != "" {
		canSubmit = false
		submitBlock = haltMsg
		skipped = append(skipped, map[string]string{"symbol": "*", "reason": haltMsg})
	}

	lockCtx := ctx
	// Acquire user-level distributed lock when execution is permitted so concurrent manual/auto trades serialize cleanly.
	if canSubmit && len(opportunities) > 0 {
		if rdb == nil {
			canSubmit = false
			submitBlock = "停机/锁校验异常(Redis未初始化，Fail-Closed)"
			skipped = append(skipped, map[string]string{"symbol": "*", "reason": submitBlock})
		} else {
			lockToken := uuid.NewString()
			derivedCtx, locked, releaseLock, lerr := acquireAutoscanUserLock(ctx, rdb, userID, lockToken)
			if lerr != nil || !locked {
				canSubmit = false
				submitBlock = "该账户正在处理另一笔交易，跳过本轮自动下单"
				skipped = append(skipped, map[string]string{"symbol": "*", "reason": submitBlock})
			} else {
				lockCtx = derivedCtx
				defer releaseLock()
			}
		}
	}

	// FIX 2026-11-22 (T4): 风控输入读取失败 Fail-Closed。
	riskBlock := func(reason string) {
		if canSubmit {
			canSubmit = false
			submitBlock = reason
			skipped = append(skipped, map[string]string{"symbol": "*", "reason": reason})
		}
	}
	fx := tradeexec.NewFxRates()
	var account tradeexec.Account
	var positions []tradeexec.Position
	var todayOrdersList []tradeexec.Order
	if configured {
		if quotes, qerr := broker.RealtimeQuotes(ctx, creds, []string{"USDHKD", "USDCNH"}, "US"); qerr == nil {
			fx.USDHKD, fx.Sources["USDHKD"] = tradeexec.PickRateFromQuotes(quotes, "USDHKD", tradeexec.FallbackUSDHKD)
			fx.USDCNY, fx.Sources["USDCNH"] = tradeexec.PickRateFromQuotes(quotes, "USDCNH", tradeexec.FallbackUSDCNY)
		}
		if acct, aerr := broker.AccountBalance(ctx, creds); aerr == nil {
			account = acct
		} else {
			riskBlock("账户资金查询失败(Fail-Closed)，已阻断本轮自动交易")
		}
	}
	netAssets := tradeexec.PickNetAssets(account, fx)
	availableCash := tradeexec.PickAvailableCash(account, fx)
	maxDaily := tradeexec.DailyBuyCap(netAssets, settings.DailyBuyRatio)
	maxPerSymbol := tradeexec.SymbolPositionCap(netAssets, settings.MaxSymbolPositionPct)
	dbTodayOrders, dbTodayNotional, statsErr := store.TodayStats(ctx, userID)
	if statsErr != nil {
		riskBlock("日内风控统计读取失败(Fail-Closed)，已阻断本轮自动交易")
	}
	todayOrders := dbTodayOrders
	todayNotional := dbTodayNotional
	var localExposureRecords []tradeexec.LocalBuyRecord
	if canSubmit && len(opportunities) > 0 {
		if expStore, ok := store.(localExposureStore); ok {
			recs, lerr := expStore.LoadTodayLocalBuyRecords(lockCtx, userID)
			if lerr != nil {
				riskBlock("当日委托敞口读取失败(Fail-Closed)，已阻断本轮自动交易")
			} else {
				localExposureRecords = recs
			}
		}
	}

	if canSubmit && len(opportunities) > 0 {
		if pos, perr := broker.Positions(lockCtx, creds); perr == nil {
			positions = pos
		} else {
			riskBlock("持仓查询失败(Fail-Closed)，已阻断本轮自动交易")
		}
		if orders, oerr := broker.TodayOrders(lockCtx, creds); oerr == nil {
			todayOrdersList = orders
			exp := tradeexec.MergeTodayBuyExposure(orders, localExposureRecords, fx)
			if exp.OrderCount > todayOrders {
				todayOrders = exp.OrderCount
			}
			if exp.BuyNotionalUSD > todayNotional {
				todayNotional = exp.BuyNotionalUSD
			}
		} else {
			riskBlock("当日委托查询失败(Fail-Closed)，已阻断本轮自动交易")
		}
	}

	posPriceMap := map[string]float64{}
	if configured && len(positions) > 0 {
		posByMkt := map[string][]string{}
		seenPos := map[string]struct{}{}
		for _, pos := range positions {
			if pos.Symbol == "" {
				continue
			}
			code, mkt := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
			lb := tradeexec.ToLongbridgeSymbol(code, mkt)
			key := mkt + "|" + lb
			if _, ok := seenPos[key]; ok {
				continue
			}
			seenPos[key] = struct{}{}
			posByMkt[mkt] = append(posByMkt[mkt], lb)
		}
		for mkt, syms := range posByMkt {
			if qs, qerr := broker.RealtimeQuotes(lockCtx, creds, syms, mkt); qerr == nil {
				for _, q := range qs {
					px := q.LastDone
					if px <= 0 {
						px = q.Last
					}
					if px <= 0 {
						continue
					}
					posPriceMap[strings.ToUpper(strings.TrimSpace(q.Symbol))] = px
					qCode, qMkt := tradeexec.ParseSymbolMarket(q.Symbol, mkt)
					if qCode != "" {
						posPriceMap[strings.ToUpper(qCode)] = px
						posPriceMap[strings.ToUpper(tradeexec.ToLongbridgeSymbol(qCode, qMkt))] = px
					}
				}
			}
		}
	}
	totalMV := tradeexec.TotalPositionMarketValue(positions, &fx, posPriceMap)
	grossRoom := tradeexec.RemainingGrossRoom(netAssets, totalMV, tradeexec.MaxGrossExposurePct)
	maxDailyOrders := tradeexec.MaxDailyOrdersFromConfig(cfg)

	// Separate buy-only blocks from SELL so full exposure / low cash never prevents SELL exits.
	buyBlockReason := ""
	if canSubmit && len(opportunities) > 0 {
		if netAssets <= 0 {
			buyBlockReason = fmt.Sprintf("账户净资产为 0，无法按仓位 %d%% 计算日内买入额度", int(settings.DailyBuyRatio*100))
		} else if grossRoom < tradeexec.MinTargetAmountUSD {
			buyBlockReason = fmt.Sprintf("总持仓 $%.0f 已达或超过净资产 $%.0f，停止买入", totalMV, netAssets)
		} else if availableCash < tradeexec.MinTargetAmountUSD {
			buyBlockReason = fmt.Sprintf("可用现金不足 ($%.2f)，停止买入", availableCash)
		}
	}

	submitted := 0
	todayBought, boughtErr := store.TodayBought(lockCtx, userID)
	if boughtErr != nil {
		riskBlock("当日已买标的读取失败(Fail-Closed)，已阻断本轮自动交易")
	} else if len(localExposureRecords) > 0 || len(todayOrdersList) > 0 {
		exp := tradeexec.MergeTodayBuyExposure(todayOrdersList, localExposureRecords, fx)
		if len(exp.BoughtSymbols) > 0 {
			if todayBought == nil {
				todayBought = map[string]struct{}{}
			}
			for symKey := range exp.BoughtSymbols {
				todayBought[symKey] = struct{}{}
			}
		}
	}
	maxSymbols := asCfgInt(cfg["max_symbols"], 3)
	source := in.Source
	if source == "" {
		source = "manual_api"
	}

	if canSubmit && len(opportunities) > 0 {
		// Filter actionable candidates BEFORE truncating to maxSymbols so blocked/held symbols do not starve eligible ones.
		actionable := make([]map[string]interface{}, 0, len(opportunities))
		for _, opp := range opportunities {
			symbol := fmt.Sprint(opp["symbol"])
			market := fmt.Sprint(opp["market"])
			side := strings.ToUpper(fmt.Sprint(opp["signal"]))
			if side == "SELL" {
				pos := tradeexec.MatchPosition(positions, symbol, market)
				availSell := tradeexec.SellableQuantity(pos) - tradeexec.OpenSellQuantity(todayOrdersList, symbol, market)
				if int(availSell) <= 0 {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "无可卖可用持仓或已有在途卖单，跳过卖出"})
					continue
				}
				actionable = append(actionable, opp)
				continue
			}
			// BUY pre-filter
			if buyBlockReason != "" {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": buyBlockReason})
				continue
			}
			if !tradeexec.IsAutoTradeMarket(market, symbol) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "A股不参与自动交易"})
				continue
			}
			if tradeexec.ShouldSkipDuplicateBuyMarket(symbol, market, todayBought) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "今日已买入该标的，跳过重复加仓"})
				continue
			}
			pos := tradeexec.MatchPosition(positions, symbol, market)
			if tradeexec.ShouldSkipHeldBuy(pos) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "已持有该标的，跳过重复买入"})
				continue
			}
			if sg, ok := store.(sentimentGuardStore); ok {
				if blocked, guardReason := sg.CheckSentimentGuard(lockCtx, userID, symbol, market); blocked {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": guardReason})
					continue
				}
			}
			actionable = append(actionable, opp)
		}

		if len(actionable) > maxSymbols {
			actionable = actionable[:maxSymbols]
		}

		// Group quote fetches by market instead of sending HK/other symbols under "US".
		priceMap := map[string]float64{}
		byMarket := map[string][]string{}
		seenQuote := map[string]struct{}{}
		for _, opp := range actionable {
			sym := fmt.Sprint(opp["symbol"])
			mkt := fmt.Sprint(opp["market"])
			lb := tradeexec.ToLongbridgeSymbol(sym, mkt)
			key := mkt + "|" + lb
			if _, ok := seenQuote[key]; ok {
				continue
			}
			seenQuote[key] = struct{}{}
			byMarket[mkt] = append(byMarket[mkt], lb)
		}
		var allQuotes []tradeexec.Quote
		for mkt, syms := range byMarket {
			if quotes, qerr := broker.RealtimeQuotes(lockCtx, creds, syms, mkt); qerr == nil {
				allQuotes = append(allQuotes, quotes...)
			}
		}
		for _, opp := range actionable {
			sym := fmt.Sprint(opp["symbol"])
			mkt := fmt.Sprint(opp["market"])
			priceMap[sym+"|"+mkt] = tradeexec.QuoteLastForSymbol(allQuotes, sym, mkt, len(byMarket[mkt]))
		}

		for _, opp := range actionable {
			symbol := fmt.Sprint(opp["symbol"])
			market := fmt.Sprint(opp["market"])
			side := strings.ToUpper(fmt.Sprint(opp["signal"]))
			signalPrice, _ := opp["price"].(float64)

			if todayOrders >= maxDailyOrders {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("已达日内最大订单数限制 (%d/%d)", todayOrders, maxDailyOrders)})
				continue
			}
			rt := priceMap[symbol+"|"+market]
			if rt <= 0 {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "未能获取券商有效盘中实时报价，为防滑点拒绝下单"})
				continue
			}
			if tradeexec.SlippageExceeded(signalPrice, rt, 0.03) {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "实时价偏离信号价过大"})
				continue
			}

			orderPrice := tradeexec.CollarLimitPrice(rt, side, market, 0.015)
			if orderPrice <= 0 {
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "委托价无效，跳过下单"})
				continue
			}

			quantity := 0
			if side == "SELL" {
				pos := tradeexec.MatchPosition(positions, symbol, market)
				availSell := tradeexec.SellableQuantity(pos) - tradeexec.OpenSellQuantity(todayOrdersList, symbol, market)
				quantity = int(availSell)
				if quantity <= 0 {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "无可卖可用持仓或已有在途卖单，跳过卖出"})
					continue
				}
			} else {
				if reason := tradeexec.CheckDailyLimits(todayOrders, maxDailyOrders, todayNotional, maxDaily); reason != "" {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": reason})
					continue
				}
				pos := tradeexec.MatchPosition(positions, symbol, market)
				existing := tradeexec.ExistingPositionMarketValue(pos, rt, &fx)
				room := tradeexec.SymbolBuyRoom(netAssets, settings.MaxSymbolPositionPct, existing)
				if room < tradeexec.MinTargetAmountUSD {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("已达单标的仓位上限 (%d%% NAV)", int(settings.MaxSymbolPositionPct*100))})
					continue
				}
				remainingDaily := maxDaily - todayNotional
				if remainingDaily < 0 {
					remainingDaily = 0
				}
				grossRoom = tradeexec.RemainingGrossRoom(netAssets, totalMV, tradeexec.MaxGrossExposurePct)
				target := remainingDaily
				if room < target {
					target = room
				}
				if grossRoom < target {
					target = grossRoom
				}
				if availableCash < target {
					target = availableCash
				}
				if target < tradeexec.MinTargetAmountUSD {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": fmt.Sprintf("剩余额度不足 ($%.2f)：日内/单票/总仓位/现金", target)})
					continue
				}
				lot := tradeexec.ResolveLotSize(lockCtx, broker, creds, symbol, market)
				quantity = tradeexec.BuyQuantityWithLot(target, orderPrice, market, lot, fx)
				if quantity <= 0 {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "可买数量不足1手，跳过下单"})
					continue
				}
				buyNotionalUSD := fx.OrderNotionalUSD(float64(quantity), orderPrice, market)
				if reason := tradeexec.BuyBlockedReason(buyNotionalUSD, netAssets, availableCash, totalMV, existing, todayNotional, settings.DailyBuyRatio, settings.MaxSymbolPositionPct); reason != "" {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": reason})
					continue
				}
			}

			if lockCtx.Err() != nil {
				reason := "账户交易锁续期失效或请求已取消(Fail-Closed)，已终止自动下单"
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": reason})
				submitBlock = reason
				canSubmit = false
				break
			}
			code, _ := tradeexec.ParseSymbolMarket(symbol, market)
			clientOrderID := fmt.Sprintf("auto_%s_%s", cycleID, code)
			conf := int(asFloat(opp["confidence"]))
			reasonStr := fmt.Sprint(opp["reason"])
			var decisionID int64
			if pstore, ok := store.(pendingDecisionStore); ok {
				var derr error
				decisionID, derr = pstore.InsertPendingDecision(lockCtx, userID, cycleID, symbol, market, side, quantity, orderPrice, conf, reasonStr, source, "cid="+clientOrderID)
				if derr != nil {
					skipped = append(skipped, map[string]string{"symbol": symbol, "reason": "委托意向落库失败(Fail-Closed)，已终止自动下单"})
					submitBlock = "委托意向落库失败(Fail-Closed)，已阻断本轮后续下单"
					canSubmit = false
					break
				}
			}
			if lockCtx.Err() != nil {
				reason := "账户交易锁续期失效或请求已取消(Fail-Closed)，已终止自动下单"
				skipped = append(skipped, map[string]string{"symbol": symbol, "reason": reason})
				submitBlock = reason
				canSubmit = false
				if pstore, ok := store.(pendingDecisionStore); ok && decisionID > 0 {
					finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					_ = pstore.FinalizeDecision(finCtx, decisionID, userID, cycleID, symbol, market, side, quantity, orderPrice, conf, "cancelled", reasonStr, source, "", reason)
					finCancel()
				}
				break
			}
			submitCtx, submitCancel := context.WithTimeout(context.WithoutCancel(tradeexec.WithHaltUserID(lockCtx, int64(userID))), 30*time.Second)
			res := broker.SubmitOrder(submitCtx, creds, tradeexec.SubmitReq{
				Symbol: symbol, Side: side, Quantity: float64(quantity), OrderType: "LO", Price: orderPrice, Market: market,
				ClientOrderID: clientOrderID,
			})
			submitCancel()
			status := "rejected"
			orderID := ""
			errText := res.Message
			if res.OK {
				status = "submitted"
				orderID = res.OrderID
				errText = ""
				submitted++
				todayOrders++
				notionalUSD := fx.OrderNotionalUSD(float64(quantity), orderPrice, market)
				if side == "SELL" {
					// 卖出委托尚未成交/交割，不预先虚增可用现金或扣减总持仓市值，仅登记在途卖单。
					todayOrdersList = append(todayOrdersList, tradeexec.Order{
						OrderID: orderID, Symbol: tradeexec.ToLongbridgeSymbol(symbol, market),
						Side: "Sell", Status: "Submitted", Quantity: float64(quantity), Price: orderPrice,
					})
				} else {
					todayNotional += notionalUSD
					if todayBought == nil {
						todayBought = map[string]struct{}{}
					}
					todayBought[code] = struct{}{}
					totalMV += notionalUSD
					availableCash -= notionalUSD
				}
			} else if res.Unknown {
				// FIX 2026-11-22 (T3): 结果未知的委托计入风控、持仓占用与 cid 留痕，等待对账。
				status = "unknown"
				errText = fmt.Sprintf("cid=%s 下单结果未知，待对账: %s", clientOrderID, res.Message)
				notionalUSD := fx.OrderNotionalUSD(float64(quantity), orderPrice, market)
				todayOrders++
				if side == "SELL" {
					todayOrdersList = append(todayOrdersList, tradeexec.Order{
						Symbol: tradeexec.ToLongbridgeSymbol(symbol, market),
						Side:   "Sell", Status: "Submitted", Quantity: float64(quantity), Price: orderPrice,
					})
				} else {
					todayNotional += notionalUSD
					totalMV += notionalUSD
					availableCash -= notionalUSD
					if todayBought == nil {
						todayBought = map[string]struct{}{}
					}
					todayBought[code] = struct{}{}
				}
			}
			finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if pstore, ok := store.(pendingDecisionStore); ok && decisionID > 0 {
				_ = pstore.FinalizeDecision(finCtx, decisionID, userID, cycleID, symbol, market, side, quantity, orderPrice, conf, status, reasonStr, source, orderID, errText)
			} else {
				_ = store.InsertDecision(finCtx, userID, cycleID, symbol, market, side, quantity, orderPrice, conf, status, reasonStr, source, orderID, errText)
			}
			finCancel()
		}
	}

	finished := time.Now().UTC()
	guard := map[string]interface{}{
		"todayOrdersCount": todayOrders, "maxDailyOrders": maxDailyOrders,
		"todayNotionalAmount": todayNotional, "maxDailyNotionalAmount": maxDaily,
		"maxSymbols": maxSymbols, "maxAmountPerSymbol": maxPerSymbol,
		"netAssets": netAssets, "availableCash": availableCash,
		"autoTradeEnabled": settings.AutoTradeEnabled, "configured": configured,
		"submitAllowed": canSubmit, "submitBlockReason": submitBlock,
		"fxRates": fx.Snapshot(),
	}
	msg := fmt.Sprintf("扫描 %d 标的，机会 %d，提交 %d", len(targets), len(opportunities), submitted)
	_ = store.InsertRunLog(ctx, userID, map[string]interface{}{
		"cycle_id": cycleID, "source": source, "strategy_profile": profile,
		"target_count": len(targets), "evaluated_count": len(candidates), "opportunity_count": len(opportunities),
		"submitted_orders_count": submitted, "status": "completed",
		"guardrail_snapshot": mustJSON(guard), "candidates_snapshot": mustJSON(candidates),
		"opportunities_snapshot": mustJSON(opportunities), "skipped_reasons": mustJSON(skipped),
		"message": msg, "started_at": started, "finished_at": finished,
	})
	return map[string]interface{}{
		"ok": true, "cycleId": cycleID, "source": source, "strategyProfile": profile,
		"targetCount": len(targets), "evaluatedCount": len(candidates),
		"opportunityCount": len(opportunities), "submittedOrdersCount": submitted,
		"submitAllowed": canSubmit, "message": msg,
		"durationSeconds": finished.Sub(started).Seconds(),
	}, nil
}

func resolveTargets(ctx context.Context, store CycleStore, userID int, custom []platform.Target) []platform.Target {
	if len(custom) > 0 {
		return mergeTargets(custom)
	}
	heat, _ := store.HeatUniverse(ctx)
	watch, _ := store.EnabledWatchlist(ctx, userID)
	return mergeTargets(heat, watch)
}

func mergeTargets(parts ...[]platform.Target) []platform.Target {
	seen := map[string]struct{}{}
	var out []platform.Target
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
			out = append(out, platform.Target{Symbol: code, Market: mkt, Name: t.Name})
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
	conf := asFloat(row["confidence"])
	score := 0.0
	if m, ok := row["score"].(map[string]interface{}); ok {
		score = asFloat(m["total"])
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

func asFloat(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return 0
	}
}

// readHalt enforces Fail-Closed semantics across global and per-user halt keys
// via sfpshared/halt.ReadFailClosedWithDB (Redis cache + MySQL trade_halt_state fallback).
func readHalt(ctx context.Context, rdb *redis.Client, dbRead sharedhalt.DBReadFunc, userID int) tradeexec.HaltState {
	var readFn sharedhalt.ReadFunc
	if rdb != nil {
		readFn = func(c context.Context, k string) (string, error) {
			return rdb.Get(c, k).Result()
		}
	}
	isMiss := func(err error) bool {
		return errors.Is(err, redis.Nil)
	}
	var st sharedhalt.State
	if userID > 0 {
		st, _ = sharedhalt.ReadFailClosedWithDB(ctx, readFn, isMiss, dbRead, int64(userID))
	} else {
		st, _ = sharedhalt.ReadFailClosedWithDB(ctx, readFn, isMiss, dbRead)
	}
	return tradeexec.HaltState{Halted: st.Halted, Reason: st.Reason, By: st.By, At: st.At}
}

func mustJSON(v interface{}) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
