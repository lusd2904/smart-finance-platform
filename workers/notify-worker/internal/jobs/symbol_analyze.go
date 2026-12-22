package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	mktscore "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

func (s *Service) analyzeSymbol(ctx context.Context, symbol, marketName string, useAI bool, name string) (map[string]interface{}, error) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	marketName = strings.ToUpper(strings.TrimSpace(marketName))
	if marketName == "" {
		marketName = "US"
	}
	if symbol == "" {
		return map[string]interface{}{
			"ok": false, "available": false, "message": "标的代码不能为空", "symbol": symbol, "market": marketName,
		}, nil
	}
	if name == "" {
		name = s.resolveInstrumentName(symbol, marketName)
	}
	klines, err := s.loadKlines(ctx, marketName, []string{symbol})
	if err != nil {
		return nil, err
	}
	bars := klines[symbol]
	if len(bars) == 0 {
		return map[string]interface{}{
			"ok": false, "available": true,
			"message": fmt.Sprintf("标的 %s 暂无K线数据，请先同步", symbol),
			"symbol":  symbol, "market": marketName, "name": name,
		}, nil
	}
	mood, err := s.loadMood(ctx)
	if err != nil {
		return nil, err
	}
	row := s.scoreSymbolRow(ctx, symbol, name, marketName, bars, mood)
	if row == nil {
		return map[string]interface{}{
			"ok": false, "available": true,
			"message": fmt.Sprintf("标的 %s K线不足以计算指标", symbol),
			"symbol":  symbol, "market": marketName, "name": name, "klineCount": len(bars),
		}, nil
	}
	absaEvents := s.loadSymbolABSAEvents(ctx, marketName, symbol, 72)
	mlPrediction := s.loadSymbolMLPrediction(ctx, marketName, symbol)
	if metrics, ok := row["metrics"].(map[string]interface{}); ok {
		metrics["absaEvents"] = absaEvents
		metrics["mlPrediction"] = mlPrediction
	}
	row["absaEvents"] = absaEvents
	row["mlPrediction"] = mlPrediction
	symbolNews := s.loadSymbolNewsBundle(ctx, marketName, symbol, name, "")
	row["symbolNews"] = symbolNews
	row["newsReview"] = formatSymbolNewsReview(symbolNews)
	aiAvailable := false
	aiError := ""
	aiOK := false
	modelName := ""
	if useAI {
		models, err := s.listMarketModels(ctx)
		if err != nil {
			aiError = err.Error()
		} else if len(models) == 0 {
			aiError = "未配置可用 AI 模型（AI 管理 → 模型管理，适用范围选行情中心）"
		} else {
			aiAvailable = true
			contextData := s.buildAnalyzerContext(mood)
			for _, model := range models {
				temp := model.Temperature
				if temp <= 0 {
					temp = 0.2
				}
				result := s.llm.AnalyzeStockPick(ctx, model.BaseURL, model.APIKey, model.ModelCode, row, contextData, temp)
				modelName = model.ModelCode
				if result.OK {
					marketApplyAIResult(row, result.Result)
					applyAISentimentConsistencyGuard(row, symbolNews)
					aiOK = true
					break
				}
				aiError = result.Error
				if !shouldFailoverLLM(result.Code) {
					break
				}
			}
		}
	} else {
		aiError = "未启用 AI"
	}
	s.applyHighRiskEventVeto(row, filterSymbolEventsByAge(absaEvents, 24))
	message := "分析成功"
	if useAI && !aiOK && stringFrom(row["source"]) != "ai" {
		message = fmt.Sprintf("分析失败: %s", aiError)
	}
	out := map[string]interface{}{
		"ok": true, "available": aiAvailable, "symbol": symbol, "market": marketName, "name": name,
		"price": row["price"], "changePct": row["changePct"], "factorScore": row["factorScore"],
		"pickScore": row["pickScore"], "signal": row["signal"], "recommendation": row["recommendation"],
		"stance": row["stance"], "confidence": row["confidence"], "summary": row["summary"],
		"indicatorReview": row["indicatorReview"], "newsReview": row["newsReview"], "sentimentReview": row["sentimentReview"],
		"operationAdvice": row["operationAdvice"], "riskWarning": row["riskWarning"],
		"tags": row["tags"], "source": row["source"], "metrics": row["metrics"],
		"symbolNews": row["symbolNews"],
		"absaEvents": row["absaEvents"], "mlPrediction": row["mlPrediction"],
		"sentimentBlocked": row["sentimentBlocked"],
		"reason":           row["reason"], "klineCount": row["klineCount"], "message": message,
		"aiOk": aiOK,
	}
	if useAI && !aiOK {
		out["aiError"] = aiError
	}
	if stringFrom(row["source"]) == "ai" {
		out["modelName"] = modelName
	}
	return out, nil
}

