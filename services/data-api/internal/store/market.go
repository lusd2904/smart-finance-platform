package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
)

type InstrumentQuery struct {
	Market   string
	Category string
	Enabled  string
	Keyword  string
}

func prefixArg(s string) string {
	return strings.TrimSpace(s) + "%"
}

func (d *DB) ListInstruments(ctx context.Context, q InstrumentQuery) ([]map[string]interface{}, error) {
	baseWhere := []string{"1=1"}
	baseArgs := []interface{}{}
	if q.Market != "" {
		baseWhere = append(baseWhere, "market = ?")
		baseArgs = append(baseArgs, strings.ToUpper(q.Market))
	}
	if q.Enabled != "" {
		baseWhere = append(baseWhere, "enabled = ?")
		baseArgs = append(baseArgs, q.Enabled)
	}
	if q.Category != "" {
		baseWhere = append(baseWhere, "category = ?")
		baseArgs = append(baseArgs, q.Category)
	} else if q.Keyword == "" {
		baseWhere = append(baseWhere, "category != 'listed'")
	}

	kw := strings.TrimSpace(q.Keyword)
	if kw != "" {
		// Prioritize indexed symbol prefix match to avoid full table scans.
		prefixWhere := append(append([]string{}, baseWhere...), "symbol LIKE ?")
		prefixArgs := append(append([]interface{}{}, baseArgs...), prefixArg(strings.ToUpper(kw)))
		out, err := d.queryInstruments(ctx, prefixWhere, prefixArgs, " LIMIT 200")
		if err != nil || len(out) > 0 {
			return out, err
		}
		fallbackWhere := append(append([]string{}, baseWhere...), "name LIKE ?")
		fallbackArgs := append(append([]interface{}{}, baseArgs...), likeArg(kw))
		return d.queryInstruments(ctx, fallbackWhere, fallbackArgs, " LIMIT 200")
	}
	return d.queryInstruments(ctx, baseWhere, baseArgs, " LIMIT 500")
}

func (d *DB) queryInstruments(ctx context.Context, where []string, args []interface{}, limit string) ([]map[string]interface{}, error) {
	query := fmt.Sprintf(`
SELECT instrument_id, symbol, name, market, category, enabled, create_time
FROM market_instrument WHERE %s ORDER BY category, symbol%s`, strings.Join(where, " AND "), limit)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var id int64
		var symbol, market, category, enabled string
		var name sql.NullString
		var createTime sql.NullTime
		if err := rows.Scan(&id, &symbol, &name, &market, &category, &enabled, &createTime); err != nil {
			return nil, err
		}
		out = append(out, map[string]interface{}{
			"instrumentId": id,
			"symbol":       symbol,
			"name":         nullStr(name),
			"market":       market,
			"category":     category,
			"enabled":      enabled,
			"createTime":   fmtTime(createTime),
		})
	}
	return out, rows.Err()
}

func (d *DB) InstrumentUniverse(ctx context.Context, market, enabled, keyword string, pageNum, pageSize int) (Page, map[string]int, error) {
	baseWhere := []string{"1=1"}
	baseArgs := []interface{}{}
	if market != "" {
		baseWhere = append(baseWhere, "market = ?")
		baseArgs = append(baseArgs, strings.ToUpper(market))
	}
	if enabled != "" {
		baseWhere = append(baseWhere, "enabled = ?")
		baseArgs = append(baseArgs, enabled)
	}
	where := append([]string{}, baseWhere...)
	args := append([]interface{}{}, baseArgs...)
	kw := strings.TrimSpace(keyword)
	if kw != "" {
		// Prioritize indexed symbol prefix search before falling back to name substring search.
		where = append(where, "symbol LIKE ?")
		args = append(args, prefixArg(strings.ToUpper(kw)))
	}
	w := strings.Join(where, " AND ")
	total, err := countQuery(ctx, d.sql, "SELECT COUNT(*) FROM market_instrument WHERE "+w, args...)
	if err != nil {
		return Page{}, nil, err
	}
	if kw != "" && total == 0 {
		where = append(append([]string{}, baseWhere...), "name LIKE ?")
		args = append(append([]interface{}{}, baseArgs...), likeArg(kw))
		w = strings.Join(where, " AND ")
		total, err = countQuery(ctx, d.sql, "SELECT COUNT(*) FROM market_instrument WHERE "+w, args...)
		if err != nil {
			return Page{}, nil, err
		}
	}
	page := paginate(pageNum, pageSize, total)
	offset := (page.PageNum - 1) * page.PageSize
	query := fmt.Sprintf(`
SELECT instrument_id, symbol, name, market, category, enabled, create_time
FROM market_instrument WHERE %s
ORDER BY category = 'listed', market, symbol LIMIT ? OFFSET ?`, w)
	args = append(args, page.PageSize, offset)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return Page{}, nil, err
	}
	defer rows.Close()
	page.Rows = []map[string]interface{}{}
	for rows.Next() {
		var id int64
		var symbol, marketVal, category, enabledVal string
		var name sql.NullString
		var createTime sql.NullTime
		if err := rows.Scan(&id, &symbol, &name, &marketVal, &category, &enabledVal, &createTime); err != nil {
			return Page{}, nil, err
		}
		page.Rows = append(page.Rows, map[string]interface{}{
			"instrumentId": id,
			"symbol":       symbol,
			"name":         nullStr(name),
			"market":       marketVal,
			"category":     category,
			"enabled":      enabledVal,
			"createTime":   fmtTime(createTime),
		})
	}
	counts, _ := d.instrumentMarketCounts(ctx, enabled)
	return page, counts, rows.Err()
}

