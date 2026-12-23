package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// ToolSmartMoneyMicrostructure returns the latest daily smart-money row and
// minute-level microstructure factors for one instrument. Missing Phase 5
// tables on older installations are represented by empty arrays.
func (s *Store) ToolSmartMoneyMicrostructure(ctx context.Context, symbol, market string) map[string]interface{} {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	mkt := s.inferStoreToolMarket(ctx, symbol, market)
	out := map[string]interface{}{"symbol": sym, "market": mkt, "smartMoney": []map[string]interface{}{}, "microstructure": []map[string]interface{}{}}
	if s == nil || s.db == nil || sym == "" {
		return out
	}
	if rows, err := s.db.QueryContext(ctx, `SELECT * FROM market_smart_money_daily WHERE UPPER(market)=? AND UPPER(symbol)=? ORDER BY trade_date DESC LIMIT 1`, mkt, sym); err == nil {
		items := scanToolRows(rows)
		out["smartMoney"] = items
	}
	if rows, err := s.db.QueryContext(ctx, `SELECT * FROM market_microstructure_daily WHERE UPPER(market)=? AND UPPER(symbol)=? ORDER BY trade_date DESC LIMIT 1`, mkt, sym); err == nil {
		out["microstructure"] = scanToolRows(rows)
	}
	return out
}

func (s *Store) ToolMacroRiskCalendar(ctx context.Context, market string, days int) map[string]interface{} {
	mkt := normalizeContextMarket(market)
	if days < 1 || days > 90 {
		days = 14
	}
	out := map[string]interface{}{"market": mkt, "days": days, "events": []map[string]interface{}{}}
	if s == nil || s.db == nil {
		return out
	}
	q := `SELECT * FROM market_macro_event WHERE event_date>=CURDATE() AND event_date<DATE_ADD(CURDATE(), INTERVAL ? DAY)`
	args := []interface{}{days}
	if mkt == "US" || mkt == "HK" || mkt == "CN" {
		q += ` AND UPPER(market)=?`
		args = append(args, mkt)
	}
	q += ` AND LOWER(impact_level)='high' ORDER BY event_date ASC`
	if rows, err := s.db.QueryContext(ctx, q, args...); err == nil {
		out["events"] = scanToolRows(rows)
	}
	return out
}

func (s *Store) ToolPickFalsificationAlerts(ctx context.Context, market string, onlyTriggered bool, limit int) map[string]interface{} {
	mkt := normalizeContextMarket(market)
	if limit < 1 || limit > 200 {
		limit = 50
	}
	out := map[string]interface{}{"market": mkt, "onlyTriggered": onlyTriggered, "alerts": []map[string]interface{}{}}
	if s == nil || s.db == nil {
		return out
	}
	q := `SELECT * FROM market_stock_pick_falsification WHERE (?='' OR UPPER(market)=?) AND (?=0 OR triggered=1) ORDER BY update_time DESC LIMIT ?`
	flag := 0
	if onlyTriggered {
		flag = 1
	}
	if rows, err := s.db.QueryContext(ctx, q, mkt, mkt, flag, limit); err == nil {
		out["alerts"] = scanToolRows(rows)
	}
	return out
}

func scanToolRows(rows *sql.Rows) []map[string]interface{} {
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return []map[string]interface{}{}
	}
	out := []map[string]interface{}{}
	for rows.Next() {
		values := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if rows.Scan(ptrs...) != nil {
			continue
		}
		item := make(map[string]interface{}, len(cols))
		for i, col := range cols {
			if value, ok := values[i].([]byte); ok {
				item[col] = string(value)
			} else {
				item[col] = values[i]
			}
		}
		out = append(out, item)
	}
	return out
}

