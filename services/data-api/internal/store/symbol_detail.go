package store

// 标的详情预计算读取（detail-agent 2026-10-30）
// 数据由 v4 market-worker symbol_detail_snapshot 收盘后写入 market_symbol_detail_snapshot；
// data-api 只读。

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

var detailBJ = time.FixedZone("CST", 8*3600)

// NormalizeDetailSymbol 港股统一为 0700.HK 形式（库内规范写法），其他市场大写原样。
func NormalizeDetailSymbol(symbol, market string) string {
	s := strings.ToUpper(strings.TrimSpace(symbol))
	if strings.ToUpper(market) == "HK" && !strings.HasSuffix(s, ".HK") {
		s = strings.TrimLeft(s, "0")
		for len(s) < 4 {
			s = "0" + s
		}
		s += ".HK"
	}
	return s
}

// DetailUTCToBeijing 库内 DATETIME 为 UTC（驱动按零偏移解析），转北京时间字符串。
func DetailUTCToBeijing(t time.Time) string {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.UTC).In(detailBJ).Format("2006-01-02 15:04:05")
}

// SymbolDetailSnapshot 返回 nil,nil 表示无预计算数据。
func (d *DB) SymbolDetailSnapshot(ctx context.Context, symbol, market string) (map[string]interface{}, error) {
	var tradeDate, prevTradeDate, trend, trendLabel, prevTrend, splitAdj, signals, calcSession sql.NullString
	var open, high, low, closeP, prevClose, vol, turnover, chg, chgPct sql.NullFloat64
	var ma5, ma10, ma20, ma60, ma120, ma250, dif, dea, hist, rsi, atr, momPct, momScore, sup, res, h52, l52 sql.NullFloat64
	var bars sql.NullInt64
	var updated sql.NullTime
	err := d.sql.QueryRowContext(ctx, `
SELECT trade_date, prev_trade_date, open_price, high_price, low_price, close_price, prev_close, volume, turnover,
       change_amt, change_pct, ma5, ma10, ma20, ma60, ma120, ma250, macd_dif, macd_dea, macd_hist, rsi14, atr14,
       momentum_pct, momentum_score, trend, trend_label, prev_trend, support_price, resistance_price, high_52w, low_52w,
       bars, split_adjusted, signals_json, calc_session, updated_at
FROM market_symbol_detail_snapshot WHERE market = ? AND symbol = ?`,
		strings.ToUpper(market), NormalizeDetailSymbol(symbol, market)).Scan(
		&tradeDate, &prevTradeDate, &open, &high, &low, &closeP, &prevClose, &vol, &turnover,
		&chg, &chgPct, &ma5, &ma10, &ma20, &ma60, &ma120, &ma250, &dif, &dea, &hist, &rsi, &atr,
		&momPct, &momScore, &trend, &trendLabel, &prevTrend, &sup, &res, &h52, &l52,
		&bars, &splitAdj, &signals, &calcSession, &updated)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sig interface{}
	if signals.Valid && signals.String != "" {
		var m map[string]interface{}
		if json.Unmarshal([]byte(signals.String), &m) == nil {
			sig = m
		}
	}
	upd := interface{}(nil)
	if updated.Valid {
		upd = DetailUTCToBeijing(updated.Time)
	}
	turnoverV := nullFloat(turnover)
	if turnover.Valid && turnover.Float64 <= 0 {
		turnoverV = nil
	}
	return map[string]interface{}{
		"quote": map[string]interface{}{
			"tradeDate": nullStr(tradeDate), "prevTradeDate": nullStr(prevTradeDate),
			"open": nullFloat(open), "high": nullFloat(high), "low": nullFloat(low),
			"close": nullFloat(closeP), "last": nullFloat(closeP), "prevClose": nullFloat(prevClose),
			"volume": nullFloat(vol), "turnover": turnoverV,
			"change": nullFloat(chg), "changeRate": nullFloat(chgPct), "changePct": nullFloat(chgPct),
			"source": "eod", "quoteTime": nullStr(tradeDate),
		},
		"tech": map[string]interface{}{
			"trend": nullStr(trend), "trendLabel": nullStr(trendLabel), "prevTrend": nullStr(prevTrend),
			"rsi": nullFloat(rsi), "rsi14": nullFloat(rsi), "atr": nullFloat(atr), "atr14": nullFloat(atr),
			"momentumPct": nullFloat(momPct), "momentumScore": nullFloat(momScore), "momentum": nullFloat(momScore),
			"supportPrice": nullFloat(sup), "support": nullFloat(sup),
			"resistancePrice": nullFloat(res), "resistance": nullFloat(res),
			"ma5": nullFloat(ma5), "ma10": nullFloat(ma10), "ma20": nullFloat(ma20), "ma60": nullFloat(ma60),
			"ma120": nullFloat(ma120), "ma250": nullFloat(ma250),
			"macdDif": nullFloat(dif), "macdDea": nullFloat(dea), "macdHist": nullFloat(hist),
			"high52w": nullFloat(h52), "low52w": nullFloat(l52), "bars": nullInt(bars),
			"splitAdjusted": nullStr(splitAdj), "signals": sig,
			"calcSession": nullStr(calcSession), "updatedAt": upd, "source": "market_symbol_detail_snapshot",
		},
	}, nil
}

