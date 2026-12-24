package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

func (s *Service) RunMarketReview(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	targets := marketsAll
	if raw := payload["markets"]; raw != nil {
		switch arr := raw.(type) {
		case []interface{}:
			targets = []string{}
			for _, item := range arr {
				mkt := strings.ToUpper(strings.TrimSpace(stringFrom(item)))
				if mkt == "US" || mkt == "HK" || mkt == "CN" {
					targets = append(targets, mkt)
				}
			}
		case []string:
			targets = arr
		}
	}
	if len(targets) == 0 {
		targets = marketsAll
	}
	items := []map[string]interface{}{}
	failed := []map[string]interface{}{}
	for _, mkt := range targets {
		result, err := s.analyzeMarketReview(ctx, mkt)
		if err != nil {
			failed = append(failed, map[string]interface{}{"market": mkt, "message": err.Error()})
			continue
		}
		if boolFrom(result["ok"], false) {
			items = append(items, result)
		} else {
			failed = append(failed, result)
		}
	}
	return map[string]interface{}{
		"ok": true, "count": len(items), "failedCount": len(failed), "aiAvailable": true,
		"items": items, "failed": failed,
		"message": fmt.Sprintf("完成 %d 个市场，失败 %d 个", len(items), len(failed)),
	}, nil
}

func (s *Service) analyzeMarketReview(ctx context.Context, marketName string) (map[string]interface{}, error) {
	marketName = strings.ToUpper(strings.TrimSpace(marketName))
	if marketLabels[marketName] == "" {
		return map[string]interface{}{"ok": false, "market": marketName, "message": fmt.Sprintf("不支持的市场: %s", marketName)}, nil
	}
	contextData, err := s.collectMarketReviewContext(ctx, marketName)
	if err != nil {
		return nil, err
	}
	fallback := llm.RuleBasedMarketReview(contextData)
	parsed := map[string]interface{}(nil)
	source := "rule"
	modelName := ""
	message := "已用指标与资讯生成兜底复盘"
	models, _ := s.listMarketModels(ctx)
	for _, model := range models {
		temp := model.Temperature
		if temp <= 0 {
			temp = 0.2
		}
		result := s.llm.AnalyzeMarketReview(ctx, model.BaseURL, model.APIKey, model.ModelCode, contextData, temp)
		if result.OK {
			parsed = result.Result
			source = "ai"
			modelName = model.ModelCode
			message = "分析成功"
			break
		}
		message = fmt.Sprintf("模型失败，已回退指标复盘: %s", result.Error)
		if !shouldFailoverLLM(result.Code) {
			break
		}
	}
	normalized := normalizeMarketReviewResult(parsed, fallback)
	reviewID, err := s.upsertMarketReview(ctx, marketName, contextData, normalized, source, modelName, parsed, fallback)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"ok": true, "reviewId": reviewID, "market": marketName,
		"tradeDate": contextData["tradeDate"], "title": normalized["title"],
		"stance": normalized["stance"], "score": normalized["score"], "summary": normalized["summary"],
		"indexReview": normalized["index_review"], "newsReview": normalized["news_review"],
		"sentimentReview": normalized["sentiment_review"], "outlook": normalized["outlook"],
		"riskWarning": normalized["risk_warning"], "source": source, "modelName": modelName,
		"keyPoints": normalized["key_points"], "message": message,
	}, nil
}

