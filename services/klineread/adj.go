package klineread

import (
	"context"
	"database/sql"
	"fmt"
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
// 复权因子是分段常数：缺失日期按"最近一个更早日期的因子"前向填充；
// 早于首个因子日期的历史行向后锚定到最早已知因子（firstFactor/latestFactor），
// 严禁置 ratio=1.0 制造除权前假崩盘断层。
func ApplyAdjFactors(bars []Bar, factors map[string]float64) []Bar {
	return ApplyAdjFactorsWithSplits(bars, factors, factors, AdjQFQSplit)
}

// ApplyAdjFactorsWithSplits separates price adjustment factors (split or total) from
// split-only factors so cash dividends (AdjQFQTotal) do not distort historical share volume.
func ApplyAdjFactorsWithSplits(bars []Bar, priceFactors, splitFactors map[string]float64, mode AdjMode) []Bar {
	return applyAdjFactorsCore(bars, nil, priceFactors, splitFactors, mode)
}

// ApplyAdjFactorsSafe applies dynamic forward adjustment only to unadjusted bars
// (alreadyAdjusted[i] == false), preventing double-adjustment of in-place adjusted
// rows (e.g. US market_price_history_daily rows tagged with "|qfq").
func ApplyAdjFactorsSafe(bars []Bar, alreadyAdjusted []bool, priceFactors, splitFactors map[string]float64, mode AdjMode) []Bar {
	return applyAdjFactorsCore(bars, alreadyAdjusted, priceFactors, splitFactors, mode)
}

func applyAdjFactorsCore(bars []Bar, alreadyAdjusted []bool, priceFactors, splitFactors map[string]float64, mode AdjMode) []Bar {
	if len(bars) == 0 || len(priceFactors) == 0 || mode == AdjNone || mode == "" {
		return bars
	}
	if len(alreadyAdjusted) == len(bars) {
		allAdj := true
		for _, done := range alreadyAdjusted {
			if !done {
				allAdj = false
				break
			}
		}
		if allAdj {
			return bars
		}
	}
	validFactor := func(v float64) bool { return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }
	buildLookup := func(m map[string]float64) func(string) (float64, bool) {
		dates := make([]string, 0, len(m))
		for d, v := range m {
			if validFactor(v) {
				dates = append(dates, d)
			}
		}
		if len(dates) == 0 {
			return nil
		}
		sort.Strings(dates)
		return func(date string) (float64, bool) {
			if v, ok := m[date]; ok && validFactor(v) {
				return v, true
			}
			if i := sort.SearchStrings(dates, date); i > 0 {
				return m[dates[i-1]], true
			}
			// Anchor dates strictly earlier than the first known factor backward to
			// dates[0] (firstFactor / latestFactor) instead of falling back to ratio=1.0.
			return m[dates[0]], true
		}
	}
	lookupPrice := buildLookup(priceFactors)
	if lookupPrice == nil {
		return bars
	}
	lookupSplit := buildLookup(splitFactors)

	lastDate := bars[0].Date
	for _, b := range bars {
		if b.Date > lastDate {
			lastDate = b.Date
		}
	}
	latestPriceFactor, ok := lookupPrice(lastDate)
	if !ok || latestPriceFactor <= 0 {
		return bars
	}
	var latestSplitFactor float64
	if lookupSplit != nil {
		latestSplitFactor, _ = lookupSplit(lastDate)
	}

	out := make([]Bar, len(bars))
	for i, b := range bars {
		if i < len(alreadyAdjusted) && alreadyAdjusted[i] {
			out[i] = b
			continue
		}
		nb := b
		f := latestPriceFactor
		if v, found := lookupPrice(b.Date); found {
			f = v
		}
		ratio := f / latestPriceFactor
		if math.Abs(ratio-1.0) > 1e-9 {
			nb.Open = scalePtr(b.Open, ratio)
			nb.High = scalePtr(b.High, ratio)
			nb.Low = scalePtr(b.Low, ratio)
			nb.Close = scalePtr(b.Close, ratio)
		}
		if b.Volume != nil && lookupSplit != nil && latestSplitFactor > 0 {
			sf := latestSplitFactor
			if v, found := lookupSplit(b.Date); found {
				sf = v
			}
			splitRatio := sf / latestSplitFactor
			if splitRatio > 0 && math.Abs(splitRatio-1.0) > 1e-9 {
				v := *b.Volume / splitRatio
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

// QueryAdjFactors fetches per-date adjustment factors from market_adj_factor,
// including the latest anchor factor strictly prior to startDate so sparse series
// do not introduce artificial gaps at the left edge of the queried window.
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
	mkt := normalizeMarket(market)
	query := `(SELECT trade_date, ` + col + ` FROM market_adj_factor
WHERE market=? AND symbol=? AND trade_date>=? AND trade_date<=?)
UNION ALL
(SELECT trade_date, ` + col + ` FROM market_adj_factor
WHERE market=? AND symbol=? AND trade_date<? ORDER BY trade_date DESC LIMIT 1)`
	for _, cand := range symbolLookupOrder(symbol) {
		rows, err := s.DB.QueryContext(ctx, query, mkt, cand, startDate, endDate, mkt, cand, startDate)
		if err != nil {
			// Q2: 查询失败不再完全静默（签名保持不变以兼容调用方），记录日志后按不复权返回。
			if !strings.Contains(err.Error(), "1146") {
				log.Printf("klineread: query adj factors %s/%s failed: %v", market, cand, err)
			}
			return out
		}
		tmp := map[string]float64{}
		for rows.Next() {
			var raw interface{}
			var f sql.NullFloat64
			if err := rows.Scan(&raw, &f); err != nil {
				log.Printf("klineread: scan adj factor %s/%s failed: %v", market, cand, err)
				_ = rows.Close()
				return out
			}
			if f.Valid && f.Float64 > 0 {
				tmp[coerceDate(raw)] = f.Float64
			}
		}
		if err := rows.Err(); err != nil {
			log.Printf("klineread: rows err adj factors %s/%s failed: %v", market, cand, err)
			_ = rows.Close()
			return out
		}
		_ = rows.Close()
		if len(tmp) > 0 {
			return tmp
		}
	}
	return out
}

func (s *SQLStore) queryAdjBoth(ctx context.Context, market, symbol, startDate, endDate string, mode AdjMode) (map[string]float64, map[string]float64) {
	if s == nil || s.DB == nil || mode == AdjNone || mode == "" {
		return nil, nil
	}
	if mode != AdjQFQTotal {
		sf := s.QueryAdjFactors(ctx, market, symbol, startDate, endDate, mode)
		return sf, sf
	}
	mkt := normalizeMarket(market)
	query := `(SELECT trade_date, total_adj_factor, split_factor FROM market_adj_factor
WHERE market=? AND symbol=? AND trade_date>=? AND trade_date<=?)
UNION ALL
(SELECT trade_date, total_adj_factor, split_factor FROM market_adj_factor
WHERE market=? AND symbol=? AND trade_date<? ORDER BY trade_date DESC LIMIT 1)`
	for _, cand := range symbolLookupOrder(symbol) {
		rows, err := s.DB.QueryContext(ctx, query, mkt, cand, startDate, endDate, mkt, cand, startDate)
		if err != nil {
			if !strings.Contains(err.Error(), "1146") {
				log.Printf("klineread: query adj both %s/%s failed: %v", market, cand, err)
			}
			return nil, nil
		}
		pf := map[string]float64{}
		sf := map[string]float64{}
		for rows.Next() {
			var raw interface{}
			var pVal, sVal sql.NullFloat64
			if err := rows.Scan(&raw, &pVal, &sVal); err != nil {
				_ = rows.Close()
				return nil, nil
			}
			d := coerceDate(raw)
			if pVal.Valid && pVal.Float64 > 0 {
				pf[d] = pVal.Float64
			} else if sVal.Valid && sVal.Float64 > 0 {
				pf[d] = sVal.Float64
			}
			if sVal.Valid && sVal.Float64 > 0 {
				sf[d] = sVal.Float64
			}
		}
		rerr := rows.Err()
		_ = rows.Close()
		if rerr != nil {
			return nil, nil
		}
		if len(pf) > 0 || len(sf) > 0 {
			return pf, sf
		}
	}
	return nil, nil
}

// QueryAdjFactorsMany batch-fetches adjustment factors (with left-edge anchor)
// for a slice of symbols to avoid N+1 queries during QueryDailyMany.
func (s *SQLStore) QueryAdjFactorsMany(ctx context.Context, market string, symbols []string, startDate, endDate string, mode AdjMode) map[string]map[string]float64 {
	pf, _ := s.queryAdjManyBoth(ctx, market, symbols, startDate, endDate, mode)
	return pf
}

func (s *SQLStore) queryAdjManyBoth(ctx context.Context, market string, symbols []string, startDate, endDate string, mode AdjMode) (map[string]map[string]float64, map[string]map[string]float64) {
	priceOut := map[string]map[string]float64{}
	splitOut := map[string]map[string]float64{}
	if s == nil || s.DB == nil || len(symbols) == 0 || mode == AdjNone || mode == "" {
		return priceOut, splitOut
	}
	mkt := normalizeMarket(market)
	candSet := map[string]struct{}{}
	cands := make([]string, 0, len(symbols)*2)
	lookupBySym := make(map[string][]string, len(symbols))
	for _, sym := range symbols {
		order := symbolLookupOrder(sym)
		lookupBySym[sym] = order
		for _, cand := range order {
			if _, ok := candSet[cand]; !ok {
				candSet[cand] = struct{}{}
				cands = append(cands, cand)
			}
		}
	}
	if len(cands) == 0 {
		return priceOut, splitOut
	}
	ph := strings.Repeat("?,", len(cands))
	ph = ph[:len(ph)-1]

	rangeSQL := fmt.Sprintf(`SELECT symbol, trade_date, total_adj_factor, split_factor FROM market_adj_factor
WHERE market=? AND symbol IN (%s) AND trade_date>=? AND trade_date<=?`, ph)
	rangeArgs := make([]interface{}, 0, len(cands)+3)
	rangeArgs = append(rangeArgs, mkt)
	for _, c := range cands {
		rangeArgs = append(rangeArgs, c)
	}
	rangeArgs = append(rangeArgs, startDate, endDate)

	byCandPrice := map[string]map[string]float64{}
	byCandSplit := map[string]map[string]float64{}
	collectRows := func(query string, args []interface{}) bool {
		rows, err := s.DB.QueryContext(ctx, query, args...)
		if err != nil {
			if !strings.Contains(err.Error(), "1146") {
				log.Printf("klineread: batch adj query failed: %v", err)
			}
			return false
		}
		defer rows.Close()
		for rows.Next() {
			var sym string
			var raw interface{}
			var pVal, sVal sql.NullFloat64
			if err := rows.Scan(&sym, &raw, &pVal, &sVal); err != nil {
				return false
			}
			d := coerceDate(raw)
			if pVal.Valid && pVal.Float64 > 0 {
				m := byCandPrice[sym]
				if m == nil {
					m = map[string]float64{}
					byCandPrice[sym] = m
				}
				m[d] = pVal.Float64
			} else if sVal.Valid && sVal.Float64 > 0 {
				m := byCandPrice[sym]
				if m == nil {
					m = map[string]float64{}
					byCandPrice[sym] = m
				}
				m[d] = sVal.Float64
			}
			if sVal.Valid && sVal.Float64 > 0 {
				m := byCandSplit[sym]
				if m == nil {
					m = map[string]float64{}
					byCandSplit[sym] = m
				}
				m[d] = sVal.Float64
			}
		}
		return rows.Err() == nil
	}

	if !collectRows(rangeSQL, rangeArgs) {
		return priceOut, splitOut
	}
	anchorSQL := fmt.Sprintf(`SELECT symbol, trade_date, total_adj_factor, split_factor FROM (
SELECT symbol, trade_date, total_adj_factor, split_factor, ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY trade_date DESC) AS rn
FROM market_adj_factor WHERE market=? AND symbol IN (%s) AND trade_date<?
) t WHERE rn = 1`, ph)
	anchorArgs := make([]interface{}, 0, len(cands)+2)
	anchorArgs = append(anchorArgs, mkt)
	for _, c := range cands {
		anchorArgs = append(anchorArgs, c)
	}
	anchorArgs = append(anchorArgs, startDate)
	if !collectRows(anchorSQL, anchorArgs) {
		return priceOut, splitOut
	}

	for _, sym := range symbols {
		for _, cand := range lookupBySym[sym] {
			pf := byCandPrice[cand]
			sf := byCandSplit[cand]
			if mode == AdjQFQTotal {
				if len(pf) > 0 || len(sf) > 0 {
					priceOut[sym] = pf
					splitOut[sym] = sf
					break
				}
			} else if len(sf) > 0 {
				priceOut[sym] = sf
				splitOut[sym] = sf
				break
			}
		}
	}
	return priceOut, splitOut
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
	if pageSize > maxQueryLimit {
		pageSize = maxQueryLimit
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
