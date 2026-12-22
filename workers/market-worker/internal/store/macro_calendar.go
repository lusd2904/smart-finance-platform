package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type macroEvent struct{ market, date, kind, name string }

func builtinMacroEvents() []macroEvent {
	events := []macroEvent{
		{"US", "2026-01-28", "fomc", "FOMC rate decision"}, {"US", "2026-03-18", "fomc", "FOMC rate decision"}, {"US", "2026-04-29", "fomc", "FOMC rate decision"}, {"US", "2026-06-17", "fomc", "FOMC rate decision"}, {"US", "2026-07-29", "fomc", "FOMC rate decision"}, {"US", "2026-09-16", "fomc", "FOMC rate decision"}, {"US", "2026-10-28", "fomc", "FOMC rate decision"}, {"US", "2026-12-09", "fomc", "FOMC rate decision"},
		{"US", "2027-01-27", "fomc", "FOMC rate decision"}, {"US", "2027-03-17", "fomc", "FOMC rate decision"}, {"US", "2027-04-28", "fomc", "FOMC rate decision"}, {"US", "2027-06-16", "fomc", "FOMC rate decision"}, {"US", "2027-07-28", "fomc", "FOMC rate decision"}, {"US", "2027-09-22", "fomc", "FOMC rate decision"}, {"US", "2027-11-03", "fomc", "FOMC rate decision"}, {"US", "2027-12-15", "fomc", "FOMC rate decision"},
	}
	// CPI and payroll dates are planning approximations; the agencies publish exact release schedules separately.
	for year := 2026; year <= 2027; year++ {
		for month := time.January; month <= time.December; month++ {
			first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
			payroll := first.AddDate(0, 0, (5-int(first.Weekday())+7)%7+7)
			cpi := first.AddDate(0, 0, 11)
			events = append(events, macroEvent{"US", payroll.Format("2006-01-02"), "nonfarm", "Employment Situation (approximate)"}, macroEvent{"US", cpi.Format("2006-01-02"), "cpi", "CPI release (approximate)"})
			last := first.AddDate(0, 1, -1)
			events = append(events, macroEvent{"CN", time.Date(year, month, 20, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), "lpr", "Loan prime rate (approximate monthly date)"}, macroEvent{"CN", last.Format("2006-01-02"), "pmi", "Manufacturing PMI (approximate month-end date)"})
		}
	}
	return events
}

func (s *Service) SyncMacroCalendar(ctx context.Context) (map[string]interface{}, error) {
	if s.db == nil {
		return map[string]interface{}{"skipped": true}, nil
	}
	count := 0
	for _, event := range builtinMacroEvents() {
		key := fmt.Sprintf("builtin:%s:%s:%s", event.market, event.kind, event.date)
		_, err := s.db.ExecContext(ctx, "INSERT INTO market_macro_event (event_key, market, event_date, event_type, title, impact_level, source) VALUES (?, ?, ?, ?, ?, 'high', 'builtin_calendar') ON DUPLICATE KEY UPDATE event_type=VALUES(event_type), title=VALUES(title), impact_level=VALUES(impact_level), source=VALUES(source)", key, event.market, event.date, event.kind, event.name)
		if err != nil {
			if isMissingTable(err) {
				return map[string]interface{}{"skipped": true, "reason": "market_macro_event missing"}, nil
			}
			return nil, err
		}
		count++
	}
	return map[string]interface{}{"upserted": count}, nil
}

func ActiveMacroDefense(ctx context.Context, db *sql.DB, market, tradeDate string) (bool, []string, error) {
	if db == nil {
		return false, nil, nil
	}
	date, err := time.Parse("2006-01-02", tradeDate)
	if err != nil {
		return false, nil, fmt.Errorf("invalid trade date: %w", err)
	}
	rows, err := db.QueryContext(ctx, "SELECT title FROM market_macro_event WHERE market=? AND impact_level='high' AND event_date >= ? AND event_date <= ?", strings.ToUpper(market), date.AddDate(0, 0, -1), date.AddDate(0, 0, 1))
	if err != nil {
		if isMissingTable(err) {
			return false, nil, nil
		}
		return false, nil, err
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, nil, err
		}
		events = append(events, name)
	}
	if err := rows.Err(); err != nil {
		return false, nil, err
	}
	return len(events) > 0, events, nil
}
