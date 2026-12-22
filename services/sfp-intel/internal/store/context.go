package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strings"
)

// DailyCloseBar represents one chronological daily bar used by AI context builders.
type DailyCloseBar struct {
	Date   string
	Open   float64
	High   float64
	Low    float64
	Close  float64
	Volume float64
}

func normalizeContextMarket(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "SH", "SZ", "CN":
		return "CN"
	case "HK":
		return "HK"
	case "US":
		return "US"
	default:
		return strings.ToUpper(strings.TrimSpace(market))
	}
}

func querySymbolSentiment(ctx context.Context, db *sql.DB, symbol, market string, days int) map[string]interface{} {
	base := `SELECT DATE_FORMAT(as_of,'%Y-%m-%d'),score,IFNULL(news_count,0),IFNULL(last_title,'') FROM algo_symbol_sentiment WHERE symbol=? AND market=? AND as_of>=DATE_SUB(CURDATE(),INTERVAL ? DAY) ORDER BY as_of DESC LIMIT 1`
	ext := `SELECT DATE_FORMAT(as_of,'%Y-%m-%d'),score,IFNULL(news_count,0),IFNULL(last_title,''),absa_score,absa_surprise,absa_novelty,propagated_score,divergence,IFNULL(dominant_event,''),high_risk_count FROM algo_symbol_sentiment WHERE symbol=? AND market=? AND as_of>=DATE_SUB(CURDATE(),INTERVAL ? DAY) ORDER BY as_of DESC LIMIT 1`
	var asof, title, dominant sql.NullString
	var score sql.NullFloat64
	var count, high sql.NullInt64
	var vals [5]sql.NullFloat64
	err := db.QueryRowContext(ctx, ext, symbol, market, days).Scan(&asof, &score, &count, &title, &vals[0], &vals[1], &vals[2], &vals[3], &vals[4], &dominant, &high)
	if err != nil {
		m := strings.ToLower(err.Error())
		if strings.Contains(m, "1054") || strings.Contains(m, "unknown column") {
			err = db.QueryRowContext(ctx, base, symbol, market, days).Scan(&asof, &score, &count, &title)
		}
	}
	if err != nil || !score.Valid {
		return nil
	}
	out := map[string]interface{}{"asOf": asof.String, "score": score.Float64, "newsCount": count.Int64, "lastTitle": strings.TrimSpace(title.String)}
	for i, k := range []string{"absaScore", "absaSurprise", "absaNovelty", "propagatedScore", "divergence"} {
		if vals[i].Valid {
			out[k] = vals[i].Float64
		}
	}
	if dominant.Valid && dominant.String != "" {
		out["dominantEvent"] = dominant.String
	}
	if high.Valid {
		out["highRiskCount"] = high.Int64
	}
	return out
}

func contextSymbolCandidates(symbol, market string) []string {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if sym == "" {
		return nil
	}
	out := []string{sym}
	add := func(cand string) {
		for _, prev := range out {
			if prev == cand {
				return
			}
		}
		out = append(out, cand)
	}
	switch market {
	case "US":
		if strings.HasSuffix(sym, ".US") {
			add(strings.TrimSuffix(sym, ".US"))
		}
	case "CN":
		for _, suf := range []string{".SH", ".SZ"} {
			if strings.HasSuffix(sym, suf) {
				add(strings.TrimSuffix(sym, suf))
			}
		}
		if len(sym) == 6 && !strings.Contains(sym, ".") {
			if strings.HasPrefix(sym, "6") {
				add(sym + ".SH")
			} else if strings.HasPrefix(sym, "0") || strings.HasPrefix(sym, "3") {
				add(sym + ".SZ")
			}
		}
	case "HK":
		if strings.HasSuffix(sym, ".HK") {
			bare := strings.TrimSuffix(sym, ".HK")
			if len(bare) == 4 {
				add("0" + bare + ".HK")
				add("0" + bare)
			} else if len(bare) == 5 && strings.HasPrefix(bare, "0") {
				add(bare[1:] + ".HK")
			}
			add(bare)
		}
	}
	return out
}

func escapeContextLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func cleanContextMatchTerms(symbol, name string) []string {
	terms := []string{}
	add := func(t string) {
		t = strings.TrimSpace(t)
		if len([]rune(t)) < 2 {
			return
		}
		for _, prev := range terms {
			if strings.EqualFold(prev, t) {
				return
			}
		}
		terms = append(terms, t)
	}
	add(symbol)
	bare := strings.ToUpper(strings.TrimSpace(symbol))
	for _, suf := range []string{".US", ".HK", ".SH", ".SZ"} {
		if strings.HasSuffix(bare, suf) {
			bare = strings.TrimSuffix(bare, suf)
			break
		}
	}
	add(bare)
	cleaned := strings.TrimSpace(name)
	for _, suf := range []string{"股份有限公司", "控股有限公司", "集团有限公司", "有限公司", "股份", "控股", "集团", "公司"} {
		cleaned = strings.TrimSuffix(cleaned, suf)
	}
	cleaned = strings.TrimSpace(cleaned)
	if cleaned != "" && !strings.EqualFold(cleaned, symbol) {
		add(cleaned)
	}
	return terms
}

// ComputeDailyKlineStats calculates price action, MAs, 20d/60d highs/lows, and 20d volume ratio.
func ComputeDailyKlineStats(bars []DailyCloseBar) map[string]interface{} {
	n := len(bars)
	if n == 0 {
		return nil
	}
	last := bars[n-1]
	round2 := func(v float64) float64 {
		return math.Round(v*100) / 100
	}
	out := map[string]interface{}{
		"days":        n,
		"latestDate":  last.Date,
		"latestClose": round2(last.Close),
	}
	pctChange := func(back int) interface{} {
		idx := n - 1 - back
		if idx < 0 || bars[idx].Close <= 0 || last.Close <= 0 {
			return nil
		}
		return round2((last.Close/bars[idx].Close - 1) * 100)
	}
	out["change1dPct"] = pctChange(1)
	out["change5dPct"] = pctChange(5)
	out["change20dPct"] = pctChange(20)

	avgClose := func(win int) interface{} {
		if n < win {
			win = n
		}
		if win <= 0 {
			return nil
		}
		sum := 0.0
		cnt := 0
		for i := n - win; i < n; i++ {
			if bars[i].Close > 0 {
				sum += bars[i].Close
				cnt++
			}
		}
		if cnt == 0 {
			return nil
		}
		return round2(sum / float64(cnt))
	}
	out["ma5"] = avgClose(5)
	out["ma20"] = avgClose(20)
	out["ma60"] = avgClose(60)
	if n >= 15 {
		gain, loss := 0.0, 0.0
		for i := n - 14; i < n; i++ {
			delta := bars[i].Close - bars[i-1].Close
			if delta > 0 {
				gain += delta
			} else {
				loss -= delta
			}
		}
		if loss == 0 {
			out["rsi14"] = 100.0
		} else {
			out["rsi14"] = round2(100 - 100/(1+gain/loss))
		}
	}
	if n >= 2 {
		start := n - 20
		if start < 1 {
			start = 1
		}
		returns := make([]float64, 0, n-start)
		for i := start; i < n; i++ {
			if bars[i-1].Close > 0 && bars[i].Close > 0 {
				returns = append(returns, math.Log(bars[i].Close/bars[i-1].Close))
			}
		}
		if len(returns) > 1 {
			mean := 0.0
			for _, v := range returns {
				mean += v
			}
			mean /= float64(len(returns))
			variance := 0.0
			for _, v := range returns {
				d := v - mean
				variance += d * d
			}
			variance /= float64(len(returns) - 1)
			out["annVol20"] = round2(math.Sqrt(variance*252) * 100)
		}
	}

	highLow := func(win int) (float64, float64) {
		start := n - win
		if start < 0 {
			start = 0
		}
		hi, lo := 0.0, 0.0
		for i := start; i < n; i++ {
			h := bars[i].High
			if h <= 0 {
				h = bars[i].Close
			}
			l := bars[i].Low
			if l <= 0 {
				l = bars[i].Close
			}
			if hi == 0 || h > hi {
				hi = h
			}
			if lo == 0 || (l > 0 && l < lo) {
				lo = l
			}
		}
		return round2(hi), round2(lo)
	}
	hi20, lo20 := highLow(20)
	hi60, lo60 := highLow(60)
	out["high20"] = hi20
	out["low20"] = lo20
	out["high60"] = hi60
	out["low60"] = lo60

	if n >= 2 && last.Volume > 0 {
		start := n - 21
		if start < 0 {
			start = 0
		}
		vSum := 0.0
		vCnt := 0
		for i := start; i < n-1; i++ {
			if bars[i].Volume > 0 {
				vSum += bars[i].Volume
				vCnt++
			}
		}
		if vCnt > 0 && vSum > 0 {
			out["volumeRatio20"] = round2(last.Volume / (vSum / float64(vCnt)))
		}
	}
	return out
}

