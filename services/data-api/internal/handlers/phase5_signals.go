package handlers

import (
	"log/slog"
	"net/http"
	"strings"
)

func phase5Rows(r *http.Request, s *Server, query string, args ...interface{}) ([]map[string]interface{}, bool, error) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		return []map[string]interface{}{}, false, nil
	}
	rows, err := algoRows(r, s.DB.SQL(), query, args...)
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			return []map[string]interface{}{}, true, nil
		}
		slog.Error("phase5 signal query failed", "path", r.URL.Path, "err", err)
		return nil, false, err
	}
	normalizePhase5Rows(rows)
	return rows, false, nil
}

func normalizePhase5Rows(rows []map[string]interface{}) {
	for _, row := range rows {
		for key, value := range row {
			camel := phase5CamelKey(key)
			if camel != key {
				delete(row, key)
				row[camel] = value
			}
		}
		if value, ok := row["triggered"]; ok {
			row["triggered"] = asBool(value)
		}
	}
}

func phase5CamelKey(key string) string {
	var out strings.Builder
	upper := false
	for _, r := range key {
		if r == '_' {
			upper = true
			continue
		}
		if upper {
			if r >= 'a' && r <= 'z' {
				r -= 'a' - 'A'
			}
			upper = false
		}
		out.WriteRune(r)
	}
	return out.String()
}

func phase5Market(raw string) string {
	return algoMarket(raw)
}

func appendWhereClause(base string, conds []string) string {
	if len(conds) == 0 {
		return base
	}
	return base + " WHERE " + strings.Join(conds, " AND ")
}

