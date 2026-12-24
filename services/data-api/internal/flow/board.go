package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/cache"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/timeutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

const (
	sectorCachePrefix = "market:flow:board:"
	boardMemTTL       = 90 * time.Second
	boardEmptyMemTTL  = 5 * time.Second
	boardCacheTTLSec  = 90
	boardEmptyTTLSec  = 5
	sectorFetchPageSz = 500
)

var emHeaders = map[string]string{
	"User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36",
	"Referer":    "https://data.eastmoney.com/",
	"Accept":     "application/json, text/plain, */*",
}

var (
	eastmoneyPush2Base = "https://push2.eastmoney.com"
	eastmoneyDelayBase = "https://push2delay.eastmoney.com"
)

var sectorFS = map[string]string{
	"industry": "m:90+t:2",
	"concept":  "m:90+t:3",
}

type boardCall struct {
	done  chan struct{}
	value map[string]interface{}
}

type boardGroup struct {
	mu    sync.Mutex
	calls map[string]*boardCall
}

func (g *boardGroup) do(key string, fn func() map[string]interface{}) map[string]interface{} {
	g.mu.Lock()
	if call := g.calls[key]; call != nil {
		g.mu.Unlock()
		<-call.done
		return call.value
	}
	if g.calls == nil {
		g.calls = make(map[string]*boardCall)
	}
	call := &boardCall{done: make(chan struct{})}
	g.calls[key] = call
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		close(call.done)
		g.mu.Unlock()
	}()
	call.value = fn()
	return call.value
}

type memBoardEntry struct {
	payload map[string]interface{}
	expires time.Time
}

type sectorFetchResult struct {
	items          []map[string]interface{}
	totalSectors   int
	upCount        int
	downCount      int
	flatCount      int
	totalNetInflow float64
}

type Service struct {
	Cache  *cache.Cache
	DB     *sql.DB
	Client *http.Client
	group  boardGroup

	memMu sync.RWMutex
	mem   map[string]memBoardEntry
}

func New(cacheClient *cache.Cache) *Service {
	return NewWithDB(cacheClient, nil)
}

// NewWithDB constructs a flow board service backed by Redis cache and MySQL
// aggregates (limitUp, lhb, calendar, and latest trading day).
func NewWithDB(cacheClient *cache.Cache, db *sql.DB) *Service {
	return &Service{
		Cache:  cacheClient,
		DB:     db,
		Client: httpx.NewSafePublicHTTPClient(12 * time.Second),
	}
}

func (s *Service) getMemCache(key string, now time.Time) (map[string]interface{}, bool) {
	s.memMu.RLock()
	entry, ok := s.mem[key]
	s.memMu.RUnlock()
	if !ok || !now.Before(entry.expires) || entry.payload == nil {
		return nil, false
	}
	return entry.payload, true
}

func (s *Service) setMemCache(key string, payload map[string]interface{}, ttl time.Duration) {
	now := time.Now()
	s.memMu.Lock()
	if s.mem == nil {
		s.mem = make(map[string]memBoardEntry, 8)
	}
	for k, v := range s.mem {
		if !now.Before(v.expires) {
			delete(s.mem, k)
		}
	}
	if len(s.mem) >= 32 {
		s.mem = make(map[string]memBoardEntry, 8)
	}
	s.mem[key] = memBoardEntry{payload: payload, expires: now.Add(ttl)}
	s.memMu.Unlock()
}

