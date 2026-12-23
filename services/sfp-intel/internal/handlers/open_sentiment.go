package handlers

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/store"
)

// 只读舆情开放接口 GET /open/sentiment/{market,news,analysis,symbols,clusters,impacts}
// 鉴权：Authorization: Bearer <token> 或 X-API-Token 或 X-Sentiment-Token，
// 与环境变量 OPEN_SENTIMENT_TOKEN_SHA256（令牌的 SHA-256 十六进制）比对；未配置则 503。
// 服务端 60s 缓存（命中缓存不消耗限流配额），按令牌整体限流（默认 60 次/分钟，OPEN_SENTIMENT_RATE_PER_MIN）。

var openCST = time.FixedZone("CST", 8*3600)

type OpenSentiment struct {
	Store       *store.Store
	hash        []byte
	rate        int
	mu          sync.Mutex
	cache       map[string]cacheEntry
	buckets     map[string]*bucket
	failBuckets map[string]*bucket
	sf          singleflight.Group
}

type cacheEntry struct {
	body []byte
	exp  time.Time
}
type bucket struct {
	n     int
	reset time.Time
}

const (
	openCacheTTL      = 60 * time.Second
	openCacheMaxItems = 500
	openFailIPMax     = 30
)

var errOpenNotFound = errors.New("use /open/sentiment/{market,news,analysis,symbols,clusters,impacts}")

func NewOpenSentiment(st *store.Store) *OpenSentiment {
	o := &OpenSentiment{
		Store:       st,
		rate:        60,
		cache:       map[string]cacheEntry{},
		buckets:     map[string]*bucket{},
		failBuckets: map[string]*bucket{},
	}
	if h, err := hex.DecodeString(strings.TrimSpace(strings.ToLower(os.Getenv("OPEN_SENTIMENT_TOKEN_SHA256")))); err == nil && len(h) == sha256.Size {
		o.hash = h
	}
	if v, err := strconv.Atoi(os.Getenv("OPEN_SENTIMENT_RATE_PER_MIN")); err == nil && v > 0 {
		o.rate = v
	}
	return o
}

func openJSON(w http.ResponseWriter, code int, v interface{}) {
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write(b)
}