func (d *DB) instrumentMarketCounts(ctx context.Context, enabled string) (map[string]int, error) {
	query := "SELECT market, COUNT(*) FROM market_instrument"
	args := []interface{}{}
	if enabled != "" {
		query += " WHERE enabled = ?"
		args = append(args, enabled)
	}
	query += " GROUP BY market"
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{"US": 0, "HK": 0, "CN": 0, "total": 0}
	for rows.Next() {
		var market string
		var n int
		if err := rows.Scan(&market, &n); err != nil {
			return counts, err
		}
		key := strings.ToUpper(market)
		if _, ok := counts[key]; ok {
			counts[key] = n
		}
		counts["total"] += n
	}
	return counts, rows.Err()
}

func (d *DB) ListFinanceBriefings(ctx context.Context, market, symbol string, limit int) ([]map[string]interface{}, error) {
	if limit < 1 {
		limit = 20
	}
	if limit > 60 {
		limit = 60
	}
	where := []string{"1=1"}
	args := []interface{}{}
	if market != "" {
		where = append(where, "market = ?")
		args = append(args, strings.ToUpper(market))
	}
	if symbol != "" {
		where = append(where, "(headline LIKE ? OR summary LIKE ?)")
		kw := likeArg(symbol)
		args = append(args, kw, kw)
	}
	query := fmt.Sprintf(`
SELECT id, market, briefing_type, headline, summary, source_name, source_link,
       payload_json, generated_at, expires_at
FROM finance_briefing WHERE %s ORDER BY generated_at DESC LIMIT ?`, strings.Join(where, " AND "))
	args = append(args, limit)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var id int64
		var marketVal, briefingType, headline, sourceName string
		var summary, sourceLink, payloadJSON sql.NullString
		var generatedAt sql.NullTime
		var expiresAt sql.NullTime
		if err := rows.Scan(&id, &marketVal, &briefingType, &headline, &summary, &sourceName, &sourceLink,
			&payloadJSON, &generatedAt, &expiresAt); err != nil {
			return nil, err
		}
		item := map[string]interface{}{
			"id":           id,
			"market":       marketVal,
			"briefingType": briefingType,
			"headline":     headline,
			"summary":      nullStr(summary),
			"sourceName":   sourceName,
			"sourceLink":   nullStr(sourceLink),
			"generatedAt":  fmtTimeBeijing(generatedAt),
			"expiresAt":    fmtTimeBeijing(expiresAt),
		}
		if payloadJSON.Valid && payloadJSON.String != "" {
			var payload map[string]interface{}
			if json.Unmarshal([]byte(payloadJSON.String), &payload) == nil {
				item["payload"] = payload
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func reviewMarketLabel(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "US":
		return "美股"
	case "HK":
		return "港股"
	case "CN":
		return "A股"
	default:
		return market
	}
}

func (d *DB) ListReviewLatest(ctx context.Context) ([]map[string]interface{}, error) {
	query := `
SELECT review_id, market, trade_date, title, stance, score, summary,
       index_review, news_review, sentiment_review, outlook, risk_warning,
       source, model_name, analysis_time
FROM market_daily_review r
WHERE review_id IN (
  SELECT MAX(review_id) FROM market_daily_review GROUP BY market
) ORDER BY FIELD(market, 'US', 'HK', 'CN')`
	rows, err := d.sql.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanReviews(rows)
}

func (d *DB) ListReviewHistory(ctx context.Context, market string, limit int) ([]map[string]interface{}, error) {
	if limit < 1 {
		limit = 60
	}
	if limit > 200 {
		limit = 200
	}
	where := "1=1"
	args := []interface{}{}
	if market != "" {
		where = "market = ?"
		args = append(args, strings.ToUpper(market))
	}
	query := fmt.Sprintf(`
SELECT review_id, market, trade_date, title, stance, score, summary,
       index_review, news_review, sentiment_review, outlook, risk_warning,
       source, model_name, analysis_time
FROM market_daily_review WHERE %s ORDER BY trade_date DESC, review_id DESC LIMIT ?`, where)
	args = append(args, limit)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanReviews(rows)
}

func scanReviews(rows *sql.Rows) ([]map[string]interface{}, error) {
	out := []map[string]interface{}{}
	for rows.Next() {
		var id int64
		var market, tradeDate string
		var title, stance, summary, indexReview, newsReview, sentimentReview, outlook, riskWarning, source, modelName sql.NullString
		var score sql.NullInt64
		var analysisTime sql.NullTime
		if err := rows.Scan(&id, &market, &tradeDate, &title, &stance, &score, &summary,
			&indexReview, &newsReview, &sentimentReview, &outlook, &riskWarning,
			&source, &modelName, &analysisTime); err != nil {
			return nil, err
		}
		out = append(out, map[string]interface{}{
			"reviewId":        id,
			"market":          market,
			"marketLabel":     reviewMarketLabel(market),
			"tradeDate":       tradeDate,
			"title":           nullStr(title),
			"stance":          nullStr(stance),
			"score":           nullInt(score),
			"summary":         nullStr(summary),
			"indexReview":     nullStr(indexReview),
			"newsReview":      nullStr(newsReview),
			"sentimentReview": nullStr(sentimentReview),
			"outlook":         nullStr(outlook),
			"riskWarning":     nullStr(riskWarning),
			"source":          nullStr(source),
			"modelName":       nullStr(modelName),
			"analysisTime":    fmtTimeBeijing(analysisTime),
		})
	}
	return out, rows.Err()
}

func (d *DB) WatchlistPage(ctx context.Context, userID int64, symbol, market, enabled string, pageNum, pageSize int) (Page, error) {
	where := []string{"user_id = ?"}
	args := []interface{}{userID}
	if symbol != "" {
		where = append(where, "symbol LIKE ?")
		args = append(args, prefixArg(strings.ToUpper(symbol)))
	}
	if market != "" {
		where = append(where, "market = ?")
		args = append(args, strings.ToUpper(market))
	}
	if enabled != "" {
		where = append(where, "enabled = ?")
		args = append(args, enabled)
	}
	w := strings.Join(where, " AND ")
	total, err := countQuery(ctx, d.sql, "SELECT COUNT(*) FROM market_watchlist WHERE "+w, args...)
	if err != nil {
		return Page{}, err
	}
	page := paginate(pageNum, pageSize, total)
	offset := (page.PageNum - 1) * page.PageSize
	query := fmt.Sprintf(`
SELECT id, user_id, symbol, market, name, note, enabled, sort_order, create_time, update_time
FROM market_watchlist WHERE %s ORDER BY sort_order, create_time DESC LIMIT ? OFFSET ?`, w)
	args = append(args, page.PageSize, offset)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	page.Rows = []map[string]interface{}{}
	for rows.Next() {
		var id, userIDVal int64
		var symbolVal, marketVal, enabledVal string
		var name, note sql.NullString
		var sortOrder int
		var createTime, updateTime sql.NullTime
		if err := rows.Scan(&id, &userIDVal, &symbolVal, &marketVal, &name, &note, &enabledVal, &sortOrder, &createTime, &updateTime); err != nil {
			return Page{}, err
		}
		page.Rows = append(page.Rows, map[string]interface{}{
			"id":         id,
			"userId":     userIDVal,
			"symbol":     symbolVal,
			"market":     marketVal,
			"name":       nullStr(name),
			"note":       nullStr(note),
			"enabled":    enabledVal,
			"sortOrder":  sortOrder,
			"createTime": fmtTime(createTime),
			"updateTime": fmtTime(updateTime),
		})
	}
	return page, rows.Err()
}

func (d *DB) WatchlistEnabled(ctx context.Context, userID int64) ([]map[string]interface{}, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT id, user_id, symbol, market, name, note, `+"`groups`"+`, enabled, sort_order, create_time
FROM market_watchlist WHERE user_id = ? AND enabled = '1' ORDER BY sort_order, create_time`, userID)
	hasGroups := true
	if IsMySQLUnknownColumn(err) {
		hasGroups = false
		rows, err = d.sql.QueryContext(ctx, `
SELECT id, user_id, symbol, market, name, note, enabled, sort_order, create_time
FROM market_watchlist WHERE user_id = ? AND enabled = '1' ORDER BY sort_order, create_time`, userID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var id, uid int64
		var symbol, market, enabled string
		var name, note, groups sql.NullString
		var sortOrder int
		var createTime sql.NullTime
		var scanErr error
		if hasGroups {
			scanErr = rows.Scan(&id, &uid, &symbol, &market, &name, &note, &groups, &enabled, &sortOrder, &createTime)
		} else {
			scanErr = rows.Scan(&id, &uid, &symbol, &market, &name, &note, &enabled, &sortOrder, &createTime)
		}
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, map[string]interface{}{
			"id": id, "userId": uid, "symbol": symbol, "market": market,
			"name": nullStr(name), "note": nullStr(note), "groups": nullStr(groups), "enabled": enabled,
			"sortOrder": sortOrder, "createTime": fmtTime(createTime),
		})
	}
	return out, rows.Err()
}

func (d *DB) AddWatchlist(ctx context.Context, userID int64, symbol, market, name, note string) error {
	_, err := d.sql.ExecContext(ctx, `
INSERT INTO market_watchlist (user_id, symbol, market, name, note, enabled, sort_order, create_time, update_time)
VALUES (?, ?, ?, ?, ?, '1', 0, NOW(), NOW())
ON DUPLICATE KEY UPDATE name=VALUES(name), note=VALUES(note), enabled='1', update_time=NOW()`,
		userID, strings.ToUpper(symbol), strings.ToUpper(market), name, note)
	return err
}

func (d *DB) DeleteWatchlist(ctx context.Context, userID int64, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	placeholders := strings.Repeat("?,", len(ids))
	placeholders = placeholders[:len(placeholders)-1]
	args := []interface{}{userID}
	for _, id := range ids {
		args = append(args, id)
	}
	res, err := d.sql.ExecContext(ctx,
		fmt.Sprintf("DELETE FROM market_watchlist WHERE user_id = ? AND id IN (%s)", placeholders), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func decodeJSONArrayOrEmpty(raw sql.NullString) interface{} {
	if raw.Valid && strings.TrimSpace(raw.String) != "" {
		var arr []interface{}
		if json.Unmarshal([]byte(raw.String), &arr) == nil && arr != nil {
			return arr
		}
	}
	return []interface{}{}
}

func decodeJSONMapOrNil(raw sql.NullString) interface{} {
	if raw.Valid && strings.TrimSpace(raw.String) != "" {
		var m map[string]interface{}
		if json.Unmarshal([]byte(raw.String), &m) == nil && m != nil {
			return m
		}
	}
	return nil
}

func (d *DB) WatchlistAnalysisHistory(ctx context.Context, userID int64, symbol, market string, limit int) ([]map[string]interface{}, error) {
	if limit < 1 {
		limit = 24
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := d.sql.QueryContext(ctx, `
SELECT analysis_id, symbol, market, price, change_percent, stance, recommendation, confidence,
       summary, indicator_review, news_review, sentiment_review, operation_advice, risk_warning,
       news_json, sentiment_json, analysis_time, source, model_name
FROM market_watchlist_analysis
WHERE user_id = ? AND symbol = ? AND market = ?
ORDER BY analysis_time DESC LIMIT ?`, userID, strings.ToUpper(symbol), strings.ToUpper(market), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var analysisID int64
		var symbolVal, marketVal string
		var price, changePct sql.NullFloat64
		var stance, recommendation, summary, indReview, newsReview, sentReview, opAdvice, riskWarn, newsJSON, sentJSON, source, modelName sql.NullString
		var confidence sql.NullInt64
		var analysisTime sql.NullTime
		if err := rows.Scan(&analysisID, &symbolVal, &marketVal, &price, &changePct, &stance, &recommendation,
			&confidence, &summary, &indReview, &newsReview, &sentReview, &opAdvice, &riskWarn,
			&newsJSON, &sentJSON, &analysisTime, &source, &modelName); err != nil {
			return nil, err
		}
		out = append(out, map[string]interface{}{
			"analysisId":      analysisID,
			"symbol":          symbolVal,
			"market":          marketVal,
			"price":           nullFloat(price),
			"changePercent":   nullFloat(changePct),
			"stance":          nullStr(stance),
			"recommendation":  nullStr(recommendation),
			"confidence":      nullInt(confidence),
			"summary":         nullStr(summary),
			"indicatorReview": nullStr(indReview),
			"newsReview":      nullStr(newsReview),
			"sentimentReview": nullStr(sentReview),
			"operationAdvice": nullStr(opAdvice),
			"riskWarning":     nullStr(riskWarn),
			"news":            decodeJSONArrayOrEmpty(newsJSON),
			"sentiment":       decodeJSONMapOrNil(sentJSON),
			"analysisTime":    fmtTimeBeijing(analysisTime),
			"source":          nullStr(source),
			"modelName":       nullStr(modelName),
		})
	}
	return out, rows.Err()
}

func (d *DB) LatestWatchlistAnalysis(ctx context.Context, userID int64, symbol, market string) (map[string]interface{}, error) {
	rows, err := d.WatchlistAnalysisHistory(ctx, userID, symbol, market, 1)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// LatestWatchlistAnalysisBatch fetches the latest analysis row per (symbol, market) for a user
// using the covering index idx_mwa_user_sym_mkt_time (user_id, symbol, market, analysis_time, analysis_id)
// to pick analysis_id first before joining back for large TEXT/JSON columns.
func (d *DB) LatestWatchlistAnalysisBatch(ctx context.Context, userID int64) (map[string]map[string]interface{}, error) {
	out := map[string]map[string]interface{}{}
	rows, err := d.sql.QueryContext(ctx, `
SELECT a.analysis_id, a.symbol, a.market, a.price, a.change_percent, a.stance, a.recommendation, a.confidence,
       a.summary, a.indicator_review, a.news_review, a.sentiment_review, a.operation_advice, a.risk_warning,
       a.news_json, a.sentiment_json, a.analysis_time, a.source, a.model_name
FROM (
	SELECT analysis_id,
	       ROW_NUMBER() OVER (PARTITION BY symbol, market ORDER BY analysis_time DESC, analysis_id DESC) AS rn
	FROM market_watchlist_analysis
	WHERE user_id = ?
) latest
JOIN market_watchlist_analysis a ON a.analysis_id = latest.analysis_id
WHERE latest.rn = 1`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var analysisID int64
		var symbolVal, marketVal string
		var price, changePct sql.NullFloat64
		var stance, recommendation, summary, indReview, newsReview, sentReview, opAdvice, riskWarn, newsJSON, sentJSON, source, modelName sql.NullString
		var confidence sql.NullInt64
		var analysisTime sql.NullTime
		if err := rows.Scan(&analysisID, &symbolVal, &marketVal, &price, &changePct, &stance, &recommendation,
			&confidence, &summary, &indReview, &newsReview, &sentReview, &opAdvice, &riskWarn,
			&newsJSON, &sentJSON, &analysisTime, &source, &modelName); err != nil {
			return nil, err
		}
		key := strings.ToUpper(strings.TrimSpace(symbolVal)) + "|" + strings.ToUpper(strings.TrimSpace(marketVal))
		out[key] = map[string]interface{}{
			"analysisId":      analysisID,
			"symbol":          symbolVal,
			"market":          marketVal,
			"price":           nullFloat(price),
			"changePercent":   nullFloat(changePct),
			"stance":          nullStr(stance),
			"recommendation":  nullStr(recommendation),
			"confidence":      nullInt(confidence),
			"summary":         nullStr(summary),
			"indicatorReview": nullStr(indReview),
			"newsReview":      nullStr(newsReview),
			"sentimentReview": nullStr(sentReview),
			"operationAdvice": nullStr(opAdvice),
			"riskWarning":     nullStr(riskWarn),
			"news":            decodeJSONArrayOrEmpty(newsJSON),
			"sentiment":       decodeJSONMapOrNil(sentJSON),
			"analysisTime":    fmtTimeBeijing(analysisTime),
			"source":          nullStr(source),
			"modelName":       nullStr(modelName),
		}
	}
	return out, rows.Err()
}

// WatchlistQuote represents a compact latest quote snapshot for a watchlist symbol.
type WatchlistQuote struct {
	Last      float64
	ChangePct float64
	HasChange bool
	Source    string
}

// LatestMarketQuotesBatch loads latest price and changePct for watchlist symbols,
// preferring market_heat_snapshot and falling back to market_price_history_daily.
func (d *DB) LatestMarketQuotesBatch(ctx context.Context, pairs [][2]string) map[string]WatchlistQuote {
	out := make(map[string]WatchlistQuote, len(pairs))
	if d == nil || d.sql == nil || len(pairs) == 0 {
		return out
	}
	byMarket := map[string][]string{}
	aliasToCanon := map[string]string{}
	for _, p := range pairs {
		sym := strings.ToUpper(strings.TrimSpace(p[0]))
		mkt := strings.ToUpper(strings.TrimSpace(p[1]))
		if sym == "" || mkt == "" {
			continue
		}
		canonKey := sym + "|" + mkt
		aliases := SymbolAliases(sym, mkt)
		if len(aliases) == 0 {
			aliases = []string{sym}
		}
		for _, al := range aliases {
			aKey := strings.ToUpper(al) + "|" + mkt
			if _, exists := aliasToCanon[aKey]; !exists {
				aliasToCanon[aKey] = canonKey
				byMarket[mkt] = append(byMarket[mkt], strings.ToUpper(al))
			}
		}
	}

	// 1. Primary: latest market_heat_snapshot per market
	for mkt, syms := range byMarket {
		if len(syms) == 0 {
			continue
		}
		var maxDate sql.NullString
		if err := d.sql.QueryRowContext(ctx, `SELECT DATE_FORMAT(MAX(trade_date),'%Y-%m-%d') FROM market_heat_snapshot WHERE market=?`, mkt).Scan(&maxDate); err != nil || strings.TrimSpace(maxDate.String) == "" {
			continue
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(syms)), ",")
		args := make([]interface{}, 0, len(syms)+2)
		args = append(args, mkt, strings.TrimSpace(maxDate.String))
		for _, s := range syms {
			args = append(args, s)
		}
		rows, err := d.sql.QueryContext(ctx, `
SELECT symbol, last, change_pct
FROM market_heat_snapshot
WHERE market=? AND trade_date=? AND symbol IN (`+ph+`) AND last IS NOT NULL AND last > 0`, args...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var sym string
			var last, chg sql.NullFloat64
			if rows.Scan(&sym, &last, &chg) != nil || !last.Valid || last.Float64 <= 0 {
				continue
			}
			canonKey := aliasToCanon[strings.ToUpper(strings.TrimSpace(sym))+"|"+mkt]
			if canonKey == "" {
				canonKey = strings.ToUpper(strings.TrimSpace(sym)) + "|" + mkt
			}
			q := WatchlistQuote{Last: last.Float64, Source: "heat_snapshot"}
			if chg.Valid {
				q.ChangePct = math.Round(chg.Float64*100) / 100
				q.HasChange = true
			}
			out[canonKey] = q
		}
		_ = rows.Close()
	}

	// 2. Fallback: market_price_history_daily last 2 closes for any missing symbols
	missingByMarket := map[string][]string{}
	for _, p := range pairs {
		sym := strings.ToUpper(strings.TrimSpace(p[0]))
		mkt := strings.ToUpper(strings.TrimSpace(p[1]))
		if sym == "" || mkt == "" {
			continue
		}
		if _, found := out[sym+"|"+mkt]; found {
			continue
		}
		for _, al := range SymbolAliases(sym, mkt) {
			missingByMarket[mkt] = append(missingByMarket[mkt], strings.ToUpper(al))
		}
	}
	for mkt, syms := range missingByMarket {
		if len(syms) == 0 {
			continue
		}
		seen := map[string]bool{}
		uniq := make([]string, 0, len(syms))
		for _, s := range syms {
			if !seen[s] {
				seen[s] = true
				uniq = append(uniq, s)
			}
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(uniq)), ",")
		args := make([]interface{}, 0, len(uniq)+1)
		args = append(args, mkt)
		for _, s := range uniq {
			args = append(args, s)
		}
		rows, err := d.sql.QueryContext(ctx, `
SELECT symbol, close_price, rn
FROM (
  SELECT symbol, close_price,
         ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY trade_date DESC) AS rn
  FROM market_price_history_daily
  WHERE market=? AND symbol IN (`+ph+`) AND close_price > 0
    AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 45 DAY)
) ranked
WHERE rn <= 2`, args...)
		if err != nil {
			continue
		}
		closes := map[string][2]float64{}
		for rows.Next() {
			var sym string
			var px float64
			var rn int
			if rows.Scan(&sym, &px, &rn) != nil || px <= 0 || rn < 1 || rn > 2 {
				continue
			}
			canonKey := aliasToCanon[strings.ToUpper(strings.TrimSpace(sym))+"|"+mkt]
			if canonKey == "" {
				canonKey = strings.ToUpper(strings.TrimSpace(sym)) + "|" + mkt
			}
			pair := closes[canonKey]
			pair[rn-1] = px
			closes[canonKey] = pair
		}
		_ = rows.Close()
		for canonKey, pair := range closes {
			if pair[0] <= 0 {
				continue
			}
			q := WatchlistQuote{Last: pair[0], Source: "daily_kline"}
			if pair[1] > 0 {
				q.ChangePct = math.Round(((pair[0]/pair[1])-1)*10000) / 100
				q.HasChange = true
			}
			out[canonKey] = q
		}
	}
	return out
}

func (d *DB) GetInstrumentBySymbol(ctx context.Context, symbol string) (map[string]interface{}, error) {
	var id int64
	var sym, marketVal, category, enabled string
	var name sql.NullString
	var createTime sql.NullTime
	err := d.sql.QueryRowContext(ctx, `
SELECT instrument_id, symbol, name, market, category, enabled, create_time
FROM market_instrument WHERE symbol = ?`, strings.ToUpper(symbol)).Scan(
		&id, &sym, &name, &marketVal, &category, &enabled, &createTime)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"instrumentId": id, "symbol": sym, "name": nullStr(name),
		"market": marketVal, "category": category, "enabled": enabled,
		"createTime": fmtTime(createTime),
	}, nil
}

func (d *DB) LatestAIAnalysis(ctx context.Context, symbol, market string) (map[string]interface{}, error) {
	var analysisID int64
	var sym, marketVal string
	var price sql.NullFloat64
	var finalDecision sql.NullString
	var finalConfidence sql.NullInt64
	var summaryText, indicatorsJSON, rawJSON, modelName sql.NullString
	var analysisTime sql.NullTime
	err := d.sql.QueryRowContext(ctx, `
SELECT analysis_id, symbol, market, price, final_decision, final_confidence, summary_text,
       indicators_json, raw_json, model_name, analysis_time
FROM symbol_ai_analysis WHERE symbol = ? AND market = ?
ORDER BY analysis_id DESC LIMIT 1`,
		strings.ToUpper(symbol), strings.ToUpper(market)).Scan(
		&analysisID, &sym, &marketVal, &price, &finalDecision, &finalConfidence, &summaryText,
		&indicatorsJSON, &rawJSON, &modelName, &analysisTime)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	result := map[string]interface{}{
		"analysisId": analysisID, "symbol": sym, "market": marketVal,
		"price": nullFloat(price), "finalDecision": nullStr(finalDecision),
		"finalConfidence": nullInt(finalConfidence), "summaryText": nullStr(summaryText),
		"modelName": nullStr(modelName), "analysisTime": fmtTimeBeijing(analysisTime),
	}
	if indicatorsJSON.Valid && indicatorsJSON.String != "" {
		var ind map[string]interface{}
		if json.Unmarshal([]byte(indicatorsJSON.String), &ind) == nil {
			result["indicators"] = ind
			result["metrics"] = ind
		}
	}
	if rawJSON.Valid && rawJSON.String != "" {
		var raw map[string]interface{}
		if json.Unmarshal([]byte(rawJSON.String), &raw) == nil {
			result["raw"] = raw
			if adv, ok := raw["operationAdvice"]; ok {
				result["advice"] = adv
			}
		}
	}
	return result, nil
}

// DailyPriceBar holds one chronological daily close bar for watchlist backtest / correlation.
type DailyPriceBar struct {
	Date  string
	Close float64
}

type watchlistAnalysisRow struct {
	AnalysisTime   string
	AnalysisDate   string
	Symbol         string
	Market         string
	Price          float64
	Recommendation string
}

func normWatchlistMarket(mkt string) string {
	switch strings.ToUpper(strings.TrimSpace(mkt)) {
	case "SH", "SZ", "CN":
		return "CN"
	case "HK":
		return "HK"
	case "US":
		return "US"
	default:
		return strings.ToUpper(strings.TrimSpace(mkt))
	}
}

func watchlistRecoSign(rec string) int {
	switch strings.TrimSpace(rec) {
	case "买入", "关注", "增持", "加仓":
		return 1
	case "回避", "卖出", "减仓":
		return -1
	default:
		return 0
	}
}

func roundFloat(v float64, decimals int) float64 {
	scale := math.Pow10(decimals)
	return math.Round(v*scale) / scale
}

func findBarsForSymbol(barsByKey map[string][]DailyPriceBar, symbol, market string) []DailyPriceBar {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	mkt := normWatchlistMarket(market)
	if b, ok := barsByKey[sym+"|"+mkt]; ok && len(b) > 0 {
		return b
	}
	if mkt == "US" && strings.HasSuffix(sym, ".US") {
		if b, ok := barsByKey[strings.TrimSuffix(sym, ".US")+"|US"]; ok && len(b) > 0 {
			return b
		}
	}
	return nil
}

func computeWatchlistBacktest(rows []watchlistAnalysisRow, barsByKey map[string][]DailyPriceBar) map[string]interface{} {
	items := make([]map[string]interface{}, 0, len(rows))
	var cnt1, hitCnt1, cnt5, hitCnt5, scoredCount int
	var sumSigned1, sumSigned5 float64

	for _, r := range rows {
		var fwd1, fwd5 *float64
		var hit1, hit5 *bool
		bars := findBarsForSymbol(barsByKey, r.Symbol, r.Market)
		if len(bars) > 0 {
			idx := sort.Search(len(bars), func(i int) bool {
				return bars[i].Date >= r.AnalysisDate
			})
			if idx < len(bars) {
				base := bars[idx].Close
				if bars[idx].Date > r.AnalysisDate && r.Price > 0 {
					base = r.Price
				}
				if base > 0 {
					if idx+1 < len(bars) && bars[idx+1].Close > 0 {
						v := roundFloat((bars[idx+1].Close/base-1)*100, 2)
						fwd1 = &v
					}
					if idx+5 < len(bars) && bars[idx+5].Close > 0 {
						v := roundFloat((bars[idx+5].Close/base-1)*100, 2)
						fwd5 = &v
					}
				}
			}
		}

		sign := watchlistRecoSign(r.Recommendation)
		rowScored := false
		if sign != 0 {
			if fwd1 != nil {
				h := (*fwd1 * float64(sign)) > 0
				hit1 = &h
				cnt1++
				if h {
					hitCnt1++
				}
				sumSigned1 += *fwd1 * float64(sign)
				rowScored = true
			}
			if fwd5 != nil {
				h := (*fwd5 * float64(sign)) > 0
				hit5 = &h
				cnt5++
				if h {
					hitCnt5++
				}
				sumSigned5 += *fwd5 * float64(sign)
				rowScored = true
			}
			if rowScored {
				scoredCount++
			}
		}

		item := map[string]interface{}{
			"analysisTime":   r.AnalysisTime,
			"symbol":         r.Symbol,
			"market":         r.Market,
			"recommendation": r.Recommendation,
			"fwd1":           nil,
			"fwd5":           nil,
			"hit1":           nil,
			"hit5":           nil,
		}
		if fwd1 != nil {
			item["fwd1"] = *fwd1
		}
		if fwd5 != nil {
			item["fwd5"] = *fwd5
		}
		if hit1 != nil {
			item["hit1"] = *hit1
		}
		if hit5 != nil {
			item["hit5"] = *hit5
		}
		items = append(items, item)
	}

	var hitRate1, hitRate5, avgSigned1, avgSigned5 interface{}
	if cnt1 > 0 {
		hitRate1 = roundFloat(float64(hitCnt1)/float64(cnt1), 4)
		avgSigned1 = roundFloat(sumSigned1/float64(cnt1), 2)
	}
	if cnt5 > 0 {
		hitRate5 = roundFloat(float64(hitCnt5)/float64(cnt5), 4)
		avgSigned5 = roundFloat(sumSigned5/float64(cnt5), 2)
	}
	msg := "样本尚未覆盖足够交易日，暂无法统计胜率"
	if scoredCount > 0 {
		msg = fmt.Sprintf("回测完成：有效样本 %d/%d", scoredCount, len(rows))
	}
	return map[string]interface{}{
		"count":       len(rows),
		"scoredCount": scoredCount,
		"hitRate1":    hitRate1,
		"hitRate5":    hitRate5,
		"avgSigned1":  avgSigned1,
		"avgSigned5":  avgSigned5,
		"items":       items,
		"message":     msg,
	}
}

func (d *DB) loadDailyBarsForPairs(ctx context.Context, pairs []struct{ Symbol, Market string }, minDate string) (map[string][]DailyPriceBar, error) {
	out := map[string][]DailyPriceBar{}
	if len(pairs) == 0 {
		return out, nil
	}
	byMarket := map[string][]string{}
	for _, pair := range pairs {
		mkt := normWatchlistMarket(pair.Market)
		sym := strings.ToUpper(strings.TrimSpace(pair.Symbol))
		if sym != "" && mkt != "" {
			byMarket[mkt] = append(byMarket[mkt], sym)
		}
	}
	reader := klineread.NewSQL(d.sql)
	for mkt, symbols := range byMarket {
		barsBySymbol, err := reader.QueryDailyMany(ctx, mkt, symbols, minDate, 2000)
		if err != nil {
			return nil, err
		}
		for symbol, bars := range barsBySymbol {
			key := strings.ToUpper(strings.TrimSpace(symbol)) + "|" + mkt
			for _, bar := range bars {
				if bar.Close != nil && *bar.Close > 0 {
					out[key] = append(out[key], DailyPriceBar{Date: bar.Date, Close: *bar.Close})
				}
			}
		}
	}
	return out, nil
}

// WatchlistBacktest evaluates historical watchlist AI recommendations against T+1 and T+5 daily closes.
func (d *DB) WatchlistBacktest(ctx context.Context, userID int64, days, limit int) (map[string]interface{}, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	q := `SELECT analysis_time, symbol, market, IFNULL(price, 0), IFNULL(recommendation, '')
FROM market_watchlist_analysis
WHERE user_id = ?`
	args := []interface{}{userID}
	if days > 0 {
		q += ` AND analysis_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL ? DAY)`
		args = append(args, days)
	}
	q += ` ORDER BY analysis_time DESC, analysis_id DESC LIMIT ?`
	args = append(args, limit)

	sqlRows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer sqlRows.Close()

	rows := []watchlistAnalysisRow{}
	minDate := ""
	pairSeen := map[string]struct{}{}
	pairs := []struct{ Symbol, Market string }{}
	for sqlRows.Next() {
		var at sql.NullTime
		var sym, mkt, rec string
		var px float64
		if err := sqlRows.Scan(&at, &sym, &mkt, &px, &rec); err != nil {
			return nil, err
		}
		if !at.Valid {
			continue
		}
		aDate := at.Time.Format("2006-01-02")
		if minDate == "" || aDate < minDate {
			minDate = aDate
		}
		rows = append(rows, watchlistAnalysisRow{
			AnalysisTime:   at.Time.Format("2006-01-02 15:04:05"),
			AnalysisDate:   aDate,
			Symbol:         strings.ToUpper(strings.TrimSpace(sym)),
			Market:         normWatchlistMarket(mkt),
			Price:          px,
			Recommendation: strings.TrimSpace(rec),
		})
		pk := strings.ToUpper(strings.TrimSpace(sym)) + "|" + normWatchlistMarket(mkt)
		if _, ok := pairSeen[pk]; !ok {
			pairSeen[pk] = struct{}{}
			pairs = append(pairs, struct{ Symbol, Market string }{sym, mkt})
		}
	}
	if err := sqlRows.Err(); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return map[string]interface{}{
			"count": 0, "scoredCount": 0,
			"hitRate1": nil, "hitRate5": nil,
			"avgSigned1": nil, "avgSigned5": nil,
			"items":   []map[string]interface{}{},
			"message": "暂无自选分析记录",
		}, nil
	}
	barsByKey, err := d.loadDailyBarsForPairs(ctx, pairs, minDate)
	if err != nil {
		return nil, err
	}
	return computeWatchlistBacktest(rows, barsByKey), nil
}

func dailyReturnsMap(bars []DailyPriceBar) map[string]float64 {
	out := map[string]float64{}
	var prev float64
	for _, b := range bars {
		if b.Close <= 0 {
			continue
		}
		if prev > 0 {
			out[b.Date] = b.Close/prev - 1
		}
		prev = b.Close
	}
	return out
}

func pearsonCorrelation(a, b map[string]float64) (float64, bool) {
	if len(a) < 10 || len(b) < 10 {
		return 0, false
	}
	xs := make([]float64, 0, len(a))
	ys := make([]float64, 0, len(a))
	for d, xv := range a {
		if yv, ok := b[d]; ok {
			xs = append(xs, xv)
			ys = append(ys, yv)
		}
	}
	n := len(xs)
	if n < 10 {
		return 0, false
	}
	var sumX, sumY float64
	for i := 0; i < n; i++ {
		sumX += xs[i]
		sumY += ys[i]
	}
	meanX := sumX / float64(n)
	meanY := sumY / float64(n)
	var cov, varX, varY float64
	for i := 0; i < n; i++ {
		dx := xs[i] - meanX
		dy := ys[i] - meanY
		cov += dx * dy
		varX += dx * dx
		varY += dy * dy
	}
	if varX <= 1e-18 || varY <= 1e-18 {
		return 0, false
	}
	return roundFloat(cov/math.Sqrt(varX*varY), 3), true
}

func computeCorrelationMatrix(n int, returnsByIdx []map[string]float64) [][]interface{} {
	mat := make([][]interface{}, n)
	for i := 0; i < n; i++ {
		mat[i] = make([]interface{}, n)
		mat[i][i] = 1.0
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if corr, ok := pearsonCorrelation(returnsByIdx[i], returnsByIdx[j]); ok {
				mat[i][j] = corr
				mat[j][i] = corr
			}
		}
	}
	return mat
}

func correlationSummary(matrix [][]interface{}, symbols, names []string) (float64, []map[string]interface{}) {
	if len(matrix) == 0 {
		return 0, []map[string]interface{}{}
	}
	var pairSum float64
	var pairCount int
	crowded := []map[string]interface{}{}
	for i := range matrix {
		for j := i + 1; j < len(matrix); j++ {
			corr, ok := matrix[i][j].(float64)
			if !ok {
				continue
			}
			pairSum += corr
			pairCount++
			if corr > 0.75 {
				crowded = append(crowded, map[string]interface{}{"symbol1": symbols[i], "name1": names[i], "symbol2": symbols[j], "name2": names[j], "correlation": corr})
			}
		}
	}
	if pairCount == 0 {
		return float64(len(matrix)), crowded
	}
	meanCorr := pairSum / float64(pairCount)
	if meanCorr < 0 {
		meanCorr = 0
	}
	nEff := float64(len(matrix)) / (1 + float64(len(matrix)-1)*meanCorr)
	if nEff < 1 {
		nEff = 1
	}
	if nEff > float64(len(matrix)) {
		nEff = float64(len(matrix))
	}
	return roundFloat(nEff, 2), crowded
}

// WatchlistCorrelation computes the Pearson return correlation matrix over daily klines for user's watchlist.
func (d *DB) WatchlistCorrelation(ctx context.Context, userID int64, days, limit int) (map[string]interface{}, error) {
	if days <= 0 {
		days = 60
	}
	if days < 20 {
		days = 20
	} else if days > 365 {
		days = 365
	}
	if limit <= 0 {
		limit = 12
	}
	if limit > 20 {
		limit = 20
	}

	items, err := d.WatchlistEnabled(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(items) > limit {
		items = items[:limit]
	}
	symbols := make([]string, 0, len(items))
	names := make([]string, 0, len(items))
	pairs := make([]struct{ Symbol, Market string }, 0, len(items))
	for _, it := range items {
		sym := strings.ToUpper(strings.TrimSpace(fmt.Sprint(it["symbol"])))
		mkt := normWatchlistMarket(fmt.Sprint(it["market"]))
		name := strings.TrimSpace(fmt.Sprint(it["name"]))
		if name == "" || name == "<nil>" {
			name = sym
		}
		symbols = append(symbols, sym)
		names = append(names, name)
		pairs = append(pairs, struct{ Symbol, Market string }{sym, mkt})
	}
	if len(symbols) < 2 {
		return map[string]interface{}{
			"symbols": symbols,
			"names":   names,
			"matrix":  [][]interface{}{},
			"days":    days,
			"message": "至少需要 2 只自选股才能计算相关性",
		}, nil
	}

	var startDate string
	_ = d.sql.QueryRowContext(ctx, `SELECT DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL ? DAY), '%Y-%m-%d')`, days+25).Scan(&startDate)
	barsByKey, err := d.loadDailyBarsForPairs(ctx, pairs, startDate)
	if err != nil {
		return nil, err
	}

	returnsByIdx := make([]map[string]float64, len(pairs))
	for i, p := range pairs {
		bars := findBarsForSymbol(barsByKey, p.Symbol, p.Market)
		if len(bars) > days+1 {
			bars = bars[len(bars)-(days+1):]
		}
		returnsByIdx[i] = dailyReturnsMap(bars)
	}
	matrix := computeCorrelationMatrix(len(pairs), returnsByIdx)
	nEff, crowdedPairs := correlationSummary(matrix, symbols, names)
	return map[string]interface{}{
		"symbols":      symbols,
		"names":        names,
		"matrix":       matrix,
		"days":         days,
		"nEff":         nEff,
		"crowdedPairs": crowdedPairs,
		"message":      fmt.Sprintf("近 %d 日收益率相关性矩阵（%d 只标的）", days, len(symbols)),
	}, nil
}
