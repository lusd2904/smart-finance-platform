package handlers

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
)

func algoHorizonParam(raw string, defaultVal int) int {
	h := intQuery(raw, defaultVal)
	if h == 5 || h == 10 {
		return h
	}
	return defaultVal
}

func decodeJSONMap(raw interface{}) map[string]interface{} {
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return map[string]interface{}{}
	}
	var out map[string]interface{}
	if json.Unmarshal([]byte(s), &out) != nil || out == nil {
		return map[string]interface{}{}
	}
	return out
}

func decodeJSONSliceAny(raw interface{}) []interface{} {
	s, ok := raw.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return []interface{}{}
	}
	var out []interface{}
	if json.Unmarshal([]byte(s), &out) != nil || out == nil {
		return []interface{}{}
	}
	return out
}

// GET /market/algo/ml-predictions[?market=US&symbol=AAPL&horizon=5&limit=50]
func (s *Server) AlgoMLPredictions(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	q := r.URL.Query()
	mkt := algoMarket(q.Get("market"))
	sym := strings.ToUpper(strings.TrimSpace(q.Get("symbol")))
	limit := clampInt(intQuery(q.Get("limit"), 50), 1, 100)

	const cols = `p.market, p.trade_date AS tradeDate, p.horizon, p.symbol, IFNULL(p.name,p.symbol) AS name,
IFNULL(p.industry,'') AS industry, p.model_version AS modelVersion,
p.ridge_score AS ridgeScore, p.lgbm_score AS lgbmScore, p.ensemble_score AS ensembleScore,
p.pred_excess_pct AS predExcessPct, p.raw_prob AS rawProb, p.calibrated_prob AS calibratedProb,
 p.pred_uncertainty AS predUncertainty, p.pred_ci_low AS predCiLow, p.pred_ci_high AS predCiHigh,
IFNULL(p.calibration_method,'') AS calibrationMethod, p.shap_base AS shapBase,
IFNULL(p.shap_json,'{}') AS shapJson, IFNULL(p.psi_status,'ok') AS psiStatus, IFNULL(p.universe_version,'') AS universeVersion, IFNULL(p.cost_model_version,'') AS costModelVersion, p.shadow_mode AS shadowMode,
DATE_FORMAT(DATE_ADD(p.update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime`

	var (
		rows     []map[string]interface{}
		err      error
		degraded bool
	)
	if sym != "" {
		rawH := strings.TrimSpace(q.Get("horizon"))
		hFilter := 0
		if rawH != "" {
			hFilter = algoHorizonParam(rawH, 5)
		}
		query := `SELECT ` + cols + `
FROM algo_ml_prediction p
JOIN (
  SELECT market, horizon, MAX(trade_date) AS max_td
  FROM algo_ml_prediction
  WHERE symbol=? AND (?='' OR market=?) AND (?=0 OR horizon=?)
  GROUP BY market, horizon
) l ON l.market=p.market AND l.horizon=p.horizon AND l.max_td=p.trade_date
WHERE p.symbol=? AND (?='' OR p.market=?) AND (?=0 OR p.horizon=?)
ORDER BY p.horizon ASC LIMIT 10`
		rows, err = algoRows(r, s.DB.SQL(), query, sym, mkt, mkt, hFilter, hFilter, sym, mkt, mkt, hFilter, hFilter)
		if algoUnknownColumn(err) {
			degraded = true
			legacyCols := strings.Replace(cols, " p.pred_uncertainty AS predUncertainty, p.pred_ci_low AS predCiLow, p.pred_ci_high AS predCiHigh,\n", "", 1)
			legacyCols = strings.Replace(legacyCols, ", IFNULL(p.universe_version,'') AS universeVersion, IFNULL(p.cost_model_version,'') AS costModelVersion, p.shadow_mode AS shadowMode", "", 1)
			legacyQuery := strings.Replace(query, cols, legacyCols, 1)
			rows, err = algoRows(r, s.DB.SQL(), legacyQuery, sym, mkt, mkt, hFilter, hFilter, sym, mkt, mkt, hFilter, hFilter)
		}
	} else {
		h := algoHorizonParam(q.Get("horizon"), 5)
		query := `SELECT ` + cols + `
FROM algo_ml_prediction p
JOIN (
  SELECT market, MAX(trade_date) AS max_td
  FROM algo_ml_prediction
  WHERE (?='' OR market=?) AND horizon=?
  GROUP BY market
) l ON l.market=p.market AND l.max_td=p.trade_date
WHERE (?='' OR p.market=?) AND p.horizon=?
ORDER BY p.ensemble_score DESC LIMIT ?`
		rows, err = algoRows(r, s.DB.SQL(), query, mkt, mkt, h, mkt, mkt, h, limit)
		if algoUnknownColumn(err) {
			degraded = true
			legacyCols := strings.Replace(cols, " p.pred_uncertainty AS predUncertainty, p.pred_ci_low AS predCiLow, p.pred_ci_high AS predCiHigh,\n", "", 1)
			legacyCols = strings.Replace(legacyCols, ", IFNULL(p.universe_version,'') AS universeVersion, IFNULL(p.cost_model_version,'') AS costModelVersion, p.shadow_mode AS shadowMode", "", 1)
			legacyQuery := strings.Replace(query, cols, legacyCols, 1)
			rows, err = algoRows(r, s.DB.SQL(), legacyQuery, mkt, mkt, h, mkt, mkt, h, limit)
		}
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo ml-predictions query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "ML 预测查询失败")
		return
	}
	for _, row := range rows {
		row["shap"] = decodeJSONMap(row["shapJson"])
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

// GET /market/algo/ml-eval[?market=US&horizon=5]
func (s *Server) AlgoMLEval(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	q := r.URL.Query()
	mkt := algoMarket(q.Get("market"))
	hFilter := 0
	if rawH := strings.TrimSpace(q.Get("horizon")); rawH != "" {
		hFilter = algoHorizonParam(rawH, 5)
	}
	query := `SELECT e.market, e.horizon, e.model_name AS modelName, e.as_of AS asOf,
e.sample_days AS sampleDays, e.sample_rows AS sampleRows, e.n_folds AS nFolds,
e.purge_days AS purgeDays, e.embargo_days AS embargoDays,
e.rank_ic_mean AS rankIcMean, e.rank_ic_ir AS rankIcIr, e.sharpe, e.dsr, e.bh_fdr_p AS bhFdrP,
e.raw_brier AS rawBrier, e.calibrated_brier AS calibratedBrier,
IFNULL(e.calibration_method,'') AS calibrationMethod,
e.psi_max AS psiMax, IFNULL(e.psi_status,'ok') AS psiStatus,
IFNULL(e.psi_json,'{}') AS psiJson, IFNULL(e.fold_metrics_json,'[]') AS foldMetricsJson,
IFNULL(e.model_version,'') AS modelVersion, IFNULL(e.universe_version,'') AS universeVersion, IFNULL(e.cost_model_version,'') AS costModelVersion,
e.coverage_ratio AS coverageRatio, e.pit_verified AS pitVerified, e.net_top5_excess AS netTop5Excess, e.net_top10_excess AS netTop10Excess,
e.win_rate AS winRate, e.max_drawdown AS maxDrawdown, e.turnover_rate AS turnoverRate, e.fill_rate AS fillRate, e.capacity_est AS capacityEst,
IFNULL(e.sensitivity_json,'{}') AS sensitivityJson, IFNULL(e.regime_metrics_json,'{}') AS regimeMetricsJson,
e.gate_passed AS gatePassed, IFNULL(e.gate_reason,'') AS gateReason,
e.mono_spearman AS monoSpearman, e.top_bottom_spread AS topBottomSpread, e.concept_drift AS conceptDrift, e.weighted_psi AS weightedPsi,
DATE_FORMAT(DATE_ADD(e.update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_ml_model_eval e
JOIN (
  SELECT market, horizon, model_name, MAX(as_of) AS max_as_of
  FROM algo_ml_model_eval
  WHERE (?='' OR market=?) AND (?=0 OR horizon=?)
  GROUP BY market, horizon, model_name
) l ON l.market=e.market AND l.horizon=e.horizon AND l.model_name=e.model_name AND l.max_as_of=e.as_of
WHERE (?='' OR e.market=?) AND (?=0 OR e.horizon=?)
ORDER BY e.market, e.horizon, FIELD(e.model_name,'ensemble','lgbm_regressor','lgbm_ranker','ridge')`
	rows, err := algoRows(r, s.DB.SQL(), query, mkt, mkt, hFilter, hFilter, mkt, mkt, hFilter, hFilter)
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		legacyQuery := strings.Replace(query, "e.mono_spearman AS monoSpearman, e.top_bottom_spread AS topBottomSpread, e.concept_drift AS conceptDrift, e.weighted_psi AS weightedPsi,\n", "", 1)
		legacyQuery = strings.Replace(legacyQuery, ",\nIFNULL(e.model_version,'') AS modelVersion, IFNULL(e.universe_version,'') AS universeVersion, IFNULL(e.cost_model_version,'') AS costModelVersion,\ne.coverage_ratio AS coverageRatio, e.pit_verified AS pitVerified, e.net_top5_excess AS netTop5Excess, e.net_top10_excess AS netTop10Excess,\ne.win_rate AS winRate, e.max_drawdown AS maxDrawdown, e.turnover_rate AS turnoverRate, e.fill_rate AS fillRate, e.capacity_est AS capacityEst,\nIFNULL(e.sensitivity_json,'{}') AS sensitivityJson, IFNULL(e.regime_metrics_json,'{}') AS regimeMetricsJson", "", 1)
		rows, err = algoRows(r, s.DB.SQL(), legacyQuery, mkt, mkt, hFilter, hFilter, mkt, mkt, hFilter, hFilter)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo ml-eval query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "ML 评估查询失败")
		return
	}
	for _, row := range rows {
		row["gatePassed"] = asBool(row["gatePassed"])
		if row["conceptDrift"] != nil {
			row["conceptDrift"] = asBool(row["conceptDrift"])
		}
		row["shadowMode"] = !asBool(row["gatePassed"])
		if row["pitVerified"] != nil {
			row["pitVerified"] = asBool(row["pitVerified"])
		}
		row["psiFeatures"] = decodeJSONMap(row["psiJson"])
		if raw, ok := row["sensitivityJson"]; ok {
			row["sensitivity"] = decodeJSONMap(raw)
		}
		if raw, ok := row["regimeMetricsJson"]; ok {
			row["regimeMetrics"] = decodeJSONMap(raw)
		}
		row["foldMetrics"] = decodeJSONSliceAny(row["foldMetricsJson"])
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

// GET /market/algo/ai-ab[?market=US&horizon=5]
func (s *Server) AlgoAIAB(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		Success(w, []map[string]interface{}{})
		return
	}
	q := r.URL.Query()
	mkt := algoMarket(q.Get("market"))
	hFilter := 0
	if rawH := strings.TrimSpace(q.Get("horizon")); rawH != "" {
		hFilter = algoHorizonParam(rawH, 5)
	}
	query := `SELECT a.market, a.horizon, a.as_of AS asOf, a.window_days AS windowDays,
a.sample_picks AS samplePicks, a.override_count AS overrideCount,
a.ai_avg_excess AS aiAvgExcess, a.rule_avg_excess AS ruleAvgExcess, a.delta_alpha AS deltaAlpha,
a.ai_hit_rate AS aiHitRate, a.rule_hit_rate AS ruleHitRate,
a.t_stat AS tStat, a.p_value AS pValue, a.ai_degraded AS aiDegraded,
IFNULL(a.degrade_reason,'') AS degradeReason, IFNULL(a.detail_json,'{}') AS detailJson,
DATE_FORMAT(DATE_ADD(a.update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime
FROM algo_ai_ab_attribution a
JOIN (
  SELECT market, horizon, MAX(as_of) AS max_as_of
  FROM algo_ai_ab_attribution
  WHERE (?='' OR market=?) AND (?=0 OR horizon=?)
  GROUP BY market, horizon
) l ON l.market=a.market AND l.horizon=a.horizon AND l.max_as_of=a.as_of
WHERE (?='' OR a.market=?) AND (?=0 OR a.horizon=?)
ORDER BY a.market, a.horizon`
	rows, err := algoRows(r, s.DB.SQL(), query, mkt, mkt, hFilter, hFilter, mkt, mkt, hFilter, hFilter)
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("algo ai-ab query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "AI A/B 归因查询失败")
		return
	}
	for _, row := range rows {
		row["aiDegraded"] = asBool(row["aiDegraded"])
		row["detail"] = decodeJSONMap(row["detailJson"])
	}
	Success(w, rows)
}
