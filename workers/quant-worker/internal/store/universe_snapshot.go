package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func nowBeijing() time.Time {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return time.Now().In(loc)
}

// SaveUniverseSnapshot persists today's target universe snapshot idempotently (Q1),
// building historical point-in-time constituent records for survivorship-bias-free factor QC.
// If the optional quant_universe_snapshot table has not been migrated yet, it degrades silently.
func SaveUniverseSnapshot(ctx context.Context, db *sql.DB, market, asOfDate string, insts []quantfactor.Instrument) {
	if db == nil || len(insts) == 0 {
		return
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	asOfDate = strings.TrimSpace(asOfDate)
	if len(asOfDate) > 10 {
		asOfDate = asOfDate[:10]
	}
	if asOfDate == "" {
		asOfDate = nowBeijing().Format("2006-01-02")
	}
	for _, inst := range insts {
		if mkt != "" && !strings.EqualFold(inst.Market, mkt) {
			continue
		}
		_, err := db.ExecContext(ctx, `
INSERT INTO quant_universe_snapshot (as_of_date, market, symbol, symbol_name, category, active, create_time)
VALUES (?, ?, ?, ?, ?, 1, NOW())
ON DUPLICATE KEY UPDATE
  symbol_name=VALUES(symbol_name), category=VALUES(category), active=1`,
			asOfDate, strings.ToUpper(inst.Market), inst.Symbol, inst.Name, inst.Category)
		if err != nil {
			// 兼容未执行 DDL 迁移的旧环境（ER_NO_SUCH_TABLE 1146 等），不阻塞因子扫描/QC 主链路。
			return
		}
	}
}

// LoadPointInTimeUniverse loads the recorded universe snapshot on or most recently before asOfDate (Q1).
// Falls back to quantfactor.UniverseForMarket when no snapshot records exist yet.
func LoadPointInTimeUniverse(ctx context.Context, db *sql.DB, market, asOfDate string) []quantfactor.Instrument {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if db == nil {
		return quantfactor.UniverseForMarket(mkt)
	}
	asOfDate = strings.TrimSpace(asOfDate)
	if len(asOfDate) > 10 {
		asOfDate = asOfDate[:10]
	}
	if asOfDate == "" {
		asOfDate = nowBeijing().Format("2006-01-02")
	}
	rows, err := db.QueryContext(ctx, `
SELECT symbol, symbol_name, market, category
FROM quant_universe_snapshot
WHERE market = ? AND active = 1
  AND as_of_date = (
    SELECT MAX(as_of_date) FROM quant_universe_snapshot WHERE market = ? AND as_of_date <= ? AND active = 1
  )
ORDER BY symbol`, mkt, mkt, asOfDate)
	if err != nil {
		return quantfactor.UniverseForMarket(mkt)
	}
	defer rows.Close()
	var out []quantfactor.Instrument
	for rows.Next() {
		var inst quantfactor.Instrument
		if err := rows.Scan(&inst.Symbol, &inst.Name, &inst.Market, &inst.Category); err == nil && inst.Symbol != "" {
			out = append(out, inst)
		}
	}
	if len(out) == 0 {
		return quantfactor.UniverseForMarket(mkt)
	}
	return out
}

// LoadUniverseActiveMask aligns recorded universe membership with panel dates.
func LoadUniverseActiveMask(ctx context.Context, db *sql.DB, market string, dates, symbols []string) [][]bool {
	mask := make([][]bool, len(dates))
	for i := range dates {
		mask[i] = make([]bool, len(symbols))
		for j := range symbols {
			mask[i][j] = true
		}
	}
	if db == nil || len(dates) == 0 || len(symbols) == 0 {
		return mask
	}
	args := []any{strings.ToUpper(strings.TrimSpace(market)), dates[len(dates)-1]}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	rows, err := db.QueryContext(ctx, `SELECT as_of_date, symbol, active FROM quant_universe_snapshot
WHERE market = ? AND as_of_date <= ? AND symbol IN (`+strings.TrimSuffix(strings.Repeat("?,", len(symbols)), ",")+`)
ORDER BY as_of_date ASC, symbol ASC`, args...)
	if err != nil {
		return mask
	}
	defer rows.Close()
	type event struct {
		date, symbol string
		active       bool
	}
	events := make([]event, 0)
	for rows.Next() {
		var e event
		if rows.Scan(&e.date, &e.symbol, &e.active) == nil {
			events = append(events, e)
		}
	}
	if len(events) == 0 {
		return mask
	}
	state, known := map[string]bool{}, map[string]bool{}
	lastSnapshotDate := ""
	idx := 0
	for i, dt := range dates {
		for idx < len(events) && events[idx].date <= dt {
			if events[idx].date != lastSnapshotDate {
				for _, sym := range symbols {
					state[sym], known[sym] = false, true
				}
				lastSnapshotDate = events[idx].date
			}
			state[events[idx].symbol] = events[idx].active
			idx++
		}
		mask[i] = make([]bool, len(symbols))
		for j, sym := range symbols {
			mask[i][j] = known[sym] && state[sym]
		}
	}
	return mask
}
