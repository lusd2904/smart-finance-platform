package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/cache"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/heat"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/influx"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/kline"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/quotes"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

// BoardCacheStore abstracts Redis JSON reads for BoardQuotes/HeatDaily testability.
type BoardCacheStore interface {
	GetJSON(ctx context.Context, key string) (map[string]interface{}, error)
}

type Server struct {
	Auth       *auth.Authenticator
	Influx     *influx.Client
	Heat       *store.HeatStore
	Cache      *cache.Cache
	BoardStore BoardCacheStore
	Quotes     *quotes.Service

	boardOnce sync.Once
	boardMem  *boardMemCache
}

func (s *Server) boardStore() BoardCacheStore {
	if s.BoardStore != nil {
		return s.BoardStore
	}
	if s.Cache != nil {
		return s.Cache
	}
	return nil
}

func (s *Server) boardCache() *boardMemCache {
	s.boardOnce.Do(func() {
		s.boardMem = newBoardMemCache(boardCacheTTL, maxBoardCacheEntries)
	})
	return s.boardMem
}

func (s *Server) Health(w http.ResponseWriter, _ *http.Request) {
	response.Success(w, map[string]string{"status": "ok", "service": "market-read"})
}

func (s *Server) Kline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	symbol := q.Get("symbol")
	market := q.Get("market")
	if market == "" {
		market = "US"
	}
	period := q.Get("period")
	start := q.Get("start")
	stop := q.Get("stop")
	if stop == "" {
		stop = "now()"
	}
	var limit *int
	if raw := q.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = &n
		}
	}
	bars, err := s.Influx.GetKlineSeries(r.Context(), market, symbol, period, start, stop, limit)
	if err != nil {
		response.Error(w, "查询K线失败")
		return
	}
	response.Success(w, map[string]interface{}{
		"symbol": symbol,
		"market": market,
		"klines": toJSONBars(bars),
	})
}

func (s *Server) SymbolHistory(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/market/symbols/")
	path = strings.TrimSuffix(path, "/history")
	symbol := path
	if i := strings.Index(symbol, "/"); i >= 0 {
		symbol = symbol[:i]
	}
	q := r.URL.Query()
	market := q.Get("market")
	if market == "" {
		market = "US"
	}
	limit := 120
	if raw := q.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	bars, err := s.Influx.GetKlineSeries(r.Context(), market, symbol, "daily", "-2y", "now()", &limit)
	if err != nil {
		response.Error(w, "查询K线失败")
		return
	}
	if len(bars) > limit {
		bars = bars[len(bars)-limit:]
	}
	response.Success(w, map[string]interface{}{
		"symbol": symbol,
		"market": market,
		"items":  toJSONBars(bars),
		"count":  len(bars),
	})
}

// OPS 2026-11-01: the board source key is ~8MB in Redis on v4 and refreshes
// about every 10 min; every request used to re-read and re-encode it. Keep the
// encoded data per (category, market, lite) for 15s, with per-key singleflight
// and bounded capacity so Redis I/O never blocks concurrent cache hits and
// arbitrary query parameters cannot cause unbounded memory growth.
// lite=1 (desktop 行情台) drops the duplicated "quotes" list and per-row fields
// the page never reads; without lite the payload is unchanged.
type boardEntry struct {
	raw        json.RawMessage
	at         time.Time
	lastAccess time.Time
}

type boardSFCall struct {
	done    chan struct{}
	raw     json.RawMessage
	payload map[string]interface{}
}

type boardMemCache struct {
	mu       sync.RWMutex
	entries  map[string]boardEntry
	ttl      time.Duration
	maxItems int

	sfMu     sync.Mutex
	inflight map[string]*boardSFCall
}

func newBoardMemCache(ttl time.Duration, maxItems int) *boardMemCache {
	if maxItems <= 0 {
		maxItems = maxBoardCacheEntries
	}
	return &boardMemCache{
		entries:  map[string]boardEntry{},
		ttl:      ttl,
		maxItems: maxItems,
		inflight: map[string]*boardSFCall{},
	}
}

func (c *boardMemCache) get(key string) (json.RawMessage, bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= c.ttl {
		if ok {
			delete(c.entries, key)
		}
		return nil, false
	}
	e.lastAccess = now
	c.entries[key] = e
	return e.raw, true
}

