package handlers

// 2026-11-01 算法结果只读接口：全部读 sfp-algo 预计算的 algo_* 表，不做实时计算。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

func algoUnknownColumn(err error) bool {
	if err == nil {
		return false
	}
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1054
}

const algoSymbolSentimentCols = `symbol, market, name, score, news_count AS newsCount, last_title AS lastTitle, DATE_FORMAT(as_of,'%Y-%m-%d') AS asOf,
ts_zscore AS tsZscore, cs_rank AS csRank, divergence, absa_score AS absaScore, event_count AS eventCount, dominant_event AS dominantEvent, propagated_score AS propagatedScore`

func algoRows(r *http.Request, db *sql.DB, query string, args ...interface{}) ([]map[string]interface{}, error) {
	rs, err := db.QueryContext(r.Context(), query, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	cols, _ := rs.Columns()
	out := []map[string]interface{}{}
	for rs.Next() {
		vals := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]interface{}, len(cols))
		for i, c := range cols {
			switch v := vals[i].(type) {
			case []byte:
				m[c] = string(v)
			default:
				m[c] = v
			}
		}
		out = append(out, m)
	}
	return out, rs.Err()
}

func algoMarket(v string) string {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "US", "HK", "CN":
		return strings.ToUpper(strings.TrimSpace(v))
	}
	return ""
}

func (s *Server) algoReply(w http.ResponseWriter, r *http.Request, query string, args ...interface{}) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	rows, err := algoRows(r, s.DB.SQL(), query, args...)
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "算法数据查询失败")
		return
	}
	Success(w, rows)
}

// GET /market/algo/backtest[?market=US]
func (s *Server) AlgoBacktest(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	s.algoReply(w, r, `SELECT market, recommendation, horizon, version, n, hit_rate AS hitRate, avg_ret AS avgRet, avg_excess AS avgExcess,
median_ret AS medianRet, profit_loss_ratio AS profitLossRatio, ret_std AS retStd, excess_ir AS excessIr,
DATE_FORMAT(DATE_ADD(update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_pick_backtest_summary WHERE (?='' OR market=?) ORDER BY version DESC, market, horizon, n DESC`, m, m)
}

