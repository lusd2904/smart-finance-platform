package handlers

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
)

func insightRowsErr(r *http.Request, s *Server, query string, args ...interface{}) ([]map[string]interface{}, error) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		return []map[string]interface{}{}, nil
	}
	return algoRows(r, s.DB.SQL(), query, args...)
}

func insightQuerySchemaDegradable(r *http.Request, s *Server, query string, args ...interface{}) ([]map[string]interface{}, bool, error) {
	rows, err := insightRowsErr(r, s, query, args...)
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			return []map[string]interface{}{}, true, nil
		}
		return nil, false, err
	}
	return rows, false, nil
}

func parseInsightDate(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > 10 {
		s = s[:10]
	}
	if len(s) != 10 {
		return ""
	}
	if _, err := time.Parse("2006-01-02", s); err != nil {
		return ""
	}
	return s
}

func (s *Server) SectorRotation(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m := algoMarket(q.Get("market"))
	tradeDate := parseInsightDate(q.Get("tradeDate"))
	limit := clampInt(intQuery(q.Get("limit"), 100), 1, 500)

	var (
		primaryQuery string
		primaryArgs  []interface{}
	)
	const sectorDailyCols = `d.market,d.trade_date AS tradeDate,d.sector_type AS sectorType,d.sector_name AS sectorName,d.stock_count AS stockCount,d.up_count AS upCount,d.limit_up_count AS limitUpCount,d.cap_weighted_chg AS capWeightedChg,d.turn_weighted_chg AS turnWeightedChg,d.median_chg AS medianChg,d.turnover,d.turnover_share AS turnoverShare,d.main_net_inflow AS mainNetInflow,d.rps_5 AS rps5,d.rps_20 AS rps20,d.rps_60 AS rps60,d.mom_accel AS momAccel,d.breadth_diffusion AS breadthDiffusion,d.hhi_conc AS hhiConc,d.consec_inflow_days AS consecInflowDays,d.mainline_score AS mainlineScore`
	if tradeDate != "" {
		where := []string{"d.trade_date = ?"}
		primaryArgs = append(primaryArgs, tradeDate)
		if m != "" {
			where = append(where, "d.market = ?")
			primaryArgs = append(primaryArgs, m)
		}
		primaryArgs = append(primaryArgs, limit)
		primaryQuery = "SELECT " + sectorDailyCols + " FROM market_sector_daily d WHERE " + strings.Join(where, " AND ") + " ORDER BY d.mainline_score DESC LIMIT ?"
	} else {
		innerWhere := ""
		outerWhere := ""
		if m != "" {
			innerWhere = " WHERE market = ?"
			outerWhere = " WHERE d.market = ?"
			primaryArgs = append(primaryArgs, m, m)
		}
		primaryArgs = append(primaryArgs, limit)
		primaryQuery = "SELECT " + sectorDailyCols + " FROM market_sector_daily d JOIN (SELECT market, MAX(trade_date) AS max_td FROM market_sector_daily" + innerWhere + " GROUP BY market) latest ON latest.market = d.market AND latest.max_td = d.trade_date" + outerWhere + " ORDER BY d.mainline_score DESC LIMIT ?"
	}

	rows, degraded, err := insightQuerySchemaDegradable(r, s, primaryQuery, primaryArgs...)
	if err != nil {
		slog.Error("sector rotation query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "板块轮动查询失败")
		return
	}

	if len(rows) == 0 {
		var (
			fbQuery string
			fbArgs  []interface{}
		)
		const heatFallbackCols = `h.market,h.trade_date AS tradeDate,'industry' AS sectorType,h.industry AS sectorName,COUNT(*) AS stockCount,SUM(h.change_pct>0) AS upCount,SUM(h.limit_flag=1) AS limitUpCount,AVG(h.change_pct) AS capWeightedChg,AVG(h.change_pct) AS turnWeightedChg,AVG(h.change_pct) AS medianChg,SUM(h.turnover) AS turnover,AVG(h.heat_score) AS mainlineScore`
		if tradeDate != "" {
			where := []string{"h.trade_date = ?", "h.industry IS NOT NULL", "h.industry <> ''"}
			fbArgs = append(fbArgs, tradeDate)
			if m != "" {
				where = append(where, "h.market = ?")
				fbArgs = append(fbArgs, m)
			}
			fbArgs = append(fbArgs, limit)
			fbQuery = "SELECT " + heatFallbackCols + " FROM market_heat_snapshot h WHERE " + strings.Join(where, " AND ") + " GROUP BY h.market,h.trade_date,h.industry ORDER BY mainlineScore DESC LIMIT ?"
		} else {
			innerWhere := ""
			outerConds := []string{"h.industry IS NOT NULL", "h.industry <> ''"}
			if m != "" {
				innerWhere = " WHERE market = ?"
				outerConds = append(outerConds, "h.market = ?")
				fbArgs = append(fbArgs, m, m)
			}
			fbArgs = append(fbArgs, limit)
			fbQuery = "SELECT " + heatFallbackCols + " FROM market_heat_snapshot h JOIN (SELECT market, MAX(trade_date) AS max_td FROM market_heat_snapshot" + innerWhere + " GROUP BY market) latest ON latest.market = h.market AND latest.max_td = h.trade_date WHERE " + strings.Join(outerConds, " AND ") + " GROUP BY h.market,h.trade_date,h.industry ORDER BY mainlineScore DESC LIMIT ?"
		}
		fbRows, fbDeg, fbErr := insightQuerySchemaDegradable(r, s, fbQuery, fbArgs...)
		if fbErr != nil {
			slog.Error("sector rotation fallback query failed", "path", r.URL.Path, "err", fbErr)
			algoInternalError(w, "板块轮动查询失败")
			return
		}
		if fbDeg {
			degraded = true
		}
		rows = fbRows
	}

	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func (s *Server) PicksAttribution(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m := algoMarket(q.Get("market"))
	days := clampInt(intQuery(q.Get("days"), 180), 1, 730)
	sinceDate := time.Now().AddDate(0, 0, -days).Format("2006-01-02")

	where := []string{"b.trade_date >= ?"}
	args := []interface{}{sinceDate}
	if m != "" {
		where = append(where, "b.market = ?")
		args = append(args, m)
	}
	query := "SELECT b.market,COALESCE(JSON_UNQUOTE(JSON_EXTRACT(p.context_json,'$.run.regime')), JSON_UNQUOTE(JSON_EXTRACT(p.context_json,'$.regime')), 'unknown') AS regime,IFNULL(i.recommendation,b.recommendation) AS recommendation,IFNULL(i.pick_score,b.pick_score) AS pickScore,IFNULL(i.source,'rule') AS source,IFNULL(i.rule_recommendation,'') AS ruleRecommendation,IFNULL(i.ai_degraded,0) AS aiDegraded,IFNULL(i.debate_downgraded,0) AS debateDowngraded,b.ret_1d,b.ret_5d,b.ret_20d,b.bench_1d,b.bench_5d,b.bench_20d,b.ret_10d,b.bench_10d FROM algo_pick_backtest b LEFT JOIN market_stock_pick p ON p.pick_id=b.pick_id LEFT JOIN market_stock_pick_item i ON i.item_id=b.item_id WHERE " + strings.Join(where, " AND ")

	rows, err := insightRowsErr(r, s, query, args...)
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		query = strings.ReplaceAll(query, ",IFNULL(i.rule_recommendation,'') AS ruleRecommendation,IFNULL(i.ai_degraded,0) AS aiDegraded,IFNULL(i.debate_downgraded,0) AS debateDowngraded", ",'' AS ruleRecommendation,0 AS aiDegraded,0 AS debateDowngraded")
		query = strings.ReplaceAll(query, ",b.ret_10d,b.bench_10d", "")
		rows, err = insightRowsErr(r, s, query, args...)
	}
	if algoUnknownColumn(err) {
		degraded = true
		query = strings.ReplaceAll(query, ",'' AS ruleRecommendation,0 AS aiDegraded,0 AS debateDowngraded", "")
		rows, err = insightRowsErr(r, s, query, args...)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			degraded = true
			rows = []map[string]interface{}{}
		} else {
			slog.Error("pick attribution query failed", "err", err)
			algoInternalError(w, "选股归因查询失败")
			return
		}
	}
	horizons := []int{1, 5, 10, 20}
	quintiles := assignScoreQuintiles(rows)
	byMarketRegime := buildAttributionDimension(rows, "market_regime", func(idx int, row map[string]interface{}) string {
		mkt := strings.TrimSpace(fmt.Sprint(row["market"]))
		reg := strings.TrimSpace(fmt.Sprint(row["regime"]))
		if reg == "" || reg == "<nil>" {
			reg = "unknown"
		}
		return mkt + "/" + reg
	}, horizons)
	byRecommendation := buildAttributionDimension(rows, "recommendation", func(_ int, row map[string]interface{}) string {
		rec := strings.TrimSpace(fmt.Sprint(row["recommendation"]))
		if rec == "" || rec == "<nil>" {
			return "unknown"
		}
		return rec
	}, horizons)
	byScoreQuintile := buildAttributionDimension(rows, "score_quintile", func(idx int, _ map[string]interface{}) string {
		return quintiles[idx]
	}, horizons)
	byAiOverride := buildAttributionDimension(rows, "ai_override", func(_ int, row map[string]interface{}) string {
		if insightBool(row["aiDegraded"]) {
			return "ai_degraded"
		}
		rec := strings.TrimSpace(fmt.Sprint(row["recommendation"]))
		ruleRec := strings.TrimSpace(fmt.Sprint(row["ruleRecommendation"]))
		if ruleRec != "" && ruleRec != "<nil>" && rec != ruleRec {
			return "ai_override"
		}
		if strings.EqualFold(strings.TrimSpace(fmt.Sprint(row["source"])), "ai") {
			return "ai_aligned"
		}
		return "rule_only"
	}, horizons)
	byDebate := buildAttributionDimension(rows, "debate", func(_ int, row map[string]interface{}) string {
		if insightBool(row["debateDowngraded"]) {
			return "debate_downgraded"
		}
		return "debate_kept"
	}, horizons)
	items := make([]map[string]interface{}, 0)
	for _, grp := range [][]map[string]interface{}{byMarketRegime, byRecommendation, byScoreQuintile, byAiOverride, byDebate} {
		for _, item := range grp {
			if item["horizon"] == 5 {
				items = append(items, item)
			}
		}
	}
	if len(items) == 0 {
		for _, grp := range [][]map[string]interface{}{byMarketRegime, byRecommendation, byScoreQuintile, byAiOverride, byDebate} {
			items = append(items, grp...)
		}
	}
	payload := map[string]interface{}{
		"items":            items,
		"byMarketRegime":   byMarketRegime,
		"byRecommendation": byRecommendation,
		"byScoreQuintile":  byScoreQuintile,
		"byAiOverride":     byAiOverride,
		"byDebate":         byDebate,
		"sampleCount":      len(rows),
		"available":        len(rows) > 0,
		"horizons":         horizons,
		"days":             days,
		"degraded":         degraded,
	}
	if degraded {
		SuccessDegraded(w, payload)
		return
	}
	Success(w, payload)
}

