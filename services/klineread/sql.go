package klineread

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

const (
	dailySelectCols             = `trade_date, open_price, high_price, low_price, close_price, volume, IFNULL(turnover,0) AS turnover`
	dailySelectColsLegacy       = `trade_date, open_price, high_price, low_price, close_price, volume`
	dailySelectWithSourceCols   = `trade_date, open_price, high_price, low_price, close_price, volume, IFNULL(turnover,0) AS turnover, IFNULL(source,'')`
	dailySelectWithSourceLegacy = `trade_date, open_price, high_price, low_price, close_price, volume, IFNULL(source,'')`
	minuteSelectCols            = `bar_time, open_price, high_price, low_price, close_price, volume, IFNULL(turnover,0) AS turnover`
	minuteSelectColsLegacy      = `bar_time, open_price, high_price, low_price, close_price, volume`
	minuteSelectFormatted       = `DATE_FORMAT(bar_time, '%Y-%m-%d %H:%i') AS bar_time_fmt, open_price, high_price, low_price, close_price, volume, IFNULL(turnover,0) AS turnover`
	minuteSelectFormattedLegacy = `DATE_FORMAT(bar_time, '%Y-%m-%d %H:%i') AS bar_time_fmt, open_price, high_price, low_price, close_price, volume`
)

// SQLStore reads daily/minute bars from MySQL. Empty results are not an error.
type SQLStore struct {
	DB                    *sql.DB
	AdjMode               AdjMode
	minuteTurnoverMissing atomic.Bool
}

func (s *SQLStore) effectiveAdjMode() AdjMode {
	if s == nil || s.AdjMode == "" {
		return AdjQFQTotal
	}
	return s.AdjMode
}

// isMySQLUnknownColumnErr reports whether err is MySQL Error 1054 (Unknown column).
func isMySQLUnknownColumnErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "Error 1054") ||
		(strings.Contains(msg, "1054") && strings.Contains(strings.ToLower(msg), "unknown column"))
}

func hasUnadjustedRows(alreadyAdjusted []bool) bool {
	for _, done := range alreadyAdjusted {
		if !done {
			return true
		}
	}
	return false
}

func (s *SQLStore) QueryDaily(ctx context.Context, market, symbol, start, stop string, limit *int) ([]Bar, error) {
	return s.QueryDailyWithMode(ctx, market, symbol, start, stop, limit, s.effectiveAdjMode())
}

// QueryDailyWithMode reads daily bars from MySQL and applies dynamic forward
// adjustment according to mode while skipping rows already adjusted in place.
func (s *SQLStore) QueryDailyWithMode(ctx context.Context, market, symbol, start, stop string, limit *int, mode AdjMode) ([]Bar, error) {
	if s == nil || s.DB == nil {
		return []Bar{}, nil
	}
	from, to, ok := resolveRange(start, stop, nowBeijing())
	if !ok {
		return []Bar{}, nil
	}
	mkt := normalizeMarket(market)
	startDate := formatDailyDate(from)
	endDate := formatDailyDate(to)
	lim := clampLimit(limit)
	if mode == "" {
		mode = s.effectiveAdjMode()
	}
	for _, cand := range symbolLookupOrder(symbol) {
		bars, adjFlags, err := s.queryDailyExact(ctx, mkt, cand, startDate, endDate, lim)
		if err != nil {
			return nil, err
		}
		if len(bars) > 0 {
			if mode != AdjNone && hasUnadjustedRows(adjFlags) {
				pf, sf := s.queryAdjBoth(ctx, mkt, cand, startDate, endDate, mode)
				bars = ApplyAdjFactorsSafe(bars, adjFlags, pf, sf, mode)
			}
			return bars, nil
		}
	}
	return []Bar{}, nil
}