// GET /market/algo/sentiment-corr[?market=US]
func (s *Server) AlgoSentimentCorr(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	m := algoMarket(r.URL.Query().Get("market"))
	extQuery := `SELECT market, window_days AS windowDays, n, corr_same AS corrSame, corr_next AS corrNext,
hit_next AS hitNext, spearman_same AS spearmanSame, spearman_next AS spearmanNext,
t_stat_same AS tStatSame, t_stat_next AS tStatNext,
DATE_FORMAT(DATE_ADD(update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_sentiment_price_corr WHERE (?='' OR market=?) ORDER BY market, window_days`
	baseQuery := `SELECT market, window_days AS windowDays, n, corr_same AS corrSame, corr_next AS corrNext,
hit_next AS hitNext,
DATE_FORMAT(DATE_ADD(update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_sentiment_price_corr WHERE (?='' OR market=?) ORDER BY market, window_days`
	rows, err := algoRows(r, s.DB.SQL(), extQuery, m, m)
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		rows, err = algoRows(r, s.DB.SQL(), baseQuery, m, m)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo sentiment-corr query failed", "err", err)
		algoInternalError(w, "舆情相关性查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

// GET /market/algo/symbol-sentiment?symbol=AAPL  或  ?market=US&limit=20（按热度取前 N）
func (s *Server) AlgoSymbolSentiment(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	q := r.URL.Query()
	m := algoMarket(q.Get("market"))
	cols := algoSymbolSentimentCols
	tail := ""
	args := []interface{}{}
	prefix := ""
	if sym := strings.TrimSpace(q.Get("symbol")); sym != "" {
		filter, values := algoAliasFilter("symbol", sym, m)
		tail = ` FROM algo_symbol_sentiment WHERE ` + filter
		args = append(args, values...)
		if m != "" {
			tail += ` AND market=?`
			args = append(args, m)
		}
		tail += ` ORDER BY as_of DESC LIMIT 1`
	} else {
		cols = `a.symbol, a.market, a.name, a.score, a.news_count AS newsCount, a.last_title AS lastTitle, DATE_FORMAT(a.as_of,'%Y-%m-%d') AS asOf,
 a.ts_zscore AS tsZscore, a.cs_rank AS csRank, a.divergence, a.absa_score AS absaScore, a.event_count AS eventCount, a.dominant_event AS dominantEvent, a.propagated_score AS propagatedScore`
		prefix = "a."
		tail = ` FROM algo_symbol_sentiment a JOIN (SELECT market, MAX(as_of) AS max_as_of FROM algo_symbol_sentiment GROUP BY market) l ON l.market=a.market AND l.max_as_of=a.as_of WHERE (?='' OR a.market=?) ORDER BY a.news_count DESC LIMIT ?`
		args = append(args, m, m, clampInt(intQuery(q.Get("limit"), 30), 1, 100))
	}
	extended := cols + `, ` + prefix + `absa_surprise AS absaSurprise, ` + prefix + `absa_novelty AS absaNovelty, ` + prefix + `absa_done_count AS absaDoneCount, ` + prefix + `high_risk_count AS highRiskCount`
	rows, err := algoRows(r, s.DB.SQL(), "SELECT "+extended+tail, args...)
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		rows, err = algoRows(r, s.DB.SQL(), "SELECT "+cols+tail, args...)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo symbol-sentiment query failed", "err", err)
		algoInternalError(w, "个股舆情查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

// GET /market/algo/event-clusters[?eventType=earnings&highRiskOnly=1&limit=20&hours=48]
func (s *Server) AlgoEventClusters(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	q := r.URL.Query()
	eventType := strings.TrimSpace(q.Get("eventType"))
	highRiskOnly := 0
	if parseBoolQuery(q.Get("highRiskOnly")) {
		highRiskOnly = 1
	}
	limit := clampInt(intQuery(q.Get("limit"), 20), 1, 100)
	hours := clampInt(intQuery(q.Get("hours"), 48), 1, 168)

	clusterQuery := `SELECT c.cluster_id AS clusterId, c.fingerprint, c.rep_news_id AS repNewsId,
IFNULL(c.rep_source,'') AS repSource, c.rep_title AS repTitle, IFNULL(c.rep_url,'') AS repUrl,
c.event_type AS eventType, c.novelty, c.surprise, c.sentiment, c.horizon_hours AS horizonHours,
IFNULL(c.verification_state,'') AS verificationState, IFNULL(c.lifecycle_stage,'') AS lifecycleStage, c.burst_zscore AS burstZscore,
DATE_FORMAT(DATE_ADD(c.first_seen_at, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS firstSeenAt,
DATE_FORMAT(DATE_ADD(c.last_seen_at, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS lastSeenAt,
c.news_count AS newsCount, c.source_count AS sourceCount, IFNULL(c.sources_json,'[]') AS sourcesJson,
c.cascade_velocity AS cascadeVelocity, c.absa_status AS absaStatus, IFNULL(c.absa_model,'') AS absaModel,
c.absa_attempts AS absaAttempts, c.absa_version AS absaVersion, IFNULL(c.absa_prompt_version,'') AS absaPromptVersion, c.absa_next_retry_at AS absaNextRetryAt,
IFNULL(c.entity_anchors_json,'[]') AS entityAnchorsJson, IFNULL(c.multi_source_summary,'') AS multiSourceSummary
FROM sentiment_event_cluster c
WHERE c.last_seen_at >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL ? HOUR)
  AND (? = '' OR c.event_type = ?)
  AND (? = 0 OR EXISTS (
    SELECT 1 FROM sentiment_entity_impact ei2
    WHERE ei2.cluster_id = c.cluster_id AND ei2.high_risk = 1 AND COALESCE(ei2.revoked, 0) = 0
  ))
ORDER BY c.last_seen_at DESC, ABS(c.surprise) DESC, c.news_count DESC
LIMIT ?`

	args := []interface{}{hours, eventType, eventType, highRiskOnly}
	mkt := algoMarket(q.Get("market"))
	sym := strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	if mkt != "" || sym != "" {
		filter := ""
		if mkt != "" {
			filter += ` AND ei3.market=?`
			args = append(args, mkt)
		}
		if sym != "" {
			f, a := algoAliasFilter("ei3.symbol", sym, mkt)
			filter += " AND " + f
			args = append(args, a...)
		}
		clusterQuery = strings.Replace(clusterQuery, "ORDER BY c.last_seen_at", `AND EXISTS (SELECT 1 FROM sentiment_entity_impact ei3 WHERE ei3.cluster_id=c.cluster_id AND COALESCE(ei3.revoked,0)=0`+filter+`)
ORDER BY c.last_seen_at`, 1)
	}

	args = append(args, limit)
	clusters, err := algoRows(r, s.DB.SQL(), clusterQuery, args...)
	legacyCluster := false
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		phase2Query := strings.Replace(clusterQuery, ",\nIFNULL(c.entity_anchors_json,'[]') AS entityAnchorsJson, IFNULL(c.multi_source_summary,'') AS multiSourceSummary", "", 1)
		phase2Query = strings.Replace(phase2Query, "IFNULL(c.verification_state,'') AS verificationState, IFNULL(c.lifecycle_stage,'') AS lifecycleStage, c.burst_zscore AS burstZscore,\n", "", 1)
		clusters, err = algoRows(r, s.DB.SQL(), phase2Query, args...)
		if algoUnknownColumn(err) {
			legacyQuery := strings.Replace(phase2Query, ",\n"+"c.absa_attempts AS absaAttempts, c.absa_version AS absaVersion, IFNULL(c.absa_prompt_version,'') AS absaPromptVersion, c.absa_next_retry_at AS absaNextRetryAt", "", 1)
			legacyQuery = strings.ReplaceAll(legacyQuery, " AND COALESCE(ei2.revoked, 0) = 0", "")
			legacyQuery = strings.ReplaceAll(legacyQuery, " AND COALESCE(ei3.revoked,0)=0", "")
			clusters, err = algoRows(r, s.DB.SQL(), legacyQuery, args...)
			legacyCluster = err == nil
		}
	}

	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo event-clusters query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "舆情事件簇查询失败")
		return
	}
	if len(clusters) == 0 {
		if degraded {
			SuccessDegraded(w, clusters)
			return
		}
		Success(w, clusters)
		return
	}

	clusterIDs := make([]interface{}, 0, len(clusters))
	seenIDs := make(map[int64]bool, len(clusters))
	for _, c := range clusters {
		if cid, ok := asInt64(c["clusterId"]); ok && cid > 0 && !seenIDs[cid] {
			seenIDs[cid] = true
			clusterIDs = append(clusterIDs, cid)
		}
	}

	impactsByCluster := make(map[int64][]map[string]interface{}, len(clusterIDs))
	if len(clusterIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(clusterIDs)), ",")
		impactQuery := `SELECT cluster_id AS clusterId, symbol, market, role, event_type AS eventType,
sentiment, surprise, novelty, horizon_hours AS horizonHours, high_risk AS highRisk, analysis_version AS analysisVersion,
IFNULL(summary,'') AS summary, IFNULL(salience,'') AS salience, confidence, DATE_FORMAT(DATE_ADD(event_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS eventTime
FROM sentiment_entity_impact
WHERE cluster_id IN (` + placeholders + `) AND COALESCE(revoked, 0) = 0
ORDER BY high_risk DESC, ABS(surprise) DESC, ABS(sentiment) DESC, id ASC`
		var impRows []map[string]interface{}
		var ierr error
		if legacyCluster {
			impactQuery = strings.Replace(impactQuery, ", analysis_version AS analysisVersion", "", 1)
			impactQuery = strings.Replace(impactQuery, " AND COALESCE(revoked, 0) = 0", "", 1)
		}
		impRows, ierr = algoRows(r, s.DB.SQL(), impactQuery, clusterIDs...)
		if algoUnknownColumn(ierr) {
			degraded = true
			legacyQuery := strings.Replace(impactQuery, ", IFNULL(salience,'') AS salience, confidence", "", 1)
			impRows, ierr = algoRows(r, s.DB.SQL(), legacyQuery, clusterIDs...)
		}
		if algoUnknownColumn(ierr) {
			degraded = true
			legacyQuery := strings.Replace(impactQuery, ", analysis_version AS analysisVersion", "", 1)
			legacyQuery = strings.Replace(legacyQuery, ", IFNULL(salience,'') AS salience, confidence", "", 1)
			legacyQuery = strings.Replace(legacyQuery, " AND COALESCE(revoked, 0) = 0", "", 1)
			impRows, ierr = algoRows(r, s.DB.SQL(), legacyQuery, clusterIDs...)
		}
		if ierr != nil {
			if algoMissingTable(ierr) || algoUnknownColumn(ierr) {
				degraded = true
			} else {
				slog.Error("algo event-cluster impacts query failed", "path", r.URL.Path, "err", ierr)
				algoInternalError(w, "舆情实体影响查询失败")
				return
			}
		} else {
			for _, imp := range impRows {
				if cid, ok := asInt64(imp["clusterId"]); ok {
					imp["highRisk"] = asBool(imp["highRisk"])
					impactsByCluster[cid] = append(impactsByCluster[cid], imp)
				}
			}
		}
	}

	for _, c := range clusters {
		c["sources"] = decodeStringSlice(c["sourcesJson"])
		c["entityAnchors"] = decodeStringSlice(c["entityAnchorsJson"])
		cid, _ := asInt64(c["clusterId"])
		imps := impactsByCluster[cid]
		if imps == nil {
			imps = []map[string]interface{}{}
		}
		hasHighRisk := false
		for _, imp := range imps {
			if asBool(imp["highRisk"]) {
				hasHighRisk = true
				break
			}
		}
		c["entityImpacts"] = imps
		c["hasHighRisk"] = hasHighRisk
		if len(imps) > 0 {
			if _, ok := c["market"]; !ok || c["market"] == "" {
				c["market"] = imps[0]["market"]
			}
			if _, ok := c["primarySymbol"]; !ok || c["primarySymbol"] == "" {
				for _, imp := range imps {
					if salience, _ := imp["salience"].(string); strings.EqualFold(strings.TrimSpace(salience), "primary") {
						c["primarySymbol"] = imp["symbol"]
						break
					}
				}
				if c["primarySymbol"] == nil || c["primarySymbol"] == "" {
					c["primarySymbol"] = imps[0]["symbol"]
				}
			}
		}
	}
	if degraded {
		SuccessDegraded(w, clusters)
		return
	}
	Success(w, clusters)
}

