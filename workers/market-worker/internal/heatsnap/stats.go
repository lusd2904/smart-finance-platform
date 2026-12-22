package heatsnap

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type bar struct {
	Date   string
	Close  float64
	Volume float64
}

type symStats struct {
	High52 float64
	Low52  float64
	Bars   []bar // ascending, may include the snapshot day itself
}

// refreshStats maintains 52-week high/low and the last 25 daily bars per
// symbol (see the per-market notes inside).
func refreshStats(ctx context.Context, db *sql.DB, market string, force bool, codes map[string]string) (bool, error) {
	now := time.Now().In(bjLoc)
	from1y := now.AddDate(-1, 0, -3).Format("2006-01-02")
	from50 := now.AddDate(0, 0, -50).Format("2006-01-02")
	hl := map[string][2]float64{}
	bars := map[string][]bar{}
	if market == "CN" {
		// DB daily history for CN is sparse, so bars come from Tencent qfq
		// kline -- but only for symbols that have no stats yet (initial
		// backfill / new listings). Existing rows are rolled forward from the
		// final snapshot (rollStats), which keeps us off Tencent's WAF.
		have := map[string]bool{}
		if rs, err := db.QueryContext(ctx, `SELECT symbol FROM market_heat_symbol_stats WHERE market=?`, market); err == nil {
			for rs.Next() {
				var s string
				if rs.Scan(&s) == nil {
					have[s] = true
				}
			}
			rs.Close()
		}
		missing := map[string]string{}
		for sym, code := range codes {
			if !have[sym] {
				missing[sym] = code
			}
		}
		if len(missing) == 0 {
			return false, nil
		}
		limit := 300
		if len(have) == 0 || force {
			limit = len(missing)
		}
		pick := map[string]string{}
		for sym, code := range missing {
			if len(pick) >= limit {
				break
			}
			pick[sym] = code
		}
		kl := fetchKlines(ctx, pick, 260)
		if len(kl) == 0 {
			return false, fmt.Errorf("tencent kline: 0/%d fetched", len(pick))
		}
		cut := now.AddDate(-1, 0, 0).Format("2006-01-02")
		for sym, ks := range kl {
			h, l := 0.0, 0.0
			for _, k := range ks {
				if k.Date < cut {
					continue
				}
				if k.High > h {
					h = k.High
				}
				if k.Low > 0 && (l == 0 || k.Low < l) {
					l = k.Low
				}
			}
			hl[sym] = [2]float64{h, l}
			start := len(ks) - 26
			if start < 0 {
				start = 0
			}
			for _, k := range ks[start:] {
				bars[sym] = append(bars[sym], bar{k.Date, k.Close, k.Vol})
			}
		}
		return true, writeStats(ctx, db, market, hl, bars)
	}
	// HK/US: rebuilt from market_price_history_daily at most once per UTC day
	// (update_time is written with the DB's NOW(), which is UTC).
	var last sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(update_time),'%Y-%m-%d') FROM market_heat_symbol_stats WHERE market=?`, market).Scan(&last)
	if !force && last.Valid && last.String == time.Now().UTC().Format("2006-01-02") {
		return false, nil
	}
	rs, err := db.QueryContext(ctx, `SELECT symbol, MAX(high_price), MIN(NULLIF(low_price,0)) FROM market_price_history_daily
WHERE trade_date>=? AND market=? GROUP BY symbol`, from1y, market)
	if err != nil {
		return false, err
	}
	for rs.Next() {
		var s string
		var h, l sql.NullFloat64
		if rs.Scan(&s, &h, &l) == nil {
			hl[s] = [2]float64{h.Float64, l.Float64}
		}
	}
	rs.Close()
	rs, err = db.QueryContext(ctx, `SELECT symbol, trade_date, close_price, IFNULL(volume,0) FROM market_price_history_daily