func insightBool(v interface{}) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	default:
		s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
		return s == "1" || s == "true" || s == "yes"
	}
}

func assignScoreQuintiles(rows []map[string]interface{}) []string {
	out := make([]string, len(rows))
	type scoredIdx struct {
		idx   int
		score float64
	}
	valid := make([]scoredIdx, 0, len(rows))
	for i, row := range rows {
		if s, ok := numberValue(row["pickScore"]); ok && !math.IsNaN(s) && !math.IsInf(s, 0) {
			valid = append(valid, scoredIdx{idx: i, score: s})
		} else {
			out[i] = "unscored"
		}
	}
	sort.SliceStable(valid, func(i, j int) bool {
		if valid[i].score == valid[j].score {
			return valid[i].idx < valid[j].idx
		}
		return valid[i].score < valid[j].score
	})
	n := len(valid)
	for rank, item := range valid {
		q := 1 + (rank*5)/n
		if q > 5 {
			q = 5
		}
		out[item.idx] = fmt.Sprintf("Q%d", q)
	}
	return out
}

func buildAttributionDimension(rows []map[string]interface{}, dim string, keyFn func(int, map[string]interface{}) string, horizons []int) []map[string]interface{} {
	type bucket struct {
		excess []float64
	}
	grouped := map[string]*bucket{}
	keys := []string{}
	for _, h := range horizons {
		retCol := fmt.Sprintf("ret_%dd", h)
		benchCol := fmt.Sprintf("bench_%dd", h)
		for i, row := range rows {
			retVal, ok := numberValue(row[retCol])
			if !ok || math.IsNaN(retVal) || math.IsInf(retVal, 0) {
				continue
			}
			benchVal, bok := numberValue(row[benchCol])
			if !bok || math.IsNaN(benchVal) || math.IsInf(benchVal, 0) {
				benchVal = 0
			}
			g := keyFn(i, row)
			k := fmt.Sprintf("%s|%d", g, h)
			b, exists := grouped[k]
			if !exists {
				b = &bucket{}
				grouped[k] = b
				keys = append(keys, k)
			}
			b.excess = append(b.excess, retVal-benchVal)
		}
	}
	sort.Strings(keys)
	out := make([]map[string]interface{}, 0, len(keys))
	for _, k := range keys {
		b := grouped[k]
		if len(b.excess) == 0 {
			continue
		}
		parts := strings.SplitN(k, "|", 2)
		g := parts[0]
		h := 0
		_, _ = fmt.Sscan(parts[1], &h)
		stats := summarizeExcessSlice(b.excess)
		out = append(out, map[string]interface{}{
			"dimension":       dim,
			"name":            fmt.Sprintf("%s (%s %dD)", g, dim, h),
			"group":           g,
			"horizon":         h,
			"sampleCount":     len(b.excess),
			"winRate":         stats.winRatePct,
			"winRateCiLow":    stats.ciLowPct,
			"winRateCiHigh":   stats.ciHighPct,
			"avgExcess":       stats.avgExcess,
			"contribution":    stats.avgExcess,
			"medianExcess":    stats.medianExcess,
			"profitLossRatio": stats.plRatio,
			"excessIr":        stats.excessIR,
		})
	}
	return out
}

