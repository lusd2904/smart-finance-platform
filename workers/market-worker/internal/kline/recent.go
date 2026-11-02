package kline

import (
	"strings"
	"time"
)

// FetchRecent returns daily bars with from <= trade_date <= to (YYYY-MM-DD).
// It is the incremental path for eod_kline_sync: the vendors return long
// histories, but only the recent window is kept, so a nightly run upserts
// ~5 bars per symbol instead of rewriting years of history.
// Bars after `to` (e.g. Tencent's still-forming intraday bar) are dropped.
// If the primary source has no bar for `to` yet (Sina publishes US bars
// ~3h after the close), the secondary source is asked for that day only.
func (c *Client) FetchRecent(symbol, market, from, to string) ([]Row, []string) {
	mkt := strings.ToUpper(market)
	order := []string{"sina", "tencent"}
	if mkt == "HK" {
		order = []string{"tencent", "sina"}
	}
	merged := map[string]Row{}
	var used []string
	for i, src := range order {
		if i > 0 {
			if _, ok := merged[to]; ok {
				break
			}
			time.Sleep(time.Duration(c.interval * float64(time.Second)))
		}
		rows, err := c.fetchSource(src, symbol, mkt, 1)
		if err != nil || len(rows) == 0 {
			continue
		}
		added := false
		for _, r := range rows {
			if r.TradeDate < from || r.TradeDate > to {
				continue
			}
			if i > 0 {
				// secondary source only fills dates the primary does not have
				if _, ok := merged[r.TradeDate]; ok {
					continue
				}
			}
			merged[r.TradeDate] = r
			added = true
		}
		if added {
			used = append(used, src)
		}
	}
	out := make([]Row, 0, len(merged))
	for _, r := range merged {
		out = append(out, r)
	}
	sortRows(out)
	return out, used
}

// CapRows drops bars dated after `to` (in-progress session bars).
func CapRows(rows []Row, to string) []Row {
	out := rows[:0]
	for _, r := range rows {
		if r.TradeDate <= to {
			out = append(out, r)
		}
	}
	return out
}
