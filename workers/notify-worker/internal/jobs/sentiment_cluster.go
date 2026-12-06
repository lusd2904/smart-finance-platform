package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	crypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

const (
	clusterLookbackHours     = 48
	maxLoadedActiveClusters  = 500
	maxABSAClustersPerRound  = 12
	denseCosineMatchThresh   = 0.85
	sparseCosineMatchThresh  = 0.62
	simHashMaxHammingDist    = 8
	simHashMinSparseCosine   = 0.50
)

type clusterRunStats struct {
	NewClusters     int
	MatchedClusters int
	ImpactsWritten  int
	HighRiskCount   int
}

type activeEventCluster struct {
	ClusterID   int64
	Fingerprint string
	RepNewsID   int64
	RepSource   string
	RepTitle    string
	RepContent  string
	RepURL      string
	FirstSeen   time.Time
	LastSeen    time.Time
	NewsCount   int
	SourceCount int
	Sources     []string
	DenseVec    []float32
	SparseVec   map[string]float64
	SimHash     uint64
}

func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "1146") || strings.Contains(strings.ToLower(msg), "doesn't exist")
}

func sourcePriority(src string) int {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "sec_edgar", "hkex", "cninfo", "longbridge":
		return 2
	case "wallstreetcn", "eastmoney", "ths":
		return 1
	default:
		return 0
	}
}

func (s *Service) findActiveEmbeddingModel(ctx context.Context) *aiModelRow {
	if s == nil || s.db == nil {
		return nil
	}
	var r aiModelRow
	var baseURL, apiKey, modelCode, scope sql.NullString
	var temp sql.NullFloat64
	err := s.db.QueryRowContext(ctx, `
SELECT model_id, base_url, api_key, model_code, temperature, scope
FROM ai_models
WHERE status = '0' AND (LOWER(TRIM(scope)) = 'embedding' OR LOWER(TRIM(model_type)) = 'embedding')
ORDER BY model_sort, model_id LIMIT 1`).Scan(&r.ModelID, &baseURL, &apiKey, &modelCode, &temp, &scope)
	if err != nil {
		return nil
	}
	r.BaseURL = strings.TrimSpace(baseURL.String)
	r.APIKey = crypto.DecryptCredential(strings.TrimSpace(apiKey.String), s.cfg.CredentialKey, s.cfg.JWTSecret)
	r.ModelCode = strings.TrimSpace(modelCode.String)
	if temp.Valid {
		r.Temperature = temp.Float64
	}
	r.Scope = scope.String
	if r.BaseURL == "" || r.APIKey == "" || r.ModelCode == "" {
		return nil
	}
	return &r
}

