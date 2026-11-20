package influx

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

type KlineBar struct {
	Date   string
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
}

// Reader reads daily K-lines and symbol listings exclusively from MySQL
// (market_price_history_daily); InfluxDB has been retired.
type Reader struct {
	db *sql.DB
}

func NewReader(db *sql.DB) *Reader {
	return &Reader{db: db}
}

func parseStartDate(start string, now time.Time) string {
	s := strings.TrimSpace(strings.ToLower(start))
	if s == "" {
		return now.AddDate(-1, 0, 0).Format("2006-01-02")
	}
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	if strings.HasPrefix(s, "-") {
		s = s[1:]
		for _, spec := range []struct {
			suffix string
			scale  int
			unit   string
		}{
			{"mo", 1, "m"},
			{"y", 1, "y"},
			{"w", 7, "d"},
			{"d", 1, "d"},
		} {
			if strings.HasSuffix(s, spec.suffix) {
				if n, err := strconv.Atoi(strings.TrimSuffix(s, spec.suffix)); err == nil && n > 0 {
					switch spec.unit {
					case "y":
						return now.AddDate(-n*spec.scale, 0, 0).Format("2006-01-02")
					case "m":
						return now.AddDate(0, -n*spec.scale, 0).Format("2006-01-02")
					default:
						return now.AddDate(0, 0, -n*spec.scale).Format("2006-01-02")
					}
				}
			}
		}
	}
	return now.AddDate(-1, 0, 0).Format("2006-01-02")
}

// QueryKlines returns daily bars in ascending chronological order for a symbol.
func (r *Reader) QueryKlines(ctx context.Context, market, symbol, start string, limit int) ([]KlineBar, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	sym := strings.TrimSpace(symbol)
	if sym == "" {
		return nil, nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	if limit <= 0 {
		limit = 8
	}
	now := time.Now()
	from := parseStartDate(start, now)
	to := now.Format("2006-01-02")
	rows, err := r.db.QueryContext(ctx, `
SELECT trade_date, open_price, high_price, low_price, close_price, volume
FROM (
  SELECT trade_date, open_price, high_price, low_price, close_price, volume
  FROM market_price_history_daily
  WHERE market=? AND symbol=? AND trade_date>=? AND trade_date<=?
  ORDER BY trade_date DESC
  LIMIT ?
) t ORDER BY trade_date`, mkt, sym, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]KlineBar, 0, limit)
	for rows.Next() {
		var dt sql.NullString
		var o, h, l, c, v sql.NullFloat64
		if err := rows.Scan(&dt, &o, &h, &l, &c, &v); err != nil {
			return nil, err
		}
		if !c.Valid || c.Float64 <= 0 {
			continue
		}
		out = append(out, KlineBar{
			Date:   dt.String,
			Open:   o.Float64,
			High:   h.Float64,
			Low:    l.Float64,
			Close:  c.Float64,
			Volume: v.Float64,
		})
	}
	return out, rows.Err()
}

// ListSymbols lists distinct symbols with stored daily bars for a market.
func (r *Reader) ListSymbols(ctx context.Context, market string) ([]string, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT symbol FROM market_price_history_daily WHERE market=? ORDER BY symbol`, mkt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sym string
		if err := rows.Scan(&sym); err != nil {
			return nil, err
		}
		if sym = strings.TrimSpace(sym); sym != "" {
			out = append(out, sym)
		}
	}
	return out, rows.Err()
}
