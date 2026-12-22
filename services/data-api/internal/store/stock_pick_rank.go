package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// StockPickRanking 只读：区间内推荐（每个交易日每市场最新一版）按首次推荐日收盘→最新收盘收益排名。
// days: 7/30/90，0=全部（自然日）；firstOnly: true=按标的合并重复推荐并记录首次日期与次数。
func (d *DB) StockPickRanking(ctx context.Context, market string, days int, firstOnly bool) (map[string]interface{}, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	if days < 0 || days > 3650 {
		days = 0
	}
	key := fmt.Sprintf("rank|v2|%s|%d|%v", market, days, firstOnly)
	perfMu.Lock()
	if e, ok := perfCache[key]; ok && time.Since(e.at) < 60*time.Second {
		var data map[string]interface{}
		if json.Unmarshal(e.data, &data) == nil {
			perfMu.Unlock()
			return data, nil
		}
	} else {
		delete(perfCache, key)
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
		hints := map[string][]string{}
		for _, m := range markets {
			hints[pickBench[m][0]] = append(hints[pickBench[m][0]], m)
		}
		for _, it := range items {
			symbol := strings.ToUpper(strings.TrimSpace(it.Symbol))
			hints[symbol] = append(hints[symbol], it.Mkt)
		}
		if bars, err = d.perfBars(ctx, syms, from, hints); err != nil {
			return nil, err
		}
	}
	list, so := buildStockPickRanking(items, bars, firstOnly)
	bench := []map[string]interface{}{}
	for _, m := range markets {
		bench = append(bench, map[string]interface{}{"market": m, "symbol": pickBench[m][0], "name": pickBench[m][1]})
	}
	data := map[string]interface{}{
		"market": market, "days": days, "since": cutoff, "firstOnly": firstOnly, "merged": firstOnly, "runs": len(runs),
		"items": list, "summary": so, "benchmarks": bench,
		"note": "合并模式按区间内首次推荐日收盘→最新收盘计算收益，逐次模式按各次推荐日计算；超额=同期减同市场指数（标普500/恒指/上证）。全市场按有效因子动态前复权，已前复权行情不重复处理；缺少因子时使用原价，疑似除权或无行情的标的单独标注、不参与排名与统计。",
	}
	cachePerfResult(key, data)
	return data, nil
}

type rankedPickItem struct {
	item           perfItem
	firstTradeDate string
	lastTradeDate  string
	pickCount      int
	datesSeen      map[string]bool
	history        []perfItem
}

func aggregateRankingItems(items []perfItem, merge bool) ([]rankedPickItem, int) {
	if !merge {
		out := make([]rankedPickItem, 0, len(items))
		for _, it := range items {
			out = append(out, rankedPickItem{
				item:           it,
				firstTradeDate: it.TradeDate,
				lastTradeDate:  it.TradeDate,
				pickCount:      1,
				history:        []perfItem{it},
			})
		}
		return out, len(items)
	}
	sorted := make([]perfItem, len(items))
	copy(sorted, items)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].TradeDate != sorted[j].TradeDate {
			return sorted[i].TradeDate < sorted[j].TradeDate
		}
		if sorted[i].PickID != sorted[j].PickID {
			return sorted[i].PickID < sorted[j].PickID
		}
		if sorted[i].Rank != sorted[j].Rank {
			return sorted[i].Rank < sorted[j].Rank
		}
		if sorted[i].Mkt != sorted[j].Mkt {
			return sorted[i].Mkt < sorted[j].Mkt
		}
		return sorted[i].Symbol < sorted[j].Symbol
	})

	out := make([]rankedPickItem, 0, len(sorted))
	idxByKey := make(map[string]int, len(sorted))
	for _, it := range sorted {
		k := it.Mkt + "|" + it.Symbol
		idx, exists := idxByKey[k]
		if !exists {
			idxByKey[k] = len(out)
			out = append(out, rankedPickItem{
				item:           it,
				firstTradeDate: it.TradeDate,
				lastTradeDate:  it.TradeDate,
				pickCount:      1,
				history:        []perfItem{it},
				datesSeen:      map[string]bool{it.TradeDate: true},
			})
			continue
		}
		cur := &out[idx]
		if !cur.datesSeen[it.TradeDate] {
			cur.datesSeen[it.TradeDate] = true
			cur.pickCount++
			cur.history = append(cur.history, it)
		}
		if it.TradeDate >= cur.lastTradeDate {
			cur.lastTradeDate = it.TradeDate
		}
		if strings.TrimSpace(it.Name) != "" {
			cur.item.Name = it.Name
		}
		if it.Rec.Valid && strings.TrimSpace(it.Rec.String) != "" {
			cur.item.Rec = it.Rec
		}
		if it.Stance.Valid && strings.TrimSpace(it.Stance.String) != "" {
			cur.item.Stance = it.Stance
		}
	}
	totalPicks := 0
	for i := range out {
		totalPicks += out[i].pickCount
	}
	return out, totalPicks
}

func buildStockPickRanking(items []perfItem, bars map[string][]perfBar, merge bool) ([]map[string]interface{}, map[string]interface{}) {
	agg, totalPicks := aggregateRankingItems(items, merge)
	type rr struct {
		row       map[string]interface{}
		ret       float64
		pickCount int
		firstDate string
		symbol    string
		ok        bool
	}
	all := make([]rr, 0, len(agg))
	var sum perfSum
	excluded := 0
	for _, rp := range agg {
		c := perfCompute(rp.item, bars)
		c.row["firstTradeDate"] = rp.firstTradeDate
		c.row["lastTradeDate"] = rp.lastTradeDate
		c.row["pickCount"] = rp.pickCount
		history := make([]map[string]interface{}, 0, 30)
		for i := len(rp.history) - 1; i >= 0 && len(history) < 30; i-- {
			h := perfCompute(rp.history[i], bars).row
			history = append(history, map[string]interface{}{
				"tradeDate": h["tradeDate"], "recommendation": h["recommendation"],
				"stance": h["stance"], "pickScore": h["pickScore"], "baseClose": h["baseClose"],
				"returnPct": h["returnPct"], "excessPct": h["excessPct"],
				"netReturnPct": h["netReturnPct"], "netExcessPct": h["netExcessPct"], "flag": h["flag"],
			})
		}
		c.row["pickHistory"] = history
		x := rr{
			row:       c.row,
			pickCount: rp.pickCount,
			firstDate: rp.firstTradeDate,
			symbol:    rp.item.Symbol,
			ok:        c.ok,
		}
		if c.ok {
			x.ret = *c.ret
			sum.add(*c.ret, c.ex)
			sum.addNet(c.netRet, c.netEx)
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
		if all[i].pickCount != all[j].pickCount {
			return all[i].pickCount > all[j].pickCount
		}
		if all[i].firstDate != all[j].firstDate {
			return all[i].firstDate > all[j].firstDate
		}
		return all[i].symbol < all[j].symbol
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
	so["totalPicks"] = totalPicks
	return list, so
}
