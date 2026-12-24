package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func (d *DB) ListFactorSnapshots(ctx context.Context, limit int) ([]map[string]interface{}, error) {
	if limit < 1 {
		limit = 80
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := d.sql.QueryContext(ctx, `
SELECT symbol, market, as_of, score_total, risk_level, trend_direction, alpha101_count,
       alpha158_count, alpha_json, create_time
FROM quant_factor_snapshot ORDER BY create_time DESC, snapshot_id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var symbol, market string
		var asOf sql.NullString
		var scoreTotal sql.NullFloat64
		var riskLevel, trendDirection sql.NullString
		var alpha101Count, alpha158Count sql.NullInt64
		var alphaJSON sql.NullString
		var createTime sql.NullTime
		if err := rows.Scan(&symbol, &market, &asOf, &scoreTotal, &riskLevel, &trendDirection,
			&alpha101Count, &alpha158Count, &alphaJSON, &createTime); err != nil {
			return nil, err
		}
		alphaCs := map[string]interface{}{}
		if alphaJSON.Valid && alphaJSON.String != "" {
			var alpha map[string]interface{}
			if json.Unmarshal([]byte(alphaJSON.String), &alpha) == nil {
				if cs, ok := alpha["alphaCs"].(map[string]interface{}); ok {
					alphaCs = cs
				}
			}
		}
		items = append(items, map[string]interface{}{
			"symbol": symbol, "market": market, "asOf": nullStr(asOf),
			"total": nullFloat(scoreTotal), "riskLevel": nullStr(riskLevel),
			"trendDirection": nullStr(trendDirection), "alpha101Count": nullInt(alpha101Count),
			"alpha158Count": nullInt(alpha158Count), "alphaCsCount": len(alphaCs),
			"alphaCs": alphaCs, "createTime": fmtTime(createTime),
		})
	}
	return items, rows.Err()
}

// FactorSnapshotOverview aggregates persisted quant_factor_snapshot rows so
// /quant/readmodel/overview can still populate alpha-snapshot overview cards
// when Longbridge readmodel cache is absent.
func (d *DB) FactorSnapshotOverview(ctx context.Context, limit int) (map[string]interface{}, error) {
	if d == nil || d.sql == nil {
		return nil, nil
	}
	items, err := d.ListFactorSnapshots(ctx, limit)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	asOf := ""
	alpha101Total := int64(0)
	alpha158Total := int64(0)
	scoreSum := 0.0
	scoreCnt := 0
	for _, it := range items {
		if v, ok := it["asOf"].(string); ok && v > asOf {
			asOf = v
		}
		if v, ok := it["alpha101Count"].(int64); ok {
			alpha101Total += v
		}
		if v, ok := it["alpha158Count"].(int64); ok {
			alpha158Total += v
		}
		if v, ok := it["total"].(float64); ok {
			scoreSum += v
			scoreCnt++
		}
	}
	var avgScore interface{}
	if scoreCnt > 0 {
		avgScore = round4(scoreSum / float64(scoreCnt))
	}
	return map[string]interface{}{
		"asOf":          asOf,
		"count":         len(items),
		"alpha101Total": alpha101Total,
		"alpha158Total": alpha158Total,
		"avgScore":      avgScore,
		"items":         items,
	}, nil
}

func (d *DB) FactorQCReport(ctx context.Context, market string) (map[string]interface{}, error) {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	items, latestAsOf, asOf, engine, symCount, err := queryFactorQCRowsP5(ctx, d.sql, mkt)
	degraded := false
	if IsMySQLUnknownColumn(err) {
		degraded = true
		items, latestAsOf, asOf, engine, symCount, err = queryFactorQCRowsLegacy(ctx, d.sql, mkt)
	}
	if err != nil {
		if IsMySQLMissingTable(err) || IsMySQLUnknownColumn(err) {
			degraded = true
			items = []map[string]interface{}{}
		} else {
			return nil, err
		}
	}
	_ = latestAsOf
	if engine == "" {
		engine = "alphalens-style-v3"
	}

	activeCnt, decayedCnt, prunedCnt, insuffCnt := 0, 0, 0, 0
	prunedSeen := map[string]bool{}
	prunedKeys := []string{}
	for _, it := range items {
		st, _ := it["qcStatus"].(string)
		switch st {
		case quantfactor.QCStatusPruned:
			prunedCnt++
			if fk, _ := it["factorKey"].(string); fk != "" && !prunedSeen[fk] {
				prunedSeen[fk] = true
				prunedKeys = append(prunedKeys, fk)
			}
		case quantfactor.QCStatusDecayed:
			decayedCnt++
		case quantfactor.QCStatusInsufficient:
			insuffCnt++
		default:
			activeCnt++
		}
	}
	sort.Strings(prunedKeys)
	trends := d.queryFactorQCTrendsSafe(ctx, mkt, 5, 12)

	msg := "暂无质检结果，请先运行因子质检"
	if len(items) > 0 {
		msg = "已加载最近一次质检"
	}
	out := map[string]interface{}{
		"ok": len(items) > 0, "engine": engine, "market": mkt,
		"asOf": asOf, "itemCount": len(items), "items": items, "message": msg,
		"summary": map[string]interface{}{
			"activeCount":       activeCnt,
			"decayedCount":      decayedCnt,
			"prunedCount":       prunedCnt,
			"insufficientCount": insuffCnt,
			"prunedKeys":        prunedKeys,
		},
		"trends":   trends,
		"degraded": degraded,
	}
	if symCount != nil {
		out["symbolCount"] = symCount
	}
	return out, nil
}

func buildFactorQCItem(
	factorKey, factorLabel, horizon string,
	icMean, icStd, ir, spread sql.NullFloat64,
	sampleDates, symbolCount sql.NullInt64,
	quantileJSON, payloadJSON, asOfVal sql.NullString,
	createTime sql.NullTime,
	qcStatus sql.NullString,
	weightMult, rollingIC sql.NullFloat64,
	failStreak sql.NullInt64,
	statusReason sql.NullString,
) (map[string]interface{}, string) {
	quantiles := map[string]interface{}{}
	if quantileJSON.Valid && quantileJSON.String != "" {
		_ = json.Unmarshal([]byte(quantileJSON.String), &quantiles)
	}
	payload := map[string]interface{}{}
	if payloadJSON.Valid && payloadJSON.String != "" {
		_ = json.Unmarshal([]byte(payloadJSON.String), &payload)
	}
	engine := ""
	if e, ok := payload["engine"].(string); ok && strings.TrimSpace(e) != "" {
		engine = strings.TrimSpace(e)
	}
	effStatus := strings.TrimSpace(qcStatus.String)
	if effStatus == "" {
		if ps, ok := payload["qcStatus"].(string); ok && strings.TrimSpace(ps) != "" {
			effStatus = strings.TrimSpace(ps)
		} else {
			effStatus = quantfactor.QCStatusActive
		}
	}
	var effMult interface{} = 1.0
	if weightMult.Valid {
		effMult = weightMult.Float64
	} else if pm, ok := payload["weightMult"]; ok && pm != nil {
		effMult = pm
	}
	effRollIC := nullFloat(rollingIC)
	if effRollIC == nil && payload["rollingIcMean"] != nil {
		effRollIC = payload["rollingIcMean"]
	}
	var effStreak int64
	if failStreak.Valid {
		effStreak = failStreak.Int64
	} else if fs, ok := payload["failStreak"].(float64); ok {
		effStreak = int64(fs)
	}
	effReason := strings.TrimSpace(statusReason.String)
	if effReason == "" {
		if pr, ok := payload["statusReason"].(string); ok {
			effReason = strings.TrimSpace(pr)
		}
	}

	item := map[string]interface{}{
		"factorKey": factorKey, "factorLabel": factorLabel,
		"family": payload["family"], "horizon": horizon,
		"icMean": nullFloat(icMean), "icStd": nullFloat(icStd), "ir": nullFloat(ir),
		"spread": nullFloat(spread), "sampleDates": nullInt(sampleDates),
		"symbolCount": nullInt(symbolCount), "quantiles": quantiles,
		"icPositiveRatio": payload["icPositiveRatio"], "ok": payload["ok"],
		"tStat": payload["tStat"], "pValue": payload["pValue"], "turnover": payload["turnover"],
		"qcStatus": effStatus, "weightMult": effMult,
		"rollingIcMean": effRollIC, "failStreak": effStreak, "statusReason": effReason,
		"asOf": nullStr(asOfVal), "createTime": fmtTime(createTime),
	}
	return item, engine
}

func queryFactorQCRowsP5(ctx context.Context, db *sql.DB, mkt string) ([]map[string]interface{}, string, interface{}, string, interface{}, error) {
	rows, err := db.QueryContext(ctx, `
SELECT factor_key, factor_label, horizon, ic_mean, ic_std, ir, spread, sample_dates,
       symbol_count, quantile_json, payload_json, as_of, create_time,
       qc_status, weight_mult, rolling_ic_mean, fail_streak, IFNULL(status_reason,'')
FROM quant_factor_qc WHERE market = ? AND as_of = (SELECT MAX(as_of) FROM quant_factor_qc WHERE market = ?)
ORDER BY create_time DESC LIMIT 200`, mkt, mkt)
	if err != nil {
		return nil, "", nil, "", nil, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	latestAsOf, engine := "", ""
	var asOf, symCount interface{}
	for rows.Next() {
		var factorKey, factorLabel, horizon string
		var icMean, icStd, ir, spread, weightMult, rollingIC sql.NullFloat64
		var sampleDates, symbolCount, failStreak sql.NullInt64
		var quantileJSON, payloadJSON, asOfVal, qcStatus, statusReason sql.NullString
		var createTime sql.NullTime
		if err := rows.Scan(&factorKey, &factorLabel, &horizon, &icMean, &icStd, &ir, &spread,
			&sampleDates, &symbolCount, &quantileJSON, &payloadJSON, &asOfVal, &createTime,
			&qcStatus, &weightMult, &rollingIC, &failStreak, &statusReason); err != nil {
			return nil, "", nil, "", nil, err
		}
		curAsOf := strings.TrimSpace(asOfVal.String)
		if latestAsOf == "" && curAsOf != "" {
			latestAsOf = curAsOf
		}
		if latestAsOf != "" && curAsOf != latestAsOf {
			continue
		}
		item, itemEng := buildFactorQCItem(
			factorKey, factorLabel, horizon, icMean, icStd, ir, spread,
			sampleDates, symbolCount, quantileJSON, payloadJSON, asOfVal, createTime,
			qcStatus, weightMult, rollingIC, failStreak, statusReason,
		)
		if engine == "" && itemEng != "" {
			engine = itemEng
		}
		if symCount == nil && item["symbolCount"] != nil {
			symCount = item["symbolCount"]
		}
		if asOf == nil {
			asOf = item["asOf"]
		}
		items = append(items, item)
	}
	return items, latestAsOf, asOf, engine, symCount, rows.Err()
}

func queryFactorQCRowsLegacy(ctx context.Context, db *sql.DB, mkt string) ([]map[string]interface{}, string, interface{}, string, interface{}, error) {
	rows, err := db.QueryContext(ctx, `
SELECT factor_key, factor_label, horizon, ic_mean, ic_std, ir, spread, sample_dates,
       symbol_count, quantile_json, payload_json, as_of, create_time
FROM quant_factor_qc WHERE market = ? AND as_of = (SELECT MAX(as_of) FROM quant_factor_qc WHERE market = ?)
ORDER BY create_time DESC LIMIT 200`, mkt, mkt)
	if err != nil {
		return nil, "", nil, "", nil, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	latestAsOf, engine := "", ""
	var asOf, symCount interface{}
	for rows.Next() {
		var factorKey, factorLabel, horizon string
		var icMean, icStd, ir, spread sql.NullFloat64
		var sampleDates, symbolCount sql.NullInt64
		var quantileJSON, payloadJSON, asOfVal sql.NullString
		var createTime sql.NullTime
		if err := rows.Scan(&factorKey, &factorLabel, &horizon, &icMean, &icStd, &ir, &spread,
			&sampleDates, &symbolCount, &quantileJSON, &payloadJSON, &asOfVal, &createTime); err != nil {
			return nil, "", nil, "", nil, err
		}
		curAsOf := strings.TrimSpace(asOfVal.String)
		if latestAsOf == "" && curAsOf != "" {
			latestAsOf = curAsOf
		}
		if latestAsOf != "" && curAsOf != latestAsOf {
			continue
		}
		item, itemEng := buildFactorQCItem(
			factorKey, factorLabel, horizon, icMean, icStd, ir, spread,
			sampleDates, symbolCount, quantileJSON, payloadJSON, asOfVal, createTime,
			sql.NullString{}, sql.NullFloat64{}, sql.NullFloat64{}, sql.NullInt64{}, sql.NullString{},
		)
		if engine == "" && itemEng != "" {
			engine = itemEng
		}
		if symCount == nil && item["symbolCount"] != nil {
			symCount = item["symbolCount"]
		}
		if asOf == nil {
			asOf = item["asOf"]
		}
		items = append(items, item)
	}
	return items, latestAsOf, asOf, engine, symCount, rows.Err()
}

func (d *DB) queryFactorQCTrendsSafe(ctx context.Context, mkt string, horizon, limit int) map[string]interface{} {
	res, err := d.FactorQCHistory(ctx, mkt, horizon, limit)
	if err != nil || res == nil {
		return map[string]interface{}{
			"market": mkt, "horizon": horizon,
			"dates": []string{}, "series": []map[string]interface{}{},
		}
	}
	return res
}

// FactorQCHistory reads rolling historical IC series from quant_factor_qc_history.
func (d *DB) FactorQCHistory(ctx context.Context, market string, horizon, limit int, factorKeys ...string) (map[string]interface{}, error) {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	if horizon <= 0 {
		horizon = 5
	}
	if limit < 1 {
		limit = 12
	} else if limit > 30 {
		limit = 30
	}
	empty := map[string]interface{}{
		"market": mkt, "horizon": horizon,
		"dates": []string{}, "series": []map[string]interface{}{},
	}
	if d == nil || d.sql == nil {
		return empty, nil
	}
	factorKey := ""
	if len(factorKeys) > 0 {
		factorKey = strings.TrimSpace(factorKeys[0])
	}
	rows, err := d.sql.QueryContext(ctx, `
SELECT factor_key, IFNULL(factor_label, factor_key), IFNULL(family,''), as_of,
       ic_mean, IFNULL(qc_status,'active'), weight_mult
FROM quant_factor_qc_history
WHERE market = ? AND horizon = ?
  AND as_of IN (SELECT as_of FROM (SELECT DISTINCT as_of FROM quant_factor_qc_history WHERE market = ? AND horizon = ? ORDER BY as_of DESC LIMIT ?) recent_dates)
  AND (? = '' OR factor_key = ?)
ORDER BY as_of DESC, factor_key ASC`, mkt, horizon, mkt, horizon, limit, factorKey, factorKey)
	if err != nil {
		return empty, err
	}
	defer rows.Close()

	type histPoint struct {
		factorKey, label, family, asOf, status string
		ic                                     *float64
		mult                                   float64
	}
	var pts []histPoint
	dateSet := map[string]bool{}
	datesDesc := []string{}
	for rows.Next() {
		var p histPoint
		var ic sql.NullFloat64
		if err := rows.Scan(&p.factorKey, &p.label, &p.family, &p.asOf, &ic, &p.status, &p.mult); err != nil {
			return empty, err
		}
		if ic.Valid {
			v := ic.Float64
			p.ic = &v
		}
		if !dateSet[p.asOf] {
			if len(datesDesc) >= limit {
				continue
			}
			dateSet[p.asOf] = true
			datesDesc = append(datesDesc, p.asOf)
		}
		pts = append(pts, p)
	}
	if err := rows.Err(); err != nil {
		return empty, err
	}
	if len(datesDesc) == 0 {
		return empty, nil
	}

	dates := make([]string, len(datesDesc))
	for i := range datesDesc {
		dates[i] = datesDesc[len(datesDesc)-1-i]
	}
	dateIdx := make(map[string]int, len(dates))
	for i, dt := range dates {
		dateIdx[dt] = i
	}

	type seriesAcc struct {
		key, label, family, latestStatus string
		latestMult                       float64
		values                           []interface{}
		statuses                         []string
		mults                            []interface{}
	}
	byKey := map[string]*seriesAcc{}
	for _, p := range pts {
		if factorKey == "" && p.family != "composite" && p.family != "family" && p.family != "multiSource" {
			continue
		}
		di, ok := dateIdx[p.asOf]
		if !ok {
			continue
		}
		acc := byKey[p.factorKey]
		if acc == nil {
			acc = &seriesAcc{
				key: p.factorKey, label: p.label, family: p.family,
				latestStatus: p.status, latestMult: p.mult,
				values:   make([]interface{}, len(dates)),
				statuses: make([]string, len(dates)),
				mults:    make([]interface{}, len(dates)),
			}
			byKey[p.factorKey] = acc
		}
		if p.ic != nil {
			acc.values[di] = *p.ic
		}
		acc.statuses[di] = p.status
		acc.mults[di] = p.mult
		if di == len(dates)-1 {
			acc.latestStatus = p.status
			acc.latestMult = p.mult
		}
	}

	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	series := make([]map[string]interface{}, 0, len(keys))
	for _, k := range keys {
		acc := byKey[k]
		series = append(series, map[string]interface{}{
			"factorKey":    acc.key,
			"factorLabel":  acc.label,
			"family":       acc.family,
			"values":       acc.values,
			"statuses":     acc.statuses,
			"mults":        acc.mults,
			"latestStatus": acc.latestStatus,
			"latestMult":   acc.latestMult,
		})
	}
	return map[string]interface{}{
		"market":  mkt,
		"horizon": horizon,
		"dates":   dates,
		"series":  series,
	}, nil
}

// LoadSymbolMultiSource loads latest single-symbol multi-source signals gracefully for FactorCompute.
func (d *DB) LoadSymbolMultiSource(ctx context.Context, symbol, market string) quantfactor.MultiSourceInputs {
	var in quantfactor.MultiSourceInputs
	if d == nil || d.sql == nil || strings.TrimSpace(symbol) == "" {
		return in
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	cands := symbolSentimentCandidates(symbol, mkt)
	if len(cands) == 0 {
		return in
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(cands)), ",")
	symArgs := make([]interface{}, 0, len(cands))
	for _, c := range cands {
		symArgs = append(symArgs, c)
	}

	// 1. Research rating fundamentals
	var tot, val, gro, fin, moat, upside, mcapB sql.NullFloat64
	fundArgs := append([]interface{}{mkt}, symArgs...)
	if err := d.sql.QueryRowContext(ctx, `
SELECT total_score, score_valuation, score_growth, score_financial, score_moat, target_upside, market_cap_b
FROM research_company_rating
WHERE market = ? AND symbol IN (`+ph+`) AND total_score IS NOT NULL
ORDER BY id DESC LIMIT 1`, fundArgs...).Scan(&tot, &val, &gro, &fin, &moat, &upside, &mcapB); err == nil && tot.Valid {
		in.HasFundamental = true
		in.RatingScore = tot.Float64
		if in.RatingScore <= 30 {
			in.RatingScore *= 100.0 / 30.0
		}
		in.ValuationScore = val.Float64
		in.GrowthScore = gro.Float64
		if in.ValuationScore <= 5 {
			in.ValuationScore *= 20
		}
		if in.GrowthScore <= 5 {
			in.GrowthScore *= 20
		}
		if fin.Valid && fin.Float64 <= 5 {
			fin.Float64 *= 20
		}
		if moat.Valid && moat.Float64 <= 5 {
			moat.Float64 *= 20
		}
		if fin.Valid && moat.Valid {
			in.QualityScore = (fin.Float64 + moat.Float64) / 2.0
		} else if fin.Valid {
			in.QualityScore = fin.Float64
		} else if moat.Valid {
			in.QualityScore = moat.Float64
		}
		in.TargetUpside = upside.Float64
		if in.TargetUpside >= -3 && in.TargetUpside <= 3 {
			in.TargetUpside *= 100
		}
		in.MarketCapB = mcapB.Float64
	}

	// 2. P4 extended sentiment & ABSA / propagation signals
	sentArgs := append([]interface{}{mkt}, symArgs...)
	var sScore, tsZ, csR, div, absaS, propS sql.NullFloat64
	err := d.sql.QueryRowContext(ctx, `
SELECT score, ts_zscore, cs_rank, divergence, absa_score, propagated_score
FROM algo_symbol_sentiment
WHERE market = ? AND symbol IN (`+ph+`)
ORDER BY as_of DESC LIMIT 1`, sentArgs...).Scan(&sScore, &tsZ, &csR, &div, &absaS, &propS)
	if err == nil && sScore.Valid {
		in.HasSentiment = true
		in.SentimentScore = sScore.Float64
		in.TSZScore = tsZ.Float64
		in.CSRank = csR.Float64
		in.Divergence = div.Float64
		in.ABSAScore = absaS.Float64
		in.PropagatedScore = propS.Float64
	} else if IsMySQLUnknownColumn(err) && d.sql.QueryRowContext(ctx, `
SELECT score FROM algo_symbol_sentiment
WHERE market = ? AND symbol IN (`+ph+`)
ORDER BY as_of DESC LIMIT 1`, sentArgs...).Scan(&sScore) == nil && sScore.Valid {
		in.HasSentiment = true
		in.SentimentScore = sScore.Float64
	}

	// 3. Sector flow & heat anomaly
	var anomScore, tz, anomChg sql.NullFloat64
	hasAnom := d.sql.QueryRowContext(ctx, `
SELECT score, turnover_z, change_pct FROM algo_heat_anomaly
WHERE market = ? AND symbol IN (`+ph+`)
ORDER BY trade_date DESC LIMIT 1`, sentArgs...).Scan(&anomScore, &tz, &anomChg) == nil
	var snapHeat, snapChg sql.NullFloat64
	var ind sql.NullString
	hasSnap := d.sql.QueryRowContext(ctx, `
SELECT IFNULL(heat_score,0), IFNULL(change_pct,0), IFNULL(industry,'') FROM market_heat_snapshot
WHERE market = ? AND symbol IN (`+ph+`)
ORDER BY trade_date DESC LIMIT 1`, sentArgs...).Scan(&snapHeat, &snapChg, &ind) == nil
	if hasAnom || hasSnap {
		in.HasSectorFlow = true
		in.AnomalyScore = anomScore.Float64
		in.TurnoverZ = tz.Float64
		if ind.Valid && strings.TrimSpace(ind.String) != "" {
			var sectorChange sql.NullFloat64
			err := d.sql.QueryRowContext(ctx, `SELECT turn_weighted_chg FROM market_sector_daily WHERE market=? AND sector_name=? ORDER BY trade_date DESC LIMIT 1`, mkt, ind.String).Scan(&sectorChange)
			if err == nil && sectorChange.Valid {
				in.SectorChangePct = sectorChange.Float64
			} else if errors.Is(err, sql.ErrNoRows) || IsMySQLMissingTable(err) || IsMySQLUnknownColumn(err) {
				err = d.sql.QueryRowContext(ctx, `SELECT AVG(IFNULL(h.change_pct,0)) FROM market_heat_snapshot h WHERE h.market=? AND h.industry=? AND h.trade_date=(SELECT MAX(trade_date) FROM market_heat_snapshot WHERE market=?)`, mkt, ind.String, mkt).Scan(&sectorChange)
				if err == nil && sectorChange.Valid {
					in.SectorChangePct = sectorChange.Float64
				}
			}
		}
		in.SectorHeatScore = snapHeat.Float64
	}
	return in
}

func (d *DB) QuantWatchlistPage(ctx context.Context, userID int64, symbol, market, enabled string, pageNum, pageSize int) (Page, error) {
	where := []string{"user_id = ?"}
	args := []interface{}{userID}
	if symbol != "" {
		where = append(where, "symbol LIKE ?")
		args = append(args, likeArg(symbol))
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
	total, err := countQuery(ctx, d.sql, "SELECT COUNT(*) FROM quant_watchlist WHERE "+w, args...)
	if err != nil {
		return Page{}, err
	}
	page := paginate(pageNum, pageSize, total)
	offset := (page.PageNum - 1) * page.PageSize
	query := fmt.Sprintf(`
SELECT id, user_id, symbol, market, note, enabled, create_time
FROM quant_watchlist WHERE %s ORDER BY create_time DESC LIMIT ? OFFSET ?`, w)
	args = append(args, page.PageSize, offset)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	page.Rows = []map[string]interface{}{}
	for rows.Next() {
		var id, uid int64
		var symbolVal, marketVal, enabledVal string
		var note sql.NullString
		var createTime sql.NullTime
		if err := rows.Scan(&id, &uid, &symbolVal, &marketVal, &note, &enabledVal, &createTime); err != nil {
			return Page{}, err
		}
		page.Rows = append(page.Rows, map[string]interface{}{
			"id": id, "userId": uid, "symbol": symbolVal, "market": marketVal,
			"note": nullStr(note), "enabled": enabledVal, "createTime": fmtTime(createTime),
		})
	}
	return page, rows.Err()
}

func (d *DB) AddQuantWatchlist(ctx context.Context, userID int64, symbol, market, note string) error {
	_, err := d.sql.ExecContext(ctx, `
INSERT INTO quant_watchlist (user_id, symbol, market, note, enabled, create_time)
VALUES (?, ?, ?, ?, '1', NOW())
ON DUPLICATE KEY UPDATE note=VALUES(note), enabled='1'`,
		userID, strings.ToUpper(symbol), strings.ToUpper(market), note)
	return err
}

func (d *DB) DeleteQuantWatchlist(ctx context.Context, userID int64, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := strings.Repeat("?,", len(ids))
	placeholders = placeholders[:len(placeholders)-1]
	args := []interface{}{userID}
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := d.sql.ExecContext(ctx,
		fmt.Sprintf("DELETE FROM quant_watchlist WHERE user_id = ? AND id IN (%s)", placeholders), args...)
	return err
}

func (d *DB) StrategyHistoryPage(ctx context.Context, userID int64, profile, begin, end string, pageNum, pageSize int) (Page, error) {
	where := []string{"user_id = ?"}
	args := []interface{}{userID}
	if profile != "" {
		where = append(where, "strategy_profile = ?")
		args = append(args, profile)
	}
	if begin != "" && end != "" {
		where = append(where, "create_time BETWEEN ? AND ?")
		args = append(args, begin+" 00:00:00", end+" 23:59:59")
	}
	w := strings.Join(where, " AND ")
	total, err := countQuery(ctx, d.sql, "SELECT COUNT(*) FROM quant_strategy_run WHERE "+w, args...)
	if err != nil {
		return Page{}, err
	}
	page := paginate(pageNum, pageSize, total)
	offset := (page.PageNum - 1) * page.PageSize
	query := fmt.Sprintf(`
SELECT run_id, cycle_id, user_id, strategy_profile, symbols_count, signal_count, create_time
FROM quant_strategy_run WHERE %s ORDER BY create_time DESC LIMIT ? OFFSET ?`, w)
	args = append(args, page.PageSize, offset)
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return Page{}, err
	}
	defer rows.Close()
	page.Rows = []map[string]interface{}{}
	for rows.Next() {
		var runID, uid int64
		var cycleID, profileVal sql.NullString
		var symbolsCount, signalCount int
		var createTime sql.NullTime
		if err := rows.Scan(&runID, &cycleID, &uid, &profileVal, &symbolsCount, &signalCount, &createTime); err != nil {
			return Page{}, err
		}
		page.Rows = append(page.Rows, map[string]interface{}{
			"runId": runID, "cycleId": nullStr(cycleID), "userId": uid,
			"strategyProfile": nullStr(profileVal), "symbolsCount": symbolsCount,
			"signalCount": signalCount, "createTime": fmtTime(createTime),
		})
	}
	return page, rows.Err()
}

func (d *DB) ScanRuns(ctx context.Context, userID int64, limit int) (map[string]interface{}, error) {
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := d.sql.QueryContext(ctx, `
SELECT run_id, cycle_id, strategy_profile, symbols_count, signal_count, create_time
FROM quant_strategy_run WHERE user_id = ? ORDER BY create_time DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	opportunityTotal := 0
	for rows.Next() {
		var runID int64
		var cycleID, profile sql.NullString
		var symbolsCount, signalCount int
		var createTime sql.NullTime
		if err := rows.Scan(&runID, &cycleID, &profile, &symbolsCount, &signalCount, &createTime); err != nil {
			return nil, err
		}
		started := fmtTime(createTime)
		items = append(items, map[string]interface{}{
			"runId": runID, "cycleId": nullStr(cycleID), "status": "completed",
			"reason": "executed", "message": fmt.Sprintf("评估%d个标的，产出%d个可执行信号", symbolsCount, signalCount),
			"strategyProfile": nullStr(profile), "targetCount": symbolsCount, "evaluatedCount": symbolsCount,
			"opportunityCount": signalCount, "submittedCount": 0, "skippedCount": 0,
			"signalCount": signalCount, "startedAt": started, "finishedAt": started,
			"source": "manual_or_scheduler",
		})
		opportunityTotal += signalCount
	}
	return map[string]interface{}{
		"items": items,
		"summary": map[string]interface{}{
			"recordCount": len(items), "completedCount": len(items),
			"opportunityCount": opportunityTotal, "submittedCount": 0,
		},
		"limit": limit,
	}, rows.Err()
}

func (d *DB) ScanRunDetail(ctx context.Context, userID int64, isAdmin bool, cycleOrRunID string) (map[string]interface{}, error) {
	var runID int64
	var cycleID, profile sql.NullString
	var symbolsCount, signalCount int
	var createTime sql.NullTime
	var err error
	if isDigits(cycleOrRunID) {
		if isAdmin {
			err = d.sql.QueryRowContext(ctx, `
SELECT run_id, cycle_id, strategy_profile, symbols_count, signal_count, create_time
FROM quant_strategy_run WHERE run_id = ?`, cycleOrRunID).Scan(
				&runID, &cycleID, &profile, &symbolsCount, &signalCount, &createTime)
		} else {
			err = d.sql.QueryRowContext(ctx, `
SELECT run_id, cycle_id, strategy_profile, symbols_count, signal_count, create_time
FROM quant_strategy_run WHERE run_id = ? AND user_id = ?`, cycleOrRunID, userID).Scan(
				&runID, &cycleID, &profile, &symbolsCount, &signalCount, &createTime)
		}
	}
	if err == sql.ErrNoRows || !isDigits(cycleOrRunID) {
		if isAdmin {
			err = d.sql.QueryRowContext(ctx, `
SELECT run_id, cycle_id, strategy_profile, symbols_count, signal_count, create_time
FROM quant_strategy_run WHERE cycle_id = ? ORDER BY create_time DESC LIMIT 1`, cycleOrRunID).Scan(
				&runID, &cycleID, &profile, &symbolsCount, &signalCount, &createTime)
		} else {
			err = d.sql.QueryRowContext(ctx, `
SELECT run_id, cycle_id, strategy_profile, symbols_count, signal_count, create_time
FROM quant_strategy_run WHERE cycle_id = ? AND user_id = ? ORDER BY create_time DESC LIMIT 1`, cycleOrRunID, userID).Scan(
				&runID, &cycleID, &profile, &symbolsCount, &signalCount, &createTime)
		}
	}
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("扫描记录不存在")
	}
	if err != nil {
		return nil, err
	}
	sigQuery := "SELECT symbol, `signal`, score, confidence, reason, factor_json FROM quant_strategy_signal WHERE run_id = ?"
	sigArgs := []interface{}{runID}
	if !isAdmin {
		sigQuery += ` AND user_id = ?`
		sigArgs = append(sigArgs, userID)
	}
	sigQuery += ` ORDER BY score DESC`
	sigRows, err := d.sql.QueryContext(ctx, sigQuery, sigArgs...)
	if err != nil {
		return nil, err
	}
	defer sigRows.Close()
	opportunities := []map[string]interface{}{}
	candidates := []map[string]interface{}{}
	skipped := []map[string]interface{}{}
	for sigRows.Next() {
		var symbol, signalVal string
		var score sql.NullFloat64
		var confidence sql.NullInt64
		var reason, factorJSON sql.NullString
		if err := sigRows.Scan(&symbol, &signalVal, &score, &confidence, &reason, &factorJSON); err != nil {
			return nil, err
		}
		factor := map[string]interface{}{}
		if factorJSON.Valid && factorJSON.String != "" {
			_ = json.Unmarshal([]byte(factorJSON.String), &factor)
		}
		scoreObj, _ := factor["score"].(map[string]interface{})
		row := map[string]interface{}{
			"symbol": symbol, "side": signalVal, "isOpportunity": signalVal == "BUY",
			"confidence": nullInt(confidence), "score": nullFloat(score),
			"riskLevel": scoreObj["riskLevel"], "reason": nullStr(reason),
		}
		candidates = append(candidates, row)
		if signalVal == "BUY" {
			opportunities = append(opportunities, row)
		} else {
			skipped = append(skipped, map[string]interface{}{
				"symbol": symbol, "skipReason": nullStr(reason),
			})
		}
	}
	started := fmtTime(createTime)
	return map[string]interface{}{
		"runId": runID, "cycleId": nullStr(cycleID), "strategyProfile": nullStr(profile),
		"status": "completed", "targetCount": symbolsCount, "evaluatedCount": symbolsCount,
		"opportunityCount": len(opportunities), "signalCount": signalCount,
		"startedAt": started, "finishedAt": started,
		"candidates": candidates, "opportunities": opportunities, "skipped": skipped,
	}, sigRows.Err()
}

func (d *DB) SymbolLatestScan(ctx context.Context, userID int64, symbol, market string) (map[string]interface{}, error) {
	symUp := strings.ToUpper(strings.TrimSpace(symbol))
	mktUp := strings.ToUpper(strings.TrimSpace(market))
	candidates := []string{symUp}
	if norm := NormalizeDetailSymbol(symUp, mktUp); norm != "" && norm != symUp {
		candidates = append(candidates, norm)
	}
	ph := strings.Repeat("?,", len(candidates))
	ph = ph[:len(ph)-1]
	args := make([]interface{}, 0, len(candidates)+1)
	args = append(args, userID)
	for _, c := range candidates {
		args = append(args, c)
	}
	rows, err := d.sql.QueryContext(ctx, `
SELECT s.run_id, r.cycle_id, r.strategy_profile, s.symbol, s.signal, s.score, s.confidence, s.reason, s.factor_json, s.create_time
FROM quant_strategy_signal s
JOIN quant_strategy_run r ON r.run_id = s.run_id
WHERE s.user_id = ? AND s.symbol IN (`+ph+`) AND r.strategy_profile IS NOT NULL
ORDER BY s.create_time DESC, s.signal_id DESC LIMIT 10`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var runID int64
		var cycleID, profile sql.NullString
		var rowSym, signalVal string
		var score sql.NullFloat64
		var confidence sql.NullInt64
		var reason, factorJSON sql.NullString
		var createTime sql.NullTime
		if err := rows.Scan(&runID, &cycleID, &profile, &rowSym, &signalVal, &score, &confidence, &reason, &factorJSON, &createTime); err != nil {
			return nil, err
		}
		factor := map[string]interface{}{}
		if factorJSON.Valid && factorJSON.String != "" {
			_ = json.Unmarshal([]byte(factorJSON.String), &factor)
		}
		if mktUp != "" && !signalMatchesMarket(rowSym, factor, mktUp) {
			continue
		}
		return map[string]interface{}{
			"symbol": symUp, "market": mktUp,
			"runId": runID, "cycleId": nullStr(cycleID), "strategyProfile": nullStr(profile),
			"signal": signalVal, "score": nullFloat(score), "confidence": nullInt(confidence),
			"reason": nullStr(reason), "factor": factor, "createTime": fmtTime(createTime),
		}, rows.Err()
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"symbol": symUp, "market": mktUp,
		"empty": true, "message": "暂无扫描记录",
	}, nil
}

func signalMatchesMarket(rowSym string, factor map[string]interface{}, wantMarket string) bool {
	if fm, ok := factor["market"].(string); ok && strings.TrimSpace(fm) != "" {
		return strings.EqualFold(strings.TrimSpace(fm), wantMarket)
	}
	sym := strings.ToUpper(strings.TrimSpace(rowSym))
	switch {
	case strings.HasSuffix(sym, ".HK"):
		return wantMarket == "HK"
	case strings.HasSuffix(sym, ".SH"), strings.HasSuffix(sym, ".SZ"), strings.HasSuffix(sym, ".BJ"):
		return wantMarket == "CN"
	case strings.HasSuffix(sym, ".US"):
		return wantMarket == "US"
	}
	return true
}

func (d *DB) DailyListLatest(ctx context.Context, userID int64) (map[string]interface{}, error) {
	var listID int64
	var scanDate, tradeDate time.Time
	var profile, status string
	var autoEnabled string
	var itemCount int
	var message sql.NullString
	var createTime, updateTime sql.NullTime
	err := d.sql.QueryRowContext(ctx, `
SELECT list_id, scan_date, trade_date, profile, status, auto_enabled, item_count, message, create_time, update_time
FROM quant_daily_list WHERE user_id = ? ORDER BY trade_date DESC, list_id DESC LIMIT 1`, userID).Scan(
		&listID, &scanDate, &tradeDate, &profile, &status, &autoEnabled, &itemCount, &message, &createTime, &updateTime)
	if err == sql.ErrNoRows {
		return map[string]interface{}{"empty": true, "message": "暂无次日策略清单"}, nil
	}
	if err != nil {
		return nil, err
	}
	itemRows, err := d.sql.QueryContext(ctx,
		"SELECT item_id, symbol, market, name, `signal`, score, confidence, reason, selected, auto_trade, status, side, quantity, price, order_id, error FROM quant_daily_list_item WHERE list_id = ? ORDER BY score DESC",
		listID)
	if err != nil {
		return nil, err
	}
	defer itemRows.Close()
	items := []map[string]interface{}{}
	for itemRows.Next() {
		var itemID int64
		var symbolVal, marketVal, signalVal, statusVal, side string
		var name, reason, orderID, errMsg sql.NullString
		var score, price sql.NullFloat64
		var confidence, quantity sql.NullInt64
		var selected, autoTrade string
		if err := itemRows.Scan(&itemID, &symbolVal, &marketVal, &name, &signalVal, &score, &confidence,
			&reason, &selected, &autoTrade, &statusVal, &side, &quantity, &price, &orderID, &errMsg); err != nil {
			return nil, err
		}
		items = append(items, map[string]interface{}{
			"itemId": itemID, "symbol": symbolVal, "market": marketVal, "name": nullStr(name),
			"signal": signalVal, "score": nullFloat(score), "confidence": nullInt(confidence),
			"reason": nullStr(reason), "selected": selected == "1", "autoTrade": autoTrade == "1",
			"status": statusVal, "side": side,
			"quantity": nullInt(quantity), "price": nullFloat(price),
			"orderId": nullStr(orderID), "error": nullStr(errMsg),
		})
	}
	return map[string]interface{}{
		"list": map[string]interface{}{
			"listId": listID, "scanDate": scanDate.Format("2006-01-02"),
			"tradeDate": tradeDate.Format("2006-01-02"), "profile": profile, "status": status,
			"autoEnabled": autoEnabled == "1", "itemCount": itemCount, "message": nullStr(message),
			"createTime": fmtTime(createTime), "updateTime": fmtTime(updateTime), "items": items,
		},
	}, itemRows.Err()
}

func (d *DB) ActiveModelWeights(ctx context.Context, market string) map[string]float64 {
	if d == nil || d.sql == nil {
		return nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	var raw []byte
	err := d.sql.QueryRowContext(ctx, `
SELECT params FROM algo_model_versions
WHERE learner = 'pick_weights' AND market = ? AND active = 1
ORDER BY id DESC LIMIT 1`, mkt).Scan(&raw)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var wrapped struct {
		Weights map[string]float64 `json:"weights"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && len(wrapped.Weights) > 0 {
		return wrapped.Weights
	}
	var direct map[string]float64
	if json.Unmarshal(raw, &direct) == nil && len(direct) > 0 {
		return direct
	}
	return nil
}

func (d *DB) GetSymbolAlphaCs(ctx context.Context, symbol, market string) map[string]interface{} {
	out := map[string]interface{}{}
	if d == nil || d.sql == nil {
		return out
	}
	var alphaJSON sql.NullString
	err := d.sql.QueryRowContext(ctx, `
SELECT alpha_json FROM quant_factor_snapshot
WHERE symbol = ? AND market = ?
ORDER BY create_time DESC, snapshot_id DESC LIMIT 1`,
		strings.ToUpper(strings.TrimSpace(symbol)), strings.ToUpper(strings.TrimSpace(market))).Scan(&alphaJSON)
	if err != nil || !alphaJSON.Valid || alphaJSON.String == "" {
		return out
	}
	var alpha map[string]interface{}
	if json.Unmarshal([]byte(alphaJSON.String), &alpha) == nil {
		if cs, ok := alpha["alphaCs"].(map[string]interface{}); ok && cs != nil {
			return cs
		}
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