func (s *Service) GetBoard(ctx context.Context, sectorKind string, limit int) map[string]interface{} {
	kind := sectorKind
	if kind != "industry" && kind != "concept" {
		kind = "industry"
	}
	if limit < 5 {
		limit = 5
	}
	if limit > 30 {
		limit = 30
	}
	cacheKey := fmt.Sprintf("%s%s:%d", sectorCachePrefix, kind, limit)
	staleKey := fmt.Sprintf("%sstale:%s:%d", sectorCachePrefix, kind, limit)
	if cached, ok := s.getMemCache(cacheKey, time.Now()); ok {
		return cached
	}
	if s.Cache != nil {
		if cached, err := s.Cache.GetJSON(ctx, cacheKey); err == nil && cached != nil && cached["sectors"] != nil {
			s.setMemCache(cacheKey, cached, boardMemTTL)
			return cached
		}
	}
	return s.group.do(cacheKey, func() map[string]interface{} {
		// Isolate shared singleflight work from caller cancellation to prevent cancel contagion.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
		defer cancel()
		if cached, ok := s.getMemCache(cacheKey, time.Now()); ok {
			return cached
		}
		if s.Cache != nil {
			if cached, err := s.Cache.GetJSON(fetchCtx, cacheKey); err == nil && cached != nil && cached["sectors"] != nil {
				s.setMemCache(cacheKey, cached, boardMemTTL)
				return cached
			}
		}
		secRes := s.fetchSectorStats(fetchCtx, kind, limit)
		sectors := secRes.items
		staleFallback := len(sectors) == 0
		if staleFallback && s.Cache != nil {
			if stale, err := s.Cache.GetJSON(fetchCtx, staleKey); err == nil && stale != nil && stale["sectors"] != nil {
				stale["stale"] = true
				s.setMemCache(cacheKey, stale, boardEmptyMemTTL)
				return stale
			}
		}
		industry := []map[string]interface{}{}
		concept := []map[string]interface{}{}
		if kind == "concept" {
			concept = sectors
		} else {
			industry = sectors
		}
		beijingNow := timeutil.NowBeijing()
		tradeDate := s.resolveLatestCNTradeDate(fetchCtx, beijingNow)
		limitUp, limitUpCount, limitUpSrc := s.loadLimitUpPool(fetchCtx, tradeDate)
		lhb, lhbSrc := s.loadLHBPool(fetchCtx, tradeDate)
		calendar, calSrc := s.loadCalendar(fetchCtx, tradeDate)

		payload := map[string]interface{}{
			"asOf":           beijingNow.Format("2006-01-02 15:04:05"),
			"tradeDate":      tradeDate,
			"sectorKind":     kind,
			"sectors":        sectors,
			"industry":       industry,
			"concept":        concept,
			"upCount":        secRes.upCount,
			"downCount":      secRes.downCount,
			"flatCount":      secRes.flatCount,
			"totalSectors":   secRes.totalSectors,
			"totalNetInflow": math.Round(secRes.totalNetInflow*100) / 100,
			"limitUp":        limitUp,
			"limitUpCount":   limitUpCount,
			"lhb":            lhb,
			"calendar":       calendar,
			"sources": map[string]string{
				"sectors":  "eastmoney",
				"limitUp":  limitUpSrc,
				"lhb":      lhbSrc,
				"calendar": calSrc,
			},
			"stale": staleFallback,
		}
		memTTL := boardMemTTL
		redisTTL := boardCacheTTLSec
		if len(sectors) == 0 {
			memTTL = boardEmptyMemTTL
			redisTTL = boardEmptyTTLSec
		}
		s.setMemCache(cacheKey, payload, memTTL)
		if s.Cache != nil {
			_ = s.Cache.SetJSON(fetchCtx, cacheKey, payload, redisTTL)
			if len(sectors) > 0 {
				_ = s.Cache.SetJSON(fetchCtx, staleKey, payload, 3600)
			}
		}
		return payload
	})
}

func (s *Service) fetchSectors(ctx context.Context, kind string, limit int) []map[string]interface{} {
	return s.fetchSectorStats(ctx, kind, limit).items
}

func (s *Service) fetchSectorStats(ctx context.Context, kind string, limit int) sectorFetchResult {
	fs, ok := sectorFS[kind]
	if !ok {
		fs = sectorFS["industry"]
	}
	res := s.fetchSectorsFrom(ctx, eastmoneyPush2Base, fs, limit)
	if len(res.items) == 0 {
		res = s.fetchSectorsFrom(ctx, eastmoneyDelayBase, fs, limit)
	}
	return res
}

func (s *Service) fetchSectorsFrom(ctx context.Context, base, fs string, limit int) sectorFetchResult {
	pz := sectorFetchPageSz
	if limit > pz {
		pz = limit
	}
	url := fmt.Sprintf(
		"%s/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f62&fs=%s&fields=f12,f14,f2,f3,f62,f184,f204,f205",
		base, pz, fs)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return sectorFetchResult{items: []map[string]interface{}{}}
	}
	for k, v := range emHeaders {
		req.Header.Set(k, v)
	}
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return sectorFetchResult{items: []map[string]interface{}{}}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return sectorFetchResult{items: []map[string]interface{}{}}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return sectorFetchResult{items: []map[string]interface{}{}}
	}
	var payload map[string]interface{}
	if json.Unmarshal(body, &payload) != nil {
		return sectorFetchResult{items: []map[string]interface{}{}}
	}
	return parseSectorPayloadStats(payload, limit)
}