func parseBoolQuery(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func decodeStringSlice(raw interface{}) []string {
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(s), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func asInt64(v interface{}) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case uint64:
		return int64(n), true
	case float64:
		return int64(n), true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func asBool(v interface{}) bool {
	switch b := v.(type) {
	case bool:
		return b
	default:
		n, ok := asInt64(v)
		return ok && n != 0
	}
}

// GET /market/algo/events
func (s *Server) AlgoEvents(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	filter, args := algoAliasFilter("symbol", r.URL.Query().Get("symbol"), m)
	args = append([]interface{}{m, m}, args...)
	s.algoReply(w, r, `SELECT symbol, market, name, DATE_FORMAT(day,'%Y-%m-%d') AS day, news_count AS newsCount, baseline, ratio, sample_title AS sampleTitle FROM algo_news_event WHERE day >= DATE_SUB(CURDATE(), INTERVAL 7 DAY) AND (?='' OR market=?) AND `+filter+` ORDER BY day DESC, ratio DESC LIMIT 50`, args...)
}

// GET /market/algo/heat-anomaly[?market=CN]
func (s *Server) AlgoHeatAnomaly(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	s.algoReply(w, r, `SELECT a.market, a.trade_date AS tradeDate, a.symbol, a.name, a.change_pct AS changePct, a.volume_ratio AS volumeRatio, a.turnover, a.turnover_z AS turnoverZ, a.score
FROM algo_heat_anomaly a JOIN (SELECT market, MAX(trade_date) d FROM algo_heat_anomaly GROUP BY market) t ON t.market=a.market AND t.d=a.trade_date
WHERE (?='' OR a.market=?) ORDER BY a.score DESC LIMIT 50`, m, m)
}

// GET /market/algo/rating-changes[?symbol=]
func (s *Server) AlgoRatingChanges(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	sym := strings.TrimSpace(r.URL.Query().Get("symbol"))
	m := algoMarket(r.URL.Query().Get("market"))
	filter, symArgs := algoAliasFilter("symbol", sym, m)
	const cols = `symbol, version_no AS versionNo, old_rating AS oldRating, new_rating AS newRating, old_score AS oldScore, new_score AS newScore, direction,
 DATE_FORMAT(DATE_ADD(change_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS changeTime`
	query := "SELECT market, " + cols + " FROM algo_rating_change WHERE " + filter + " ORDER BY change_time DESC LIMIT 50"
	args := symArgs
	if m != "" {
		query = "SELECT market, " + cols + " FROM algo_rating_change WHERE market=? AND " + filter + " ORDER BY change_time DESC LIMIT 50"
		args = append([]interface{}{m}, symArgs...)
	}
	rows, err := algoRows(r, s.DB.SQL(), query, args...)
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		legacy := "SELECT " + cols + " FROM algo_rating_change WHERE " + filter + " ORDER BY change_time DESC LIMIT 50"
		rows, err = algoRows(r, s.DB.SQL(), legacy, symArgs...)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo rating-changes query failed", "err", err)
		algoInternalError(w, "评级变动查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func algoAliasFilter(column, symbol, market string) (string, []interface{}) {
	aliases := store.SymbolAliases(symbol, market)
	if len(aliases) == 0 {
		return "1=1", nil
	}
	args := make([]interface{}, len(aliases))
	for i, a := range aliases {
		args[i] = a
	}
	if len(aliases) == 1 {
		return column + "=?", args
	}
	return column + " IN (" + strings.TrimSuffix(strings.Repeat("?,", len(aliases)), ",") + ")", args
}
