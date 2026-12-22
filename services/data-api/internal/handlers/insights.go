package handlers

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

func insightRows(r *http.Request, s *Server, query string, args ...interface{}) []map[string]interface{} {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		return []map[string]interface{}{}
	}
	rows, err := algoRows(r, s.DB.SQL(), query, args...)
	if err != nil {
		if !algoMissingTable(err) && !algoUnknownColumn(err) {
			slog.Error("read-only insight query failed", "path", r.URL.Path, "err", err)
		}
		return []map[string]interface{}{}
	}
	return rows
}

func insightRowsErr(r *http.Request, s *Server, query string, args ...interface{}) ([]map[string]interface{}, error) {
	if s == nil || s.DB == nil || s.DB.SQL() == nil {
		return []map[string]interface{}{}, nil
	}
	return algoRows(r, s.DB.SQL(), query, args...)
}

func (s *Server) SectorRotation(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	limit := clampInt(intQuery(r.URL.Query().Get("limit"), 100), 1, 500)
	rows := insightRows(r, s, "SELECT market,trade_date AS tradeDate,sector_type AS sectorType,sector_name AS sectorName,stock_count AS stockCount,up_count AS upCount,limit_up_count AS limitUpCount,cap_weighted_chg AS capWeightedChg,turn_weighted_chg AS turnWeightedChg,median_chg AS medianChg,turnover,turnover_share AS turnoverShare,main_net_inflow AS mainNetInflow,rps_5 AS rps5,rps_20 AS rps20,rps_60 AS rps60,mom_accel AS momAccel,breadth_diffusion AS breadthDiffusion,hhi_conc AS hhiConc,consec_inflow_days AS consecInflowDays,mainline_score AS mainlineScore FROM market_sector_daily WHERE (?='' OR market=?) AND trade_date=(SELECT MAX(trade_date) FROM market_sector_daily WHERE (?='' OR market=?)) ORDER BY mainline_score DESC LIMIT ?", m, m, m, m, limit)
	if len(rows) == 0 {
		rows = insightRows(r, s, "SELECT market,trade_date AS tradeDate,'industry' AS sectorType,industry AS sectorName,COUNT(*) AS stockCount,SUM(change_pct>0) AS upCount,SUM(limit_flag=1) AS limitUpCount,AVG(change_pct) AS capWeightedChg,AVG(change_pct) AS turnWeightedChg,AVG(change_pct) AS medianChg,SUM(turnover) AS turnover,AVG(heat_score) AS mainlineScore FROM market_heat_snapshot WHERE (?='' OR market=?) AND trade_date=(SELECT MAX(trade_date) FROM market_heat_snapshot WHERE (?='' OR market=?)) GROUP BY market,trade_date,industry ORDER BY mainlineScore DESC LIMIT ?", m, m, m, m, limit)
	}
	Success(w, rows)
}

