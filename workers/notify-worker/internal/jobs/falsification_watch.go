package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

type fwP5WatchItem struct {
	itemID, pickID             int64
	market, symbol, factorJSON string
	pickDate                   string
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

func fwP5Falsified(factor string, closePrice, ma20 float64, highRisk bool) (bool, string) {
	if highRisk {
		return true, "近24小时出现未撤销高危舆情事件"
	}
	var data map[string]interface{}
	if json.Unmarshal([]byte(factor), &data) != nil {
		return false, ""
	}
	if stop := floatFrom(data["atrStopLoss"]); stop > 0 && closePrice > 0 && closePrice <= stop {
		return true, fmt.Sprintf("收盘价 %.4f 触及 ATR 止损 %.4f", closePrice, stop)
	}
	triggers, _ := data["falsificationTriggers"].([]interface{})
	for _, raw := range triggers {
		trigger, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		metric := strings.ToLower(strings.TrimSpace(stringFrom(trigger["metric"])))
		var value float64
		switch metric {
		case "price", "close", "close_price":
			if closePrice <= 0 {
				continue
			}
			value = closePrice
		case "ma20":
			if ma20 <= 0 {
				continue
			}
			value = ma20
		case "price_vs_ma20":
			if ma20 <= 0 || closePrice <= 0 {
				continue
			}
			threshold := floatFrom(trigger["threshold"])
			if threshold >= 0.95 && threshold <= 1.05 {
				value = closePrice / ma20
			} else {
				value = (closePrice - ma20) / ma20
			}
		case "high_risk_event", "highrisk":
			if highRisk {
				return true, "触发高危舆情反证条件"
			}
			continue
		default:
			continue
		}
		threshold := floatFrom(trigger["threshold"])
		op := stringFrom(trigger["op"])
		if fwP5Compare(value, op, threshold) {
			return true, fmt.Sprintf("反证条件 %s %s %.4f (当前 %.4f)", metric, op, threshold, value)
		}
	}
	return false, ""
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
		var closePrice sql.NullFloat64
		priceErr := s.db.QueryRowContext(ctx, "SELECT close_price FROM market_price_history_daily WHERE market=? AND symbol=? ORDER BY trade_date DESC LIMIT 1", it.market, it.symbol).Scan(&closePrice)
		if priceErr != nil && priceErr != sql.ErrNoRows {
			if debateMissingSchema(priceErr) {
				continue
			}
			return nil, priceErr
		}
		var ma20 sql.NullFloat64
		maErr := s.db.QueryRowContext(ctx, "SELECT AVG(close_price) FROM (SELECT close_price FROM market_price_history_daily WHERE market=? AND symbol=? AND close_price>0 ORDER BY trade_date DESC LIMIT 20) p", it.market, it.symbol).Scan(&ma20)
		if maErr != nil && maErr != sql.ErrNoRows {
			if debateMissingSchema(maErr) {
				continue
			}
			return nil, maErr
		}
		var highRisk int
		seErr := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sentiment_entity_impact WHERE market=? AND symbol=? AND high_risk=1 AND revoked=0 AND event_time>=UTC_TIMESTAMP()-INTERVAL 24 HOUR)", it.market, it.symbol).Scan(&highRisk)
		if seErr != nil && debateMissingSchema(seErr) {
			highRisk = 0
		} else if seErr != nil {
			return nil, seErr
		}
		isTriggered, reason := fwP5Falsified(it.factorJSON, closePrice.Float64, ma20.Float64, highRisk == 1)
		triggerVal := 0
		var reasonArg interface{}
		if isTriggered {
			triggerVal, reasonArg = 1, reason
			triggered++
		} else {
			watching++
		}
		metric := "watch"
		threshold := sql.NullFloat64{}
		actual := sql.NullFloat64{}
		op := "watch"
		var factor map[string]interface{}
		if json.Unmarshal([]byte(it.factorJSON), &factor) == nil {
			if stop := floatFrom(factor["atrStopLoss"]); stop > 0 {
				metric, threshold, actual, op = "atrStopLoss", sql.NullFloat64{Float64: stop, Valid: true}, sql.NullFloat64{Float64: closePrice.Float64, Valid: closePrice.Valid}, "<="
			}
			if triggers, ok := factor["falsificationTriggers"].([]interface{}); ok && len(triggers) > 0 {
				if trigger, ok := triggers[0].(map[string]interface{}); ok {
					metric = stringFrom(trigger["metric"])
					op = stringFrom(trigger["op"])
					threshold = sql.NullFloat64{Float64: floatFrom(trigger["threshold"]), Valid: true}
				}
			}
		}
		if closePrice.Valid {
			actual = closePrice
		}
		switch strings.ToLower(strings.TrimSpace(metric)) {
		case "ma20":
			actual = sql.NullFloat64{Float64: ma20.Float64, Valid: ma20.Valid && ma20.Float64 > 0}
		case "price_vs_ma20":
			if ma20.Valid && ma20.Float64 > 0 && closePrice.Valid && closePrice.Float64 > 0 {
				value := (closePrice.Float64 - ma20.Float64) / ma20.Float64
				if threshold.Valid && threshold.Float64 >= 0.95 && threshold.Float64 <= 1.05 {
					value = closePrice.Float64 / ma20.Float64
				}
				actual = sql.NullFloat64{Float64: value, Valid: true}
			}
		}
		if highRisk == 1 {
			metric, op, threshold, actual = "high_risk_event", "=", sql.NullFloat64{Float64: 1, Valid: true}, sql.NullFloat64{Float64: 1, Valid: true}
		}
		_, writeErr := s.db.ExecContext(ctx, fwP5InsertSQL, it.pickID, it.market, it.symbol, it.pickDate, time.Now().UTC().Format("2006-01-02"), metric, op, threshold, actual, triggerVal, reasonArg, time.Now().UTC())
		if writeErr != nil {
			if fwP5MissingTable(writeErr) {
				return map[string]interface{}{"skipped": true, "reason": "market_stock_pick_falsification table unavailable"}, nil
			}
			return nil, writeErr
		}
	}
	return map[string]interface{}{"ok": true, "scanned": len(items), "triggered": triggered, "watching": watching}, nil
}