func (s *Store) ToolEntityGraphImpact(ctx context.Context, symbol, market string) map[string]interface{} {
	sym, mkt := strings.ToUpper(strings.TrimSpace(symbol)), s.inferStoreToolMarket(ctx, symbol, market)
	out := map[string]interface{}{"symbol": sym, "market": mkt, "edges": []map[string]interface{}{}, "impacts": []map[string]interface{}{}}
	if s == nil || s.db == nil || sym == "" {
		return out
	}
	rows, err := s.db.QueryContext(ctx, "SELECT src_symbol,src_market,dst_symbol,dst_market,relation_type,weight,IFNULL(note,'') FROM symbol_entity_graph WHERE enabled='1' AND ((UPPER(src_symbol)=? AND UPPER(src_market)=?) OR (UPPER(dst_symbol)=? AND UPPER(dst_market)=?)) LIMIT 100", sym, mkt, sym, mkt)
	if err == nil {
		defer rows.Close()
		edges := []map[string]interface{}{}
		for rows.Next() {
			var a, b, am, bm, typ, note string
			var weight float64
			if rows.Scan(&a, &am, &b, &bm, &typ, &weight, &note) == nil {
				edges = append(edges, map[string]interface{}{"source": a, "sourceMarket": am, "target": b, "targetMarket": bm, "relation": typ, "weight": weight, "note": note})
			}
		}
		out["edges"] = edges
	}
	if impacts, err := s.queryToolImpacts(ctx, sym, mkt, 20, 168, false); err == nil {
		out["impacts"] = impacts
	}
	return out
}

func (s *Store) ToolEventClusters(ctx context.Context, market, eventType string, highRisk bool, hours, limit int) map[string]interface{} {
	out, _ := s.OpenEventClusters(ctx, market, eventType, highRisk, hours, limit)
	return out
}

// OpenEventClusters queries recent sentiment event clusters and surfaces DB errors
// so HTTP cache layers never cache empty fallback payloads on transient failures.
func (s *Store) OpenEventClusters(ctx context.Context, market, eventType string, highRisk bool, hours, limit int) (map[string]interface{}, error) {
	mkt := normalizeContextMarket(market)
	if hours < 1 || hours > 720 {
		hours = 72
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	out := map[string]interface{}{"market": mkt, "items": []map[string]interface{}{}}
	if s == nil || s.db == nil {
		return out, errors.New("store unavailable")
	}
	q := "SELECT c.cluster_id,c.event_type,c.rep_title,c.rep_source,c.sentiment,c.surprise,c.novelty,c.horizon_hours,c.news_count,c.source_count,c.last_seen_at FROM sentiment_event_cluster c WHERE c.last_seen_at>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL ? HOUR)"
	args := []interface{}{hours}
	if eventType != "" {
		q += " AND c.event_type=?"
		args = append(args, eventType)
	}
	if mkt == "US" || mkt == "HK" || mkt == "CN" {
		q += " AND EXISTS (SELECT 1 FROM sentiment_entity_impact i WHERE i.cluster_id=c.cluster_id AND UPPER(i.market)=? AND COALESCE(i.revoked,0)=0)"
		args = append(args, mkt)
	}
	if highRisk {
		q += " AND EXISTS (SELECT 1 FROM sentiment_entity_impact i WHERE i.cluster_id=c.cluster_id AND i.high_risk=1 AND COALESCE(i.revoked,0)=0)"
	}
	q += " ORDER BY c.last_seen_at DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		if !highRisk && eventType == "" && mkt != "US" && mkt != "HK" && mkt != "CN" && strings.Contains(strings.ToLower(err.Error()), "unknown column") {
			rows, err = s.db.QueryContext(ctx, "SELECT cluster_id,event_type,rep_title,rep_source,sentiment,surprise,novelty,horizon_hours,news_count,source_count,last_seen_at FROM sentiment_event_cluster WHERE last_seen_at>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL ? HOUR) ORDER BY last_seen_at DESC LIMIT ?", hours, limit)
		}
	}
	if err != nil {
		return out, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var id int64
		var typ, title, src string
		var sent, surp, nov, hor float64
		var nc, sc int
		var at sql.NullTime
		if scanErr := rows.Scan(&id, &typ, &title, &src, &sent, &surp, &nov, &hor, &nc, &sc, &at); scanErr != nil {
			return out, scanErr
		}
		items = append(items, map[string]interface{}{"clusterId": id, "eventType": typ, "title": title, "source": src, "sentiment": sent, "surprise": surp, "novelty": nov, "horizonHours": hor, "newsCount": nc, "sourceCount": sc, "lastSeenAt": at.Time})
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out["items"] = items
	return out, nil
}