func (c *boardMemCache) set(key string, raw json.RawMessage) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	// Evict expired entries first before enforcing hard capacity cap.
	if len(c.entries) >= c.maxItems {
		if _, exists := c.entries[key]; !exists {
			for k, v := range c.entries {
				if now.Sub(v.at) >= c.ttl {
					delete(c.entries, k)
				}
			}
		}
	}
	for len(c.entries) >= c.maxItems {
		if _, exists := c.entries[key]; exists {
			break
		}
		var oldestKey string
		var oldestAt time.Time
		first := true
		for k, v := range c.entries {
			if first || v.lastAccess.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.lastAccess
				first = false
			}
		}
		if oldestKey != "" {
			delete(c.entries, oldestKey)
		} else {
			break
		}
	}
	c.entries[key] = boardEntry{raw: raw, at: now, lastAccess: now}
}

func (c *boardMemCache) len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

func (c *boardMemCache) do(ctx context.Context, key string, fn func(context.Context) (json.RawMessage, map[string]interface{})) (json.RawMessage, map[string]interface{}) {
	c.sfMu.Lock()
	if call, ok := c.inflight[key]; ok {
		c.sfMu.Unlock()
		select {
		case <-call.done:
			return call.raw, call.payload
		case <-ctx.Done():
			return nil, nil
		}
	}
	call := &boardSFCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.sfMu.Unlock()

	go func() {
		defer func() {
			c.sfMu.Lock()
			delete(c.inflight, key)
			c.sfMu.Unlock()
			close(call.done)
		}()
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		call.raw, call.payload = fn(sfCtx)
	}()

	select {
	case <-call.done:
		return call.raw, call.payload
	case <-ctx.Done():
		return nil, nil
	}
}

const (
	boardCacheTTL        = 15 * time.Second
	maxBoardCacheEntries = 32
)

var boardLiteFields = []string{"bars", "high", "low", "open", "prevClose", "source", "volume"}

var allowedBoardMarkets = map[string]bool{
	"":   true,
	"US": true,
	"HK": true,
	"CN": true,
}

var allowedBoardCategories = map[string]bool{
	"":              true,
	"all":           true,
	"listed":        true,
	"index":         true,
	"mag7":          true,
	"star":          true,
	"semiconductor": true,
	"software":      true,
	"tech":          true,
	"china":         true,
	"etf":           true,
	"finance":       true,
	"consumer":      true,
	"healthcare":    true,
	"energy":        true,
}

func isValidBoardCategory(cat string) bool {
	return allowedBoardCategories[strings.ToLower(strings.TrimSpace(cat))]
}

func parseExcludeWarrants(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

func isLowPriceWarrantRow(row map[string]interface{}) bool {
	market := strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["market"])))
	if market != "US" {
		return false
	}
	price := 0.0
	hasPrice := false
	for _, k := range []string{"price", "last", "close"} {
		if v, ok := row[k]; ok && v != nil {
			if f, ok := toFloat(v); ok {
				price = f
				hasPrice = true
				break
			}
		}
	}
	if !hasPrice || price >= 1.0 {
		return false
	}
	sym := strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["symbol"])))
	if idx := strings.IndexByte(sym, '.'); idx > 0 {
		sym = sym[:idx]
	}
	name := strings.ToLower(strings.TrimSpace(fmt.Sprint(row["name"])))
	if strings.Contains(name, "warrant") || strings.Contains(name, "权证") {
		return true
	}
	if len(sym) >= 5 {
		for _, suffix := range []string{"WW", "WS", "W", "R"} {
			if strings.HasSuffix(sym, suffix) {
				return true
			}
		}
	}
	return false
}

func toFloat(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(x), "%f", &f); err == nil {
			return f, true
		}
	}
	return 0, false
}

func filterWarrantsFromBoard(payload map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(payload))
	for k, v := range payload {
		out[k] = v
	}
	filterSlice := func(v interface{}) (interface{}, int, bool) {
		switch list := v.(type) {
		case []map[string]interface{}:
			filtered := make([]map[string]interface{}, 0, len(list))
			for _, row := range list {
				if !isLowPriceWarrantRow(row) {
					filtered = append(filtered, row)
				}
			}
			return filtered, len(filtered), true
		case []interface{}:
			filtered := make([]interface{}, 0, len(list))
			for _, item := range list {
				if row, ok := item.(map[string]interface{}); ok && isLowPriceWarrantRow(row) {
					continue
				}
				filtered = append(filtered, item)
			}
			return filtered, len(filtered), true
		default:
			return v, 0, false
		}
	}
	if rows, n, ok := filterSlice(out["rows"]); ok {
		out["rows"] = rows
		out["count"] = n
	}
	if quotes, _, ok := filterSlice(out["quotes"]); ok {
		out["quotes"] = quotes
	}
	return out
}

