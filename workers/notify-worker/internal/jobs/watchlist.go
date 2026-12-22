package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

const maxWatchlistBatch = 30

var recSign = map[string]bool{"买入": true, "减仓": true, "卖出": true, "回避": true}

type watchP4CacheKey struct{}
type watchP4AnalysisCache map[string]map[string]interface{}

func watchP4WithCache(ctx context.Context) context.Context {
	if ctx.Value(watchP4CacheKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, watchP4CacheKey{}, watchP4AnalysisCache{})
}

func (s *Service) RunWatchlistAnalyze(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	ctx = watchP4WithCache(ctx)
	symbol := strings.ToUpper(strings.TrimSpace(stringFrom(payload["symbol"])))
	userID := intFrom(payload["userId"])
	if symbol != "" {
		marketName := strings.ToUpper(stringFrom(payload["market"]))
		if marketName == "" {
			marketName = "US"
		}
		result, err := s.analyzeWatchlistOne(ctx, symbol, marketName, userID, nil, "")
		if err != nil {
			return nil, err
		}
		return result, nil
	}
	if userID > 0 {
		targets, err := s.listEnabledWatchlist(ctx, userID, maxWatchlistBatch)
		if err != nil {
			return nil, err
		}
		if len(targets) == 0 {
			return map[string]interface{}{"ok": false, "message": "自选清单为空，请先添加关注标的"}, nil
		}
		return s.runWatchlistTargets(ctx, targets)
	}
	return s.runWatchlistHourly(ctx)
}

