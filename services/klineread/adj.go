package klineread

import (
	"context"
	"database/sql"
	"log"
	"math"
	"sort"
	"strings"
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
// without mutating raw OHLCV storage.
// FIX 2026-11-22 (Q2): 复权因子是分段常数，缺失日期按"最近一个更早日期的因子"前向填充
// （稀疏存储时不再产生除权日前后的假跳空）；早于首个因子的日期保持不复权（ratio=1）。
func ApplyAdjFactors(bars []Bar, factors map[string]float64) []Bar {
	if len(bars) == 0 || len(factors) == 0 {
		return bars
	}
	validFactor := func(v float64) bool { return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }
	dates := make([]string, 0, len(factors))
	for d, v := range factors {
		if validFactor(v) {
			dates = append(dates, d)
		}
	}
	if len(dates) == 0 {
		return bars
	}
	sort.Strings(dates)
	lookup := func(date string) (float64, bool) {
		if v, ok := factors[date]; ok && validFactor(v) {
			return v, true
		}
		if i := sort.SearchStrings(dates, date); i > 0 {
			return factors[dates[i-1]], true
		}
		return 0, false
	}
	lastDate := bars[0].Date
	for _, b := range bars {
		if b.Date > lastDate {
			lastDate = b.Date
		}
	}
	latestFactor, ok := lookup(lastDate)
	if !ok || latestFactor <= 0 {
		return bars
	}
	out := make([]Bar, len(bars))
	for i, b := range bars {
		nb := b
		f := latestFactor
		if v, found := lookup(b.Date); found {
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
		// Q2: 查询失败不再完全静默（签名保持不变以兼容调用方），记录日志后按不复权返回。
		if !strings.Contains(err.Error(), "1146") { // 表未迁移（Error 1146）时保持原有静默行为
			log.Printf("klineread: query adj factors %s/%s failed: %v", market, symbol, err)
		}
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
