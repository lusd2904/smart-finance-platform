package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/autoscan"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/platform"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/response"
)

func isAdminUser(r *http.Request) bool {
	u := auth.UserFrom(r.Context())
	return u != nil && u.HasPerm("*:*:*")
}

func clampLimit(limit, def int) int {
	if limit <= 0 || limit > 200 {
		return def
	}
	return limit
}

var tradeRateScript = redis.NewScript(httpx.FixedWindowLuaScript)

type tradeRedisCounter struct {
	rdb *redis.Client
}

func (c tradeRedisCounter) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	return tradeRateScript.Run(ctx, c.rdb, []string{key}, ttl.Milliseconds()).Int64()
}

func (s *Server) allowUserRateLimit(ctx context.Context, action string, uid int, limit int64, window time.Duration) bool {
	if s == nil || s.Trade == nil || s.Trade.Redis == nil || uid <= 0 {
		return true
	}
	key := httpx.FixedWindowKey("sfp:trade:rl:"+action, uid, window, time.Now())
	allowed, _, _ := httpx.AllowFixedWindow(ctx, tradeRedisCounter{rdb: s.Trade.Redis}, key, limit, window)
	return allowed
}

func (s *Server) Notifications(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	limit = clampLimit(limit, 50)
	data, err := s.Platform.ListNotifications(r.Context(), userID(r), limit)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) NotificationsRead(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	var noticeID *int
	if id := body["id"]; id != nil {
		n, _ := strconv.Atoi(str(id))
		if n > 0 {
			noticeID = &n
		}
	}
	data, err := s.Platform.MarkNotificationRead(r.Context(), userID(r), noticeID)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) BacktestRun(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	if !s.allowUserRateLimit(r.Context(), "backtest", uid, 10, time.Minute) {
		response.Error(w, "回测请求过于频繁，请稍后再试")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	days, _ := strconv.Atoi(strOr(body["days"], "120"))
	profile := str(body["strategyProfile"])
	if profile == "" {
		profile = str(body["profile"])
	}
	if profile == "" {
		profile = s.Platform.ResolveProfile(r.Context(), uid, "")
	}
	weightMode := strOr(body["weightMode"], "active")
	dryRun := truthy(body["dryRun"]) || truthy(body["dry_run"]) || truthy(r.URL.Query().Get("dryRun"))
	data, err := s.Platform.RunBacktestWithOptions(r.Context(), uid, strOr(body["symbol"], "AAPL"), strOr(body["market"], "US"), days, profile, weightMode, dryRun)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, data, data.Message)
}

func (s *Server) BacktestList(w http.ResponseWriter, r *http.Request) {
	data, err := s.Platform.ListBacktests(r.Context(), userID(r))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) BacktestDetail(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/trade/backtest/")
	id, err := strconv.Atoi(strings.TrimSpace(idStr))
	if err != nil || id <= 0 {
		response.Error(w, "回测ID无效")
		return
	}
	data, err := s.Platform.GetBacktest(r.Context(), userID(r), id)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

const maxAutoRunSymbols = 50

func (s *Server) AutoRun(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	uid := userID(r)
	profile := s.Platform.ResolveProfile(r.Context(), uid, str(body["strategyProfile"]))
	if profile == "" {
		profile = s.Platform.ResolveProfile(r.Context(), uid, str(body["strategy_profile"]))
	}
	var execute *bool
	if body["execute"] != nil {
		v := truthy(body["execute"])
		execute = &v
	}
	custom := []platform.Target{}
	if raw := body["symbols"]; raw != nil {
		switch items := raw.(type) {
		case []interface{}:
			if len(items) > maxAutoRunSymbols {
				response.Fail(w, http.StatusBadRequest, fmt.Sprintf("单次自动扫描最多支持 %d 个标的", maxAutoRunSymbols))
				return
			}
			for _, it := range items {
				switch row := it.(type) {
				case string:
					code, mkt := parseSymbolMarket(row, "US")
					custom = append(custom, platform.Target{Symbol: code, Market: mkt})
				case map[string]interface{}:
					custom = append(custom, platform.Target{
						Symbol: str(row["symbol"]), Market: strings.ToUpper(strOr(row["market"], "US")),
					})
				}
			}
		}
	}
	if len(custom) > maxAutoRunSymbols {
		response.Fail(w, http.StatusBadRequest, fmt.Sprintf("单次自动扫描最多支持 %d 个标的", maxAutoRunSymbols))
		return
	}
	cfg := map[string]interface{}{}
	if c, ok := body["customConfig"].(map[string]interface{}); ok {
		cfg = c
	}
	data, err := autoscan.RunWatchlistCycle(r.Context(), s.Platform.Repo, s.Trade.Broker, s.AutoScan, s.Trade.Redis, s.AutoKeys, autoscan.RunInput{
		UserID: uid, Profile: profile, Source: "manual_api", Execute: execute,
		CustomSymbols: custom, CustomConfig: cfg,
	})
	if err != nil {
		writeSafeErr(w, fmt.Errorf("自动交易扫描失败: %w", err))
		return
	}
	response.SuccessMsg(w, data, strOr(data["message"], "扫描完成"))
}

func (s *Server) AiTradeRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	limit = clampLimit(limit, 30)
	data, err := s.Platform.ListAiTradeRuns(r.Context(), userID(r), limit)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) AutoDecisions(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	data, err := s.Platform.ListAutoDecisions(r.Context(), userID(r), limit, r.URL.Query().Get("cycle_id"))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) Coverage(w http.ResponseWriter, r *http.Request) {
	data, err := s.Platform.HistoryCoverage(r.Context())
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) StrategyProfiles(w http.ResponseWriter, r *http.Request) {
	data, err := s.Platform.ListStrategyProfiles(r.Context(), userID(r))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) SaveStrategyProfile(w http.ResponseWriter, r *http.Request) {
	code := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/trade/strategy-profiles/")))
	if code != "conservative" && code != "balanced" && code != "aggressive" {
		response.Error(w, "策略档位无效，请选择 conservative / balanced / aggressive")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	name := strOr(body["profileName"], code)
	cfg := body
	if c, ok := body["config"].(map[string]interface{}); ok {
		cfg = c
	}
	if err := s.Platform.SaveStrategyProfile(r.Context(), userID(r), code, name, cfg); err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, nil, "已保存本账户策略档位")
}