func (s *Service) collectMarketReviewContext(ctx context.Context, marketName string) (map[string]interface{}, error) {
	benches := marketBenchmarks[marketName]
	symbols := benchmarkQuerySymbols(benches)
	reader := s.influxReader()
	grouped, err := reader.QueryLatestKlines(ctx, marketName, symbols, 2, "-60d")
	if err != nil {
		return nil, err
	}
	benchmarks := []map[string]interface{}{}
	tradeDate := nowBeijing().Format("2006-01-02")
	for i, b := range benches {
		quote := quoteFromBars(resolveBenchmarkBars(grouped, b.Symbol))
		if i == 0 {
			if td := stringFrom(quote["tradeDate"]); len(td) >= 10 {
				tradeDate = td[:10]
			}
		}
		benchmarks = append(benchmarks, map[string]interface{}{
			"symbol": b.Symbol, "name": b.Name,
			"last": quote["last"], "changeRate": quote["changeRate"], "changeText": quote["changeText"],
			"tradeDate": quote["tradeDate"],
		})
	}
	upCount, downCount, flatCount, sampleCount, snapOK := s.loadMarketBreadthFromSnapshot(ctx, marketName)
	if !snapOK {
		pool := []string{}
		for _, inst := range factor.TargetUniverse {
			if inst.Market == marketName && !strings.HasPrefix(inst.Symbol, "^") {
				pool = append(pool, inst.Symbol)
			}
			if len(pool) >= 24 {
				break
			}
		}
		if len(pool) > 0 {
			bars, err := reader.QueryLatestKlines(ctx, marketName, pool, 2, "-60d")
			if err == nil {
				for _, sym := range pool {
					q := quoteFromBars(bars[sym])
					chg, ok := q["changeRate"].(float64)
					if !ok {
						continue
					}
					if chg > 0 {
						upCount++
					} else if chg < 0 {
						downCount++
					} else {
						flatCount++
					}
				}
			}
		}
		sampleCount = upCount + downCount + flatCount
	}
	newsRows := s.loadFinanceBriefings(ctx, marketName, 8)
	sentimentRows := s.loadMatchingSentiment(ctx, marketName, 8)
	clusters := s.loadMarketHighImpactClusters(ctx, marketName, 5)
	contextData := map[string]interface{}{
		"market": marketName, "marketLabel": marketLabels[marketName], "tradeDate": tradeDate,
		"benchmarks": benchmarks, "upCount": upCount, "downCount": downCount, "flatCount": flatCount,
		"sampleCount": sampleCount, "news": newsRows, "sentiment": sentimentRows,
	}
	contextData["sentimentTrajectory"] = s.reviewP4SentimentTrajectory(ctx, marketName, benchmarks)
	addMarketCoreClustersToReviewContext(contextData, clusters)
	return contextData, nil
}

func addMarketCoreClustersToReviewContext(contextData map[string]interface{}, clusters []map[string]interface{}) {
	if len(clusters) == 0 {
		return
	}
	contextData["marketCoreClusters"] = clusters
	news, _ := contextData["news"].([]map[string]interface{})
	coreNews := make([]map[string]interface{}, 0, len(clusters)+len(news))
	for i, c := range clusters {
		headline := fmt.Sprintf("【市场核心事件簇（多源聚合）】%d. %s", i+1, stringFrom(c["eventType"]))
		summary := fmt.Sprintf("%s；惊喜%.2f，情绪%.2f，高风险%v，来源%d，级联%.2f", llm.TruncateRunes(stringFrom(c["summary"]), 100), floatFromMap(c["surprise"]), floatFromMap(c["sentiment"]), c["highRisk"], intFrom(c["sourceCount"]), floatFromMap(c["cascadeVelocity"]))
		coreNews = append(coreNews, map[string]interface{}{"headline": headline, "summary": summary, "source": "sentiment_event_cluster"})
	}
	contextData["news"] = append(coreNews, news...)
}

func floatFromMap(v interface{}) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}

func reviewP4Int(data map[string]interface{}, keys ...string) int {
	for _, key := range keys {
		if value, ok := data[key]; ok {
			return int(floatFromMap(value))
		}
	}
	return 0
}

func (s *Service) reviewP4SentimentTrajectory(ctx context.Context, market string, benchmarks []map[string]interface{}) map[string]interface{} {
	column := map[string]string{"US": "us_score", "HK": "hk_score", "CN": "a_score"}[market]
	result := map[string]interface{}{"dailyScores": []float64{}, "deltaS3d": 0.0, "acceleration": 0.0, "divergence": "无明显背离"}
	if column == "" || s == nil || s.db == nil {
		return result
	}
	rows, err := s.db.QueryContext(ctx, "SELECT create_time, "+column+" FROM sentiment_analysis WHERE create_time >= DATE_SUB(NOW(), INTERVAL 7 DAY) ORDER BY create_time DESC LIMIT 7")
	if err != nil {
		return result
	}
	defer rows.Close()
	scores := []float64{}
	for rows.Next() {
		var at interface{}
		var score sql.NullFloat64
		if rows.Scan(&at, &score) == nil && score.Valid {
			scores = append(scores, score.Float64)
		}
	}
	for i, j := 0, len(scores)-1; i < j; i, j = i+1, j-1 {
		scores[i], scores[j] = scores[j], scores[i]
	}
	result["dailyScores"] = scores
	if len(scores) >= 3 {
		recent := scores[len(scores)-3:]
		prior := scores[:len(scores)-3]
		avg := func(a []float64) float64 {
			if len(a) == 0 {
				return 0
			}
			n := 0.0
			for _, v := range a {
				n += v
			}
			return n / float64(len(a))
		}
		delta := avg(recent) - avg(prior)
		result["deltaS3d"] = delta
		if len(scores) >= 4 {
			result["acceleration"] = delta - (scores[len(scores)-3] - scores[len(scores)-4])
		}
		if len(benchmarks) > 0 {
			change := floatFromMap(benchmarks[0]["changeRate"])
			if delta > 0.3 && change < 0 {
				result["divergence"] = "价跌情绪升，底背离"
			} else if delta < -0.3 && change > 0 {
				result["divergence"] = "价升情绪降，顶背离"
			}
		}
	}
	return result
}