func parsePositiveInt(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(raw, "%d", &n); err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func paginateBoardRaw(raw json.RawMessage, pageNum, pageSize int) (json.RawMessage, bool) {
	var payload map[string]interface{}
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return raw, false
	}
	paged := paginateBoardPayload(payload, pageNum, pageSize)
	out, err := json.Marshal(paged)
	if err != nil {
		return raw, false
	}
	return json.RawMessage(out), true
}

func paginateBoardPayload(payload map[string]interface{}, pageNum, pageSize int) map[string]interface{} {
	if pageSize <= 0 {
		return payload
	}
	if pageSize > 200 {
		pageSize = 200
	}
	if pageNum <= 0 {
		pageNum = 1
	}
	out := make(map[string]interface{}, len(payload)+3)
	for k, v := range payload {
		out[k] = v
	}
	start := (pageNum - 1) * pageSize
	sliceList := func(v interface{}) (interface{}, int, bool) {
		switch list := v.(type) {
		case []map[string]interface{}:
			total := len(list)
			if start >= total {
				return []map[string]interface{}{}, total, true
			}
			end := start + pageSize
			if end > total {
				end = total
			}
			return list[start:end], total, true
		case []interface{}:
			total := len(list)
			if start >= total {
				return []interface{}{}, total, true
			}
			end := start + pageSize
			if end > total {
				end = total
			}
			return list[start:end], total, true
		default:
			return v, 0, false
		}
	}
	if rows, total, ok := sliceList(out["rows"]); ok {
		out["rows"] = rows
		out["total"] = total
		out["pageNum"] = pageNum
		out["pageSize"] = pageSize
		out["count"] = total
	}
	if quotes, _, ok := sliceList(out["quotes"]); ok {
		out["quotes"] = quotes
	}
	return out
}

func normalizeBoardQuery(rawCategory, rawMarket, rawLite, rawExcludeWarrants string) (category, market, lite, cacheKey string, excludeWarrants, cacheable bool) {
	category = strings.TrimSpace(rawCategory)
	market = strings.ToUpper(strings.TrimSpace(rawMarket))
	rawLite = strings.TrimSpace(rawLite)
	excludeWarrants = parseExcludeWarrants(rawExcludeWarrants)
	cacheable = true
	if !allowedBoardMarkets[market] {
		cacheable = false
	}
	switch rawLite {
	case "", "0":
		lite = "0"
	case "1":
		lite = "1"
	default:
		lite = "0"
		cacheable = false
	}
	if !isValidBoardCategory(category) {
		cacheable = false
	}
	ew := "0"
	if excludeWarrants {
		ew = "1"
	}
	cacheKey = category + "|" + market + "|" + lite + "|" + ew
	return category, market, lite, cacheKey, excludeWarrants, cacheable
}

func liteBoard(payload map[string]interface{}) map[string]interface{} {
	out := map[string]interface{}{}
	for k, v := range payload {
		if k != "quotes" {
			out[k] = v
		}
	}
	trim := func(v interface{}) interface{} {
		list, ok := v.([]map[string]interface{})
		if !ok {
			return v
		}
		res := make([]map[string]interface{}, len(list))
		for i, q := range list {
			m := make(map[string]interface{}, len(q))
			for k, x := range q {
				m[k] = x
			}
			for _, f := range boardLiteFields {
				delete(m, f)
			}
			res[i] = m
		}
		return res
	}
	out["rows"] = trim(out["rows"])
	out["indices"] = trim(out["indices"])
	return out
}