type excessStats struct {
	winRatePct   float64
	ciLowPct     float64
	ciHighPct    float64
	avgExcess    float64
	medianExcess float64
	plRatio      float64
	excessIR     float64
}

func summarizeExcessSlice(vals []float64) excessStats {
	n := len(vals)
	if n == 0 {
		return excessStats{}
	}
	cp := make([]float64, n)
	copy(cp, vals)
	sort.Float64s(cp)
	wins := 0
	sum := 0.0
	posSum, posCnt := 0.0, 0
	negSum, negCnt := 0.0, 0
	for _, v := range cp {
		sum += v
		if v > 0 {
			wins++
			posSum += v
			posCnt++
		} else if v < 0 {
			negSum += -v
			negCnt++
		}
	}
	mean := sum / float64(n)
	median := cp[n/2]
	if n%2 == 0 {
		median = (cp[n/2-1] + cp[n/2]) / 2
	}
	var varSum float64
	for _, v := range cp {
		d := v - mean
		varSum += d * d
	}
	ir := 0.0
	if n > 1 {
		sd := math.Sqrt(varSum / float64(n-1))
		if sd > 1e-12 {
			ir = mean / sd
		}
	}
	pl := 0.0
	if posCnt > 0 && negCnt > 0 && negSum > 0 {
		pl = (posSum / float64(posCnt)) / (negSum / float64(negCnt))
	}
	wr := float64(wins) / float64(n)
	lo, hi := wilson95(wr, float64(n))
	round4 := func(x float64) float64 { return math.Round(x*10000) / 10000 }
	return excessStats{
		winRatePct:   round4(wr * 100),
		ciLowPct:     round4(lo * 100),
		ciHighPct:    round4(hi * 100),
		avgExcess:    round4(mean),
		medianExcess: round4(median),
		plRatio:      round4(pl),
		excessIR:     round4(ir),
	}
}

func numberValue(v interface{}) (float64, bool) {
	if v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case []byte:
		var x float64
		_, err := fmt.Sscan(string(n), &x)
		return x, err == nil
	default:
		var x float64
		_, err := fmt.Sscan(fmt.Sprint(v), &x)
		return x, err == nil
	}
}

func wilson95(rate, n float64) (float64, float64) {
	if n <= 0 {
		return 0, 0
	}
	if rate > 1 {
		rate /= 100
	}
	rate = math.Max(0, math.Min(1, rate))
	z := 1.959963984540054
	den := 1 + z*z/n
	center := (rate + z*z/(2*n)) / den
	margin := z * math.Sqrt(rate*(1-rate)/n+z*z/(4*n*n)) / den
	return center - margin, center + margin
}

func parseTrendBool(v interface{}) bool {
	if v == nil {
		return false
	}
	switch b := v.(type) {
	case bool:
		return b
	case int:
		return b != 0
	case int64:
		return b != 0
	case uint64:
		return b != 0
	case float64:
		return b != 0
	case []byte:
		return parseTrendBool(string(b))
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "1", "true", "yes", "on":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func mlTrendRowStatus(conceptDrift, gatePassed bool, psiMax float64, hasPSI bool) string {
	if (conceptDrift && !gatePassed) || (hasPSI && psiMax >= 0.50) {
		return "critical"
	}
	if conceptDrift || !gatePassed || (hasPSI && psiMax >= 0.20) {
		return "warning"
	}
	return "normal"
}

func (s *Server) AlgoMLEvalTrend(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	limit := clampInt(intQuery(r.URL.Query().Get("limit"), 90), 1, 365)
	whereClause := ""
	args := []interface{}{}
	if m != "" {
		whereClause = " WHERE market = ?"
		args = append(args, m)
	}
	args = append(args, limit)

	queryNew := "SELECT market,horizon,model_name AS modelName,as_of AS asOf,rank_ic_mean AS rankIcMean,rank_ic_ir AS rankIcIr,net_top5_excess AS netTop5Excess,net_top10_excess AS netTop10Excess,psi_max AS psiMax,COALESCE(weighted_psi,psi_max) AS weightedPsi,mono_spearman AS monoSpearman,IF(COALESCE(concept_drift,0)=1 OR psi_max>=0.25,1,0) AS conceptDrift,COALESCE(gate_passed,0) AS gatePassed FROM algo_ml_model_eval" + whereClause + " ORDER BY as_of DESC,market,horizon,model_name LIMIT ?"
	rows, err := insightRowsErr(r, s, queryNew, args...)
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		rows, err = insightRowsErr(r, s, "SELECT market,horizon,model_name AS modelName,as_of AS asOf,rank_ic_mean AS rankIcMean,rank_ic_ir AS rankIcIr,net_top5_excess AS netTop5Excess,psi_max AS psiMax,psi_max AS weightedPsi,NULL AS monoSpearman,IF(psi_max>=0.25,1,0) AS conceptDrift,COALESCE(gate_passed,0) AS gatePassed FROM algo_ml_model_eval"+whereClause+" ORDER BY as_of DESC,market,horizon,model_name LIMIT ?", args...)
	}
	if algoUnknownColumn(err) {
		degraded = true
		rows, err = insightRowsErr(r, s, "SELECT market,horizon,model_name AS modelName,as_of AS asOf,rank_ic_mean AS rankIcMean,rank_ic_ir AS rankIcIr,NULL AS netTop5Excess,psi_max AS psiMax,psi_max AS weightedPsi,NULL AS monoSpearman,IF(psi_max>=0.25,1,0) AS conceptDrift,COALESCE(gate_passed,0) AS gatePassed FROM algo_ml_model_eval"+whereClause+" ORDER BY as_of DESC,market,horizon,model_name LIMIT ?", args...)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			degraded = true
			rows = []map[string]interface{}{}
		} else {
			slog.Error("ml eval trend query failed", "err", err)
			algoInternalError(w, "ML 评估趋势查询失败")
			return
		}
	}
	alerts := []map[string]interface{}{}
	overallStatus := "normal"
	for _, row := range rows {
		row["evalDate"] = row["asOf"]
		psiMax, hasPSI := numberValue(row["psiMax"])
		drift := parseTrendBool(row["conceptDrift"]) || (hasPSI && psiMax >= 0.25)
		gatePassed := parseTrendBool(row["gatePassed"])
		row["conceptDrift"] = drift
		row["gatePassed"] = gatePassed
		rowStatus := mlTrendRowStatus(drift, gatePassed, psiMax, hasPSI)
		row["status"] = rowStatus
		if rowStatus == "critical" || (rowStatus == "warning" && overallStatus == "normal") {
			overallStatus = rowStatus
		}
		if drift {
			alerts = append(alerts, map[string]interface{}{
				"market":     row["market"],
				"modelName":  row["modelName"],
				"asOf":       row["asOf"],
				"psiMax":     row["psiMax"],
				"gatePassed": gatePassed,
				"status":     rowStatus,
			})
		}
	}
	payload := map[string]interface{}{
		"items":    rows,
		"alerts":   alerts,
		"status":   overallStatus,
		"degraded": degraded,
	}
	if degraded {
		SuccessDegraded(w, payload)
		return
	}
	Success(w, payload)
}

