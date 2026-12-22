package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// ToolKlineIndicators reads trailing daily OHLCV bars for symbol/market and computes indicator stats.
func (s *Store) ToolKlineIndicators(ctx context.Context, symbol, market string, days int) map[string]interface{} {
	normMkt := s.inferStoreToolMarket(ctx, symbol, market)
	if days <= 0 || days > 120 {
		days = 60
	}
	out := map[string]interface{}{
		"symbol": strings.ToUpper(strings.TrimSpace(symbol)),
		"market": normMkt,
	}
	if s == nil || s.db == nil || strings.TrimSpace(symbol) == "" {
		out["error"] = "行情数据源不可用或标的为空"
		return out
	}

	cands := contextSymbolCandidates(symbol, normMkt)
	var bars []DailyCloseBar
	matchedSym := cands[0]
	for _, cand := range cands {
		rows, err := s.db.QueryContext(ctx, `
SELECT DATE_FORMAT(trade_date,'%Y-%m-%d'), open_price, high_price, low_price, close_price, IFNULL(volume,0)
FROM market_price_history_daily
WHERE symbol=? AND market=?
ORDER BY trade_date DESC LIMIT ?`, cand, normMkt, days)
		if err != nil {
			continue
		}
		var tmp []DailyCloseBar
		for rows.Next() {
			var b DailyCloseBar
			if rows.Scan(&b.Date, &b.Open, &b.High, &b.Low, &b.Close, &b.Volume) == nil && b.Close > 0 {
				tmp = append(tmp, b)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			continue
		}
		_ = rows.Close()
		if len(tmp) > 0 {
			for i, j := 0, len(tmp)-1; i < j; i, j = i+1, j-1 {
				tmp[i], tmp[j] = tmp[j], tmp[i]
			}
			bars = tmp
			matchedSym = cand
			break
		}
	}

	out["symbol"] = matchedSym
	if len(bars) == 0 {
		out["message"] = "暂无日 K 行情数据"
		return out
	}
	if stats := ComputeDailyKlineStats(bars); stats != nil {
		out["indicators"] = stats
	}
	tailStart := len(bars) - 5
	if tailStart < 0 {
		tailStart = 0
	}
	out["recentBars"] = bars[tailStart:]
	return out
}

// ToolSymbolNewsEvents reads recent sentiment scores, abnormal news bursts, and news headlines for a symbol.
func (s *Store) ToolSymbolNewsEvents(ctx context.Context, symbol, market string, limit int) map[string]interface{} {
	normMkt := s.inferStoreToolMarket(ctx, symbol, market)
	if limit <= 0 || limit > 10 {
		limit = 5
	}
	out := map[string]interface{}{
		"symbol": strings.ToUpper(strings.TrimSpace(symbol)),
		"market": normMkt,
	}
	if s == nil || s.db == nil || strings.TrimSpace(symbol) == "" {
		out["error"] = "舆情数据源不可用或标的为空"
		return out
	}

	cands := contextSymbolCandidates(symbol, normMkt)
	resolvedName := ""
	for _, cand := range cands {
		var nm sql.NullString
		if s.db.QueryRowContext(ctx, `SELECT IFNULL(name,'') FROM market_instrument WHERE symbol=? AND market=? LIMIT 1`, cand, normMkt).Scan(&nm) == nil && strings.TrimSpace(nm.String) != "" {
			resolvedName = strings.TrimSpace(nm.String)
			break
		}
	}
	if resolvedName != "" {
		out["name"] = resolvedName
	}

	// 1) 个股最新情绪分
	for _, cand := range cands {
		if v := querySymbolSentiment(ctx, s.db, cand, normMkt, 7); v != nil {
			out["sentiment"] = v
			break
		}
	}

	// 2) 资讯量突增事件
	var events []map[string]interface{}
	for _, cand := range cands {
		rows, err := s.db.QueryContext(ctx, `
SELECT DATE_FORMAT(day,'%Y-%m-%d'), IFNULL(news_count,0), IFNULL(ratio,0), IFNULL(sample_title,'')
FROM algo_news_event
WHERE symbol=? AND (? = '' OR market=?) AND day >= DATE_SUB(CURDATE(), INTERVAL 14 DAY)
ORDER BY day DESC LIMIT ?`, cand, normMkt, normMkt, limit)
		if err != nil {
			continue
		}
		for rows.Next() {
			var day, sample string
			var cnt int
			var ratio float64
			if rows.Scan(&day, &cnt, &ratio, &sample) == nil {
				events = append(events, map[string]interface{}{
					"day": day, "newsCount": cnt, "surgeRatio": ratio, "sampleTitle": strings.TrimSpace(sample),
				})
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			continue
		}
		_ = rows.Close()
		if len(events) > 0 {
			break
		}
	}
	out["newsEvents"] = events
	out["entityImpacts"] = []map[string]interface{}{}
	for _, cand := range cands {
		rows, err := s.db.QueryContext(ctx, `SELECT event_type,IFNULL(summary,''),IFNULL(sentiment,0),IFNULL(surprise,0),event_time,IFNULL(high_risk,0) FROM sentiment_entity_impact WHERE symbol=? AND (?='' OR UPPER(IFNULL(market,'')) IN ('',?)) AND COALESCE(revoked,0)=0 AND event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL 72 HOUR) ORDER BY high_risk DESC,event_time DESC LIMIT 3`, cand, normMkt, normMkt)
		if err != nil {
			continue
		}
		impacts := []map[string]interface{}{}
		for rows.Next() {
			var typ, summary string
			var sent, surp float64
			var ts sql.NullTime
			var high int
			if rows.Scan(&typ, &summary, &sent, &surp, &ts, &high) == nil {
				impacts = append(impacts, map[string]interface{}{"eventType": typ, "summary": summary, "sentiment": sent, "surprise": surp, "eventTime": ts.Time, "highRisk": high == 1})
			}
		}
		_ = rows.Close()
		if len(impacts) > 0 {
			out["entityImpacts"] = impacts
			break
		}
	}

	// 3) 近期相关新闻标题
	terms := cleanContextMatchTerms(cands[0], resolvedName)
	var headlines []map[string]interface{}
	if len(terms) > 0 {
		likes := make([]string, 0, len(terms))
		args := make([]interface{}, 0, len(terms)*2+1)
		for _, kw := range terms {
			pat := "%" + escapeContextLike(kw) + "%"
			likes = append(likes, "(title LIKE ? OR content LIKE ?)")
			args = append(args, pat, pat)
		}
		args = append(args, limit)
		q := `SELECT title, IFNULL(source,''), DATE_FORMAT(COALESCE(pub_time, create_time), '%Y-%m-%d %H:%i')
FROM sentiment_news
WHERE COALESCE(skip_analysis,0)=0
  AND COALESCE(pub_time, create_time) >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR)
  AND (` + strings.Join(likes, " OR ") + `)
ORDER BY COALESCE(pub_time, create_time) DESC LIMIT ?`
		if nRows, nerr := s.db.QueryContext(ctx, q, args...); nerr == nil {
			for nRows.Next() {
				var title, src, pub string
				if nRows.Scan(&title, &src, &pub) == nil {
					headlines = append(headlines, map[string]interface{}{
						"title": strings.TrimSpace(title), "source": strings.TrimSpace(src), "pubTime": pub,
					})
				}
			}
			_ = nRows.Close()
		}
	}
	out["headlines"] = headlines
	return out
}

// ToolFinancials reads structured financial statements from research_company_financials
// along with latest rating snapshot from research_company_rating.
func (s *Store) ToolFinancials(ctx context.Context, symbol, market string) map[string]interface{} {
	normMkt := s.inferStoreToolMarket(ctx, symbol, market)
	out := map[string]interface{}{
		"symbol": strings.ToUpper(strings.TrimSpace(symbol)),
		"market": normMkt,
	}
	if s == nil || s.db == nil || strings.TrimSpace(symbol) == "" {
		out["error"] = "财报数据库不可用或标的为空"
		return out
	}

	cands := contextSymbolCandidates(symbol, normMkt)
	var periods []map[string]interface{}
	for _, cand := range cands {
		rows, err := s.db.QueryContext(ctx, `
SELECT DATE_FORMAT(period_end,'%Y-%m-%d'), period_type, fiscal_year, fiscal_period,
       revenue, revenue_yoy, net_income, net_income_yoy, operating_income,
       gross_margin, operating_margin, operating_cash_flow, free_cash_flow,
       total_assets, total_liabilities, total_equity,
       eps_actual, eps_estimate, eps_surprise_pct, source
FROM research_company_financials
WHERE symbol=? AND market=?
ORDER BY period_end DESC LIMIT 6`, cand, normMkt)
		if err != nil {
			continue
		}
		for rows.Next() {
			var pEnd, pType, fp, src string
			var fy int
			var rev, revYoy, ni, niYoy, opInc, gm, om, ocf, fcf, ta, tl, te, epsAct, epsEst, epsSurp sql.NullFloat64
			if rows.Scan(&pEnd, &pType, &fy, &fp, &rev, &revYoy, &ni, &niYoy, &opInc,
				&gm, &om, &ocf, &fcf, &ta, &tl, &te, &epsAct, &epsEst, &epsSurp, &src) == nil {
				row := map[string]interface{}{
					"periodEnd": pEnd, "periodType": pType, "fiscalYear": fy, "fiscalPeriod": fp, "source": src,
				}
				setOptFloat(row, "revenue", rev)
				setOptFloat(row, "revenueYoyPct", revYoy)
				setOptFloat(row, "netIncome", ni)
				setOptFloat(row, "netIncomeYoyPct", niYoy)
				setOptFloat(row, "operatingIncome", opInc)
				setOptFloat(row, "grossMarginPct", gm)
				setOptFloat(row, "operatingMarginPct", om)
				setOptFloat(row, "operatingCashFlow", ocf)
				setOptFloat(row, "freeCashFlow", fcf)
				setOptFloat(row, "totalAssets", ta)
				setOptFloat(row, "totalLiabilities", tl)
				setOptFloat(row, "totalEquity", te)
				setOptFloat(row, "epsActual", epsAct)
				setOptFloat(row, "epsEstimate", epsEst)
				setOptFloat(row, "epsSurprisePct", epsSurp)
				periods = append(periods, row)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			continue
		}
		_ = rows.Close()
		if len(periods) > 0 {
			break
		}
	}
	out["financialPeriods"] = periods

	if r, ok := s.latestResearchRating(ctx, cands, normMkt); ok {
		rObj := map[string]interface{}{
			"rating":     r.Rating,
			"conclusion": r.Conclusion,
		}
		setOptFloat(rObj, "totalScore", r.TotalScore)
		setOptFloat(rObj, "fwdPe", r.FwdPE)
		setOptFloat(rObj, "targetPrice", r.TargetPrice)
		setOptFloat(rObj, "targetUpsidePct", r.TargetUpside)
		out["researchRating"] = rObj
	}
	return out
}

type researchRatingRow struct {
	Rating       string
	Conclusion   string
	TotalScore   sql.NullFloat64
	FwdPE        sql.NullFloat64
	TargetPrice  sql.NullFloat64
	TargetUpside sql.NullFloat64
}

func inferToolMarket(symbol, market string) string {
	if m := normalizeContextMarket(market); m == "US" || m == "HK" || m == "CN" {
		return m
	}
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	switch {
	case strings.HasSuffix(sym, ".HK"):
		return "HK"
	case strings.HasSuffix(sym, ".SH"), strings.HasSuffix(sym, ".SZ"), strings.HasSuffix(sym, ".SS"), strings.HasSuffix(sym, ".BJ"):
		return "CN"
	case strings.HasSuffix(sym, ".US"):
		return "US"
	case len(sym) == 6 && allDigits(sym):
		return "CN"
	case (len(sym) == 4 || len(sym) == 5) && allDigits(sym):
		return "HK"
	default:
		return "US"
	}
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (s *Store) inferStoreToolMarket(ctx context.Context, symbol, market string) string {
	m := inferToolMarket(symbol, market)
	if normalizeContextMarket(market) == "US" || normalizeContextMarket(market) == "HK" || normalizeContextMarket(market) == "CN" {
		return m
	}
	if s != nil && s.db != nil {
		for _, candidate := range []string{strings.ToUpper(strings.TrimSpace(symbol)), strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(symbol)), ".US")} {
			var dbMarket string
			if err := s.db.QueryRowContext(ctx, "SELECT UPPER(market) FROM market_instrument WHERE UPPER(symbol)=? LIMIT 1", candidate).Scan(&dbMarket); err == nil {
				if normalized := normalizeContextMarket(dbMarket); normalized == "US" || normalized == "HK" || normalized == "CN" {
					return normalized
				}
			}
		}
	}
	return m
}

func (s *Store) latestResearchRating(ctx context.Context, cands []string, normMkt string) (researchRatingRow, bool) {
	for _, cand := range cands {
		var row researchRatingRow
		var rating, conclusion sql.NullString
		err := s.db.QueryRowContext(ctx, `
SELECT rating, total_score, fwd_pe, target_price, target_upside, IFNULL(conclusion,'')
FROM research_company_rating
WHERE symbol=? AND market=?
ORDER BY batch_id DESC LIMIT 1`, cand, normMkt).Scan(
			&rating, &row.TotalScore, &row.FwdPE, &row.TargetPrice, &row.TargetUpside, &conclusion,
		)
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "unknown column") {
			err = s.db.QueryRowContext(ctx, `
SELECT rating, total_score, fwd_pe, target_price, target_upside, IFNULL(conclusion,'')
FROM research_company_rating
WHERE symbol=?
ORDER BY batch_id DESC LIMIT 1`, cand).Scan(
				&rating, &row.TotalScore, &row.FwdPE, &row.TargetPrice, &row.TargetUpside, &conclusion,
			)
		}
		if err == nil && rating.Valid {
			row.Rating = rating.String
			row.Conclusion = strings.TrimSpace(conclusion.String)
			return row, true
		}
	}
	return researchRatingRow{}, false
}

func (s *Store) loadLatestPickRun(ctx context.Context, mkt string, limit int) map[string]interface{} {
	var id int64
	var date, rm, status, raw sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT pick_id, trade_date, market, status, context_json
FROM market_stock_pick
WHERE status IN ('ok','partial','empty') AND market=?
ORDER BY trade_date DESC, pick_id DESC LIMIT 1`, mkt).Scan(&id, &date, &rm, &status, &raw)
	if err != nil {
		return nil
	}
	latest := map[string]interface{}{
		"pickId":    id,
		"tradeDate": strings.TrimSpace(date.String),
		"market":    strings.TrimSpace(rm.String),
	}
	if status.Valid && strings.TrimSpace(status.String) != "" {
		latest["status"] = strings.TrimSpace(status.String)
	}
	if raw.Valid && strings.TrimSpace(raw.String) != "" {
		var run struct {
			Run map[string]interface{} `json:"run"`
		}
		if json.Unmarshal([]byte(raw.String), &run) == nil && run.Run != nil {
			for _, key := range []string{"regime", "regimeLabel", "regimeExposureMultiplier", "regimeVol20", "regimeReason"} {
				if v, ok := run.Run[key]; ok {
					latest[key] = v
				}
			}
		}
	}
	pickRows, err := s.db.QueryContext(ctx, `
SELECT symbol, name, rank_no, pick_score, `+"`signal`"+`, recommendation, summary
FROM market_stock_pick_item
WHERE pick_id=?
ORDER BY rank_no LIMIT ?`, id, limit)
	if err != nil {
		return latest
	}
	defer pickRows.Close()
	picks := []map[string]interface{}{}
	for pickRows.Next() {
		var sym string
		var name, sig, reco, summary sql.NullString
		var rank sql.NullInt64
		var score sql.NullFloat64
		if pickRows.Scan(&sym, &name, &rank, &score, &sig, &reco, &summary) == nil {
			x := map[string]interface{}{
				"symbol":         strings.TrimSpace(sym),
				"name":           strings.TrimSpace(name.String),
				"rank":           rank.Int64,
				"signal":         strings.TrimSpace(sig.String),
				"recommendation": strings.TrimSpace(reco.String),
				"summary":        strings.TrimSpace(summary.String),
			}
			setOptFloat(x, "pickScore", score)
			picks = append(picks, x)
		}
	}
	if pickRows.Err() == nil {
		latest["items"] = picks
	}
	return latest
}

// ToolPickRankingLatest returns the newest pick run and most frequently picked symbols.
func (s *Store) ToolPickRankingLatest(ctx context.Context, market string, days, limit int) map[string]interface{} {
	mkt := normalizeContextMarket(market)
	if mkt != "US" && mkt != "HK" && mkt != "CN" {
		mkt = ""
	}
	if days < 1 || days > 180 {
		days = 30
	}
	if limit < 1 || limit > 20 {
		limit = 10
	}
	out := map[string]interface{}{"market": mkt, "days": days}
	if s == nil || s.db == nil {
		out["message"] = "选股数据暂不可用"
		return out
	}

	if mkt != "" {
		if latest := s.loadLatestPickRun(ctx, mkt, limit); latest != nil {
			out["latest"] = latest
		}
	} else {
		var byMarket []map[string]interface{}
		var newest map[string]interface{}
		newestDate := ""
		var newestID int64
		for _, m := range []string{"US", "HK", "CN"} {
			if run := s.loadLatestPickRun(ctx, m, limit); run != nil {
				byMarket = append(byMarket, run)
				td, _ := run["tradeDate"].(string)
				pid, _ := run["pickId"].(int64)
				if newest == nil || td > newestDate || (td == newestDate && pid > newestID) {
					newestDate = td
					newestID = pid
					newest = run
				}
			}
		}
		if len(byMarket) > 0 {
			out["latestByMarket"] = byMarket
			out["latest"] = newest
		}
	}

	query := `
SELECT i.symbol, i.market, MIN(p.trade_date), MAX(p.trade_date), COUNT(DISTINCT p.trade_date),
       MAX(i.pick_score),
       SUBSTRING_INDEX(GROUP_CONCAT(i.` + "`signal`" + ` ORDER BY p.trade_date DESC, p.pick_id DESC), ',', 1)
FROM market_stock_pick_item i
JOIN market_stock_pick p ON p.pick_id=i.pick_id
WHERE p.trade_date>=DATE_SUB(CURDATE(), INTERVAL ? DAY) AND p.status IN ('ok','partial','empty')`
	args := []interface{}{days}
	if mkt != "" {
		query += ` AND i.market=?`
		args = append(args, mkt)
	}
	query += ` GROUP BY i.symbol, i.market ORDER BY COUNT(DISTINCT p.trade_date) DESC, MAX(p.trade_date) DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err == nil {
		defer rows.Close()
		items := []map[string]interface{}{}
		for rows.Next() {
			var sym, m, first, last string
			var sig sql.NullString
			var cnt int
			var score sql.NullFloat64
			if rows.Scan(&sym, &m, &first, &last, &cnt, &score, &sig) == nil {
				x := map[string]interface{}{
					"symbol":              sym,
					"market":              m,
					"firstRecommended":    first,
					"lastRecommended":     last,
					"recommendationCount": cnt,
					"signal":              strings.TrimSpace(sig.String),
				}
				setOptFloat(x, "latestPickScore", score)
				items = append(items, x)
			}
		}
		if rows.Err() == nil {
			out["ranking"] = items
		}
	}
	if out["ranking"] == nil {
		out["ranking"] = []map[string]interface{}{}
	}
	return out
}

// ToolResearchDebate returns latest rating plus the latest available structured debate.
func (s *Store) ToolResearchDebate(ctx context.Context, symbol, market string) map[string]interface{} {
	normMkt := s.inferStoreToolMarket(ctx, symbol, market)
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	out := map[string]interface{}{"symbol": sym, "market": normMkt}
	if s == nil || s.db == nil || sym == "" {
		out["error"] = "研究数据源不可用或标的为空"
		return out
	}

	cands := contextSymbolCandidates(sym, normMkt)
	if r, ok := s.latestResearchRating(ctx, cands, normMkt); ok {
		rObj := map[string]interface{}{
			"rating":     r.Rating,
			"conclusion": r.Conclusion,
		}
		setOptFloat(rObj, "total_score", r.TotalScore)
		setOptFloat(rObj, "fwd_pe", r.FwdPE)
		setOptFloat(rObj, "target_price", r.TargetPrice)
		setOptFloat(rObj, "target_upside", r.TargetUpside)
		out["rating"] = rObj
	}

	for _, cand := range cands {
		var raw sql.NullString
		err := s.db.QueryRowContext(ctx, `
SELECT debate_json FROM research_company_rating_version
WHERE symbol=? AND market=? AND debate_json IS NOT NULL AND debate_json<>''
ORDER BY version_no DESC, id DESC LIMIT 1`, cand, normMkt).Scan(&raw)
		if err != nil {
			low := strings.ToLower(err.Error())
			if strings.Contains(low, "unknown column") && !strings.Contains(low, "debate_json") {
				err = s.db.QueryRowContext(ctx, `
SELECT debate_json FROM research_company_rating_version
WHERE symbol=? AND debate_json IS NOT NULL AND debate_json<>''
ORDER BY version_no DESC, id DESC LIMIT 1`, cand).Scan(&raw)
			}
		}
		if err == nil && raw.Valid && strings.TrimSpace(raw.String) != "" {
			var debate interface{}
			if json.Unmarshal([]byte(raw.String), &debate) == nil {
				out["debate"] = debate
			}
			break
		}
	}
	return out
}

// ToolFactorShap reads latest ML prediction, calibrated win probability, and SHAP attribution for a symbol.
func (s *Store) ToolFactorShap(ctx context.Context, symbol, market string) map[string]interface{} {
	normMkt := s.inferStoreToolMarket(ctx, symbol, market)
	out := map[string]interface{}{
		"symbol": strings.ToUpper(strings.TrimSpace(symbol)),
		"market": normMkt,
	}
	if s == nil || s.db == nil || strings.TrimSpace(symbol) == "" {
		out["error"] = "因子数据源不可用或标的为空"
		return out
	}

	cands := contextSymbolCandidates(symbol, normMkt)
	for _, cand := range cands {
		var td, modelVer, psiStatus, calMethod, shapRaw sql.NullString
		var ensScore, ridgeScore, lgbmScore, calProb, predExcess sql.NullFloat64
		if err := s.db.QueryRowContext(ctx, `
SELECT trade_date, model_version, ensemble_score, ridge_score, lgbm_score,
       pred_excess_pct, calibrated_prob, IFNULL(calibration_method,''), IFNULL(psi_status,'ok'), IFNULL(shap_json,'')
FROM algo_ml_prediction
WHERE market=? AND symbol=?
ORDER BY trade_date DESC LIMIT 1`, normMkt, cand).Scan(
			&td, &modelVer, &ensScore, &ridgeScore, &lgbmScore,
			&predExcess, &calProb, &calMethod, &psiStatus, &shapRaw,
		); err == nil && ensScore.Valid {
			ml := map[string]interface{}{
				"tradeDate":         td.String,
				"modelVersion":      modelVer.String,
				"psiStatus":         psiStatus.String,
				"calibrationMethod": calMethod.String,
			}
			setOptFloat(ml, "ensembleScore", ensScore)
			setOptFloat(ml, "ridgeScore", ridgeScore)
			setOptFloat(ml, "lgbmScore", lgbmScore)
			setOptFloat(ml, "predExcess5dPct", predExcess)
			setOptFloat(ml, "calibratedProb", calProb)
			if strings.TrimSpace(shapRaw.String) != "" {
				var shapParsed interface{}
				if json.Unmarshal([]byte(shapRaw.String), &shapParsed) == nil {
					ml["shap"] = shapParsed
				}
			}
			out["mlPrediction"] = ml
			break
		}
	}

	for _, cand := range cands {
		var sig, reco, sumTxt sql.NullString
		var fScore, pScore sql.NullFloat64
		var conf sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `
SELECT factor_score, pick_score, `+"`signal`"+`, IFNULL(recommendation,''), confidence, IFNULL(summary,'')
FROM market_stock_pick_item
WHERE market=? AND symbol=?
ORDER BY item_id DESC LIMIT 1`, normMkt, cand).Scan(&fScore, &pScore, &sig, &reco, &conf, &sumTxt); err == nil && pScore.Valid {
			pk := map[string]interface{}{
				"signal":         sig.String,
				"recommendation": reco.String,
				"confidence":     conf.Int64,
				"summary":        strings.TrimSpace(sumTxt.String),
			}
			setOptFloat(pk, "factorScore", fScore)
			setOptFloat(pk, "pickScore", pScore)
			out["latestPick"] = pk
			break
		}
	}
	return out
}

func setOptFloat(m map[string]interface{}, key string, v sql.NullFloat64) {
	if v.Valid {
		m[key] = v.Float64
	}
}