func (s *Server) BoardQuotes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	category, market, lite, key, excludeWarrants, paramCacheable := normalizeBoardQuery(q.Get("category"), q.Get("market"), q.Get("lite"), q.Get("excludeWarrants"))
	pageNum, hasPageNum := parsePositiveInt(q.Get("pageNum"))
	pageSize, hasPageSize := parsePositiveInt(q.Get("pageSize"))
	wantPaginate := hasPageNum || hasPageSize
	if wantPaginate {
		if !hasPageNum {
			pageNum = 1
		}
		if !hasPageSize {
			pageSize = 50
		}
		if pageSize > 200 {
			pageSize = 200
		}
	}
	mem := s.boardCache()

	reply := func(raw json.RawMessage, payload map[string]interface{}) bool {
		if raw != nil {
			if wantPaginate {
				raw, _ = paginateBoardRaw(raw, pageNum, pageSize)
			}
			response.Success(w, raw)
			return true
		}
		if payload != nil {
			if wantPaginate {
				payload = paginateBoardPayload(payload, pageNum, pageSize)
			}
			response.Success(w, payload)
			return true
		}
		return false
	}

	if paramCacheable {
		if raw, ok := mem.get(key); ok {
			reply(raw, nil)
			return
		}
	}

	load := func(loadCtx context.Context) (json.RawMessage, map[string]interface{}) {
		if paramCacheable {
			if raw, ok := mem.get(key); ok {
				return raw, nil
			}
		}
		rec := &boardRecorder{}
		s.boardQuotesUncached(rec, loadCtx, category, market)
		if rec.payload != nil && rec.cacheable {
			payload := rec.payload
			if excludeWarrants {
				payload = filterWarrantsFromBoard(payload)
			}
			if lite == "1" {
				payload = liteBoard(payload)
			}
			if raw, err := json.Marshal(payload); err == nil {
				if paramCacheable {
					mem.set(key, json.RawMessage(raw))
				}
				return json.RawMessage(raw), payload
			}
			return nil, payload
		}
		return nil, rec.payload
	}

	var raw json.RawMessage
	var payload map[string]interface{}
	if paramCacheable {
		raw, payload = mem.do(r.Context(), key, load)
	} else {
		raw, payload = load(r.Context())
	}

	if reply(raw, payload) {
		return
	}
	response.Error(w, "看板读取失败")
}

type boardRecorder struct {
	payload   map[string]interface{}
	cacheable bool
}