func (s *Service) runWatchlistHourly(ctx context.Context) (map[string]interface{}, error) {
	ctx = watchP4WithCache(ctx)
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT user_id FROM market_watchlist WHERE enabled = '1' AND user_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var userIDs []int64
	for rows.Next() {
		var uid sql.NullInt64
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		if uid.Valid && uid.Int64 > 0 {
			userIDs = append(userIDs, uid.Int64)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	userCount := 0
	allItems := []map[string]interface{}{}
	allFailed := []map[string]interface{}{}
	for _, uid := range userIDs {
		targets, err := s.listEnabledWatchlist(ctx, uid, maxWatchlistBatch)
		if err != nil {
			return nil, err
		}
		if len(targets) == 0 {
			continue
		}
		userCount++
		result, err := s.runWatchlistTargets(ctx, targets)
		if err != nil {
			return nil, err
		}
		if items, ok := result["items"].([]map[string]interface{}); ok {
			allItems = append(allItems, items...)
		}
		if failed, ok := result["failed"].([]map[string]interface{}); ok {
			allFailed = append(allFailed, failed...)
		}
	}
	return map[string]interface{}{
		"ok": true, "users": userCount, "count": len(allItems), "failedCount": len(allFailed),
		"aiAvailable": true, "items": allItems, "failed": allFailed,
		"message": fmt.Sprintf("完成 %d 只，失败 %d 只", len(allItems), len(allFailed)),
	}, nil
}

func (s *Service) runWatchlistTargets(ctx context.Context, targets []watchlistTarget) (map[string]interface{}, error) {
	items := []map[string]interface{}{}
	failed := []map[string]interface{}{}
	for _, target := range targets {
		result, err := s.analyzeWatchlistOne(ctx, target.Symbol, target.Market, target.UserID, target.ID, target.Name)
		if err != nil {
			failed = append(failed, map[string]interface{}{"symbol": target.Symbol, "market": target.Market, "message": err.Error()})
			continue
		}
		if boolFrom(result["ok"], false) {
			items = append(items, result)
		} else {
			failed = append(failed, result)
		}
	}
	portfolio := s.watchP4PortfolioRisk(ctx, targets)
	return map[string]interface{}{
		"ok": true, "count": len(items), "failedCount": len(failed), "aiAvailable": true,
		"items": items, "failed": failed, "portfolioRisk": portfolio,
		"message": fmt.Sprintf("完成 %d 只，失败 %d 只", len(items), len(failed)),
	}, nil
}

type watchlistTarget struct {
	ID     *int64
	UserID int64
	Symbol string
	Market string
	Name   string
}

func (s *Service) listEnabledWatchlist(ctx context.Context, userID int64, limit int) ([]watchlistTarget, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, user_id, symbol, market, name FROM market_watchlist
WHERE user_id = ? AND enabled = '1' ORDER BY sort_order, create_time LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []watchlistTarget{}
	for rows.Next() {
		var id, uid sql.NullInt64
		var symbol, marketName, name sql.NullString
		if err := rows.Scan(&id, &uid, &symbol, &marketName, &name); err != nil {
			return nil, err
		}
		var idPtr *int64
		if id.Valid {
			idPtr = &id.Int64
		}
		out = append(out, watchlistTarget{
			ID: idPtr, UserID: uid.Int64,
			Symbol: strings.ToUpper(symbol.String),
			Market: strings.ToUpper(marketName.String),
			Name:   name.String,
		})
	}
	return out, rows.Err()
}

func (s *Service) analyzeWatchlistOne(ctx context.Context, symbol, marketName string, userID int64, watchlistID *int64, name string) (map[string]interface{}, error) {
	if name == "" {
		name = s.resolveInstrumentName(symbol, marketName)
	}
	cache, _ := ctx.Value(watchP4CacheKey{}).(watchP4AnalysisCache)
	if cache == nil {
		cache = watchP4AnalysisCache{}
	}
	cacheKey := strings.ToUpper(marketName) + ":" + strings.ToUpper(symbol)
	analyzed, cached := cache[cacheKey]
	var err error
	if !cached {
		analyzed, err = s.analyzeSymbol(ctx, symbol, marketName, true, name)
		if err == nil {
			cache[cacheKey] = analyzed
		}
	}
	if err != nil {
		return nil, err
	}
	if !boolFrom(analyzed["ok"], false) {
		return map[string]interface{}{
			"ok": false, "symbol": symbol, "market": marketName,
			"message": stringFrom(analyzed["message"]),
		}, nil
	}
	analysisID, err := s.insertWatchlistAnalysis(ctx, watchlistID, userID, analyzed)
	if err != nil {
		return nil, err
	}
	rec := stringFrom(analyzed["recommendation"])
	if recSign[rec] && userID > 0 {
		level := "success"
		if rec == "减仓" || rec == "卖出" {
			level = "warning"
		}
		_, _ = s.RunUserNotice(ctx, map[string]interface{}{
			"user_id": userID,
			"title":   fmt.Sprintf("自选建议 %s %s", symbol, rec),
			"content": fmt.Sprintf("%s %s · 置信度 %v · %s", symbol, analyzed["stance"], analyzed["confidence"], truncateText(stringFrom(analyzed["summary"]), 180)),
			"level":   level, "category": "watchlist",
		})
	}
	return map[string]interface{}{
		"ok": true, "analysisId": analysisID, "symbol": symbol, "market": marketName, "name": name,
		"recommendation": analyzed["recommendation"], "stance": analyzed["stance"], "confidence": analyzed["confidence"],
		"summary": analyzed["summary"], "pickScore": analyzed["pickScore"], "factorScore": analyzed["factorScore"],
		"signal": analyzed["signal"], "operationAdvice": analyzed["operationAdvice"],
		"riskWarning": analyzed["riskWarning"], "tags": analyzed["tags"],
		"sentimentBlocked": analyzed["sentimentBlocked"], "metrics": analyzed["metrics"], "message": analyzed["message"],
	}, nil
}

func (s *Service) watchP4PortfolioRisk(ctx context.Context, targets []watchlistTarget) map[string]interface{} {
	result := map[string]interface{}{"highCorrelationPairs": []map[string]interface{}{}, "industryHHI": 0.0, "earningsCluster7d": 0, "cvar95": 0.0, "warnings": []string{}}
	if len(targets) == 0 {
		return result
	}
	market := strings.ToUpper(targets[0].Market)
	symbols := make([]string, 0, len(targets))
	category := map[string]string{}
	counts := map[string]int{}
	for _, target := range targets {
		sym := strings.ToUpper(target.Symbol)
		symbols = append(symbols, sym)
		group := "unknown"
		for _, inst := range factor.TargetUniverse {
			if inst.Market == market && strings.EqualFold(inst.Symbol, sym) {
				group = inst.Category
				break
			}
		}
		category[sym] = group
		counts[group]++
	}
	items, _ := result["warnings"].([]string)
	total := float64(len(symbols))
	hhi := 0.0
	for _, n := range counts {
		share := float64(n) / total
		hhi += share * share
	}
	result["industryHHI"] = hhi
	if hhi > 0.30 {
		items = append(items, fmt.Sprintf("行业集中度偏高（HHI %.2f）", hhi))
	}

	klines, _ := s.loadKlines(ctx, market, symbols)
	returns := map[string][]float64{}
	for sym, bars := range klines {
		seq := []float64{}
		for i := 1; i < len(bars); i++ {
			if bars[i-1].Close > 0 && bars[i].Close > 0 {
				seq = append(seq, bars[i].Close/bars[i-1].Close-1)
			}
		}
		returns[sym] = seq
	}
	pairs := []map[string]interface{}{}
	for i := 0; i < len(symbols); i++ {
		for j := i + 1; j < len(symbols); j++ {
			a, b := returns[symbols[i]], returns[symbols[j]]
			rho := watchP4Correlation(a, b)
			if len(a) > 0 && rho > 0.70 {
				pairs = append(pairs, map[string]interface{}{"symbolA": symbols[i], "symbolB": symbols[j], "correlation": rho})
			}
		}
	}
	result["highCorrelationPairs"] = pairs
	if len(pairs) > 0 {
		items = append(items, fmt.Sprintf("发现 %d 组高相关标的（ρ > 0.70）", len(pairs)))
	}
	portfolio := []float64{}
	minLen := -1
	for _, sym := range symbols {
		if n := len(returns[sym]); n < minLen || minLen < 0 {
			minLen = n
		}
	}
	if minLen > 0 {
		for i := 0; i < minLen; i++ {
			sum := 0.0
			for _, sym := range symbols {
				series := returns[sym]
				sum += series[len(series)-minLen+i]
			}
			portfolio = append(portfolio, sum/total)
		}
	}
	sort.Float64s(portfolio)
	if len(portfolio) > 0 {
		tail := max(1, int(math.Ceil(float64(len(portfolio))*0.05)))
		loss := 0.0
		for _, v := range portfolio[:tail] {
			if v < 0 {
				loss -= v
			}
		}
		result["cvar95"] = loss / float64(tail)
	}
	if market == "US" && s != nil && s.db != nil {
		var n int
		query := "SELECT COUNT(DISTINCT symbol) FROM research_earnings_calendar WHERE status='scheduled' AND expected_date>=CURDATE() AND expected_date<DATE_ADD(CURDATE(), INTERVAL 7 DAY) AND UPPER(symbol) IN (" + inPlaceholders(len(symbols)) + ")"
		args := make([]interface{}, len(symbols))
		for i, v := range symbols {
			args[i] = v
		}
		if len(symbols) > 0 && s.db.QueryRowContext(ctx, query, args...).Scan(&n) == nil {
			result["earningsCluster7d"] = n
			if n >= 3 {
				items = append(items, fmt.Sprintf("未来7日有 %d 只持仓标的财报扎堆", n))
			}
		}
	}
	result["warnings"] = items
	return result
}

func watchP4Correlation(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 3 {
		return 0
	}
	ma, mb := 0.0, 0.0
	for i := 0; i < n; i++ {
		ma += a[len(a)-n+i]
		mb += b[len(b)-n+i]
	}
	ma /= float64(n)
	mb /= float64(n)
	xy, xx, yy := 0.0, 0.0, 0.0
	for i := 0; i < n; i++ {
		x, y := a[len(a)-n+i]-ma, b[len(b)-n+i]-mb
		xy += x * y
		xx += x * x
		yy += y * y
	}
	if xx == 0 || yy == 0 {
		return 0
	}
	return xy / math.Sqrt(xx*yy)
}

func (s *Service) insertWatchlistAnalysis(ctx context.Context, watchlistID *int64, userID int64, analyzed map[string]interface{}) (int64, error) {
	symbolNews, _ := analyzed["symbolNews"].(map[string]interface{})
	newsReview := strings.TrimSpace(stringFrom(analyzed["newsReview"]))
	if newsReview == "" && symbolNews != nil {
		newsReview = formatSymbolNewsReview(symbolNews)
	}
	newsList := interface{}([]interface{}{})
	var symSentScore interface{}
	if symbolNews != nil {
		if nl, ok := symbolNews["news"]; ok && nl != nil {
			newsList = nl
		}
		symSentScore = symbolNews["score"]
	}
	newsJSON := dumpJSON(newsList, 60000)
	if strings.TrimSpace(newsJSON) == "" || newsJSON == "null" {
		newsJSON = "[]"
	}
	raw := dumpJSON(map[string]interface{}{
		"recommendation": analyzed["recommendation"], "stance": analyzed["stance"], "confidence": analyzed["confidence"],
		"summary": analyzed["summary"], "indicatorReview": analyzed["indicatorReview"],
		"newsReview": newsReview, "sentimentReview": analyzed["sentimentReview"],
		"operationAdvice": analyzed["operationAdvice"], "riskWarning": analyzed["riskWarning"],
		"pickScore": analyzed["pickScore"], "factorScore": analyzed["factorScore"],
		"signal": analyzed["signal"], "source": analyzed["source"],
	}, 60000)
	res, err := s.db.ExecContext(ctx, `
INSERT INTO market_watchlist_analysis (
  watchlist_id, user_id, symbol, market, price, change_percent, stance, recommendation, confidence,
  summary, indicator_review, news_review, sentiment_review, operation_advice, risk_warning,
  source, model_name, indicators_json, news_json, sentiment_json, raw_json, analysis_time
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		watchlistID, userID, analyzed["symbol"], analyzed["market"], analyzed["price"], analyzed["changePct"],
		analyzed["stance"], analyzed["recommendation"], analyzed["confidence"], analyzed["summary"],
		analyzed["indicatorReview"], newsReview, analyzed["sentimentReview"], analyzed["operationAdvice"], analyzed["riskWarning"],
		analyzed["source"], analyzed["modelName"], dumpJSON(analyzed["metrics"], 60000), newsJSON,
		dumpJSON(map[string]interface{}{"summary": analyzed["sentimentReview"], "symbolScore": symSentScore}, 60000), raw, nowBeijing(),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func truncateText(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}
