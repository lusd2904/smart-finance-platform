package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/indicators"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/kline"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

const (
	stopLossPct          = -8.0
	indicatorCacheTTLSec = 60
	tradeLockTTL         = 20 * time.Second
	unlockLuaScript      = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
)

type dailyTradeStore interface {
	ClaimDailyListItem(ctx context.Context, itemID, userID int64) (bool, error)
	UpdateDailyListItem(ctx context.Context, itemID int64, status string, orderID, errText string, qty int) error
	LoadTradeSettings(ctx context.Context, userID int64) tradeexec.UserSettings
	ListConfiguredLongbridgeUsers(ctx context.Context) ([]int64, error)
	LoadLongbridgeCreds(ctx context.Context, userID int64, credKey, jwtSecret, appEnv string) (tradeexec.Creds, error)
}

func (s *Server) MarketIndicators(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	symbol := strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	market := strings.ToUpper(defaultStr(q.Get("market"), "US"))
	start := defaultStr(q.Get("start"), "-2y")
	stop := defaultStr(q.Get("stop"), "now()")
	if symbol == "" {
		response.Error(w, "symbol 不能为空")
		return
	}

	cacheKey := fmt.Sprintf("sfp:data:indicators:%s:%s:%s:%s", market, symbol, start, stop)
	if s.Cache != nil {
		if cached, err := s.Cache.GetJSON(r.Context(), cacheKey); err == nil && cached != nil {
			Success(w, cached)
			return
		}
	}

	limit := 800
	bars, err := s.Influx.GetKlineSeries(r.Context(), market, symbol, "daily", start, stop, &limit)
	if err != nil || len(bars) == 0 {
		response.Error(w, "K线数据不足，无法计算指标")
		return
	}
	series := indicators.Calculate(influxBarsToIndicator(bars))
	series["symbol"] = symbol
	series["market"] = market
	if s.Cache != nil {
		_ = s.Cache.SetJSON(r.Context(), cacheKey, series, indicatorCacheTTLSec)
	}
	Success(w, series)
}

func (s *Server) MarketAIAnalyzeStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	symbol := strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	market := strings.ToUpper(defaultStr(q.Get("market"), "US"))
	if symbol == "" {
		response.Error(w, "symbol 不能为空")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok {
		response.Error(w, "streaming unsupported")
		return
	}
	writeSSE := func(text string) {
		_, _ = w.Write([]byte(text))
		flusher.Flush()
	}
	writeSSE("正在加载 K 线与市场环境…\n")
	ticket, err := s.Queue.Submit(r.Context(), "ai_analyze", map[string]interface{}{
		"symbol": symbol, "market": market, "days": intQuery(q.Get("days"), 90),
	})
	if err != nil || ticket == nil {
		writeSSE(jsonError("分析任务入队失败"))
		return
	}
	deadline := time.Now().Add(90 * time.Second)
	jobID := fmt.Sprint(ticket["jobId"])
	for time.Now().Before(deadline) {
		t, _ := s.Queue.GetTicket(r.Context(), jobID)
		if t != nil {
			status := strings.ToLower(fmt.Sprint(t["status"]))
			if status == "failed" || status == "error" {
				writeSSE(jsonError(fmt.Sprint(t["message"])))
				return
			}
			if status == "done" || status == "success" || status == "completed" {
				break
			}
			if msg := fmt.Sprint(t["message"]); msg != "" && msg != "<nil>" {
				writeSSE(msg + "\n")
			}
		}
		time.Sleep(800 * time.Millisecond)
	}
	data, err := s.DB.LatestAIAnalysis(r.Context(), symbol, market)
	if err != nil || data == nil {
		writeSSE(jsonError("分析结果暂不可用，请稍后重试"))
		return
	}
	sections := []struct{ title, body string }{
		{"建议", fmt.Sprintf("%v · %v · 置信度 %v", data["recommendation"], data["stance"], data["confidence"])},
		{"综合", fmt.Sprint(data["summary"])},
		{"指标", fmt.Sprint(data["indicatorReview"])},
		{"舆情", fmt.Sprint(data["sentimentReview"])},
		{"操作", fmt.Sprint(data["operationAdvice"])},
		{"风险", fmt.Sprint(data["riskWarning"])},
	}
	for _, sec := range sections {
		if strings.TrimSpace(sec.body) != "" && sec.body != "<nil>" {
			writeSSE(fmt.Sprintf("\n【%s】\n%s\n", sec.title, sec.body))
		}
	}
	writeSSE("\n[完成]\n")
}

