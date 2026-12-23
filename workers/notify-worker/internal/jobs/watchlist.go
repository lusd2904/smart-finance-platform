package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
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

type watchP4Item struct {
	market  string
	symbol  string // canonical symbol within market
	display string // user-facing symbol label
	key     string // market + ":" + symbol
}

func (s *Service) watchP4PortfolioRisk(ctx context.Context, targets []watchlistTarget) map[string]interface{} {
	result := map[string]interface{}{"highCorrelationPairs": []map[string]interface{}{}, "industryHHI": 0.0, "earningsCluster7d": 0, "cvar95": 0.0, "warnings": []string{}}
	if len(targets) == 0 {
		return result
	}

	// Group targets by market (never assume all watchlist entries share targets[0].Market).
	byMarket := map[string][]watchP4Item{}
	allItems := make([]watchP4Item, 0, len(targets))
	seen := map[string]bool{}
	counts := map[string]int{}
	for _, target := range targets {
		mkt := strings.ToUpper(strings.TrimSpace(target.Market))
		if mkt == "" {
			mkt = "US"
		}
		rawSym := strings.ToUpper(strings.TrimSpace(target.Symbol))
		if rawSym == "" {
			continue
		}
		normSym := symnorm.Normalize(rawSym, mkt)
		if normSym == "" {
			normSym = rawSym
		}
		key := mkt + ":" + normSym
		if seen[key] {
			continue
		}
		seen[key] = true
		item := watchP4Item{market: mkt, symbol: normSym, display: rawSym, key: key}
		allItems = append(allItems, item)
		byMarket[mkt] = append(byMarket[mkt], item)

		group := "unknown"
		for _, inst := range factor.TargetUniverse {
			if strings.EqualFold(inst.Market, mkt) && symnorm.Normalize(inst.Symbol, mkt) == normSym {
				group = inst.Category
				break
			}
		}
		counts[group]++
	}
	if len(allItems) == 0 {
		return result
	}

	items, _ := result["warnings"].([]string)
	total := float64(len(allItems))
	hhi := 0.0
	for _, n := range counts {
		share := float64(n) / total
		hhi += share * share
	}
	result["industryHHI"] = hhi
	if hhi > 0.30 {
		items = append(items, fmt.Sprintf("行业集中度偏高（HHI %.2f）", hhi))
	}

	// Load K-lines per market and index daily returns by trade_date.
	returnsByDate := map[string]map[string]float64{}
	markets := make([]string, 0, len(byMarket))
	for mkt := range byMarket {
		markets = append(markets, mkt)
	}
	sort.Strings(markets)
	for _, mkt := range markets {
		groupItems := byMarket[mkt]
		querySyms := make([]string, 0, len(groupItems)*2)
		qSeen := map[string]bool{}
		for _, it := range groupItems {
			for _, candidate := range append([]string{it.display, it.symbol}, symnorm.Aliases(it.symbol, mkt)...) {
				candidate = strings.ToUpper(strings.TrimSpace(candidate))
				if candidate != "" && !qSeen[candidate] {
					qSeen[candidate] = true
					querySyms = append(querySyms, candidate)
				}
			}
		}
		klines, _ := s.loadKlines(ctx, mkt, querySyms)
		normBars := make(map[string][]factor.Bar, len(klines))
		for sym, bars := range klines {
			k := symnorm.Normalize(sym, mkt)
			if k == "" {
				k = strings.ToUpper(strings.TrimSpace(sym))
			}
			if len(bars) > len(normBars[k]) {
				normBars[k] = bars
			}
		}
		for _, it := range groupItems {
			bars := normBars[it.symbol]
			if len(bars) < 2 {
				continue
			}
			sorted := append([]factor.Bar(nil), bars...)
			sort.Slice(sorted, func(i, j int) bool { return sorted[i].Date < sorted[j].Date })
			byDate := make(map[string]float64, len(sorted)-1)
			for i := 1; i < len(sorted); i++ {
				dt := strings.TrimSpace(sorted[i].Date)
				if dt == "" || dt == sorted[i-1].Date {
					continue
				}
				if sorted[i-1].Close > 0 && sorted[i].Close > 0 {
					byDate[dt] = sorted[i].Close/sorted[i-1].Close - 1
				}
			}
			if len(byDate) > 0 {
				returnsByDate[it.key] = byDate
			}
		}
	}

	// Pairwise correlations strictly aligned on common trade_date intersection.
	pairs := []map[string]interface{}{}
	for i := 0; i < len(allItems); i++ {
		for j := i + 1; j < len(allItems); j++ {
			a, b := returnsByDate[allItems[i].key], returnsByDate[allItems[j].key]
			rho, overlap := watchP4CorrelationByDate(a, b)
			if overlap >= 3 && rho > 0.70 {
				pairs = append(pairs, map[string]interface{}{
					"symbolA":     allItems[i].display,
					"symbolB":     allItems[j].display,
					"marketA":     allItems[i].market,
					"marketB":     allItems[j].market,
					"overlapDays": overlap,
					"correlation": rho,
				})
			}
		}
	}
	result["highCorrelationPairs"] = pairs
	if len(pairs) > 0 {
		items = append(items, fmt.Sprintf("发现 %d 组高相关标的（ρ > 0.70）", len(pairs)))
	}

	// Portfolio return series & CVaR95 strictly aligned on the common trade_date intersection.
	portfolio := watchP4AlignedPortfolioReturns(allItems, returnsByDate)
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

	// Earnings cluster query only for US market targets.
	if usItems := byMarket["US"]; len(usItems) > 0 && s != nil && s.db != nil {
		var n int
		args := make([]interface{}, len(usItems))
		for i, v := range usItems {
			args[i] = v.symbol
		}
		query := "SELECT COUNT(DISTINCT symbol) FROM research_earnings_calendar WHERE status='scheduled' AND expected_date>=CURDATE() AND expected_date<DATE_ADD(CURDATE(), INTERVAL 7 DAY) AND UPPER(symbol) IN (" + inPlaceholders(len(usItems)) + ")"
		if s.db.QueryRowContext(ctx, query, args...).Scan(&n) == nil {
			result["earningsCluster7d"] = n
			if n >= 3 {
				items = append(items, fmt.Sprintf("未来7日有 %d 只美股持仓标的财报扎堆", n))
			}
		}
	}
	result["warnings"] = items
	return result
}

