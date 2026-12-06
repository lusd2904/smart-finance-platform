package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/crypto"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/llm"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/timeutil"
)

const analyzeWindowMinutes = 1440

func (s *Store) RunSentimentAnalysis(ctx context.Context) (map[string]interface{}, error) {
	cfg, err := s.GetAiConfig(ctx)
	if err != nil {
		return nil, err
	}
	models, err := s.resolveSentimentModels(ctx)
	if err != nil || len(models) == 0 {
		return nil, fmt.Errorf("请先在AI配置中填写Base URL、API Key与模型名称")
	}
	limit := cfg.MaxNewsPerRound
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := s.listUnanalyzedNews(ctx, limit, analyzeWindowMinutes)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return map[string]interface{}{
			"analyzed": 0, "analysisId": nil,
			"message": fmt.Sprintf("最近 %d 分钟内暂无待分析的舆情资讯", analyzeWindowMinutes),
		}, nil
	}
	news := make([]llm.NewsItem, 0, len(rows))
	ids := make([]int64, 0, len(rows))
	for _, r := range rows {
		content := ""
		if r.Content != nil {
			content = *r.Content
		}
		if r := []rune(content); len(r) > 800 {
			content = string(r[:800]) // rune-safe: 不切断中文 UTF-8
		}
		pub := ""
		if r.PubTime != nil {
			pub = r.PubTime.Format("2006-01-02 15:04")
		}
		news = append(news, llm.NewsItem{Source: r.Source, Title: r.Title, Content: content, PubTime: pub})
		ids = append(ids, r.NewsID)
	}
	client := llm.NewClient()
	var resp llm.AnalyzeResponse
	modelName := ""
	for idx, model := range models {
		apiKey := crypto.DecryptCredential(model.APIKey.String, s.cfg.CredentialEncryptionKey, s.cfg.JWTSecret)
		temp := 0.2
		if model.Temperature.Valid {
			temp = model.Temperature.Float64
		}
		modelName = model.ModelCode.String
		resp = client.Analyze(ctx, model.BaseURL.String, apiKey, modelName, news, temp)
		if resp.OK || resp.Code == 429 || !llm.ShouldFailover(resp.Code) || ctx.Err() != nil || idx+1 >= len(models) {
			break
		}
		slog.Warn("sentiment analyze model failover", "fromModel", modelName, "nextModel", models[idx+1].ModelCode.String, "code", resp.Code, "error", resp.Error)
	}
	if resp.Code == 429 {
		return map[string]interface{}{
			"analyzed": 0, "analysisId": nil, "rateLimited": true,
			"retryAfter": resp.RetryAfter, "message": "AI 分析触发限流，请稍后再试",
		}, nil
	}
	// 2026-10-30：分析失败不入库（资讯保持 analyzed='0'，由下一轮/补分析 lane 重试），只记日志。
	if !resp.OK || resp.Result == nil {
		slog.Warn("sentiment analyze failed (not persisted)", "model", modelName, "code", resp.Code, "news", len(ids), "error", resp.Error)
		return map[string]interface{}{
			"analyzed": 0, "analysisId": nil,
			"message": "分析失败（未入库，稍后重试）: " + resp.Error,
		}, nil
	}
	analysisID, err := s.persistAnalysis(ctx, ids, modelName, resp)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{"analyzed": len(ids), "analysisId": analysisID, "message": "分析成功"}, nil
}

func (s *Store) listUnanalyzedNews(ctx context.Context, limit int, windowMinutes int) ([]NewsRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT news_id, source, title, content, url, pub_time, uniq_hash, analyzed, create_time
FROM sentiment_news
WHERE skip_analysis = 0 AND analyzed = '0' AND create_time >= DATE_SUB(NOW(), INTERVAL ? MINUTE)
ORDER BY pub_time DESC LIMIT ?`, windowMinutes, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]NewsRow, 0, limit)
	for rows.Next() {
		var r NewsRow
		if err := rows.Scan(&r.NewsID, &r.Source, &r.Title, &r.Content, &r.URL, &r.PubTime, &r.UniqHash, &r.Analyzed, &r.CreateTime); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) persistAnalysis(ctx context.Context, newsIDs []int64, modelName string, resp llm.AnalyzeResponse) (int64, error) {
	if !resp.OK || resp.Result == nil {
		return 0, fmt.Errorf("refuse to persist failed sentiment analysis")
	}
	status := "1"
	var summary, usDir, hkDir, aDir, usReason, hkReason, aReason, risk sql.NullString
	var usScore, hkScore, aScore sql.NullFloat64
	var errMsg sql.NullString
	if resp.OK && resp.Result != nil {
		status = "0"
		summary = sql.NullString{String: resp.Result.Summary, Valid: resp.Result.Summary != ""}
		usDir = sql.NullString{String: resp.Result.US.Direction, Valid: true}
		hkDir = sql.NullString{String: resp.Result.HK.Direction, Valid: true}
		aDir = sql.NullString{String: resp.Result.A.Direction, Valid: true}
		usScore = sql.NullFloat64{Float64: resp.Result.US.Score, Valid: true}
		hkScore = sql.NullFloat64{Float64: resp.Result.HK.Score, Valid: true}
		aScore = sql.NullFloat64{Float64: resp.Result.A.Score, Valid: true}
		usReason = sql.NullString{String: resp.Result.US.Reason, Valid: true}
		hkReason = sql.NullString{String: resp.Result.HK.Reason, Valid: true}
		aReason = sql.NullString{String: resp.Result.A.Reason, Valid: true}
		risk = sql.NullString{String: resp.Result.RiskEvents, Valid: true}
	} else {
		errMsg = sql.NullString{String: strings.TrimSpace(resp.Error), Valid: resp.Error != ""}
	}
	idParts := make([]string, len(newsIDs))
	for i, id := range newsIDs {
		idParts[i] = fmt.Sprintf("%d", id)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
INSERT INTO sentiment_analysis
(news_count, news_ids, summary, us_direction, us_score, us_reason, hk_direction, hk_score, hk_reason,
 a_direction, a_score, a_reason, risk_events, model_name, status, error_msg, create_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		len(newsIDs), strings.Join(idParts, ","), summary, usDir, usScore, usReason,
		hkDir, hkScore, hkReason, aDir, aScore, aReason, risk, modelName, status, errMsg, timeutil.NowBeijing())
	if err != nil {
		return 0, err
	}
	analysisID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if resp.OK && len(newsIDs) > 0 {
		ph := strings.Repeat("?,", len(newsIDs)-1) + "?"
		args := make([]interface{}, len(newsIDs))
		for i, id := range newsIDs {
			args[i] = id
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sentiment_news SET analyzed='1' WHERE news_id IN ("+ph+")", args...); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return analysisID, nil
}
