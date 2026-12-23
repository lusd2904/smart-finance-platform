package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"

	crypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/newscollect"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/store"
)

const (
	// 2026-10-30: 实时轮按「采集时间」取最近 30 分钟内未分析的资讯（原来按 pub_time 10 分钟，
	// 晚到/采集滞后的资讯和失败轮次的资讯永远进不了分析 → 积压 4 万条）。
	// 再限制 pub_time 在 24 小时内，更早的交给补分析 lane（sentiment_backfill.go）。
	analyzeWindowMinutes = 30
	liveMaxPubAgeHours   = 24
	maxNewsSafetyCap     = 200
)

const liveEffectiveTimeSQL = `((pub_time IS NOT NULL AND pub_time >= DATE_SUB(NOW(), INTERVAL ? HOUR))
  OR (pub_time IS NULL AND create_time IS NOT NULL AND create_time >= DATE_SUB(NOW(), INTERVAL ? HOUR)))`

const missingTimeArchiveSQL = `INSERT IGNORE INTO sentiment_news_dropped (news_id, source, title, content, url, pub_time, uniq_hash, create_time, drop_reason, drop_time)
SELECT news_id, source, title, content, url, pub_time, uniq_hash, create_time, 'missing_time', NOW()
FROM sentiment_news WHERE news_id = ?`

type unanalyzedNews struct {
	NewsID        int64
	Source        string
	Title         string
	Content       string
	URL           string
	PubTime       string
	PubAt         time.Time
	EffectiveTime time.Time
	TimeSource    string
	CreateAt      time.Time
}

type aiModelRow struct {
	ModelID     int64
	BaseURL     string
	APIKey      string
	ModelCode   string
	Temperature float64
	Scope       string
}

func (s *Service) RunSentimentCollect(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	sources, err := s.sentimentEnabledSources(ctx)
	if err != nil {
		return nil, err
	}
	if boolFrom(payload["includeFilings"], true) {
		seen := make(map[string]bool, len(sources)+len(newscollect.FilingSources))
		for _, src := range sources {
			seen[strings.ToLower(strings.TrimSpace(src))] = true
		}
		for _, f := range newscollect.FilingSources {
			if !seen[f] {
				seen[f] = true
				sources = append(sources, f)
			}
		}
	}
	items, reports := newscollect.Collect(ctx, s.newsClient(), sources)
	saved, err := s.insertSentimentNews(ctx, items)
	if err != nil {
		return nil, err
	}
	lbSynced, lbErr := s.syncSymbolContentToSentimentNews(ctx)
	if lbErr != nil {
		slog.Warn("sync symbol_content_cache to sentiment_news failed", "err", lbErr)
	}
	pending, err := s.countPendingSentimentNews(ctx, analyzeWindowMinutes)
	if err != nil {
		return nil, err
	}
	result := map[string]interface{}{
		"fetched":          len(items),
		"saved":            saved,
		"longbridgeSynced": lbSynced,
		"pending":          pending,
		"sources":          sourceReports(reports),
		"message":          newscollect.Summarize(len(items), saved+lbSynced, pending, analyzeWindowMinutes, reports),
	}
	// Empty cron job_kwargs (job 100) omit analyze. Default true and honor
	// sentiment_ai_config.auto_analyze (also defaults to on).
	if !shouldAnalyzeFromPayload(payload) {
		return result, nil
	}
	autoAnalyze, err := s.sentimentAutoAnalyze(ctx)
	if err != nil {
		return nil, err
	}
	if autoAnalyze != "1" {
		result["analyzed"] = 0
		result["analysisId"] = nil
		result["message"] = "自动分析未开启"
		return result, nil
	}
	analyzeResult, err := s.RunSentimentAnalyze(ctx)
	if err != nil {
		result["analyzeError"] = err.Error()
		return result, err
	}
	for k, v := range analyzeResult {
		result[k] = v
	}
	return result, nil
}