func (s *Store) ToolMarketHeatAnomalies(ctx context.Context, market string, limit int) map[string]interface{} {
	mkt := normalizeContextMarket(market)
	if limit < 1 || limit > 60 {
		limit = 20
	}
	out := map[string]interface{}{"market": mkt, "items": []map[string]interface{}{}}
	if s == nil || s.db == nil {
		return out
	}
	q := "SELECT trade_date,heat_score,advance_count,decline_count,flat_count,index_change_pct,IFNULL(heat_summary,'') FROM market_heat_daily"
	args := []interface{}{}
	if mkt == "US" || mkt == "HK" || mkt == "CN" {
		q += " WHERE market=?"
		args = append(args, mkt)
	}
	q += " ORDER BY trade_date DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var day, summary string
		var heat, chg sql.NullFloat64
		var adv, dec, flat sql.NullInt64
		if rows.Scan(&day, &heat, &adv, &dec, &flat, &chg, &summary) == nil {
			anomaly := heat.Valid && (heat.Float64 >= 85 || heat.Float64 <= 15)
			if adv.Valid && dec.Valid && chg.Valid && adv.Int64 != dec.Int64 {
				anomaly = anomaly || (adv.Int64 > dec.Int64 && chg.Float64 < -1) || (dec.Int64 > adv.Int64 && chg.Float64 > 1)
			}
			items = append(items, map[string]interface{}{"tradeDate": day, "heatScore": heat.Float64, "advance": adv.Int64, "decline": dec.Int64, "flat": flat.Int64, "indexChangePct": chg.Float64, "summary": summary, "anomaly": anomaly})
		}
	}
	out["items"] = items
	return out
}

func (s *Store) ToolSymbolCorrDivergence(ctx context.Context, symbol, market string) map[string]interface{} {
	sym, mkt := strings.ToUpper(strings.TrimSpace(symbol)), s.inferStoreToolMarket(ctx, symbol, market)
	out := map[string]interface{}{"symbol": sym, "market": mkt, "relations": []map[string]interface{}{}, "impacts": []map[string]interface{}{}}
	if s == nil || s.db == nil || sym == "" {
		return out
	}
	rows, err := s.db.QueryContext(ctx, "SELECT src_symbol,src_market,dst_symbol,dst_market,relation_type,weight FROM symbol_entity_graph WHERE enabled='1' AND ((UPPER(src_symbol)=? AND UPPER(src_market)=?) OR (UPPER(dst_symbol)=? AND UPPER(dst_market)=?)) LIMIT 100", sym, mkt, sym, mkt)
	if err == nil {
		defer rows.Close()
		a := []map[string]interface{}{}
		for rows.Next() {
			var x, y, xm, ym, t string
			var w float64
			if rows.Scan(&x, &xm, &y, &ym, &t, &w) == nil {
				a = append(a, map[string]interface{}{"source": x, "sourceMarket": xm, "target": y, "targetMarket": ym, "relation": t, "weight": w})
			}
		}
		out["relations"] = a
	}
	if a, err := s.queryToolImpacts(ctx, sym, mkt, 20, 168, false); err == nil {
		out["impacts"] = a
	}
	if sentiment := querySymbolSentiment(ctx, s.db, sym, mkt, 30); sentiment != nil {
		out["symbolSentiment"] = sentiment
	}
	return out
}

