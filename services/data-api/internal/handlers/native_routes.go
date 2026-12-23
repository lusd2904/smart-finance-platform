package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/indicators"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/kline"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

const (
	stopLossPct          = -8.0
	indicatorCacheTTLSec = 60
	tradeLockTTL         = 60 * time.Second
	renewLuaScript       = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) else return 0 end`
	unlockLuaScript      = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
)

type dailyTradeStore interface {
	ClaimDailyListItem(ctx context.Context, itemID, userID int64) (bool, error)
	UpdateDailyListItem(ctx context.Context, itemID int64, status string, orderID, errText string, qty int) error
	LoadTradeSettings(ctx context.Context, userID int64) tradeexec.UserSettings
	ListConfiguredLongbridgeUsers(ctx context.Context) ([]int64, error)
	LoadLongbridgeCreds(ctx context.Context, userID int64, credKey, jwtSecret, appEnv string) (tradeexec.Creds, error)
	CheckSentimentGuard(ctx context.Context, userID int64, symbol, market string) (bool, string)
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
	if !validIndicatorRange(start) || !validIndicatorRange(stop) {
		response.Error(w, "start/stop 参数无效")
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

func validIndicatorRange(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 32 || strings.ContainsAny(v, ";\"'\n\r\t") {
		return false
	}
	for _, r := range v {
		valid := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_().+/:", r)
		if !valid {
			return false
		}
	}
	return true
}

func (s *Server) MarketAIAnalyzeStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	symbol := strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	market := strings.ToUpper(defaultStr(q.Get("market"), "US"))
	if symbol == "" {
		response.Error(w, "symbol 不能为空")
		return
	}
	if !s.allowJobRateLimit(r.Context(), r, "ai_analyze_stream", 15, time.Minute) {
		response.Error(w, "请求过于频繁，请稍后再试")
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
	writeSSE := func(text string) error {
		if _, err := w.Write([]byte(text)); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}
	if err := writeSSE("正在加载 K 线与市场环境…\n"); err != nil {
		return
	}
	jobPayload := map[string]interface{}{
		"symbol": symbol, "market": market, "days": intQuery(q.Get("days"), 90),
	}
	if u := auth.UserFrom(r.Context()); u != nil && u.UserID > 0 {
		jobPayload["userId"] = u.UserID
	}
	ticket, err := s.Queue.Submit(r.Context(), "ai_analyze", jobPayload)
	if err != nil || ticket == nil {
		_ = writeSSE(jsonError("分析任务入队失败"))
		return
	}
	deadline := time.Now().Add(90 * time.Second)
	jobID := jsonString(ticket["jobId"])
	for time.Now().Before(deadline) {
		t, _ := s.Queue.GetTicket(r.Context(), jobID)
		if t != nil {
			status := strings.ToLower(jsonString(t["status"]))
			if status == "failed" || status == "error" {
				errMsg := firstNonEmpty(jsonString(t["error"]), jsonString(t["message"]), "分析任务执行失败")
				_ = writeSSE(jsonError(errMsg))
				return
			}
			if status == "done" || status == "success" || status == "completed" {
				break
			}
			if msg := jsonString(t["message"]); msg != "" {
				if err := writeSSE(msg + "\n"); err != nil {
					return
				}
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(800 * time.Millisecond):
		}
	}
	data, err := s.DB.LatestAIAnalysis(r.Context(), symbol, market)
	if err != nil || data == nil {
		_ = writeSSE(jsonError("分析结果暂不可用，请稍后重试"))
		return
	}
	flattenAI(data)
	sections := []struct{ title, body string }{
		{"建议", fmt.Sprintf("%v · %v · 置信度 %v", data["recommendation"], data["stance"], data["confidence"])},
		{"综合", jsonString(data["summary"])},
		{"指标", jsonString(data["indicatorReview"])},
		{"舆情", jsonString(data["sentimentReview"])},
		{"操作", jsonString(data["operationAdvice"])},
		{"风险", jsonString(data["riskWarning"])},
	}
	for _, sec := range sections {
		if sec.body != "" {
			if err := writeSSE(fmt.Sprintf("\n【%s】\n%s\n", sec.title, sec.body)); err != nil {
				return
			}
		}
	}
	_ = writeSSE("\n[完成]\n")
}

func (s *Server) SymbolContent(w http.ResponseWriter, r *http.Request) {
	symbol := pathParam(r.URL.Path, "/market/symbols/", "/content")
	q := r.URL.Query()
	market := defaultStr(q.Get("market"), "US")
	contentType := defaultStr(q.Get("type"), "news")
	limit := clampInt(intQuery(q.Get("limit"), 20), 1, 100)
	refresh := strings.EqualFold(q.Get("refresh"), "true") || q.Get("refresh") == "1"
	if refresh && !s.allowJobRateLimit(r.Context(), r, "symbol_content_refresh", 10, time.Minute) {
		response.Error(w, "资讯刷新过于频繁，请稍后再试")
		return
	}
	data, err := s.DB.GetSymbolContent(r.Context(), symbol, market, contentType, limit, refresh)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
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

	var effWeights map[string]float64
	var prunedFactors []string
	if rawProfile != "" {
		var learned map[string]float64
		if s.DB != nil {
			learned = s.DB.ActiveModelWeights(r.Context(), market)
		}
		base := quantfactor.MergeWeights(profile, learned)
		if s.DB != nil && s.DB.SQL() != nil {
			effWeights, prunedFactors = quantfactor.LoadEffectiveWeightsWithQC(r.Context(), s.DB.SQL(), market, base)
		} else {
			effWeights = quantfactor.NormalizeAllWeights(base)
		}
	} else if s.DB != nil && s.DB.SQL() != nil {
		effWeights, prunedFactors = quantfactor.LoadEffectiveWeightsWithQC(r.Context(), s.DB.SQL(), market, nil)
	} else {
		effWeights = quantfactor.DefaultMultiSourceWeights(market)
	}

	comp := quantfactor.ExtractFamilyComponents(metrics, profile, market)
	var multi quantfactor.MultiSourceInputs
	if s.DB != nil {
		multi = s.DB.LoadSymbolMultiSource(r.Context(), symbol, market)
	}
	score := quantfactor.CombineWithMultiSource(comp, multi, effWeights)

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
		"ok":            true,
		"symbol":        symbol,
		"market":        market,
		"metrics":       metricsPayload,
		"score":         score,
		"prunedFactors": prunedFactors,
		"alpha101":      metrics.Alpha101,
		"alpha158":      metrics.Alpha158,
		"alphaCs":       alphaCs,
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
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	data, err := s.runPositionMonitorUser(r.Context(), userID)
	if err != nil {
		response.Error(w, "持仓监控失败")
		return
	}
	Success(w, data)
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
	return math.Round(v*10000) / 10000
}
