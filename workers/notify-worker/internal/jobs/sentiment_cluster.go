package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"log/slog"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	crypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

const (
	clusterLookbackHours    = 48
	maxLoadedActiveClusters = 500
	maxABSAClustersPerRound = 12
	denseCosineMatchThresh  = 0.85
	sparseCosineMatchThresh = 0.62
	simHashMaxHammingDist   = 8
	simHashMinSparseCosine  = 0.50
)

type clusterRunStats struct {
	NewClusters      int
	MatchedClusters  int
	ImpactsWritten   int
	HighRiskCount    int
	QueueLength      int
	OldestPendingAge time.Duration
	RetryCount       int
	FallbackCount    int
	RejectedEntities int
	LLMDuration      time.Duration
}

type activeEventCluster struct {
	ClusterID          int64
	Fingerprint        string
	RepNewsID          int64
	RepSource          string
	RepTitle           string
	RepContent         string
	RepURL             string
	FirstSeen          time.Time
	LastSeen           time.Time
	NewsCount          int
	SourceCount        int
	Sources            []string
	DenseVec           []float32
	SparseVec          map[string]float64
	SimHash            uint64
	EntityAnchors      []string
	TopicTags          []string
	MultiSourceSummary string
}

func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "1146") || strings.Contains(strings.ToLower(msg), "doesn't exist")
}

func isMissingColumnErr(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "1054") || strings.Contains(strings.ToLower(err.Error()), "unknown column"))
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

const entityAnchorDirectoryTTL = 30 * time.Minute

type entityAnchorDirectoryEntry struct {
	dir      *llm.EntityAnchorDirectory
	loadedAt time.Time
}

var entityAnchorDirectoryCache = struct {
	sync.Mutex
	entries map[*sql.DB]entityAnchorDirectoryEntry
}{entries: make(map[*sql.DB]entityAnchorDirectoryEntry)}

func (s *Service) loadEntityAnchorDirectory(ctx context.Context) *llm.EntityAnchorDirectory {
	if s == nil || s.db == nil {
		return nil
	}
	entityAnchorDirectoryCache.Lock()
	defer entityAnchorDirectoryCache.Unlock()
	now := time.Now()
	if entry, ok := entityAnchorDirectoryCache.entries[s.db]; ok && now.Sub(entry.loadedAt) < entityAnchorDirectoryTTL {
		return entry.dir
	}
	// Drop expired database pointers as well as refreshing this database's snapshot.
	for db, entry := range entityAnchorDirectoryCache.entries {
		if now.Sub(entry.loadedAt) >= entityAnchorDirectoryTTL {
			delete(entityAnchorDirectoryCache.entries, db)
		}
	}
	var dir *llm.EntityAnchorDirectory
	defer func() {
		if ctx.Err() == nil {
			entityAnchorDirectoryCache.entries[s.db] = entityAnchorDirectoryEntry{dir: dir, loadedAt: time.Now()}
		}
	}()
	rows, err := s.db.QueryContext(ctx, "SELECT market, symbol, name FROM market_instrument WHERE enabled='1' UNION ALL SELECT market,symbol,name FROM (SELECT market,symbol,MAX(name) AS name FROM market_heat_snapshot WHERE trade_date=(SELECT MAX(trade_date) FROM market_heat_snapshot) GROUP BY market,symbol LIMIT 3000) AS heat_directory")
	if schemaMissing(err) {
		rows, err = s.db.QueryContext(ctx, "SELECT market, symbol, name FROM market_instrument WHERE enabled='1'")
	}
	if isMissingColumnErr(err) {
		rows, err = s.db.QueryContext(ctx, "SELECT market, symbol, name FROM market_instrument")
	}
	if err != nil {
		return nil
	}
	var insts []llm.DirectoryInstrument
	for rows.Next() {
		var inst llm.DirectoryInstrument
		var name sql.NullString
		if rows.Scan(&inst.Market, &inst.Symbol, &name) != nil {
			continue
		}
		inst.Name = name.String
		insts = append(insts, inst)
	}
	rows.Close()
	if rows.Err() != nil || len(insts) == 0 {
		return nil
	}
	dir = llm.NewEntityAnchorDirectory(insts)
	return dir
}

