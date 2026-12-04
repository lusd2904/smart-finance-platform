package dashboard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/scheduler"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/timeutil"
)

const summaryCacheTTL = 30 * time.Second

var sectionPerms = map[string]string{
	"asset": "quant:factor:list", "quotes": "market:kline:list", "heat": "market:heat:list",
	"watchSignals": "market:watchlist:list", "sentiment": "sentiment:news:list",
	"briefings": "market:finance:list", "health": "analysis:job:list",
}

type Service struct {
	db    *store.DB
	redis *redis.Client
	sched *scheduler.Runtime
	board boardCache
}

func New(db *store.DB, rdb *redis.Client, sched *scheduler.Runtime) *Service {
	return &Service{db: db, redis: rdb, sched: sched}
}

// OPS 2026-11-01: stale-while-revalidate. Summary is kept 10 min in Redis; a
// 30s ":fresh" marker decides when to rebuild. Once stale, callers get the
// cached copy immediately and one background goroutine (SETNX lock) rebuilds,
// so the 30s expiry no longer makes a user wait ~1.7s.
const summaryStaleTTL = 10 * time.Minute

func (s *Service) Summary(ctx context.Context, userID int64, permissions []string, refresh bool) (map[string]interface{}, error) {
	cacheKey := summaryCacheKey(userID, permissions)
	if !refresh {
		if cached, err := s.getJSON(ctx, cacheKey); err == nil && cached != nil {
			if cached["generatedAt"] != nil {
				if s.redis != nil {
					if n, _ := s.redis.Exists(ctx, cacheKey+":fresh").Result(); n == 0 {
						if ok, _ := s.redis.SetNX(ctx, cacheKey+":lock", 1, 20*time.Second).Result(); ok {
							perms := append([]string(nil), permissions...)
							go func() {
								bctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
								defer cancel()
								s.build(bctx, userID, perms, cacheKey)
								_ = s.redis.Del(bctx, cacheKey+":lock").Err()
							}()
						}
					}
				}
				cached["cached"] = true
				return cached, nil
			}
		}
	}
	return s.build(ctx, userID, permissions, cacheKey), nil
}

func (s *Service) build(ctx context.Context, userID int64, permissions []string, cacheKey string) map[string]interface{} {
	has := permChecker(permissions)
	sections := s.collect(ctx, userID, has)
	summary := map[string]interface{}{
		"generatedAt": timeutil.NowBeijingRFC(),
		"sessions":    marketSessions(),
		"cached":      false,
	}
	for k, v := range sections {
		summary[k] = v
	}
	_ = s.setJSON(ctx, cacheKey, summary, summaryStaleTTL)
	if s.redis != nil {
		_ = s.redis.Set(ctx, cacheKey+":fresh", 1, summaryCacheTTL).Err()
	}
	return summary
}

func summaryCacheKey(userID int64, permissions []string) string {
	perms := make([]string, 0, len(permissions))
	for _, p := range permissions {
		if p != "" {
			perms = append(perms, p)
		}
	}
	sort.Strings(perms)
	digest := sha256.Sum256([]byte(strings.Join(perms, ",")))
	return fmt.Sprintf("dashboard:summary:%d:%x", userID, digest[:8])
}

func permChecker(permissions []string) func(string) bool {
	set := map[string]bool{}
	for _, p := range permissions {
		set[p] = true
	}
	if set["*:*:*"] {
		return func(string) bool { return true }
	}
	return func(perm string) bool { return set[perm] }
}

