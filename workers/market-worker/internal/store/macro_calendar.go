package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type macroEvent struct {
	market      string
	date        string
	kind        string
	name        string
	impactLevel string
	source      string
}

// nonfarmReleaseDate returns the first Friday of (year, month), rolling forward
// to the next non-holiday US trading day when the first Friday falls on a US
// market holiday (e.g. Good Friday, Independence Day observed, New Year's Day).
func nonfarmReleaseDate(year int, month time.Month) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	offset := (int(time.Friday) - int(first.Weekday()) + 7) % 7
	payroll := first.AddDate(0, 0, offset)
	for payroll.Weekday() == time.Saturday || payroll.Weekday() == time.Sunday || isMarketHoliday("US", payroll) {
		payroll = payroll.AddDate(0, 0, 1)
	}
	return payroll
}

func builtinMacroEvents() []macroEvent {
	fomcDates := []string{
		"2026-01-28", "2026-03-18", "2026-04-29", "2026-06-17",
		"2026-07-29", "2026-09-16", "2026-10-28", "2026-12-09",
		"2027-01-27", "2027-03-17", "2027-04-28", "2027-06-16",
		"2027-07-28", "2027-09-22", "2027-11-03", "2027-12-15",
	}
	events := make([]macroEvent, 0, len(fomcDates)*2+24*7)
	// Official Federal Reserve FOMC schedule: high impact for both US and HK (HKD peg / HKMA base rate).
	for _, d := range fomcDates {
		events = append(events,
			macroEvent{market: "US", date: d, kind: "fomc", name: "FOMC rate decision", impactLevel: "high", source: "builtin_official"},
			macroEvent{market: "HK", date: d, kind: "fomc", name: "FOMC rate decision (HKMA linked)", impactLevel: "high", source: "builtin_official"},
		)
	}
	// Approximate planning dates: tagged medium + builtin_approximate so unverified estimates
	// never falsely trigger high-impact macro defense halts.
	for year := 2026; year <= 2027; year++ {
		for month := time.January; month <= time.December; month++ {
			first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
			payroll := nonfarmReleaseDate(year, month)
			cpi := first.AddDate(0, 0, 11)
			lpr := time.Date(year, month, 20, 0, 0, 0, 0, time.UTC)
			last := first.AddDate(0, 1, -1)

			payrollStr := payroll.Format("2006-01-02")
			cpiStr := cpi.Format("2006-01-02")
			lprStr := lpr.Format("2006-01-02")
			pmiStr := last.Format("2006-01-02")

			events = append(events,
				macroEvent{market: "US", date: payrollStr, kind: "nonfarm", name: "Employment Situation (approximate)", impactLevel: "medium", source: "builtin_approximate"},
				macroEvent{market: "US", date: cpiStr, kind: "cpi", name: "US CPI release (approximate)", impactLevel: "medium", source: "builtin_approximate"},
				macroEvent{market: "CN", date: lprStr, kind: "lpr", name: "China LPR fixing (approximate)", impactLevel: "medium", source: "builtin_approximate"},
				macroEvent{market: "CN", date: pmiStr, kind: "pmi", name: "China Manufacturing PMI (approximate)", impactLevel: "medium", source: "builtin_approximate"},
				// HK is driven by both US inflation/rates and China macro releases.
				macroEvent{market: "HK", date: cpiStr, kind: "us_cpi", name: "US CPI release (HK linked, approximate)", impactLevel: "medium", source: "builtin_approximate"},
				macroEvent{market: "HK", date: lprStr, kind: "cn_lpr", name: "China LPR fixing (HK linked, approximate)", impactLevel: "medium", source: "builtin_approximate"},
				macroEvent{market: "HK", date: pmiStr, kind: "cn_pmi", name: "China Manufacturing PMI (HK linked, approximate)", impactLevel: "medium", source: "builtin_approximate"},
			)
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
		_, err := s.db.ExecContext(ctx,
			"INSERT INTO market_macro_event (event_key, market, event_date, event_type, title, impact_level, source) VALUES (?, ?, ?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE event_type=VALUES(event_type), title=VALUES(title), impact_level=VALUES(impact_level), source=VALUES(source)",
			key, event.market, event.date, event.kind, event.name, event.impactLevel, event.source,
		)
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
	rows, err := db.QueryContext(ctx, "SELECT title FROM market_macro_event WHERE (market=? OR market='ALL') AND impact_level='high' AND event_date >= ? AND event_date <= ?", strings.ToUpper(market), date.AddDate(0, 0, -1), date.AddDate(0, 0, 1))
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