func (s *Server) PicksAttribution(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	query := "SELECT b.market,IFNULL(JSON_UNQUOTE(JSON_EXTRACT(p.context_json,'$.regime')),'unknown') AS regime,IFNULL(i.recommendation,b.recommendation) AS recommendation,IFNULL(i.pick_score,b.pick_score) AS pickScore,IFNULL(i.source,'rule') AS source,IFNULL(i.rule_recommendation,'') AS ruleRecommendation,IFNULL(i.ai_degraded,0) AS aiDegraded,IFNULL(i.debate_downgraded,0) AS debateDowngraded,b.ret_1d,b.ret_5d,b.ret_20d,b.bench_1d,b.bench_5d,b.bench_20d,b.ret_10d,b.bench_10d FROM algo_pick_backtest b LEFT JOIN market_stock_pick p ON p.pick_id=b.pick_id LEFT JOIN market_stock_pick_item i ON i.item_id=b.item_id WHERE (?='' OR b.market=?)"
	rows, err := insightRowsErr(r, s, query, m, m)
	if algoUnknownColumn(err) {
		query = strings.ReplaceAll(query, ",IFNULL(i.rule_recommendation,'') AS ruleRecommendation,IFNULL(i.ai_degraded,0) AS aiDegraded,IFNULL(i.debate_downgraded,0) AS debateDowngraded", ",'' AS ruleRecommendation,0 AS aiDegraded,0 AS debateDowngraded")
		query = strings.ReplaceAll(query, ",b.ret_10d,b.bench_10d", "")
		rows, err = insightRowsErr(r, s, query, m, m)
	}
	if algoUnknownColumn(err) {
		query = strings.ReplaceAll(query, ",'' AS ruleRecommendation,0 AS aiDegraded,0 AS debateDowngraded", "")
		rows, err = insightRowsErr(r, s, query, m, m)
	}
	if err != nil && !algoMissingTable(err) && !algoUnknownColumn(err) {
		slog.Error("pick attribution query failed", "err", err)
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
	Success(w, map[string]interface{}{
		"items":            items,
		"byMarketRegime":   byMarketRegime,
		"byRecommendation": byRecommendation,
		"byScoreQuintile":  byScoreQuintile,
		"byAiOverride":     byAiOverride,
		"byDebate":         byDebate,
		"sampleCount":      len(rows),
		"available":        len(rows) > 0,
		"horizons":         horizons,
	})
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

func (s *Server) AlgoMLEvalTrend(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	limit := clampInt(intQuery(r.URL.Query().Get("limit"), 90), 1, 365)
	queryNew := "SELECT market,horizon,model_name AS modelName,as_of AS asOf,rank_ic_mean AS rankIcMean,rank_ic_ir AS rankIcIr,net_top5_excess AS netTop5Excess,net_top10_excess AS netTop10Excess,psi_max AS psiMax,COALESCE(weighted_psi,psi_max) AS weightedPsi,mono_spearman AS monoSpearman,IF(COALESCE(concept_drift,0)=1 OR psi_max>=0.25,'true','false') AS conceptDrift,gate_passed AS gatePassed FROM algo_ml_model_eval WHERE (?='' OR market=?) ORDER BY as_of DESC,market,horizon,model_name LIMIT ?"
	rows, err := insightRowsErr(r, s, queryNew, m, m, limit)
	if algoUnknownColumn(err) {
		rows, err = insightRowsErr(r, s, "SELECT market,horizon,model_name AS modelName,as_of AS asOf,rank_ic_mean AS rankIcMean,rank_ic_ir AS rankIcIr,net_top5_excess AS netTop5Excess,psi_max AS psiMax,psi_max AS weightedPsi,NULL AS monoSpearman,IF(psi_max>=0.25,'true','false') AS conceptDrift,gate_passed AS gatePassed FROM algo_ml_model_eval WHERE (?='' OR market=?) ORDER BY as_of DESC,market,horizon,model_name LIMIT ?", m, m, limit)
	}
	if algoUnknownColumn(err) {
		rows, err = insightRowsErr(r, s, "SELECT market,horizon,model_name AS modelName,as_of AS asOf,rank_ic_mean AS rankIcMean,rank_ic_ir AS rankIcIr,NULL AS netTop5Excess,psi_max AS psiMax,psi_max AS weightedPsi,NULL AS monoSpearman,IF(psi_max>=0.25,'true','false') AS conceptDrift,gate_passed AS gatePassed FROM algo_ml_model_eval WHERE (?='' OR market=?) ORDER BY as_of DESC,market,horizon,model_name LIMIT ?", m, m, limit)
	}
	if err != nil && !algoMissingTable(err) && !algoUnknownColumn(err) {
		slog.Error("ml eval trend query failed", "err", err)
	}
	alerts := []map[string]interface{}{}
	for _, row := range rows {
		row["evalDate"] = row["asOf"]
		if row["conceptDrift"] == "true" || row["conceptDrift"] == true {
			alerts = append(alerts, map[string]interface{}{"market": row["market"], "modelName": row["modelName"], "asOf": row["asOf"], "psiMax": row["psiMax"]})
		}
	}
	Success(w, map[string]interface{}{"items": rows, "alerts": alerts})
}

func (s *Server) AlgoGovernance(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	rollout := insightRows(r, s, "SELECT market,module,mode,active_version AS activeVersion,shadow_version AS shadowVersion,config_json AS configJson,updated_by AS updatedBy,update_time AS updateTime FROM algo_feature_rollout_config WHERE (?='' OR market=?) ORDER BY market,module", m, m)
	eval := insightRows(r, s, "SELECT run_id AS runId,dataset_version AS datasetVersion,model_name AS modelName,prompt_version AS promptVersion,market,sample_count AS sampleCount,entity_precision AS entityPrecision,entity_recall AS entityRecall,event_macro_f1 AS eventMacroF1,sentiment_macro_f1 AS sentimentMacroF1,high_risk_precision AS highRiskPrecision,high_risk_recall AS highRiskRecall,gate_passed AS gatePassed,create_time AS createTime FROM sentiment_eval_run WHERE (?='' OR market=? OR market='ALL') ORDER BY run_id DESC LIMIT 100", m, m)
	universe := insightRows(r, s, "SELECT market,universe_version AS universeVersion,MAX(trade_date) AS tradeDate,COUNT(*) AS totalCount,SUM(eligible=1) AS eligibleCount,SUM(eligible=0) AS excludedCount FROM algo_ml_universe_snapshot WHERE (?='' OR market=?) GROUP BY market,universe_version ORDER BY market,universe_version", m, m)
	Success(w, map[string]interface{}{"rollout": rollout, "sentimentEvaluations": eval, "universe": universe})
}

func (s *Server) AlgoEventImpactStats(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	rows := insightRows(r, s, "SELECT c.market,c.event_type AS eventType,c.as_of AS asOf,c.sample_count AS sampleCount,c.avg_excess_1d AS carT1,c.avg_excess_5d AS carT5,c.avg_excess_10d AS carT10,c.t_stat_5d AS tStat5d,c.calibrated,c.detail_json AS detailJson FROM sentiment_event_calibration c JOIN (SELECT market,event_type,MAX(as_of) AS latest FROM sentiment_event_calibration WHERE (?='' OR market=?) GROUP BY market,event_type) l ON l.market=c.market AND l.event_type=c.event_type AND l.latest=c.as_of ORDER BY c.market,c.event_type", m, m)
	Success(w, rows)
}

func (s *Server) AlgoEntityGraphLinkage(w http.ResponseWriter, r *http.Request) {
	m := algoMarket(r.URL.Query().Get("market"))
	sym := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("symbol")))
	limit := clampInt(intQuery(r.URL.Query().Get("limit"), 100), 1, 500)
	aliases := store.SymbolAliases(sym, m)
	if len(aliases) == 0 && sym != "" {
		aliases = []string{sym}
	}
	graphQuery := "SELECT src_symbol AS srcSymbol,src_market AS srcMarket,dst_symbol AS dstSymbol,dst_market AS dstMarket,relation_type AS relationType,weight,source FROM symbol_entity_graph WHERE enabled='1' AND (?='' OR src_market=? OR dst_market=?) ORDER BY weight DESC LIMIT ?"
	rows, err := insightRowsErr(r, s, graphQuery, m, m, m, limit*4)
	if algoUnknownColumn(err) {
		rows = insightRows(r, s, "SELECT src_symbol AS srcSymbol,src_market AS srcMarket,dst_symbol AS dstSymbol,dst_market AS dstMarket,relation_type AS relationType,weight,'manual' AS source FROM symbol_entity_graph WHERE enabled='1' AND (?='' OR src_market=? OR dst_market=?) ORDER BY weight DESC LIMIT ?", m, m, m, limit*4)
	}
	if sym == "" {
		Success(w, rows)
		return
	}
	type edge struct {
		src, sm, dst, dm, rel string
		weight                float64
		source                interface{}
	}
	edges := make([]edge, 0, len(rows))
	for _, row := range rows {
		w, _ := numberValue(row["weight"])
		edges = append(edges, edge{fmt.Sprint(row["srcSymbol"]), fmt.Sprint(row["srcMarket"]), fmt.Sprint(row["dstSymbol"]), fmt.Sprint(row["dstMarket"]), fmt.Sprint(row["relationType"]), w, row["source"]})
	}
	frontier := map[string]bool{}
	for _, a := range aliases {
		frontier[strings.ToUpper(a)+"|"+m] = true
	}
	seen := map[string]bool{}
	out := make([]map[string]interface{}, 0, limit)
	for hop := 1; hop <= 2 && len(out) < limit; hop++ {
		next := map[string]bool{}
		for _, e := range edges {
			srcKey, dstKey := strings.ToUpper(e.src)+"|"+e.sm, strings.ToUpper(e.dst)+"|"+e.dm
			if !frontier[srcKey] && !frontier[dstKey] {
				continue
			}
			key := srcKey + "->" + dstKey + "|" + e.rel
			if seen[key] {
				continue
			}
			seen[key] = true
			row := map[string]interface{}{"srcSymbol": e.src, "srcMarket": e.sm, "dstSymbol": e.dst, "dstMarket": e.dm, "relationType": e.rel, "weight": e.weight, "pathHops": hop, "pathDecay": math.Pow(0.6, float64(hop-1)), "effectiveWeight": e.weight * math.Pow(0.6, float64(hop-1)), "source": e.source}
			out = append(out, row)
			next[dstKey] = true
			if len(out) >= limit {
				break
			}
		}
		frontier = next
	}
	enrichLinkage(r, s, out)
	enrichLinkageCorrelations(r, s, sym, m, out)
	Success(w, out)
}

