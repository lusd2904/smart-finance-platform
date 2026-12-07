package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// StockPickRanking 只读：区间内全部推荐（每个交易日每市场最新一版）按推荐日收盘→最新收盘收益排名。
// days: 7/30/90，0=全部（自然日）；firstOnly: 同一标的只保留最早一次推荐。
func (d *DB) StockPickRanking(ctx context.Context, market string, days int, firstOnly bool) (map[string]interface{}, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	if days < 0 || days > 3650 {
		days = 0
	}
	key := fmt.Sprintf("rank|%s|%d|%v", market, days, firstOnly)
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
	runs, err := d.perfRuns(ctx, markets, "", 0, 200)
	if err != nil {
		return nil, err
	}
	cutoff := ""
	if days > 0 {
		cutoff = time.Now().In(time.FixedZone("CST", 8*3600)).AddDate(0, 0, -days).Format("2006-01-02")
		kept := runs[:0]
		for _, r := range runs {
			if r.TradeDate >= cutoff {
				kept = append(kept, r)
			}
		}
		runs = kept
	}
	items, err := d.perfItems(ctx, runs)
	if err != nil {
		return nil, err
	}
	if firstOnly {
		sort.SliceStable(items, func(i, j int) bool { return items[i].TradeDate < items[j].TradeDate })
		seen := map[string]bool{}
		kept := items[:0]
		for _, it := range items {
			k := it.Mkt + "|" + it.Symbol
			if !seen[k] {
				seen[k] = true
				kept = append(kept, it)
			}
		}
		items = kept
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
	bars := map[string][]perfBar{}
	if len(items) > 0 {
		from := minDate
		if t, e := time.Parse("2006-01-02", minDate); e == nil {
			from = t.AddDate(0, 0, -10).Format("2006-01-02")
		}
		syms := make([]string, 0, len(symSet))
		for s := range symSet {
			syms = append(syms, s)
		}
		if bars, err = d.perfBars(ctx, syms, from); err != nil {
			return nil, err
		}
	}
	type rr struct {
		row map[string]interface{}
		ret float64
		ok  bool
	}
	all := []rr{}
	var sum perfSum
	excluded := 0
	for _, it := range items {
		c := perfCompute(it, bars)
		x := rr{row: c.row, ok: c.ok}
		if c.ok {
			x.ret = *c.ret
			sum.add(*c.ret, c.ex)
		} else {
			excluded++
		}
		all = append(all, x)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].ok != all[j].ok {
			return all[i].ok
		}
		if all[i].ret != all[j].ret {
			return all[i].ret > all[j].ret
		}
		return all[i].row["tradeDate"].(string) > all[j].row["tradeDate"].(string)
	})
	list := make([]map[string]interface{}, 0, len(all))
	for i, x := range all {
		if x.ok {
			x.row["rank"] = i + 1
		}
		list = append(list, x.row)
	}
	so := sum.out()
	so["excluded"] = excluded
	bench := []map[string]interface{}{}
	for _, m := range markets {
		bench = append(bench, map[string]interface{}{"market": m, "symbol": pickBench[m][0], "name": pickBench[m][1]})
	}
	data := map[string]interface{}{
		"market": market, "days": days, "since": cutoff, "firstOnly": firstOnly, "runs": len(runs),
		"items": list, "summary": so, "benchmarks": bench,
		"note": "收益=推荐日收盘→最新收盘；超额=同期减同市场指数（标普500/恒指/上证）。美股前复权；港股/A股未复权，疑似除权的标的单独标注、不参与排名与统计。",
	}
	perfMu.Lock()
	perfCache[key] = perfCacheEntry{at: time.Now(), data: data}
	perfMu.Unlock()
	return data, nil
}