// loadBoardFromCache prefers per-market sharded Redis keys (sfp:cache:board:quotes:{mkt})
// to avoid loading the legacy 8MB monolithic key, falling back transparently to the legacy key.
func (s *Server) loadBoardFromCache(ctx context.Context, market string) (map[string]interface{}, bool) {
	st := s.boardStore()
	if st == nil {
		return nil, false
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	tryMarketKey := func(m string) (map[string]interface{}, bool) {
		for _, key := range []string{
			cache.BoardQuotesKeyPrefix + m,
			cache.BoardQuotesKeyPrefix + strings.ToLower(m),
		} {
			if cached, err := st.GetJSON(ctx, key); err == nil && hasQuotes(cached) {
				return cached, true
			}
		}
		return nil, false
	}

	if mkt != "" && allowedBoardMarkets[mkt] {
		if cached, ok := tryMarketKey(mkt); ok {
			return cached, true
		}
	} else if mkt == "" {
		merged := make([]interface{}, 0)
		var asOf interface{}
		var asOfStr string
		var source interface{}
		allShards := true
		for _, m := range []string{"US", "HK", "CN"} {
			part, ok := tryMarketKey(m)
			if !ok {
				allShards = false
				break
			}
			if part["asOf"] != nil {
				cur := strings.TrimSpace(fmt.Sprint(part["asOf"]))
				if cur != "" && cur != "<nil>" && (asOfStr == "" || cur > asOfStr) {
					asOfStr = cur
					asOf = part["asOf"]
				}
			}
			if source == nil && part["source"] != nil {
				source = part["source"]
			}
			if list, ok := part["quotes"].([]interface{}); ok {
				merged = append(merged, list...)
			} else if rows, ok := part["rows"].([]interface{}); ok {
				merged = append(merged, rows...)
			}
		}
		if allShards && len(merged) > 0 {
			out := map[string]interface{}{
				"quotes": merged,
				"asOf":   asOf,
			}
			if source != nil {
				out["source"] = source
			}
			return out, true
		}
	}

	// Backward-compatible fallback to the legacy unified board key.
	if cached, err := st.GetJSON(ctx, cache.BoardQuotesKey); err == nil && hasQuotes(cached) {
		return cached, true
	}
	return nil, false
}

func (s *Server) boardQuotesUncached(rec *boardRecorder, ctx context.Context, category, market string) {
	if cached, ok := s.loadBoardFromCache(ctx, market); ok {
		payload := cache.FilterBoardPayload(cached, category, market)
		if payload["source"] == nil {
			payload["source"] = "cache"
		}
		payload["stale"] = false
		rec.payload, rec.cacheable = payload, true
		return
	}
	if st := s.boardStore(); st != nil {
		scheduled, err := st.GetJSON(ctx, cache.ScheduledBoard)
		if err == nil && scheduled != nil && scheduled["items"] != nil {
			adapted := cache.AdaptScheduledBoard(scheduled)
			payload := cache.FilterBoardPayload(adapted, category, market)
			payload["source"] = "scheduled"
			payload["stale"] = true
			rec.payload, rec.cacheable = payload, true
			return
		}
	}
	rec.payload = (map[string]interface{}{
		"quotes":  []interface{}{},
		"indices": []interface{}{},
		"rows":    []interface{}{},
		"source":  "empty",
		"stale":   true,
		"count":   0,
		"message": "看板缓存尚未生成，请等待 jobs 预热",
	})
}

func (s *Server) HeatDaily(w http.ResponseWriter, r *http.Request) {
	market, err := heat.NormalizeMarket(r.URL.Query().Get("market"))
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("market-read", err))
		return
	}
	tradeDate := strings.TrimSpace(r.URL.Query().Get("tradeDate"))
	ctx := r.Context()
	var heatRow *store.HeatRow
	sessionDate := tradeDate
	if sessionDate != "" {
		if len(sessionDate) >= 10 {
			sessionDate = sessionDate[:10]
		}
		heatRow, err = s.Heat.GetHeat(ctx, market, sessionDate)
	} else {
		heatRow, err = s.Heat.GetLatestHeat(ctx, market)
		if heatRow != nil {
			sessionDate = heatRow.TradeDate
		}
	}
	if err != nil {
		response.Error(w, "热度查询失败")
		return
	}
	if heatRow == nil {
		if sessionDate == "" {
			sessionDate = todayInMarket(market)
		}
		response.Success(w, map[string]interface{}{
			"market":      market,
			"tradeDate":   sessionDate,
			"empty":       true,
			"loadingHint": "暂无该日热度快照，收盘任务完成后将自动写入。",
			"heat":        nil,
			"top50":       []interface{}{},
			"meta":        store.MarketMeta(market),
		})
		return
	}
	top50Rows, err := s.Heat.ListTop50(ctx, market, heatRow.TradeDate)
	if err != nil {
		response.Error(w, "Top50 查询失败")
		return
	}
	top50 := store.SerializeTop50(top50Rows)
	s.Heat.FillMissingLastFromDaily(ctx, market, heatRow.TradeDate, top50)
	// board quotes cache is ~8MB; only load it when some Top50 row still lacks a price.
	needBoard := false
	for _, item := range top50 {
		if item["last"] == nil {
			needBoard = true
			break
		}
	}
	if needBoard {
		if board, ok := s.loadBoardFromCache(ctx, market); ok {
			cache.EnrichTop50Last(top50, board, market)
		}
	}

	user := auth.UserFrom(ctx)
	if user != nil {
		watch, _ := s.Heat.WatchlistSymbols(ctx, user.UserID)
		for _, item := range top50 {
			key := strings.ToUpper(fmt.Sprint(item["symbol"])) + "|" + market
			item["inWatchlist"] = watch[key]
		}
	}
	response.Success(w, map[string]interface{}{
		"market":    market,
		"tradeDate": heatRow.TradeDate,
		"empty":     false,
		"heat":      store.SerializeHeat(heatRow),
		"top50":     top50,
		"meta":      store.MarketMeta(market),
	})
}