func parseSectorPayloadStats(payload map[string]interface{}, limit int) sectorFetchResult {
	res := sectorFetchResult{items: []map[string]interface{}{}}
	data, _ := payload["data"].(map[string]interface{})
	rows, _ := data["diff"].([]interface{})
	for _, row := range rows {
		m, ok := row.(map[string]interface{})
		if !ok {
			continue
		}
		name := strings.TrimSpace(safeFlowStr(m["f14"]))
		if name == "" {
			continue
		}
		res.totalSectors++
		if chg, ok := flowFloat(m["f3"]); ok {
			switch {
			case chg > 0:
				res.upCount++
			case chg < 0:
				res.downCount++
			default:
				res.flatCount++
			}
		} else {
			res.flatCount++
		}
		if net, ok := flowFloat(m["f62"]); ok {
			res.totalNetInflow += net
		}
		if len(res.items) < limit {
			res.items = append(res.items, map[string]interface{}{
				"code":         safeFlowStr(m["f12"]),
				"name":         name,
				"last":         m["f2"],
				"changePct":    m["f3"],
				"netInflow":    m["f62"],
				"netInflowPct": m["f184"],
				"leaderName":   strings.ReplaceAll(safeFlowStr(m["f204"]), " ", ""),
				"leaderCode":   safeFlowStr(m["f205"]),
			})
		}
	}
	return res
}

func (s *Service) resolveLatestCNTradeDate(ctx context.Context, now time.Time) string {
	if s != nil && s.DB != nil {
		for _, q := range []string{
			`SELECT DATE_FORMAT(MAX(trade_date), '%Y-%m-%d') FROM market_heat_snapshot_meta WHERE market='CN'`,
			`SELECT DATE_FORMAT(MAX(trade_date), '%Y-%m-%d') FROM market_price_history_daily WHERE market='CN'`,
		} {
			var d sql.NullString
			if err := s.DB.QueryRowContext(ctx, q).Scan(&d); err == nil && strings.TrimSpace(d.String) != "" {
				return strings.TrimSpace(d.String)
			}
		}
	}
	// Fallback: walk back from Beijing today to the most recent CN trading weekday (excluding holidays if table exists).
	d := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	// Before CN market open (09:30 CST), step back to previous trading day.
	if now.Hour() < 9 || (now.Hour() == 9 && now.Minute() < 30) {
		d = d.AddDate(0, 0, -1)
	}
	for i := 0; i < 15; i++ {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday && !s.isCNHoliday(ctx, d.Format("2006-01-02")) {
			return d.Format("2006-01-02")
		}
		d = d.AddDate(0, 0, -1)
	}
	return now.Format("2006-01-02")
}

func (s *Service) isCNHoliday(ctx context.Context, dateStr string) bool {
	if s == nil || s.DB == nil {
		return false
	}
	var one int
	err := s.DB.QueryRowContext(ctx, `SELECT 1 FROM market_holiday WHERE UPPER(market)='CN' AND holiday_date=? LIMIT 1`, dateStr).Scan(&one)
	return err == nil
}

func (s *Service) loadLimitUpPool(ctx context.Context, tradeDate string) ([]map[string]interface{}, int, string) {
	empty := []map[string]interface{}{}
	if s == nil || s.DB == nil {
		return empty, 0, "none"
	}
	// Primary: market_heat_snapshot (CN latest trading date, limit_flag=1 or change_pct >= 9.8).
	snapDate := tradeDate
	var maxSnapDate sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(trade_date),'%Y-%m-%d') FROM market_heat_snapshot WHERE market='CN'`).Scan(&maxSnapDate); err == nil && strings.TrimSpace(maxSnapDate.String) != "" {
		snapDate = strings.TrimSpace(maxSnapDate.String)
	}
	rows, err := s.DB.QueryContext(ctx, `