func (s *Server) AlgoGovernance(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	schemaDegraded := false

	rolloutQuery := "SELECT market,module,mode,active_version AS activeVersion,shadow_version AS shadowVersion,config_json AS configJson,updated_by AS updatedBy,update_time AS updateTime FROM algo_feature_rollout_config"
	rolloutArgs := []interface{}{}
	if m != "" {
		rolloutQuery += " WHERE market = ?"
		rolloutArgs = append(rolloutArgs, m)
	}
	rolloutQuery += " ORDER BY market,module"
	rollout, deg, err := insightQuerySchemaDegradable(r, s, rolloutQuery, rolloutArgs...)
	if err != nil {
		slog.Error("governance rollout query failed", "err", err)
		algoInternalError(w, "治理配置查询失败")
		return
	}
	schemaDegraded = schemaDegraded || deg

	evalQuery := "SELECT run_id AS runId,dataset_version AS datasetVersion,model_name AS modelName,prompt_version AS promptVersion,market,sample_count AS sampleCount,entity_precision AS entityPrecision,entity_recall AS entityRecall,event_macro_f1 AS eventMacroF1,sentiment_macro_f1 AS sentimentMacroF1,high_risk_precision AS highRiskPrecision,high_risk_recall AS highRiskRecall,gate_passed AS gatePassed,create_time AS createTime FROM sentiment_eval_run"
	evalArgs := []interface{}{}
	if m != "" {
		evalQuery += " WHERE market IN (?, 'ALL')"
		evalArgs = append(evalArgs, m)
	}
	evalQuery += " ORDER BY run_id DESC LIMIT 100"
	evalRows, deg, err := insightQuerySchemaDegradable(r, s, evalQuery, evalArgs...)
	if err != nil {
		slog.Error("governance sentiment eval query failed", "err", err)
		algoInternalError(w, "舆情评测查询失败")
		return
	}
	schemaDegraded = schemaDegraded || deg

	// Aggregate only the latest MAX(trade_date) snapshot per (market, universe_version).
	univInnerWhere := ""
	univOuterWhere := ""
	univArgs := []interface{}{}
	if m != "" {
		univInnerWhere = " WHERE market = ?"
		univOuterWhere = " WHERE u.market = ?"
		univArgs = append(univArgs, m, m)
	}
	univQuery := "SELECT u.market,u.universe_version AS universeVersion,u.trade_date AS tradeDate,COUNT(*) AS totalCount,SUM(u.eligible=1) AS eligibleCount,SUM(u.eligible=0) AS excludedCount FROM algo_ml_universe_snapshot u JOIN (SELECT market,universe_version,MAX(trade_date) AS max_td FROM algo_ml_universe_snapshot" + univInnerWhere + " GROUP BY market,universe_version) latest ON latest.market=u.market AND latest.universe_version=u.universe_version AND latest.max_td=u.trade_date" + univOuterWhere + " GROUP BY u.market,u.universe_version,u.trade_date ORDER BY u.market,u.universe_version"
	universe, deg, err := insightQuerySchemaDegradable(r, s, univQuery, univArgs...)
	if err != nil {
		slog.Error("governance universe query failed", "err", err)
		algoInternalError(w, "股票池快照查询失败")
		return
	}
	schemaDegraded = schemaDegraded || deg

	// Latest AI A/B attribution per (market, horizon).
	aiInnerWhere := ""
	aiOuterWhere := ""
	aiArgs := []interface{}{}
	if m != "" {
		aiInnerWhere = " WHERE market = ?"
		aiOuterWhere = " WHERE a.market = ?"
		aiArgs = append(aiArgs, m, m)
	}
	aiQuery := "SELECT a.market,a.horizon,a.as_of AS asOf,a.delta_alpha AS deltaAlpha,a.ai_degraded AS aiDegraded,IFNULL(a.degrade_reason,'') AS degradeReason,DATE_FORMAT(DATE_ADD(a.update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime FROM algo_ai_ab_attribution a JOIN (SELECT market,horizon,MAX(as_of) AS max_as_of FROM algo_ai_ab_attribution" + aiInnerWhere + " GROUP BY market,horizon) l ON l.market=a.market AND l.horizon=a.horizon AND l.max_as_of=a.as_of" + aiOuterWhere + " ORDER BY a.market,a.horizon"
	aiAB, deg, err := insightQuerySchemaDegradable(r, s, aiQuery, aiArgs...)
	if err != nil {
		slog.Error("governance ai-ab query failed", "err", err)
		algoInternalError(w, "AI A/B 归因查询失败")
		return
	}
	schemaDegraded = schemaDegraded || deg

	// Latest Debate A/B attribution per (market, horizon).
	debInnerWhere := ""
	debOuterWhere := ""
	debArgs := []interface{}{}
	if m != "" {
		debInnerWhere = " WHERE market = ?"
		debOuterWhere = " WHERE a.market = ?"
		debArgs = append(debArgs, m, m)
	}
	debQuery := "SELECT a.market,a.horizon,a.as_of AS asOf,a.delta_alpha AS deltaAlpha,a.debate_degraded AS debateDegraded,IFNULL(a.degrade_reason,'') AS degradeReason,DATE_FORMAT(DATE_ADD(a.update_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime FROM algo_debate_ab_attribution a JOIN (SELECT market,horizon,MAX(as_of) AS max_as_of FROM algo_debate_ab_attribution" + debInnerWhere + " GROUP BY market,horizon) l ON l.market=a.market AND l.horizon=a.horizon AND l.max_as_of=a.as_of" + debOuterWhere + " ORDER BY a.market,a.horizon"
	debateAB, deg, err := insightQuerySchemaDegradable(r, s, debQuery, debArgs...)
	if err != nil {
		slog.Error("governance debate-ab query failed", "err", err)
		algoInternalError(w, "辩论 A/B 归因查询失败")
		return
	}
	schemaDegraded = schemaDegraded || deg

	// Latest market_stock_pick snapshot for regime & portfolio cvar95.
	pickWhere := []string{"status IN ('ok','partial','empty')"}
	pickArgs := []interface{}{}
	if m != "" {
		pickWhere = append(pickWhere, "market = ?")
		pickArgs = append(pickArgs, m)
	}
	pickQuery := "SELECT market,trade_date AS tradeDate,context_json AS contextJson,DATE_FORMAT(DATE_ADD(IFNULL(run_time, update_time), INTERVAL 8 HOUR),'%Y-%m-%d %H:%i') AS updateTime FROM market_stock_pick WHERE " + strings.Join(pickWhere, " AND ") + " ORDER BY trade_date DESC,IFNULL(run_time, update_time) DESC,pick_id DESC LIMIT 1"
	pickRows, deg, err := insightQuerySchemaDegradable(r, s, pickQuery, pickArgs...)
	if err != nil {
		slog.Error("governance stock pick query failed", "err", err)
		algoInternalError(w, "最新选股治理快照查询失败")
		return
	}
	schemaDegraded = schemaDegraded || deg

	abDegraded := false
	degradeReasons := []string{}
	asOf := ""
	updateTime := ""
	trackAsOf := func(v interface{}) {
		s := jsonString(v)
		if s != "" && s > asOf {
			asOf = s
		}
	}
	trackUpdate := func(v interface{}) {
		s := jsonString(v)
		if s != "" && s > updateTime {
			updateTime = s
		}
	}

	for _, row := range rollout {
		trackUpdate(row["updateTime"])
	}
	for _, row := range universe {
		trackAsOf(row["tradeDate"])
	}
	for _, row := range evalRows {
		trackUpdate(row["createTime"])
	}
	for _, row := range aiAB {
		row["aiDegraded"] = asBool(row["aiDegraded"])
		trackAsOf(row["asOf"])
		trackUpdate(row["updateTime"])
		if asBool(row["aiDegraded"]) {
			abDegraded = true
			if reason := jsonString(row["degradeReason"]); reason != "" {
				degradeReasons = append(degradeReasons, fmt.Sprintf("AI(%s/%vD): %s", jsonString(row["market"]), row["horizon"], reason))
			} else {
				degradeReasons = append(degradeReasons, fmt.Sprintf("AI(%s/%vD) 已降级", jsonString(row["market"]), row["horizon"]))
			}
		}
	}
	for _, row := range debateAB {
		row["debateDegraded"] = asBool(row["debateDegraded"])
		trackAsOf(row["asOf"])
		trackUpdate(row["updateTime"])
		if asBool(row["debateDegraded"]) {
			abDegraded = true
			if reason := jsonString(row["degradeReason"]); reason != "" {
				degradeReasons = append(degradeReasons, fmt.Sprintf("辩论(%s/%vD): %s", jsonString(row["market"]), row["horizon"], reason))
			} else {
				degradeReasons = append(degradeReasons, fmt.Sprintf("辩论(%s/%vD) 已降级", jsonString(row["market"]), row["horizon"]))
			}
		}
	}

	regime := ""
	var cvar95 interface{}
	portfolio := map[string]interface{}{}
	if len(pickRows) > 0 {
		pr := pickRows[0]
		trackAsOf(pr["tradeDate"])
		trackUpdate(pr["updateTime"])
		regime, cvar95, portfolio = extractPickGovernanceMetrics(pr["contextJson"])
	}

	abStatus := "unknown"
	if abDegraded {
		abStatus = "degraded"
	} else if len(aiAB) > 0 || len(debateAB) > 0 {
		abStatus = "normal"
	}
	overallDegraded := abDegraded || schemaDegraded
	govStatus := "normal"
	if overallDegraded {
		govStatus = "degraded"
	}
	degradeReason := strings.Join(degradeReasons, "；")

	payload := map[string]interface{}{
		"rollout":              rollout,
		"sentimentEvaluations": evalRows,
		"universe":             universe,
		"aiAb":                 aiAB,
		"debateAb":             debateAB,
		"ab": map[string]interface{}{
			"status":        abStatus,
			"degraded":      abDegraded,
			"degradeReason": degradeReason,
			"ai":            aiAB,
			"debate":        debateAB,
		},
		"abStatus":      abStatus,
		"degraded":      overallDegraded,
		"degradeReason": degradeReason,
		"status":        govStatus,
		"state":         govStatus,
		"regime":        regime,
		"cvar95":        cvar95,
		"portfolio":     portfolio,
		"asOf":          asOf,
		"updateTime":    updateTime,
	}
	if schemaDegraded {
		SuccessDegraded(w, payload)
		return
	}
	Success(w, payload)
}