func (s *Service) countPendingSentimentNews(ctx context.Context, windowMinutes int) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM sentiment_news
WHERE skip_analysis = 0 AND analyzed = '0' AND create_time >= DATE_SUB(NOW(), INTERVAL ? MINUTE)
		AND `+liveEffectiveTimeSQL, windowMinutes, liveMaxPubAgeHours, liveMaxPubAgeHours).Scan(&count)
	return count, err
}

func (s *Service) newsClient() *newscollect.Client {
	if s != nil && s.rss != nil {
		return s.rss
	}
	return newscollect.NewClient()
}

func (s *Service) sentimentEnabledSources(ctx context.Context) ([]string, error) {
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT enabled_sources FROM sentiment_ai_config ORDER BY config_id LIMIT 1`).Scan(&raw)
	if err == sql.ErrNoRows {
		return newscollect.SplitSources(""), nil
	}
	if err != nil {
		return nil, err
	}
	return newscollect.SplitSources(raw.String), nil
}

func (s *Service) insertSentimentNews(ctx context.Context, items []newscollect.Item) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	hashes := make([]string, 0, len(items))
	for _, item := range items {
		if item.UniqHash != "" {
			hashes = append(hashes, item.UniqHash)
		}
	}
	existing, err := s.existingSentimentHashes(ctx, hashes)
	if err != nil {
		return 0, err
	}
	fresh := newscollect.FilterFresh(items, existing)
	if len(fresh) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	stmt, err := tx.PrepareContext(ctx, `
INSERT IGNORE INTO sentiment_news (source, title, content, url, pub_time, uniq_hash, analyzed, skip_analysis, create_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	hasSkipCol := true
	if isMissingColumnErr(err) {
		hasSkipCol = false
		stmt, err = tx.PrepareContext(ctx, `
INSERT IGNORE INTO sentiment_news (source, title, content, url, pub_time, uniq_hash, analyzed, create_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	}
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	defer stmt.Close()
	now := nowBeijing()
	inserted := 0
	var quarantineIDs []int64
	for _, item := range fresh {
		var url any
		if strings.TrimSpace(item.URL) != "" {
			url = item.URL
		}
		var pubArg any
		missingPub := item.PubTime.IsZero()
		if !missingPub {
			pubArg = item.PubTime
		}
		var res sql.Result
		if hasSkipCol {
			skipVal := 0
			if missingPub {
				skipVal = 1
			}
			res, err = stmt.ExecContext(ctx, item.Source, item.Title, item.Content, url, pubArg, item.UniqHash, "0", skipVal, now)
		} else {
			res, err = stmt.ExecContext(ctx, item.Source, item.Title, item.Content, url, pubArg, item.UniqHash, "0", now)
		}
		if err != nil {
			_ = tx.Rollback()
			return inserted, err
		}
		if ra, rerr := res.RowsAffected(); rerr == nil && ra > 0 {
			if missingPub {
				if id, idErr := res.LastInsertId(); idErr == nil && id > 0 {
					quarantineIDs = append(quarantineIDs, id)
				}
				slog.Warn("news item has missing/unparseable pub_time; routing to quarantine", "source", item.Source, "title", llm.TruncateRunes(item.Title, 80))
				continue
			}
			inserted += int(ra)
		}
	}
	if err := tx.Commit(); err != nil {
		return inserted, err
	}
	for _, qid := range quarantineIDs {
		if qerr := s.quarantineMissingTimeNews(ctx, qid); qerr != nil {
			slog.Warn("quarantine ingested news with missing pub_time failed", "newsID", qid, "err", qerr)
		}
	}
	return inserted, nil
}

func (s *Service) existingSentimentHashes(ctx context.Context, hashes []string) (map[string]bool, error) {
	out := make(map[string]bool)
	if len(hashes) == 0 {
		return out, nil
	}
	placeholders := strings.Repeat("?,", len(hashes))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]interface{}, len(hashes))
	for i, h := range hashes {
		args[i] = h
	}
	rows, err := s.db.QueryContext(ctx, "SELECT uniq_hash FROM sentiment_news WHERE uniq_hash IN ("+placeholders+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out[h] = true
	}
	return out, rows.Err()
}

func sourceReports(reports []newscollect.SourceResult) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(reports))
	for _, r := range reports {
		m := map[string]interface{}{"source": r.Source, "fetched": r.Fetched}
		if r.Error != "" {
			m["error"] = r.Error
		}
		if r.Skipped != "" {
			m["skipped"] = r.Skipped
		}
		out = append(out, m)
	}
	return out
}