func (s *SQLStore) queryDailyExact(ctx context.Context, market, symbol, startDate, endDate string, limit int) ([]Bar, []bool, error) {
	query := fmt.Sprintf(`SELECT %s FROM market_price_history_daily
WHERE symbol=? AND market=? AND trade_date>=? AND trade_date<=?
ORDER BY trade_date`, dailySelectWithSourceCols)
	args := []interface{}{symbol, market, startDate, endDate}
	if limit > 0 {
		query = fmt.Sprintf(`SELECT %s FROM (
SELECT %s FROM market_price_history_daily
WHERE symbol=? AND market=? AND trade_date>=? AND trade_date<=?
ORDER BY trade_date DESC
LIMIT ?
) t ORDER BY trade_date`, dailySelectCols+", src_col", dailySelectCols+", IFNULL(source,'') AS src_col")
		args = append(args, limit)
	}
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		if limit > 0 {
			query = fmt.Sprintf(`SELECT %s FROM (
SELECT %s FROM market_price_history_daily
WHERE symbol=? AND market=? AND trade_date>=? AND trade_date<=?
ORDER BY trade_date DESC
LIMIT ?
) t ORDER BY trade_date`, dailySelectColsLegacy+`, src_col`, dailySelectColsLegacy+`, IFNULL(source,'') AS src_col`)
		} else {
			query = fmt.Sprintf(`SELECT %s FROM market_price_history_daily
WHERE symbol=? AND market=? AND trade_date>=? AND trade_date<=?
ORDER BY trade_date`, dailySelectWithSourceLegacy)
		}
		rows, err = s.DB.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	return scanDailyRowsWithSource(rows)
}

func (s *SQLStore) QueryMinute(ctx context.Context, market, symbol, start, stop string, limit *int) ([]Bar, error) {
	if s == nil || s.DB == nil {
		return []Bar{}, nil
	}
	from, to, ok := resolveRange(start, stop, nowBeijing())
	if !ok {
		return []Bar{}, nil
	}
	mkt := normalizeMarket(market)
	startAt := formatMinuteSQL(from)
	stopAt := formatMinuteSQL(to)
	lim := clampLimit(limit)
	for _, cand := range symbolLookupOrder(symbol) {
		bars, err := s.queryMinuteExact(ctx, mkt, cand, startAt, stopAt, lim)
		if err != nil {
			return nil, err
		}
		if len(bars) > 0 {
			return bars, nil
		}
	}
	return []Bar{}, nil
}

func minuteExactSQL(limit int, legacy bool) string {
	fmtCols := minuteSelectFormatted
	rawCols := minuteSelectCols
	if legacy {
		fmtCols = minuteSelectFormattedLegacy
		rawCols = minuteSelectColsLegacy
	}
	if limit > 0 {
		return fmt.Sprintf(`SELECT %s FROM (
SELECT %s FROM market_price_history_minute
WHERE symbol=? AND market=? AND bar_time>=? AND bar_time<=?
ORDER BY bar_time DESC
LIMIT ?
) t ORDER BY bar_time`, fmtCols, rawCols)
	}
	return fmt.Sprintf(`SELECT %s FROM market_price_history_minute
WHERE symbol=? AND market=? AND bar_time>=? AND bar_time<=?
ORDER BY bar_time`, fmtCols)
}