func (s *Service) loadRecentEventClusters(ctx context.Context) ([]*activeEventCluster, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT cluster_id, IFNULL(fingerprint,''), rep_news_id, IFNULL(rep_source,''), rep_title, IFNULL(rep_url,''),
       IFNULL(embedding_json,''), IFNULL(sources_json,''), first_seen_at, last_seen_at, news_count, source_count
FROM sentiment_event_cluster
WHERE last_seen_at >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL ? HOUR)
ORDER BY last_seen_at DESC LIMIT ?`, clusterLookbackHours, maxLoadedActiveClusters)
	if err != nil {
		return nil, err
	}
	out := make([]*activeEventCluster, 0, 64)
	for rows.Next() {
		var c activeEventCluster
		values, scanErr := scanSQLColumns(rows)
		if scanErr != nil {
			continue
		}
		c.ClusterID = clusterSQLInt(values["cluster_id"])
		c.Fingerprint = clusterSQLString(values["fingerprint"])
		c.RepNewsID = clusterSQLInt(values["rep_news_id"])
		c.RepSource = clusterSQLString(values["rep_source"])
		c.RepTitle = clusterSQLString(values["rep_title"])
		c.RepURL = clusterSQLString(values["rep_url"])
		c.FirstSeen = clusterSQLTime(values["first_seen_at"])
		c.LastSeen = clusterSQLTime(values["last_seen_at"])
		c.NewsCount = int(clusterSQLInt(values["news_count"]))
		c.SourceCount = int(clusterSQLInt(values["source_count"]))
		embJSON := clusterSQLString(values["embedding_json"])
		srcJSON := clusterSQLString(values["sources_json"])
		if srcJSON != "" {
			_ = json.Unmarshal([]byte(srcJSON), &c.Sources)
		}
		if len(c.Sources) == 0 && c.RepSource != "" {
			c.Sources = []string{c.RepSource}
		}
		if embJSON != "" {
			_ = json.Unmarshal([]byte(embJSON), &c.DenseVec)
		}
		c.SparseVec = llm.SparseNgramVector(clusterP4FeatureText(c.RepTitle, c.RepContent))
		c.SimHash = llm.ComputeSimHash64(clusterP4FeatureText(c.RepTitle, c.RepContent))
		out = append(out, &c)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	byClusterID := make(map[int64]*activeEventCluster, len(out))
	clusterIDs := make([]interface{}, 0, len(out))
	byNewsID := make(map[int64][]*activeEventCluster, len(out))
	newsIDs := make([]interface{}, 0, len(out))
	for _, c := range out {
		byClusterID[c.ClusterID] = c
		clusterIDs = append(clusterIDs, c.ClusterID)
		if c.RepNewsID > 0 {
			if _, seen := byNewsID[c.RepNewsID]; !seen {
				newsIDs = append(newsIDs, c.RepNewsID)
			}
			byNewsID[c.RepNewsID] = append(byNewsID[c.RepNewsID], c)
		}
	}
	// Keep the single-cluster SQL shape compatible with older schema adapters.
	if len(out) == 1 {
		var anchorsJSON, summary string
		if e := s.db.QueryRowContext(ctx, "SELECT IFNULL(entity_anchors_json,''), IFNULL(multi_source_summary,'') FROM sentiment_event_cluster WHERE cluster_id=?", out[0].ClusterID).Scan(&anchorsJSON, &summary); e == nil {
			_ = json.Unmarshal([]byte(anchorsJSON), &out[0].EntityAnchors)
			out[0].MultiSourceSummary = summary
		}
	} else {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(clusterIDs)), ",")
		if extra, e := s.db.QueryContext(ctx, "SELECT cluster_id, IFNULL(entity_anchors_json,''), IFNULL(multi_source_summary,'') FROM sentiment_event_cluster WHERE cluster_id IN ("+ph+")", clusterIDs...); e == nil {
			for extra.Next() {
				var id int64
				var anchorsJSON, summary string
				if extra.Scan(&id, &anchorsJSON, &summary) != nil {
					continue
				}
				if c := byClusterID[id]; c != nil {
					_ = json.Unmarshal([]byte(anchorsJSON), &c.EntityAnchors)
					c.MultiSourceSummary = summary
				}
			}
			extra.Close()
		}
	}
	if len(newsIDs) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(newsIDs)), ",")
		if contents, e := s.db.QueryContext(ctx, "SELECT news_id, IFNULL(content,'') FROM sentiment_news WHERE news_id IN ("+ph+")", newsIDs...); e == nil {
			for contents.Next() {
				var id int64
				var content string
				if contents.Scan(&id, &content) != nil {
					continue
				}
				for _, c := range byNewsID[id] {
					c.RepContent = content
				}
			}
			contents.Close()
		}
	}
	dir := s.loadEntityAnchorDirectory(ctx)
	for _, c := range out {
		featureText := clusterP4FeatureText(c.RepTitle, c.RepContent)
		c.SparseVec = llm.SparseNgramVector(featureText)
		c.SimHash = llm.ComputeSimHash64(featureText)
		c.EntityAnchors = mergeStrings(c.EntityAnchors, llm.ExtractEntityAnchorsWithDir(featureText, dir))
		c.TopicTags = llm.ExtractEventTopicTags(featureText)
	}
	return out, nil
}

func scanSQLColumns(rows *sql.Rows) (map[string]any, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range values {
		dest[i] = &values[i]
	}
	if err := rows.Scan(dest...); err != nil {
		return nil, err
	}
	out := make(map[string]any, len(cols))
	for i, col := range cols {
		out[strings.ToLower(strings.TrimSpace(col))] = values[i]
	}
	return out, nil
}

func clusterSQLString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	default:
		return fmt.Sprint(x)
	}
}

func clusterSQLInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case uint64:
		return int64(x)
	case float64:
		return int64(x)
	case []byte:
		var n int64
		_, _ = fmt.Sscan(string(x), &n)
		return n
	case string:
		var n int64
		_, _ = fmt.Sscan(x, &n)
		return n
	default:
		return 0
	}
}

func clusterSQLTime(v any) time.Time {
	switch x := v.(type) {
	case time.Time:
		return x
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999", "2006-01-02 15:04:05"} {
			if parsed, err := time.ParseInLocation(layout, x, time.UTC); err == nil {
				return parsed
			}
		}
	case []byte:
		return clusterSQLTime(string(x))
	}
	return time.Time{}
}

func clusterP4FeatureText(title, content string) string {
	title = strings.TrimSpace(title)
	return title + " " + title + " " + llm.TruncateRunes(strings.TrimSpace(content), 300)
}

var entityClueRE = regexp.MustCompile(`(?i)\$[A-Z]{1,8}\b|\b[0-9]{4,6}\.(?:HK|SH|SZ|BJ)\b`)

func matchBestClusterWithAnchors(clusters []*activeEventCluster, denseVec []float32, sparseVec map[string]float64, simHash uint64, anchors, topics []string, eventAt time.Time) (*activeEventCluster, float64) {
	var best *activeEventCluster
	bestScore := 0.0
	for _, c := range clusters {
		if llm.HasOpposingTopicTags(topics, c.TopicTags) {
			continue
		}
		classic := 0.0
		if len(denseVec) > 0 && len(c.DenseVec) == len(denseVec) {
			classic = llm.CosineSimFloat32(denseVec, c.DenseVec)
			if classic < denseCosineMatchThresh {
				classic = 0
			}
		}
		sp := llm.CosineSimSparse(sparseVec, c.SparseVec)
		hd := llm.HammingDistance64(simHash, c.SimHash)
		if sp < sparseCosineMatchThresh && !(hd <= simHashMaxHammingDist && sp >= simHashMinSparseCosine) {
			sp = 0
		}
		if sp > classic {
			classic = sp
		}
		if classic == 0 {
			gap := math.Abs(eventAt.Sub(c.LastSeen).Hours())
			cross := llm.CrossLingualClusterScore(anchors, topics, c.EntityAnchors, c.TopicTags, gap)
			if cross >= 0.75 {
				classic = cross
			}
		}
		if classic > bestScore {
			best, bestScore = c, classic
		}
	}
	return best, bestScore
}

const maxMultiSourceSummaryRunes = 1800

func mergeMultiSourceSummary(existing string, row unanalyzedNews) string {
	line := "[" + strings.TrimSpace(row.Source) + "] " + strings.TrimSpace(row.Title)
	if content := strings.TrimSpace(row.Content); content != "" && !strings.Contains(line, content) {
		line += " — " + content
	}
	lines := strings.Split(strings.TrimSpace(existing), "\n")
	for i, current := range lines {
		if strings.TrimSpace(current) == line {
			return llm.TruncateRunes(strings.TrimSpace(existing), maxMultiSourceSummaryRunes)
		}
		if strings.TrimSpace(row.Source) != "" && strings.EqualFold(summarySource(current), strings.TrimSpace(row.Source)) {
			addition := strings.TrimSpace(strings.TrimPrefix(line, "["+strings.TrimSpace(row.Source)+"]"))
			if addition != "" && !strings.Contains(current, addition) {
				current += " |" + addition
			}
			lines[i] = current
			sort.SliceStable(lines, func(i, j int) bool {
				return sourcePriority(summarySource(lines[i])) > sourcePriority(summarySource(lines[j]))
			})
			return llm.TruncateRunes(strings.Join(lines, "\n"), maxMultiSourceSummaryRunes)
		}
	}
	if strings.TrimSpace(existing) != "" {
		lines = append(lines, line)
	} else {
		lines = []string{line}
	}
	sort.SliceStable(lines, func(i, j int) bool {
		return sourcePriority(summarySource(lines[i])) > sourcePriority(summarySource(lines[j]))
	})
	return llm.TruncateRunes(strings.Join(lines, "\n"), maxMultiSourceSummaryRunes)
}

func summarySource(line string) string {
	if strings.HasPrefix(line, "[") {
		if end := strings.IndexByte(line, ']'); end > 1 {
			return line[1:end]
		}
	}
	return ""
}

func mergeStrings(existing, added []string) []string {
	seen := map[string]bool{}
	out := append([]string(nil), existing...)
	for _, v := range existing {
		seen[v] = true
	}
	for _, v := range added {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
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

func sentP4UpdateClusterAtomic(ctx context.Context, db *sql.DB, c *activeEventCluster, row unanalyzedNews, score float64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	relation, relationErr := tx.ExecContext(ctx, "INSERT IGNORE INTO sentiment_cluster_news (news_id,cluster_id,similarity) VALUES (?,?,?)", row.NewsID, c.ClusterID, math.Round(score*1000)/1000)
	if relationErr != nil {
		if !schemaMissing(relationErr) {
			return relationErr
		}
	} else if affected, e := relation.RowsAffected(); e == nil && affected == 0 {
		return tx.Commit()
	}
	var first, last time.Time
	var count, sourceCount int
	var rawSources sql.NullString
	var summary sql.NullString
	locked, err := tx.QueryContext(ctx, "SELECT first_seen_at,last_seen_at,news_count,source_count,IFNULL(sources_json,'[]'),IFNULL(multi_source_summary,'') FROM sentiment_event_cluster WHERE cluster_id=? FOR UPDATE", c.ClusterID)
	if schemaMissing(err) {
		locked, err = tx.QueryContext(ctx, "SELECT first_seen_at,last_seen_at,news_count,source_count,IFNULL(sources_json,'[]') FROM sentiment_event_cluster WHERE cluster_id=? FOR UPDATE", c.ClusterID)
	}
	if err != nil {
		return err
	}
	cols, err := locked.Columns()
	if err != nil {
		locked.Close()
		return err
	}
	if !locked.Next() {
		err = locked.Err()
		locked.Close()
		// The cluster may have been removed since the active snapshot. The
		// deferred rollback also discards its tentative news relation.
		return err
	}
	switch len(cols) {
	case 5:
		err = locked.Scan(&first, &last, &count, &sourceCount, &rawSources)
	case 6:
		err = locked.Scan(&first, &last, &count, &sourceCount, &rawSources, &summary)
	case 12:
		// Older adapters return the complete active-cluster projection.
		var id, repID int64
		var fingerprint, source, title, url, embedding sql.NullString
		err = locked.Scan(&id, &fingerprint, &repID, &source, &title, &url, &embedding, &rawSources, &first, &last, &count, &sourceCount)
		if err == nil && id != c.ClusterID {
			err = fmt.Errorf("locked cluster %d does not match requested %d", id, c.ClusterID)
		}
		summary.String = c.MultiSourceSummary
	default:
		err = fmt.Errorf("unsupported locked cluster projection: %d columns", len(cols))
	}
	locked.Close()
	if err != nil {
		return err
	}
	var sources []string
	_ = json.Unmarshal([]byte(rawSources.String), &sources)
	if len(sources) == 0 && c.RepSource != "" {
		sources = []string{c.RepSource}
	}
	eventAt := row.PubAt
	if eventAt.IsZero() {
		eventAt = row.EffectiveTime
	}
	if eventAt.IsZero() {
		eventAt = time.Now().UTC()
	}
	if eventAt.After(last) {
		last = eventAt
	}
	if first.IsZero() || eventAt.Before(first) {
		first = eventAt
	}
	count++
	sources, _ = appendUniqueSource(sources, row.Source)
	sourceCount = max(1, len(sources))
	srcJSON, _ := json.Marshal(sources)
	vel := cascadePerHour(first, last, count)
	if _, err = tx.ExecContext(ctx, "UPDATE sentiment_event_cluster SET first_seen_at=?,last_seen_at=?,news_count=?,source_count=?,sources_json=?,cascade_velocity=? WHERE cluster_id=?", first, last, count, sourceCount, string(srcJSON), vel, c.ClusterID); err != nil {
		return err
	}
	if _, e := tx.ExecContext(ctx, "UPDATE sentiment_event_cluster SET entity_anchors_json=?,multi_source_summary=? WHERE cluster_id=?", string(sentP4MustJSON(c.EntityAnchors)), mergeMultiSourceSummary(summary.String, row), c.ClusterID); e != nil && !schemaMissing(e) {
		return e
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	c.FirstSeen, c.LastSeen, c.NewsCount, c.SourceCount, c.Sources, c.MultiSourceSummary = first, last, count, sourceCount, sources, mergeMultiSourceSummary(summary.String, row)
	return nil
}
func sentP4MustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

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

// Queue rows retain the generation and lease for fenced writes.
type queuedABSA struct {
	ID                                                     int64
	Source, Title, Content, URL, Sources, InputHash, Claim string
	FirstSeen, LastSeen                                    time.Time
	SourceCount, NewsCount, Attempts, Version              int
	Legacy                                                 bool
	EntityAnchors, TopicTags                               []string
	MultiSourceSummary                                     string
}

func schemaMissing(err error) bool { return isMissingColumnErr(err) || isMissingTableErr(err) }

// mergeABSAQueue implements dual-priority scheduling: 70% of each round's slots
// go to fresh events (<=12h, ordered by last_seen_at DESC) so recent events are
// never starved by old backlog, and 30% drain historical backlog. Unused slots
// from either bucket spill over to the other up to maxTotal.
func mergeABSAQueue(fresh, backlog []queuedABSA, maxTotal int) []queuedABSA {
	if maxTotal <= 0 {
		return nil
	}
	freshQuota := int(math.Round(float64(maxTotal) * 0.7))
	if freshQuota < 1 {
		freshQuota = 1
	}
	if freshQuota > maxTotal {
		freshQuota = maxTotal
	}
	out := make([]queuedABSA, 0, maxTotal)
	seen := make(map[int64]bool, maxTotal)
	var freshOverflow []queuedABSA
	for _, item := range fresh {
		if seen[item.ID] {
			continue
		}
		if len(out) < freshQuota {
			seen[item.ID] = true
			out = append(out, item)
		} else {
			freshOverflow = append(freshOverflow, item)
		}
	}
	for _, item := range backlog {
		if len(out) >= maxTotal {
			break
		}
		if seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out = append(out, item)
	}
	for _, item := range freshOverflow {
		if len(out) >= maxTotal {
			break
		}
		if seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out = append(out, item)
	}
	return out
}

func (s *Service) queryABSAQueueRows(ctx context.Context, whereNew, whereLegacy, orderClause string, limit int) ([]queuedABSA, error) {
	base := "SELECT c.cluster_id, IFNULL(c.rep_source,''), IFNULL(c.rep_title,''), IFNULL(c.rep_url,''), c.first_seen_at, c.last_seen_at, c.source_count, c.news_count, IFNULL(c.sources_json,''), "
	tail := " FROM sentiment_event_cluster c WHERE "
	rows, err := s.db.QueryContext(ctx, base+"IFNULL(c.absa_attempts,0), IFNULL(c.absa_input_hash,''), IFNULL(c.absa_version,0)"+tail+whereNew+orderClause, limit)
	legacy := false
	if schemaMissing(err) {
		legacy = true
		rows, err = s.db.QueryContext(ctx, base+"0, '', 0"+tail+whereLegacy+orderClause, limit)
	}
	if err != nil {
		return nil, err
	}
	var out []queuedABSA
	for rows.Next() {
		q := queuedABSA{Legacy: legacy}
		if err = rows.Scan(&q.ID, &q.Source, &q.Title, &q.URL, &q.FirstSeen, &q.LastSeen, &q.SourceCount, &q.NewsCount, &q.Sources, &q.Attempts, &q.InputHash, &q.Version); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, q)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) loadABSAQueue(ctx context.Context) ([]queuedABSA, int, time.Time, error) {
	var total int
	var oldest sql.NullTime
	err := s.db.QueryRowContext(ctx, "SELECT COUNT(*), MIN(create_time) FROM sentiment_event_cluster WHERE absa_status IN ('pending','retry','processing')").Scan(&total, &oldest)
	if err != nil && err != sql.ErrNoRows {
		return nil, 0, time.Time{}, err
	}
	dueNew := "((c.absa_status IN ('pending','retry') AND (c.absa_next_retry_at IS NULL OR c.absa_next_retry_at<=UTC_TIMESTAMP())) OR (c.absa_status='processing' AND (c.absa_claimed_at IS NULL OR c.absa_claimed_at<DATE_SUB(UTC_TIMESTAMP(), INTERVAL 15 MINUTE))))"
	dueLegacy := "(c.absa_status IN ('pending','retry') OR (c.absa_status='processing' AND c.update_time<DATE_SUB(UTC_TIMESTAMP(), INTERVAL 15 MINUTE)))"

	// 1. Fresh priority lane (70% quota): events seen in the last 12h, newest first.
	freshCond := " AND c.last_seen_at >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 12 HOUR)"
	freshOrder := " ORDER BY c.last_seen_at DESC, CASE WHEN LOWER(c.rep_source) IN ('sec_edgar','hkex','cninfo') THEN 1 ELSE 0 END DESC, c.cluster_id DESC LIMIT ?"
	fresh, err := s.queryABSAQueueRows(ctx, dueNew+freshCond, dueLegacy+freshCond, freshOrder, maxABSAClustersPerRound)
	if err != nil {
		return nil, total, oldest.Time, err
	}

	// 2. Backlog drain lane (30% quota): capped aging weight + source/event priority.
	backlogOrder := " ORDER BY (LEAST(TIMESTAMPDIFF(MINUTE,c.create_time,UTC_TIMESTAMP())/60.0, 24.0) + CASE WHEN LOWER(c.rep_source) IN ('sec_edgar','hkex','cninfo') THEN 6 ELSE 0 END + CASE WHEN c.event_type IN ('regulatory_probe','litigation','delisting_risk','earnings_miss') THEN 4 ELSE 0 END + LEAST(c.source_count,10)) DESC, c.create_time, c.cluster_id LIMIT ?"
	backlog, err := s.queryABSAQueueRows(ctx, dueNew, dueLegacy, backlogOrder, maxABSAClustersPerRound)
	if err != nil {
		return nil, total, oldest.Time, err
	}

	out := mergeABSAQueue(fresh, backlog, maxABSAClustersPerRound)
	// Release rows before looking up content, including with a one-connection pool.
	for i := range out {
		err = s.db.QueryRowContext(ctx, "SELECT IFNULL(n.content,'') FROM sentiment_news n JOIN sentiment_event_cluster c ON c.rep_news_id=n.news_id WHERE c.cluster_id=?", out[i].ID).Scan(&out[i].Content)
		if err != nil && err != sql.ErrNoRows && !schemaMissing(err) {
			return nil, total, oldest.Time, err
		}
		var anchorsJSON string
		_ = s.db.QueryRowContext(ctx, "SELECT IFNULL(entity_anchors_json,''), IFNULL(multi_source_summary,'') FROM sentiment_event_cluster WHERE cluster_id=?", out[i].ID).Scan(&anchorsJSON, &out[i].MultiSourceSummary)
		_ = json.Unmarshal([]byte(anchorsJSON), &out[i].EntityAnchors)
		if len(out[i].EntityAnchors) == 0 {
			out[i].EntityAnchors = llm.ExtractEntityAnchors(out[i].Title + " " + out[i].Content)
		}
		out[i].TopicTags = llm.ExtractEventTopicTags(out[i].Title + " " + out[i].Content + " " + out[i].MultiSourceSummary)
	}
	return out, total, oldest.Time, nil
}
func (s *Service) claimABSA(ctx context.Context, q *queuedABSA) (bool, error) {
	q.Claim = uuid.NewString()
	query := "UPDATE sentiment_event_cluster SET absa_status='processing', absa_claimed_by=?, absa_claimed_at=UTC_TIMESTAMP() WHERE cluster_id=? AND ((absa_status IN ('pending','retry') AND (absa_next_retry_at IS NULL OR absa_next_retry_at<=UTC_TIMESTAMP())) OR (absa_status='processing' AND (absa_claimed_at IS NULL OR absa_claimed_at<DATE_SUB(UTC_TIMESTAMP(), INTERVAL 15 MINUTE))))"
	r, err := s.db.ExecContext(ctx, query, q.Claim, q.ID)
	if schemaMissing(err) {
		q.Legacy = true
		r, err = s.db.ExecContext(ctx, "UPDATE sentiment_event_cluster SET absa_status='processing', update_time=UTC_TIMESTAMP() WHERE cluster_id=? AND (absa_status IN ('pending','retry') OR (absa_status='processing' AND update_time<DATE_SUB(UTC_TIMESTAMP(), INTERVAL 15 MINUTE)))", q.ID)
	}
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

type catalogSecurity struct{ Symbol, Market string }
type entityCatalog struct {
	instruments map[string]catalogSecurity
	aliases     map[string]map[string]catalogSecurity
	symbols     map[string]map[string]catalogSecurity
}
type clusterP4CatalogEntry struct {
	catalog  *entityCatalog
	loadedAt time.Time
}

var clusterP4CatalogCache = struct {
	sync.Mutex
	entries map[*sql.DB]clusterP4CatalogEntry
}{entries: map[*sql.DB]clusterP4CatalogEntry{}}

func securityKey(m, s string) string { return m + "|" + llm.CanonicalizeSymbol(s, m) }
func (s *Service) loadEntityCatalog(ctx context.Context) (*entityCatalog, error) {
	clusterP4CatalogCache.Lock()
	if entry, ok := clusterP4CatalogCache.entries[s.db]; ok && time.Since(entry.loadedAt) < entityAnchorDirectoryTTL {
		clusterP4CatalogCache.Unlock()
		return entry.catalog, nil
	}
	clusterP4CatalogCache.Unlock()
	c := &entityCatalog{instruments: map[string]catalogSecurity{}, aliases: map[string]map[string]catalogSecurity{}, symbols: map[string]map[string]catalogSecurity{}}
	rows, err := s.db.QueryContext(ctx, "SELECT symbol, market FROM market_instrument WHERE enabled='1'")
	if schemaMissing(err) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v catalogSecurity
		if err = rows.Scan(&v.Symbol, &v.Market); err != nil {
			rows.Close()
			return nil, err
		}
		v.Market = strings.ToUpper(strings.TrimSpace(v.Market))
		v.Symbol = llm.CanonicalizeSymbol(v.Symbol, v.Market)
		c.instruments[securityKey(v.Market, v.Symbol)] = v
		if c.symbols[v.Symbol] == nil {
			c.symbols[v.Symbol] = map[string]catalogSecurity{}
		}
		c.symbols[v.Symbol][securityKey(v.Market, v.Symbol)] = v
	}
	if heatRows, heatErr := s.db.QueryContext(ctx, `SELECT market,symbol FROM market_heat_snapshot WHERE trade_date=(SELECT MAX(trade_date) FROM market_heat_snapshot) GROUP BY market,symbol LIMIT 3000`); heatErr == nil {
		for heatRows.Next() {
			var v catalogSecurity
			if heatRows.Scan(&v.Market, &v.Symbol) == nil {
				v.Market = strings.ToUpper(strings.TrimSpace(v.Market))
				v.Symbol = llm.CanonicalizeSymbol(v.Symbol, v.Market)
				key := securityKey(v.Market, v.Symbol)
				if _, ok := c.instruments[key]; !ok {
					c.instruments[key] = v
					if c.symbols[v.Symbol] == nil {
						c.symbols[v.Symbol] = map[string]catalogSecurity{}
					}
					c.symbols[v.Symbol][key] = v
				}
			}
		}
		_ = heatRows.Close()
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	queries := []string{"SELECT alias_symbol, market, canonical_symbol FROM market_symbol_alias WHERE enabled='1'", "SELECT alias, market, symbol FROM market_symbol_alias", "SELECT alias_name, market, symbol FROM market_symbol_alias", "SELECT alias, '', symbol FROM market_symbol_alias", "SELECT alias_name, '', symbol FROM market_symbol_alias"}
	for _, query := range queries {
		rows, err = s.db.QueryContext(ctx, query)
		if isMissingTableErr(err) {
			clusterP4CatalogCache.Lock()
			clusterP4CatalogCache.entries[s.db] = clusterP4CatalogEntry{catalog: c, loadedAt: time.Now()}
			clusterP4CatalogCache.Unlock()
			return c, nil
		}
		if isMissingColumnErr(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	if schemaMissing(err) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var alias, mkt, sym string
		if err = rows.Scan(&alias, &mkt, &sym); err != nil {
			return nil, err
		}
		alias = strings.ToUpper(strings.TrimSpace(alias))
		mkt = strings.ToUpper(strings.TrimSpace(mkt))
		markets := []string{mkt}
		if mkt == "" {
			markets = []string{"US", "HK", "CN"}
		}
		for _, candidateMarket := range markets {
			if candidateMarket == "" {
				continue
			}
			key := securityKey(candidateMarket, sym)
			if v, ok := c.instruments[key]; ok {
				if c.aliases[alias] == nil {
					c.aliases[alias] = map[string]catalogSecurity{}
				}
				c.aliases[alias][key] = v
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	clusterP4CatalogCache.Lock()
	clusterP4CatalogCache.entries[s.db] = clusterP4CatalogEntry{catalog: c, loadedAt: time.Now()}
	clusterP4CatalogCache.Unlock()
	return c, nil
}
func symbolMarket(sym string) string {
	s := strings.ToUpper(strings.TrimSpace(sym))
	for suffix, m := range map[string]string{".HK": "HK", ".SH": "CN", ".SZ": "CN", ".BJ": "CN", ".US": "US"} {
		if strings.HasSuffix(s, suffix) {
			return m
		}
	}
	return ""
}
func (c *entityCatalog) resolve(symbol, market string) (catalogSecurity, string) {
	market = strings.ToUpper(strings.TrimSpace(market))
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	inferred := symbolMarket(symbol)
	if market != "" && market != "US" && market != "HK" && market != "CN" {
		return catalogSecurity{}, "invalid_market"
	}
	if inferred != "" && market != "" && inferred != market {
		return catalogSecurity{}, "market_mismatch"
	}
	if market == "" {
		market = inferred
	}
	matches := map[string]catalogSecurity{}
	if market != "" {
		if v, ok := c.instruments[securityKey(market, symbol)]; ok {
			matches[securityKey(market, symbol)] = v
		}
	} else {
		for _, candidateMarket := range []string{"US", "HK", "CN"} {
			if bySymbol := c.symbols[llm.CanonicalizeSymbol(symbol, candidateMarket)]; len(bySymbol) > 0 {
				for k, v := range bySymbol {
					matches[k] = v
				}
			}
		}
	}
	if len(matches) == 0 {
		for key, v := range c.aliases[symbol] {
			if market == "" || market == v.Market {
				matches[key] = v
			}
		}
	}
	if len(matches) == 1 {
		for _, v := range matches {
			return v, ""
		}
	}
	if len(matches) > 1 {
		return catalogSecurity{}, "ambiguous_symbol"
	}
	return catalogSecurity{}, "unknown_symbol"
}
func transientABSA(resp llm.ABSAResponse) bool {
	if resp.Code == 429 || resp.Code == 408 || resp.Code >= 500 {
		return true
	}
	msg := strings.ToLower(resp.Error)
	if strings.Contains(msg, "json parse failed") || strings.Contains(msg, "decode absa envelope") || strings.Contains(msg, "empty absa choices") || strings.Contains(msg, "output truncated") {
		return false
	}
	return resp.Code == 0 && (strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline") || strings.Contains(msg, "connection") || strings.Contains(msg, "eof"))
}
func retryDelay(attempt int) time.Duration {
	if attempt <= 1 {
		return 2 * time.Minute
	}
	if attempt == 2 {
		return 10 * time.Minute
	}
	return 30 * time.Minute
}
func eventInputHash(title, content string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(title) + "\n" + strings.TrimSpace(content)))
	return hex.EncodeToString(h[:])
}

// Reanalysis scheduling and its rolling-window audit marker share one row lock.
func (s *Service) maybeReanalyze(ctx context.Context, c *activeEventCluster, row unanalyzedNews) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hash, status string
	var sentiment float64
	var last sql.NullTime
	err = tx.QueryRowContext(ctx, "SELECT IFNULL(absa_input_hash,''), absa_status, IFNULL(sentiment,0), last_reanalyze_at FROM sentiment_event_cluster WHERE cluster_id=? FOR UPDATE", c.ClusterID).Scan(&hash, &status, &sentiment, &last)
	if err == sql.ErrNoRows {
		return nil
	}
	if schemaMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	newHash := eventInputHash(row.Title, row.Content)
	if hash == newHash || status == "processing" {
		return nil
	}
	text := row.Title + " " + row.Content
	oldText := c.RepTitle + " " + c.RepContent
	dir := s.loadEntityAnchorDirectory(ctx)
	oldAnchors := llm.ExtractEntityAnchorsWithDir(oldText, dir)
	newAnchors := llm.ExtractEntityAnchorsWithDir(text, dir)
	clues := entityClueRE.FindAllString(text, -1)
	newEntity := false
	for _, anchor := range newAnchors {
		found := false
		for _, previous := range oldAnchors {
			if anchor == previous {
				found = true
				break
			}
		}
		if !found {
			newEntity = true
			break
		}
	}
	for _, clue := range clues {
		if !strings.Contains(strings.ToUpper(oldText), strings.ToUpper(clue)) {
			newEntity = true
		}
	}
	lower := strings.ToLower(text)
	newNegative := strings.Contains(text, "调查") || strings.Contains(text, "处罚") || strings.Contains(text, "下滑") || strings.Contains(text, "亏损") || strings.Contains(lower, "miss") || strings.Contains(lower, "lawsuit")
	newPositive := strings.Contains(text, "上调") || strings.Contains(text, "增长") || strings.Contains(text, "获批") || strings.Contains(text, "超预期") || strings.Contains(lower, "beat") || strings.Contains(lower, "approved")
	refuted := sentiment < -0.3 && (strings.Contains(text, "辟谣") || strings.Contains(text, "澄清") || strings.Contains(text, "撤销") || strings.Contains(text, "不实") || strings.Contains(lower, "cleared")) && sourcePriority(row.Source) >= 1
	reversal := (sentiment < -0.3 && newPositive) || (sentiment > 0.3 && newNegative) || refuted
	if sourcePriority(row.Source) < 2 && !newEntity && !reversal {
		return nil
	}
	if last.Valid && time.Since(last.Time) < 30*time.Minute && !refuted {
		return nil
	}
	var count int
	err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM sentiment_entity_impact_history WHERE cluster_id=? AND action='reanalyze' AND create_time>DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)", c.ClusterID).Scan(&count)
	if schemaMissing(err) {
		err = tx.QueryRowContext(ctx, "SELECT CASE WHEN last_reanalyze_at<DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR) THEN 0 ELSE reanalyze_count_24h END FROM sentiment_event_cluster WHERE cluster_id=?", c.ClusterID).Scan(&count)
	}
	if err != nil {
		return err
	}
	if count >= 3 && !refuted {
		return nil
	}
	featureText := clusterP4FeatureText(row.Title, row.Content)
	fingerprint := fmt.Sprintf("%016x", llm.ComputeSimHash64(featureText))
	var embedding any
	if model := s.findActiveEmbeddingModel(ctx); model != nil {
		client := s.llm
		if client == nil {
			client = llm.NewClient()
		}
		denseText := strings.TrimSpace(row.Title) + "\n" + llm.TruncateRunes(row.Content, 350)
		if vectors, embedErr := client.Embed(ctx, model.BaseURL, model.APIKey, model.ModelCode, []string{denseText}); embedErr == nil && len(vectors) == 1 {
			if raw, marshalErr := json.Marshal(vectors[0]); marshalErr == nil {
				embedding = string(raw)
			}
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE sentiment_event_cluster SET absa_status='pending', absa_input_hash=?, rep_news_id=?, rep_source=?, rep_title=?, rep_url=?, fingerprint=?, embedding_json=?, absa_attempts=0, absa_next_retry_at=NULL, reanalyze_count_24h=?, last_reanalyze_at=UTC_TIMESTAMP() WHERE cluster_id=?", newHash, row.NewsID, row.Source, llm.TruncateRunes(row.Title, 512), row.URL, fingerprint, embedding, count+1, c.ClusterID)
	if schemaMissing(err) {
		_, err = tx.ExecContext(ctx, "UPDATE sentiment_event_cluster SET absa_status='pending',absa_input_hash=?,rep_news_id=?,rep_source=?,rep_title=?,rep_url=?,absa_attempts=0 WHERE cluster_id=?", newHash, row.NewsID, row.Source, llm.TruncateRunes(row.Title, 512), row.URL, c.ClusterID)
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO sentiment_entity_impact_history (cluster_id,analysis_version,action,symbol,event_time,input_hash,prompt_version) VALUES (?,0,'reanalyze','',UTC_TIMESTAMP(),?,?)", c.ClusterID, newHash, llm.ABSAPromptVersion)
	if err != nil && !schemaMissing(err) {
		return err
	}
	if err = tx.Commit(); err == nil {
		c.RepTitle = row.Title
		c.RepContent = row.Content
		c.SparseVec = llm.SparseNgramVector(clusterP4FeatureText(row.Title, row.Content))
		c.SimHash = llm.ComputeSimHash64(clusterP4FeatureText(row.Title, row.Content))
		c.DenseVec = nil
		if model := s.findActiveEmbeddingModel(ctx); model != nil {
			client := s.llm
			if client == nil {
				client = llm.NewClient()
			}
			if vectors, embedErr := client.Embed(ctx, model.BaseURL, model.APIKey, model.ModelCode, []string{clusterP4FeatureText(row.Title, row.Content)}); embedErr == nil && len(vectors) == 1 {
				c.DenseVec = vectors[0]
			}
		}
	}
	if err == nil && refuted {
		_, updateErr := s.db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET sentiment=sentiment*0.15,high_risk=0 WHERE cluster_id=? AND revoked=0", c.ClusterID)
		if isMissingColumnErr(updateErr) {
			_, updateErr = s.db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET high_risk=0 WHERE cluster_id=?", c.ClusterID)
		}
		if updateErr != nil && !schemaMissing(updateErr) {
			return updateErr
		}
	}
	return err
}

func sentP4States(c *activeEventCluster, row unanalyzedNews) (string, string, float64) {
	text := strings.ToLower(row.Title + " " + row.Content)
	verification := "unverified"
	if row.Source == "sec_edgar" || row.Source == "hkex" || row.Source == "cninfo" {
		verification = "officially_confirmed"
	} else if c.SourceCount >= 2 {
		verification = "corroborated"
	}
	if strings.Contains(text, "辟谣") || strings.Contains(text, "不实") || strings.Contains(text, "澄清") {
		if sourcePriority(row.Source) >= 1 {
			verification = "refuted"
		}
	}
	stage := "emerging"
	if c.NewsCount >= 3 {
		stage = "fermenting"
	}
	if c.NewsCount >= 6 {
		stage = "peaking"
	}
	if c.NewsCount >= 3 && time.Since(c.LastSeen) > 6*time.Hour {
		stage = "clarified_or_fading"
	}
	burst := cascadePerHour(c.FirstSeen, c.LastSeen, c.NewsCount)
	return verification, stage, burst
}
func sentP4PersistStates(ctx context.Context, db *sql.DB, id int64, verification, stage string, burst float64) {
	var avg, std sql.NullFloat64
	if err := db.QueryRowContext(ctx, "SELECT AVG(cascade_velocity),STDDEV_POP(cascade_velocity) FROM sentiment_event_cluster WHERE cluster_id<>? AND last_seen_at>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL 48 HOUR)", id).Scan(&avg, &std); err == nil && avg.Valid {
		if std.Valid && std.Float64 > 0 {
			burst = (burst - avg.Float64) / std.Float64
		} else {
			burst = burst - avg.Float64
		}
	}
	_, err := db.ExecContext(ctx, "UPDATE sentiment_event_cluster SET verification_state=?,lifecycle_stage=?,burst_zscore=? WHERE cluster_id=?", verification, stage, burst, id)
	if err != nil && !schemaMissing(err) {
		slog.Warn("write optional sentiment phase4 state failed", "cluster_id", id, "err", err)
	}
}
func sentP4HighRiskAllowed(q queuedABSA, impact llm.ABSAEntityImpact, eventType string, surprise float64) bool {
	return impact.Salience != "incidental" && (q.SourceCount > 1 || sourcePriority(q.Source) != 0) && llm.IsHighRiskImpact(eventType, impact.Sentiment, surprise)
}

func (s *Service) saveABSA(ctx context.Context, q queuedABSA, parsed *llm.ABSAResult, catalog *entityCatalog, model, status string, failure llm.ABSAResponse) (int, int, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	defer tx.Rollback()
	var version int
	var owner sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT IFNULL(absa_version,0), absa_claimed_by FROM sentiment_event_cluster WHERE cluster_id=? FOR UPDATE", q.ID).Scan(&version, &owner)
	if err == sql.ErrNoRows {
		version = q.Version
		owner = sql.NullString{}
		err = nil
	}
	if schemaMissing(err) {
		version = q.Version
		owner = sql.NullString{}
	} else if err != nil {
		return 0, 0, 0, err
	}
	if !q.Legacy && owner.Valid && owner.String != q.Claim {
		return 0, 0, 0, nil
	}
	if !q.Legacy && !owner.Valid {
		return 0, 0, 0, nil
	}
	version++
	horizon := llm.HalfLifeHoursForEventType(parsed.EventType)
	raw, _ := json.Marshal(parsed)
	hash := q.InputHash
	if hash == "" {
		hash = eventInputHash(q.Title, q.Content)
	}
	_, err = tx.ExecContext(ctx, "UPDATE sentiment_event_cluster SET event_type=?,novelty=?,surprise=?,sentiment=?,horizon_hours=?,absa_status=?,absa_model=?,raw_absa_json=?,absa_version=?,absa_prompt_version=?,absa_input_hash=?,absa_processed_at=UTC_TIMESTAMP(),absa_claimed_by=NULL,absa_claimed_at=NULL,absa_last_error=? WHERE cluster_id=?", parsed.EventType, parsed.Novelty, parsed.Surprise, parsed.Sentiment, horizon, status, model, string(raw), version, llm.ABSAPromptVersion, hash, llm.TruncateRunes(failure.Error, 480), q.ID)
	if schemaMissing(err) {
		_, err = tx.ExecContext(ctx, "UPDATE sentiment_event_cluster SET event_type=?,novelty=?,surprise=?,sentiment=?,horizon_hours=?,absa_status=?,absa_model=?,raw_absa_json=? WHERE cluster_id=?", parsed.EventType, parsed.Novelty, parsed.Surprise, parsed.Sentiment, horizon, status, model, string(raw), q.ID)
	}
	if err != nil {
		return 0, 0, 0, err
	}
	type oldImpact struct {
		symbol, market, role, event           string
		sentiment, surprise, novelty, horizon float64
		high                                  int
		summary                               string
		eventAt                               time.Time
	}
	oldRows, e := tx.QueryContext(ctx, "SELECT symbol,IFNULL(market,''),role,event_type,sentiment,surprise,novelty,horizon_hours,high_risk,IFNULL(summary,''),event_time FROM sentiment_entity_impact WHERE cluster_id=? AND revoked=0", q.ID)
	old := map[string]oldImpact{}
	if schemaMissing(e) {
		oldRows, e = tx.QueryContext(ctx, "SELECT symbol,IFNULL(market,''),role,event_type,sentiment,surprise,novelty,horizon_hours,high_risk,IFNULL(summary,''),event_time FROM sentiment_entity_impact WHERE cluster_id=?", q.ID)
	}
	if e == nil {
		for oldRows.Next() {
			var x oldImpact
			if e = oldRows.Scan(&x.symbol, &x.market, &x.role, &x.event, &x.sentiment, &x.surprise, &x.novelty, &x.horizon, &x.high, &x.summary, &x.eventAt); e != nil {
				break
			}
			old[securityKey(x.market, x.symbol)+"|"+x.role] = x
		}
		if e == nil {
			e = oldRows.Err()
		}
		oldRows.Close()
	}
	if schemaMissing(e) {
		old = map[string]oldImpact{}
	} else if e != nil {
		return 0, 0, 0, e
	}
	seen := map[string]bool{}
	written, high, rejected := 0, 0, 0
	for _, imp := range parsed.EntityImpacts {
		sec, reason := catalog.resolve(imp.Symbol, imp.Market)
		if reason != "" {
			rejected++
			_, e = tx.ExecContext(ctx, "INSERT INTO sentiment_entity_rejected (cluster_id,analysis_version,raw_symbol,raw_market,role,reject_reason,summary) VALUES (?,?,?,?,?,?,?)", q.ID, version, imp.Symbol, imp.Market, imp.Role, reason, llm.TruncateRunes(imp.Summary, 500))
			if schemaMissing(e) {
				continue
			}
			if e != nil {
				return 0, 0, 0, e
			}
			continue
		}
		imp.Symbol, imp.Market = sec.Symbol, sec.Market
		key := securityKey(imp.Market, imp.Symbol) + "|" + imp.Role
		seen[key] = true
		hr := sentP4HighRiskAllowed(q, imp, parsed.EventType, parsed.Surprise)
		eventAt := q.LastSeen
		_, e = tx.ExecContext(ctx, "INSERT INTO sentiment_entity_impact (cluster_id,symbol,market,role,event_type,sentiment,surprise,novelty,horizon_hours,high_risk,summary,event_time,analysis_version,revoked,revoked_at,alerted,alert_version,salience,confidence) VALUES (?,?,?,?,?,?,?,?,?,?,?, ?,?,0,NULL,0,0,?,?) ON DUPLICATE KEY UPDATE event_type=VALUES(event_type),sentiment=VALUES(sentiment),surprise=VALUES(surprise),novelty=VALUES(novelty),horizon_hours=VALUES(horizon_hours),high_risk=VALUES(high_risk),summary=VALUES(summary),event_time=VALUES(event_time),analysis_version=VALUES(analysis_version),salience=VALUES(salience),confidence=VALUES(confidence),revoked=0,revoked_at=NULL,alerted=0,alert_version=0", q.ID, imp.Symbol, imp.Market, imp.Role, parsed.EventType, imp.Sentiment, parsed.Surprise, parsed.Novelty, horizon, boolToTinyInt(hr), llm.TruncateRunes(imp.Summary, 480), eventAt, version, imp.Salience, imp.Confidence)
		if schemaMissing(e) {
			_, e = tx.ExecContext(ctx, "INSERT INTO sentiment_entity_impact (cluster_id,symbol,market,role,event_type,sentiment,surprise,novelty,horizon_hours,high_risk,summary,event_time) VALUES (?,?,?,?,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE event_type=VALUES(event_type),sentiment=VALUES(sentiment),surprise=VALUES(surprise),novelty=VALUES(novelty),horizon_hours=VALUES(horizon_hours),high_risk=VALUES(high_risk),summary=VALUES(summary),event_time=VALUES(event_time)", q.ID, imp.Symbol, imp.Market, imp.Role, parsed.EventType, imp.Sentiment, parsed.Surprise, parsed.Novelty, horizon, boolToTinyInt(hr), llm.TruncateRunes(imp.Summary, 480), eventAt)
		}
		if e != nil {
			return 0, 0, 0, e
		}
		written++
		if hr {
			high++
		}
		_, e = tx.ExecContext(ctx, "INSERT INTO sentiment_entity_impact_history (cluster_id,analysis_version,action,symbol,market,role,event_type,sentiment,surprise,novelty,horizon_hours,high_risk,summary,event_time,absa_model,prompt_version,input_hash) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)", q.ID, version, "upsert", imp.Symbol, imp.Market, imp.Role, parsed.EventType, imp.Sentiment, parsed.Surprise, parsed.Novelty, horizon, boolToTinyInt(hr), llm.TruncateRunes(imp.Summary, 480), eventAt, model, llm.ABSAPromptVersion, hash)
		if e != nil && !schemaMissing(e) {
			return 0, 0, 0, e
		}
	}
	for _, x := range old {
		key := securityKey(x.market, x.symbol) + "|" + x.role
		if seen[key] {
			continue
		}
		_, e = tx.ExecContext(ctx, "UPDATE sentiment_entity_impact SET revoked=1,revoked_at=UTC_TIMESTAMP(),high_risk=0,analysis_version=?,alerted=1 WHERE cluster_id=? AND market=? AND symbol=? AND role=?", version, q.ID, x.market, x.symbol, x.role)
		if schemaMissing(e) {
			_, e = tx.ExecContext(ctx, "UPDATE sentiment_entity_impact SET high_risk=0 WHERE cluster_id=? AND market=? AND symbol=? AND role=?", q.ID, x.market, x.symbol, x.role)
		}
		if e != nil {
			return 0, 0, 0, e
		}
		_, e = tx.ExecContext(ctx, "INSERT INTO sentiment_entity_impact_history (cluster_id,analysis_version,action,symbol,market,role,event_type,sentiment,surprise,novelty,horizon_hours,high_risk,summary,event_time,absa_model,prompt_version,input_hash) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)", q.ID, version, "revoke", x.symbol, x.market, x.role, x.event, x.sentiment, x.surprise, x.novelty, x.horizon, 0, x.summary, x.eventAt, model, llm.ABSAPromptVersion, hash)
		if e != nil && !schemaMissing(e) {
			return 0, 0, 0, e
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, 0, 0, err
	}
	return written, high, rejected, nil
}

// ClusterAndAnalyzeEvents groups incoming news within 48h semantic windows (dense embeddings when configured,
// local n-gram + SimHash fallback otherwise), then runs cluster-level ABSA & entity impact extraction.
func (s *Service) ClusterAndAnalyzeEvents(ctx context.Context, newsRows []unanalyzedNews, candidates []aiModelRow) (clusterRunStats, error) {
	var stats clusterRunStats
	if s == nil || s.db == nil {
		return stats, nil
	}
	activeClusters, err := s.loadRecentEventClusters(ctx)
	if err != nil {
		if isMissingTableErr(err) {
			return stats, nil
		}
		return stats, err
	}
	dir := s.loadEntityAnchorDirectory(ctx)

	llmCli := s.llm
	if llmCli == nil {
		llmCli = llm.NewClient()
	}

	var newsDense [][]float32
	if embModel := s.findActiveEmbeddingModel(ctx); embModel != nil && len(newsRows) > 0 {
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

	for i, row := range newsRows {
		if ctx.Err() != nil {
			break
		}
		var dVec []float32
		if i < len(newsDense) {
			dVec = newsDense[i]
		}
		combinedText := row.Title + " " + llm.TruncateRunes(row.Content, 300)
		featureText := clusterP4FeatureText(row.Title, row.Content)
		spVec := llm.SparseNgramVector(featureText)
		fp := llm.ComputeSimHash64(featureText)
		eventAt := row.PubAt
		if eventAt.IsZero() {
			eventAt = time.Now().UTC()
		}

		anchors := llm.ExtractEntityAnchorsWithDir(combinedText, dir)
		topics := llm.ExtractEventTopicTags(combinedText)
		matched, simScore := matchBestClusterWithAnchors(activeClusters, dVec, spVec, fp, anchors, topics, eventAt)
		if matched != nil {
			matched.EntityAnchors = mergeStrings(matched.EntityAnchors, anchors)
			matched.TopicTags = mergeStrings(matched.TopicTags, topics)
			if err := sentP4UpdateClusterAtomic(ctx, s.db, matched, row, simScore); err != nil {
				return stats, err
			}
			verification, stage, burst := sentP4States(matched, row)
			sentP4PersistStates(ctx, s.db, matched.ClusterID, verification, stage, burst)
			if err := s.maybeReanalyze(ctx, matched, row); err != nil {
				return stats, err
			}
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
		inputHash := sha256.Sum256([]byte(strings.TrimSpace(row.Title) + "\n" + strings.TrimSpace(row.Content)))
		hashHex := hex.EncodeToString(inputHash[:])
		res, ierr := s.db.ExecContext(ctx, `