func enrichLinkage(r *http.Request, s *Server, rows []map[string]interface{}) {
	if len(rows) == 0 {
		return
	}
	targets := map[string]bool{}
	for _, row := range rows {
		targets[fmt.Sprint(row["dstMarket"])+"|"+fmt.Sprint(row["dstSymbol"])] = true
	}
	clauses, args := make([]string, 0, len(targets)), make([]interface{}, 0, len(targets)*2)
	for key := range targets {
		p := strings.SplitN(key, "|", 2)
		if len(p) != 2 {
			continue
		}
		clauses = append(clauses, "(market=? AND symbol=?)")
		args = append(args, p[0], p[1])
	}
	if len(clauses) == 0 {
		return
	}
	filter := strings.Join(clauses, " OR ")
	quotes := insightRows(r, s, "SELECT h.market,h.symbol,h.change_pct AS changePct,h.heat_score AS heat,h.turnover FROM market_heat_snapshot h JOIN (SELECT market,symbol,MAX(snap_time) AS latest FROM market_heat_snapshot GROUP BY market,symbol) x ON x.market=h.market AND x.symbol=h.symbol AND x.latest=h.snap_time WHERE "+filter, args...)
	for _, quote := range quotes {
		for _, row := range rows {
			if fmt.Sprint(row["dstMarket"], "|", row["dstSymbol"]) == fmt.Sprint(quote["market"], "|", quote["symbol"]) {
				row["quote"] = quote
			}
		}
	}
	sent := insightRows(r, s, "SELECT a.market,a.symbol,a.score,a.absa_score AS absaScore,a.propagated_score AS propagatedScore FROM algo_symbol_sentiment a JOIN (SELECT market,symbol,MAX(as_of) AS latest FROM algo_symbol_sentiment GROUP BY market,symbol) x ON x.market=a.market AND x.symbol=a.symbol AND x.latest=a.as_of WHERE "+filter, args...)
	if len(sent) == 0 {
		sent = insightRows(r, s, "SELECT a.market,a.symbol,a.score,NULL AS absaScore,NULL AS propagatedScore FROM algo_symbol_sentiment a JOIN (SELECT market,symbol,MAX(as_of) AS latest FROM algo_symbol_sentiment GROUP BY market,symbol) x ON x.market=a.market AND x.symbol=a.symbol AND x.latest=a.as_of WHERE "+filter, args...)
	}
	for _, sentiment := range sent {
		for _, row := range rows {
			if fmt.Sprint(row["dstMarket"], "|", row["dstSymbol"]) == fmt.Sprint(sentiment["market"], "|", sentiment["symbol"]) {
				row["sentiment"] = sentiment
			}
		}
	}
}