func (s *Server) SymbolContent(w http.ResponseWriter, r *http.Request) {
	symbol := pathParam(r.URL.Path, "/market/symbols/", "/content")
	q := r.URL.Query()
	market := defaultStr(q.Get("market"), "US")
	contentType := defaultStr(q.Get("type"), "news")
	limit := intQuery(q.Get("limit"), 20)
	refresh := strings.EqualFold(q.Get("refresh"), "true") || q.Get("refresh") == "1"
	data, err := s.DB.GetSymbolContent(r.Context(), symbol, market, contentType, limit, refresh)
	if err != nil {
		response.Error(w, err.Error())
		return
	}
	Success(w, data)
}

func (s *Server) FactorCompute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	symbol := strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	market := strings.ToUpper(defaultStr(q.Get("market"), "US"))
	rawProfile := strings.TrimSpace(q.Get("profile"))
	profile := defaultStr(rawProfile, "balanced")
	if symbol == "" {
		response.Error(w, "symbol 不能为空")
		return
	}
	limit := 260
	bars, err := s.Influx.GetKlineSeries(r.Context(), market, symbol, "daily", "-2y", "now()", &limit)
	if err != nil || len(bars) < 20 {
		Success(w, map[string]interface{}{"ok": false, "reason": "K线数据不足，无法计算因子"})
		return
	}
	fbars := influxBarsToFactor(bars)
	metrics := quantfactor.ComputeMetrics(fbars)
	if !metrics.OK {
		Success(w, map[string]interface{}{"ok": false, "reason": metrics.Reason})
		return
	}

	var customWeights map[string]float64
	if s.DB != nil {
		customWeights = s.DB.ActiveModelWeights(r.Context(), market)
	}
	if len(customWeights) == 0 && rawProfile == "" {
		customWeights = quantfactor.MarketWeights(market)
	}
	weights := quantfactor.MergeWeights(profile, customWeights)
	score := quantfactor.ScoreMetrics(metrics, profile, weights, market)

	alphaCs := map[string]interface{}{}
	if s.DB != nil {
		alphaCs = s.DB.GetSymbolAlphaCs(r.Context(), symbol, market)
	}
	metricsPayload := make(map[string]interface{}, len(metrics.Values)+5)
	for k, v := range metrics.Values {
		metricsPayload[k] = v
	}
	metricsPayload["alpha101"] = metrics.Alpha101
	metricsPayload["alpha158"] = metrics.Alpha158
	metricsPayload["alpha101Count"] = metrics.Alpha101N
	metricsPayload["alpha158Count"] = metrics.Alpha158N
	metricsPayload["alphaCs"] = alphaCs

	Success(w, map[string]interface{}{
		"ok":       true,
		"symbol":   symbol,
		"market":   market,
		"metrics":  metricsPayload,
		"score":    score,
		"alpha101": metrics.Alpha101,
		"alpha158": metrics.Alpha158,
		"alphaCs":  alphaCs,
	})
}

func (s *Server) ScanIndicators(w http.ResponseWriter, r *http.Request) {
	data, err := s.DB.RunIndicatorRefresh(r.Context(), s.queryLatestKlineMap)
	if err != nil {
		response.Error(w, "指标快照刷新失败")
		return
	}
	Success(w, data)
}

func (s *Server) ScanPositions(w http.ResponseWriter, r *http.Request) {
	data, err := s.runPositionMonitor(r.Context())
	if err != nil {
		response.Error(w, "持仓监控失败")
		return
	}
	Success(w, data)
}

