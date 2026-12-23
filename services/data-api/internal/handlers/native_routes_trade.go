package handlers

// Longbridge config/test handlers, daily list execution, and position monitor routes.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

func (s *Server) LongbridgeConfigGet(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
	cfg, err := s.DB.GetLongbridgeConfig(r.Context(), userID, credKey, jwtSecret, appEnv)
	if err != nil {
		response.Error(w, "长桥配置查询失败")
		return
	}
	Success(w, s.DB.ToConfigModel(cfg))
}

func (s *Server) LongbridgeConfigPut(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	body, err := readJSONBody(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
	cfg, prevErr := s.DB.GetLongbridgeConfig(r.Context(), userID, credKey, jwtSecret, appEnv)
	if prevErr != nil {
		if errors.Is(prevErr, sql.ErrNoRows) {
			cfg = store.LongbridgeConfig{
				UserID:               userID,
				Region:               "cn",
				DailyBuyRatio:        0.20,
				MaxSymbolPositionPct: 0.10,
			}
		} else {
			slog.Error("load existing longbridge config failed", "userId", userID, "err", prevErr)
			response.Error(w, "读取现有长桥配置失败，已中止保存以防覆盖配置")
			return
		}
	}
	cfg.UserID = userID
	cfg.AppKey = jsonString(body["appKey"])
	cfg.AppSecret = jsonString(body["appSecret"])
	cfg.AccessToken = jsonString(body["accessToken"])
	if v, ok := body["region"]; ok && jsonString(v) != "" {
		cfg.Region = jsonString(v)
	}
	if v, ok := body["autoTradeEnabled"]; ok {
		cfg.AutoTradeEnabled = v == true
	}
	if _, ok := body["dailyBuyRatio"]; ok {
		cfg.DailyBuyRatio = floatOr(body["dailyBuyRatio"], cfg.DailyBuyRatio)
	}
	if _, ok := body["maxSymbolPositionPct"]; ok {
		cfg.MaxSymbolPositionPct = floatOr(body["maxSymbolPositionPct"], cfg.MaxSymbolPositionPct)
	}
	if err := s.DB.SaveLongbridgeConfig(r.Context(), userID, cfg, credKey, jwtSecret, appEnv); err != nil {
		err = tradeexec.ClassifyBrokerError(err)
		if tradeexec.IsBrokerTokenExpired(err) {
			writeEnvelope(w, http.StatusOK, envelope{
				Code: tradeexec.BrokerTokenExpiredCode, Msg: err.Error(), Success: false,
				Time: time.Now().Format(time.RFC3339),
			})
			return
		}
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	writeEnvelope(w, http.StatusOK, envelope{Code: 200, Msg: "保存成功", Success: true, Time: time.Now().Format(time.RFC3339)})
}

func (s *Server) LongbridgeTest(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
	creds, err := s.DB.LoadLongbridgeCreds(r.Context(), userID, credKey, jwtSecret, appEnv)
	if err != nil {
		response.Error(w, "凭据读取失败")
		return
	}
	if !creds.Configured() {
		Success(w, map[string]interface{}{"configured": false, "connected": false, "message": "长桥凭据未配置"})
		return
	}
	broker := s.broker()
	acct, err := broker.AccountBalance(r.Context(), creds)
	if err != nil {
		err = tradeexec.ClassifyBrokerError(err)
		if tradeexec.IsBrokerTokenExpired(err) {
			writeEnvelope(w, http.StatusOK, envelope{
				Code: tradeexec.BrokerTokenExpiredCode, Msg: err.Error(), Success: false,
				Time: time.Now().Format(time.RFC3339),
			})
			return
		}
		if tradeexec.IsBrokerTokenRejected(err) {
			writeEnvelope(w, http.StatusOK, envelope{
				Code: tradeexec.BrokerTokenInvalidCode, Msg: err.Error(), Success: false,
				Time: time.Now().Format(time.RFC3339),
			})
			return
		}
		Success(w, map[string]interface{}{
			"configured": true, "connected": false, "region": creds.Region,
			"message": firstNonEmpty(httpx.PublicErrorMsg("data-api", err), acct.Message, "连通性测试失败"),
		})
		return
	}
	if !acct.Configured {
		Success(w, map[string]interface{}{
			"configured": true, "connected": false, "region": creds.Region,
			"message": firstNonEmpty(acct.Message, "连通性测试失败"),
		})
		return
	}
	Success(w, map[string]interface{}{
		"configured": true, "connected": true, "source": creds.Source, "region": creds.Region,
		"message": "长桥连接正常",
	})
}

func (s *Server) DailyListOpen(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	body, err := readJSONBody(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	itemIDs := parseIDList(body["itemIds"], body["ids"])
	if len(itemIDs) == 0 {
		response.Error(w, "请先勾选标的，禁止整表默认全开")
		return
	}
	if len(itemIDs) > 20 {
		response.Error(w, "单次最多勾选 20 个标的")
		return
	}
	seenIDs := make(map[int64]struct{}, len(itemIDs))
	dedupIDs := make([]int64, 0, len(itemIDs))
	for _, id := range itemIDs {
		if id <= 0 {
			continue
		}
		if _, dup := seenIDs[id]; dup {
			continue
		}
		seenIDs[id] = struct{}{}
		dedupIDs = append(dedupIDs, id)
	}
	itemIDs = dedupIDs
	if len(itemIDs) == 0 {
		response.Error(w, "请先勾选有效标的")
		return
	}
	if haltMsg := tradeexec.HaltBlockReason(s.readHalt(r.Context(), userID)); haltMsg != "" {
		response.Error(w, haltMsg)
		return
	}
	execBaseCtx, cancelExec := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancelExec()
	lockCtx, unlock, lockErr := s.acquireUserLock(execBaseCtx, userID)
	if lockErr != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", lockErr))
		return
	}
	defer unlock()

	listID, _, err := s.DB.LatestOpenDailyListID(lockCtx, userID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	ready, reason := s.DB.AccountTradeReady(lockCtx, userID)
	if !ready {
		response.Error(w, reason)
		return
	}
	credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
	creds, _ := s.DB.LoadLongbridgeCreds(lockCtx, userID, credKey, jwtSecret, appEnv)
	broker := s.broker()
	autoJoin := body["autoJoin"] == true
	outcomes := []map[string]interface{}{}
	for _, itemID := range itemIDs {
		item, err := s.DB.GetDailyListItem(lockCtx, itemID, userID)
		if err != nil || fmt.Sprint(item["listId"]) != fmt.Sprint(listID) {
			outcomes = append(outcomes, map[string]interface{}{"itemId": itemID, "ok": false, "message": "条目不属于当前清单"})
			continue
		}
		if autoJoin {
			_ = s.DB.AddQuantWatchlistSymbol(lockCtx, userID, jsonString(item["symbol"]), jsonString(item["market"]), "次日清单自动交易")
		}
		out := s.placeDailyListOrderWithStore(lockCtx, s.DB, broker, creds, userID, item)
		outcomes = append(outcomes, out)
	}
	if autoJoin {
		_ = s.DB.UpdateDailyListAuto(lockCtx, listID, true)
	}
	list, _ := s.DB.DailyListLatest(lockCtx, userID)
	SuccessMsg(w, "已提交勾选标的", map[string]interface{}{"list": list["list"], "outcomes": outcomes})
}

func (s *Server) DailyListAuto(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	body, err := readJSONBody(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	enabled := true
	if v, ok := body["enabled"]; ok {
		enabled = v == true
	}
	list, err := s.DB.DailyListLatest(r.Context(), userID)
	if err != nil || list["empty"] == true {
		response.Error(w, "暂无清单")
		return
	}
	listMap, _ := list["list"].(map[string]interface{})
	listID, _ := listMap["listId"].(int64)
	if enabled {
		ready, reason := s.DB.AccountTradeReady(r.Context(), userID)
		if !ready {
			response.Error(w, reason)
			return
		}
	}
	itemIDs := parseIDList(body["itemIds"])
	_ = s.DB.UpdateDailyListAuto(r.Context(), listID, enabled)
	_ = s.DB.SetDailyListItemAuto(r.Context(), listID, itemIDs, enabled)
	if enabled {
		for _, id := range itemIDs {
			item, err := s.DB.GetDailyListItem(r.Context(), id, userID)
			if err == nil {
				_ = s.DB.AddQuantWatchlistSymbol(r.Context(), userID, fmt.Sprint(item["symbol"]), fmt.Sprint(item["market"]), "次日清单自动交易")
			}
		}
	}
	updated, _ := s.DB.DailyListLatest(r.Context(), userID)
	Success(w, updated["list"])
}

func (s *Server) broker() tradeexec.Broker {
	if s.Broker != nil {
		return s.Broker
	}
	return tradeexec.NewSDKBrokerWithHalt(s.BrokerHaltCheck)
}

// BrokerHaltCheck enforces Fail-Closed global & user-level halt checks inside SDKBroker.SubmitOrder.
func (s *Server) BrokerHaltCheck(ctx context.Context) (tradeexec.HaltState, error) {
	uid := tradeexec.HaltUserIDFromContext(ctx)
	if uid <= 0 {
		if u := auth.UserFrom(ctx); u != nil && u.UserID > 0 {
			uid = u.UserID
		}
	}
	h := s.readHalt(ctx, uid)
	if h.Halted {
		return h, nil
	}
	return tradeexec.HaltState{}, nil
}

func (s *Server) readHalt(ctx context.Context, userID int64) tradeexec.HaltState {
	if s == nil {
		return tradeexec.HaltState{Halted: true, Reason: "停机状态校验异常(服务未初始化，Fail-Closed)"}
	}
	var readFn sharedhalt.ReadFunc
	if s.Cache != nil && s.Cache.Client() != nil {
		rdb := s.Cache.Client()
		readFn = func(c context.Context, k string) (string, error) {
			return rdb.Get(c, k).Result()
		}
	}
	var dbReadFn sharedhalt.DBReadFunc
	if s.DB != nil && s.DB.SQL() != nil {
		dbReadFn = s.DB.ReadHaltState
	}
	st, _ := sharedhalt.ReadFailClosedWithDB(ctx, readFn, func(err error) bool {
		return err == redis.Nil
	}, dbReadFn, userID)
	return tradeexec.HaltState{Halted: st.Halted, Reason: st.Reason, By: st.By, At: st.At}
}

func (s *Server) acquireUserLock(ctx context.Context, userID int64) (context.Context, func(), error) {
	if s == nil || s.Cache == nil || s.Cache.Client() == nil {
		return ctx, func() {}, fmt.Errorf("交易锁校验异常(Redis未初始化，Fail-Closed)")
	}
	rdb := s.Cache.Client()
	lockKey := fmt.Sprintf("sfp:trade:lock:user:%d", userID)
	lockToken := fmt.Sprintf("%d-%d", userID, time.Now().UnixNano())
	ok, err := rdb.SetNX(ctx, lockKey, lockToken, tradeLockTTL).Result()
	if err != nil {
		return ctx, func() {}, fmt.Errorf("获取账户交易锁失败: %w", err)
	}
	if !ok {
		return ctx, func() {}, fmt.Errorf("该账户正在处理另一笔委托，请稍后重试")
	}
	lockCtx, cancelLock := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-lockCtx.Done():
				return
			case <-ticker.C:
				rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
				res, rerr := rdb.Eval(rCtx, renewLuaScript, []string{lockKey}, lockToken, int64(tradeLockTTL/time.Millisecond)).Int64()
				rCancel()
				if rerr != nil || res == 0 {
					slog.Error("trade lock renewal failed; canceling execution context", "userId", userID, "res", res, "err", rerr)
					cancelLock()
					return
				}
			}
		}
	}()
	return lockCtx, func() {
		close(doneCh)
		cancelLock()
		uCtx, uCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = rdb.Eval(uCtx, unlockLuaScript, []string{lockKey}, lockToken).Result()
		uCancel()
	}, nil
}

func persistDailyListStatus(ctx context.Context, db dailyTradeStore, itemID int64, status, orderID, errText string, qty int) {
	uCtx, uCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer uCancel()
	if err := db.UpdateDailyListItem(uCtx, itemID, status, orderID, errText, qty); err != nil {
		slog.Error("persist daily list status failed", "itemId", itemID, "status", status, "orderId", orderID, "err", err)
	}
}

type localBuyExposureLoader interface {
	LoadTodayLocalBuyRecords(ctx context.Context, userID, excludeDailyListItemID int64) ([]tradeexec.LocalBuyRecord, error)
}

func (s *Server) placeDailyListOrderWithStore(ctx context.Context, db dailyTradeStore, broker tradeexec.Broker, creds tradeexec.Creds, userID int64, item map[string]interface{}) map[string]interface{} {
	itemIDVal, _ := toFloat64(item["itemId"])
	itemIDInt := int64(itemIDVal)
	listIDVal, _ := toFloat64(item["listId"])
	listIDInt := int64(listIDVal)
	symbol := fmt.Sprint(item["symbol"])
	market := strings.ToUpper(strings.TrimSpace(fmt.Sprint(item["market"])))
	if market == "" {
		market = "US"
	}
	status := fmt.Sprint(item["status"])
	if status == "submitted" || status == "filled" {
		return map[string]interface{}{"itemId": itemIDInt, "ok": true, "idempotent": true, "message": "当日已下单", "orderId": item["orderId"]}
	}
	if status == "submitting" || status == "unknown" {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": "订单正在提交或待对账，请勿重复下单"}
	}
	if status == "skipped" {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": item["error"]}
	}
	if conflict := tradeexec.ValidateSymbolMarketConflict(symbol, market); conflict != "" {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": conflict}
	}

	if haltMsg := tradeexec.HaltBlockReason(s.readHalt(ctx, userID)); haltMsg != "" {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": haltMsg}
	}

	// Atomic SQL claim prevents concurrent requests from double-submitting the same item.
	claimed, err := db.ClaimDailyListItem(ctx, itemIDInt, userID)
	if err != nil {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": httpx.PublicErrorMsg("data-api", fmt.Errorf("锁定清单条目失败: %w", err))}
	}
	if !claimed {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": "条目已被处理或正在提交中"}
	}

	if !creds.Configured() {
		msg := "长桥凭据未配置"
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	settings := db.LoadTradeSettings(ctx, userID)
	if !settings.AutoTradeEnabled {
		msg := "当前账户未开启自动交易，已跳过委托"
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	if blocked, guardReason := db.CheckSentimentGuard(ctx, userID, symbol, market); blocked {
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", guardReason, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": guardReason}
	}

	fx := tradeexec.NewFxRates()
	if fxQuotes, qerr := broker.RealtimeQuotes(ctx, creds, []string{"USDHKD", "USDCNH"}, "US"); qerr == nil {
		fx.USDHKD, fx.Sources["USDHKD"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDHKD", tradeexec.FallbackUSDHKD)
		fx.USDCNY, fx.Sources["USDCNH"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDCNH", tradeexec.FallbackUSDCNY)
	}

	acct, aerr := broker.AccountBalance(ctx, creds)
	if aerr != nil || !acct.Configured {
		msg := httpx.PublicErrorMsg("data-api", fmt.Errorf("获取账户资金失败: %w", aerr))
		persistDailyListStatus(ctx, db, itemIDInt, "queued", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	positions, perr := broker.Positions(ctx, creds)
	if perr != nil {
		msg := httpx.PublicErrorMsg("data-api", fmt.Errorf("获取持仓失败: %w", perr))
		persistDailyListStatus(ctx, db, itemIDInt, "queued", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	todayOrders, oerr := broker.TodayOrders(ctx, creds)
	if oerr != nil {
		msg := httpx.PublicErrorMsg("data-api", fmt.Errorf("获取当日订单失败: %w", oerr))
		persistDailyListStatus(ctx, db, itemIDInt, "queued", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}

	var localRecords []tradeexec.LocalBuyRecord
	if loader, ok := db.(localBuyExposureLoader); ok {
		var lerr error
		localRecords, lerr = loader.LoadTodayLocalBuyRecords(ctx, userID, itemIDInt)
		if lerr != nil {
			msg := httpx.PublicErrorMsg("data-api", fmt.Errorf("获取本地当日委托敞口失败: %w", lerr))
			persistDailyListStatus(ctx, db, itemIDInt, "queued", "", msg, 0)
			return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
		}
	}
	exposure := tradeexec.MergeTodayBuyExposure(todayOrders, localRecords, fx)

	if pos := tradeexec.MatchPosition(positions, symbol, market); tradeexec.ShouldSkipHeldBuy(pos) {
		msg := "已持有该标的，跳过重复买入"
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	if tradeexec.ShouldSkipDuplicateBuyMarket(symbol, market, exposure.BoughtSymbols) {
		msg := "当日已存在该标的买入委托，跳过重复买入"
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}

	quotes, qerr := broker.RealtimeQuotes(ctx, creds, []string{symbol}, market)
	if qerr != nil {
		msg := httpx.PublicErrorMsg("data-api", fmt.Errorf("获取实时行情失败，跳过下单: %w", qerr))
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	quoteLast := tradeexec.QuoteLastForSymbol(quotes, symbol, market, 1)
	if quoteLast <= 0 {
		msg := "未能获取实时行情价格，跳过下单"
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	rowPrice, _ := toFloat64(item["price"])
	if tradeexec.SlippageExceeded(rowPrice, quoteLast, 0.03) {
		msg := fmt.Sprintf("实时价 %.4f 相对信号参考价 %.4f 偏离超过 3%%，已触发滑点保护跳过下单", quoteLast, rowPrice)
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	refPrice := quoteLast
	orderPrice := tradeexec.CollarLimitPrice(refPrice, "BUY", market, 0.015)
	if orderPrice <= 0 {
		msg := "委托价格无效，跳过下单"
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}

	netAssets := tradeexec.PickNetAssets(acct, fx)
	availableCash := tradeexec.PickAvailableCash(acct, fx)
	totalMV := tradeexec.TotalPositionMarketValue(positions, &fx, nil)
	todayCount, todayNotionalUSD := exposure.OrderCount, exposure.BuyNotionalUSD
	maxDaily := tradeexec.DailyBuyCap(netAssets, settings.DailyBuyRatio)
	if reason := tradeexec.CheckDailyLimits(todayCount, tradeexec.DefaultMaxDailyOrders, todayNotionalUSD, maxDaily); reason != "" {
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", reason, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": reason}
	}

	remainingDaily := maxDaily - todayNotionalUSD
	if remainingDaily < 0 {
		remainingDaily = 0
	}
	symbolRoom := tradeexec.SymbolBuyRoom(netAssets, settings.MaxSymbolPositionPct, 0)
	grossRoom := tradeexec.RemainingGrossRoom(netAssets, totalMV, tradeexec.MaxGrossExposurePct)
	budgetUSD := netAssets * tradeexec.DailyListMaxPositionRatio
	if budgetUSD > tradeexec.DailyListMaxNameNotional {
		budgetUSD = tradeexec.DailyListMaxNameNotional
	}
	for _, capUSD := range []float64{remainingDaily, symbolRoom, grossRoom, availableCash} {
		if capUSD < budgetUSD {
			budgetUSD = capUSD
		}
	}
	lot := tradeexec.ResolveLotSize(ctx, broker, creds, symbol, market)
	qty := tradeexec.BuyQuantityWithLot(budgetUSD, orderPrice, market, lot, fx)
	if qty <= 0 {
		msg := "仓位不足或可买数量不足1手"
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	notionalUSD := fx.OrderNotionalUSD(float64(qty), orderPrice, market)
	if reason := tradeexec.BuyBlockedReason(notionalUSD, netAssets, availableCash, totalMV, 0, todayNotionalUSD, settings.DailyBuyRatio, settings.MaxSymbolPositionPct); reason != "" {
		persistDailyListStatus(ctx, db, itemIDInt, "skipped", "", reason, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": reason}
	}

	clientOrderID := fmt.Sprintf("dl_%d_%d", listIDInt, itemIDInt)
	res := broker.SubmitOrder(tradeexec.WithHaltUserID(ctx, userID), creds, tradeexec.SubmitReq{
		Symbol: symbol, Side: "BUY", Quantity: float64(qty), OrderType: "LO", Price: orderPrice, Market: market,
		ClientOrderID: clientOrderID,
	})
	st := "rejected"
	errMsg := res.Message
	if res.OK {
		st = "submitted"
	} else if res.Unknown {
		st = "unknown"
		errMsg = fmt.Sprintf("cid=%s 下单结果未知，待对账: %s", clientOrderID, res.Message)
	}
	persistDailyListStatus(ctx, db, itemIDInt, st, res.OrderID, errMsg, qty)
	return map[string]interface{}{"itemId": itemIDInt, "ok": res.OK, "unknown": res.Unknown, "message": res.Message, "orderId": res.OrderID}
}

func (s *Server) runPositionMonitorUser(ctx context.Context, userID int64) (map[string]interface{}, error) {
	return s.runPositionMonitorWithUsers(ctx, s.DB, []int64{userID})
}

func (s *Server) runPositionMonitorWithStore(ctx context.Context, db dailyTradeStore) (map[string]interface{}, error) {
	userIDs, err := db.ListConfiguredLongbridgeUsers(ctx)
	if err != nil {
		return nil, err
	}
	return s.runPositionMonitorWithUsers(ctx, db, userIDs)
}

func (s *Server) runPositionMonitorWithUsers(ctx context.Context, db dailyTradeStore, userIDs []int64) (map[string]interface{}, error) {
	if len(userIDs) == 0 {
		return map[string]interface{}{
			"configured": false, "count": 0, "alertCount": 0, "soldCount": 0,
			"alerts": []interface{}{}, "asOf": time.Now().Format("2006-01-02 15:04:05"),
		}, nil
	}
	credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
	broker := s.broker()
	alerts := []map[string]interface{}{}
	sold := 0
	positionCount := 0
	for _, uid := range userIDs {
		creds, err := db.LoadLongbridgeCreds(ctx, uid, credKey, jwtSecret, appEnv)
		if err != nil || !creds.Configured() {
			continue
		}
		// D1-07: 必须先获取用户交易锁，再拉取 Positions 与 TodayOrders，消除 TOCTOU 超卖竞态。
		lockCtx, unlock, lockErr := s.acquireUserLock(ctx, uid)
		if lockErr != nil {
			slog.Warn("position monitor skipped user: acquire trade lock failed", "userId", uid, "err", lockErr)
			continue
		}
		func() {
			defer unlock()
			settings := db.LoadTradeSettings(lockCtx, uid)
			positions, err := broker.Positions(lockCtx, creds)
			if err != nil {
				return
			}
			positionCount += len(positions)
			if len(positions) == 0 {
				return
			}
			todayOrders, ordErr := broker.TodayOrders(lockCtx, creds)
			haltMsg := tradeexec.HaltBlockReason(s.readHalt(lockCtx, uid))

			// Pre-fetch quotes grouped by market for positions missing LastPrice.
			byMarket := map[string][]string{}
			for _, pos := range positions {
				if pos.LastPrice > 0 || pos.Symbol == "" {
					continue
				}
				sym, mkt := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
				byMarket[mkt] = append(byMarket[mkt], tradeexec.ToLongbridgeSymbol(sym, mkt))
			}
			var allQuotes []tradeexec.Quote
			for mkt, syms := range byMarket {
				if q, qerr := broker.RealtimeQuotes(lockCtx, creds, syms, mkt); qerr == nil {
					allQuotes = append(allQuotes, q...)
				}
			}

			for _, pos := range positions {
				symbol, market := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
				qty := tradeexec.PositionQuantity(&pos)
				sellable := tradeexec.SellableQuantity(&pos)
				cost, last := pos.CostPrice, pos.LastPrice
				if last <= 0 {
					last = tradeexec.QuoteLastForSymbol(allQuotes, symbol, market, len(positions))
				}
				if last <= 0 && s.Influx != nil {
					lim := 1
					if bars, berr := s.Influx.QueryKlines(lockCtx, market, symbol, "-10d", "now()", &lim); berr == nil && len(bars) > 0 && bars[len(bars)-1].Close != nil {
						last = *bars[len(bars)-1].Close
					}
				}
				if cost <= 0 || last <= 0 {
					continue
				}
				pnlPct := (last - cost) / cost * 100
				if pnlPct > stopLossPct {
					continue
				}
				alert := map[string]interface{}{
					"userId": uid, "symbol": symbol, "market": market, "quantity": qty,
					"costPrice": cost, "lastPrice": last, "pnlPct": round4(pnlPct), "level": "danger",
					"title":   fmt.Sprintf("持仓止损 · %s", symbol),
					"content": fmt.Sprintf("用户%d %s 现价 %.4f 相对成本 %.4f 浮亏 %.4f%%", uid, symbol, last, cost, pnlPct),
				}
				if settings.AutoTradeEnabled && sellable > 0 {
					if haltMsg != "" {
						alert["content"] = fmt.Sprint(alert["content"]) + "；" + haltMsg
					} else if ordErr != nil {
						alert["content"] = fmt.Sprint(alert["content"]) + "；当日委托查询失败，暂不自动卖出以防超卖"
					} else {
						availQty := sellable - tradeexec.OpenSellQuantity(todayOrders, symbol, market)
						sellQty := int(availQty)
						if sellQty <= 0 {
							alert["content"] = fmt.Sprint(alert["content"]) + "；已有在途卖单，跳过重复止损"
						} else if s == nil || s.Cache == nil || s.Cache.Client() == nil {
							alert["content"] = fmt.Sprint(alert["content"]) + "；冷却锁服务不可用(Fail-Closed)，跳过自动卖出"
						} else {
							lbSym := tradeexec.ToLongbridgeSymbol(symbol, market)
							if lbSym == "" {
								lbSym = strings.ToUpper(strings.TrimSpace(symbol))
							}
							coolKey := fmt.Sprintf("sfp:trade:stoploss:cool:%d:%s", uid, lbSym)
							rdb := s.Cache.Client()
							coolOK, coolErr := rdb.SetNX(lockCtx, coolKey, "1", 4*time.Hour).Result()
							if coolErr != nil || !coolOK {
								alert["content"] = fmt.Sprint(alert["content"]) + "；止损冷却期内，跳过重复卖出"
							} else {
								orderPrice := tradeexec.CollarLimitPrice(last, "SELL", market, 0.015)
								clientOrderID := fmt.Sprintf("sl_%d_%s_%s", uid, symbol, time.Now().Format("200601021504"))
								res := broker.SubmitOrder(tradeexec.WithHaltUserID(lockCtx, uid), creds, tradeexec.SubmitReq{
									Symbol: symbol, Side: "SELL", Quantity: float64(sellQty), OrderType: "LO", Price: orderPrice, Market: market,
									ClientOrderID: clientOrderID,
								})
								if res.OK {
									sold++
									todayOrders = append(todayOrders, tradeexec.Order{
										OrderID: res.OrderID, Symbol: tradeexec.ToLongbridgeSymbol(symbol, market),
										Side: "Sell", Status: "Submitted", Quantity: float64(sellQty), Price: orderPrice,
									})
									alert["content"] = fmt.Sprint(alert["content"]) + "；已按限价保护卖出"
								} else {
									if !res.Unknown {
										_ = rdb.Set(lockCtx, coolKey, "rejected", time.Minute).Err()
									} else {
										alert["content"] = fmt.Sprint(alert["content"]) + fmt.Sprintf("；下单结果未知，待对账 (cid=%s)", clientOrderID)
									}
									alert["content"] = fmt.Sprint(alert["content"]) + "；下单失败 " + res.Message
								}
							}
						}
					}
				}
				alerts = append(alerts, alert)
			}
		}()
	}
	return map[string]interface{}{
		"configured": true, "count": positionCount, "alertCount": len(alerts), "soldCount": sold,
		"alerts": alerts, "asOf": time.Now().Format("2006-01-02 15:04:05"),
	}, nil
}