func extractPickGovernanceMetrics(raw interface{}) (regime string, cvar95 interface{}, portfolio map[string]interface{}) {
	portfolio = map[string]interface{}{}
	text := jsonString(raw)
	if text == "" {
		return "", nil, portfolio
	}
	var root map[string]interface{}
	if json.Unmarshal([]byte(text), &root) != nil || root == nil {
		return "", nil, portfolio
	}
	runObj, _ := root["run"].(map[string]interface{})
	if runObj != nil {
		if r := jsonString(runObj["regime"]); r != "" {
			regime = r
		}
		if p, ok := runObj["portfolio"].(map[string]interface{}); ok && p != nil {
			for k, v := range p {
				portfolio[k] = v
			}
		}
	}
	if regime == "" {
		regime = jsonString(root["regime"])
	}
	if len(portfolio) == 0 {
		if p, ok := root["portfolio"].(map[string]interface{}); ok && p != nil {
			for k, v := range p {
				portfolio[k] = v
			}
		}
	}
	for _, cand := range []interface{}{
		portfolio["cvar95"],
		portfolio["avgCvar95"],
		func() interface{} {
			if runObj != nil {
				return runObj["cvar95"]
			}
			return nil
		}(),
		func() interface{} {
			if runObj != nil {
				return runObj["avgCvar95"]
			}
			return nil
		}(),
		root["cvar95"],
		root["avgCvar95"],
	} {
		if n, ok := numberValue(cand); ok && !math.IsNaN(n) && !math.IsInf(n, 0) {
			cvar95 = n
			break
		}
	}
	if regime != "" {
		portfolio["regime"] = regime
	}
	if cvar95 != nil {
		portfolio["cvar95"] = cvar95
	}
	return regime, cvar95, portfolio
}