func extractOpenToken(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-Sentiment-Token")); v != "" {
		return v
	}
	if v := strings.TrimSpace(r.Header.Get("X-API-Token")); v != "" {
		return v
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) >= 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func (o *OpenSentiment) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		openJSON(w, http.StatusMethodNotAllowed, map[string]interface{}{"code": 405, "msg": "only GET"})
		return
	}
	if o.hash == nil {
		openJSON(w, http.StatusServiceUnavailable, map[string]interface{}{"code": 503, "msg": "open sentiment api disabled"})
		return
	}
	clientIP := loginClientIP(r)
	if o.isFailIPBlocked(clientIP, time.Now()) {
		openJSON(w, http.StatusTooManyRequests, map[string]interface{}{"code": 429, "msg": "too many failed auth attempts"})
		return
	}
	tok := extractOpenToken(r)
	sum := sha256.Sum256([]byte(tok))
	if tok == "" || subtle.ConstantTimeCompare(sum[:], o.hash) != 1 {
		o.recordFailIP(clientIP, time.Now())
		openJSON(w, http.StatusUnauthorized, map[string]interface{}{"code": 401, "msg": "invalid or missing token (Authorization: Bearer / X-API-Token / X-Sentiment-Token)"})
		return
	}
	now := time.Now()
	cleanPath := strings.TrimSuffix(r.URL.Path, "/")
	key := cleanPath + "?" + canonicalQuery(cleanPath, r)
	o.mu.Lock()
	if ce, hit := o.cache[key]; hit && now.Before(ce.exp) {
		o.mu.Unlock()
		w.Header().Set("X-Cache", "HIT")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(ce.body)
		return
	}
	ip := "token" // 出口 IP 可能轮换（如 WARP），按令牌整体限流
	b := o.buckets[ip]
	if b == nil || now.After(b.reset) {
		if len(o.buckets) > 1000 {
			o.buckets = map[string]*bucket{}
		}
		b = &bucket{reset: now.Add(time.Minute)}
		o.buckets[ip] = b
	}
	b.n++
	over := b.n > o.rate
	resetAt := b.reset
	o.mu.Unlock()
	if over {
		retryAfter := int(time.Until(resetAt).Seconds()) + 1
		if retryAfter < 1 {
			retryAfter = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		openJSON(w, http.StatusTooManyRequests, map[string]interface{}{"code": 429, "msg": "rate limited"})
		return
	}

	sfKey := key
	if cleanPath != "/open/sentiment/market" &&
		cleanPath != "/open/sentiment/news" &&
		cleanPath != "/open/sentiment/analysis" &&
		cleanPath != "/open/sentiment/symbols" && cleanPath != "/open/sentiment/clusters" && cleanPath != "/open/sentiment/impacts" {
		openJSON(w, http.StatusNotFound, map[string]interface{}{"code": 404, "msg": errOpenNotFound.Error()})
		return
	}

	res, err, _ := o.sf.Do(sfKey, func() (interface{}, error) {
		sfNow := time.Now()
		o.mu.Lock()
		if ce, hit := o.cache[sfKey]; hit && sfNow.Before(ce.exp) {
			o.mu.Unlock()
			return ce.body, nil
		}
		o.mu.Unlock()

		sfCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		sr := r.Clone(sfCtx)

		if o.Store == nil {
			return nil, errors.New("store unavailable")
		}
		var data interface{}
		var qErr error
		switch cleanPath {
		case "/open/sentiment/market":
			data, qErr = o.market(sr)
		case "/open/sentiment/news":
			data, qErr = o.news(sr)
		case "/open/sentiment/analysis":
			data, qErr = o.analysis(sr)
		case "/open/sentiment/symbols":
			data, qErr = o.symbols(sr)
		case "/open/sentiment/clusters":
			data, qErr = o.Store.OpenEventClusters(sr.Context(), sr.URL.Query().Get("market"), sr.URL.Query().Get("event_type"), sr.URL.Query().Get("high_risk_only") == "1" || strings.EqualFold(sr.URL.Query().Get("high_risk_only"), "true"), intParam(sr, "hours", 72, 1, 720), intParam(sr, "limit", 20, 1, 100))
		case "/open/sentiment/impacts":
			data, qErr = o.Store.OpenRecentImpacts(sr.Context(), sr.URL.Query().Get("market"), intParam(sr, "hours", 72, 1, 720), intParam(sr, "limit", 50, 1, 200))
		}
		if qErr != nil {
			return nil, qErr
		}
		bBody, merr := json.Marshal(map[string]interface{}{
			"code":        200,
			"generatedAt": sfNow.In(openCST).Format("2006-01-02T15:04:05+08:00"),
			"cacheTtlSec": int(openCacheTTL.Seconds()),
			"data":        data,
		})
		if merr != nil {
			return nil, merr
		}
		o.mu.Lock()
		if len(o.cache) >= openCacheMaxItems {
			o.evictCacheLocked(sfNow)
		}
		o.cache[sfKey] = cacheEntry{body: bBody, exp: sfNow.Add(openCacheTTL)}
		o.mu.Unlock()
		return bBody, nil
	})
	if err != nil {
		openJSON(w, http.StatusBadGateway, map[string]interface{}{"code": 502, "msg": "query failed"})
		return
	}
	body := res.([]byte)
	w.Header().Set("X-Cache", "MISS")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (o *OpenSentiment) isFailIPBlocked(ip string, now time.Time) bool {
	if ip == "" {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	b := o.failBuckets[ip]
	return b != nil && now.Before(b.reset) && b.n >= openFailIPMax
}

func (o *OpenSentiment) recordFailIP(ip string, now time.Time) {
	if ip == "" {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	b := o.failBuckets[ip]
	if b == nil || !now.Before(b.reset) {
		if len(o.failBuckets) >= 1000 {
			for k, v := range o.failBuckets {
				if !now.Before(v.reset) {
					delete(o.failBuckets, k)
				}
			}
			if len(o.failBuckets) >= 1000 {
				o.failBuckets = map[string]*bucket{}
			}
		}
		b = &bucket{reset: now.Add(time.Minute)}
		o.failBuckets[ip] = b
	}
	b.n++
}

func (o *OpenSentiment) evictCacheLocked(now time.Time) {
	for k, ce := range o.cache {
		if !now.Before(ce.exp) {
			delete(o.cache, k)
		}
	}
	if len(o.cache) < openCacheMaxItems {
		return
	}
	type item struct {
		key string
		exp time.Time
	}
	items := make([]item, 0, len(o.cache))
	for k, ce := range o.cache {
		items = append(items, item{key: k, exp: ce.exp})
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].exp.Before(items[j].exp)
	})
	toEvict := len(items) / 4
	if toEvict < 1 {
		toEvict = 1
	}
	for i := 0; i < toEvict; i++ {
		delete(o.cache, items[i].key)
	}
}

var openQueryWhitelist = map[string]map[string]bool{
	"/open/sentiment/market": {},
	"/open/sentiment/news": {
		"page": true, "page_size": true, "pageSize": true,
		"start": true, "begin": true, "begin_time": true,
		"end": true, "end_time": true,
		"updated_since": true, "updatedSince": true,
		"skip_analysis": true, "type": true, "source": true,
		"hours": true, "limit": true, "market": true,
	},
	"/open/sentiment/analysis": {
		"page": true, "page_size": true, "pageSize": true,
		"start": true, "begin": true, "begin_time": true,
		"end": true, "end_time": true,
		"updated_since": true, "updatedSince": true,
	},
	"/open/sentiment/symbols": {
		"symbols": true, "market": true, "limit": true,
	},
	"/open/sentiment/clusters": {"market": true, "event_type": true, "high_risk_only": true, "hours": true, "limit": true},
	"/open/sentiment/impacts":  {"market": true, "hours": true, "limit": true},
}

func canonicalQuery(cleanPath string, r *http.Request) string {
	allowed := openQueryWhitelist[cleanPath]
	if len(allowed) == 0 {
		return ""
	}
	q := r.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		if allowed[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(k + "=" + strings.Join(q[k], ",") + "&")
	}
	return sb.String()
}

func intParam(r *http.Request, k string, def, min, max int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(k))
	if err != nil {
		return def
	}
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func parseTimeParam(r *http.Request, keys ...string) time.Time {
	layouts := []string{
		time.RFC3339,
		"2006-01-02T15:04:05+08:00",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, k := range keys {
		raw := strings.TrimSpace(r.URL.Query().Get(k))
		if raw == "" {
			continue
		}
		for _, layout := range layouts {
			if t, err := time.ParseInLocation(layout, raw, openCST); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

func parseSkipFilter(r *http.Request) *int {
	if v := strings.TrimSpace(r.URL.Query().Get("skip_analysis")); v == "0" || v == "1" {
		n, _ := strconv.Atoi(v)
		return &n
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("type"))) {
	case "brief", "morning", "zaobao", "早报":
		n := 1
		return &n
	case "single", "news", "单条":
		n := 0
		return &n
	}
	return nil
}

func avg(bs []store.OpenBatch, since time.Time, live bool) (*float64, int) {
	var s float64
	n := 0
	for _, b := range bs {
		if b.USScore == nil || (live && b.Backfill) {
			continue
		}
		t, _ := time.Parse("2006-01-02T15:04:05-07:00", b.Time)
		if t.Before(since) {
			continue
		}
		s += *b.USScore
		n++
	}
	if n == 0 {
		return nil, 0
	}
	v := math.Round(s/float64(n)*100) / 100
	return &v, n
}

// GET /open/sentiment/market  — 最新一批（非补分析）AI 舆情研判 + 近 1h/6h/24h 美股分均值
func (o *OpenSentiment) market(r *http.Request) (interface{}, error) {
	now := time.Now()
	bs, err := o.Store.OpenBatches(r.Context(), now.Add(-24*time.Hour), 300, true)
	if err != nil {
		return nil, err
	}
	var latest *store.OpenBatch
	for i := range bs {
		if !bs[i].Backfill {
			latest = &bs[i]
			break
		}
	}
	a1, n1 := avg(bs, now.Add(-time.Hour), true)
	a6, n6 := avg(bs, now.Add(-6*time.Hour), true)
	a24, n24 := avg(bs, now.Add(-24*time.Hour), true)
	recent := []map[string]interface{}{}
	for _, b := range bs {
		if b.Backfill {
			continue
		}
		recent = append(recent, map[string]interface{}{"time": b.Time, "usScore": b.USScore, "usDirection": b.USDirection, "newsCount": b.NewsCount})
		if len(recent) >= 12 {
			break
		}
	}
	return map[string]interface{}{
		"scoreRange": "-10~10（us/hk/a 分别为美股/港股/A股）",
		"latest":     latest,
		"usAvg":      map[string]interface{}{"1h": a1, "1hBatches": n1, "6h": a6, "6hBatches": n6, "24h": a24, "24hBatches": n24},
		"recent":     recent,
	}, nil
}

// GET /open/sentiment/news
// - 兼容：hours/limit/market → 含 batches + news + events（news 已带来源/类型/分析结果）
// - 分页：page/page_size + start/end/source/skip_analysis|type/updated_since → {total,page,pageSize,items}
func (o *OpenSentiment) news(r *http.Request) (interface{}, error) {
	page := r.URL.Query().Get("page")
	pageSize := r.URL.Query().Get("page_size")
	if pageSize == "" {
		pageSize = r.URL.Query().Get("pageSize")
	}
	paginated := page != "" || pageSize != "" || r.URL.Query().Get("start") != "" || r.URL.Query().Get("updated_since") != "" || r.URL.Query().Get("updatedSince") != ""

	skip := parseSkipFilter(r)
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	start := parseTimeParam(r, "start", "begin", "begin_time")
	end := parseTimeParam(r, "end", "end_time")
	updatedSince := parseTimeParam(r, "updated_since", "updatedSince")

	if paginated {
		pg := intParam(r, "page", 1, 1, 100000)
		ps := intParam(r, "page_size", 0, 1, 200)
		if ps == 0 {
			ps = intParam(r, "pageSize", 50, 1, 200)
		}
		if start.IsZero() && updatedSince.IsZero() {
			start = time.Now().Add(-24 * time.Hour)
		}
		items, total, err := o.Store.OpenNewsPage(r.Context(), store.OpenNewsQuery{
			Start: start, End: end, UpdatedSince: updatedSince, Source: source, SkipAnalysis: skip, Page: pg, PageSize: ps,
		})
		if err != nil {
			return nil, err
		}
		if items == nil {
			items = []store.OpenNews{}
		}
		return map[string]interface{}{
			"total": total, "page": pg, "pageSize": ps, "items": items,
			"fieldNotes": map[string]string{
				"source":         "来源渠道代码（如 sina、wallstreetcn、x_morning_report）",
				"url":            "原文链接",
				"newsType":       "早报（skip_analysis=1）或 单条（skip_analysis=0）",
				"skipAnalysis":   "1=早报不需 AI 分析；0=单条资讯需 AI 分析",
				"analysisStatus": "not_applicable|pending|ready",
				"analysis":       "早报恒为 null；单条未分析为 null+pending；已分析为所属批次结果",
				"timeZone":       "所有时间字段均为北京时间（+08:00）",
			},
		}, nil
	}

	hours := intParam(r, "hours", 6, 1, 48)
	limit := intParam(r, "limit", 50, 1, 200)
	market := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("market")))
	if market != "" && market != "US" && market != "HK" && market != "CN" {
		market = ""
	}
	since := time.Now().Add(-time.Duration(hours) * time.Hour)
	bs, err := o.Store.OpenBatches(r.Context(), since, 40, true)
	if err != nil {
		return nil, err
	}
	batches := []store.OpenBatch{}
	for _, b := range bs {
		if !b.Backfill {
			batches = append(batches, b)
		}
	}
	news, _, err := o.Store.OpenNewsPage(r.Context(), store.OpenNewsQuery{
		Start: since, End: time.Now().UTC().Add(10 * time.Minute), Source: source, SkipAnalysis: skip, Page: 1, PageSize: limit,
	})
	if err != nil {
		return nil, err
	}
	if news == nil {
		news = []store.OpenNews{}
	}
	ev, err := o.Store.OpenEvents(r.Context(), time.Now().Add(-48*time.Hour).In(openCST).Format("2006-01-02"), market, 30)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		ev = []store.OpenEvent{}
	}
	return map[string]interface{}{"hours": hours, "since": store.BJ(since.UTC()), "batches": batches, "news": news, "events": ev}, nil
}

// GET /open/sentiment/analysis?page=1&page_size=50&start=&end=&updated_since=
func (o *OpenSentiment) analysis(r *http.Request) (interface{}, error) {
	pg := intParam(r, "page", 1, 1, 100000)
	ps := intParam(r, "page_size", 0, 1, 200)
	if ps == 0 {
		ps = intParam(r, "pageSize", 50, 1, 200)
	}
	start := parseTimeParam(r, "start", "begin", "begin_time")
	end := parseTimeParam(r, "end", "end_time")
	updatedSince := parseTimeParam(r, "updated_since", "updatedSince")
	if start.IsZero() && updatedSince.IsZero() {
		start = time.Now().Add(-24 * time.Hour)
	}
	items, total, err := o.Store.OpenAnalysisPage(r.Context(), store.OpenAnalysisQuery{
		Start: start, End: end, UpdatedSince: updatedSince, Page: pg, PageSize: ps,
	})
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []store.OpenAnalysisItem{}
	}
	return map[string]interface{}{
		"total": total, "page": pg, "pageSize": ps, "items": items,
		"scoreRange": "-10~10（us/hk/a）",
		"fieldNotes": map[string]string{
			"newsIds":  "本批次覆盖的 sentiment_news.news_id 列表",
			"backfill": "true 表示补分析批次",
			"status":   "0=成功",
			"timeZone": "time 为北京时间（+08:00）",
		},
	}, nil
}