func isSchemaFallbackError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "1054") || strings.Contains(s, "unknown column")
}

func isMissingTableError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "1146") || strings.Contains(s, "doesn't exist") || strings.Contains(s, "does not exist")
}

func (s *Service) loadMarketHighImpactClusters(ctx context.Context, market string, limit int) []map[string]interface{} {
	if s == nil || s.db == nil || limit <= 0 {
		return []map[string]interface{}{}
	}
	queryFor := func(summary, revoked bool) string {
		summaryExpr := "c.rep_title"
		if summary {
			summaryExpr = "IFNULL(NULLIF(TRIM(c.multi_source_summary),''), c.rep_title)"
		}
		revokedFilter := ""
		if revoked {
			revokedFilter = " AND COALESCE(ei.revoked,0) = 0"
		}
		return fmt.Sprintf(`SELECT DISTINCT c.cluster_id, %s AS summary_text, IFNULL(c.event_type,''), IFNULL(c.surprise,0), IFNULL(c.sentiment,0), c.source_count, IFNULL(c.cascade_velocity,0), MAX(ei.high_risk) AS hr FROM sentiment_event_cluster c JOIN sentiment_entity_impact ei ON ei.cluster_id = c.cluster_id WHERE ei.market = ?%s AND c.last_seen_at >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 48 HOUR) GROUP BY c.cluster_id, summary_text, c.event_type, c.surprise, c.sentiment, c.source_count, c.cascade_velocity ORDER BY hr DESC, ABS(c.surprise) DESC, c.cascade_velocity DESC LIMIT ?`, summaryExpr, revokedFilter)
	}
	queries := []string{queryFor(true, true), queryFor(false, true), queryFor(false, false)}
	for _, query := range queries {
		rows, err := s.db.QueryContext(ctx, query, market, limit)
		if err != nil {
			if isMissingTableError(err) {
				return []map[string]interface{}{}
			}
			if isSchemaFallbackError(err) {
				continue
			}
			return []map[string]interface{}{}
		}
		out := []map[string]interface{}{}
		for rows.Next() {
			var id int64
			var summary, eventType sql.NullString
			var surprise, sentiment, cascade sql.NullFloat64
			var sourceCount, highRisk sql.NullInt64
			if rows.Scan(&id, &summary, &eventType, &surprise, &sentiment, &sourceCount, &cascade, &highRisk) != nil {
				continue
			}
			out = append(out, map[string]interface{}{"clusterID": id, "summary": summary.String, "eventType": eventType.String, "surprise": surprise.Float64, "sentiment": sentiment.Float64, "sourceCount": sourceCount.Int64, "cascadeVelocity": cascade.Float64, "highRisk": highRisk.Int64})
		}
		rows.Close()
		return out
	}
	return []map[string]interface{}{}
}