func (s *Server) BindStrategy(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	code, err := s.Platform.BindStrategy(r.Context(), userID(r), strOr(body["profileCode"], str(body["profile"])))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, map[string]interface{}{"profileCode": code}, "已绑定本账户生效策略")
}

func (s *Server) RiskTearsheet(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 {
		days = 120
	}
	data, err := s.Platform.RiskTearsheet(r.Context(), userID(r), days)
	if err != nil {
		writeTradeErr(w, err)
		return
	}
	msg := data.Message
	if msg == "" {
		msg = "操作成功"
	}
	response.SuccessMsg(w, data, msg)
}

func (s *Server) RiskRules(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	admin := isAdminUser(r)
	switch r.Method {
	case http.MethodGet:
		data, err := s.Platform.ListRiskRules(r.Context(), uid, admin)
		if err != nil {
			writeSafeErr(w, err)
			return
		}
		response.Success(w, data)
	case http.MethodPost:
		body, err := readJSON(r)
		if err != nil {
			response.Error(w, "请求体无效")
			return
		}
		id, err := s.Platform.SaveRiskRule(r.Context(), uid, admin, body)
		if err != nil {
			writeSafeErr(w, err)
			return
		}
		response.SuccessMsg(w, map[string]interface{}{"ruleId": id}, "保存成功")
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) DeleteRiskRule(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/trade/risk/rules/")
	id, err := strconv.Atoi(strings.TrimSpace(idStr))
	if err != nil || id <= 0 {
		response.Error(w, "规则ID无效")
		return
	}
	if err := s.Platform.DeleteRiskRule(r.Context(), id, userID(r), isAdminUser(r)); err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, nil, "删除成功")
}

func (s *Server) RiskEvents(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	limit = clampLimit(limit, 50)
	data, err := s.Platform.ListRiskEvents(r.Context(), userID(r), limit, r.URL.Query().Get("status"))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) RiskEvaluate(w http.ResponseWriter, r *http.Request) {
	data, err := s.Platform.EvaluateRisk(r.Context(), userID(r))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, data, "生成 "+strconv.Itoa(data.Created)+" 条事件")
}

func (s *Server) UpdateRiskEventStatus(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/trade/risk/events/")
	idStr := strings.TrimSuffix(path, "/status")
	id, err := strconv.Atoi(strings.TrimSpace(idStr))
	if err != nil || id <= 0 {
		response.Error(w, "风控事件ID无效")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	operator := ""
	if uid := userID(r); uid > 0 {
		operator = "user:" + strconv.Itoa(uid)
	}
	data, err := s.Platform.UpdateRiskEventStatus(r.Context(), userID(r), id, body, operator)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, data, "更新风控状态成功")
}

func (s *Server) Notices(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	limit = clampLimit(limit, 50)
	data, err := s.Platform.ListNotices(r.Context(), userID(r), limit)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) NoticesRead(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	var noticeID *int
	if id := body["id"]; id != nil {
		n, _ := strconv.Atoi(str(id))
		if n > 0 {
			noticeID = &n
		}
	}
	if err := s.Platform.MarkNoticeRead(r.Context(), userID(r), noticeID); err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, nil, "ok")
}

