package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/sf"
)

// 选股推荐后表现（只读）：推荐日收盘 → 最新收盘的涨跌，以及同期市场指数的超额。
// 价格来自 market_price_history_daily（uniq(symbol,trade_date) 索引范围读）。
// 全市场按总复权因子动态前复权，已原地前复权的行情跳过；异常跳变仍单列标注且不计入统计。

var pickBench = map[string][2]string{"US": {"^GSPC", "标普500"}, "HK": {"HSI", "恒生指数"}, "CN": {"000001.SH", "上证指数"}}

type perfCacheEntry struct {
	at   time.Time
	data json.RawMessage
}

const (
	perfCacheTTL        = 60 * time.Second
	perfCacheMax        = 2000
	perfCacheEvictBatch = 400
)

var (
	perfMu    sync.Mutex
	perfCache = map[string]perfCacheEntry{}
	perfSF    sf.Group[[]byte]
)

func getCachedPerfBytes(key string) ([]byte, bool) {
	now := time.Now()
	perfMu.Lock()
	defer perfMu.Unlock()
	if e, ok := perfCache[key]; ok {
		if now.Sub(e.at) < perfCacheTTL {
			return e.data, true
		}
		delete(perfCache, key)
	}
	return nil, false
}

func evictPerfCacheLocked(now time.Time) {
	for cachedKey, entry := range perfCache {
		if now.Sub(entry.at) >= perfCacheTTL {
			delete(perfCache, cachedKey)
		}
	}
	if len(perfCache) < perfCacheMax {
		return
	}
	type agedKey struct {
		key string
		at  time.Time
	}
	items := make([]agedKey, 0, len(perfCache))
	for k, entry := range perfCache {
		items = append(items, agedKey{key: k, at: entry.at})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
	toEvict := len(perfCache) - (perfCacheMax - perfCacheEvictBatch)
	if toEvict < 1 {
		toEvict = 1
	}
	if toEvict > len(items) {
		toEvict = len(items)
	}
	for i := 0; i < toEvict; i++ {
		delete(perfCache, items[i].key)
	}
}

func cachePerfBytes(key string, raw []byte) {
	if len(raw) == 0 {
		return
	}
	now := time.Now()
	perfMu.Lock()
	defer perfMu.Unlock()
	evictPerfCacheLocked(now)
	perfCache[key] = perfCacheEntry{at: now, data: raw}
}

func decodePerfBytes(raw []byte) (map[string]interface{}, error) {
	var data map[string]interface{}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func perfCachedOrCompute(ctx context.Context, key string, fn func(context.Context) (map[string]interface{}, error)) (map[string]interface{}, error) {
	if raw, ok := getCachedPerfBytes(key); ok {
		if data, err := decodePerfBytes(raw); err == nil {
			return data, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err, _ := perfSF.Do(key, func() ([]byte, error) {
		if raw, ok := getCachedPerfBytes(key); ok {
			return raw, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		data, ferr := fn(fetchCtx)
		if ferr != nil {
			return nil, ferr
		}
		encoded, merr := json.Marshal(data)
		if merr != nil {
			return nil, merr
		}
		cachePerfBytes(key, encoded)
		return encoded, nil
	})
	if err != nil {
		return nil, err
	}
	return decodePerfBytes(raw)
}

type perfBar struct {
	d        string
	o, h, l  float64
	c, v     float64
	hasOHLC  bool
	adjusted bool
}

// 最新一版：每个 (trade_date, market) 取 run_time 最新的那一版。
func (d *DB) perfRuns(ctx context.Context, markets []string, tradeDate string, pickID int64, limit int) ([]pickRun, error) {
	out := []pickRun{}
	for _, m := range markets {
		q := `SELECT ` + pickRunCols + ` FROM market_stock_pick WHERE market IN (?, 'ALL') AND status IN ('ok','partial')`
		args := []interface{}{m}
		if pickID > 0 {
			q += ` AND pick_id = ?`
			args = append(args, pickID)
		} else if tradeDate != "" {
			q += ` AND trade_date <= ?`
			args = append(args, tradeDate)
		}
		q += ` ORDER BY trade_date DESC, (market='ALL') ASC, IFNULL(run_time, update_time) DESC LIMIT 200`
		rows, err := d.sql.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		n := 0
		for rows.Next() {
			r, err := scanPickRun(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			if seen[r.TradeDate] {
				continue
			}
			seen[r.TradeDate] = true
			if r.Market == "ALL" {
				r.Session = "legacy"
			}
			r.Market = m
			out = append(out, r)
			n++
			if n >= limit {
				break
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

type perfItem struct {
	PickID            int64
	TradeDate         string
	Symbol, Name, Mkt string
	Session           string
	Rank              int
	PickPrice, Score  sql.NullFloat64
	Rec, Stance       sql.NullString
}

// 旧版整单可能映射多个市场，仅对版本编号去重，保留各个 run 的市场。
func perfPickIDs(runs []pickRun) []int64 {
	ids := make([]int64, 0, len(runs))
	seen := map[int64]bool{}
	for _, r := range runs {
		if !seen[r.PickID] {
			seen[r.PickID] = true
			ids = append(ids, r.PickID)
		}
	}
	return ids
}

func perfItemsForRuns(runs []pickRun, items []perfItem) []perfItem {
	grouped := make(map[string][]perfItem)
	for _, it := range items {
		k := runKey(it.PickID, it.Mkt)
		grouped[k] = append(grouped[k], it)
	}
	out := []perfItem{}
	for _, r := range runs {
		for _, it := range grouped[runKey(r.PickID, r.Market)] {
			it.TradeDate, it.Mkt, it.Session = r.TradeDate, r.Market, r.Session
			out = append(out, it)
		}
	}
	return out
}

func (d *DB) perfItems(ctx context.Context, runs []pickRun) ([]perfItem, error) {
	ids := perfPickIDs(runs)
	items := []perfItem{}
	for i := 0; i < len(ids); i += 100 {
		end := i + 100
		if end > len(ids) {
			end = len(ids)
		}
		args := make([]interface{}, 0, end-i)
		for _, id := range ids[i:end] {
			args = append(args, id)
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
		rows, err := d.sql.QueryContext(ctx, `SELECT pick_id, market, symbol, IFNULL(name,''), rank_no, price, pick_score, recommendation, stance
FROM market_stock_pick_item WHERE pick_id IN (`+ph+`) ORDER BY pick_id, market, rank_no`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var it perfItem
			if err := rows.Scan(&it.PickID, &it.Mkt, &it.Symbol, &it.Name, &it.Rank, &it.PickPrice, &it.Score, &it.Rec, &it.Stance); err != nil {
				rows.Close()
				return nil, err
			}
			items = append(items, it)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return perfItemsForRuns(runs, items), nil
}

// 因子按市场及标的批量读取，同时补入窗口前最近的锚点；仅缺表允许静默降级。
func (d *DB) perfFactors(ctx context.Context, market string, symbols []string, from string) (map[string]map[string]float64, error) {
	out := map[string]map[string]float64{}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(symbols)), ",")
	args := []interface{}{market}
	for _, s := range symbols {
		args = append(args, s)
	}
	args = append(args, from)
	args = append(args, args...)
	rows, err := d.sql.QueryContext(ctx, `SELECT symbol, trade_date, total_adj_factor FROM market_adj_factor
WHERE market=? AND symbol IN (`+ph+`) AND trade_date>=?
UNION ALL
SELECT symbol, trade_date, total_adj_factor FROM (
 SELECT symbol, trade_date, total_adj_factor,
 ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY trade_date DESC) AS rn
 FROM market_adj_factor WHERE market=? AND symbol IN (`+ph+`) AND trade_date<?
) anchors WHERE rn=1`, args...)
	if err != nil {
		if IsMySQLMissingTable(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var symbol, date string
		var factor sql.NullFloat64
		if err := rows.Scan(&symbol, &date, &factor); err != nil {
			return nil, err
		}
		if factor.Valid && validPerfFactor(factor.Float64) {
			if out[symbol] == nil {
				out[symbol] = map[string]float64{}
			}
			out[symbol][date] = factor.Float64
		}
	}
	return out, rows.Err()
}

func validPerfFactor(v float64) bool { return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }

// 与日线读取保持一致：稀疏因子向前填充，首因子之前保持原价，已复权行情逐根跳过。
func perfApplyFactors(bars []perfBar, factors map[string]float64) []perfBar {
	dates := make([]string, 0, len(factors))
	for date, f := range factors {
		if validPerfFactor(f) {
			dates = append(dates, date)
		}
	}
	if len(bars) == 0 || len(dates) == 0 {
		return bars
	}
	sort.Strings(dates)
	lookup := func(date string) (float64, bool) {
		i := sort.Search(len(dates), func(i int) bool { return dates[i] > date }) - 1
		if i < 0 {
			return 0, false
		}
		return factors[dates[i]], true
	}
	latest, ok := lookup(bars[len(bars)-1].d)
	if !ok {
		return bars
	}
	out := append([]perfBar(nil), bars...)
	for i, bar := range bars {
		if bar.adjusted {
			continue
		}
		if f, ok := lookup(bar.d); ok {
			ratio := f / latest
			price := bar.c * ratio
			if validPerfFactor(ratio) && validPerfFactor(price) {
				out[i].c = price
				if bar.hasOHLC {
					for _, p := range []*float64{&out[i].o, &out[i].h, &out[i].l} {
						if scaled := *p * ratio; validPerfFactor(scaled) {
							*p = scaled
						}
					}
				}
			}
		}
	}
	return out
}

func perfMarketSymbolKey(market, symbol string) string {
	return strings.ToUpper(strings.TrimSpace(market)) + "|" + strings.ToUpper(strings.TrimSpace(symbol))
}

// Composite keys prevent symbols shared by markets from overwriting each other.
// Symbol-only keys remain supported for callers and tests constructing legacy maps.
func perfBarsForMarket(bars map[string][]perfBar, market, symbol string) []perfBar {
	if b, ok := bars[perfMarketSymbolKey(market, symbol)]; ok {
		return b
	}
	if b, ok := bars[perfMarketSymbolKey("", symbol)]; ok {
		return b
	}
	if b, ok := bars[symbol]; ok {
		return b
	}
	return nil
}

type perfBarRow struct {
	market string
	symbol string
	bar    perfBar
}

func scanPerfBarRows(rows *sql.Rows, withOHLC bool) ([]perfBarRow, error, error) {
	out := []perfBarRow{}
	for rows.Next() {
		var r perfBarRow
		var source string
		if withOHLC {
			var open, high, low, volume sql.NullFloat64
			if err := rows.Scan(&r.symbol, &r.market, &r.bar.d, &open, &high, &low, &r.bar.c, &volume, &source); err != nil {
				return nil, err, nil
			}
			r.bar.o, r.bar.h, r.bar.l, r.bar.v = open.Float64, high.Float64, low.Float64, volume.Float64
			r.bar.hasOHLC = open.Valid
		} else if err := rows.Scan(&r.symbol, &r.market, &r.bar.d, &r.bar.c, &source); err != nil {
			return nil, err, nil
		}
		r.bar.adjusted = perfSourceAdjusted(source)
		out = append(out, r)
	}
	return out, nil, rows.Err()
}

func perfSourceAdjusted(source string) bool {
	return strings.Contains(source, "|")
}

func perfBSESymbol(symbol string) bool {
	symbol = strings.TrimSpace(symbol)
	return strings.HasPrefix(symbol, "4") || strings.HasPrefix(symbol, "8") || strings.HasPrefix(symbol, "92")
}

func addPerfMarketHint(hints map[string][]string, symbol, market string) {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if sym == "" || mkt == "" {
		return
	}
	for _, existing := range hints[sym] {
		if existing == mkt {
			return
		}
	}
	hints[sym] = append(hints[sym], mkt)
}

func (d *DB) perfBars(ctx context.Context, symbols []string, from string, marketHints ...map[string][]string) (map[string][]perfBar, error) {
	res := map[string][]perfBar{}
	hints := map[string][]string{}
	if len(marketHints) > 0 && marketHints[0] != nil {
		for sym, mkts := range marketHints[0] {
			for _, m := range mkts {
				addPerfMarketHint(hints, sym, m)
			}
		}
	}

	// Group symbols by market so each batch hits the (market, symbol, trade_date) index directly
	// without generating giant OR chains. Unhinted symbols keep legacy IN-clause fallback.
	byMarketSyms := map[string]map[string]struct{}{}
	unhintedSet := map[string]struct{}{}
	for _, rawSym := range symbols {
		s := strings.TrimSpace(rawSym)
		if s == "" {
			continue
		}
		upperSym := strings.ToUpper(s)
		if mkts := hints[upperSym]; len(mkts) > 0 {
			for _, m := range mkts {
				if byMarketSyms[m] == nil {
					byMarketSyms[m] = map[string]struct{}{}
				}
				byMarketSyms[m][s] = struct{}{}
			}
		} else {
			unhintedSet[s] = struct{}{}
		}
	}

	type barBatch struct {
		market  string
		symbols []string
	}
	batches := make([]barBatch, 0, len(byMarketSyms)+1)
	markets := make([]string, 0, len(byMarketSyms))
	for m := range byMarketSyms {
		markets = append(markets, m)
	}
	sort.Strings(markets)
	for _, m := range markets {
		syms := make([]string, 0, len(byMarketSyms[m]))
		for s := range byMarketSyms[m] {
			syms = append(syms, s)
		}
		sort.Strings(syms)
		batches = append(batches, barBatch{market: m, symbols: syms})
	}
	if len(unhintedSet) > 0 {
		syms := make([]string, 0, len(unhintedSet))
		for s := range unhintedSet {
			syms = append(syms, s)
		}
		sort.Strings(syms)
		batches = append(batches, barBatch{market: "", symbols: syms})
	}

	for _, b := range batches {
		for i := 0; i < len(b.symbols); i += 100 {
			j := i + 100
			if j > len(b.symbols) {
				j = len(b.symbols)
			}
			chunk := b.symbols[i:j]
			ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
			args := make([]interface{}, 0, len(chunk)+2)
			var where string
			if b.market != "" {
				where = `market = ? AND symbol IN (` + ph + `)`
				args = append(args, b.market)
			} else {
				where = `symbol IN (` + ph + `)`
			}
			for _, s := range chunk {
				args = append(args, s)
			}
			args = append(args, from)
			query := `FROM market_price_history_daily WHERE ` + where + ` AND trade_date >= ? AND close_price > 0`
			rows, err := d.sql.QueryContext(ctx, `SELECT symbol, market, trade_date, open_price, high_price, low_price, close_price, volume, IFNULL(source,'') `+query, args...)
			useLegacy := false
			var records []perfBarRow
			if err != nil {
				if IsMySQLUnknownColumn(err) {
					useLegacy = true
				} else {
					return nil, err
				}
			} else {
				var scanErr, iterErr error
				records, scanErr, iterErr = scanPerfBarRows(rows, true)
				rows.Close()
				if iterErr != nil {
					return nil, iterErr
				}
				useLegacy = scanErr != nil
			}
			if useLegacy {
				rows, err = d.sql.QueryContext(ctx, `SELECT symbol, market, trade_date, close_price, IFNULL(source,'') `+query, args...)
				if err != nil {
					return nil, err
				}
				var scanErr, iterErr error
				records, scanErr, iterErr = scanPerfBarRows(rows, false)
				rows.Close()
				if scanErr != nil {
					return nil, scanErr
				}
				if iterErr != nil {
					return nil, iterErr
				}
			}
			byMarket := map[string]map[string]bool{}
			for _, r := range records {
				market, symbol, bar := strings.ToUpper(strings.TrimSpace(r.market)), r.symbol, r.bar
				if market == "" {
					if b.market != "" {
						market = b.market
					} else if candidates := hints[strings.ToUpper(strings.TrimSpace(symbol))]; len(candidates) == 1 {
						market = strings.ToUpper(strings.TrimSpace(candidates[0]))
					}
				}
				res[perfMarketSymbolKey(market, symbol)] = append(res[perfMarketSymbolKey(market, symbol)], bar)
				if !bar.adjusted && market != "" {
					if byMarket[market] == nil {
						byMarket[market] = map[string]bool{}
					}
					byMarket[market][symbol] = true
				}
			}
			for market, syms := range byMarket {
				batch := make([]string, 0, len(syms))
				for symbol := range syms {
					batch = append(batch, symbol)
				}
				sort.Strings(batch)
				factors, err := d.perfFactors(ctx, market, batch, from)
				if err != nil {
					return nil, err
				}
				for _, symbol := range batch {
					k := perfMarketSymbolKey(market, symbol)
					bars := res[k]
					sort.Slice(bars, func(i, j int) bool { return bars[i].d < bars[j].d })
					res[k] = perfApplyFactors(bars, factors[symbol])
				}
			}
		}
	}
	for _, bars := range res {
		sort.Slice(bars, func(i, j int) bool { return bars[i].d < bars[j].d })
	}
	return res, nil
}

// 起点：<= 推荐日的最近收盘；终点：最新收盘（或 <= end 的最近收盘）。
func barAtOrBefore(b []perfBar, d string) (perfBar, int, bool) {
	idx := sort.Search(len(b), func(i int) bool { return b[i].d > d }) - 1
	if idx < 0 {
		return perfBar{}, -1, false
	}
	return b[idx], idx, true
}

func r2(v float64) float64 { return math.Round(v*100) / 100 }

type perfSum struct {
	n, win, exN, exWin   int
	netN, netWin, netExN int
	ret, ex              float64
	netRet, netEx        float64
}

func (s *perfSum) add(ret float64, ex *float64) {
	s.n++
	s.ret += ret
	if ret > 0 {
		s.win++
	}
	if ex != nil {
		s.exN++
		s.ex += *ex
		if *ex > 0 {
			s.exWin++
		}
	}
}

func (s *perfSum) addNet(ret, ex *float64) {
	if ret == nil {
		return
	}
	s.netN++
	s.netRet += *ret
	if *ret > 0 {
		s.netWin++
	}
	if ex != nil {
		s.netExN++
		s.netEx += *ex
	}
}

func (s perfSum) out() map[string]interface{} {
	m := map[string]interface{}{"count": s.n, "avgReturn": nil, "winRate": nil, "avgExcess": nil, "excessWinRate": nil, "avgNetReturn": nil, "netWinRate": nil, "avgNetExcess": nil}
	if s.n > 0 {
		m["avgReturn"] = r2(s.ret / float64(s.n))
		m["winRate"] = r2(float64(s.win) * 100 / float64(s.n))
	}
	if s.exN > 0 {
		m["avgExcess"] = r2(s.ex / float64(s.exN))
		m["excessWinRate"] = r2(float64(s.exWin) * 100 / float64(s.exN))
	}
	if s.netN > 0 {
		m["avgNetReturn"] = r2(s.netRet / float64(s.netN))
		m["netWinRate"] = r2(float64(s.netWin) * 100 / float64(s.netN))
	}
	if s.netExN > 0 {
		m["avgNetExcess"] = r2(s.netEx / float64(s.netExN))
	}
	return m
}

// StockPickPerformance: market 空=三市场各取所选日期(<=)最新一版合并；history 为最近 N 个选股日的平均表现。
func (d *DB) StockPickPerformance(ctx context.Context, market, tradeDate string, pickID int64, historyN int) (map[string]interface{}, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	td := strings.TrimSpace(tradeDate)
	if len(td) > 10 {
		td = td[:10]
	}
	if historyN < 0 {
		historyN = 0
	}
	if historyN > 30 {
		historyN = 30
	}
	markets := pickMarkets
	if market != "" {
		if _, ok := pickBench[market]; !ok {
			return nil, fmt.Errorf("unsupported market")
		}
		markets = []string{market}
	}
	if pickID > 0 && market == "" {
		pickID = 0
	}
	key := fmt.Sprintf("%s|%s|%d|%d", market, td, pickID, historyN)
	return perfCachedOrCompute(ctx, key, func(ctx context.Context) (map[string]interface{}, error) {
		return d.computeStockPickPerformance(ctx, market, markets, td, pickID, historyN)
	})
}

func (d *DB) computeStockPickPerformance(ctx context.Context, market string, markets []string, td string, pickID int64, historyN int) (map[string]interface{}, error) {
	// 当前所选：每个市场 1 版
	cur, err := d.perfRuns(ctx, markets, td, pickID, 1)
	if err != nil {
		return nil, err
	}
	// 历史：每个市场最近 N 个选股日
	hist := []pickRun{}
	if historyN > 0 {
		if hist, err = d.perfRuns(ctx, markets, "", 0, historyN); err != nil {
			return nil, err
		}
	}
	allRuns := append([]pickRun{}, cur...)
	have := map[string]bool{}
	for _, r := range cur {
		have[runKey(r.PickID, r.Market)] = true
	}
	for _, r := range hist {
		if k := runKey(r.PickID, r.Market); !have[k] {
			allRuns = append(allRuns, r)
			have[k] = true
		}
	}
	items, err := d.perfItems(ctx, allRuns)
	if err != nil {
		return nil, err
	}
	minDate := "9999-12-31"
	symSet := map[string]bool{}
	for _, m := range markets {
		symSet[pickBench[m][0]] = true
	}
	for _, it := range items {
		symSet[it.Symbol] = true
		if it.TradeDate < minDate {
			minDate = it.TradeDate
		}
	}
	from := minDate
	if t, err := time.Parse("2006-01-02", minDate); err == nil {
		from = t.AddDate(0, 0, -10).Format("2006-01-02")
	}
	syms := make([]string, 0, len(symSet))
	for s := range symSet {
		syms = append(syms, s)
	}
	bars := map[string][]perfBar{}
	if len(items) > 0 {
		hints := map[string][]string{}
		for _, m := range markets {
			addPerfMarketHint(hints, pickBench[m][0], m)
		}
		for _, it := range items {
			addPerfMarketHint(hints, it.Symbol, it.Mkt)
		}
		if bars, err = d.perfBars(ctx, syms, from, hints); err != nil {
			return nil, err
		}
	}

	compute := func(it perfItem) perfCalc { return perfCompute(it, bars) }

	curSet := map[string]bool{}
	sessionByRun := map[string]string{}
	for _, r := range allRuns {
		sessionByRun[runKey(r.PickID, r.Market)] = r.Session
	}
	for _, r := range cur {
		curSet[runKey(r.PickID, r.Market)] = true
	}
	list := []map[string]interface{}{}
	var sum perfSum
	byRun := map[string]*perfSum{}
	flagged := 0
	for _, it := range items {
		it.Session = sessionByRun[runKey(it.PickID, it.Mkt)]
		c := compute(it)
		if c.ok {
			k := runKey(it.PickID, it.Mkt)
			if byRun[k] == nil {
				byRun[k] = &perfSum{}
			}
			byRun[k].add(*c.ret, c.ex)
			byRun[k].addNet(c.netRet, c.netEx)
		}
		if curSet[runKey(it.PickID, it.Mkt)] {
			list = append(list, c.row)
			if c.ok {
				sum.add(*c.ret, c.ex)
				sum.addNet(c.netRet, c.netEx)
			} else {
				flagged++
			}
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i]["market"].(string), list[j]["market"].(string)
		if a != b {
			return a < b
		}
		return list[i]["rankNo"].(int) < list[j]["rankNo"].(int)
	})
	runsOut := []map[string]interface{}{}
	benchOut := []map[string]interface{}{}
	selDate := ""
	for _, r := range cur {
		rm := pickRunMap(r)
		delete(rm, "message")
		delete(rm, "context")
		runsOut = append(runsOut, rm)
		if r.TradeDate > selDate {
			selDate = r.TradeDate
		}
		bm := perfBarsForMarket(bars, r.Market, pickBench[r.Market][0])
		bo := map[string]interface{}{"market": r.Market, "symbol": pickBench[r.Market][0], "name": pickBench[r.Market][1]}
		if len(bm) > 0 {
			if b0, _, ok := barAtOrBefore(bm, r.TradeDate); ok {
				l := bm[len(bm)-1]
				bo["baseDate"], bo["baseClose"], bo["lastDate"], bo["lastClose"] = b0.d, r2v(b0.c), l.d, r2v(l.c)
				bo["returnPct"] = r2((l.c/b0.c - 1) * 100)
			}
		}
		benchOut = append(benchOut, bo)
	}
	// 历史：按选股日聚合（全部市场时同一天多市场合并）
	type hrow struct {
		date    string
		markets []string
		s       perfSum
	}
	hm := map[string]*hrow{}
	for _, r := range hist {
		h := hm[r.TradeDate]
		if h == nil {
			h = &hrow{date: r.TradeDate}
			hm[r.TradeDate] = h
		}
		h.markets = append(h.markets, r.Market)
		if s := byRun[runKey(r.PickID, r.Market)]; s != nil {
			h.s.n += s.n
			h.s.win += s.win
			h.s.ret += s.ret
			h.s.exN += s.exN
			h.s.exWin += s.exWin
			h.s.ex += s.ex
			h.s.netN += s.netN
			h.s.netWin += s.netWin
			h.s.netExN += s.netExN
			h.s.netRet += s.netRet
			h.s.netEx += s.netEx
		}
	}
	hl := []map[string]interface{}{}
	for _, h := range hm {
		o := h.s.out()
		sort.Strings(h.markets)
		o["tradeDate"], o["markets"] = h.date, h.markets
		hl = append(hl, o)
	}
	sort.Slice(hl, func(i, j int) bool { return hl[i]["tradeDate"].(string) > hl[j]["tradeDate"].(string) })
	if historyN > 0 && len(hl) > historyN {
		hl = hl[:historyN]
	}
	// 可选日期（有选股单的交易日）
	dq := `SELECT DISTINCT trade_date FROM market_stock_pick WHERE status IN ('ok','partial')`
	dargs := []interface{}{}
	if market != "" {
		dq += ` AND market IN (?, 'ALL')`
		dargs = append(dargs, market)
	}
	dq += ` ORDER BY trade_date DESC LIMIT 120`
	dates := []string{}
	if rows, err := d.sql.QueryContext(ctx, dq, dargs...); err == nil {
		for rows.Next() {
			var s string
			if rows.Scan(&s) == nil {
				dates = append(dates, s)
			}
		}
		rows.Close()
	}
	so := sum.out()
	so["excluded"] = flagged
	data := map[string]interface{}{
		"market": market, "tradeDate": selDate, "requestedDate": td, "dates": dates,
		"runs": runsOut, "benchmarks": benchOut, "items": list, "summary": so, "history": hl,
		"note": "收益=推荐日收盘→最新收盘；超额=同期减去该市场指数（美股标普500/港股恒指/A股上证）。全市场按有效因子动态前复权，已前复权行情不重复处理；缺少因子时使用原价，疑似除权的标的单独标注、不计入统计。",
	}
	return data, nil
}

func r2v(v float64) float64 {
	if v >= 100 {
		return math.Round(v*100) / 100
	}
	return math.Round(v*1000) / 1000
}

func runKey(id int64, m string) string { return fmt.Sprintf("%d|%s", id, m) }

type perfCalc struct {
	row    map[string]interface{}
	ret    *float64
	ex     *float64
	netRet *float64
	netEx  *float64
	ok     bool
}

var perfTradeCost = map[string]float64{"US": 0.14, "CN": 0.15, "HK": 0.24}

func perfCompute(it perfItem, bars map[string][]perfBar) perfCalc {
	row := map[string]interface{}{
		"pickId": it.PickID, "tradeDate": it.TradeDate, "market": it.Mkt, "symbol": it.Symbol, "name": it.Name,
		"rankNo": it.Rank, "pickScore": nullFloat(it.Score), "pickPrice": nullFloat(it.PickPrice),
		"recommendation": nullStr(it.Rec), "stance": nullStr(it.Stance),
		"baseDate": nil, "baseClose": nil, "lastDate": nil, "lastClose": nil, "days": 0,
		"returnPct": nil, "benchReturnPct": nil, "excessPct": nil, "flag": "",
		"netReturnPct": nil, "netExcessPct": nil,
		"execEntryDate": nil, "execEntryPrice": nil,
	}
	b := perfBarsForMarket(bars, it.Mkt, it.Symbol)
	base, bi, ok := barAtOrBefore(b, it.TradeDate)
	if !ok || len(b) == 0 {
		row["flag"] = "无行情"
		return perfCalc{row: row}
	}
	last := b[len(b)-1]
	row["baseDate"], row["baseClose"], row["lastDate"], row["lastClose"] = base.d, r2v(base.c), last.d, r2v(last.c)
	row["days"] = len(b) - 1 - bi
	if it.Mkt != "US" {
		listingIdx := 0
		for k := bi + 1; k < len(b); k++ {
			ratio := b[k].c / b[k-1].c
			hi, lo := 1.7, 0.6
			if it.Mkt == "CN" { // A股涨跌停 ±20% 内，超出即视为除权
				hi, lo = 1.22, 0.78
			}
			if it.Mkt == "CN" && perfBSESymbol(it.Symbol) {
				hi, lo = 1.32, 0.68
			}
			newListingExempt := it.Mkt == "CN" && perfBSESymbol(it.Symbol) && k-listingIdx < 5
			if !newListingExempt && (ratio > hi || ratio < lo) {
				row["flag"] = "疑似除权"
				return perfCalc{row: row}
			}
		}
	}
	ret := (last.c/base.c - 1) * 100
	row["returnPct"] = r2(ret)
	c := perfCalc{row: row, ret: &ret, ok: true}
	if bm := perfBarsForMarket(bars, it.Mkt, pickBench[it.Mkt][0]); len(bm) > 0 {
		b0, _, ok0 := barAtOrBefore(bm, base.d)
		b1, _, ok1 := barAtOrBefore(bm, last.d)
		// 指数行情若比个股旧，超额按共同截止日计算（个股也取到该日）
		sEnd, _, okE := barAtOrBefore(b, b1.d)
		if ok0 && ok1 && okE && b0.c > 0 && sEnd.d >= base.d {
			br := (b1.c/b0.c - 1) * 100
			ex := (sEnd.c/base.c-1)*100 - br
			if b1.d < last.d {
				row["excessAsOf"] = b1.d
			}
			row["benchReturnPct"], row["excessPct"] = r2(br), r2(ex)
			c.ex = &ex
		}
	}
	if strings.ToLower(strings.TrimSpace(it.Session)) != "intraday" {
		entry := perfBar{}
		entryDate := ""
		for k := bi + 1; k < len(b); k++ {
			bar, prev := b[k], b[k-1]
			if bar.d <= it.TradeDate || !bar.hasOHLC || !validPerfFactor(bar.o) || bar.v <= 0 {
				continue
			}
			limitUp := it.Mkt == "CN" && prev.c > 0 && bar.h > 0 && bar.l > 0 && math.Abs(bar.h-bar.l) <= 1e-6*bar.o && (bar.o/prev.c-1) >= 0.095
			if limitUp {
				continue
			}
			entry, entryDate = bar, bar.d
			break
		}
		if entryDate != "" && entry.o > 0 {
			net := (last.c/entry.o-1)*100 - perfTradeCost[it.Mkt]
			row["execEntryDate"], row["execEntryPrice"] = entryDate, r2v(entry.o)
			row["netReturnPct"] = r2(net)
			c.netRet = &net
			if bm := perfBarsForMarket(bars, it.Mkt, pickBench[it.Mkt][0]); len(bm) > 0 {
				if b0, _, ok0 := barAtOrBefore(bm, entryDate); ok0 {
					if be, _, okE := barAtOrBefore(bm, last.d); okE && b0.c > 0 {
						if stockEnd, _, ok := barAtOrBefore(b, be.d); ok && stockEnd.d >= entryDate {
							ne := (stockEnd.c/entry.o-1)*100 - perfTradeCost[it.Mkt] - (be.c/b0.c-1)*100
							row["netExcessPct"] = r2(ne)
							c.netEx = &ne
							if be.d < last.d {
								row["netExcessAsOf"] = be.d
							}
						}
					}
				}
			}
		}
	}
	return c
}