var symRe = regexp.MustCompile(`^[A-Z0-9.\-]{1,16}$`)

// GET /open/sentiment/symbols?symbols=AAPL,MRVL  或 ?market=US&limit=30 — 个股舆情分（-100~100，近72h时间衰减，约30分钟更新）
func (o *OpenSentiment) symbols(r *http.Request) (interface{}, error) {
	market := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("market")))
	if market != "US" && market != "HK" && market != "CN" {
		market = ""
	}
	var syms []string
	seen := map[string]bool{}
	add := func(v string) {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v == "" || !symRe.MatchString(v) {
			return
		}
		for _, x := range syms {
			if x == v {
				return
			}
		}
		syms = append(syms, v)
	}
	for _, raw := range strings.Split(r.URL.Query().Get("symbols"), ",") {
		s := strings.ToUpper(strings.TrimSpace(raw))
		if s == "" || !symRe.MatchString(s) {
			continue
		}
		seen[s] = true
		m := market
		if m == "" {
			switch {
			case strings.HasSuffix(s, ".HK"):
				m = "HK"
			case strings.HasSuffix(s, ".SH") || strings.HasSuffix(s, ".SZ") || strings.HasSuffix(s, ".BJ"):
				m = "CN"
			case len(s) == 6:
				m = "CN"
			case len(s) == 4 || len(s) == 5:
				m = "HK"
			default:
				m = "US"
			}
		}
		switch m {
		case "CN":
			bare := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(s, ".SH"), ".SZ"), ".BJ")
			add(bare)
			if strings.HasPrefix(bare, "6") {
				add(bare + ".SH")
			} else {
				add(bare + ".SZ")
			}
		case "HK":
			bare := strings.TrimSuffix(s, ".HK")
			if len(bare) == 4 {
				bare = "0" + bare
			}
			add(bare)
			add(bare + ".HK")
		case "US":
			bare := strings.TrimSuffix(s, ".US")
			add(bare)
			add(bare + ".US")
		}
		if len(syms) >= 100 {
			break
		}
	}
	limit := intParam(r, "limit", 30, 1, 100)
	rows, asOf, err := o.Store.OpenSymbols(r.Context(), syms, market, limit)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for _, x := range rows {
		found[strings.TrimSuffix(x.Symbol, ".US")] = true
	}
	missing := []string{}
	for s := range seen {
		if !found[strings.TrimSuffix(s, ".US")] {
			missing = append(missing, s)
		}
	}
	sort.Strings(missing)
	return map[string]interface{}{"asOf": asOf, "scoreRange": "-100~100", "items": rows, "missing": missing}, nil
}