// MarketHeatInsight 最新一期市场热度快照 + 本标的热度行。
func (d *DB) MarketHeatInsight(ctx context.Context, symbol, market string) (map[string]interface{}, error) {
	var tradeDate sql.NullString
	var snap sql.NullTime
	var total, adv, dec, lu, ld sql.NullInt64
	var heat sql.NullFloat64
	var analysis sql.NullString
	err := d.sql.QueryRowContext(ctx, `
SELECT trade_date, snap_time, total, advance, decline, limit_up, limit_down, heat_score, analysis_text
FROM market_heat_snapshot_meta WHERE market = ? ORDER BY trade_date DESC, snap_time DESC LIMIT 1`,
		strings.ToUpper(market)).Scan(&tradeDate, &snap, &total, &adv, &dec, &lu, &ld, &heat, &analysis)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]interface{}{
		"tradeDate": nullStr(tradeDate), "total": nullInt(total), "advance": nullInt(adv), "decline": nullInt(dec),
		"limitUp": nullInt(lu), "limitDown": nullInt(ld), "heatScore": nullFloat(heat), "analysisText": nullStr(analysis),
	}
	if snap.Valid {
		// market_heat_snapshot_meta.snap_time 写入时已是北京时间，原样输出
		out["snapTime"] = snap.Time.Format("2006-01-02 15:04:05")
	}
	var symHeat, tr, vr, c5, c20 sql.NullFloat64
	var industry sql.NullString
	if tradeDate.Valid {
		if err := d.sql.QueryRowContext(ctx, `
SELECT heat_score, turnover_rate, volume_ratio, chg_5d, chg_20d, industry FROM market_heat_snapshot
WHERE market = ? AND trade_date = ? AND symbol = ? LIMIT 1`,
			strings.ToUpper(market), tradeDate.String, NormalizeDetailSymbol(symbol, market)).Scan(&symHeat, &tr, &vr, &c5, &c20, &industry); err == nil {
			out["symbol"] = map[string]interface{}{
				"heatScore": nullFloat(symHeat), "turnoverRate": nullFloat(tr), "volumeRatio": nullFloat(vr),
				"chg5d": nullFloat(c5), "chg20d": nullFloat(c20), "industry": nullStr(industry),
			}
		}
	}
	return out, nil
}