func (s *Server) AlgoEventImpactStats(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	innerWhere := ""
	outerWhere := ""
	args := []interface{}{}
	if m != "" {
		innerWhere = " WHERE market = ?"
		outerWhere = " WHERE c.market = ?"
		args = append(args, m, m)
	}
	query := "SELECT c.market,c.event_type AS eventType,c.as_of AS asOf,c.sample_count AS sampleCount,c.avg_excess_1d AS carT1,c.avg_excess_5d AS carT5,c.avg_excess_10d AS carT10,c.t_stat_5d AS tStat5d,c.calibrated,c.detail_json AS detailJson FROM sentiment_event_calibration c JOIN (SELECT market,event_type,MAX(as_of) AS latest FROM sentiment_event_calibration" + innerWhere + " GROUP BY market,event_type) l ON l.market=c.market AND l.event_type=c.event_type AND l.latest=c.as_of" + outerWhere + " ORDER BY c.market,c.event_type"
	rows, degraded, err := insightQuerySchemaDegradable(r, s, query, args...)
	if err != nil {
		slog.Error("event impact stats query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "事件影响统计查询失败")
		return
	}
	if degraded {
		SuccessDegraded(w, rows)
		return
	}
	Success(w, rows)
}

func (s *Server) AlgoEntityGraphLinkage(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	sym := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("symbol")))
	limit := clampInt(intQuery(r.URL.Query().Get("limit"), 100), 1, 500)

	where := []string{"enabled = '1'"}
	args := []interface{}{}
	if m != "" {
		where = append(where, "(src_market = ? OR dst_market = ?)")
		args = append(args, m, m)
	}
	args = append(args, limit*4)
	whereSQL := strings.Join(where, " AND ")

	graphQuery := "SELECT src_symbol AS srcSymbol,src_market AS srcMarket,dst_symbol AS dstSymbol,dst_market AS dstMarket,relation_type AS relationType,weight,source FROM symbol_entity_graph WHERE " + whereSQL + " ORDER BY weight DESC LIMIT ?"
	rows, err := insightRowsErr(r, s, graphQuery, args...)
	degraded := false
	if algoUnknownColumn(err) {
		degraded = true
		rows, err = insightRowsErr(r, s, "SELECT src_symbol AS srcSymbol,src_market AS srcMarket,dst_symbol AS dstSymbol,dst_market AS dstMarket,relation_type AS relationType,weight,'manual' AS source FROM symbol_entity_graph WHERE "+whereSQL+" ORDER BY weight DESC LIMIT ?", args...)
	}
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			SuccessDegraded(w, []map[string]interface{}{})
			return
		}
		slog.Error("entity graph linkage query failed", "path", r.URL.Path, "err", err)
		algoInternalError(w, "实体图谱联动查询失败")
		return
	}
	if sym == "" {
		if degraded {
			SuccessDegraded(w, rows)
			return
		}
		Success(w, rows)
		return
	}

	aliasSet := map[string]bool{sym: true}
	for _, a := range symnorm.Aliases(sym, m) {
		aliasSet[strings.ToUpper(strings.TrimSpace(a))] = true
	}
	for _, a := range store.SymbolAliases(sym, m) {
		aliasSet[strings.ToUpper(strings.TrimSpace(a))] = true
	}

	type edge struct {
		src, sm, dst, dm, rel string
		weight                float64
		source                interface{}
	}
	edges := make([]edge, 0, len(rows))
	for _, row := range rows {
		wt, _ := numberValue(row["weight"])
		edges = append(edges, edge{
			src:    strings.TrimSpace(fmt.Sprint(row["srcSymbol"])),
			sm:     strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["srcMarket"]))),
			dst:    strings.TrimSpace(fmt.Sprint(row["dstSymbol"])),
			dm:     strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstMarket"]))),
			rel:    strings.TrimSpace(fmt.Sprint(row["relationType"])),
			weight: wt,
			source: row["source"],
		})
	}

	frontier := map[string]bool{}
	if m != "" {
		for a := range aliasSet {
			frontier[a+"|"+m] = true
		}
	} else {
		// Support empty market: match seed nodes across any market present in edges.
		for _, e := range edges {
			if aliasSet[strings.ToUpper(e.src)] {
				frontier[strings.ToUpper(e.src)+"|"+e.sm] = true
			}
			if aliasSet[strings.ToUpper(e.dst)] {
				frontier[strings.ToUpper(e.dst)+"|"+e.dm] = true
			}
		}
	}
	visited := make(map[string]bool, len(frontier))
	for k := range frontier {
		visited[k] = true
	}
	seenEdges := map[string]bool{}
	out := make([]map[string]interface{}, 0, limit)
	for hop := 1; hop <= 2 && len(out) < limit && len(frontier) > 0; hop++ {
		next := map[string]bool{}
		decay := math.Pow(0.6, float64(hop-1))
		for _, e := range edges {
			srcKey := strings.ToUpper(e.src) + "|" + e.sm
			dstKey := strings.ToUpper(e.dst) + "|" + e.dm
			fromSrc := frontier[srcKey]
			fromDst := frontier[dstKey]
			if !fromSrc && !fromDst {
				continue
			}
			edgeKey := srcKey + "->" + dstKey + "|" + e.rel
			if seenEdges[edgeKey] {
				continue
			}
			seenEdges[edgeKey] = true
			out = append(out, map[string]interface{}{
				"srcSymbol":       e.src,
				"srcMarket":       e.sm,
				"dstSymbol":       e.dst,
				"dstMarket":       e.dm,
				"relationType":    e.rel,
				"weight":          e.weight,
				"pathHops":        hop,
				"pathDecay":       decay,
				"effectiveWeight": e.weight * decay,
				"source":          e.source,
			})
			if fromSrc && !visited[dstKey] {
				next[dstKey] = true
			}
			if fromDst && !visited[srcKey] {
				next[srcKey] = true
			}
			if len(out) >= limit {
				break
			}
		}
		for k := range next {
			visited[k] = true
		}
		frontier = next
	}

	if enrichLinkage(r, s, out) {
		degraded = true
	}
	srcMkt := m
	if srcMkt == "" {
		for _, row := range out {
			if aliasSet[strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["srcSymbol"])))] {
				srcMkt = strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["srcMarket"])))
				break
			}
			if aliasSet[strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstSymbol"])))] {
				srcMkt = strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstMarket"])))
				break
			}
		}
	}
	if enrichLinkageCorrelations(r, s, sym, srcMkt, out) {
		degraded = true
	}
	if degraded {
		SuccessDegraded(w, out)
		return
	}
	Success(w, out)
}

