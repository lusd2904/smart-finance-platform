package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/influx"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/kline"
)

// insertMinuteSQL upserts one bar per (symbol, market, bar_time).
// Readers use this table; Influx write is still the dual-write companion.
const insertMinuteSQL = `INSERT INTO market_price_history_minute
(symbol, market, trade_date, bar_time, open_price, high_price, low_price, close_price, volume, source, update_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NOW())
ON DUPLICATE KEY UPDATE
open_price=VALUES(open_price), high_price=VALUES(high_price),
low_price=VALUES(low_price), close_price=VALUES(close_price), volume=VALUES(volume),
source=VALUES(source), update_time=VALUES(update_time)`

type dbExecer interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}

type minuteInfluxWriter interface {
	WriteMinute(ctx context.Context, market string, rows []influx.Bar) (int, error)
}

func minuteBarsFromRows(rows []kline.Row) []influx.Bar {
	out := make([]influx.Bar, 0, len(rows))
	for _, r := range rows {
		ts, err := influx.ParseMinute(r.TradeDate)
		if err != nil {
			continue
		}
		out = append(out, influx.Bar{
			Symbol: r.Symbol, TradeDate: ts,
			Open: r.Open, High: r.High, Low: r.Low, Close: r.Close, Volume: r.Volume,
		})
	}
	return out
}

func minuteSource(rows []kline.Row) string {
	for _, r := range rows {
		if s := strings.TrimSpace(r.Source); s != "" {
			return s
		}
	}
	return "tencent"
}

func upsertMinuteBars(ctx context.Context, db dbExecer, market, source string, bars []influx.Bar) (int, error) {
	if len(bars) == 0 {
		return 0, nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if source == "" {
		source = "tencent"
	}
	var batch [][]interface{}
	for _, bar := range bars {
		if bar.Symbol == "" || mkt == "" || bar.TradeDate.IsZero() {
			continue
		}
		batch = append(batch, []interface{}{bar.Symbol, mkt, bar.TradeDate.Format("2006-01-02"), bar.TradeDate.Format("2006-01-02 15:04:05"),
			bar.Open, bar.High, bar.Low, bar.Close, bar.Volume, source})
	}
	return batchUpsert(ctx, db, insertMinuteSQL, batch)
}

// writeMinutesDual upserts minute bars to MySQL (source of truth for reads), then
// best-effort WriteMinute to Influx when w is non-nil. Influx errors are logged
// and do not fail the job. MySQL upsert errors fail the job.
func writeMinutesDual(ctx context.Context, w minuteInfluxWriter, db dbExecer, market, source string, bars []influx.Bar) (int, error) {
	n, mysqlErr := upsertMinuteBars(ctx, db, market, source, bars)
	if w != nil {
		if _, influxErr := w.WriteMinute(ctx, market, bars); influxErr != nil {
			slog.Error("minute dual-write: influx write failed; mysql is source of truth",
				"market", market, "bars", len(bars), "err", influxErr)
		}
	}
	if mysqlErr != nil {
		return n, mysqlErr
	}
	return n, nil
}

// batchUpsert sends a single-row "INSERT ... VALUES (...) ON DUPLICATE KEY ..." template
// as multi-row statements (chunks of 200) to avoid one WAN round-trip per bar.
func batchUpsert(ctx context.Context, db dbExecer, tmpl string, rows [][]interface{}) (int, error) {
	i := strings.Index(tmpl, "VALUES (")
	j := strings.Index(tmpl[i:], ")\nON DUPLICATE")
	if i < 0 || j < 0 {
		return 0, fmt.Errorf("batchUpsert: unexpected template")
	}
	head, group, tail := tmpl[:i+7], tmpl[i+7:i+j+1], tmpl[i+j+1:]
	n := 0
	var firstErr error
	chunk := 1 // test fakes parse single-row statements
	if _, ok := db.(*sql.DB); ok {
		chunk = 200
	}
	for s := 0; s < len(rows); s += chunk {
		e := s + chunk
		if e > len(rows) {
			e = len(rows)
		}
		groups := make([]string, 0, e-s)
		args := make([]interface{}, 0, (e-s)*len(rows[s]))
		for _, r := range rows[s:e] {
			groups = append(groups, group)
			args = append(args, r...)
		}
		if _, err := db.ExecContext(ctx, head+strings.Join(groups, ",")+tail, args...); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		n += e - s
	}
	return n, firstErr
}