// LoadSymbolOneshotContext aggregates daily klines (60d), quant factor snapshot,
// symbol sentiment (72h), and filtered recent news (skip_analysis=0) for ChatOneshot.
func (s *Store) LoadSymbolOneshotContext(ctx context.Context, symbol, market string) map[string]interface{} {
	if s == nil || s.db == nil {
		return map[string]interface{}{}
	}
	normMkt := normalizeContextMarket(market)
	candidates := contextSymbolCandidates(symbol, normMkt)
	if len(candidates) == 0 {
		return map[string]interface{}{}
	}
	primarySym := candidates[0]
	resolvedName := ""
	for _, cand := range candidates {
		var dbName sql.NullString
		if err := s.db.QueryRowContext(ctx,
			`SELECT name FROM market_instrument WHERE symbol=? AND market=? LIMIT 1`,
			cand, normMkt,
		).Scan(&dbName); err == nil && dbName.Valid && strings.TrimSpace(dbName.String) != "" {
			resolvedName = strings.TrimSpace(dbName.String)
			primarySym = cand
			break
		}
	}

	var bars []DailyCloseBar
	for _, cand := range candidates {
		rows, err := s.db.QueryContext(ctx, `
SELECT trade_date, IFNULL(open_price,0), IFNULL(high_price,0), IFNULL(low_price,0), IFNULL(close_price,0), IFNULL(volume,0)
FROM market_price_history_daily
WHERE symbol=? AND market=?
ORDER BY trade_date DESC LIMIT 60`, cand, normMkt)
		if err != nil {
			continue
		}
		tmp := []DailyCloseBar{}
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
			primarySym = cand
			break
		}
	}

	out := map[string]interface{}{
		"symbol": primarySym,
		"market": normMkt,
		"name":   resolvedName,
	}
	if stats := ComputeDailyKlineStats(bars); stats != nil {
		out["priceStats"] = stats
	}

	for _, cand := range candidates {
		var asOf, riskLevel, trendDir, scoreJSON sql.NullString
		var scoreTotal sql.NullFloat64
		if err := s.db.QueryRowContext(ctx, `
SELECT as_of, score_total, risk_level, trend_direction, score_json
FROM quant_factor_snapshot
WHERE symbol=? AND market=?
ORDER BY snapshot_id DESC LIMIT 1`, cand, normMkt).Scan(&asOf, &scoreTotal, &riskLevel, &trendDir, &scoreJSON); err == nil {
			snap := map[string]interface{}{
				"asOf":           asOf.String,
				"riskLevel":      riskLevel.String,
				"trendDirection": trendDir.String,
			}
			if scoreTotal.Valid {
				snap["scoreTotal"] = scoreTotal.Float64
			}
			if scoreJSON.Valid && strings.TrimSpace(scoreJSON.String) != "" {
				var parsed map[string]interface{}
				if json.Unmarshal([]byte(scoreJSON.String), &parsed) == nil {
					snap["scores"] = parsed
				}
			}
			out["factorSnapshot"] = snap
			break
		}
	}

	for _, cand := range candidates {
		if v := querySymbolSentiment(ctx, s.db, cand, normMkt, 3); v != nil {
			out["symbolSentiment"] = v
			break
		}
	}

	terms := cleanContextMatchTerms(primarySym, resolvedName)
	news := []map[string]interface{}{}
	if len(terms) > 0 {
		likes := make([]string, 0, len(terms))
		args := make([]interface{}, 0, len(terms)*2)
		for _, kw := range terms {
			pat := "%" + escapeContextLike(kw) + "%"
			likes = append(likes, "(title LIKE ? OR content LIKE ?)")
			args = append(args, pat, pat)
		}
		q := `SELECT title, IFNULL(source,''), DATE_FORMAT(COALESCE(pub_time, create_time), '%Y-%m-%d %H:%i')
FROM sentiment_news
WHERE COALESCE(skip_analysis,0)=0
  AND COALESCE(pub_time, create_time) >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR)
  AND (` + strings.Join(likes, " OR ") + `)
ORDER BY COALESCE(pub_time, create_time) DESC LIMIT 5`
		if nRows, err := s.db.QueryContext(ctx, q, args...); err == nil {
			for nRows.Next() {
				var title, src, pub string
				if nRows.Scan(&title, &src, &pub) == nil {
					news = append(news, map[string]interface{}{
						"title":   strings.TrimSpace(title),
						"source":  strings.TrimSpace(src),
						"pubTime": pub,
					})
				}
			}
			_ = nRows.Close()
		}
	}
	out["recentNews"] = news
	return out
}