func (s *Server) HeatTrend(w http.ResponseWriter, r *http.Request) {
	market, err := heat.NormalizeMarket(r.URL.Query().Get("market"))
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("market-read", err))
		return
	}
	days := 5
	if raw := r.URL.Query().Get("days"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			days = n
		}
	}
	rows, err := s.Heat.ListHeatTrend(r.Context(), market, days)
	if err != nil {
		response.Error(w, "热度趋势查询失败")
		return
	}
	points := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		points = append(points, map[string]interface{}{
			"tradeDate":      row.TradeDate,
			"indexChangePct": sqlNullFloat(row.IndexChangePct),
			"totalTurnover":  sqlNullFloat(row.TotalTurnover),
			"heatScore":      sqlNullFloat(row.HeatScore),
			"advanceCount":   sqlNullInt(row.AdvanceCount),
			"declineCount":   sqlNullInt(row.DeclineCount),
		})
	}
	response.Success(w, map[string]interface{}{"market": market, "days": days, "points": points})
}

func (s *Server) HeatDates(w http.ResponseWriter, r *http.Request) {
	market, err := heat.NormalizeMarket(r.URL.Query().Get("market"))
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("market-read", err))
		return
	}
	limit := 30
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	dates, err := s.Heat.ListHeatDates(r.Context(), market, limit)
	if err != nil {
		response.Error(w, "交易日查询失败")
		return
	}
	response.Success(w, map[string]interface{}{"market": strings.ToUpper(market), "dates": dates})
}

func (s *Server) HeatConfig(w http.ResponseWriter, r *http.Request) {
	weights := s.Cache.ResolveHeatWeights(r.Context())
	markets := map[string]interface{}{}
	for code, meta := range heat.MarketMeta {
		markets[code] = map[string]interface{}{
			"label":         meta.Label,
			"currency":      meta.Currency,
			"indexSymbol":   meta.IndexSymbol,
			"indexName":     meta.IndexName,
			"capFilterRule": meta.CapRule,
		}
	}
	keys := make([]string, 0, len(heat.WeightConfigKeys))
	for k := range heat.WeightConfigKeys {
		keys = append(keys, k)
	}
	response.Success(w, map[string]interface{}{
		"weights":    weights,
		"markets":    markets,
		"configKeys": keys,
	})
}

func (s *Server) IndexQuotes(w http.ResponseWriter, r *http.Request) {
	if s.Quotes != nil {
		response.Success(w, s.Quotes.IndexQuotes(r.Context()))
		return
	}
	cached, err := s.Cache.GetJSON(r.Context(), cache.IndexQuotesKey)
	if err == nil && cached != nil {
		cached["cached"] = true
		response.Success(w, cached)
		return
	}
	response.Success(w, map[string]interface{}{
		"items":  []interface{}{},
		"asOf":   nil,
		"cached": false,
	})
}

func (s *Server) LiveQuotes(w http.ResponseWriter, r *http.Request) {
	pairs := quotes.ParseSymbolsQuery(r.URL.Query().Get("symbols"))
	if s.Quotes == nil {
		response.Success(w, map[string]interface{}{
			"items":  []interface{}{},
			"asOf":   nil,
			"source": "empty",
			"cached": false,
		})
		return
	}
	response.Success(w, s.Quotes.LiveQuotes(r.Context(), pairs))
}

func toJSONBars(bars []kline.Bar) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(bars))
	for _, bar := range bars {
		out = append(out, map[string]interface{}{
			"date":   bar.Date,
			"open":   bar.Open,
			"high":   bar.High,
			"low":    bar.Low,
			"close":  bar.Close,
			"volume": bar.Volume,
		})
	}
	return out
}

func hasQuotes(payload map[string]interface{}) bool {
	if payload == nil {
		return false
	}
	if q, ok := payload["quotes"].([]interface{}); ok && len(q) > 0 {
		return true
	}
	if rows, ok := payload["rows"].([]interface{}); ok && len(rows) > 0 {
		return true
	}
	return false
}

func sqlNullFloat(v sql.NullFloat64) interface{} {
	if v.Valid {
		return v.Float64
	}
	return nil
}

func sqlNullInt(v sql.NullInt64) interface{} {
	if v.Valid {
		return v.Int64
	}
	return nil
}

func todayInMarket(market string) string {
	meta, ok := heat.MarketMeta[strings.ToUpper(market)]
	if !ok {
		return time.Now().UTC().Format("2006-01-02")
	}
	loc, err := time.LoadLocation(meta.Timezone)
	if err != nil {
		return time.Now().UTC().Format("2006-01-02")
	}
	return time.Now().In(loc).Format("2006-01-02")
}