func symbolQueryCandidates(symbol, marketName string) []string {
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	seen := map[string]bool{}
	out := []string{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(raw)
	if strings.EqualFold(marketName, "HK") {
		base := strings.TrimSuffix(raw, ".HK")
		add(base)
		digits := strings.TrimLeft(base, "0")
		if digits == "" {
			digits = "0"
		}
		if len(digits) < 4 {
			add(strings.Repeat("0", 4-len(digits)) + digits)
		} else {
			add(digits)
		}
		add(digits)
	}
	return out
}

func (s *Service) loadSymbolABSAEvents(ctx context.Context, marketName, symbol string, hours int) []map[string]interface{} {
	if s == nil || s.db == nil {
		return []map[string]interface{}{}
	}
	if hours <= 0 {
		hours = 72
	}
	candidates := symbolQueryCandidates(symbol, marketName)
	ph := make([]string, len(candidates))
	args := []interface{}{marketName}
	for i := range candidates {
		ph[i] = "?"
		args = append(args, candidates[i])
	}
	base := fmt.Sprintf("SELECT symbol, IFNULL(event_type,''), IFNULL(sentiment,0), IFNULL(high_risk,0), IFNULL(summary,''), event_time FROM sentiment_entity_impact WHERE market = ? AND symbol IN (%s) AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL %d HOUR) AND COALESCE(revoked,0)=0 ORDER BY high_risk DESC,event_time DESC LIMIT 5", strings.Join(ph, ","), hours)
	rows, err := s.db.QueryContext(ctx, base, args...)
	if isMissingColumnErr(err) {
		fallback := strings.Replace(base, " AND COALESCE(revoked,0)=0", "", 1)
		rows, err = s.db.QueryContext(ctx, fallback, args...)
	}
	if isMissingPickTableErr(err) || err != nil {
		return []map[string]interface{}{}
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var sym, typ, summary string
		var sentiment, highRisk float64
		var eventTime interface{}
		if err := rows.Scan(&sym, &typ, &sentiment, &highRisk, &summary, &eventTime); err != nil {
			continue
		}
		out = append(out, map[string]interface{}{"symbol": sym, "eventType": typ, "sentiment": sentiment, "highRisk": highRisk != 0, "summary": summary, "eventTime": eventTime})
	}
	return out
}

func (s *Service) loadSymbolMLPrediction(ctx context.Context, marketName, symbol string) map[string]interface{} {
	out := map[string]interface{}{}
	if s == nil || s.db == nil {
		return out
	}
	candidates := symbolQueryCandidates(symbol, marketName)
	ph := make([]string, len(candidates))
	args := []interface{}{marketName}
	for i, candidate := range candidates {
		ph[i] = "?"
		args = append(args, candidate)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT horizon, trade_date, ensemble_score, calibrated_prob, pred_excess_pct FROM algo_ml_prediction WHERE market = ? AND symbol IN ("+strings.Join(ph, ",")+") AND horizon IN (5,10) AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 14 DAY) ORDER BY trade_date DESC", args...)
	if isMissingColumnErr(err) || isMissingPickTableErr(err) || err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var horizon int
		var tradeDate string
		var score, prob, excess sql.NullFloat64
		if err := rows.Scan(&horizon, &tradeDate, &score, &prob, &excess); err != nil {
			continue
		}
		key := fmt.Sprintf("%dD", horizon)
		if _, exists := out[key]; exists {
			continue
		}
		out[key] = map[string]interface{}{"tradeDate": tradeDate, "ensembleScore": nullFloat(score), "calibratedProb": nullFloat(prob), "predExcessPct": nullFloat(excess)}
	}
	_ = rows.Close()
	if len(out) == 0 {
		return out
	}
	// Older schemas and lightweight DB mocks may not expose the auxiliary eval
	// table. Preserve prediction loading in that case, but reject explicit gate
	// failures and drift when an evaluation row is available.
	var evalDate, psi string
	var gate int
	if err := s.db.QueryRowContext(ctx, "SELECT as_of, IFNULL(psi_status,'ok'), IFNULL(gate_passed,0) FROM algo_ml_model_eval WHERE market=? AND horizon=5 AND model_name='ensemble' ORDER BY as_of DESC LIMIT 1", marketName).Scan(&evalDate, &psi, &gate); err == nil && (gate != 1 || strings.EqualFold(psi, "drift") || evalDate < nowBeijing().AddDate(0, 0, -14).Format("2006-01-02")) {
		return map[string]interface{}{}
	}
	return out
}