func (s *SQLStore) queryMinuteExact(ctx context.Context, market, symbol, startAt, stopAt string, limit int) ([]Bar, error) {
	args := []interface{}{symbol, market, startAt, stopAt}
	if limit > 0 {
		args = append(args, limit)
	}
	if s.minuteTurnoverMissing.Load() {
		rows, err := s.DB.QueryContext(ctx, minuteExactSQL(limit, true), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanMinuteRows(rows)
	}
	rows, err := s.DB.QueryContext(ctx, minuteExactSQL(limit, false), args...)
	if err != nil {
		if !isMySQLUnknownColumnErr(err) {
			return nil, err
		}
		rows, err = s.DB.QueryContext(ctx, minuteExactSQL(limit, true), args...)
		if err != nil {
			return nil, err
		}
		s.minuteTurnoverMissing.Store(true)
	}
	defer rows.Close()
	return scanMinuteRows(rows)
}

func (s *SQLStore) QueryDailyMany(ctx context.Context, market string, symbols []string, start string, limit int) (map[string][]Bar, error) {
	out := map[string][]Bar{}
	safe := sanitizeSymbols(symbols)
	if len(safe) == 0 {
		return out, nil
	}
	if limit <= 0 {
		limit = 320
	}
	const chunk = 30
	for i := 0; i < len(safe); i += chunk {
		end := i + chunk
		if end > len(safe) {
			end = len(safe)
		}
		part, err := s.queryDailyChunk(ctx, market, safe[i:end], start, limit)
		if err != nil {
			return nil, err
		}
		for sym, bars := range part {
			out[sym] = bars
		}
	}
	return out, nil
}

func (s *SQLStore) queryDailyChunk(ctx context.Context, market string, symbols []string, start string, limit int) (map[string][]Bar, error) {
	out := map[string][]Bar{}
	if s == nil || s.DB == nil || len(symbols) == 0 {
		return out, nil
	}
	from, to, ok := resolveRange(start, "now()", nowBeijing())
	if !ok {
		return out, nil
	}
	mkt := normalizeMarket(market)
	startDate := formatDailyDate(from)
	endDate := formatDailyDate(to)
	lim := clampLimit(&limit)

	// Expand alias lookup candidates for all symbols into a single batch IN query
	// to eliminate the N+1 query storm while preserving exact lookup priority.
	candSet := map[string]struct{}{}
	cands := make([]string, 0, len(symbols)*2)
	lookupBySym := make(map[string][]string, len(symbols))
	for _, sym := range symbols {
		order := symbolLookupOrder(sym)
		lookupBySym[sym] = order
		for _, cand := range order {
			if _, exists := candSet[cand]; !exists {
				candSet[cand] = struct{}{}
				cands = append(cands, cand)
			}
		}
	}
	if len(cands) == 0 {
		return out, nil
	}

	query, args := dailyBatchLimitedSQL(mkt, cands, startDate, endDate, lim)
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		query, args = dailyBatchLimitedSQLLegacy(mkt, cands, startDate, endDate, lim)
		rows, err = s.DB.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byCand := map[string][]Bar{}
	byCandAdj := map[string][]bool{}
	cols, _ := rows.Columns()
	hasTurnover := len(cols) >= 9
	for rows.Next() {
		var sym, src string
		var raw interface{}
		var open, high, low, close, volume, turnover sql.NullFloat64
		var scanErr error
		if hasTurnover {
			scanErr = rows.Scan(&sym, &raw, &open, &high, &low, &close, &volume, &turnover, &src)
		} else {
			scanErr = rows.Scan(&sym, &raw, &open, &high, &low, &close, &volume, &src)
		}
		if scanErr != nil {
			return nil, scanErr
		}
		byCand[sym] = append(byCand[sym], nullBarWithTurnover(coerceDate(raw), open, high, low, close, volume, turnover))
		byCandAdj[sym] = append(byCandAdj[sym], strings.Contains(src, "|"))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	flagsBySym := make(map[string][]bool, len(symbols))
	var needAdjSyms []string
	mode := s.effectiveAdjMode()
	for _, sym := range symbols {
		for _, cand := range lookupBySym[sym] {
			bars := byCand[cand]
			if len(bars) == 0 {
				continue
			}
			flags := byCandAdj[cand]
			if lim > 0 && len(bars) > lim {
				cut := len(bars) - lim
				bars = bars[cut:]
				flags = flags[cut:]
			}
			out[sym] = bars
			flagsBySym[sym] = flags
			if mode != AdjNone && hasUnadjustedRows(flags) {
				needAdjSyms = append(needAdjSyms, sym)
			}
			break
		}
	}
	if len(needAdjSyms) > 0 && mode != AdjNone {
		pfMap, sfMap := s.queryAdjManyBoth(ctx, mkt, needAdjSyms, startDate, endDate, mode)
		for _, sym := range needAdjSyms {
			if len(pfMap[sym]) > 0 || len(sfMap[sym]) > 0 {
				out[sym] = ApplyAdjFactorsSafe(out[sym], flagsBySym[sym], pfMap[sym], sfMap[sym], mode)
			}
		}
	}
	return out, nil
}

func dailyBatchSQL(market string, candidates []string, startDate, endDate string) (string, []interface{}) {
	ph := make([]string, len(candidates))
	args := make([]interface{}, 0, len(candidates)+3)
	args = append(args, market)
	for i, c := range candidates {
		ph[i] = "?"
		args = append(args, c)
	}
	args = append(args, startDate, endDate)
	query := fmt.Sprintf(`SELECT symbol, %s FROM market_price_history_daily
WHERE market=? AND symbol IN (%s) AND trade_date>=? AND trade_date<=?
ORDER BY symbol, trade_date`, dailySelectWithSourceCols, strings.Join(ph, ","))
	return query, args
}

func dailyBatchSQLLegacy(market string, candidates []string, startDate, endDate string) (string, []interface{}) {
	ph := make([]string, len(candidates))
	args := make([]interface{}, 0, len(candidates)+3)
	args = append(args, market)
	for i, c := range candidates {
		ph[i] = "?"
		args = append(args, c)
	}
	args = append(args, startDate, endDate)
	return fmt.Sprintf(`SELECT symbol, %s FROM market_price_history_daily
WHERE market=? AND symbol IN (%s) AND trade_date>=? AND trade_date<=?
ORDER BY symbol, trade_date`, dailySelectWithSourceLegacy, strings.Join(ph, ",")), args
}

func dailyBatchLimitedSQL(market string, candidates []string, startDate, endDate string, limit int) (string, []interface{}) {
	if limit <= 0 {
		return dailyBatchSQL(market, candidates, startDate, endDate)
	}
	ph := make([]string, len(candidates))
	args := make([]interface{}, 0, len(candidates)+4)
	args = append(args, market)
	for i, c := range candidates {
		ph[i] = "?"
		args = append(args, c)
	}
	args = append(args, startDate, endDate, limit)
	query := fmt.Sprintf(`SELECT symbol, %s FROM (
SELECT symbol, %s, ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY trade_date DESC) AS rn
FROM market_price_history_daily
WHERE market=? AND symbol IN (%s) AND trade_date>=? AND trade_date<=?
) t WHERE rn <= ?
ORDER BY symbol, trade_date`, dailySelectCols+", src_col", dailySelectCols+", IFNULL(source,'') AS src_col", strings.Join(ph, ","))
	return query, args
}

func dailyBatchLimitedSQLLegacy(market string, candidates []string, startDate, endDate string, limit int) (string, []interface{}) {
	if limit <= 0 {
		return dailyBatchSQLLegacy(market, candidates, startDate, endDate)
	}
	ph := make([]string, len(candidates))
	args := make([]interface{}, 0, len(candidates)+4)
	args = append(args, market)
	for i, c := range candidates {
		ph[i] = "?"
		args = append(args, c)
	}
	args = append(args, startDate, endDate, limit)
	return fmt.Sprintf(`SELECT symbol, %s FROM (
SELECT symbol, %s, ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY trade_date DESC) AS rn
FROM market_price_history_daily
WHERE market=? AND symbol IN (%s) AND trade_date>=? AND trade_date<=?
) t WHERE rn <= ?
ORDER BY symbol, trade_date`, dailySelectColsLegacy+`, src_col`, dailySelectColsLegacy+`, IFNULL(source,'') AS src_col`, strings.Join(ph, ",")), args
}

func (s *SQLStore) LatestDailyDate(ctx context.Context, market, symbol string) (string, error) {
	if s == nil || s.DB == nil {
		return "", nil
	}
	mkt := normalizeMarket(market)
	for _, cand := range symbolLookupOrder(symbol) {
		var tradeDate string
		err := s.DB.QueryRowContext(ctx, `
SELECT trade_date FROM market_price_history_daily
WHERE symbol=? AND market=?
ORDER BY trade_date DESC LIMIT 1`, cand, mkt).Scan(&tradeDate)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return "", err
		}
		if len(tradeDate) >= 10 {
			return tradeDate[:10], nil
		}
		if tradeDate != "" {
			return tradeDate, nil
		}
	}
	return "", nil
}

func scanDailyRowsWithSource(rows *sql.Rows) ([]Bar, []bool, error) {
	out := make([]Bar, 0)
	adjFlags := make([]bool, 0)
	cols, _ := rows.Columns()
	hasTurnover := len(cols) >= 8
	for rows.Next() {
		var raw interface{}
		var open, high, low, close, volume, turnover sql.NullFloat64
		var src string
		var err error
		if hasTurnover {
			err = rows.Scan(&raw, &open, &high, &low, &close, &volume, &turnover, &src)
		} else {
			err = rows.Scan(&raw, &open, &high, &low, &close, &volume, &src)
		}
		if err != nil {
			return nil, nil, err
		}
		tradeDate := coerceDate(raw)
		out = append(out, nullBarWithTurnover(tradeDate, open, high, low, close, volume, turnover))
		adjFlags = append(adjFlags, strings.Contains(src, "|"))
	}
	return out, adjFlags, rows.Err()
}

func scanMinuteRows(rows *sql.Rows) ([]Bar, error) {
	out := make([]Bar, 0)
	cols, _ := rows.Columns()
	hasTurnover := len(cols) >= 7
	for rows.Next() {
		var raw interface{}
		var open, high, low, close, volume, turnover sql.NullFloat64
		var err error
		if hasTurnover {
			err = rows.Scan(&raw, &open, &high, &low, &close, &volume, &turnover)
		} else {
			err = rows.Scan(&raw, &open, &high, &low, &close, &volume)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, nullBarWithTurnover(coerceMinute(raw), open, high, low, close, volume, turnover))
	}
	return out, rows.Err()
}

func coerceDate(v interface{}) string {
	switch t := v.(type) {
	case time.Time:
		return formatDailyDate(t)
	case []byte:
		s := strings.TrimSpace(string(t))
		if len(s) >= 10 {
			return s[:10]
		}
		return s
	case string:
		s := strings.TrimSpace(t)
		if len(s) >= 10 {
			return s[:10]
		}
		return s
	default:
		return ""
	}
}

func coerceMinute(v interface{}) string {
	switch t := v.(type) {
	case time.Time:
		return formatMinuteDate(t)
	case []byte:
		if parsed, ok := parseBound(string(t), nowBeijing()); ok {
			return formatMinuteDate(parsed)
		}
		s := strings.TrimSpace(string(t))
		if len(s) >= 16 {
			return s[:16]
		}
		return s
	case string:
		if parsed, ok := parseBound(t, nowBeijing()); ok {
			return formatMinuteDate(parsed)
		}
		s := strings.TrimSpace(t)
		if len(s) >= 16 {
			return s[:16]
		}
		return s
	default:
		return ""
	}
}

func nullBarWithTurnover(date string, open, high, low, close, volume, turnover sql.NullFloat64) Bar {
	b := Bar{Date: date}
	if open.Valid {
		b.Open = &open.Float64
	}
	if high.Valid {
		b.High = &high.Float64
	}
	if low.Valid {
		b.Low = &low.Float64
	}
	if close.Valid {
		b.Close = &close.Float64
	}
	if volume.Valid {
		b.Volume = &volume.Float64
	}
	if turnover.Valid {
		b.Turnover = &turnover.Float64
	}
	return b
}

func dailyPageSQL(market, since string, pageSize, offset int) (string, []interface{}) {
	var b strings.Builder
	b.WriteString(`SELECT symbol, market, trade_date, open_price, high_price, low_price, close_price, volume
FROM market_price_history_daily WHERE market=?`)
	args := []interface{}{normalizeMarket(market)}
	if since != "" {
		b.WriteString(` AND trade_date>=?`)
		args = append(args, since)
	}
	b.WriteString(` ORDER BY trade_date, symbol LIMIT ? OFFSET ?`)
	args = append(args, pageSize, offset)
	return b.String(), args
}

// dailyPageKeysetSQL uses (trade_date, symbol) keyset pagination to avoid
// O(N^2) deep OFFSET scans on market_price_history_daily.
func dailyPageKeysetSQL(market, since, afterDate, afterSymbol string, pageSize int) (string, []interface{}) {
	var b strings.Builder
	b.WriteString(`SELECT symbol, market, trade_date, open_price, high_price, low_price, close_price, volume
FROM market_price_history_daily WHERE market=?`)
	args := []interface{}{normalizeMarket(market)}
	if since != "" {
		b.WriteString(` AND trade_date>=?`)
		args = append(args, since)
	}
	if afterDate != "" {
		b.WriteString(` AND (trade_date > ? OR (trade_date = ? AND symbol > ?))`)
		args = append(args, afterDate, afterDate, afterSymbol)
	}
	b.WriteString(` ORDER BY trade_date, symbol LIMIT ?`)
	args = append(args, pageSize)
	return b.String(), args
}
