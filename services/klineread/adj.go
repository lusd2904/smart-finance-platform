package klineread

import (
	"context"
	"database/sql"
	"math"
)

// AdjMode controls dynamic price adjustment on read.
type AdjMode string

const (
	AdjNone     AdjMode = "raw"
	AdjQFQSplit AdjMode = "qfq_split"
	AdjQFQTotal AdjMode = "qfq_total"
)

// ApplyAdjFactors multiplies OHLC by factor[date]/latestFactor (and divides
// volume by split ratio when available) so historical bars are forward-adjusted
// without mutating raw OHLCV storage. Missing dates default to factor 1.0.
func ApplyAdjFactors(bars []Bar, factors map[string]float64) []Bar {
	if len(bars) == 0 || len(factors) == 0 {
		return bars
	}
	latestFactor := 1.0
	for i := len(bars) - 1; i >= 0; i-- {
		if f, ok := factors[bars[i].Date]; ok && f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) {
			latestFactor = f
			break
		}
	}
	if latestFactor <= 0 {
		return bars
	}
	out := make([]Bar, len(bars))
	for i, b := range bars {
		nb := b
		f := latestFactor
		if v, ok := factors[b.Date]; ok && v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
			f = v
		}
		ratio := f / latestFactor
		if math.Abs(ratio-1.0) > 1e-9 {
			nb.Open = scalePtr(b.Open, ratio)
			nb.High = scalePtr(b.High, ratio)
			nb.Low = scalePtr(b.Low, ratio)
			nb.Close = scalePtr(b.Close, ratio)
			if b.Volume != nil && ratio > 0 {
				v := *b.Volume / ratio
				nb.Volume = &v
			}
		}
		out[i] = nb
	}
	return out
}

func scalePtr(p *float64, ratio float64) *float64 {
	if p == nil {
		return nil
	}
	v := math.Round(*p*ratio*10000) / 10000
	return &v
}

// QueryAdjFactors fetches per-date adjustment factors from market_adj_factor.
// If the table has not been migrated yet, it returns an empty map without error.
func (s *SQLStore) QueryAdjFactors(ctx context.Context, market, symbol, startDate, endDate string, mode AdjMode) map[string]float64 {
	out := map[string]float64{}
	if s == nil || s.DB == nil || mode == AdjNone || mode == "" {
		return out
	}
	col := "split_factor"
	if mode == AdjQFQTotal {
		col = "total_adj_factor"
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT trade_date, `+col+` FROM market_adj_factor
WHERE market=? AND symbol=? AND trade_date>=? AND trade_date<=?`,
		normalizeMarket(market), symbol, startDate, endDate,
	)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var raw interface{}
		var f sql.NullFloat64
		if rows.Scan(&raw, &f) == nil && f.Valid && f.Float64 > 0 {
			out[coerceDate(raw)] = f.Float64
		}
	}
	return out
}

// QueryDailyPageKeyset reads a page of daily rows using (trade_date, symbol)
// keyset pagination, avoiding deep OFFSET scans.
func (s *SQLStore) QueryDailyPageKeyset(ctx context.Context, market, since, afterDate, afterSymbol string, pageSize int) ([]DailyPageRow, error) {
	if s == nil || s.DB == nil {
		return nil, nil
	}
	if pageSize <= 0 {
		pageSize = 1000
	}
	query, args := dailyPageKeysetSQL(market, since, afterDate, afterSymbol, pageSize)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DailyPageRow, 0)
	for rows.Next() {
		var symbol, mkt string
		var raw interface{}
		var open, high, low, close, volume sql.NullFloat64
		if err := rows.Scan(&symbol, &mkt, &raw, &open, &high, &low, &close, &volume); err != nil {
			return nil, err
		}
		out = append(out, DailyPageRow{
			Symbol: symbol,
			Market: mkt,
			Date:   coerceDate(raw),
			Open:   formatNullFloat(open),
			High:   formatNullFloat(high),
			Low:    formatNullFloat(low),
			Close:  formatNullFloat(close),
			Volume: formatNullFloat(volume),
		})
	}
	return out, rows.Err()
}