func (s *Service) RunSentimentAnalyze(ctx context.Context) (map[string]interface{}, error) {
	candidates, err := s.listSentimentModels(ctx)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, jobspec.Permanent(fmt.Errorf("请先在AI配置中填写Base URL、API Key与模型名称"))
	}
	maxNews, err := s.sentimentMaxNews(ctx)
	if err != nil {
		return nil, err
	}
	limit := maxNews
	if limit <= 0 || limit > maxNewsSafetyCap {
		limit = maxNewsSafetyCap
	}
	newsRows, err := s.listUnanalyzedNews(ctx, limit, analyzeWindowMinutes)
	if err != nil {
		return nil, err
	}
	if len(newsRows) == 0 {
		if _, cerr := s.ClusterAndAnalyzeEvents(ctx, nil, candidates); cerr != nil {
			slog.Warn("cluster and analyze pending events failed", "err", cerr)
		}
		return map[string]interface{}{
			"analyzed": 0, "analysisId": nil,
			"message": fmt.Sprintf("最近 %d 分钟内暂无待分析的舆情资讯", analyzeWindowMinutes),
		}, nil
	}
	llmNews := make([]llm.NewsItem, 0, len(newsRows))
	newsIDs := make([]int64, 0, len(newsRows))
	dedup := newTitleDeduper()
	if recentTitles, rerr := s.listRecentAnalyzedTitles(ctx, 6, 300); rerr != nil {
		slog.Warn("list recent analyzed titles failed", "err", rerr)
	} else {
		for _, t := range recentTitles {
			dedup.SeenOrAdd(t)
		}
	}
	dedupSkipped := 0
	for _, row := range newsRows {
		newsIDs = append(newsIDs, row.NewsID)
		if sentP4IsLowEntropy(row.Title, row.Content) {
			dedupSkipped++
			continue
		}
		if dedup.SeenOrAdd(row.Title) {
			dedupSkipped++
			continue // 相似标题（多源转载/跨轮次延后转载）只发一次给模型，ID 仍一起标记已分析
		}
		llmNews = append(llmNews, llm.NewsItem{
			Source: row.Source, Title: row.Title, Content: row.Content, PubTime: row.PubTime,
		})
	}
	if len(llmNews) == 0 {
		clusterStats, clusterErr := s.ClusterAndAnalyzeEvents(ctx, newsRows, candidates)
		if clusterErr != nil {
			return nil, clusterErr
		}
		if err := markNewsAnalyzedExec(ctx, s.db, newsIDs); err != nil {
			return nil, err
		}
		return map[string]interface{}{
			"analyzed":     len(newsIDs),
			"dedupSkipped": dedupSkipped,
			"clustersHit":  clusterStats.MatchedClusters,
			"absaImpacts":  clusterStats.ImpactsWritten,
			"analysisId":   nil,
			"message":      fmt.Sprintf("本轮 %d 条资讯均与近期已分析快讯重复，已自动去重归档", len(newsIDs)),
		}, nil
	}
	aiResult, usedModel := s.analyzeSentimentNews(ctx, candidates, llmNews)
	if usedModel == "" {
		return nil, jobspec.Permanent(fmt.Errorf("未找到可用的 AI 模型配置"))
	}
	if aiResult.Code == 429 {
		return map[string]interface{}{
			"analyzed": 0, "analysisId": nil, "rateLimited": true,
			"retryAfter": aiResult.RetryAfter,
			"message":    "AI 分析触发限流，请稍后再试，不要连续点击",
		}, nil
	}
	if !aiResult.OK {
		// 2026-10-30 用户要求：分析失败不入库。资讯保持 analyzed=0，下一轮（30 分钟窗口内）或补分析 lane 会再分析。
		sentimentFailCount.Add(1)
		slog.Warn("sentiment analyze failed (not persisted)", "model", usedModel, "news", len(newsIDs), "code", aiResult.Code, "error", truncateStr(aiResult.Error, 300))
		return map[string]interface{}{
			"analyzed": 0, "analysisId": nil,
			"message": fmt.Sprintf("分析失败（未入库，稍后重试）: %s", aiResult.Error),
		}, nil
	}
	analysisID, err := s.persistAnalysis(ctx, newsIDs, usedModel, aiResult, time.Time{}, "")
	if err != nil {
		return nil, err
	}
	clusterStats, cerr := s.ClusterAndAnalyzeEvents(ctx, newsRows, candidates)
	if cerr != nil {
		slog.Warn("cluster and analyze events failed", "err", cerr)
	}
	alertCtx, alertCancel := context.WithTimeout(ctx, 5*time.Second)
	if pushed, aerr := store.PushSentimentRiskAlerts(alertCtx, s.db, s.rdb); aerr != nil {
		slog.Warn("push sentiment risk alerts failed", "err", aerr)
	} else if pushed > 0 {
		slog.Info("pushed sentiment risk alerts", "count", pushed)
	}
	if hrPushed, herr := store.PushHighRiskEventAlerts(alertCtx, s.db, s.rdb); herr != nil {
		slog.Warn("push high risk event alerts failed", "err", herr)
	} else if hrPushed > 0 {
		slog.Info("pushed high risk event alerts", "count", hrPushed)
	}
	alertCancel()
	return map[string]interface{}{
		"analyzed":      len(newsIDs),
		"analysisId":    analysisID,
		"clustersNew":   clusterStats.NewClusters,
		"clustersHit":   clusterStats.MatchedClusters,
		"absaImpacts":   clusterStats.ImpactsWritten,
		"highRiskCount": clusterStats.HighRiskCount,
		"message":       "分析成功",
	}, nil
}

