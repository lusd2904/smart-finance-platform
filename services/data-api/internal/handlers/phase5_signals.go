package handlers

import (
	"log/slog"
	"net/http"
	"strings"
)

func phase5Rows(r *http.Request, s *Server, query string, args ...interface{}) []map[string]interface{} {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		return []map[string]interface{}{}
	}
	rows, err := algoRows(r, s.DB.SQL(), query, args...)
	if err != nil {
		if !algoMissingTable(err) && !algoUnknownColumn(err) {
			slog.Error("phase5 signal query failed", "path", r.URL.Path, "err", err)
		}
		return []map[string]interface{}{}
	}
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
	return rows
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

func (s *Server) MarketSmartMoney(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 30), 1, 200)
	rows := phase5Rows(r, s, `SELECT * FROM market_smart_money_daily WHERE (?='' OR market=?) AND (?='' OR UPPER(symbol)=?) ORDER BY trade_date DESC LIMIT ?`, m, m, sym, sym, limit)
	Success(w, rows)
}

func (s *Server) MarketMicrostructure(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 30), 1, 200)
	rows := phase5Rows(r, s, `SELECT * FROM market_microstructure_daily WHERE (?='' OR market=?) AND (?='' OR UPPER(symbol)=?) ORDER BY trade_date DESC LIMIT ?`, m, m, sym, sym, limit)
	Success(w, rows)
}

func (s *Server) MarketMacroCalendar(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m := phase5Market(q.Get("market"))
	days := clampInt(intQuery(q.Get("days"), 14), 1, 90)
	limit := clampInt(intQuery(q.Get("limit"), 100), 1, 200)
	highOnly := 0
	if parseBoolQuery(q.Get("highImpactOnly")) {
		highOnly = 1
	}
	rows := phase5Rows(r, s, `SELECT * FROM market_macro_event WHERE (?='' OR market=?) AND event_date BETWEEN DATE_SUB(CURDATE(), INTERVAL 1 DAY) AND DATE_ADD(CURDATE(), INTERVAL 1 DAY) AND (?=0 OR LOWER(impact_level)='high') ORDER BY event_date ASC LIMIT ?`, m, m, highOnly, limit)
	defenseActive := false
	for _, row := range rows {
		if impact, ok := row["impactLevel"].(string); ok && strings.EqualFold(strings.TrimSpace(impact), "high") {
			defenseActive = true
			break
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	Success(w, map[string]interface{}{"market": m, "days": days, "limit": limit, "highImpactOnly": highOnly == 1, "defenseActive": defenseActive, "items": rows})
}

func (s *Server) MarketPickFalsification(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 50), 1, 200)
	days := intQuery(q.Get("days"), 0)
	if days < 0 {
		days = 0
	}
	onlyTriggered := 0
	if parseBoolQuery(q.Get("onlyTriggered")) {
		onlyTriggered = 1
	}
	rows := phase5Rows(r, s, `SELECT * FROM market_stock_pick_falsification WHERE (?='' OR market=?) AND (?='' OR UPPER(symbol)=?) AND (?=0 OR check_date >= DATE_SUB(CURDATE(), INTERVAL ? DAY)) AND (?=0 OR triggered=1) ORDER BY update_time DESC LIMIT ?`, m, m, sym, sym, days, days, onlyTriggered, limit)
	Success(w, rows)
}

func (s *Server) MarketFilingDiff(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, sym := phase5Market(q.Get("market")), strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 30), 1, 200)
	rows := phase5Rows(r, s, `SELECT * FROM research_filing_diff WHERE (?='' OR market=?) AND (?='' OR UPPER(symbol)=?) ORDER BY update_time DESC LIMIT ?`, m, m, sym, sym, limit)
	Success(w, rows)
}