// buildMarketSymbolFilter groups (market, symbol) pairs by market into
// index-friendly predicates `(<prefix>market = ? AND <prefix>symbol IN (...))`.
func buildMarketSymbolFilter(prefix string, byMarket map[string]map[string]struct{}) (string, []interface{}) {
	markets := make([]string, 0, len(byMarket))
	for mkt, syms := range byMarket {
		if mkt != "" && len(syms) > 0 {
			markets = append(markets, mkt)
		}
	}
	sort.Strings(markets)
	clauses := make([]string, 0, len(markets))
	args := make([]interface{}, 0)
	for _, mkt := range markets {
		syms := make([]string, 0, len(byMarket[mkt]))
		for sym := range byMarket[mkt] {
			if sym != "" {
				syms = append(syms, sym)
			}
		}
		if len(syms) == 0 {
			continue
		}
		sort.Strings(syms)
		ph := strings.TrimSuffix(strings.Repeat("?,", len(syms)), ",")
		clauses = append(clauses, "("+prefix+"market=? AND "+prefix+"symbol IN ("+ph+"))")
		args = append(args, mkt)
		for _, sym := range syms {
			args = append(args, sym)
		}
	}
	if len(clauses) == 0 {
		return "", nil
	}
	if len(clauses) == 1 {
		return clauses[0], args
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

func addMarketSymbolTarget(byMarket map[string]map[string]struct{}, market, symbol string) {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if mkt == "" || sym == "" {
		return
	}
	if byMarket[mkt] == nil {
		byMarket[mkt] = map[string]struct{}{}
	}
	byMarket[mkt][sym] = struct{}{}
}

func enrichLinkage(r *http.Request, s *Server, rows []map[string]interface{}) bool {
	if len(rows) == 0 {
		return false
	}
	targets := map[string]map[string]struct{}{}
	for _, row := range rows {
		addMarketSymbolTarget(targets, fmt.Sprint(row["dstMarket"]), fmt.Sprint(row["dstSymbol"]))
	}
	innerFilter, innerArgs := buildMarketSymbolFilter("", targets)
	if innerFilter == "" {
		return false
	}
	hFilter, hArgs := buildMarketSymbolFilter("h.", targets)
	aFilter, aArgs := buildMarketSymbolFilter("a.", targets)

	degraded := false
	heatArgs := append(append([]interface{}{}, innerArgs...), hArgs...)
	quotes, err := insightRowsErr(r, s,
		"SELECT h.market,h.symbol,h.change_pct AS changePct,h.heat_score AS heat,h.turnover FROM market_heat_snapshot h JOIN (SELECT market,symbol,MAX(snap_time) AS latest FROM market_heat_snapshot WHERE "+innerFilter+" GROUP BY market,symbol) x ON x.market=h.market AND x.symbol=h.symbol AND x.latest=h.snap_time WHERE "+hFilter,
		heatArgs...)
	if err != nil {
		if algoMissingTable(err) || algoUnknownColumn(err) {
			degraded = true
		} else {
			slog.Error("entity linkage heat enrichment failed", "err", err)
		}
	} else {
		for _, quote := range quotes {
			qKey := strings.ToUpper(strings.TrimSpace(fmt.Sprint(quote["market"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(quote["symbol"])))
			for _, row := range rows {
				rKey := strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstMarket"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstSymbol"])))
				if rKey == qKey {
					row["quote"] = quote
				}
			}
		}
	}

	sentArgs := append(append([]interface{}{}, innerArgs...), aArgs...)
	sent, serr := insightRowsErr(r, s,
		"SELECT a.market,a.symbol,a.score,a.absa_score AS absaScore,a.propagated_score AS propagatedScore FROM algo_symbol_sentiment a JOIN (SELECT market,symbol,MAX(as_of) AS latest FROM algo_symbol_sentiment WHERE "+innerFilter+" GROUP BY market,symbol) x ON x.market=a.market AND x.symbol=a.symbol AND x.latest=a.as_of WHERE "+aFilter,
		sentArgs...)
	if algoUnknownColumn(serr) {
		degraded = true
		sent, serr = insightRowsErr(r, s,
			"SELECT a.market,a.symbol,a.score,NULL AS absaScore,NULL AS propagatedScore FROM algo_symbol_sentiment a JOIN (SELECT market,symbol,MAX(as_of) AS latest FROM algo_symbol_sentiment WHERE "+innerFilter+" GROUP BY market,symbol) x ON x.market=a.market AND x.symbol=a.symbol AND x.latest=a.as_of WHERE "+aFilter,
			sentArgs...)
	}
	if serr != nil {
		if algoMissingTable(serr) || algoUnknownColumn(serr) {
			degraded = true
		} else {
			slog.Error("entity linkage sentiment enrichment failed", "err", serr)
		}
	} else {
		for _, sentiment := range sent {
			sKey := strings.ToUpper(strings.TrimSpace(fmt.Sprint(sentiment["market"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(sentiment["symbol"])))
			for _, row := range rows {
				rKey := strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstMarket"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstSymbol"])))
				if rKey == sKey {
					row["sentiment"] = sentiment
				}
			}
		}
	}
	return degraded
}

