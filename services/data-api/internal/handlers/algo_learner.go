package handlers

import "net/http"

// GET /market/algo/learner/models?market=US  自学习模型版本（只读）
func (s *Server) AlgoLearnerModels(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	s.algoReply(w, r, `SELECT id, learner, market, version, CAST(params AS CHAR) AS params, active, prev_id AS prevId, reason,
CAST(bt_metrics AS CHAR) AS btMetrics,
DATE_FORMAT(DATE_ADD(created_at, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS createdAt,
DATE_FORMAT(DATE_ADD(activated_at, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS activatedAt,
DATE_FORMAT(DATE_ADD(demoted_at, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS demotedAt
FROM algo_model_versions WHERE (?='' OR market=?) ORDER BY market, version DESC LIMIT 60`, m, m)
}

// GET /market/algo/learner/runs?market=US&limit=20  自学习运行日志（只读）
func (s *Server) AlgoLearnerRuns(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	limit := intQuery(r.URL.Query().Get("limit"), 20)
	if limit < 1 || limit > 100 {
		limit = 20
	}
	s.algoReply(w, r, `SELECT id, learner, market, mode, dry_run AS dryRun, active_id AS activeId, decision, chosen_id AS chosenId, reason,
window_days AS windowDays, CAST(candidates AS CHAR) AS candidates,
DATE_FORMAT(DATE_ADD(run_at, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS runAt
FROM algo_learner_runs WHERE (?='' OR market=?) ORDER BY id DESC LIMIT ?`, m, m, limit)
}