SELECT symbol, IFNULL(name,''), IFNULL(change_pct,0), IFNULL(up_days,1), IFNULL(industry,''), IFNULL(turnover,0)
FROM market_heat_snapshot
WHERE market='CN' AND trade_date=? AND (limit_flag=1 OR change_pct>=9.8)
ORDER BY up_days DESC, turnover DESC
LIMIT 50`, snapDate)
	if err == nil {
		defer rows.Close()
		out := []map[string]interface{}{}
		for rows.Next() {
			var sym, name, ind string
			var chg, turnover float64
			var upDays int
			if scanErr := rows.Scan(&sym, &name, &chg, &upDays, &ind, &turnover); scanErr != nil {
				continue
			}
			boards := upDays
			if boards < 1 {
				boards = 1
			}
			out = append(out, map[string]interface{}{
				"symbol":    sym,
				"name":      name,
				"changePct": math.Round(chg*100) / 100,
				"boards":    boards,
				"industry":  ind,
				"turnover":  math.Round(turnover),
			})
		}
		if rows.Err() == nil && len(out) > 0 {
			total := len(out)
			var metaCount sql.NullInt64
			if cerr := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM market_heat_snapshot WHERE market='CN' AND trade_date=? AND (limit_flag=1 OR change_pct>=9.8)`, snapDate).Scan(&metaCount); cerr == nil && metaCount.Valid && int(metaCount.Int64) > total {
				total = int(metaCount.Int64)
			}
			return out, total, "mysql:market_heat_snapshot"
		}
	}

	// Fallback: daily K-line bars with >= 9.8% gain on the latest CN trade_date.
	kRows, kErr := s.DB.QueryContext(ctx, `
SELECT cur.symbol, COALESCE(NULLIF(i.name,''), cur.symbol),
       ROUND((cur.close_price / prev.close_price - 1) * 100, 2) AS chg_pct,
       COALESCE(ind.industry, ''), COALESCE(cur.turnover, 0)
FROM (
  SELECT symbol, close_price, turnover, trade_date
  FROM market_price_history_daily
  WHERE market='CN' AND trade_date = (SELECT MAX(trade_date) FROM market_price_history_daily WHERE market='CN')
    AND close_price > 0
) cur
JOIN (
  SELECT symbol, close_price
  FROM market_price_history_daily
  WHERE market='CN' AND trade_date = (
    SELECT MAX(trade_date) FROM market_price_history_daily
    WHERE market='CN' AND trade_date < (SELECT MAX(trade_date) FROM market_price_history_daily WHERE market='CN')
  ) AND close_price > 0
) prev ON prev.symbol = cur.symbol
LEFT JOIN market_instrument i ON i.market='CN' AND i.symbol=cur.symbol
LEFT JOIN market_symbol_industry ind ON ind.market='CN' AND ind.symbol=cur.symbol
WHERE (cur.close_price / prev.close_price - 1) * 100 >= 9.8
ORDER BY chg_pct DESC, cur.turnover DESC
LIMIT 50`)
	if kErr != nil {
		return empty, 0, "none"
	}
	defer kRows.Close()
	out := []map[string]interface{}{}
	for kRows.Next() {
		var sym, name, ind string
		var chg, turnover float64
		if scanErr := kRows.Scan(&sym, &name, &chg, &ind, &turnover); scanErr != nil {
			continue
		}
		out = append(out, map[string]interface{}{
			"symbol":    sym,
			"name":      name,
			"changePct": math.Round(chg*100) / 100,
			"boards":    1,
			"industry":  ind,
			"turnover":  math.Round(turnover),
		})
	}
	if kRows.Err() != nil || len(out) == 0 {
		return empty, 0, "none"
	}
	return out, len(out), "mysql:market_price_history_daily"
}