// LoadConsultantContext loads the user's watchlist, latest market sentiment analysis,
// and latest daily market heat snapshots for ChatConsultant.
func (s *Store) LoadConsultantContext(ctx context.Context, userID int64) map[string]interface{} {
	if s == nil || s.db == nil {
		return map[string]interface{}{}
	}
	out := map[string]interface{}{}

	if userID > 0 {
		watchlist := []map[string]interface{}{}
		if rows, err := s.db.QueryContext(ctx, `
SELECT symbol, market, IFNULL(name,'')
FROM market_watchlist
WHERE user_id=? AND enabled='1'
ORDER BY sort_order, create_time LIMIT 20`, userID); err == nil {
			for rows.Next() {
				var sym, mkt, name string
				if rows.Scan(&sym, &mkt, &name) == nil {
					watchlist = append(watchlist, map[string]interface{}{
						"symbol": sym, "market": mkt, "name": strings.TrimSpace(name),
					})
				}
			}
			_ = rows.Close()
		}
		out["watchlist"] = watchlist
	}

	var sentTime sql.NullTime
	var summary sql.NullString
	var usScore, hkScore, aScore sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `
SELECT create_time, IFNULL(summary,''), us_score, hk_score, a_score
FROM sentiment_analysis
WHERE status='0' AND COALESCE(title,'') NOT LIKE '补分析%'
ORDER BY create_time DESC LIMIT 1`).Scan(&sentTime, &summary, &usScore, &hkScore, &aScore); err == nil {
		sent := map[string]interface{}{
			"summary": summary.String,
		}
		if sentTime.Valid {
			sent["time"] = BJ(sentTime.Time)
		}
		if usScore.Valid {
			sent["usScore"] = usScore.Float64
		}
		if hkScore.Valid {
			sent["hkScore"] = hkScore.Float64
		}
		if aScore.Valid {
			sent["aScore"] = aScore.Float64
		}
		sent["stance"] = strings.Join([]string{directionFromScore(usScore.Float64), directionFromScore(hkScore.Float64), directionFromScore(aScore.Float64)}, "/")
		out["sentiment"] = sent
	}

	heatList := []map[string]interface{}{}
	for _, mkt := range []string{"US", "HK", "CN"} {
		var td, heatSummary sql.NullString
		var hs, idxChg sql.NullFloat64
		var adv, dec, flat sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `
SELECT trade_date, heat_score, advance_count, decline_count, flat_count, index_change_pct, IFNULL(heat_summary,'')
FROM market_heat_daily
WHERE market=?
ORDER BY trade_date DESC LIMIT 1`, mkt).Scan(&td, &hs, &adv, &dec, &flat, &idxChg, &heatSummary); err == nil {
			row := map[string]interface{}{
				"market": mkt, "tradeDate": td.String, "summary": heatSummary.String,
			}
			if hs.Valid {
				row["heatScore"] = hs.Float64
			}
			if idxChg.Valid {
				row["indexChangePct"] = idxChg.Float64
			}
			if adv.Valid {
				row["advance"] = adv.Int64
			}
			if dec.Valid {
				row["decline"] = dec.Int64
			}
			if flat.Valid {
				row["flat"] = flat.Int64
			}
			heatList = append(heatList, row)
		}
	}
	out["marketHeat"] = heatList
	return out
}

func directionFromScore(score float64) string {
	if score > 0 {
		return "利多"
	}
	if score < 0 {
		return "利空"
	}
	return "中性"
}