func (s *Server) MarketSmartMoney(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 30), 1, 200)

	conds := make([]string, 0, 2)
	args := make([]interface{}, 0, 3)
	if m != "" {
		conds = append(conds, "market = ?")
		args = append(args, m)
	}
	if sym != "" {
		conds = append(conds, "symbol = ?")
		args = append(args, sym)
	}
	args = append(args, limit)
	query := appendWhereClause(`SELECT id, market, symbol, DATE_FORMAT(trade_date,'%Y-%m-%d') AS trade_date, insider_buy_count_30d, insider_buy_usd_30d, insider_sell_count_30d, southbound_hold_pct, southbound_chg_5d, southbound_chg_20d, short_sell_ratio, lhb_inst_net_buy, margin_balance_chg_5d, smart_money_score, detail_json, update_time FROM market_smart_money_daily`, conds) + ` ORDER BY trade_date DESC LIMIT ?`

	rows, degraded, err := phase5Rows(r, s, query, args...)
	if err != nil {
		algoInternalError(w, "聪明资金信号查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func (s *Server) MarketMicrostructure(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 30), 1, 200)

	conds := make([]string, 0, 2)
	args := make([]interface{}, 0, 3)
	if m != "" {
		conds = append(conds, "market = ?")
		args = append(args, m)
	}
	if sym != "" {
		conds = append(conds, "symbol = ?")
		args = append(args, sym)
	}
	args = append(args, limit)
	query := appendWhereClause(`SELECT id, market, symbol, DATE_FORMAT(trade_date,'%Y-%m-%d') AS trade_date, open30_ret, close30_ret, open_close_div, vwap_dev_pct, vwap_support_ratio, realized_jump_vol, vol_concentration_hhi, micro_score, bar_count, update_time FROM market_microstructure_daily`, conds) + ` ORDER BY trade_date DESC LIMIT ?`

	rows, degraded, err := phase5Rows(r, s, query, args...)
	if err != nil {
		algoInternalError(w, "微观结构信号查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func (s *Server) MarketMacroCalendar(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m := phase5Market(q.Get("market"))
	days := clampInt(intQuery(q.Get("days"), 14), 1, 365)
	limit := clampInt(intQuery(q.Get("limit"), 100), 1, 200)
	highOnly := parseBoolQuery(q.Get("highImpactOnly"))

	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		algoInternalError(w, "宏观日历数据库未初始化")
		return
	}

	// 1. 列表查询窗口：CURDATE() 至 +days 天（裁剪 [1,365]）
	listConds := []string{"event_date BETWEEN CURDATE() AND DATE_ADD(CURDATE(), INTERVAL ? DAY)"}
	listArgs := []interface{}{days}
	if m != "" {
		listConds = append(listConds, "market IN (?, 'ALL')")
		listArgs = append(listArgs, m)
	}
	if highOnly {
		listConds = append(listConds, "impact_level = 'high'")
	}
	listArgs = append(listArgs, limit)
	listQuery := appendWhereClause(`SELECT id, event_key, market, DATE_FORMAT(event_date,'%Y-%m-%d') AS event_date, event_time_utc, event_type, title, impact_level, expected_val, actual_val, source, update_time FROM market_macro_event`, listConds) + ` ORDER BY event_date ASC, id ASC LIMIT ?`

	rows, err := algoRows(r, s.DB.SQL(), listQuery, listArgs...)
	if err != nil {
		if algoMissingTable(err) {
			SuccessDegraded(w, map[string]interface{}{
				"market": m, "days": days, "limit": limit, "highImpactOnly": highOnly,
				"defenseActive": false, "degraded": true, "items": []map[string]interface{}{},
			})
			return
		}
		slog.Error("macro calendar list query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "宏观日历查询失败")
		return
	}
	normalizePhase5Rows(rows)

	// 2. 防御判定窗口：独立查询 ±1 天内高影响事件（不受 days / limit / highImpactOnly 影响）
	defConds := []string{
		"event_date BETWEEN DATE_SUB(CURDATE(), INTERVAL 1 DAY) AND DATE_ADD(CURDATE(), INTERVAL 1 DAY)",
		"impact_level = 'high'",
	}
	defArgs := []interface{}{}
	if m != "" {
		defConds = append(defConds, "market IN (?, 'ALL')")
		defArgs = append(defArgs, m)
	}
	defQuery := appendWhereClause(`SELECT 1 AS hit FROM market_macro_event`, defConds) + ` LIMIT 1`
	defRows, derr := algoRows(r, s.DB.SQL(), defQuery, defArgs...)
	if derr != nil {
		if algoMissingTable(derr) {
			SuccessDegraded(w, map[string]interface{}{
				"market": m, "days": days, "limit": limit, "highImpactOnly": highOnly,
				"defenseActive": false, "degraded": true, "items": rows,
			})
			return
		}
		slog.Error("macro calendar defense check failed", "path", r.URL.Path, "err", derr)
		algoInternalError(w, "宏观防御状态查询失败")
		return
	}
	defenseActive := len(defRows) > 0

	Success(w, map[string]interface{}{
		"market": m, "days": days, "limit": limit, "highImpactOnly": highOnly,
		"defenseActive": defenseActive, "degraded": false, "items": rows,
	})
}

func (s *Server) MarketPickFalsification(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 50), 1, 200)
	days := intQuery(q.Get("days"), 0)
	if days < 0 {
		days = 0
	} else if days > 365 {
		days = 365
	}
	onlyTriggered := parseBoolQuery(q.Get("onlyTriggered"))

	conds := make([]string, 0, 4)
	args := make([]interface{}, 0, 5)
	if m != "" {
		conds = append(conds, "market = ?")
		args = append(args, m)
	}
	if sym != "" {
		conds = append(conds, "symbol = ?")
		args = append(args, sym)
	}
	if days > 0 {
		conds = append(conds, "check_date >= DATE_SUB(CURDATE(), INTERVAL ? DAY)")
		args = append(args, days)
	}
	if onlyTriggered {
		conds = append(conds, "triggered = 1")
	}
	args = append(args, limit)
	query := appendWhereClause(`SELECT id, pick_id, item_id, market, symbol, DATE_FORMAT(pick_date,'%Y-%m-%d') AS pick_date, DATE_FORMAT(check_date,'%Y-%m-%d') AS check_date, trigger_metric, trigger_op, trigger_threshold, actual_value, triggered, status, reason, alerted, update_time FROM market_stock_pick_falsification`, conds) + ` ORDER BY update_time DESC LIMIT ?`

	rows, degraded, err := phase5Rows(r, s, query, args...)
	if err != nil {
		algoInternalError(w, "选股反证记录查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func (s *Server) MarketFilingDiff(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 30), 1, 200)

	conds := make([]string, 0, 2)
	args := make([]interface{}, 0, 3)
	if m != "" {
		conds = append(conds, "market = ?")
		args = append(args, m)
	}
	if sym != "" {
		conds = append(conds, "symbol = ?")
		args = append(args, sym)
	}
	args = append(args, limit)
	query := appendWhereClause(`SELECT id, market, symbol, DATE_FORMAT(period_end,'%Y-%m-%d') AS period_end, DATE_FORMAT(prev_period_end,'%Y-%m-%d') AS prev_period_end, form_type, DATE_FORMAT(filed_date,'%Y-%m-%d') AS filed_date, cosine_similarity, text_change_score, risk_tone_delta, summary, update_time FROM research_filing_diff`, conds) + ` ORDER BY update_time DESC LIMIT ?`

	rows, degraded, err := phase5Rows(r, s, query, args...)
	if err != nil {
		algoInternalError(w, "财报文本差异查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}
