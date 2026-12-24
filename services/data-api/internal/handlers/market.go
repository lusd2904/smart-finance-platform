package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/sf"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/kline"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/timeutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (s *Server) InstrumentList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := s.DB.ListInstruments(r.Context(), store.InstrumentQuery{
		Market: q.Get("market"), Category: q.Get("category"), Enabled: q.Get("enabled"), Keyword: q.Get("keyword"),
	})
	if err != nil {
		response.Error(w, "标的列表查询失败")
		return
	}
	Success(w, items)
}

func (s *Server) InstrumentUniverse(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, counts, err := s.DB.InstrumentUniverse(r.Context(), q.Get("market"), q.Get("enabled"), q.Get("keyword"),
		intQuery(q.Get("pageNum"), 1), intQuery(q.Get("pageSize"), 20))
	if err != nil {
		response.Error(w, "全市场标的查询失败")
		return
	}
	SuccessPageExtra(w, page, map[string]interface{}{"counts": counts})
}

func (s *Server) FinanceBriefings(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := intQuery(q.Get("limit"), 20)
	items, err := s.DB.ListFinanceBriefings(r.Context(), q.Get("market"), q.Get("symbol"), limit)
	if err != nil {
		SuccessMsg(w, "财经资讯源暂时不可用，已返回空列表，请稍后重试", map[string]interface{}{
			"success": true, "data": []interface{}{},
			"message": "财经资讯源暂时不可用，已返回空列表，请稍后重试",
			"meta":    map[string]interface{}{"count": 0, "market": q.Get("market")},
		})
		return
	}
	data := map[string]interface{}{
		"success": true, "data": items,
		"meta": map[string]interface{}{"count": len(items), "market": q.Get("market")},
	}
	Success(w, data)
}

func (s *Server) ReviewLatest(w http.ResponseWriter, r *http.Request) {
	items, err := s.DB.ListReviewLatest(r.Context())
	if err != nil {
		response.Error(w, "收盘分析查询失败")
		return
	}
	Success(w, map[string]interface{}{
		"items": items, "count": len(items), "aiAvailable": true, "aiHint": nil,
	})
}

func (s *Server) ReviewHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := s.DB.ListReviewHistory(r.Context(), q.Get("market"), intQuery(q.Get("limit"), 60))
	if err != nil {
		response.Error(w, "收盘分析历史查询失败")
		return
	}
	Success(w, map[string]interface{}{"items": items, "count": len(items)})
}