func (s *Server) LongbridgeConfigGet(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, err.Error())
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
		response.Error(w, err.Error())
		return
	}
	body, err := readJSONBody(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	cfg := store.LongbridgeConfig{
		UserID:               userID,
		AppKey:               jsonString(body["appKey"]),
		AppSecret:            jsonString(body["appSecret"]),
		AccessToken:          jsonString(body["accessToken"]),
		Region:               jsonString(body["region"]),
		AutoTradeEnabled:     body["autoTradeEnabled"] == true,
		DailyBuyRatio:        floatOr(body["dailyBuyRatio"], 0.20),
		MaxSymbolPositionPct: floatOr(body["maxSymbolPositionPct"], 0.10),
	}
	credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
	if err := s.DB.SaveLongbridgeConfig(r.Context(), userID, cfg, credKey, jwtSecret, appEnv); err != nil {
		err = tradeexec.ClassifyBrokerError(err)
		if tradeexec.IsBrokerTokenExpired(err) {
			writeEnvelope(w, http.StatusOK, envelope{
				Code: tradeexec.BrokerTokenExpiredCode, Msg: err.Error(), Success: false,
				Time: time.Now().Format(time.RFC3339),
			})
			return
		}
		response.Error(w, "保存失败")
		return
	}
	writeEnvelope(w, http.StatusOK, envelope{Code: 200, Msg: "保存成功", Success: true, Time: time.Now().Format(time.RFC3339)})
}

func (s *Server) LongbridgeTest(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, err.Error())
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
			"message": firstNonEmpty(err.Error(), acct.Message, "连通性测试失败"),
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
		response.Error(w, err.Error())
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
	if haltMsg := tradeexec.HaltBlockReason(s.readHalt(r.Context(), userID)); haltMsg != "" {
		response.Error(w, haltMsg)
		return
	}
	unlock, lockErr := s.acquireUserLock(r.Context(), userID)
	if lockErr != nil {
		response.Error(w, lockErr.Error())
		return
	}
	defer unlock()

	listID, _, err := s.DB.LatestOpenDailyListID(r.Context(), userID)
	if err != nil {
		response.Error(w, err.Error())
		return
	}
	ready, reason := s.DB.AccountTradeReady(r.Context(), userID)
	if !ready {
		response.Error(w, reason)
		return
	}
	credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
	creds, _ := s.DB.LoadLongbridgeCreds(r.Context(), userID, credKey, jwtSecret, appEnv)
	broker := s.broker()
	autoJoin := body["autoJoin"] == true
	outcomes := []map[string]interface{}{}
	for _, itemID := range itemIDs {
		item, err := s.DB.GetDailyListItem(r.Context(), itemID, userID)
		if err != nil || fmt.Sprint(item["listId"]) != fmt.Sprint(listID) {
			outcomes = append(outcomes, map[string]interface{}{"itemId": itemID, "ok": false, "message": "条目不属于当前清单"})
			continue
		}
		if autoJoin {
			_ = s.DB.AddQuantWatchlistSymbol(r.Context(), userID, fmt.Sprint(item["symbol"]), fmt.Sprint(item["market"]), "次日清单自动交易")
		}
		out := s.placeDailyListOrderWithStore(r.Context(), s.DB, broker, creds, userID, item)
		outcomes = append(outcomes, out)
	}
	if autoJoin {
		_ = s.DB.UpdateDailyListAuto(r.Context(), listID, true)
	}
	list, _ := s.DB.DailyListLatest(r.Context(), userID)
	SuccessMsg(w, "已提交勾选标的", map[string]interface{}{"list": list["list"], "outcomes": outcomes})
}

func (s *Server) DailyListAuto(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, err.Error())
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
	var uid int64
	if u := auth.UserFrom(ctx); u != nil && u.UserID > 0 {
		uid = u.UserID
	}
	h := s.readHalt(ctx, uid)
	if h.Halted {
		return h, nil
	}
	return tradeexec.HaltState{}, nil
}

func (s *Server) readHalt(ctx context.Context, userID int64) tradeexec.HaltState {
	if s == nil || s.Cache == nil || s.Cache.Client() == nil {
		return tradeexec.HaltState{Halted: true, Reason: "停机状态校验异常(Redis未初始化，Fail-Closed)"}
	}
	rdb := s.Cache.Client()
	st, _ := sharedhalt.ReadFailClosed(ctx, func(c context.Context, k string) (string, error) {
		return rdb.Get(c, k).Result()
	}, func(err error) bool {
		return err == redis.Nil
	}, userID)
	return tradeexec.HaltState{Halted: st.Halted, Reason: st.Reason, By: st.By, At: st.At}
}