func (s *Service) loadRecentEventClusters(ctx context.Context) ([]*activeEventCluster, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT cluster_id, IFNULL(fingerprint,''), rep_news_id, IFNULL(rep_source,''), rep_title, IFNULL(rep_url,''),
       IFNULL(embedding_json,''), IFNULL(sources_json,''), first_seen_at, last_seen_at, news_count, source_count
FROM sentiment_event_cluster
WHERE last_seen_at >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL ? HOUR)
ORDER BY last_seen_at DESC LIMIT ?`, clusterLookbackHours, maxLoadedActiveClusters)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]*activeEventCluster, 0, 64)
	for rows.Next() {
		var c activeEventCluster
		var embJSON, srcJSON string
		if scanErr := rows.Scan(
			&c.ClusterID, &c.Fingerprint, &c.RepNewsID, &c.RepSource, &c.RepTitle, &c.RepURL,
			&embJSON, &srcJSON, &c.FirstSeen, &c.LastSeen, &c.NewsCount, &c.SourceCount,
		); scanErr != nil {
			continue
		}
		if srcJSON != "" {
			_ = json.Unmarshal([]byte(srcJSON), &c.Sources)
		}
		if len(c.Sources) == 0 && c.RepSource != "" {
			c.Sources = []string{c.RepSource}
		}
		if embJSON != "" {
			_ = json.Unmarshal([]byte(embJSON), &c.DenseVec)
		}
		c.SparseVec = llm.SparseNgramVector(c.RepTitle)
		if fpVal, pErr := strconv.ParseUint(strings.TrimSpace(c.Fingerprint), 16, 64); pErr == nil && fpVal != 0 {
			c.SimHash = fpVal
		} else {
			c.SimHash = llm.ComputeSimHash64(c.RepTitle)
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

func matchBestCluster(
	clusters []*activeEventCluster,
	denseVec []float32,
	sparseVec map[string]float64,
	simHash uint64,
) (*activeEventCluster, float64) {
	var best *activeEventCluster
	bestScore := 0.0
	for _, c := range clusters {
		if len(denseVec) > 0 && len(c.DenseVec) == len(denseVec) {
			cos := llm.CosineSimFloat32(denseVec, c.DenseVec)
			if cos >= denseCosineMatchThresh && cos > bestScore {
				best = c
				bestScore = cos
			}
			continue
		}
		sp := llm.CosineSimSparse(sparseVec, c.SparseVec)
		hd := llm.HammingDistance64(simHash, c.SimHash)
		if (sp >= sparseCosineMatchThresh || (hd <= simHashMaxHammingDist && sp >= simHashMinSparseCosine)) && sp > bestScore {
			best = c
			bestScore = sp
		}
	}
	return best, bestScore
}

func appendUniqueSource(existing []string, src string) ([]string, bool) {
	s := strings.TrimSpace(src)
	if s == "" {
		return existing, false
	}
	for _, cur := range existing {
		if strings.EqualFold(cur, s) {
			return existing, false
		}
	}
	return append(existing, s), true
}

func cascadePerHour(firstSeen, lastSeen time.Time, count int) float64 {
	if count <= 0 {
		count = 1
	}
	span := lastSeen.Sub(firstSeen).Hours()
	if span < 0.5 {
		span = 0.5
	}
	return math.Round((float64(count)/span)*100) / 100
}

// ClusterAndAnalyzeEvents groups incoming news within 48h semantic windows (dense embeddings when configured,
// local n-gram + SimHash fallback otherwise), then runs cluster-level ABSA & entity impact extraction.
func (s *Service) ClusterAndAnalyzeEvents(ctx context.Context, newsRows []unanalyzedNews, candidates []aiModelRow) (clusterRunStats, error) {
	var stats clusterRunStats
	if s == nil || s.db == nil || len(newsRows) == 0 {
		return stats, nil
	}
	activeClusters, err := s.loadRecentEventClusters(ctx)
	if err != nil {
		if isMissingTableErr(err) {
			return stats, nil
		}
		return stats, err
	}

	llmCli := s.llm
	if llmCli == nil {
		llmCli = llm.NewClient()
	}

	var newsDense [][]float32
	if embModel := s.findActiveEmbeddingModel(ctx); embModel != nil {
		texts := make([]string, len(newsRows))
		for i, nr := range newsRows {
			texts[i] = nr.Title + "\n" + llm.TruncateRunes(nr.Content, 350)
		}
		if vecs, eErr := llmCli.Embed(ctx, embModel.BaseURL, embModel.APIKey, embModel.ModelCode, texts); eErr != nil {
			slog.Warn("embedding fallback to local sparse clustering", "model", embModel.ModelCode, "err", eErr)
		} else if len(vecs) == len(newsRows) {
			newsDense = vecs
		}
	}

	newClusters := make([]*activeEventCluster, 0, len(newsRows))
	for i, row := range newsRows {
		if ctx.Err() != nil {
			break
		}
		var dVec []float32
		if i < len(newsDense) {
			dVec = newsDense[i]
		}
		combinedText := row.Title + " " + llm.TruncateRunes(row.Content, 300)
		spVec := llm.SparseNgramVector(combinedText)
		fp := llm.ComputeSimHash64(combinedText)
		eventAt := row.PubAt
		if eventAt.IsZero() {
			eventAt = time.Now().UTC()
		}

		matched, simScore := matchBestCluster(activeClusters, dVec, spVec, fp)
		if matched != nil {
			if eventAt.After(matched.LastSeen) {
				matched.LastSeen = eventAt
			}
			if eventAt.Before(matched.FirstSeen) {
				matched.FirstSeen = eventAt
			}
			matched.NewsCount++
			matched.Sources, _ = appendUniqueSource(matched.Sources, row.Source)
			matched.SourceCount = len(matched.Sources)
			if matched.SourceCount == 0 {
				matched.SourceCount = 1
			}
			vel := cascadePerHour(matched.FirstSeen, matched.LastSeen, matched.NewsCount)
			srcJSON, _ := json.Marshal(matched.Sources)
			_, _ = s.db.ExecContext(ctx, `INSERT IGNORE INTO sentiment_cluster_news (news_id, cluster_id, similarity) VALUES (?, ?, ?)`,
				row.NewsID, matched.ClusterID, math.Round(simScore*1000)/1000)
			_, _ = s.db.ExecContext(ctx, `
