package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

const closeLookbackDays = 7

type top50MissingRow struct {
	id        int64
	market    string
	tradeDate string
	symbol    string
}

func parseISODateInput(value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) < len("2006-01-02") {
		return "", fmt.Errorf("expected YYYY-MM-DD")
	}
	value = value[:len("2006-01-02")]
	parsed, err := time.Parse("2006-01-02", value)
	if err != nil {
		return "", err
	}
	return parsed.Format("2006-01-02"), nil
}

// BackfillTop50Last fills null/zero last on market_top50_snapshot from market_price_history_daily.close_price.
func (s *Service) BackfillTop50Last(ctx context.Context, market string, startDate, endDate string, dryRun bool) (map[string]interface{}, error) {
	start, err := parseISODateInput(startDate)
	if err != nil {
		return nil, fmt.Errorf("invalid start_date: %w", err)
	}
	end, err := parseISODateInput(endDate)
	if err != nil {
		return nil, fmt.Errorf("invalid end_date: %w", err)
	}
	if start > end {
		return nil, fmt.Errorf("start_date %s must be <= end_date %s", start, end)
	}

	market = strings.ToUpper(strings.TrimSpace(market))
	query := `
SELECT id, market, trade_date, symbol
FROM market_top50_snapshot
WHERE trade_date >= ? AND trade_date <= ?
  AND (last IS NULL OR last = 0)`
	args := []any{start, end}
	if market != "" && market != "ALL" {
		query += ` AND market = ?`
		args = append(args, market)
	}
	query += ` ORDER BY trade_date, rank_no`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	pending := make([]top50MissingRow, 0)
	byDate := make(map[string][]top50MissingRow)
	for rows.Next() {
		var r top50MissingRow
		if err := rows.Scan(&r.id, &r.market, &r.tradeDate, &r.symbol); err != nil {
			return nil, err
		}
		pending = append(pending, r)
		key := strings.ToUpper(strings.TrimSpace(r.market)) + "|" + r.tradeDate
		byDate[key] = append(byDate[key], r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	patched := 0
	stillMissing := 0
	keys := make([]string, 0, len(byDate))
	for key := range byDate {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		dayRows := byDate[key]
		tradeDate := dayRows[0].tradeDate
		mkt := dayRows[0].market
		closes, err := s.closeOnTradeDate(ctx, dayRows, tradeDate, mkt)
		if err != nil {
			return nil, err
		}
		updates := make([]top50MissingRow, 0, len(dayRows))
		values := make([]float64, 0, len(dayRows))
		for _, r := range dayRows {
			last, ok := closes[strings.ToUpper(strings.TrimSpace(r.symbol))]
			if !ok || last <= 0 {
				stillMissing++
				continue
			}
			patched++
			if dryRun {
				continue
			}
			updates = append(updates, r)
			values = append(values, last)
		}
		if !dryRun && len(updates) > 0 {
			var q strings.Builder
			q.WriteString("UPDATE market_top50_snapshot SET last = CASE id ")
			args := make([]any, 0, len(updates)*2+2)
			for i, r := range updates {
				q.WriteString("WHEN ? THEN ? ")
				args = append(args, r.id, values[i])
			}
			q.WriteString("END WHERE market=? AND trade_date=? AND id IN (")
			args = append(args, updates[0].market, tradeDate)
			for i, r := range updates {
				if i > 0 {
					q.WriteByte(',')
				}
				q.WriteByte('?')
				args = append(args, r.id)
			}
			q.WriteByte(')')
			if _, err := s.db.ExecContext(ctx, q.String(), args...); err != nil {
				return nil, fmt.Errorf("patch %s %s: %w", updates[0].market, tradeDate, err)
			}
		}
	}

	return map[string]interface{}{
		"startDate":    start,
		"endDate":      end,
		"market":       market,
		"dryRun":       dryRun,
		"scanned":      len(pending),
		"patched":      patched,
		"stillMissing": stillMissing,
	}, nil
}

func (s *Service) closeOnTradeDate(ctx context.Context, dayRows []top50MissingRow, tradeDate, market string) (map[string]float64, error) {
	if len(dayRows) == 0 {
		return map[string]float64{}, nil
	}
	requested := make([]string, 0, len(dayRows))
	aliases := make([]string, 0)
	seen := map[string]struct{}{}
	for _, r := range dayRows {
		sym := strings.TrimSpace(r.symbol)
		if sym == "" {
			continue
		}
		requested = append(requested, sym)
		mkt := market
		if mkt == "" {
			mkt = r.market
		}
		for _, alias := range priceSymbolAliases(sym, mkt) {
			if _, ok := seen[alias]; ok {
				continue
			}
			seen[alias] = struct{}{}
			aliases = append(aliases, alias)
		}
	}
	if len(aliases) == 0 {
		return map[string]float64{}, nil
	}
	lookbackStart := tradeDate
	if parsed, err := time.Parse("2006-01-02", tradeDate); err == nil {
		lookbackStart = parsed.AddDate(0, 0, -closeLookbackDays).Format("2006-01-02")
	}
	placeholders := make([]string, len(aliases))
	args := make([]any, 0, len(aliases)+2)
	args = append(args, lookbackStart, tradeDate)
	for i, alias := range aliases {
		placeholders[i] = "?"
		args = append(args, alias)
	}
	q := fmt.Sprintf(`
SELECT symbol, close_price FROM market_price_history_daily
WHERE market = ? AND trade_date >= ? AND trade_date <= ? AND symbol IN (%s)
ORDER BY trade_date DESC`, strings.Join(placeholders, ","))
	args = append([]any{market}, args...)
	dbRows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer dbRows.Close()
	found := make(map[string]float64)
	for dbRows.Next() {
		var symbol string
		var closePrice *float64
		if err := dbRows.Scan(&symbol, &closePrice); err != nil {
			return nil, err
		}
		key := strings.ToUpper(strings.TrimSpace(symbol))
		if _, exists := found[key]; exists || closePrice == nil || *closePrice <= 0 {
			continue
		}
		found[key] = *closePrice
	}
	if err := dbRows.Err(); err != nil {
		return nil, err
	}
	return mapClosesByAlias(requested, found, market), nil
}
