package influx

import (
	"context"
	"database/sql"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
)

// KlineBar aliases klineread.ValueBar; daily K-lines are read exclusively from MySQL.
type KlineBar = klineread.ValueBar

type Reader struct {
	src *klineread.Reader
	db  *sql.DB
}

func NewReader(db *sql.DB) *Reader {
	return &Reader{src: klineread.NewSQL(db), db: db}
}

func NewReaderWithStore(store klineread.Store) *Reader {
	return &Reader{src: klineread.New(store)}
}

func (r *Reader) QueryLatestKlines(ctx context.Context, market string, symbols []string, n int, start string) (map[string][]KlineBar, error) {
	if r == nil || r.src == nil {
		return map[string][]KlineBar{}, nil
	}
	return r.src.QueryLatestDailyValues(ctx, market, symbols, n, start)
}

// QueryKlinesMany fetches up to `limit` daily bars per symbol via batched MySQL queries.
func (r *Reader) QueryKlinesMany(ctx context.Context, market string, symbols []string, start string, limit int) (map[string][]KlineBar, error) {
	if r == nil || r.src == nil {
		return map[string][]KlineBar{}, nil
	}
	if limit <= 0 {
		limit = 320
	}
	if start == "" {
		start = "-1y"
	}
	return r.src.QueryDailyManyValues(ctx, market, symbols, start, limit)
}

func (r *Reader) QueryKlines(ctx context.Context, market, symbol, start string, limit int) ([]KlineBar, error) {
	if r == nil || r.src == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 8
	}
	return r.src.QueryDailyValues(ctx, market, symbol, start, limit)
}

func (r *Reader) ListSymbols(ctx context.Context, market string) ([]string, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	var latest sql.NullString
	if err := r.db.QueryRowContext(ctx, `SELECT MAX(trade_date) FROM market_price_history_daily WHERE market=?`, mkt).Scan(&latest); err != nil {
		return nil, err
	}
	if !latest.Valid || latest.String == "" {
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
	return out, rows.Err()
}
