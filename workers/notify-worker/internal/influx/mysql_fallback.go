package influx

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MySQL fallback: when INFLUX_URL is empty/"off", daily K-lines come from
// market_price_history_daily (written by eod_kline_sync / market-read).

var relDurPattern = regexp.MustCompile(`^-(\d{1,4})(s|m|h|d|w|mo|y)$`)

// SetDB wires the MySQL handle used when Influx is disabled.
func (r *Reader) SetDB(db *sql.DB) { r.db = db }

func (r *Reader) useMySQL() bool {
	u := strings.ToLower(strings.TrimSpace(r.cfg.InfluxURL))
	return u == "" || u == "off" || u == "none" || u == "disabled"
}

func startDate(start string) string {
	text := strings.TrimSpace(start)
	now := time.Now()
	if m := relDurPattern.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[1])
		var t time.Time
		switch m[2] {
		case "s", "m", "h":
			t = now.AddDate(0, 0, -1)
		case "d":
			t = now.AddDate(0, 0, -n)
		case "w":
			t = now.AddDate(0, 0, -7*n)
		case "mo":
			t = now.AddDate(0, -n, 0)
		case "y":
			t = now.AddDate(-n, 0, 0)
		}
		return t.Format("2006-01-02")
	}
	if len(text) >= 10 && text[4] == '-' {
		return text[:10]
	}
	return "1900-01-01"
}

// mysqlSymbolVariants maps a requested symbol to forms that may exist in MySQL.
func mysqlSymbolVariants(market, sym string) []string {
	out := []string{sym}
	up := strings.ToUpper(sym)
	mkt := strings.ToUpper(market)
	for _, suf := range []string{".SH", ".SZ", ".BJ", ".SS", ".US"} {
		if strings.HasSuffix(up, suf) {
			out = append(out, sym[:len(sym)-len(suf)])
		}
	}
	if mkt == "HK" && !strings.HasSuffix(up, ".HK") {
		out = append(out, sym+".HK")
	}
	if mkt == "US" && !strings.HasSuffix(up, ".US") {
		out = append(out, sym+".US")
	}
	return out
}

func (r *Reader) mysqlLatest(ctx context.Context, market string, symbols []string, n int, start string) (map[string][]KlineBar, error) {
	if r.db == nil {
		return nil, fmt.Errorf("influx disabled and no mysql handle for klines")
	}
	from := startDate(start)
	out := map[string][]KlineBar{}
	for i := 0; i < len(symbols); i += latestChunkSize {
		end := i + latestChunkSize
		if end > len(symbols) {
			end = len(symbols)
		}
		back := map[string]string{}
		args := []interface{}{strings.ToUpper(market), from}
		ph := []string{}
		for _, s := range symbols[i:end] {
			for _, v := range mysqlSymbolVariants(market, s) {
				if _, ok := back[v]; ok {
					continue
				}
				back[v] = s
				args = append(args, v)
				ph = append(ph, "?")
			}
		}
		q := `SELECT symbol, trade_date, COALESCE(open_price,0), COALESCE(high_price,0), COALESCE(low_price,0), COALESCE(close_price,0), COALESCE(volume,0)
FROM market_price_history_daily WHERE market=? AND trade_date>=? AND symbol IN (` + strings.Join(ph, ",") + `) ORDER BY symbol, trade_date`
		rows, err := r.db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sym, date string
			var b KlineBar
			if err := rows.Scan(&sym, &date, &b.Open, &b.High, &b.Low, &b.Close, &b.Volume); err != nil {
				rows.Close()
				return nil, err
			}
			if b.Close <= 0 {
				continue
			}
			b.Date = date
			orig := back[sym]
			if orig == "" {
				orig = sym
			}
			out[orig] = append(out[orig], b)
		}
		rows.Close()
	}
	for sym, bars := range out {
		if n > 0 && len(bars) > n {
			out[sym] = bars[len(bars)-n:]
		}
	}
	return out, nil
}

func (r *Reader) mysqlListSymbols(ctx context.Context, market string) ([]string, error) {
	if r.db == nil {
		return nil, fmt.Errorf("influx disabled and no mysql handle for klines")
	}
	mkt := strings.ToUpper(market)
	var latest sql.NullString
	if err := r.db.QueryRowContext(ctx, `SELECT MAX(trade_date) FROM market_price_history_daily WHERE market=?`, mkt).Scan(&latest); err != nil {
		return nil, err
	}
	if !latest.Valid {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT symbol FROM market_price_history_daily WHERE trade_date=? AND market=? ORDER BY symbol`, latest.String, mkt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}