INSERT INTO sentiment_event_cluster (
  fingerprint, rep_news_id, rep_source, rep_title, rep_url, embedding_json,
  first_seen_at, last_seen_at, news_count, source_count, sources_json, cascade_velocity, absa_status, absa_input_hash
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, 1.0, 'pending', ?)`,
			fpHex, row.NewsID, strings.TrimSpace(row.Source), llm.TruncateRunes(row.Title, 512), urlVal, embStr,
			eventAt, eventAt, max(1, len(sources)), string(srcJSON), hashHex,
		)
		if isMissingColumnErr(ierr) {
			res, ierr = s.db.ExecContext(ctx, `
INSERT INTO sentiment_event_cluster (fingerprint, rep_news_id, rep_source, rep_title, rep_url, embedding_json,
 first_seen_at, last_seen_at, news_count, source_count, sources_json, cascade_velocity, absa_status)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, 1.0, 'pending')`,
				fpHex, row.NewsID, strings.TrimSpace(row.Source), llm.TruncateRunes(row.Title, 512), urlVal, embStr,
				eventAt, eventAt, max(1, len(sources)), string(srcJSON))
		}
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
		stateCluster := &activeEventCluster{NewsCount: 1, SourceCount: max(1, len(sources)), LastSeen: eventAt}
		verification, stage, burst := sentP4States(stateCluster, row)
		sentP4PersistStates(ctx, s.db, cid, verification, stage, burst)
		initialSummary := mergeMultiSourceSummary("", row)
		anchorsJSON, _ := json.Marshal(anchors)
		_, optionalErr := s.db.ExecContext(ctx, "UPDATE sentiment_event_cluster SET entity_anchors_json=?, multi_source_summary=? WHERE cluster_id=?", string(anchorsJSON), initialSummary, cid)
		if optionalErr != nil && !schemaMissing(optionalErr) {
			slog.Warn("write optional event cluster summary failed", "cluster_id", cid, "err", optionalErr)
		}
		_, _ = s.db.ExecContext(ctx, `INSERT IGNORE INTO sentiment_cluster_news (news_id, cluster_id, similarity) VALUES (?, ?, 1.0)`, row.NewsID, cid)
		nc := &activeEventCluster{
			ClusterID:          cid,
			Fingerprint:        fpHex,
			RepNewsID:          row.NewsID,
			RepSource:          row.Source,
			RepTitle:           row.Title,
			RepContent:         row.Content,
			RepURL:             row.URL,
			FirstSeen:          eventAt,
			LastSeen:           eventAt,
			NewsCount:          1,
			SourceCount:        max(1, len(sources)),
			Sources:            sources,
			DenseVec:           dVec,
			SparseVec:          spVec,
			SimHash:            fp,
			EntityAnchors:      anchors,
			TopicTags:          topics,
			MultiSourceSummary: initialSummary,
		}
		activeClusters = append(activeClusters, nc)

		stats.NewClusters++
	}

	queued, queueLen, oldest, err := s.loadABSAQueue(ctx)
	if schemaMissing(err) {
		return stats, nil
	}
	if err != nil {
		return stats, err
	}
	stats.QueueLength = queueLen
	if !oldest.IsZero() {
		stats.OldestPendingAge = time.Since(oldest)
		if stats.OldestPendingAge > 24*time.Hour {
			slog.Warn("ABSA pending queue older than 24 hours", "oldest_age", stats.OldestPendingAge, "queue_length", queueLen)
		}
	}
	catalog, err := s.loadEntityCatalog(ctx)
	if err != nil {
		return stats, err
	}
	for _, q := range queued {
		if err = ctx.Err(); err != nil {
			return stats, err
		}
		claimed, claimErr := s.claimABSA(ctx, &q)
		if claimErr != nil {
			return stats, claimErr
		}
		if !claimed {
			continue
		}
		var sources []string
		_ = json.Unmarshal([]byte(q.Sources), &sources)
		repContent := q.Content
		in := llm.ABSAClusterInput{ClusterID: q.ID, SourceCount: q.SourceCount, NewsCount: q.NewsCount, Sources: sources, CascadePerHour: cascadePerHour(q.FirstSeen, q.LastSeen, q.NewsCount), RepSource: q.Source, RepTitle: q.Title, RepContent: repContent, MultiSourceSummary: q.MultiSourceSummary, PubTime: formatBeijing(q.LastSeen)}
		var parsed *llm.ABSAResult
		var failure llm.ABSAResponse
		model, status := "rule-fallback", "fallback"
		started := time.Now()
		for _, m := range candidates {
			resp := llmCli.AnalyzeEventClusterABSA(ctx, m.BaseURL, m.APIKey, m.ModelCode, in, m.Temperature)
			if resp.OK && resp.Result != nil {
				parsed = resp.Result
				model = m.ModelCode
				status = "done"
				break
			}
			failure = resp
			if resp.Code == 429 || !llm.ShouldFailover(resp.Code) {
				break
			}
		}
		stats.LLMDuration += time.Since(started)
		if ctx.Err() != nil {
			_, _ = s.db.ExecContext(context.Background(), "UPDATE sentiment_event_cluster SET absa_status='pending',absa_claimed_by=NULL,absa_claimed_at=NULL WHERE cluster_id=? AND absa_status='processing' AND absa_claimed_by=?", q.ID, q.Claim)
			return stats, ctx.Err()
		}
		if parsed == nil && transientABSA(failure) && q.Attempts < 3 && !q.Legacy {
			_, err = s.db.ExecContext(ctx, "UPDATE sentiment_event_cluster SET absa_status='retry', absa_attempts=absa_attempts+1, absa_next_retry_at=?, absa_last_error=?, absa_claimed_by=NULL, absa_claimed_at=NULL WHERE cluster_id=? AND absa_status='processing' AND absa_claimed_by=?", time.Now().UTC().Add(retryDelay(q.Attempts+1)), llm.TruncateRunes(fmt.Sprintf("HTTP %d: %s", failure.Code, failure.Error), 480), q.ID, q.Claim)
			if !schemaMissing(err) {
				if err != nil {
					return stats, err
				}
				stats.RetryCount++
				continue
			}
		}
		if parsed == nil {
			parsed = llm.FallbackEventABSA(q.Source, q.Title, q.Content)
			stats.FallbackCount++
		}
		written, high, rejected, saveErr := s.saveABSA(ctx, q, parsed, catalog, model, status, failure)
		if saveErr != nil {
			return stats, saveErr
		}
		stats.ImpactsWritten += written
		stats.HighRiskCount += high
		stats.RejectedEntities += rejected
	}
	slog.Info("ABSA queue round complete", "queue_length", stats.QueueLength, "oldest_pending_age", stats.OldestPendingAge, "retry_count", stats.RetryCount, "fallback_count", stats.FallbackCount, "rejected_entities", stats.RejectedEntities, "llm_duration", stats.LLMDuration)
	return stats, nil
}

func boolToTinyInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