func filterSymbolEventsByAge(events []map[string]interface{}, hours int) []map[string]interface{} {
	if hours <= 0 {
		return events
	}
	cutoff := nowBeijing().Add(-time.Duration(hours) * time.Hour)
	out := make([]map[string]interface{}, 0, len(events))
	for _, event := range events {
		var at time.Time
		switch v := event["eventTime"].(type) {
		case time.Time:
			at = v
		case string:
			for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02"} {
				if parsed, err := time.ParseInLocation(layout, v, time.Local); err == nil {
					at = parsed
					break
				}
			}
		}
		if at.IsZero() || !at.Before(cutoff) {
			out = append(out, event)
		}
	}
	return out
}

func (s *Service) applyHighRiskEventVeto(row map[string]interface{}, events []map[string]interface{}) {
	if row == nil {
		return
	}
	recommendation := stringFrom(row["recommendation"])
	if recommendation != "买入" && recommendation != "关注" {
		return
	}
	for _, ev := range events {
		if !boolFrom(ev["highRisk"], false) || floatFrom(ev["sentiment"]) >= 0 {
			continue
		}
		row["recommendation"], row["stance"] = "观望", "偏空"
		row["operationAdvice"] = "暂缓买入，规避突发高危事件"
		row["sentimentBlocked"] = true
		note := "[高危事件否决] 近24h触发" + strings.TrimSpace(stringFrom(ev["summary"]))
		rw := strings.TrimSpace(stringFrom(row["riskWarning"]))
		if rw == "" || rw == "无" {
			row["riskWarning"] = note
		} else if !strings.Contains(rw, note) {
			row["riskWarning"] = rw + "；" + note
		}
		if tags, ok := row["tags"].([]string); ok && !containsString(tags, "高危事件否决") {
			row["tags"] = append(tags, "高危事件否决")
		}
		return
	}
}

func marketApplyAIResult(row map[string]interface{}, parsed map[string]interface{}) {
	mktscore.ApplyAIResult(row, parsed)
}

func flattenPickAnalysis(data map[string]interface{}) map[string]interface{} {
	recommendation := stringFrom(data["recommendation"])
	stance := stringFrom(data["stance"])
	confidence := data["confidence"]
	flat := map[string]interface{}{
		"ok": data["ok"], "available": data["available"], "symbol": data["symbol"], "market": data["market"],
		"name": data["name"], "price": data["price"], "changePct": data["changePct"],
		"factorScore": data["factorScore"], "pickScore": data["pickScore"], "signal": data["signal"],
		"recommendation": recommendation, "stance": stance, "confidence": confidence,
		"summary": data["summary"], "indicatorReview": data["indicatorReview"],
		"sentimentReview": data["sentimentReview"], "operationAdvice": data["operationAdvice"],
		"riskWarning": data["riskWarning"], "tags": data["tags"], "source": data["source"],
		"absaEvents": data["absaEvents"], "mlPrediction": data["mlPrediction"], "symbolNews": data["symbolNews"], "newsReview": data["newsReview"], "sentimentBlocked": data["sentimentBlocked"],
		"metrics": data["metrics"], "finalDecision": recommendation, "finalConfidence": confidence,
		"trend": stance, "advice": data["operationAdvice"], "message": data["message"],
		"aiOk": data["aiOk"], "aiError": data["aiError"], "modelName": data["modelName"],
	}
	return flat
}

func (s *Service) persistSymbolAIAnalysis(ctx context.Context, data map[string]interface{}) error {
	if !boolFrom(data["ok"], false) {
		return nil
	}
	raw := dumpJSON(map[string]interface{}{
		"recommendation": data["recommendation"], "stance": data["stance"], "confidence": data["confidence"],
		"summary": data["summary"], "indicatorReview": data["indicatorReview"],
		"sentimentReview": data["sentimentReview"], "operationAdvice": data["operationAdvice"],
		"riskWarning": data["riskWarning"], "pickScore": data["pickScore"],
		"factorScore": data["factorScore"], "signal": data["signal"], "source": data["source"],
	}, 60000)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO symbol_ai_analysis (
  symbol, market, price, final_decision, final_confidence, summary_text,
  indicators_json, raw_json, model_name, analysis_time
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		stringFrom(data["symbol"]), stringFrom(data["market"]), data["price"],
		data["recommendation"], data["confidence"], stringFrom(data["summary"]),
		dumpJSON(data["metrics"], 60000), raw, data["modelName"], nowBeijing(),
	)
	return err
}