WHERE trade_date>=? AND market=? AND close_price>0`, from50, market)
	if err != nil {
		return false, err
	}
	for rs.Next() {
		var s, d string
		var c, v float64
		if rs.Scan(&s, &d, &c, &v) == nil {
			bars[s] = append(bars[s], bar{d, c, v})
		}
	}
	rs.Close()
	return true, writeStats(ctx, db, market, hl, bars)
}

func writeStats(ctx context.Context, db *sql.DB, market string, hl map[string][2]float64, bars map[string][]bar) error {
	syms := make([]string, 0, len(hl))
	for s := range hl {
		syms = append(syms, s)
	}
	for i := 0; i < len(syms); i += 300 {
		j := i + 300
		if j > len(syms) {
			j = len(syms)
		}
		var sb strings.Builder
		args := []any{}
		sb.WriteString(`INSERT INTO market_heat_symbol_stats (market, symbol, asof_date, high_52w, low_52w, closes_json, update_time) VALUES `)
		for k, s := range syms[i:j] {
			b := bars[s]
			sortBars(b)
			if len(b) > 25 {
				b = b[len(b)-25:]
			}
			arr := make([][3]any, 0, len(b))
			asof := ""
			for _, x := range b {
				arr = append(arr, [3]any{x.Date, x.Close, x.Volume})
				asof = x.Date
			}
			js, _ := json.Marshal(arr)
			if k > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("(?,?,?,?,?,?,NOW())")
			args = append(args, market, s, asof, hl[s][0], hl[s][1], string(js))
		}
		sb.WriteString(` ON DUPLICATE KEY UPDATE asof_date=VALUES(asof_date), high_52w=VALUES(high_52w), low_52w=VALUES(low_52w), closes_json=VALUES(closes_json), update_time=NOW()`)
		if _, err := db.ExecContext(ctx, sb.String(), args...); err != nil {
			return err
		}
	}
	return nil
}

func sortBars(b []bar) {
	for i := 1; i < len(b); i++ {
		for j := i; j > 0 && b[j].Date < b[j-1].Date; j-- {
			b[j], b[j-1] = b[j-1], b[j]
		}
	}
}

func loadStats(ctx context.Context, db *sql.DB, market string) map[string]symStats {
	out := map[string]symStats{}
	rs, err := db.QueryContext(ctx, `SELECT symbol, IFNULL(high_52w,0), IFNULL(low_52w,0), IFNULL(closes_json,'[]') FROM market_heat_symbol_stats WHERE market=?`, market)
	if err != nil {
		return out
	}
	defer rs.Close()
	for rs.Next() {
		var s, js string
		var h, l float64
		if rs.Scan(&s, &h, &l, &js) != nil {
			continue
		}
		var arr [][]any
		_ = json.Unmarshal([]byte(js), &arr)
		st := symStats{High52: h, Low52: l}
		for _, a := range arr {
			if len(a) < 3 {
				continue
			}
			d, _ := a[0].(string)
			c, _ := a[1].(float64)
			v, _ := a[2].(float64)
			st.Bars = append(st.Bars, bar{d, c, v})
		}
		out[s] = st
	}
	return out
}

// indexHistory returns up to n daily closes (ascending) for an index symbol.
func indexHistory(ctx context.Context, db *sql.DB, market, symbol string, before string, n int) []bar {
	alias := symbol
	if market == "CN" && !strings.Contains(symbol, ".") {
		if strings.HasPrefix(symbol, "399") {
			alias += ".SZ"
		} else {
			alias += ".SH"
		}
	}
	rs, err := db.QueryContext(ctx, `SELECT trade_date, close_price, IFNULL(volume,0) FROM market_price_history_daily
WHERE market=? AND symbol IN (?,?) AND trade_date<? AND close_price>0 ORDER BY trade_date DESC LIMIT ?`, market, symbol, alias, before, n)
	if err != nil {
		return nil
	}
	defer rs.Close()
	out := []bar{}
	for rs.Next() {
		var b bar
		if rs.Scan(&b.Date, &b.Close, &b.Volume) == nil {
			out = append(out, b)
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// rollStats appends the final snapshot's bar for tradeDate to every CN
// symbol's history (replacing a same-day bar) and widens the 52w range.
// The 52w range never shrinks this way; a symbol is re-backfilled from
// Tencent kline by deleting its stats row.
func rollStats(ctx context.Context, db *sql.DB, market, tradeDate string, rows []*Row, stats map[string]symStats) (int, error) {
	hl := map[string][2]float64{}
	bars := map[string][]bar{}
	for _, r := range rows {
		st, ok := stats[r.Symbol]
		if !ok || r.Last <= 0 {
			continue
		}
		b := make([]bar, 0, len(st.Bars)+1)
		for _, x := range st.Bars {
			if x.Date < tradeDate {
				b = append(b, x)
			}
		}
		b = append(b, bar{tradeDate, r.Last, r.Volume})
		h, l := st.High52, st.Low52
		if r.High > h {
			h = r.High
		}
		if r.Last > h {
			h = r.Last
		}
		lo := r.Low
		if lo <= 0 {
			lo = r.Last
		}
		if lo > 0 && (l <= 0 || lo < l) {
			l = lo
		}
		hl[r.Symbol] = [2]float64{h, l}
		bars[r.Symbol] = b
	}
	if len(hl) == 0 {
		return 0, nil
	}
	return len(hl), writeStats(ctx, db, market, hl, bars)
}
