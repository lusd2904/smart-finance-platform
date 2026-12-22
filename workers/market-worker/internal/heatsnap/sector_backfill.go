package heatsnap

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// BackfillSectorDaily replays finalized snapshot dates in chronological order.
func BackfillSectorDaily(ctx context.Context, db *sql.DB, market string, days int) (map[string]interface{}, error) {
	if db == nil {
		return map[string]interface{}{"skipped": true, "reason": "database unavailable"}, nil
	}
	if days <= 0 {
		days = 65
	}
	market = strings.ToUpper(strings.TrimSpace(market))
	marketsToRun := []string{market}
	if market == "" || market == "ALL" {
		marketsToRun = []string{"US", "HK", "CN"}
	}
	result := map[string]interface{}{"markets": marketsToRun, "days": days, "dates": 0, "rows": 0}
	for _, mkt := range marketsToRun {
		if _, ok := markets[mkt]; !ok {
			return nil, fmt.Errorf("unsupported market %q", mkt)
		}
		dateRows, err := db.QueryContext(ctx, `SELECT trade_date FROM market_heat_snapshot_meta WHERE market=? AND is_final=1 ORDER BY trade_date DESC LIMIT ?`, mkt, days)
		if err != nil {
			if missingTable(err) {
				result["skipped"] = true
				result["reason"] = "market_heat_snapshot_meta or market_sector_daily missing"
				return result, nil
			}
			return nil, err
		}
		dates := make([]string, 0, days)
		for dateRows.Next() {
			var date string
			if err := dateRows.Scan(&date); err != nil {
				_ = dateRows.Close()
				return nil, err
			}
			dates = append(dates, date)
		}
		if err := dateRows.Err(); err != nil {
			_ = dateRows.Close()
			return nil, err
		}
		_ = dateRows.Close()
		dates = chronologicalDates(dates)
		for _, date := range dates {
			rows, err := loadSectorSnapshotRows(ctx, db, mkt, date)
			if err != nil {
				if missingTable(err) {
					result["skipped"] = true
					result["reason"] = "market_heat_snapshot or market_sector_daily missing"
					return result, nil
				}
				return nil, err
			}
			dailies := enrichSectorDailies(ctx, db, mkt, date, rows)
			if err := persistSectorDailies(ctx, db, mkt, date, dailies, true); err != nil {
				if missingTable(err) {
					result["skipped"] = true
					result["reason"] = "market_sector_daily missing"
					return result, nil
				}
				return nil, err
			}
			result["dates"] = result["dates"].(int) + 1
			result["rows"] = result["rows"].(int) + len(dailies)
		}
	}
	return result, nil
}

func chronologicalDates(descending []string) []string {
	out := append([]string(nil), descending...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func loadSectorSnapshotRows(ctx context.Context, db *sql.DB, market, date string) ([]*Row, error) {
	rows, err := db.QueryContext(ctx, `SELECT symbol,COALESCE(name,''),COALESCE(industry,''),COALESCE(last,0),COALESCE(prev_close,0),COALESCE(change_pct,0),COALESCE(turnover,0),COALESCE(volume,0),COALESCE(market_cap,0),COALESCE(limit_flag,0) FROM market_heat_snapshot WHERE market=? AND trade_date=? ORDER BY symbol`, market, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*Row, 0)
	for rows.Next() {
		r := &Row{}
		if err := rows.Scan(&r.Symbol, &r.Name, &r.Industry, &r.Last, &r.Prev, &r.ChangePct, &r.Turnover, &r.Volume, &r.MarketCap, &r.Limit); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func missingTable(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "doesn't exist") || strings.Contains(message, "does not exist") || strings.Contains(message, "no such table")
}