func (s *Service) loadLHBPool(ctx context.Context, tradeDate string) ([]map[string]interface{}, string) {
	empty := []map[string]interface{}{}
	if s == nil || s.DB == nil {
		return empty, "none"
	}
	var latestDate sql.NullString
	if err := s.DB.QueryRowContext(ctx, `
SELECT DATE_FORMAT(MAX(trade_date),'%Y-%m-%d')
FROM market_smart_money_daily
WHERE market='CN' AND symbol <> 'MARKET' AND lhb_inst_net_buy IS NOT NULL AND lhb_inst_net_buy <> 0`).Scan(&latestDate); err != nil || strings.TrimSpace(latestDate.String) == "" {
		return empty, "none"
	}
	lhbDate := strings.TrimSpace(latestDate.String)
	rows, err := s.DB.QueryContext(ctx, `
SELECT symbol, lhb_inst_net_buy, IFNULL(detail_json, '')
FROM market_smart_money_daily
WHERE market='CN' AND trade_date=? AND symbol <> 'MARKET'
  AND lhb_inst_net_buy IS NOT NULL AND lhb_inst_net_buy <> 0
ORDER BY ABS(lhb_inst_net_buy) DESC
LIMIT 30`, lhbDate)
	if err != nil {
		slog.Warn("flow loadLHBPool query failed", "lhbDate", lhbDate, "err", err)
		return empty, "none"
	}
	defer rows.Close()
	type lhbRawRow struct {
		symbol string
		netAmt float64
		detail string
	}
	raws := make([]lhbRawRow, 0, 30)
	baseSet := make(map[string]struct{}, 30)
	baseSyms := make([]string, 0, 30)
	for rows.Next() {
		var rr lhbRawRow
		if scanErr := rows.Scan(&rr.symbol, &rr.netAmt, &rr.detail); scanErr != nil {
			continue
		}
		raws = append(raws, rr)
		base := baseCNSymbol(rr.symbol)
		if base != "" {
			if _, seen := baseSet[base]; !seen {
				baseSet[base] = struct{}{}
				baseSyms = append(baseSyms, base)
			}
		}
	}
	if err := rows.Err(); err != nil {
		slog.Warn("flow loadLHBPool rows error", "lhbDate", lhbDate, "err", err)
		return empty, "none"
	}
	if len(raws) == 0 {
		return empty, "none"
	}

	names := make(map[string]string, len(baseSyms))
	chgs := make(map[string]float64, len(baseSyms))
	hasChg := make(map[string]bool, len(baseSyms))
	s.enrichLHBFromHeatSnapshot(ctx, lhbDate, baseSyms, names, chgs, hasChg)
	if len(names) < len(baseSyms) || len(hasChg) < len(baseSyms) {
		var maxSnapDate sql.NullString
		if qerr := s.DB.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(trade_date),'%Y-%m-%d') FROM market_heat_snapshot WHERE market='CN'`).Scan(&maxSnapDate); qerr == nil {
			msd := strings.TrimSpace(maxSnapDate.String)
			if msd != "" && msd != lhbDate {
				s.enrichLHBFromHeatSnapshot(ctx, msd, baseSyms, names, chgs, hasChg)
			}
		}
	}
	if len(names) < len(baseSyms) {
		s.enrichLHBNamesFromInstrument(ctx, baseSyms, names)
	}
	if len(hasChg) < len(baseSyms) {
		s.enrichLHBChangesFromDaily(ctx, lhbDate, baseSyms, chgs, hasChg)
	}

	out := make([]map[string]interface{}, 0, len(raws))
	for _, rr := range raws {
		base := baseCNSymbol(rr.symbol)
		name := names[base]
		if name == "" {
			name = rr.symbol
		}
		chg := chgs[base]
		explain := extractLHBExplain(rr.detail, rr.netAmt)
		out = append(out, map[string]interface{}{
			"symbol":    rr.symbol,
			"name":      name,
			"changePct": math.Round(chg*100) / 100,
			"netAmt":    math.Round(rr.netAmt*100) / 100,
			"explain":   explain,
			"tradeDate": lhbDate,
		})
	}
	return out, "mysql:market_smart_money_daily"
}

func baseCNSymbol(sym string) string {
	s := strings.TrimSpace(sym)
	if idx := strings.IndexByte(s, '.'); idx > 0 {
		s = s[:idx]
	}
	return s
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func (s *Service) enrichLHBFromHeatSnapshot(ctx context.Context, snapDate string, baseSyms []string, names map[string]string, chgs map[string]float64, hasChg map[string]bool) {
	if len(baseSyms) == 0 || snapDate == "" {
		return
	}
	args := make([]interface{}, 0, 1+len(baseSyms))
	args = append(args, snapDate)
	for _, b := range baseSyms {
		args = append(args, b)
	}
	q := `SELECT symbol, IFNULL(name,''), change_pct FROM market_heat_snapshot WHERE market='CN' AND trade_date=? AND symbol IN (` + placeholders(len(baseSyms)) + `)`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		slog.Warn("flow enrichLHBFromHeatSnapshot failed", "snapDate", snapDate, "err", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var sym, nm string
		var chg sql.NullFloat64
		if scanErr := rows.Scan(&sym, &nm, &chg); scanErr != nil {
			continue
		}
		base := baseCNSymbol(sym)
		if nm = strings.TrimSpace(nm); nm != "" && names[base] == "" {
			names[base] = nm
		}
		if chg.Valid && !hasChg[base] {
			chgs[base] = chg.Float64
			hasChg[base] = true
		}
	}
}

func (s *Service) enrichLHBNamesFromInstrument(ctx context.Context, baseSyms []string, names map[string]string) {
	missing := make([]string, 0, len(baseSyms))
	for _, b := range baseSyms {
		if names[b] == "" {
			missing = append(missing, b)
		}
	}
	if len(missing) == 0 {
		return
	}
	args := make([]interface{}, 0, len(missing))
	for _, b := range missing {
		args = append(args, b)
	}
	q := `SELECT symbol, IFNULL(name,'') FROM market_instrument WHERE market='CN' AND symbol IN (` + placeholders(len(missing)) + `)`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		slog.Warn("flow enrichLHBNamesFromInstrument failed", "err", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var sym, nm string
		if scanErr := rows.Scan(&sym, &nm); scanErr != nil {
			continue
		}
		if nm = strings.TrimSpace(nm); nm != "" {
			names[baseCNSymbol(sym)] = nm
		}
	}
}

func (s *Service) enrichLHBChangesFromDaily(ctx context.Context, lhbDate string, baseSyms []string, chgs map[string]float64, hasChg map[string]bool) {
	missing := make([]string, 0, len(baseSyms))
	for _, b := range baseSyms {
		if !hasChg[b] {
			missing = append(missing, b)
		}
	}
	if len(missing) == 0 || lhbDate == "" {
		return
	}
	var prevDate sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(trade_date),'%Y-%m-%d') FROM market_price_history_daily WHERE market='CN' AND trade_date < ?`, lhbDate).Scan(&prevDate); err != nil || strings.TrimSpace(prevDate.String) == "" {
		return
	}
	pd := strings.TrimSpace(prevDate.String)
	args := make([]interface{}, 0, 2+len(missing))
	args = append(args, lhbDate, pd)
	for _, b := range missing {
		args = append(args, b)
	}
	q := `SELECT symbol, DATE_FORMAT(trade_date,'%Y-%m-%d'), close_price FROM market_price_history_daily WHERE market='CN' AND trade_date IN (?,?) AND close_price > 0 AND symbol IN (` + placeholders(len(missing)) + `)`
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		slog.Warn("flow enrichLHBChangesFromDaily failed", "err", err)
		return
	}
	defer rows.Close()
	curClose := map[string]float64{}
	prevClose := map[string]float64{}
	for rows.Next() {
		var sym, td string
		var px float64
		if scanErr := rows.Scan(&sym, &td, &px); scanErr != nil {
			continue
		}
		base := baseCNSymbol(sym)
		if td == lhbDate {
			curClose[base] = px
		} else if td == pd {
			prevClose[base] = px
		}
	}
	for _, b := range missing {
		c, okC := curClose[b]
		p, okP := prevClose[b]
		if okC && okP && p > 0 {
			chgs[b] = (c/p - 1) * 100
			hasChg[b] = true
		}
	}
}