func sentP4IsLowEntropy(title, content string) bool {
	return strings.TrimSpace(title+content) == "" || newscollect.AssessNewsQuality(title, content, "").IsNoise
}

func (s *Service) sentimentAutoAnalyze(ctx context.Context) (string, error) {
	var auto sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT auto_analyze FROM sentiment_ai_config ORDER BY config_id LIMIT 1`).Scan(&auto)
	if err == sql.ErrNoRows {
		return "1", nil
	}
	if err != nil {
		return "", err
	}
	if auto.Valid {
		return auto.String, nil
	}
	return "1", nil
}

func (s *Service) sentimentMaxNews(ctx context.Context) (int, error) {
	var maxNews sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
SELECT max_news_per_round FROM sentiment_ai_config ORDER BY config_id LIMIT 1`).Scan(&maxNews)
	if err == sql.ErrNoRows {
		return maxNewsSafetyCap, nil
	}
	if err != nil {
		return 0, err
	}
	if maxNews.Valid {
		return int(maxNews.Int64), nil
	}
	return maxNewsSafetyCap, nil
}

func (s *Service) listUnanalyzedNews(ctx context.Context, limit int, windowMinutes int) ([]unanalyzedNews, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT news_id, source, title, COALESCE(content, ''), COALESCE(url, ''), pub_time, create_time
FROM sentiment_news
WHERE skip_analysis = 0 AND analyzed = '0' AND create_time >= DATE_SUB(NOW(), INTERVAL ? MINUTE)
  AND `+liveEffectiveTimeSQL+`
ORDER BY COALESCE(pub_time, create_time) DESC LIMIT ?`, windowMinutes, liveMaxPubAgeHours, liveMaxPubAgeHours, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]unanalyzedNews, 0, limit)
	for rows.Next() {
		var row unanalyzedNews
		var pub, created sql.NullTime
		var content, link string
		if err := rows.Scan(&row.NewsID, &row.Source, &row.Title, &content, &link, &pub, &created); err != nil {
			if row.NewsID != 0 {
				_ = s.quarantineMissingTimeNews(ctx, row.NewsID)
			}
			continue
		}
		row.Content = llm.TruncateRunes(content, 800)
		row.URL = strings.TrimSpace(link)
		effective, source, ok := resolveNewsEffectiveTime(pub, created)
		if !ok {
			if err := s.quarantineMissingTimeNews(ctx, row.NewsID); err != nil {
				slog.Warn("quarantine sentiment news without effective time failed", "newsID", row.NewsID, "err", err)
			}
			continue
		}
		row.EffectiveTime, row.PubAt, row.TimeSource = effective, effective, source
		if created.Valid {
			row.CreateAt = created.Time.UTC()
		}
		row.PubTime = formatBeijing(effective)
		out = append(out, row)
	}
	return out, rows.Err()
}

func resolveNewsEffectiveTime(pub, created sql.NullTime) (time.Time, string, bool) {
	if pub.Valid && !pub.Time.IsZero() {
		return pub.Time.UTC(), "pub_time", true
	}
	if created.Valid && !created.Time.IsZero() {
		return created.Time.UTC(), "create_time", true
	}
	return time.Time{}, "missing", false
}

func (s *Service) quarantineMissingTimeNews(ctx context.Context, newsID int64) error {
	if s == nil || s.db == nil || newsID == 0 {
		return nil
	}
	_, archiveErr := s.db.ExecContext(ctx, missingTimeArchiveSQL, newsID)
	query := `UPDATE sentiment_news SET skip_analysis = 1 WHERE news_id = ?`
	var optional []string
	for _, col := range []string{"quarantine_reason", "time_source"} {
		var exists int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'sentiment_news' AND COLUMN_NAME = ?`, col).Scan(&exists); err == nil && exists > 0 {
			optional = append(optional, col)
		}
	}
	if len(optional) > 0 {
		query = `UPDATE sentiment_news SET skip_analysis = 1`
		for _, col := range optional {
			if col == "quarantine_reason" {
				query += `, quarantine_reason = 'missing_time'`
			} else {
				query += `, time_source = 'missing'`
			}
		}
		query += ` WHERE news_id = ?`
	}
	_, updateErr := s.db.ExecContext(ctx, query, newsID)
	if archiveErr != nil {
		return archiveErr
	}
	return updateErr
}