// loadMarketBreadthFromSnapshot aggregates market-wide advance/decline/flat counts from latest market_heat_snapshot.
func (s *Service) loadMarketBreadthFromSnapshot(ctx context.Context, marketName string) (up, down, flat, total int, ok bool) {
	if s == nil || s.db == nil {
		return 0, 0, 0, 0, false
	}
	var summary sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT IFNULL(summary_json,'{}') FROM market_heat_snapshot_meta WHERE market=? ORDER BY trade_date DESC, snap DESC LIMIT 1`, marketName).Scan(&summary)
	if err == nil {
		var data map[string]interface{}
		if json.Unmarshal([]byte(summary.String), &data) == nil {
			up = reviewP4Int(data, "advance", "advances", "advanceCount", "upCount")
			down = reviewP4Int(data, "decline", "declines", "declineCount", "downCount")
			flat = reviewP4Int(data, "flat", "flatCount")
			total = reviewP4Int(data, "total", "totalCount", "sampleCount")
			if total == 0 {
				total = up + down + flat
			}
			if total > 0 {
				return up, down, flat, total, true
			}
		}
	}
	var upCnt, downCnt, flatCnt, totCnt sql.NullInt64
	err = s.db.QueryRowContext(ctx, `
SELECT
  COALESCE(SUM(CASE WHEN change_pct > 0 THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN change_pct < 0 THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN change_pct = 0 THEN 1 ELSE 0 END), 0),
  COUNT(*)
FROM market_heat_snapshot
WHERE market = ? AND snap_time = (
  SELECT MAX(snap_time) FROM market_heat_snapshot WHERE market = ?
)`, marketName, marketName).Scan(&upCnt, &downCnt, &flatCnt, &totCnt)
	if err != nil || !totCnt.Valid || totCnt.Int64 <= 0 {
		return 0, 0, 0, 0, false
	}
	return int(upCnt.Int64), int(downCnt.Int64), int(flatCnt.Int64), int(totCnt.Int64), true
}

func (s *Service) loadFinanceBriefings(ctx context.Context, marketName string, limit int) []map[string]interface{} {
	rows, err := s.db.QueryContext(ctx, `
SELECT headline, summary, source_name FROM finance_briefing
WHERE market = ? ORDER BY generated_at DESC LIMIT ?`, marketName, limit)
	if err != nil {
		slog.Warn("market_review query finance_briefing failed", "market", marketName, "err", err)
		return []map[string]interface{}{}
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var headline, summary, source sql.NullString
		if err := rows.Scan(&headline, &summary, &source); err != nil {
			slog.Warn("market_review scan finance_briefing row failed", "market", marketName, "err", err)
			return out
		}
		text := llm.TruncateRunes(summary.String, 200)
		out = append(out, map[string]interface{}{
			"headline": headline.String, "summary": text, "source": source.String,
		})
	}
	if err := rows.Err(); err != nil {
		slog.Warn("market_review iterate finance_briefing failed", "market", marketName, "err", err)
	}
	return out
}

func (s *Service) loadMatchingSentiment(ctx context.Context, marketName string, limit int) []map[string]interface{} {
	keywords := marketNewsKeywords[marketName]
	rows, err := s.db.QueryContext(ctx, `
SELECT title, source, content FROM sentiment_news WHERE skip_analysis = 0 ORDER BY create_time DESC LIMIT 40`)
	if err != nil {
		slog.Warn("market_review query sentiment_news failed", "market", marketName, "err", err)
		return []map[string]interface{}{}
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var title, source, content sql.NullString
		if err := rows.Scan(&title, &source, &content); err != nil {
			return out
		}
		blob := strings.ToLower(title.String + " " + content.String)
		if len(keywords) > 0 {
			matched := false
			for _, kw := range keywords {
				if strings.EqualFold(kw, "US") {
					if regexp.MustCompile(`(?i)(^|[^a-z])us([^a-z]|$)`).MatchString(title.String + " " + content.String) {
						matched = true
						break
					}
				} else if strings.Contains(blob, strings.ToLower(kw)) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		text := llm.TruncateRunes(content.String, 160)
		out = append(out, map[string]interface{}{"title": title.String, "source": source.String, "content": text})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *Service) upsertMarketReview(ctx context.Context, marketName string, contextData, result map[string]interface{}, source, modelName string, parsed, fallback map[string]interface{}) (int64, error) {
	tradeDate := stringFrom(contextData["tradeDate"])
	var existingID sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT review_id FROM market_daily_review WHERE market = ? AND trade_date = ? LIMIT 1`, marketName, tradeDate).Scan(&existingID)
	if err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	now := nowBeijing()
	rawJSON := dumpJSON(map[string]interface{}{"parsed": parsed, "fallback": fallback}, 60000)
	if existingID.Valid {
		_, err = s.db.ExecContext(ctx, `
UPDATE market_daily_review SET title=?, stance=?, score=?, summary=?, index_review=?, news_review=?,
  sentiment_review=?, outlook=?, risk_warning=?, source=?, model_name=?, context_json=?, raw_json=?, analysis_time=?
WHERE review_id=?`,
			result["title"], result["stance"], result["score"], result["summary"],
			result["index_review"], result["news_review"], result["sentiment_review"],
			result["outlook"], result["risk_warning"], source, modelName,
			dumpJSON(contextData, 60000), rawJSON, now, existingID.Int64,
		)
		return existingID.Int64, err
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO market_daily_review (
  market, trade_date, title, stance, score, summary, index_review, news_review,
  sentiment_review, outlook, risk_warning, source, model_name, context_json, raw_json, analysis_time
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		marketName, tradeDate, result["title"], result["stance"], result["score"], result["summary"],
		result["index_review"], result["news_review"], result["sentiment_review"],
		result["outlook"], result["risk_warning"], source, modelName,
		dumpJSON(contextData, 60000), rawJSON, now,
	)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, nil
}