func (s *Store) ToolModelEvalFactorQC(ctx context.Context, market string) map[string]interface{} {
	mkt := normalizeContextMarket(market)
	out := map[string]interface{}{"market": mkt, "modelEvaluations": []map[string]interface{}{}, "factorQC": []map[string]interface{}{}}
	if s == nil || s.db == nil {
		return out
	}
	q := "SELECT market,horizon,model_name,as_of,sample_days,sample_rows,rank_ic_mean,rank_ic_ir,sharpe,dsr,raw_brier,calibrated_brier,psi_status,gate_passed,gate_reason FROM algo_ml_model_eval"
	args := []interface{}{}
	if mkt == "US" || mkt == "HK" || mkt == "CN" {
		q += " WHERE market=?"
		args = append(args, mkt)
	}
	q += " ORDER BY as_of DESC LIMIT 20"
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err == nil {
		defer rows.Close()
		a := []map[string]interface{}{}
		for rows.Next() {
			var m, n, day, status string
			var reason sql.NullString
			var h, sd, sr int
			var ric, ir, sh, dsr, rb, cb sql.NullFloat64
			var gate int
			if rows.Scan(&m, &h, &n, &day, &sd, &sr, &ric, &ir, &sh, &dsr, &rb, &cb, &status, &gate, &reason) == nil {
				a = append(a, map[string]interface{}{"market": m, "horizon": h, "model": n, "asOf": day, "sampleDays": sd, "sampleRows": sr, "rankICMean": ric.Float64, "rankICIR": ir.Float64, "sharpe": sh.Float64, "dsr": dsr.Float64, "rawBrier": rb.Float64, "calibratedBrier": cb.Float64, "psiStatus": status, "gatePassed": gate == 1, "gateReason": reason.String})
			}
		}
		out["modelEvaluations"] = a
	}
	q = "SELECT factor_key,IFNULL(factor_label,''),market,horizon,ic_mean,ic_std,ir,spread,sample_dates,symbol_count,as_of FROM quant_factor_qc"
	args = nil
	if mkt == "US" || mkt == "HK" || mkt == "CN" {
		q += " WHERE market=?"
		args = append(args, mkt)
	}
	q += " ORDER BY create_time DESC LIMIT 100"
	rows, err = s.db.QueryContext(ctx, q, args...)
	if err == nil {
		defer rows.Close()
		a := []map[string]interface{}{}
		for rows.Next() {
			var key, label, m string
			var day sql.NullString
			var h, dates, count int
			var ic, std, ir, spread sql.NullFloat64
			if rows.Scan(&key, &label, &m, &h, &ic, &std, &ir, &spread, &dates, &count, &day) == nil {
				a = append(a, map[string]interface{}{"factorKey": key, "label": label, "market": m, "horizon": h, "icMean": ic.Float64, "icStd": std.Float64, "ir": ir.Float64, "spread": spread.Float64, "sampleDates": dates, "symbolCount": count, "asOf": day.String})
			}
		}
		out["factorQC"] = a
	}
	return out
}