func (s *Server) SubmitAiBatch(w http.ResponseWriter, r *http.Request) {
	if !s.allowUserRateLimit(r.Context(), "ai_batch", userID(r), 10, time.Minute) {
		response.Error(w, "批量AI分析请求过于频繁，请稍后再试")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	market := strOr(body["market"], "US")
	days, _ := strconv.Atoi(strOr(body["days"], "90"))
	symbols := []string{}
	if raw, ok := body["symbols"].([]interface{}); ok {
		for _, it := range raw {
			if sym := strings.TrimSpace(str(it)); sym != "" {
				symbols = append(symbols, sym)
			}
		}
	}
	data, err := s.Platform.SubmitAiBatch(r.Context(), userID(r), symbols, market, days)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, data, "已加入后台队列")
}

func (s *Server) AiBatches(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	limit = clampLimit(limit, 20)
	data, err := s.Platform.ListAiBatches(r.Context(), userID(r), isAdminUser(r), limit)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) AiBatchItems(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/trade/ai/batches/")
	idStr := strings.TrimSuffix(path, "/items")
	id, err := strconv.Atoi(strings.TrimSpace(idStr))
	if err != nil || id <= 0 {
		response.Error(w, "批次ID无效")
		return
	}
	data, err := s.Platform.ListAiBatchItems(r.Context(), id, userID(r), isAdminUser(r))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) GetFeishuConfig(w http.ResponseWriter, r *http.Request) {
	data, err := s.Platform.GetFeishuConfig(r.Context(), userID(r))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) PutFeishuConfig(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	data, err := s.Platform.SaveFeishuConfig(r.Context(), userID(r), body)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, data, "订阅已保存")
}

func (s *Server) TestFeishu(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	channel := strOr(body["channel"], "personal")
	data, err := s.Platform.TestFeishu(r.Context(), userID(r), channel)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	msg := data.Message
	if msg == "" {
		msg = "已发送"
	}
	response.SuccessMsg(w, data, msg)
}

func (s *Server) GetBarkConfig(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	if uid <= 0 {
		response.Error(w, "无法识别当前用户")
		return
	}
	data, err := s.Platform.GetBarkConfig(r.Context(), uid)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) PutBarkConfig(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	if uid <= 0 {
		response.Error(w, "无法识别当前用户")
		return
	}
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	data, err := s.Platform.SaveBarkConfig(r.Context(), uid, body)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.SuccessMsg(w, data, "Bark 推送订阅已保存")
}

func (s *Server) TestBark(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	if uid <= 0 {
		response.Error(w, "无法识别当前用户")
		return
	}
	if !s.allowUserRateLimit(r.Context(), "bark_test", uid, 10, time.Minute) {
		response.Error(w, "Bark 测试推送过于频繁，请稍后再试")
		return
	}
	data, err := s.Platform.TestBark(r.Context(), uid)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	msg := data.Message
	if msg == "" {
		msg = "测试推送已发送"
	}
	response.SuccessMsg(w, data, msg)
}

func (s *Server) GetBarkLogs(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	if uid <= 0 {
		response.Error(w, "无法识别当前用户")
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	if page <= 0 {
		page = 1
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit, _ = strconv.Atoi(q.Get("pageSize"))
	}
	if limit <= 0 {
		limit = 30
	} else if limit > 100 {
		limit = 100
	}
	data, err := s.Platform.ListBarkLogs(r.Context(), uid, page, limit, q.Get("market"), q.Get("slot"), q.Get("status"))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func parseSymbolMarket(symbol, market string) (string, string) {
	parts := strings.Split(symbol, ".")
	if len(parts) == 2 {
		return parts[0], strings.ToUpper(parts[1])
	}
	return symbol, strings.ToUpper(market)
}

func (s *Server) PortfolioBacktestRun(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	if !s.allowUserRateLimit(r.Context(), "backtest_portfolio", uid, 10, time.Minute) {
		response.Error(w, "组合回测请求过于频繁，请稍后再试")
		return
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		response.Error(w, "请求体读取失败")
		return
	}
	var req platform.PortfolioRunInput
	if len(raw) > 0 {
		if jerr := json.Unmarshal(raw, &req); jerr != nil {
			response.Error(w, "组合回测参数格式无效")
			return
		}
	}
	if !req.DryRun && truthy(r.URL.Query().Get("dryRun")) {
		req.DryRun = true
	}
	data, err := s.Platform.RunPortfolioBacktest(r.Context(), uid, req)
	if err != nil {
		writeTradeErr(w, err)
		return
	}
	msg := data.Message
	if msg == "" {
		msg = "操作成功"
	}
	response.SuccessMsg(w, data, msg)
}

func (s *Server) ExecutionSlippage(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 {
		days = 30
	}
	data, err := s.Platform.ExecutionSlippageReport(r.Context(), userID(r), days)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	msg := data.Message
	if msg == "" {
		msg = "操作成功"
	}
	response.SuccessMsg(w, data, msg)
}