func (s *Service) syncSymbolContentToSentimentNews(ctx context.Context) (int, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, source_item_id, title, COALESCE(summary, ''), COALESCE(source_link, ''), published_at, fetched_at
FROM symbol_content_cache
WHERE content_type IN ('news', 'announcement')
  AND fetched_at >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)
  AND TRIM(COALESCE(title, '')) != ''
ORDER BY fetched_at DESC LIMIT 80`)
	if err != nil {
		if strings.Contains(err.Error(), "1146") {
			return 0, nil
		}
		return 0, err
	}
	var items []newscollect.Item
	for rows.Next() {
		var sym, itemID, title, summary, link string
		var published, fetched sql.NullTime
		if rows.Scan(&sym, &itemID, &title, &summary, &link, &published, &fetched) != nil {
			continue
		}
		symU := strings.ToUpper(strings.TrimSpace(sym))
		cleanTitle := strings.TrimSpace(title)
		if symU != "" && !strings.Contains(strings.ToUpper(cleanTitle), symU) {
			cleanTitle = fmt.Sprintf("[%s] %s", symU, cleanTitle)
		}
		content := strings.TrimSpace(summary)
		if content == "" {
			content = cleanTitle
		}
		key := strings.TrimSpace(itemID)
		if key == "" {
			key = symU + ":" + cleanTitle
		}
		pubT, _, ok := resolveNewsEffectiveTime(published, fetched)
		if !ok {
			slog.Warn("skip symbol content without effective time", "symbol", sym, "itemID", itemID)
			continue
		}
		items = append(items, newscollect.Item{
			Source:   "longbridge",
			Title:    newscollect.Truncate(cleanTitle, 500),
			Content:  newscollect.Truncate(content, 4000),
			URL:      strings.TrimSpace(link),
			PubTime:  pubT,
			UniqHash: newscollect.MakeHash("longbridge", key),
		})
	}
	rErr := rows.Err()
	_ = rows.Close()
	if rErr != nil {
		return 0, rErr
	}
	return s.insertSentimentNews(ctx, items)
}

func (s *Service) listRecentAnalyzedTitles(ctx context.Context, lookbackHours, limit int) ([]string, error) {
	if s == nil || s.db == nil || lookbackHours <= 0 || limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT title FROM sentiment_news
WHERE skip_analysis = 0 AND analyzed = '1'
  AND create_time >= DATE_SUB(NOW(), INTERVAL ? HOUR)
ORDER BY news_id DESC LIMIT ?`, lookbackHours, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	titles := make([]string, 0, limit)
	for rows.Next() {
		var t sql.NullString
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		if strings.TrimSpace(t.String) != "" {
			titles = append(titles, t.String)
		}
	}
	return titles, rows.Err()
}

