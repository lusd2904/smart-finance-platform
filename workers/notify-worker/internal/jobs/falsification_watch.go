package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
)

type fwP5WatchItem struct {
	itemID, pickID             int64
	market, symbol, factorJSON string
	pickDate                   string
}

type fwP5TriggerEval struct {
	Triggered bool
	Metric    string
	Op        string
	Threshold sql.NullFloat64
	Actual    sql.NullFloat64
	Reason    string
}

const fwP5InsertSQL = "INSERT INTO market_stock_pick_falsification (pick_id,market,symbol,pick_date,check_date,trigger_metric,trigger_op,trigger_threshold,actual_value,triggered,reason,update_time) VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE pick_date=VALUES(pick_date),check_date=VALUES(check_date),trigger_op=VALUES(trigger_op),trigger_threshold=VALUES(trigger_threshold),actual_value=VALUES(actual_value),triggered=VALUES(triggered),reason=VALUES(reason),update_time=VALUES(update_time)"

func fwP5MissingTable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "1146") || strings.Contains(message, "table doesn't exist") || strings.Contains(message, "table does not exist")
}

func fwP5Compare(value float64, op string, threshold float64) bool {
	switch strings.TrimSpace(strings.ToLower(op)) {
	case "<", "lt":
		return value < threshold
	case "<=", "lte":
		return value <= threshold
	case ">", "gt":
		return value > threshold
	case ">=", "gte":
		return value >= threshold
	case "=", "==", "eq":
		return math.Abs(value-threshold) < 1e-9
	default:
		return false
	}
}

func fwP5MetricActual(metric string, threshold float64, closePrice, ma20 sql.NullFloat64) (sql.NullFloat64, bool) {
	switch strings.ToLower(strings.TrimSpace(metric)) {
	case "price", "close", "close_price":
		if closePrice.Valid && closePrice.Float64 > 0 {
			return sql.NullFloat64{Float64: closePrice.Float64, Valid: true}, true
		}
	case "ma20":
		if ma20.Valid && ma20.Float64 > 0 {
			return sql.NullFloat64{Float64: ma20.Float64, Valid: true}, true
		}
	case "price_vs_ma20":
		if ma20.Valid && ma20.Float64 > 0 && closePrice.Valid && closePrice.Float64 > 0 {
			value := (closePrice.Float64 - ma20.Float64) / ma20.Float64
			if threshold >= 0.95 && threshold <= 1.05 {
				value = closePrice.Float64 / ma20.Float64
			}
			return sql.NullFloat64{Float64: value, Valid: true}, true
		}
	}
	return sql.NullFloat64{}, false
}

// fwP5Evaluate evaluates all falsification rules and returns the exact matched trigger
// metadata (metric, op, threshold, actual, reason) when triggered, or the primary watched
// rule metadata when still watching.
func fwP5Evaluate(factor string, closePrice, ma20 sql.NullFloat64, highRisk bool) fwP5TriggerEval {
	if highRisk {
		return fwP5TriggerEval{
			Triggered: true,
			Metric:    "high_risk_event",
			Op:        "=",
			Threshold: sql.NullFloat64{Float64: 1, Valid: true},
			Actual:    sql.NullFloat64{Float64: 1, Valid: true},
			Reason:    "近24小时出现未撤销高危舆情事件",
		}
	}
	fallback := fwP5TriggerEval{
		Metric: "watch",
		Op:     "watch",
		Actual: closePrice,
	}
	var data map[string]interface{}
	if json.Unmarshal([]byte(factor), &data) != nil {
		return fallback
	}
	if stop := floatFrom(data["atrStopLoss"]); stop > 0 {
		fallback = fwP5TriggerEval{
			Metric:    "atrStopLoss",
			Op:        "<=",
			Threshold: sql.NullFloat64{Float64: stop, Valid: true},
			Actual:    sql.NullFloat64{Float64: closePrice.Float64, Valid: closePrice.Valid && closePrice.Float64 > 0},
		}
		if closePrice.Valid && closePrice.Float64 > 0 && closePrice.Float64 <= stop {
			fallback.Triggered = true
			fallback.Reason = fmt.Sprintf("收盘价 %.4f 触及 ATR 止损 %.4f", closePrice.Float64, stop)
			return fallback
		}
	}
	triggers, _ := data["falsificationTriggers"].([]interface{})
	recordedDefault := false
	for _, raw := range triggers {
		trigger, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		metric := strings.ToLower(strings.TrimSpace(stringFrom(trigger["metric"])))
		op := strings.TrimSpace(stringFrom(trigger["op"]))
		threshold := floatFrom(trigger["threshold"])
		if metric == "high_risk_event" || metric == "highrisk" {
			if highRisk {
				return fwP5TriggerEval{
					Triggered: true,
					Metric:    "high_risk_event",
					Op:        "=",
					Threshold: sql.NullFloat64{Float64: 1, Valid: true},
					Actual:    sql.NullFloat64{Float64: 1, Valid: true},
					Reason:    "触发高危舆情反证条件",
				}
			}
			continue
		}
		actual, valid := fwP5MetricActual(metric, threshold, closePrice, ma20)
		if !recordedDefault && metric != "" {
			fallback = fwP5TriggerEval{
				Metric:    metric,
				Op:        op,
				Threshold: sql.NullFloat64{Float64: threshold, Valid: true},
				Actual:    actual,
			}
			recordedDefault = true
		}
		if !valid {
			continue
		}
		if fwP5Compare(actual.Float64, op, threshold) {
			return fwP5TriggerEval{
				Triggered: true,
				Metric:    metric,
				Op:        op,
				Threshold: sql.NullFloat64{Float64: threshold, Valid: true},
				Actual:    actual,
				Reason:    fmt.Sprintf("反证条件 %s %s %.4f (当前 %.4f)", metric, op, threshold, actual.Float64),
			}
		}
	}
	return fallback
}