func (s *Server) StockPickMood(w http.ResponseWriter, r *http.Request) {
	data, err := s.DB.StockPickMood(r.Context())
	if err != nil {
		response.Error(w, "舆情情绪查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) StockPickDates(w http.ResponseWriter, r *http.Request) {
	data, err := s.DB.StockPickDates(r.Context(), intQuery(r.URL.Query().Get("limit"), 60))
	if err != nil {
		response.Error(w, "选股日期查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) StockPickLatest(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	data, err := s.DB.StockPickLatest(r.Context(), q.Get("market"), q.Get("tradeDate"), q.Get("pickId"))
	if err != nil {
		response.Error(w, "选股单查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) WatchlistOverview(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	enabled, err := s.DB.WatchlistEnabled(r.Context(), userID)
	if err != nil {
		response.Error(w, "自选总览查询失败")
		return
	}
	pairs := make([][2]string, 0, len(enabled))
	for _, row := range enabled {
		sym := strings.ToUpper(jsonString(row["symbol"]))
		mkt := strings.ToUpper(jsonString(row["market"]))
		if sym != "" && mkt != "" {
			pairs = append(pairs, [2]string{sym, mkt})
		}
	}
	latestBatch, _ := s.DB.LatestWatchlistAnalysisBatch(r.Context(), userID)
	quotesBatch := s.DB.LatestMarketQuotesBatch(r.Context(), pairs)

	rows := make([]map[string]interface{}, 0, len(enabled))
	stanceCount := map[string]int{"偏多": 0, "偏空": 0, "中性": 0}
	groupSeen := map[string]bool{}
	groupsList := []string{}
	var lastTime interface{}
	for _, row := range enabled {
		symbol := strings.ToUpper(jsonString(row["symbol"]))
		market := strings.ToUpper(jsonString(row["market"]))
		key := symbol + "|" + market
		var analysis map[string]interface{}
		if latestBatch != nil {
			analysis = latestBatch[key]
		}
		if analysis != nil {
			if st, ok := analysis["stance"].(string); ok {
				stanceCount[st]++
			}
			if analysis["analysisTime"] != nil && (lastTime == nil || fmt.Sprint(analysis["analysisTime"]) > fmt.Sprint(lastTime)) {
				lastTime = analysis["analysisTime"]
			}
		}
		rowGroups := parseWatchlistGroups(row["groups"])
		for _, g := range rowGroups {
			if !groupSeen[g] {
				groupSeen[g] = true
				groupsList = append(groupsList, g)
			}
		}
		var lastPrice interface{}
		var changePct interface{}
		quoteSource := "mysql"
		if q, ok := quotesBatch[key]; ok && q.Last > 0 {
			lastPrice = q.Last
			if q.HasChange {
				changePct = q.ChangePct
			}
			if q.Source != "" {
				quoteSource = q.Source
			}
		}
		if lastPrice == nil && analysis != nil && analysis["price"] != nil {
			lastPrice = analysis["price"]
		}
		if changePct == nil && analysis != nil && analysis["changePercent"] != nil {
			changePct = analysis["changePercent"]
		}

		item := map[string]interface{}{
			"id": row["id"], "userId": row["userId"], "symbol": symbol, "market": market,
			"name": row["name"], "note": row["note"], "groups": rowGroups, "enabled": row["enabled"],
			"sortOrder": row["sortOrder"], "createTime": row["createTime"],
			"last": lastPrice, "price": lastPrice, "changePct": changePct, "changePercent": changePct,
			"analysis": analysis, "quoteSource": quoteSource,
		}
		if analysis != nil {
			item["recommendation"] = analysis["recommendation"]
			item["stance"] = analysis["stance"]
			item["confidence"] = analysis["confidence"]
			item["summary"] = analysis["summary"]
			item["analysisTime"] = analysis["analysisTime"]
			item["source"] = analysis["source"]
		}
		rows = append(rows, item)
	}
	sort.Strings(groupsList)
	Success(w, map[string]interface{}{
		"count": len(rows), "bullish": stanceCount["偏多"], "bearish": stanceCount["偏空"],
		"neutral": stanceCount["中性"], "lastAnalysisTime": lastTime, "quoteSource": "mysql",
		"aiAvailable": true, "aiModel": nil, "aiHint": nil, "groups": groupsList, "items": rows,
	})
}

func parseWatchlistGroups(raw interface{}) []string {
	s := jsonString(raw)
	if s == "" {
		return []string{}
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；'
	})
	seen := map[string]bool{}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) WatchlistList(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	q := r.URL.Query()
	page, err := s.DB.WatchlistPage(r.Context(), userID, q.Get("symbol"), q.Get("market"), q.Get("enabled"),
		intQuery(q.Get("pageNum"), 1), intQuery(q.Get("pageSize"), 10))
	if err != nil {
		response.Error(w, "自选列表查询失败")
		return
	}
	SuccessPage(w, page)
}

func (s *Server) WatchlistAdd(w http.ResponseWriter, r *http.Request) {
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
	if err := s.DB.AddWatchlist(r.Context(), userID, jsonString(body["symbol"]), jsonString(body["market"]),
		jsonString(body["name"]), jsonString(body["note"])); err != nil {
		response.Error(w, "新增自选失败")
		return
	}
	writeEnvelope(w, http.StatusOK, envelope{Code: 200, Msg: "新增成功", Success: true, Time: timeutil.NowBeijingRFC()})
}

func (s *Server) WatchlistDelete(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	idsRaw := strings.TrimPrefix(r.URL.Path, "/market/watchlist/")
	ids := parseIDs(idsRaw)
	if _, err := s.DB.DeleteWatchlist(r.Context(), userID, ids); err != nil {
		response.Error(w, "删除自选失败")
		return
	}
	writeEnvelope(w, http.StatusOK, envelope{Code: 200, Msg: "删除成功", Success: true, Time: timeutil.NowBeijingRFC()})
}

func (s *Server) WatchlistAnalysis(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	q := r.URL.Query()
	items, err := s.DB.WatchlistAnalysisHistory(r.Context(), userID, q.Get("symbol"),
		defaultStr(q.Get("market"), "US"), intQuery(q.Get("limit"), 24))
	if err != nil {
		response.Error(w, "分析历史查询失败")
		return
	}
	Success(w, items)
}

func (s *Server) WatchlistBacktest(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	q := r.URL.Query()
	data, err := s.DB.WatchlistBacktest(r.Context(), userID, intQuery(q.Get("days"), 0), intQuery(q.Get("limit"), 100))
	if err != nil {
		response.Error(w, "自选回测查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) WatchlistCorrelation(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	q := r.URL.Query()
	data, err := s.DB.WatchlistCorrelation(r.Context(), userID, intQuery(q.Get("days"), 60), intQuery(q.Get("limit"), 12))
	if err != nil {
		response.Error(w, "相关性矩阵计算失败")
		return
	}
	Success(w, data)
}

// OPS 2026-11-01: overview = 3 independent reads (instrument, daily bars,
// latest AI) now fetched in parallel, and the encoded result is kept 20s per
// URL so page re-entry / several users on one symbol do not redo the work.
type overviewEntry struct {
	raw json.RawMessage
	at  time.Time
}

var (
	overviewMu    sync.Mutex
	overviewCache = map[string]overviewEntry{}
	overviewSF    sf.Group[json.RawMessage]
)

const (
	overviewTTL        = 20 * time.Second
	overviewCacheMax   = 2000
	overviewEvictBatch = 400
)

func evictOverviewCacheLocked(now time.Time) {
	for k, entry := range overviewCache {
		if now.Sub(entry.at) >= overviewTTL {
			delete(overviewCache, k)
		}
	}
	if len(overviewCache) < overviewCacheMax {
		return
	}
	type agedKey struct {
		key string
		at  time.Time
	}
	items := make([]agedKey, 0, len(overviewCache))
	for k, entry := range overviewCache {
		items = append(items, agedKey{key: k, at: entry.at})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	toEvict := len(overviewCache) - (overviewCacheMax - overviewEvictBatch)
	if toEvict < 1 {
		toEvict = 1
	}
	if toEvict > len(items) {
		toEvict = len(items)
	}
	for i := 0; i < toEvict; i++ {
		delete(overviewCache, items[i].key)
	}
}

func overviewCacheParams(r *http.Request) (symbol, market, include string, limit int, key string) {
	symbol = strings.ToUpper(pathParam(r.URL.Path, "/market/symbols/", "/overview"))
	q := r.URL.Query()
	market = strings.ToUpper(defaultStr(q.Get("market"), "US"))
	include = strings.ToLower(defaultStr(q.Get("include"), "core"))
	if include != "all" {
		include = "core"
	}
	limit = clampInt(intQuery(q.Get("historyLimit"), 120), 1, 1000)
	key = fmt.Sprintf("%s|%s|%s|%d", symbol, market, include, limit)
	return symbol, market, include, limit, key
}

func (s *Server) SymbolOverview(w http.ResponseWriter, r *http.Request) {
	symbol, market, include, limit, key := overviewCacheParams(r)
	now := time.Now()
	overviewMu.Lock()
	if e, ok := overviewCache[key]; ok && now.Sub(e.at) < overviewTTL {
		overviewMu.Unlock()
		Success(w, e.raw)
		return
	}
	overviewMu.Unlock()

	raw, err, _ := overviewSF.Do(key, func() (json.RawMessage, error) {
		now := time.Now()
		overviewMu.Lock()
		if e, ok := overviewCache[key]; ok && now.Sub(e.at) < overviewTTL {
			overviewMu.Unlock()
			return e.raw, nil
		}
		overviewMu.Unlock()

		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Second)
		defer cancel()
		data := s.symbolOverviewDataCtx(fetchCtx, symbol, market, include, limit)
		encoded, merr := json.Marshal(data)
		if merr != nil {
			return nil, merr
		}
		overviewMu.Lock()
		evictOverviewCacheLocked(time.Now())
		overviewCache[key] = overviewEntry{raw: encoded, at: time.Now()}
		overviewMu.Unlock()
		return json.RawMessage(encoded), nil
	})
	if err == nil && len(raw) > 0 {
		Success(w, raw)
		return
	}
	Success(w, s.symbolOverviewDataCtx(r.Context(), symbol, market, include, limit))
}

func (s *Server) symbolOverviewDataCtx(ctx context.Context, symbol, market, include string, limit int) map[string]interface{} {
	var (
		instrument map[string]interface{}
		bars       []kline.Bar
		latestAI   map[string]interface{}
		wg         sync.WaitGroup
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if s != nil && s.DB != nil {
			instrument, _ = s.DB.GetInstrumentBySymbol(ctx, symbol)
		}
	}()
	go func() {
		defer wg.Done()
		if s != nil && s.Influx != nil {
			bars, _ = s.Influx.GetKlineSeries(ctx, market, symbol, "daily", "-1y", "now()", &limit)
		}
	}()
	go func() {
		defer wg.Done()
		if s != nil && s.DB != nil {
			latestAI, _ = s.DB.LatestAIAnalysis(ctx, symbol, market)
		}
	}()
	wg.Wait()
	name := symbol
	if instrument != nil && instrument["name"] != nil {
		name = fmt.Sprint(instrument["name"])
	}
	quote := quoteFromBars(bars)
	core := map[string]interface{}{
		"symbol": symbol, "market": market, "name": name,
		"fundamentals":     map[string]interface{}{"symbol": symbol, "name": name, "market": market},
		"quote":            quote,
		"techSnapshot":     map[string]interface{}{},
		"latestAiAnalysis": latestAI,
		"latestTrendScan":  nil,
		"meta":             map[string]interface{}{"include": "core", "priceSource": "history"},
	}
	s.enrichSymbolDetail(ctx, symbol, market, core)
	if include != "all" {
		return core
	}
	items := barsToJSON(bars)
	if len(items) > limit {
		items = items[len(items)-limit:]
	}
	core["history"] = map[string]interface{}{"items": items, "summary": map[string]interface{}{"count": len(items)}}
	return core
}

func (s *Server) SymbolAILatest(w http.ResponseWriter, r *http.Request) {
	symbol := pathParam(r.URL.Path, "/market/symbols/", "/ai/latest")
	market := defaultStr(r.URL.Query().Get("market"), "US")
	data, err := s.DB.LatestAIAnalysis(r.Context(), symbol, market)
	if err != nil {
		response.Error(w, "AI研判查询失败")
		return
	}
	if data != nil {
		flattenAI(data)
	}
	Success(w, data)
}

func (s *Server) FlowBoard(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind := defaultStr(q.Get("sectorKind"), "industry")
	limit := intQuery(q.Get("limit"), 20)
	Success(w, s.Flow.GetBoard(r.Context(), kind, limit))
}

func parseIDs(raw string) []int64 {
	parts := strings.Split(raw, ",")
	out := []int64{}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if n, err := strconv.ParseInt(p, 10, 64); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func quoteFromBars(bars []kline.Bar) map[string]interface{} {
	if len(bars) == 0 {
		return map[string]interface{}{}
	}
	last := bars[len(bars)-1]
	lastClose := floatVal(last.Close)
	prevClose := lastClose
	if len(bars) > 1 {
		prevClose = floatVal(bars[len(bars)-2].Close)
	}
	changeRate := 0.0
	if prevClose > 0 {
		changeRate = (lastClose - prevClose) / prevClose * 100
	}
	return map[string]interface{}{
		"last": lastClose, "close": lastClose, "changeRate": changeRate, "tradeDate": last.Date,
	}
}

func floatVal(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func barsToJSON(bars []kline.Bar) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(bars))
	for _, bar := range bars {
		out = append(out, map[string]interface{}{
			"date": bar.Date, "open": bar.Open, "high": bar.High, "low": bar.Low,
			"close": bar.Close, "volume": bar.Volume,
		})
	}
	return out
}
