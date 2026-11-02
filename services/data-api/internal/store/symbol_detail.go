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