func fwP5Falsified(factor string, closePrice, ma20 float64, highRisk bool) (bool, string) {
	eval := fwP5Evaluate(
		factor,
		sql.NullFloat64{Float64: closePrice, Valid: closePrice > 0},
		sql.NullFloat64{Float64: ma20, Valid: ma20 > 0},
		highRisk,
	)
	return eval.Triggered, eval.Reason
}

func fwP5SymbolAliases(market, symbol string) []string {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	aliases := symnorm.Aliases(sym, mkt)
	if len(aliases) == 0 && sym != "" {
		return []string{sym}
	}
	seen := make(map[string]bool, len(aliases)+1)
	out := make([]string, 0, len(aliases)+1)
	for _, a := range append([]string{sym}, aliases...) {
		a = strings.ToUpper(strings.TrimSpace(a))
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

func (s *Service) RunFalsificationWatch(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	if s == nil || s.db == nil {
		return map[string]interface{}{"skipped": true, "reason": "database unavailable"}, nil
	}
	market := strings.ToUpper(strings.TrimSpace(stringFrom(payload["market"])))
	query := "SELECT i.item_id,i.pick_id,i.market,i.symbol,IFNULL(i.factor_json,''),p.trade_date AS pick_date FROM market_stock_pick_item i JOIN market_stock_pick p ON p.pick_id=i.pick_id WHERE p.status IN ('ok','partial') AND p.trade_date IN (SELECT trade_date FROM (SELECT DISTINCT trade_date FROM market_stock_pick WHERE status IN ('ok','partial') ORDER BY trade_date DESC LIMIT 5) recent_dates)"
	args := []interface{}{}
	if market != "" {
		query += " AND i.market=?"
		args = append(args, market)
	}
	query += " ORDER BY p.trade_date DESC,i.pick_id DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		if fwP5MissingTable(err) {
			return map[string]interface{}{"skipped": true, "reason": "market_stock_pick tables unavailable"}, nil
		}
		return nil, err
	}
	items := make([]fwP5WatchItem, 0)
	for rows.Next() {
		var it fwP5WatchItem
		if scanErr := rows.Scan(&it.itemID, &it.pickID, &it.market, &it.symbol, &it.factorJSON, &it.pickDate); scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	triggered, watching := 0, 0
	for _, it := range items {
		mkt := strings.ToUpper(strings.TrimSpace(it.market))
		aliases := fwP5SymbolAliases(mkt, it.symbol)
		symArgs := make([]interface{}, 0, len(aliases)+1)
		symArgs = append(symArgs, mkt)
		for _, a := range aliases {
			symArgs = append(symArgs, a)
		}
		symPlaceholders := inPlaceholders(len(aliases))

		var closePrice sql.NullFloat64
		priceErr := s.db.QueryRowContext(ctx, "SELECT close_price FROM market_price_history_daily WHERE market=? AND symbol IN ("+symPlaceholders+") ORDER BY trade_date DESC LIMIT 1", symArgs...).Scan(&closePrice)
		if priceErr != nil && priceErr != sql.ErrNoRows {
			if debateMissingSchema(priceErr) {
				continue
			}
			return nil, priceErr
		}
		var ma20 sql.NullFloat64
		maErr := s.db.QueryRowContext(ctx, "SELECT AVG(close_price) FROM (SELECT close_price FROM market_price_history_daily WHERE market=? AND symbol IN ("+symPlaceholders+") AND close_price>0 ORDER BY trade_date DESC LIMIT 20) p", symArgs...).Scan(&ma20)
		if maErr != nil && maErr != sql.ErrNoRows {
			if debateMissingSchema(maErr) {
				continue
			}
			return nil, maErr
		}
		var highRisk int
		seErr := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sentiment_entity_impact WHERE market=? AND symbol IN ("+symPlaceholders+") AND high_risk=1 AND COALESCE(revoked,0)=0 AND event_time>=UTC_TIMESTAMP()-INTERVAL 24 HOUR)", symArgs...).Scan(&highRisk)
		if seErr != nil && debateMissingSchema(seErr) {
			highRisk = 0
		} else if seErr != nil {
			return nil, seErr
		}
		eval := fwP5Evaluate(it.factorJSON, closePrice, ma20, highRisk == 1)
		triggerVal := 0
		var reasonArg interface{}
		if eval.Triggered {
			triggerVal, reasonArg = 1, eval.Reason
			triggered++
		} else {
			watching++
		}
		nowUTC := time.Now().UTC()
		_, writeErr := s.db.ExecContext(ctx, fwP5InsertSQL, it.pickID, mkt, it.symbol, it.pickDate, nowUTC.Format("2006-01-02"), eval.Metric, eval.Op, eval.Threshold, eval.Actual, triggerVal, reasonArg, nowUTC)
		if writeErr != nil {
			if fwP5MissingTable(writeErr) {
				return map[string]interface{}{"skipped": true, "reason": "market_stock_pick_falsification table unavailable"}, nil
			}
			return nil, writeErr
		}
	}
	return map[string]interface{}{"ok": true, "scanned": len(items), "triggered": triggered, "watching": watching}, nil
}