func (s *Server) acquireUserLock(ctx context.Context, userID int64) (func(), error) {
	if s == nil || s.Cache == nil || s.Cache.Client() == nil {
		return func() {}, fmt.Errorf("交易锁校验异常(Redis未初始化，Fail-Closed)")
	}
	rdb := s.Cache.Client()
	lockKey := fmt.Sprintf("sfp:trade:lock:user:%d", userID)
	lockToken := fmt.Sprintf("%d-%d", userID, time.Now().UnixNano())
	ok, err := rdb.SetNX(ctx, lockKey, lockToken, tradeLockTTL).Result()
	if err != nil {
		return func() {}, fmt.Errorf("获取账户交易锁失败: %w", err)
	}
	if !ok {
		return func() {}, fmt.Errorf("该账户正在处理另一笔委托，请稍后重试")
	}
	return func() {
		uCtx, uCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = rdb.Eval(uCtx, unlockLuaScript, []string{lockKey}, lockToken).Result()
		uCancel()
	}, nil
}

func (s *Server) placeDailyListOrder(ctx context.Context, broker tradeexec.Broker, creds tradeexec.Creds, item map[string]interface{}) map[string]interface{} {
	return s.placeDailyListOrderWithStore(ctx, s.DB, broker, creds, int64(creds.UserID), item)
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

	if haltMsg := tradeexec.HaltBlockReason(s.readHalt(ctx, userID)); haltMsg != "" {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": haltMsg}
	}

	// Atomic SQL claim prevents concurrent requests from double-submitting the same item.
	claimed, err := db.ClaimDailyListItem(ctx, itemIDInt, userID)
	if err != nil {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": "锁定清单条目失败: " + err.Error()}
	}
	if !claimed {
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": "条目已被处理或正在提交中"}
	}

	if !creds.Configured() {
		msg := "长桥凭据未配置"
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	settings := db.LoadTradeSettings(ctx, userID)
	if !settings.AutoTradeEnabled {
		msg := "当前账户未开启自动交易，已跳过委托"
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}

	fx := tradeexec.NewFxRates()
	if fxQuotes, qerr := broker.RealtimeQuotes(ctx, creds, []string{"USDHKD", "USDCNH"}, "US"); qerr == nil {
		fx.USDHKD, fx.Sources["USDHKD"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDHKD", tradeexec.FallbackUSDHKD)
		fx.USDCNY, fx.Sources["USDCNH"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDCNH", tradeexec.FallbackUSDCNY)
	}

	acct, aerr := broker.AccountBalance(ctx, creds)
	if aerr != nil || !acct.Configured {
		msg := "获取账户资金失败"
		if aerr != nil {
			msg += ": " + aerr.Error()
		}
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "queued", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	positions, perr := broker.Positions(ctx, creds)
	if perr != nil {
		msg := "获取持仓失败: " + perr.Error()
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "queued", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	todayOrders, oerr := broker.TodayOrders(ctx, creds)
	if oerr != nil {
		msg := "获取当日订单失败: " + oerr.Error()
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "queued", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}

	if pos := tradeexec.MatchPosition(positions, symbol, market); tradeexec.ShouldSkipHeldBuy(pos) {
		msg := "已持有该标的，跳过重复买入"
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}

	quotes, _ := broker.RealtimeQuotes(ctx, creds, []string{symbol}, market)
	quoteLast := tradeexec.QuoteLastForSymbol(quotes, symbol, market, 1)
	rowPrice, _ := toFloat64(item["price"])
	refPrice := quoteLast
	if refPrice <= 0 {
		refPrice = rowPrice
	}
	if refPrice <= 0 {
		msg := "未能获取有效参考价格，跳过下单"
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	orderPrice := tradeexec.CollarLimitPrice(refPrice, "BUY", market, 0.015)
	if orderPrice <= 0 {
		msg := "委托价格无效，跳过下单"
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}

	netAssets := tradeexec.PickNetAssets(acct, fx)
	availableCash := tradeexec.PickAvailableCash(acct, fx)
	totalMV := tradeexec.TotalPositionMarketValue(positions, &fx, nil)
	todayCount, todayNotionalUSD := tradeexec.TodayBuyNotionalFromOrdersUSD(todayOrders, fx)
	maxDaily := tradeexec.DailyBuyCap(netAssets, settings.DailyBuyRatio)
	if reason := tradeexec.CheckDailyLimits(todayCount, tradeexec.DefaultMaxDailyOrders, todayNotionalUSD, maxDaily); reason != "" {
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", reason, 0)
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
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", msg, 0)
		return map[string]interface{}{"itemId": itemIDInt, "ok": false, "message": msg}
	}
	notionalUSD := fx.OrderNotionalUSD(float64(qty), orderPrice, market)
	if reason := tradeexec.BuyBlockedReason(notionalUSD, netAssets, availableCash, totalMV, 0, todayNotionalUSD, settings.DailyBuyRatio, settings.MaxSymbolPositionPct); reason != "" {
		_ = db.UpdateDailyListItem(ctx, itemIDInt, "skipped", "", reason, 0)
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
	_ = db.UpdateDailyListItem(ctx, itemIDInt, st, res.OrderID, errMsg, qty)
	return map[string]interface{}{"itemId": itemIDInt, "ok": res.OK, "unknown": res.Unknown, "message": res.Message, "orderId": res.OrderID}
}

func (s *Server) runPositionMonitor(ctx context.Context) (map[string]interface{}, error) {
	return s.runPositionMonitorWithStore(ctx, s.DB)
}

func (s *Server) runPositionMonitorWithStore(ctx context.Context, db dailyTradeStore) (map[string]interface{}, error) {
	userIDs, err := db.ListConfiguredLongbridgeUsers(ctx)
	if err != nil {
		return nil, err
	}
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
		settings := db.LoadTradeSettings(ctx, uid)
		positions, err := broker.Positions(ctx, creds)
		if err != nil {
			continue
		}
		positionCount += len(positions)
		if len(positions) == 0 {
			continue
		}
		todayOrders, ordErr := broker.TodayOrders(ctx, creds)
		haltMsg := tradeexec.HaltBlockReason(s.readHalt(ctx, uid))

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
			if q, qerr := broker.RealtimeQuotes(ctx, creds, syms, mkt); qerr == nil {
				allQuotes = append(allQuotes, q...)
			}
		}

		for _, pos := range positions {
			symbol, market := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
			qty := tradeexec.PositionQuantity(&pos)
			cost, last := pos.CostPrice, pos.LastPrice
			if last <= 0 {
				last = tradeexec.QuoteLastForSymbol(allQuotes, symbol, market, len(positions))
			}
			if last <= 0 && s.Influx != nil {
				lim := 1
				if bars, berr := s.Influx.QueryKlines(ctx, market, symbol, "-10d", "now()", &lim); berr == nil && len(bars) > 0 && bars[len(bars)-1].Close != nil {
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
			if settings.AutoTradeEnabled && qty > 0 {
				if haltMsg != "" {
					alert["content"] = fmt.Sprint(alert["content"]) + "；" + haltMsg
				} else if ordErr != nil {
					alert["content"] = fmt.Sprint(alert["content"]) + "；当日委托查询失败，暂不自动卖出以防超卖"
				} else {
					availQty := qty - tradeexec.OpenSellQuantity(todayOrders, symbol, market)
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
						coolOK, coolErr := rdb.SetNX(ctx, coolKey, "1", 4*time.Hour).Result()
						if coolErr != nil || !coolOK {
							alert["content"] = fmt.Sprint(alert["content"]) + "；止损冷却期内，跳过重复卖出"
						} else {
							unlock, lockErr := s.acquireUserLock(ctx, uid)
							if lockErr != nil {
								_ = rdb.Set(ctx, coolKey, "lock_err", time.Minute).Err()
								alert["content"] = fmt.Sprint(alert["content"]) + "；" + lockErr.Error()
							} else {
								orderPrice := tradeexec.CollarLimitPrice(last, "SELL", market, 0.015)
								clientOrderID := fmt.Sprintf("sl_%d_%s_%s", uid, symbol, time.Now().Format("200601021504"))
								res := broker.SubmitOrder(tradeexec.WithHaltUserID(ctx, uid), creds, tradeexec.SubmitReq{
									Symbol: symbol, Side: "SELL", Quantity: float64(sellQty), OrderType: "LO", Price: orderPrice, Market: market,
									ClientOrderID: clientOrderID,
								})
								unlock()
								if res.OK {
									sold++
									todayOrders = append(todayOrders, tradeexec.Order{
										OrderID: res.OrderID, Symbol: tradeexec.ToLongbridgeSymbol(symbol, market),
										Side: "Sell", Status: "Submitted", Quantity: float64(sellQty), Price: orderPrice,
									})
									alert["content"] = fmt.Sprint(alert["content"]) + "；已按限价保护卖出"
								} else {
									if !res.Unknown {
										_ = rdb.Set(ctx, coolKey, "rejected", time.Minute).Err()
									} else {
										alert["content"] = fmt.Sprint(alert["content"]) + fmt.Sprintf("；下单结果未知，待对账 (cid=%s)", clientOrderID)
									}
									alert["content"] = fmt.Sprint(alert["content"]) + "；下单失败 " + res.Message
								}
							}
						}
					}
				}
			}
			alerts = append(alerts, alert)
		}
	}
	return map[string]interface{}{
		"configured": true, "count": positionCount, "alertCount": len(alerts), "soldCount": sold,
		"alerts": alerts, "asOf": time.Now().Format("2006-01-02 15:04:05"),
	}, nil
}

func (s *Server) queryLatestKlineMap(ctx context.Context, market string, symbols []string, limit int) (map[string][]map[string]interface{}, error) {
	out := map[string][]map[string]interface{}{}
	for _, symbol := range symbols {
		lim := limit
		bars, err := s.Influx.GetKlineSeries(ctx, market, symbol, "daily", "-90d", "now()", &lim)
		if err != nil {
			return nil, err
		}
		rows := []map[string]interface{}{}
		for _, b := range bars {
			rows = append(rows, map[string]interface{}{
				"date": b.Date, "close": ptrVal(b.Close), "volume": ptrVal(b.Volume),
			})
		}
		out[symbol] = rows
	}
	return out, nil
}

func influxBarsToIndicator(bars []kline.Bar) []indicators.Bar {
	out := make([]indicators.Bar, 0, len(bars))
	for _, b := range bars {
		out = append(out, indicators.Bar{
			Date: b.Date, Open: ptrVal(b.Open), High: ptrVal(b.High),
			Low: ptrVal(b.Low), Close: ptrVal(b.Close), Volume: ptrVal(b.Volume),
		})
	}
	return out
}

func influxBarsToFactor(bars []kline.Bar) []quantfactor.Bar {
	out := make([]quantfactor.Bar, 0, len(bars))
	for _, b := range bars {
		c := ptrVal(b.Close)
		o := ptrVal(b.Open)
		if o <= 0 {
			o = c
		}
		h := ptrVal(b.High)
		if h <= 0 {
			h = c
		}
		l := ptrVal(b.Low)
		if l <= 0 {
			l = c
		}
		out = append(out, quantfactor.Bar{
			Date: b.Date, Open: o, High: h,
			Low: l, Close: c, Volume: ptrVal(b.Volume),
		})
	}
	return out
}

func ptrVal(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

func parseIDList(a interface{}, b ...interface{}) []int64 {
	raw := a
	if raw == nil && len(b) > 0 {
		raw = b[0]
	}
	var ids []int64
	switch xs := raw.(type) {
	case []interface{}:
		for _, v := range xs {
			if id, err := strconv.ParseInt(fmt.Sprint(v), 10, 64); err == nil {
				ids = append(ids, id)
			}
		}
	case []int:
		for _, v := range xs {
			ids = append(ids, int64(v))
		}
	}
	return ids
}

func floatOr(v interface{}, def float64) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return def
	}
}

func jsonError(msg string) string {
	b, _ := json.Marshal(map[string]string{"error": msg})
	return string(b)
}

func jsonString(v interface{}) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "" || s == "<nil>" || strings.EqualFold(s, "null") {
		return ""
	}
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func toFloat64(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

func round4(v float64) float64 {
	return float64(int(v*10000+0.5)) / 10000
}
