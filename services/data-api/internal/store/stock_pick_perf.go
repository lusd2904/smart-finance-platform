package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

// 选股推荐后表现（只读）：推荐日收盘 → 最新收盘的涨跌，以及同期市场指数的超额。
// 价格来自 market_price_history_daily（uniq(symbol,trade_date) 索引范围读）。
// 全市场按总复权因子动态前复权，已原地前复权的行情跳过；异常跳变仍单列标注且不计入统计。

var pickBench = map[string][2]string{"US": {"^GSPC", "标普500"}, "HK": {"HSI", "恒生指数"}, "CN": {"000001.SH", "上证指数"}}

type perfCacheEntry struct {
	at   time.Time
	data map[string]interface{}
}

var (
	perfMu    sync.Mutex
	perfCache = map[string]perfCacheEntry{}
)

type perfBar struct {
	d        string
	c        float64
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
			it.TradeDate, it.Mkt = r.TradeDate, r.Market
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
		var mysqlErr *mysql.MySQLError
		if errors.As(err, &mysqlErr) && mysqlErr.Number == 1146 {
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
			}
		}
	}
	return out
}

func (d *DB) perfBars(ctx context.Context, symbols []string, from string) (map[string][]perfBar, error) {
	res := map[string][]perfBar{}
	for i := 0; i < len(symbols); i += 100 {
		j := i + 100
		if j > len(symbols) {
			j = len(symbols)
		}
		chunk := symbols[i:j]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := []interface{}{}
		for _, s := range chunk {
			args = append(args, s)
		}
		args = append(args, from)
		rows, err := d.sql.QueryContext(ctx, `SELECT symbol, market, trade_date, close_price, IFNULL(source,'') FROM market_price_history_daily
WHERE symbol IN (`+ph+`) AND trade_date >= ? AND close_price > 0`, args...)
		if err != nil {
			return nil, err
		}
		byMarket := map[string]map[string]bool{}
		for rows.Next() {
			var symbol, market, source string
			var bar perfBar
			if err := rows.Scan(&symbol, &market, &bar.d, &bar.c, &source); err != nil {
				rows.Close()
				return nil, err
			}
			bar.adjusted = strings.Contains(strings.ToLower(source), "|qfq")
			res[symbol] = append(res[symbol], bar)
			market = strings.ToUpper(strings.TrimSpace(market))
			if !bar.adjusted && market != "" {
				if byMarket[market] == nil {
					byMarket[market] = map[string]bool{}
				}
				byMarket[market][symbol] = true
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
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
				bars := res[symbol]
				sort.Slice(bars, func(i, j int) bool { return bars[i].d < bars[j].d })
				res[symbol] = perfApplyFactors(bars, factors[symbol])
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
	n, win, exN, exWin int
	ret, ex            float64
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

func (s perfSum) out() map[string]interface{} {
	m := map[string]interface{}{"count": s.n, "avgReturn": nil, "winRate": nil, "avgExcess": nil, "excessWinRate": nil}
	if s.n > 0 {
		m["avgReturn"] = r2(s.ret / float64(s.n))
		m["winRate"] = r2(float64(s.win) * 100 / float64(s.n))
	}
	if s.exN > 0 {
		m["avgExcess"] = r2(s.ex / float64(s.exN))
		m["excessWinRate"] = r2(float64(s.exWin) * 100 / float64(s.exN))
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
	key := fmt.Sprintf("%s|%s|%d|%d", market, td, pickID, historyN)
	perfMu.Lock()
	if e, ok := perfCache[key]; ok && time.Since(e.at) < 60*time.Second {
		perfMu.Unlock()
		return e.data, nil
	}
	perfMu.Unlock()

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
		if bars, err = d.perfBars(ctx, syms, from); err != nil {
			return nil, err
		}
	}

	compute := func(it perfItem) perfCalc { return perfCompute(it, bars) }

	curSet := map[string]bool{}
	for _, r := range cur {
		curSet[runKey(r.PickID, r.Market)] = true
	}
	list := []map[string]interface{}{}
	var sum perfSum
	byRun := map[string]*perfSum{}
	flagged := 0
	for _, it := range items {
		c := compute(it)
		if c.ok {
			k := runKey(it.PickID, it.Mkt)
			if byRun[k] == nil {
				byRun[k] = &perfSum{}
			}
			byRun[k].add(*c.ret, c.ex)
		}
		if curSet[runKey(it.PickID, it.Mkt)] {
			list = append(list, c.row)
			if c.ok {
				sum.add(*c.ret, c.ex)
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
		bm := bars[pickBench[r.Market][0]]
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
	perfMu.Lock()
	if len(perfCache) > 200 {
		perfCache = map[string]perfCacheEntry{}
	}
	perfCache[key] = perfCacheEntry{time.Now(), data}
	perfMu.Unlock()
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
	row map[string]interface{}
	ret *float64
	ex  *float64
	ok  bool
}

func perfCompute(it perfItem, bars map[string][]perfBar) perfCalc {
	row := map[string]interface{}{
		"pickId": it.PickID, "tradeDate": it.TradeDate, "market": it.Mkt, "symbol": it.Symbol, "name": it.Name,
		"rankNo": it.Rank, "pickScore": nullFloat(it.Score), "pickPrice": nullFloat(it.PickPrice),
		"recommendation": nullStr(it.Rec), "stance": nullStr(it.Stance),
		"baseDate": nil, "baseClose": nil, "lastDate": nil, "lastClose": nil, "days": 0,
		"returnPct": nil, "benchReturnPct": nil, "excessPct": nil, "flag": "",
	}
	b := bars[it.Symbol]
	base, bi, ok := barAtOrBefore(b, it.TradeDate)
	if !ok || len(b) == 0 {
		row["flag"] = "无行情"
		return perfCalc{row: row}
	}
	last := b[len(b)-1]
	row["baseDate"], row["baseClose"], row["lastDate"], row["lastClose"] = base.d, r2v(base.c), last.d, r2v(last.c)
	row["days"] = len(b) - 1 - bi
	if it.Mkt != "US" {
		for k := bi + 1; k < len(b); k++ {
			ratio := b[k].c / b[k-1].c
			hi, lo := 1.7, 0.6
			if it.Mkt == "CN" { // A股涨跌停 ±20% 内，超出即视为除权
				hi, lo = 1.22, 0.78
			}
			if ratio > hi || ratio < lo {
				row["flag"] = "疑似除权"
				return perfCalc{row: row}
			}
		}
	}
	ret := (last.c/base.c - 1) * 100
	row["returnPct"] = r2(ret)
	c := perfCalc{row: row, ret: &ret, ok: true}
	if bm := bars[pickBench[it.Mkt][0]]; len(bm) > 0 {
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
	return c
}