UPDATE sentiment_event_cluster
SET last_seen_at = ?, news_count = ?, source_count = ?, sources_json = ?, cascade_velocity = ?
WHERE cluster_id = ?`,
				matched.LastSeen, matched.NewsCount, matched.SourceCount, string(srcJSON), vel, matched.ClusterID)
			stats.MatchedClusters++
			continue
		}

		var embStr sql.NullString
		if len(dVec) > 0 {
			if b, merr := json.Marshal(dVec); merr == nil {
				embStr = sql.NullString{String: string(b), Valid: true}
			}
		}
		sources := []string{}
		if strings.TrimSpace(row.Source) != "" {
			sources = []string{strings.TrimSpace(row.Source)}
		}
		srcJSON, _ := json.Marshal(sources)
		fpHex := fmt.Sprintf("%016x", fp)
		var urlVal sql.NullString
		if strings.TrimSpace(row.URL) != "" {
			urlVal = sql.NullString{String: strings.TrimSpace(row.URL), Valid: true}
		}
		res, ierr := s.db.ExecContext(ctx, `
INSERT INTO sentiment_event_cluster (
  fingerprint, rep_news_id, rep_source, rep_title, rep_url, embedding_json,
  first_seen_at, last_seen_at, news_count, source_count, sources_json, cascade_velocity, absa_status
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, 1.0, 'pending')`,
			fpHex, row.NewsID, strings.TrimSpace(row.Source), llm.TruncateRunes(row.Title, 512), urlVal, embStr,
			eventAt, eventAt, max(1, len(sources)), string(srcJSON),
		)
		if ierr != nil {
			if isMissingTableErr(ierr) {
				return stats, nil
			}
			continue
		}
		cid, _ := res.LastInsertId()
		if cid <= 0 {
			continue
		}
		_, _ = s.db.ExecContext(ctx, `INSERT IGNORE INTO sentiment_cluster_news (news_id, cluster_id, similarity) VALUES (?, ?, 1.0)`, row.NewsID, cid)
		nc := &activeEventCluster{
			ClusterID:   cid,
			Fingerprint: fpHex,
			RepNewsID:   row.NewsID,
			RepSource:   row.Source,
			RepTitle:    row.Title,
			RepContent:  row.Content,
			RepURL:      row.URL,
			FirstSeen:   eventAt,
			LastSeen:    eventAt,
			NewsCount:   1,
			SourceCount: max(1, len(sources)),
			Sources:     sources,
			DenseVec:    dVec,
			SparseVec:   spVec,
			SimHash:     fp,
		}
		activeClusters = append(activeClusters, nc)
		newClusters = append(newClusters, nc)
		stats.NewClusters++
	}

	sort.Slice(newClusters, func(i, j int) bool {
		pi, pj := sourcePriority(newClusters[i].RepSource), sourcePriority(newClusters[j].RepSource)
		if pi != pj {
			return pi > pj
		}
		if newClusters[i].SourceCount != newClusters[j].SourceCount {
			return newClusters[i].SourceCount > newClusters[j].SourceCount
		}
		if newClusters[i].NewsCount != newClusters[j].NewsCount {
			return newClusters[i].NewsCount > newClusters[j].NewsCount
		}
		return newClusters[i].LastSeen.After(newClusters[j].LastSeen)
	})
	if len(newClusters) > maxABSAClustersPerRound {
		newClusters = newClusters[:maxABSAClustersPerRound]
	}

	var loopErr error
	for _, nc := range newClusters {
		if err := ctx.Err(); err != nil {
			loopErr = err
			break
		}
		in := llm.ABSAClusterInput{
			ClusterID:      nc.ClusterID,
			SourceCount:    nc.SourceCount,
			NewsCount:      nc.NewsCount,
			Sources:        nc.Sources,
			CascadePerHour: cascadePerHour(nc.FirstSeen, nc.LastSeen, nc.NewsCount),
			RepSource:      nc.RepSource,
			RepTitle:       nc.RepTitle,
			RepContent:     nc.RepContent,
			PubTime:        formatBeijing(nc.LastSeen),
		}
		var parsed *llm.ABSAResult
		usedModel := ""
		absaStatus := "pending"
		for _, m := range candidates {
			resp := llmCli.AnalyzeEventClusterABSA(ctx, m.BaseURL, m.APIKey, m.ModelCode, in, m.Temperature)
			if resp.OK && resp.Result != nil {
				parsed = resp.Result
				usedModel = m.ModelCode
				absaStatus = "done"
				break
			}
			if resp.Code == 429 || !llm.ShouldFailover(resp.Code) {
				break
			}
		}
		if parsed == nil {
			parsed = llm.FallbackEventABSA(nc.RepSource, nc.RepTitle, nc.RepContent)
			usedModel = "rule-fallback"
			absaStatus = "fallback"
		}
		horizon := llm.HalfLifeHoursForEventType(parsed.EventType)
		rawABSA, _ := json.Marshal(parsed)
		_, _ = s.db.ExecContext(ctx, `