func symbolSentimentCandidates(symbol, market string) []string {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if sym == "" {
		return nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	seen := map[string]struct{}{}
	out := make([]string, 0, 6)
	add := func(v string) {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v == "" {
			return
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	add(sym)
	norm := NormalizeDetailSymbol(sym, mkt)
	add(norm)
	bare := sym
	for _, suf := range []string{".HK", ".US", ".SH", ".SZ"} {
		if strings.HasSuffix(bare, suf) {
			bare = strings.TrimSuffix(bare, suf)
			break
		}
	}
	add(bare)
	if mkt == "HK" && isDigits(bare) {
		trimmed := strings.TrimLeft(bare, "0")
		if trimmed == "" {
			trimmed = "0"
		}
		hk4 := trimmed
		for len(hk4) < 4 {
			hk4 = "0" + hk4
		}
		hk5 := trimmed
		for len(hk5) < 5 {
			hk5 = "0" + hk5
		}
		add(hk4)
		add(hk4 + ".HK")
		add(hk5)
		add(hk5 + ".HK")
	}
	return out
}

// SymbolAliases returns normalized symbol spellings used by legacy tables.
func SymbolAliases(symbol, market string) []string {
	return symbolSentimentCandidates(symbol, market)
}

// SymbolAlgoSentiment reads latest per-symbol 72h sentiment and 7-day news surge events
// from algo_symbol_sentiment / algo_news_event, degrading silently to nil on missing data or errors.
func (d *DB) SymbolAlgoSentiment(ctx context.Context, symbol, market string) (map[string]interface{}, error) {
	if d == nil || d.sql == nil {
		return nil, nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	cands := SymbolAliases(symbol, mkt)
	if len(cands) == 0 {
		return nil, nil
	}
	placeholders := strings.Repeat("?,", len(cands))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]interface{}, 0, len(cands)+1)
	args = append(args, mkt)
	for _, c := range cands {
		args = append(args, c)
	}

	out := map[string]interface{}{
		"symbol": NormalizeDetailSymbol(symbol, mkt),
		"market": mkt,
	}
	hasData := false

	var score sql.NullFloat64
	var newsCount sql.NullInt64
	var lastTitle, asOf sql.NullString
	sentQuery := `
SELECT score, news_count, IFNULL(last_title,''), DATE_FORMAT(as_of,'%Y-%m-%d'),
 ts_zscore, cs_rank, divergence, absa_score, event_count, dominant_event, propagated_score,
 absa_surprise, absa_novelty, high_risk_count, sent_mom, sent_acc, disagreement, total_mentions
FROM algo_symbol_sentiment
WHERE market = ? AND symbol IN (` + placeholders + `)
ORDER BY as_of DESC LIMIT 1`
	var tsZ, csRank, divergence, absaScore, propagated, absaSurprise, absaNovelty, sentMom, sentAcc, disagreement sql.NullFloat64
	var eventCount, highRisk, totalMentions sql.NullInt64
	var dominant sql.NullString
	err := d.sql.QueryRowContext(ctx, sentQuery, args...).Scan(&score, &newsCount, &lastTitle, &asOf, &tsZ, &csRank, &divergence, &absaScore, &eventCount, &dominant, &propagated, &absaSurprise, &absaNovelty, &highRisk, &sentMom, &sentAcc, &disagreement, &totalMentions)
	if err != nil && isUnknownFinancialColumn(err) {
		err = d.sql.QueryRowContext(ctx, `SELECT score, news_count, IFNULL(last_title,''), DATE_FORMAT(as_of,'%Y-%m-%d') FROM algo_symbol_sentiment WHERE market=? AND symbol IN (`+placeholders+`) ORDER BY as_of DESC LIMIT 1`, args...).Scan(&score, &newsCount, &lastTitle, &asOf)
	}
	if err == nil {
		hasData = true
		out["score"] = nullFloat(score)
		out["newsCount"] = nullInt(newsCount)
		out["lastTitle"] = nullStr(lastTitle)
		out["asOf"] = nullStr(asOf)
		for key, value := range map[string]interface{}{
			"tsZscore": nullFloat(tsZ), "csRank": nullFloat(csRank), "divergence": nullFloat(divergence),
			"absaScore": nullFloat(absaScore), "eventCount": nullInt(eventCount), "dominantEvent": nullStr(dominant),
			"propagatedScore": nullFloat(propagated), "absaSurprise": nullFloat(absaSurprise), "absaNovelty": nullFloat(absaNovelty),
			"highRiskCount": nullInt(highRisk), "sentMom": nullFloat(sentMom), "sentAcc": nullFloat(sentAcc),
			"disagreement": nullFloat(disagreement), "totalMentions": nullInt(totalMentions),
		} {
			out[key] = value
		}
	}

	events := []map[string]interface{}{}
	eventQuery := `
SELECT DATE_FORMAT(day,'%Y-%m-%d'), news_count, ratio, IFNULL(sample_title,'')
FROM algo_news_event
WHERE market = ? AND symbol IN (` + placeholders + `)
  AND day >= DATE_SUB(CURDATE(), INTERVAL 7 DAY)
ORDER BY day DESC, ratio DESC LIMIT 5`
	if rows, err := d.sql.QueryContext(ctx, eventQuery, args...); err == nil {
		for rows.Next() {
			var day, sampleTitle sql.NullString
			var cnt sql.NullInt64
			var ratio sql.NullFloat64
			if rows.Scan(&day, &cnt, &ratio, &sampleTitle) == nil {
				events = append(events, map[string]interface{}{
					"day":         nullStr(day),
					"newsCount":   nullInt(cnt),
					"ratio":       nullFloat(ratio),
					"sampleTitle": nullStr(sampleTitle),
				})
			}
		}
		if rows.Err() == nil && len(events) > 0 {
			hasData = true
		}
		_ = rows.Close()
	}
	out["events"] = events
	if !hasData {
		return nil, nil
	}
	return out, nil
}