func (s *Service) collect(ctx context.Context, userID int64, has func(string) bool) map[string]interface{} {
	out := map[string]interface{}{}
	sections := []struct {
		key  string
		perm string
		fn   func(context.Context) map[string]interface{}
	}{
		{"asset", sectionPerms["asset"], func(ctx context.Context) map[string]interface{} { return s.assetBlock(ctx, userID) }},
		{"quotes", sectionPerms["quotes"], func(ctx context.Context) map[string]interface{} { return s.quotesBlock(ctx) }},
		{"heat", sectionPerms["heat"], func(ctx context.Context) map[string]interface{} { return s.heatBlock(ctx) }},
		{"watchSignals", sectionPerms["watchSignals"], func(ctx context.Context) map[string]interface{} {
			if userID <= 0 {
				return denied("watchSignals")
			}
			return s.watchSignalsBlock(ctx, userID)
		}},
		{"sentiment", sectionPerms["sentiment"], func(ctx context.Context) map[string]interface{} { return s.sentimentBlock(ctx) }},
		{"briefings", sectionPerms["briefings"], func(ctx context.Context) map[string]interface{} { return s.briefingsBlock(ctx) }},
		{"health", sectionPerms["health"], func(ctx context.Context) map[string]interface{} { return s.healthBlock(ctx) }},
	}
	// 各区块互不依赖，并行查询（每条 SQL 到 lustone 有 ~40ms 往返，串行时整份总览要 2s+）。
	// 并发上限 4，给连接池（MaxOpen 8）留余量，不挤占登录等其它请求。
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, sec := range sections {
		if !has(sec.perm) {
			mu.Lock()
			out[sec.key] = denied(sec.key)
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			block := runSection(sec.key, sec.fn(ctx))
			mu.Lock()
			out[sec.key] = block
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func runSection(section string, block map[string]interface{}) map[string]interface{} {
	if block == nil {
		return empty(section, "unavailable")
	}
	return block
}

func empty(section, reason string) map[string]interface{} {
	return map[string]interface{}{"ok": false, "reason": reason, "data": nil}
}

func denied(section string) map[string]interface{} {
	return empty(section, "denied")
}

func marketSessions() []map[string]interface{} {
	meta := map[string]map[string]string{
		"US": {"label": "美股", "timezone": "America/New_York"},
		"HK": {"label": "港股", "timezone": "Asia/Hong_Kong"},
		"CN": {"label": "A股", "timezone": "Asia/Shanghai"},
	}
	var sessions []map[string]interface{}
	for _, market := range []string{"US", "HK", "CN"} {
		m := meta[market]
		loc, err := time.LoadLocation(m["timezone"])
		if err != nil {
			loc = time.UTC
		}
		now := time.Now().In(loc)
		isWeekday := now.Weekday() >= time.Monday && now.Weekday() <= time.Friday
		inSession := isWeekday && now.Hour() >= 9 && now.Hour() < 16
		status := "closed"
		if !isWeekday {
			status = "weekend"
		} else if inSession {
			status = "open"
		}
		sessions = append(sessions, map[string]interface{}{
			"market": market, "label": m["label"], "timezone": m["timezone"],
			"localDate": now.Format("2006-01-02"), "localTime": now.Format("15:04"), "status": status,
		})
	}
	return sessions
}

func (s *Service) assetBlock(ctx context.Context, userID int64) map[string]interface{} {
	var overview map[string]interface{}
	if userID > 0 {
		overview, _ = s.getJSON(ctx, fmt.Sprintf("readmodel:scheduled:overview:user:%d", userID))
	}
	if overview == nil && userID <= 1 {
		overview, _ = s.getJSON(ctx, "readmodel:scheduled:overview")
	}
	asset, positions := map[string]interface{}(nil), map[string]interface{}(nil)
	if overview != nil {
		if a, ok := overview["asset"].(map[string]interface{}); ok {
			asset = a
		}
		if p, ok := overview["position"].(map[string]interface{}); ok {
			positions = p
		}
	}
	if asset == nil {
		return map[string]interface{}{
			"ok": true, "reason": nil,
			"data": map[string]interface{}{
				"configured": false, "netAssets": nil, "availableCash": nil, "totalCash": nil, "currency": nil,
				"positionCount": posCount(positions), "totalUnrealizedPnl": posPnl(positions),
				"message": "读模型快照尚未生成",
			},
		}
	}
	return map[string]interface{}{
		"ok": true, "reason": nil,
		"data": map[string]interface{}{
			"configured": asset["configured"], "netAssets": asset["netAssets"], "availableCash": asset["availableCash"],
			"totalCash": asset["totalCash"], "currency": asset["currency"],
			"positionCount": posCount(positions), "totalUnrealizedPnl": posPnl(positions),
			"message": asset["message"],
		},
	}
}

func posCount(pos map[string]interface{}) int {
	if pos == nil {
		return 0
	}
	if v, ok := pos["count"].(float64); ok {
		return int(v)
	}
	return 0
}

func posPnl(pos map[string]interface{}) interface{} {
	if pos == nil {
		return nil
	}
	return pos["totalUnrealizedPnl"]
}

// 看板行情（sfp:cache:board:quotes，约 8MB）的进程内短缓存：
//   - 只缓存裁剪后的结果（指数/行情各前 8 条），不常驻 8MB 原始数据；
//   - 并发请求合并为一次 Redis 读取（singleflight），防击穿；
//   - 读取失败/缓存缺失时沿用上一份成功结果（最多 boardStaleMax），并标记 stale。
//
// 源 key 本身约 10 分钟刷新一次，顶部跑马灯走 WebSocket 不经此处，20s 缓存不影响实时性。
const (
	boardCacheTTL = 20 * time.Second
	boardStaleMax = 15 * time.Minute
)

type boardSnap struct {
	indices, quotes []interface{}
	source, stale   interface{}
	message         interface{}
	at              time.Time
}

type boardCache struct {
	mu       sync.Mutex
	last     *boardSnap // 最近一次成功（有数据）的结果
	inflight chan struct{}
	result   *boardSnap // 本轮 inflight 的结果（可能为 nil）
}

func (s *Service) loadBoard(ctx context.Context) *boardSnap {
	// OPS 2026-11-01: only the first 8 indices/quotes are needed; decode lazily
	// instead of building a generic map of the whole ~8MB payload (GC spikes).
	snap := s.loadBoardHead(ctx, "sfp:cache:board:quotes")
	if snap == nil {
		snap = s.loadBoardHead(ctx, "readmodel:scheduled:board")
	}
	return snap
}

func (s *Service) loadBoardHead(ctx context.Context, key string) *boardSnap {
	if s.redis == nil {
		return nil
	}
	raw, err := s.redis.Get(ctx, key).Bytes()
	if err != nil || len(raw) == 0 {
		return nil
	}
	var b struct {
		Indices json.RawMessage `json:"indices"`
		Quotes  json.RawMessage `json:"quotes"`
		Source  interface{}     `json:"source"`
		Stale   interface{}     `json:"stale"`
		Message interface{}     `json:"message"`
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil
	}
	return &boardSnap{
		indices: headArray(b.Indices, 8), quotes: headArray(b.Quotes, 8),
		source: b.Source, stale: b.Stale, message: b.Message, at: time.Now(),
	}
}

func headArray(raw json.RawMessage, n int) []interface{} {
	out := []interface{}{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return out
	}
	for len(out) < n && dec.More() {
		var v interface{}
		if err := dec.Decode(&v); err != nil {
			break
		}
		out = append(out, v)
	}
	return out
}

func (s *Service) boardSnapshot(ctx context.Context) *boardSnap {
	c := &s.board
	c.mu.Lock()
	if c.last != nil && time.Since(c.last.at) < boardCacheTTL {
		snap := c.last
		c.mu.Unlock()
		return snap
	}
	if ch := c.inflight; ch != nil { // 已有请求在取数，等它
		c.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
		}
		c.mu.Lock()
		snap := c.result
		if snap == nil {
			snap = c.fallbackLocked()
		}
		c.mu.Unlock()
		return snap
	}
	ch := make(chan struct{})
	c.inflight = ch
	c.mu.Unlock()

	// 取数与发起请求的 ctx 解耦，避免一个客户端断开导致整轮失败
	fctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	snap := s.loadBoard(fctx)
	cancel()

	c.mu.Lock()
	ok := snap != nil && (len(snap.indices) > 0 || len(snap.quotes) > 0)
	if ok {
		c.last = snap
	} else if fb := c.fallbackLocked(); fb != nil {
		snap = fb
	}
	c.result = snap
	c.inflight = nil
	close(ch)
	c.mu.Unlock()
	return snap
}

// fallbackLocked 返回上一份成功结果（标记 stale），过旧则返回 nil。调用方须持有 mu。
func (c *boardCache) fallbackLocked() *boardSnap {
	if c.last == nil || time.Since(c.last.at) > boardStaleMax {
		return nil
	}
	fb := *c.last
	fb.stale = true
	return &fb
}

func (s *Service) quotesBlock(ctx context.Context) map[string]interface{} {
	snap := s.boardSnapshot(ctx)
	if snap == nil {
		return map[string]interface{}{"ok": false, "reason": "看板缓存尚未生成", "data": map[string]interface{}{
			"indices": []interface{}{}, "quotes": []interface{}{},
		}}
	}
	indices, quotes := snap.indices, snap.quotes
	ok := len(indices) > 0 || len(quotes) > 0
	reason := interface{}(nil)
	if !ok {
		reason = snap.message
		if reason == nil {
			reason = "看板缓存尚未生成"
		}
	}
	return map[string]interface{}{
		"ok": ok, "reason": reason,
		"data": map[string]interface{}{
			"indices": indices, "quotes": quotes, "source": snap.source, "stale": snap.stale,
		},
	}
}

func (s *Service) heatBlock(ctx context.Context) map[string]interface{} {
	markets := map[string]interface{}{}
	for _, market := range []string{"US", "HK", "CN"} {
		row, err := s.db.GetLatestHeat(ctx, market)
		if err != nil || row == nil {
			markets[market] = nil
			continue
		}
		markets[market] = row
	}
	ok := false
	for _, v := range markets {
		if v != nil {
			ok = true
			break
		}
	}
	reason := interface{}(nil)
	if !ok {
		reason = "暂无热度快照，收盘任务完成后写入"
	}
	return map[string]interface{}{"ok": ok, "reason": reason, "data": markets}
}

func (s *Service) watchSignalsBlock(ctx context.Context, userID int64) map[string]interface{} {
	count, bullish, bearish, neutral, items, err := s.db.WatchlistOverview(ctx, userID)
	if err != nil {
		return empty("watchSignals", "unavailable")
	}
	signals := make([]map[string]interface{}, 0, len(items))
	for _, it := range items {
		sig := map[string]interface{}{
			"symbol": it.Symbol, "market": it.Market, "name": it.Name, "stance": it.Stance,
			"confidence": it.Confidence, "recommendation": it.Recommendation, "summary": it.Summary,
			"analysisTime": it.AnalysisTime,
		}
		if it.Last != nil {
			sig["last"] = *it.Last
		}
		if it.ChangeRate != nil {
			sig["changeRate"] = *it.ChangeRate
		}
		signals = append(signals, sig)
	}
	ok := len(signals) > 0
	reason := interface{}(nil)
	if !ok {
		reason = "暂无启用中的自选标的"
	}
	return map[string]interface{}{
		"ok": ok, "reason": reason,
		"data": map[string]interface{}{
			"count": count, "bullish": bullish, "bearish": bearish, "neutral": neutral,
			"aiAvailable": true, "signals": signals,
		},
	}
}

func (s *Service) sentimentBlock(ctx context.Context) map[string]interface{} {
	stats, err := s.db.SentimentStats(ctx)
	if err != nil {
		return empty("sentiment", "unavailable")
	}
	latest, _ := s.db.LatestSentimentAnalysis(ctx)
	return map[string]interface{}{
		"ok": true, "reason": nil,
		"data": map[string]interface{}{
			"total": stats["total"], "today": stats["today"], "unanalyzed": stats["unanalyzed"],
			"latestAnalysis": latest,
		},
	}
}

func (s *Service) briefingsBlock(ctx context.Context) map[string]interface{} {
	data, err := s.db.ListFinanceBriefings(ctx, 8)
	if err != nil {
		return empty("briefings", "unavailable")
	}
	ok := len(data) > 0
	reason := interface{}(nil)
	if !ok {
		reason = "简报尚未生成，采集任务完成后展示"
	}
	return map[string]interface{}{"ok": ok, "reason": reason, "data": data}
}

func (s *Service) healthBlock(ctx context.Context) map[string]interface{} {
	since := time.Now().Add(-24 * time.Hour)
	total, failed, _ := s.db.CountJobLogsSince(ctx, since)
	jobName, status, createTime, _ := s.db.LatestJobLog(ctx)
	lastJob := interface{}(nil)
	if jobName != "" {
		lastJob = map[string]interface{}{"jobName": jobName, "status": status, "createTime": createTime}
	}
	heartbeat, _ := s.sched.ReadHeartbeat(ctx)
	alive := scheduler.IsAlive(heartbeat)
	return map[string]interface{}{
		"ok": true, "reason": nil,
		"data": map[string]interface{}{
			"jobs24h":        map[string]interface{}{"total": total, "failed": failed},
			"lastJob":        lastJob,
			"schedulerAlive": alive,
			"coverage":       nil,
		},
	}
}

func (s *Service) getJSON(ctx context.Context, key string) (map[string]interface{}, error) {
	if s.redis == nil {
		return nil, nil
	}
	raw, err := s.redis.Get(ctx, key).Result()
	if err != nil || raw == "" {
		return nil, err
	}
	var out map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) setJSON(ctx context.Context, key string, value map[string]interface{}, ttl time.Duration) error {
	if s.redis == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.redis.Set(ctx, key, raw, ttl).Err()
}