func extractLHBExplain(detailJSON string, netAmt float64) string {
	if strings.TrimSpace(detailJSON) != "" {
		var m map[string]interface{}
		if json.Unmarshal([]byte(detailJSON), &m) == nil {
			for _, k := range []string{"explain", "reason", "remark", "summary"} {
				if v := strings.TrimSpace(safeFlowStr(m[k])); v != "" {
					return v
				}
			}
		}
	}
	if netAmt >= 0 {
		return "龙虎榜机构席位净买入"
	}
	return "龙虎榜机构席位净卖出"
}

func macroCountryLabel(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "US":
		return "美国"
	case "CN":
		return "中国"
	case "HK":
		return "中国香港"
	default:
		return market
	}
}

func (s *Service) loadCalendar(ctx context.Context, tradeDate string) (map[string]interface{}, string) {
	macro := []map[string]interface{}{}
	earnings := []map[string]interface{}{}
	cal := map[string]interface{}{
		"date":     tradeDate,
		"macro":    macro,
		"earnings": earnings,
	}
	if s == nil || s.DB == nil {
		return cal, "none"
	}
	var sources []string

	// 1. Macro events (upcoming 14 days from market_macro_event)
	mRows, mErr := s.DB.QueryContext(ctx, `
SELECT DATE_FORMAT(event_date,'%Y-%m-%d'), market, title, impact_level,
       IFNULL(actual_val,''), IFNULL(expected_val,'')
FROM market_macro_event
WHERE event_date >= DATE_SUB(CURDATE(), INTERVAL 1 DAY)
  AND event_date <= DATE_ADD(CURDATE(), INTERVAL 14 DAY)
ORDER BY event_date ASC, FIELD(impact_level,'high','medium','low') ASC, id ASC
LIMIT 20`)
	if mErr == nil {
		defer mRows.Close()
		for mRows.Next() {
			var evDate, mkt, title, impact, actual, consensus string
			if scanErr := mRows.Scan(&evDate, &mkt, &title, &impact, &actual, &consensus); scanErr != nil {
				continue
			}
			macro = append(macro, map[string]interface{}{
				"date":        evDate,
				"time":        evDate,
				"market":      mkt,
				"country":     macroCountryLabel(mkt),
				"title":       title,
				"impactLevel": impact,
				"actual":      actual,
				"consensus":   consensus,
			})
		}
		if mRows.Err() == nil && len(macro) > 0 {
			sources = append(sources, "mysql:market_macro_event")
		}
	}

	// 2. US earnings calendar (upcoming 14 days from research_earnings_calendar)
	eRows, eErr := s.DB.QueryContext(ctx, `
SELECT c.symbol,
       COALESCE(NULLIF(mi.name,''), c.symbol) AS name,
       DATE_FORMAT(c.expected_date,'%Y-%m-%d') AS expected_date,
       IFNULL(c.time_of_day,''),
       c.eps_estimate,
       c.eps_actual,
       IFNULL(c.status,'scheduled')
FROM research_earnings_calendar c
LEFT JOIN market_instrument mi ON mi.market='US' AND mi.symbol=c.symbol
WHERE c.expected_date >= CURDATE()
  AND c.expected_date <= DATE_ADD(CURDATE(), INTERVAL 14 DAY)
ORDER BY c.expected_date ASC, c.symbol ASC
LIMIT 20`)
	if eErr == nil {
		defer eRows.Close()
		for eRows.Next() {
			var sym, name, expDate, tod, status string
			var epsEst, epsAct sql.NullFloat64
			if scanErr := eRows.Scan(&sym, &name, &expDate, &tod, &epsEst, &epsAct, &status); scanErr != nil {
				continue
			}
			slot := expDate
			if strings.TrimSpace(tod) != "" {
				slot = expDate + " " + strings.TrimSpace(tod)
			}
			var epsForecast interface{}
			if epsEst.Valid {
				epsForecast = math.Round(epsEst.Float64*100) / 100
			}
			var epsActual interface{}
			if epsAct.Valid {
				epsActual = math.Round(epsAct.Float64*100) / 100
			}
			earnings = append(earnings, map[string]interface{}{
				"symbol":      sym,
				"name":        name,
				"date":        expDate,
				"time":        slot,
				"epsForecast": epsForecast,
				"epsActual":   epsActual,
				"status":      status,
			})
		}
		if eRows.Err() == nil && len(earnings) > 0 {
			sources = append(sources, "mysql:research_earnings_calendar")
		}
	}

	cal["macro"] = macro
	cal["earnings"] = earnings
	if len(sources) == 0 {
		return cal, "none"
	}
	return cal, strings.Join(sources, ",")
}

func flowFloat(v interface{}) (float64, bool) {
	if v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case string:
		s := strings.TrimSpace(n)
		if s == "" || s == "-" || s == "--" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func safeFlowStr(v interface{}) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
