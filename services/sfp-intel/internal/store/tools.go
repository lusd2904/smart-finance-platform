package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// ToolKlineIndicators reads trailing daily OHLCV bars for symbol/market and computes indicator stats.
func (s *Store) ToolKlineIndicators(ctx context.Context, symbol, market string, days int) map[string]interface{} {
	normMkt := normalizeContextMarket(market)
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
	normMkt := normalizeContextMarket(market)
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
		var asOf, lastTitle sql.NullString
		var score sql.NullFloat64
		var cnt sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `
SELECT DATE_FORMAT(as_of,'%Y-%m-%d'), score, news_count, IFNULL(last_title,'')
FROM algo_symbol_sentiment
WHERE symbol=? AND market=? AND as_of >= DATE_SUB(CURDATE(), INTERVAL 7 DAY)
ORDER BY as_of DESC LIMIT 1`, cand, normMkt).Scan(&asOf, &score, &cnt, &lastTitle); err == nil && score.Valid {
			out["sentiment"] = map[string]interface{}{
				"asOf":      asOf.String,
				"score":     score.Float64,
				"newsCount": cnt.Int64,
				"lastTitle": strings.TrimSpace(lastTitle.String),
			}
			break
		}
	}

	// 2) 资讯量突增事件
	var events []map[string]interface{}
	for _, cand := range cands {
		rows, err := s.db.QueryContext(ctx, `
SELECT DATE_FORMAT(day,'%Y-%m-%d'), IFNULL(news_count,0), IFNULL(ratio,0), IFNULL(sample_title,'')
FROM algo_news_event
WHERE symbol=? AND day >= DATE_SUB(CURDATE(), INTERVAL 14 DAY)
ORDER BY day DESC LIMIT ?`, cand, limit)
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
		_ = rows.Close()
		if len(events) > 0 {
			break
		}
	}
	out["newsEvents"] = events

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
	normMkt := normalizeContextMarket(market)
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
		_ = rows.Close()
		if len(periods) > 0 {
			break
		}
	}
	out["financialPeriods"] = periods

	for _, cand := range cands {
		var rating, conclusion sql.NullString
		var totalScore, fwdPE, targetPrice, targetUpside sql.NullFloat64
		if err := s.db.QueryRowContext(ctx, `
SELECT rating, total_score, fwd_pe, target_price, target_upside, IFNULL(conclusion,'')
FROM research_company_rating
WHERE symbol=?
ORDER BY batch_id DESC LIMIT 1`, cand).Scan(&rating, &totalScore, &fwdPE, &targetPrice, &targetUpside, &conclusion); err == nil && rating.Valid {
			rObj := map[string]interface{}{
				"rating":     rating.String,
				"conclusion": strings.TrimSpace(conclusion.String),
			}
			setOptFloat(rObj, "totalScore", totalScore)
			setOptFloat(rObj, "fwdPe", fwdPE)
			setOptFloat(rObj, "targetPrice", targetPrice)
			setOptFloat(rObj, "targetUpsidePct", targetUpside)
			out["researchRating"] = rObj
			break
		}
	}
	return out
}

// ToolFactorShap reads latest ML prediction, calibrated win probability, and SHAP attribution for a symbol.
func (s *Store) ToolFactorShap(ctx context.Context, symbol, market string) map[string]interface{} {
	normMkt := normalizeContextMarket(market)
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