func watchP4AlignedPortfolioReturns(items []watchP4Item, returnsByDate map[string]map[string]float64) []float64 {
	active := make([]map[string]float64, 0, len(items))
	for _, it := range items {
		if m := returnsByDate[it.key]; len(m) > 0 {
			active = append(active, m)
		}
	}
	if len(active) == 0 {
		return nil
	}
	// Start from the smallest date set to compute the exact trade_date intersection.
	smallest := active[0]
	for _, m := range active[1:] {
		if len(m) < len(smallest) {
			smallest = m
		}
	}
	commonDates := make([]string, 0, len(smallest))
	for dt := range smallest {
		allHave := true
		for _, m := range active {
			if _, ok := m[dt]; !ok {
				allHave = false
				break
			}
		}
		if allHave {
			commonDates = append(commonDates, dt)
		}
	}
	sort.Strings(commonDates)
	if len(commonDates) == 0 {
		return nil
	}
	denom := float64(len(active))
	out := make([]float64, 0, len(commonDates))
	for _, dt := range commonDates {
		sum := 0.0
		for _, m := range active {
			sum += m[dt]
		}
		out = append(out, sum/denom)
	}
	return out
}

func watchP4CorrelationByDate(a, b map[string]float64) (float64, int) {
	if len(a) < 3 || len(b) < 3 {
		return 0, 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	dates := make([]string, 0, len(a))
	for dt := range a {
		if _, ok := b[dt]; ok {
			dates = append(dates, dt)
		}
	}
	if len(dates) < 3 {
		return 0, len(dates)
	}
	sort.Strings(dates)
	xa := make([]float64, len(dates))
	xb := make([]float64, len(dates))
	for i, dt := range dates {
		xa[i] = a[dt]
		xb[i] = b[dt]
	}
	return watchP4Correlation(xa, xb), len(dates)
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