UPDATE sentiment_event_cluster
SET event_type = ?, novelty = ?, surprise = ?, sentiment = ?, horizon_hours = ?,
    absa_status = ?, absa_model = ?, raw_absa_json = ?
WHERE cluster_id = ?`,
			parsed.EventType, parsed.Novelty, parsed.Surprise, parsed.Sentiment, horizon,
			absaStatus, usedModel, string(rawABSA), nc.ClusterID)

		for _, imp := range parsed.EntityImpacts {
			hr := llm.IsHighRiskImpact(parsed.EventType, imp.Sentiment, parsed.Surprise)
			_, uerr := s.db.ExecContext(ctx, `
INSERT INTO sentiment_entity_impact (
  cluster_id, symbol, market, role, event_type, sentiment, surprise, novelty, horizon_hours, high_risk, summary, event_time
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE
  market = VALUES(market), event_type = VALUES(event_type), sentiment = VALUES(sentiment),
  surprise = VALUES(surprise), novelty = VALUES(novelty), horizon_hours = VALUES(horizon_hours),
  high_risk = VALUES(high_risk), summary = VALUES(summary), event_time = VALUES(event_time)`,
				nc.ClusterID, imp.Symbol, imp.Market, imp.Role, parsed.EventType,
				imp.Sentiment, parsed.Surprise, parsed.Novelty, horizon, boolToTinyInt(hr),
				llm.TruncateRunes(imp.Summary, 480), nc.LastSeen)
			if uerr == nil {
				stats.ImpactsWritten++
				if hr {
					stats.HighRiskCount++
				}
			}
		}
	}
	return stats, loopErr
}

func boolToTinyInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