func (s *Store) ToolSearchNewsFilings(ctx context.Context, query, source string, hours, limit int) map[string]interface{} {
	if hours < 1 || hours > 720 {
		hours = 168
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	out := map[string]interface{}{"query": query, "items": []map[string]interface{}{}}
	if s == nil || s.db == nil {
		return out
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return out
	}
	base := "SELECT news_id,COALESCE(source,''),COALESCE(title,''),COALESCE(content,''),COALESCE(url,''),COALESCE(pub_time,create_time) FROM sentiment_news WHERE COALESCE(skip_analysis,0)=0 AND COALESCE(pub_time,create_time)>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL ? HOUR)"
	args := []interface{}{hours}
	if strings.TrimSpace(source) != "" {
		base += " AND source=?"
		args = append(args, source)
	}
	rows, err := s.db.QueryContext(ctx, base+" AND MATCH(title) AGAINST (? IN BOOLEAN MODE) ORDER BY COALESCE(pub_time,create_time) DESC LIMIT ?", append(args, query, limit)...)
	if err != nil {
		pat := "%" + escapeContextLike(query) + "%"
		q := base + " AND (title LIKE ? OR content LIKE ?) ORDER BY COALESCE(pub_time,create_time) DESC LIMIT ?"
		args = append(args, pat, pat, limit)
		rows, err = s.db.QueryContext(ctx, q, args...)
	}
	if err != nil {
		return out
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var id int64
		var src, title, content, url string
		var at sql.NullTime
		if rows.Scan(&id, &src, &title, &content, &url, &at) == nil {
			items = append(items, map[string]interface{}{"newsId": id, "source": src, "title": title, "content": truncateToolText(content, 1000), "url": url, "pubTime": at.Time})
		}
	}
	out["items"] = items
	return out
}

func (s *Store) queryToolImpacts(ctx context.Context, symbol, market string, limit, hours int, highRisk bool) ([]map[string]interface{}, error) {
	q := "SELECT event_type,IFNULL(summary,''),sentiment,surprise,novelty,horizon_hours,high_risk,event_time FROM sentiment_entity_impact WHERE UPPER(symbol)=? AND UPPER(market)=? AND event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL ? HOUR) AND COALESCE(revoked,0)=0"
	args := []interface{}{symbol, market, hours}
	if highRisk {
		q += " AND high_risk=1"
	}
	q += " ORDER BY high_risk DESC,event_time DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unknown column") {
		q = strings.Replace(q, " AND COALESCE(revoked,0)=0", "", 1)
		rows, err = s.db.QueryContext(ctx, q, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var typ, sum string
		var sent, surp, nov, hor float64
		var risk int
		var at sql.NullTime
		if rows.Scan(&typ, &sum, &sent, &surp, &nov, &hor, &risk, &at) == nil {
			out = append(out, map[string]interface{}{"eventType": typ, "summary": sum, "sentiment": sent, "surprise": surp, "novelty": nov, "horizonHours": hor, "highRisk": risk == 1, "eventTime": at.Time})
		}
	}
	return out, rows.Err()
}

func (s *Store) ToolRecentImpacts(ctx context.Context, market string, hours, limit int) map[string]interface{} {
	out, _ := s.OpenRecentImpacts(ctx, market, hours, limit)
	return out
}

// OpenRecentImpacts queries recent entity impacts and returns DB errors rather
// than silently yielding empty results that callers could mistakenly cache.
func (s *Store) OpenRecentImpacts(ctx context.Context, market string, hours, limit int) (map[string]interface{}, error) {
	mkt := normalizeContextMarket(market)
	if hours < 1 || hours > 720 {
		hours = 72
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	out := map[string]interface{}{"market": mkt, "items": []map[string]interface{}{}}
	if s == nil || s.db == nil {
		return out, errors.New("store unavailable")
	}
	q := "SELECT symbol,market,event_type,IFNULL(summary,''),sentiment,surprise,high_risk,event_time FROM sentiment_entity_impact WHERE event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL ? HOUR) AND COALESCE(revoked,0)=0"
	args := []interface{}{hours}
	if mkt == "US" || mkt == "HK" || mkt == "CN" {
		q += " AND UPPER(market)=?"
		args = append(args, mkt)
	}
	q += " ORDER BY high_risk DESC,event_time DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unknown column") {
		q = strings.Replace(q, " AND COALESCE(revoked,0)=0", "", 1)
		rows, err = s.db.QueryContext(ctx, q, args...)
	}
	if err != nil {
		return out, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var sym, m, typ, summary string
		var sent, surp float64
		var risk int
		var at sql.NullTime
		if scanErr := rows.Scan(&sym, &m, &typ, &summary, &sent, &surp, &risk, &at); scanErr != nil {
			return out, scanErr
		}
		items = append(items, map[string]interface{}{"symbol": sym, "market": m, "eventType": typ, "summary": summary, "sentiment": sent, "surprise": surp, "highRisk": risk == 1, "eventTime": at.Time})
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out["items"] = items
	return out, nil
}

func truncateToolText(s string, max int) string {
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}
