package handlers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/timeutil"
)

func algoMissingTable(err error) bool {
	if err == nil {
		return false
	}
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1146
}
func algoBadRequest(w http.ResponseWriter, msg string) {
	writeEnvelope(w, http.StatusBadRequest, envelope{Code: 400, Msg: msg, Success: false, Time: timeutil.NowBeijingRFC()})
}
func algoNotFound(w http.ResponseWriter, msg string) {
	writeEnvelope(w, http.StatusNotFound, envelope{Code: 404, Msg: msg, Success: false, Time: timeutil.NowBeijingRFC()})
}
func algoMethodNotAllowed(w http.ResponseWriter) {
	w.Header().Set("Allow", http.MethodPost)
	writeEnvelope(w, http.StatusMethodNotAllowed, envelope{Code: 405, Msg: "仅支持 POST", Success: false, Time: timeutil.NowBeijingRFC()})
}
func (s *Server) algoDBReady(w http.ResponseWriter) bool {
	if s != nil && s.DB != nil && s.DB.SQL() != nil {
		return true
	}
	Success(w, []map[string]interface{}{})
	return false
}

func (s *Server) AlgoDebateAB(w http.ResponseWriter, r *http.Request) {
	if !s.algoDBReady(w) {
		return
	}
	q := r.URL.Query()
	m := algoMarket(q.Get("market"))
	h := algoHorizonParam(q.Get("horizon"), 0)
	query := `SELECT a.market,a.horizon,a.as_of AS asOf,a.window_days AS windowDays,a.sample_picks AS samplePicks,a.downgrade_count AS downgradeCount,a.pre_debate_avg_excess AS preDebateAvgExcess,a.post_debate_avg_excess AS postDebateAvgExcess,a.delta_alpha AS deltaAlpha,a.t_stat AS tStat,a.p_value AS pValue,a.debate_degraded AS debateDegraded,IFNULL(a.degrade_reason,'') AS degradeReason,IFNULL(a.detail_json,'{}') AS detailJson,DATE_FORMAT(DATE_ADD(a.update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_debate_ab_attribution a JOIN (SELECT market,horizon,MAX(as_of) AS max_as_of FROM algo_debate_ab_attribution WHERE (?='' OR market=?) AND (?=0 OR horizon=?) GROUP BY market,horizon) l ON l.market=a.market AND l.horizon=a.horizon AND l.max_as_of=a.as_of WHERE (?='' OR a.market=?) AND (?=0 OR a.horizon=?) ORDER BY a.market,a.horizon`
	rows, err := algoRows(r, s.DB.SQL(), query, m, m, h, h, m, m, h, h)
	degraded := false
	if algoMissingTable(err) {
		SuccessDegraded(w, []map[string]interface{}{})
		return
	}
	if algoUnknownColumn(err) {
		degraded = true
		legacy := strings.Replace(query, ",a.debate_degraded AS debateDegraded,IFNULL(a.degrade_reason,'') AS degradeReason,IFNULL(a.detail_json,'{}') AS detailJson,DATE_FORMAT(DATE_ADD(a.update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime", "", 1)
		rows, err = algoRows(r, s.DB.SQL(), legacy, m, m, h, h, m, m, h, h)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo debate-ab query failed", "err", err)
		algoInternalError(w, "辩论 A/B 归因查询失败")
		return
	}
	for _, row := range rows {
		row["debateDegraded"] = asBool(row["debateDegraded"])
		row["detail"] = decodeJSONMap(row["detailJson"])
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func (s *Server) AlgoEventCalibration(w http.ResponseWriter, r *http.Request) {
	if !s.algoDBReady(w) {
		return
	}
	q := r.URL.Query()
	m := algoMarket(q.Get("market"))
	cal := 0
	if parseBoolQuery(q.Get("calibratedOnly")) {
		cal = 1
	}
	query := `SELECT c.market,c.event_type AS eventType,c.as_of AS asOf,c.sample_count AS sampleCount,c.avg_excess_1d AS avgExcess1d,c.avg_excess_5d AS avgExcess5d,c.avg_excess_10d AS avgExcess10d,c.t_stat_5d AS tStat5d,c.recommended_weight AS recommendedWeight,c.recommended_half_life_hours AS recommendedHalfLifeHours,c.calibrated,IFNULL(c.detail_json,'{}') AS detailJson,c.update_time AS updateTime FROM sentiment_event_calibration c JOIN (SELECT market,event_type,MAX(as_of) AS max_as_of FROM sentiment_event_calibration WHERE (?='' OR market=?) GROUP BY market,event_type) l ON l.market=c.market AND l.event_type=c.event_type AND l.max_as_of=c.as_of WHERE (?='' OR c.market=?) AND (?=0 OR c.calibrated=1) ORDER BY c.market,c.event_type`
	rows, err := algoRows(r, s.DB.SQL(), query, m, m, m, m, cal)
	if algoMissingTable(err) || algoUnknownColumn(err) {
		SuccessDegraded(w, []map[string]interface{}{})
		return
	}
	if err != nil {
		slog.Error("algo event-calibration query failed", "err", err)
		algoInternalError(w, "事件校准查询失败")
		return
	}
	for _, row := range rows {
		row["calibrated"] = asBool(row["calibrated"])
		row["detail"] = decodeJSONMap(row["detailJson"])
	}
	Success(w, rows)
}

func (s *Server) AlgoEntityGraph(w http.ResponseWriter, r *http.Request) {
	if !s.algoDBReady(w) {
		return
	}
	q := r.URL.Query()
	m := algoMarket(q.Get("market"))
	sym := strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	enabled := 0
	if parseBoolQuery(q.Get("enabledOnly")) {
		enabled = 1
	}
	const cols = `id,src_symbol AS srcSymbol,src_market AS srcMarket,dst_symbol AS dstSymbol,dst_market AS dstMarket,relation_type AS relationType,weight,IFNULL(note,'') AS note,enabled`
	query := `SELECT ` + cols + `,IFNULL(source,'manual') AS source FROM symbol_entity_graph WHERE (?='' OR src_market=? OR dst_market=?) AND (?='' OR src_symbol=? OR dst_symbol=?) AND (?=0 OR enabled='1') ORDER BY src_market,src_symbol,relation_type,dst_market,dst_symbol LIMIT ?`
	args := []interface{}{m, m, m, sym, sym, sym, enabled, clampInt(intQuery(q.Get("limit"), 100), 1, 500)}
	rows, err := algoRows(r, s.DB.SQL(), query, args...)
	degraded := false
	if algoMissingTable(err) {
		SuccessDegraded(w, []map[string]interface{}{})
		return
	}
	if algoUnknownColumn(err) {
		degraded = true
		rows, err = algoRows(r, s.DB.SQL(), `SELECT `+cols+` FROM symbol_entity_graph WHERE (?='' OR src_market=? OR dst_market=?) AND (?='' OR src_symbol=? OR dst_symbol=?) AND (?=0 OR enabled='1') ORDER BY src_market,src_symbol,relation_type,dst_market,dst_symbol LIMIT ?`, args...)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo entity-graph query failed", "err", err)
		algoInternalError(w, "实体图谱查询失败")
		return
	}
	for _, row := range rows {
		if row["source"] == nil {
			row["source"] = "manual"
		}
		row["enabled"] = asBool(row["enabled"])
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func (s *Server) AlgoEntityGraphCandidates(w http.ResponseWriter, r *http.Request) {
	if !s.algoDBReady(w) {
		return
	}
	q := r.URL.Query()
	status := strings.TrimSpace(q.Get("status"))
	m := algoMarket(q.Get("market"))
	limit := clampInt(intQuery(q.Get("limit"), 50), 1, 200)
	query := `SELECT id,src_symbol AS srcSymbol,src_market AS srcMarket,dst_symbol AS dstSymbol,dst_market AS dstMarket,relation_type AS relationType,suggested_weight AS suggestedWeight,cooccurrence_count AS cooccurrenceCount,return_corr AS returnCorr,IFNULL(evidence_json,'{}') AS evidenceJson,IFNULL(status,'pending') AS status,update_time AS updateTime FROM symbol_entity_graph_candidate WHERE (?='' OR status=?) AND (?='' OR src_market=? OR dst_market=?) ORDER BY cooccurrence_count DESC,id DESC LIMIT ?`
	rows, err := algoRows(r, s.DB.SQL(), query, status, status, m, m, m, limit)
	if algoMissingTable(err) || algoUnknownColumn(err) {
		SuccessDegraded(w, []map[string]interface{}{})
		return
	}
	if err != nil {
		slog.Error("algo entity-graph candidates query failed", "err", err)
		algoInternalError(w, "实体图谱候选查询失败")
		return
	}
	for _, row := range rows {
		row["evidence"] = decodeJSONMap(row["evidenceJson"])
	}
	Success(w, rows)
}

type algoReviewRequest struct {
	ID     int64    `json:"id"`
	Action string   `json:"action"`
	Weight *float64 `json:"weight"`
	Note   string   `json:"note"`
}

func (s *Server) AlgoReviewEntityGraphCandidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		algoMethodNotAllowed(w)
		return
	}
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		algoBadRequest(w, "数据库不可用")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	var req algoReviewRequest
	if err := dec.Decode(&req); err != nil {
		algoBadRequest(w, "请求体无效")
		return
	}
	var extra interface{}
	if err := dec.Decode(&extra); err != io.EOF {
		algoBadRequest(w, "请求体无效")
		return
	}
	if req.ID <= 0 || (req.Action != "approve" && req.Action != "reject") {
		algoBadRequest(w, "id 或 action 无效")
		return
	}
	if req.Weight != nil && (math.IsNaN(*req.Weight) || math.IsInf(*req.Weight, 0) || *req.Weight < -1 || *req.Weight > 1 || *req.Weight == 0) {
		algoBadRequest(w, "weight 无效")
		return
	}
	tx, err := s.DB.SQL().BeginTx(r.Context(), nil)
	if err != nil {
		algoBadRequest(w, "审批暂不可用")
		return
	}
	defer tx.Rollback()
	var src, dst, srcMkt, dstMkt, relation, status string
	var weight float64
	err = tx.QueryRowContext(r.Context(), `SELECT src_symbol,src_market,dst_symbol,dst_market,relation_type,suggested_weight,IFNULL(status,'pending') FROM symbol_entity_graph_candidate WHERE id = ? FOR UPDATE`, req.ID).Scan(&src, &srcMkt, &dst, &dstMkt, &relation, &weight, &status)
	if errors.Is(err, sql.ErrNoRows) {
		algoNotFound(w, "候选不存在")
		return
	}
	if err != nil {
		slog.Error("entity graph candidate lock failed", "err", err)
		algoBadRequest(w, "审批暂不可用")
		return
	}
	if req.Weight != nil {
		weight = *req.Weight
		if _, err = tx.ExecContext(r.Context(), `UPDATE symbol_entity_graph_candidate SET suggested_weight=? WHERE id=?`, weight, req.ID); err != nil {
			algoBadRequest(w, "更新候选失败")
			return
		}
	}
	newStatus := "rejected"
	if req.Action == "approve" {
		newStatus = "approved"
	}
	if _, err = tx.ExecContext(r.Context(), `UPDATE symbol_entity_graph_candidate SET status=? WHERE id=?`, newStatus, req.ID); err != nil {
		algoBadRequest(w, "更新候选状态失败")
		return
	}
	if req.Action == "approve" {
		_, err = tx.ExecContext(r.Context(), `INSERT INTO symbol_entity_graph (src_symbol,src_market,dst_symbol,dst_market,relation_type,weight,source,note,enabled) VALUES (?,?,?,?,?,?,'mined_approved',?,'1') ON DUPLICATE KEY UPDATE weight=IF(source='mined_approved',VALUES(weight),weight),enabled=IF(source='mined_approved','1',enabled),note=IF(source='mined_approved',VALUES(note),note)`, src, srcMkt, dst, dstMkt, relation, weight, req.Note)
		if algoUnknownColumn(err) {
			_, err = tx.ExecContext(r.Context(), `INSERT INTO symbol_entity_graph (src_symbol,src_market,dst_symbol,dst_market,relation_type,weight,note,enabled) VALUES (?,?,?,?,?,?,?,'1') ON DUPLICATE KEY UPDATE id=id`, src, srcMkt, dst, dstMkt, relation, weight, req.Note)
		}
		if err != nil {
			algoBadRequest(w, "写入实体关系失败")
			return
		}
	} else {
		_, err = tx.ExecContext(r.Context(), `UPDATE symbol_entity_graph SET enabled='0' WHERE src_market=? AND src_symbol=? AND dst_market=? AND dst_symbol=? AND relation_type=? AND source='mined_approved'`, srcMkt, src, dstMkt, dst, relation)
		if algoUnknownColumn(err) {
			err = nil
		}
		if err != nil {
			algoBadRequest(w, "禁用实体关系失败")
			return
		}
	}
	if err = tx.Commit(); err != nil {
		algoBadRequest(w, "提交审批失败")
		return
	}
	Success(w, map[string]interface{}{"id": req.ID, "action": req.Action, "status": newStatus, "weight": weight})
}