func enrichLinkageCorrelations(r *http.Request, s *Server, srcSym, srcMkt string, rows []map[string]interface{}) bool {
	if len(rows) == 0 || srcSym == "" {
		return false
	}
	type barPt struct {
		date   string
		close  float64
		source string
	}
	targets := map[string]map[string]struct{}{}
	addMarketSymbolTarget(targets, srcMkt, srcSym)
	for _, row := range rows {
		addMarketSymbolTarget(targets, fmt.Sprint(row["dstMarket"]), fmt.Sprint(row["dstSymbol"]))
	}
	filter, filterArgs := buildMarketSymbolFilter("", targets)
	if filter == "" {
		return false
	}

	degraded := false
	fromDate := time.Now().AddDate(0, 0, -140).Format("2006-01-02")
	priceArgs := append(append([]interface{}{}, filterArgs...), fromDate)
	priceRows, perr := insightRowsErr(r, s,
		"SELECT market,symbol,trade_date AS tradeDate,close_price AS closePrice,COALESCE(source,'') AS source FROM market_price_history_daily WHERE "+filter+" AND trade_date >= ? ORDER BY market,symbol,trade_date ASC",
		priceArgs...)
	if perr != nil {
		if algoMissingTable(perr) || algoUnknownColumn(perr) {
			degraded = true
		} else {
			slog.Error("entity linkage price history query failed", "err", perr)
		}
		return degraded
	}
	if len(priceRows) == 0 {
		return degraded
	}

	// Read total_adj_factor within window + latest pre-window anchor per (market, symbol).
	adjArgs := make([]interface{}, 0, len(filterArgs)*2+2)
	adjArgs = append(adjArgs, filterArgs...)
	adjArgs = append(adjArgs, fromDate)
	adjArgs = append(adjArgs, filterArgs...)
	adjArgs = append(adjArgs, fromDate)
	adjQuery := "SELECT f.market,f.symbol,f.trade_date AS tradeDate,f.total_adj_factor AS adjFactor FROM (" +
		"SELECT market,symbol,trade_date,total_adj_factor FROM market_adj_factor WHERE " + filter + " AND trade_date >= ? " +
		"UNION ALL " +
		"SELECT anchors.market,anchors.symbol,anchors.trade_date,anchors.total_adj_factor FROM (" +
		"SELECT market,symbol,trade_date,total_adj_factor,ROW_NUMBER() OVER (PARTITION BY market,symbol ORDER BY trade_date DESC) AS rn " +
		"FROM market_adj_factor WHERE " + filter + " AND trade_date < ?" +
		") anchors WHERE anchors.rn = 1" +
		") f ORDER BY f.market,f.symbol,f.trade_date ASC"
	adjRows, aerr := insightRowsErr(r, s, adjQuery, adjArgs...)
	if aerr != nil {
		if algoMissingTable(aerr) || algoUnknownColumn(aerr) {
			degraded = true
		} else {
			slog.Error("entity linkage adj factor query failed", "err", aerr)
		}
	}

	type adjPt struct {
		date   string
		factor float64
	}
	adjByKey := map[string][]adjPt{}
	for _, ar := range adjRows {
		k := strings.ToUpper(strings.TrimSpace(fmt.Sprint(ar["market"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(ar["symbol"])))
		dt := linkageDateStr(ar["tradeDate"])
		f, ok := numberValue(ar["adjFactor"])
		if dt != "" && ok && f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) {
			adjByKey[k] = append(adjByKey[k], adjPt{date: dt, factor: f})
		}
	}
	barsByKey := map[string][]barPt{}
	for _, pr := range priceRows {
		k := strings.ToUpper(strings.TrimSpace(fmt.Sprint(pr["market"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(pr["symbol"])))
		dt := linkageDateStr(pr["tradeDate"])
		c, ok := numberValue(pr["closePrice"])
		if dt != "" && ok && c > 0 {
			barsByKey[k] = append(barsByKey[k], barPt{date: dt, close: c, source: fmt.Sprint(pr["source"])})
		}
	}
	retsByKey := map[string]map[string]float64{}
	datesByKey := map[string][]string{}
	for k, bars := range barsByKey {
		adjs := adjByKey[k]
		sort.Slice(adjs, func(i, j int) bool { return adjs[i].date < adjs[j].date })
		latestAdj := 0.0
		if len(bars) > 0 && len(adjs) > 0 {
			lastDate := bars[len(bars)-1].date
			for _, a := range adjs {
				if a.date <= lastDate {
					latestAdj = a.factor
				}
			}
		}
		adjIdx := 0
		curAdj := 0.0
		adjCloses := make([]float64, 0, len(bars))
		dates := make([]string, 0, len(bars))
		for _, b := range bars {
			c := b.close
			if !strings.Contains(b.source, "|") && len(adjs) > 0 && latestAdj > 0 {
				for adjIdx < len(adjs) && adjs[adjIdx].date <= b.date {
					curAdj = adjs[adjIdx].factor
					adjIdx++
				}
				if curAdj > 0 {
					c = b.close * (curAdj / latestAdj)
				}
			}
			adjCloses = append(adjCloses, c)
			dates = append(dates, b.date)
		}
		retMap := make(map[string]float64, len(bars))
		retDates := make([]string, 0, len(bars))
		for i := 1; i < len(adjCloses); i++ {
			if adjCloses[i-1] > 0 {
				retMap[dates[i]] = adjCloses[i]/adjCloses[i-1] - 1
				retDates = append(retDates, dates[i])
			}
		}
		if len(retDates) > 60 {
			retDates = retDates[len(retDates)-60:]
		}
		retsByKey[k] = retMap
		datesByKey[k] = retDates
	}
	srcKey := strings.ToUpper(srcMkt) + "|" + strings.ToUpper(srcSym)
	srcRets := retsByKey[srcKey]
	srcDates := datesByKey[srcKey]
	for _, row := range rows {
		row["syncCorr"] = nil
		row["leadLagCorr"] = nil
		row["corrSampleDays"] = 0
		dstKey := strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstMarket"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstSymbol"])))
		dstRets := retsByKey[dstKey]
		dstDates := datesByKey[dstKey]
		if len(srcRets) == 0 || len(dstRets) == 0 {
			continue
		}
		var sx, sy []float64
		for _, d := range srcDates {
			if dy, ok := dstRets[d]; ok {
				sx = append(sx, srcRets[d])
				sy = append(sy, dy)
			}
		}
		var lx, ly []float64
		sIdx := 0
		for _, dd := range dstDates {
			for sIdx+1 < len(srcDates) && srcDates[sIdx+1] < dd {
				sIdx++
			}
			if sIdx < len(srcDates) && srcDates[sIdx] < dd {
				lx = append(lx, srcRets[srcDates[sIdx]])
				ly = append(ly, dstRets[dd])
			}
		}
		if len(sx) >= 10 {
			if c, ok := linkagePearson(sx, sy); ok {
				row["syncCorr"] = math.Round(c*10000) / 10000
			}
			row["corrSampleDays"] = len(sx)
		}
		if len(lx) >= 10 {
			if c, ok := linkagePearson(lx, ly); ok {
				row["leadLagCorr"] = math.Round(c*10000) / 10000
			}
		}
	}
	return degraded
}

func linkageDateStr(v interface{}) string {
	s := strings.TrimSpace(fmt.Sprint(v))
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func linkagePearson(x, y []float64) (float64, bool) {
	n := len(x)
	if n < 2 || n != len(y) {
		return 0, false
	}
	var mx, my float64
	for i := 0; i < n; i++ {
		mx += x[i]
		my += y[i]
	}
	mx /= float64(n)
	my /= float64(n)
	var num, dx, dy float64
	for i := 0; i < n; i++ {
		vx := x[i] - mx
		vy := y[i] - my
		num += vx * vy
		dx += vx * vx
		dy += vy * vy
	}
	if dx <= 1e-18 || dy <= 1e-18 {
		return 0, false
	}
	return num / math.Sqrt(dx*dy), true
}