func enrichLinkageCorrelations(r *http.Request, s *Server, srcSym, srcMkt string, rows []map[string]interface{}) {
	if len(rows) == 0 || srcSym == "" {
		return
	}
	type barPt struct {
		date   string
		close  float64
		source string
	}
	targets := map[string]bool{srcMkt + "|" + srcSym: true}
	for _, row := range rows {
		dm := strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstMarket"])))
		ds := strings.ToUpper(strings.TrimSpace(fmt.Sprint(row["dstSymbol"])))
		if dm != "" && ds != "" {
			targets[dm+"|"+ds] = true
		}
	}
	clauses, args := make([]string, 0, len(targets)), make([]interface{}, 0, len(targets)*2)
	for key := range targets {
		p := strings.SplitN(key, "|", 2)
		if len(p) != 2 {
			continue
		}
		clauses = append(clauses, "(market=? AND symbol=?)")
		args = append(args, p[0], p[1])
	}
	if len(clauses) == 0 {
		return
	}
	filter := strings.Join(clauses, " OR ")
	priceRows := insightRows(r, s, "SELECT market,symbol,trade_date AS tradeDate,close_price AS closePrice,COALESCE(source,'') AS source FROM market_price_history_daily WHERE ("+filter+") AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 140 DAY) ORDER BY market,symbol,trade_date ASC", args...)
	if len(priceRows) == 0 {
		return
	}
	adjRows := insightRows(r, s, "SELECT market,symbol,trade_date AS tradeDate,adj_factor AS adjFactor FROM market_adj_factor WHERE ("+filter+") AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 140 DAY) ORDER BY market,symbol,trade_date ASC", args...)
	type adjPt struct {
		date   string
		factor float64
	}
	adjByKey := map[string][]adjPt{}
	for _, ar := range adjRows {
		k := strings.ToUpper(strings.TrimSpace(fmt.Sprint(ar["market"]))) + "|" + strings.ToUpper(strings.TrimSpace(fmt.Sprint(ar["symbol"])))
		dt := linkageDateStr(ar["tradeDate"])
		f, ok := numberValue(ar["adjFactor"])
		if dt != "" && ok && f > 0 {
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
		latestAdj := 1.0
		if len(adjs) > 0 {
			latestAdj = adjs[len(adjs)-1].factor
		}
		adjIdx := 0
		curAdj := latestAdj
		adjCloses := make([]float64, 0, len(bars))
		dates := make([]string, 0, len(bars))
		for _, b := range bars {
			c := b.close
			if !strings.Contains(b.source, "|") && len(adjs) > 0 && latestAdj > 0 {
				for adjIdx < len(adjs) && adjs[adjIdx].date <= b.date {
					curAdj = adjs[adjIdx].factor
					adjIdx++
				}
				c = b.close * (curAdj / latestAdj)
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