func (s *Service) listSentimentModels(ctx context.Context) ([]aiModelRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT model_id, base_url, api_key, model_code, temperature, scope
FROM ai_models WHERE status = '0' ORDER BY model_sort, model_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	complete := make([]aiModelRow, 0)
	for rows.Next() {
		var r aiModelRow
		var baseURL, apiKey, modelCode, scope sql.NullString
		var temp sql.NullFloat64
		if err := rows.Scan(&r.ModelID, &baseURL, &apiKey, &modelCode, &temp, &scope); err != nil {
			return nil, err
		}
		r.BaseURL = strings.TrimSpace(baseURL.String)
		r.APIKey = crypto.DecryptCredential(strings.TrimSpace(apiKey.String), s.cfg.CredentialKey, s.cfg.JWTSecret)
		r.ModelCode = strings.TrimSpace(modelCode.String)
		if temp.Valid {
			r.Temperature = temp.Float64
		}
		r.Scope = scope.String
		if r.BaseURL != "" && r.APIKey != "" && r.ModelCode != "" {
			complete = append(complete, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(complete) == 0 {
		return nil, nil
	}
	return orderSentimentModels(complete), nil
}

func shouldTryNextSentimentModel(code int) bool {
	return llm.ShouldFailover(code)
}

func shouldAnalyzeFromPayload(payload map[string]interface{}) bool {
	if payload == nil {
		return true
	}
	raw, ok := payload["analyze"]
	if !ok || raw == nil {
		return true
	}
	return boolFrom(raw, true)
}

func orderSentimentModels(models []aiModelRow) []aiModelRow {
	scored := make([]struct {
		row   aiModelRow
		score int
	}, len(models))
	preferredCodes := []string{"grok-4.6", "x-ai/grok-4.6"}
	scopeRank := map[string]int{"sentiment": 30, "global": 20, "chat": 10}
	for i, m := range models {
		score := scopeRank[strings.ToLower(strings.TrimSpace(m.Scope))] * 100
		for j, code := range preferredCodes {
			if m.ModelCode == code {
				score += 50 - j
			}
		}
		scored[i] = struct {
			row   aiModelRow
			score int
		}{row: m, score: score}
	}
	for i := 0; i < len(scored); i++ {
		for j := i + 1; j < len(scored); j++ {
			if scored[j].score > scored[i].score {
				scored[i], scored[j] = scored[j], scored[i]
			}
		}
	}
	out := make([]aiModelRow, len(scored))
	for i, s := range scored {
		out[i] = s.row
	}
	return out
}

// persistAnalysis stores a successful analysis only (failures are never written, 2026-10-30).
// createTime zero = now; title is optional (backfill rows use "补分析 ...").
func (s *Service) persistAnalysis(ctx context.Context, newsIDs []int64, modelName string, aiResult llm.AnalyzeResponse, createTime time.Time, title string) (int64, error) {
	if !aiResult.OK || aiResult.Result == nil {
		return 0, fmt.Errorf("refuse to persist failed sentiment analysis")
	}
	ids := make([]string, 0, len(newsIDs))
	for _, id := range newsIDs {
		ids = append(ids, fmt.Sprintf("%d", id))
	}
	now := nowBeijing()
	if !createTime.IsZero() {
		now = createTime
	}
	r := aiResult.Result
	ns := func(v string) sql.NullString { return sql.NullString{String: v, Valid: v != ""} }
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
INSERT INTO sentiment_analysis (
  news_count, news_ids, title, summary, us_direction, us_score, us_reason,
  hk_direction, hk_score, hk_reason, a_direction, a_score, a_reason,
  risk_events, model_name, status, error_msg, raw_response, create_time
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '0', NULL, ?, ?)`,
		len(newsIDs), strings.Join(ids, ","), ns(llm.TruncateRunes(title, 200)), ns(r.Summary), ns(r.US.Direction), r.US.Score, ns(r.US.Reason),
		ns(r.HK.Direction), r.HK.Score, ns(r.HK.Reason), ns(r.A.Direction), r.A.Score, ns(r.A.Reason), ns(r.RiskEvents), modelName, aiResult.Raw, now,
	)
	if err != nil {
		return 0, err
	}
	analysisID, _ := res.LastInsertId()
	if len(newsIDs) > 0 {
		if err := markNewsAnalyzedExec(ctx, tx, newsIDs); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return analysisID, nil
}

func markNewsAnalyzedExec(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...interface{}) (sql.Result, error)
}, newsIDs []int64) error {
	if len(newsIDs) == 0 {
		return nil
	}
	placeholders := strings.Repeat("?,", len(newsIDs))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]interface{}, len(newsIDs))
	for i, id := range newsIDs {
		args[i] = id
	}
	_, err := exec.ExecContext(ctx, "UPDATE sentiment_news SET analyzed='1' WHERE news_id IN ("+placeholders+")", args...)
	return err
}
