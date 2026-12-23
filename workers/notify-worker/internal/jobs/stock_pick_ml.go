package jobs

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

type pickMLPred struct {
	TradeDate         string
	ModelVersion      string
	RidgeScore        float64
	HasRidge          bool
	LGBMScore         float64
	HasLGBM           bool
	EnsembleScore     float64
	EnsembleScore10d  float64
	Has10d            bool
	PredExcess10d     float64
	HasPredExcess10d  bool
	Resonance         bool
	PredExcessPct     float64
	HasPredExcess     bool
	CalibratedProb    float64
	HasCalibratedProb bool
	CalibrationMethod string
	PSIStatus         string
	PredUncertainty   float64
	HasUncertainty    bool
	PredCILow         float64
	HasCILow          bool
	PredCIHigh        float64
	HasCIHigh         bool
}

type pickMLEvalMeta struct {
	GatePassed       bool
	GateReason       string
	PSIStatus        string
	AsOf             string
	DSR              float64
	RankICMean       float64
	Horizon          int
	EvalPresent      bool
	CoverageRatio    float64
	UniverseVersion  string
	CostModelVersion string
	ModelVersion     string
	PITVerified      bool
}

type pickRolloutConfig struct{ Mode string }

type aiABState struct {
	Degraded    bool
	DeltaAlpha  float64
	TStat       float64
	SamplePicks int
	Reason      string
}

func expandPickSymbolAliases(mkt string, symbols []string) []string {
	seen := make(map[string]struct{}, len(symbols)*4)
	out := make([]string, 0, len(symbols)*4)
	for _, sym := range symbols {
		aliases := symnorm.Aliases(sym, mkt)
		if len(aliases) == 0 {
			raw := strings.ToUpper(strings.TrimSpace(sym))
			if raw != "" {
				aliases = []string{raw}
			}
		}
		for _, a := range aliases {
			if _, ok := seen[a]; ok {
				continue
			}
			seen[a] = struct{}{}
			out = append(out, a)
		}
	}
	return out
}

func lookupPickMLPred(m map[string]pickMLPred, mkt, symbol string) (pickMLPred, bool) {
	if len(m) == 0 {
		return pickMLPred{}, false
	}
	if p, ok := m[pickSymbolKey(mkt, symbol)]; ok {
		return p, true
	}
	if p, ok := m[symbol]; ok {
		return p, true
	}
	for _, alias := range symnorm.Aliases(symbol, mkt) {
		if p, ok := m[alias]; ok {
			return p, true
		}
	}
	return pickMLPred{}, false
}

func (s *Service) pickP4LoadMLPredictionsWithMetaErr(ctx context.Context, mkt, tradeDate string, symbols []string, meta pickMLEvalMeta) (map[string]pickMLPred, pickMLEvalMeta, error) {
	out := map[string]pickMLPred{}
	if s == nil || s.db == nil {
		return out, meta, nil
	}
	if len(symbols) == 0 {
		return out, meta, nil
	}
	querySyms := expandPickSymbolAliases(mkt, symbols)
	if len(querySyms) == 0 {
		return out, meta, nil
	}
	args := make([]any, 0, len(querySyms)+3)
	args = append(args, mkt)
	whereDate := ""
	if tradeDate != "" {
		whereDate = " AND trade_date <= ? AND trade_date >= ?"
		args = append(args, tradeDate, shiftDate(tradeDate, -14))
	}
	for _, sym := range querySyms {
		args = append(args, sym)
	}
	query := `
SELECT symbol, trade_date, IFNULL(model_version,''), ridge_score, lgbm_score, ensemble_score,
       pred_excess_pct, calibrated_prob, IFNULL(calibration_method,''), IFNULL(psi_status,'ok'),
       pred_uncertainty, pred_ci_low, pred_ci_high
FROM algo_ml_prediction
WHERE market = ? AND horizon = 5` + whereDate + ` AND symbol IN (` + inPlaceholders(len(querySyms)) + `)
ORDER BY trade_date DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	withIntervals := err == nil
	if err == nil {
		if cols, colsErr := rows.Columns(); colsErr == nil && len(cols) < 13 {
			_ = rows.Close()
			withIntervals = false
			err = sql.ErrNoRows
		}
	}
	if err != nil {
		legacyQuery := strings.ReplaceAll(query, ",\n       pred_uncertainty, pred_ci_low, pred_ci_high", "")
		rows, err = s.db.QueryContext(ctx, legacyQuery, args...)
	}
	if err != nil {
		if isMissingPickTableErr(err) {
			return out, meta, nil
		}
		return out, meta, err
	}
	defer rows.Close()
	for rows.Next() {
		var sym, td, ver, calMethod, psiSt string
		var ridge, lgbm, predEx, calProb, uncertainty, ciLow, ciHigh sql.NullFloat64
		var ens float64
		var scanErr error
		if withIntervals {
			scanErr = rows.Scan(&sym, &td, &ver, &ridge, &lgbm, &ens, &predEx, &calProb, &calMethod, &psiSt, &uncertainty, &ciLow, &ciHigh)
		} else {
			scanErr = rows.Scan(&sym, &td, &ver, &ridge, &lgbm, &ens, &predEx, &calProb, &calMethod, &psiSt)
		}
		if scanErr != nil {
			continue
		}
		key := pickSymbolKey(mkt, sym)
		if _, exists := out[key]; exists {
			continue
		}
		out[key] = pickMLPred{
			TradeDate:         td,
			ModelVersion:      ver,
			RidgeScore:        ridge.Float64,
			HasRidge:          ridge.Valid,
			LGBMScore:         lgbm.Float64,
			HasLGBM:           lgbm.Valid,
			EnsembleScore:     ens,
			PredExcessPct:     predEx.Float64,
			HasPredExcess:     predEx.Valid,
			CalibratedProb:    calProb.Float64,
			HasCalibratedProb: calProb.Valid,
			CalibrationMethod: calMethod,
			PSIStatus:         psiSt,
			PredUncertainty:   uncertainty.Float64, HasUncertainty: uncertainty.Valid && uncertainty.Float64 >= 0 && !math.IsNaN(uncertainty.Float64) && !math.IsInf(uncertainty.Float64, 0),
			PredCILow: ciLow.Float64, HasCILow: ciLow.Valid, PredCIHigh: ciHigh.Float64, HasCIHigh: ciHigh.Valid,
		}
	}
	if err := rows.Err(); err != nil {
		return out, meta, err
	}
	// Load the latest 10-day ensemble prediction independently; missing/old schemas fail closed.
	args10 := make([]any, 0, len(querySyms)+3)
	args10 = append(args10, mkt)
	where10 := ""
	if tradeDate != "" {
		where10 = " AND trade_date <= ? AND trade_date >= ?"
		args10 = append(args10, tradeDate, shiftDate(tradeDate, -14))
	}
	for _, sym := range querySyms {
		args10 = append(args10, sym)
	}
	rows10, err10 := s.db.QueryContext(ctx, `SELECT symbol, ensemble_score, pred_excess_pct FROM algo_ml_prediction WHERE market = ? AND horizon = 10`+where10+` AND symbol IN (`+inPlaceholders(len(querySyms))+`) ORDER BY trade_date DESC`, args10...)
	if err10 == nil {
		defer rows10.Close()
		for rows10.Next() {
			var sym string
			var score float64
			var excess sql.NullFloat64
			if rows10.Scan(&sym, &score, &excess) == nil {
				key := pickSymbolKey(mkt, sym)
				if p, ok := out[key]; ok && !p.Has10d {
					p.EnsembleScore10d = score
					p.Has10d = true
					p.PredExcess10d = excess.Float64
					p.HasPredExcess10d = excess.Valid
					p.Resonance = (p.EnsembleScore >= 60 && score >= 60) || (p.HasPredExcess && excess.Valid && p.PredExcessPct > 0 && excess.Float64 > 0)
					out[key] = p
				}
			}
		}
	}
	return out, meta, nil
}

func (s *Service) loadPickMLEvalMeta(ctx context.Context, mkt, tradeDate string) pickMLEvalMeta {
	meta := pickMLEvalMeta{Horizon: 5, PSIStatus: "ok"}
	effDate := strings.TrimSpace(tradeDate)
	if effDate == "" {
		effDate = strings.TrimSpace(pickMarketToday(mkt))
	}
	if _, err := time.Parse(pickAsOfLayout, effDate); err != nil {
		meta.GateReason = "非法交易日期，ML门控拒绝"
		return meta
	}
	if s == nil || s.db == nil {
		meta.GateReason = "数据库不可用，ML门控拒绝"
		return meta
	}

	var asOf, psiStatus, gateReason, modelVersion, universeVersion, costVersion sql.NullString
	var gateInt, pitVerified sql.NullInt64
	var dsr, icMean, coverage sql.NullFloat64
	query := `
SELECT as_of, IFNULL(psi_status,'ok'), IFNULL(gate_passed,0), IFNULL(gate_reason,''), IFNULL(dsr,0), IFNULL(rank_ic_mean,0),
       IFNULL(pit_verified,0), IFNULL(coverage_ratio,0), IFNULL(universe_version,''), IFNULL(cost_model_version,''), IFNULL(model_version,'')
FROM algo_ml_model_eval
WHERE market = ? AND horizon = 5 AND model_name = 'ensemble' AND as_of <= ?
ORDER BY as_of DESC LIMIT 1`
	err := s.db.QueryRowContext(ctx, query, mkt, effDate).Scan(&asOf, &psiStatus, &gateInt, &gateReason, &dsr, &icMean, &pitVerified, &coverage, &universeVersion, &costVersion, &modelVersion)
	if err != nil { // 老 schema 或兼容旧 connector：回退原六列
		err = s.db.QueryRowContext(ctx, `
SELECT as_of, IFNULL(psi_status,'ok'), IFNULL(gate_passed,0), IFNULL(gate_reason,''), IFNULL(dsr,0), IFNULL(rank_ic_mean,0)
FROM algo_ml_model_eval
WHERE market = ? AND horizon = 5 AND model_name = 'ensemble' AND as_of <= ?
ORDER BY as_of DESC LIMIT 1`, mkt, effDate).Scan(&asOf, &psiStatus, &gateInt, &gateReason, &dsr, &icMean)
	}
	if err == nil {
		meta.EvalPresent = true
		meta.AsOf = strings.TrimSpace(asOf.String)
		meta.PSIStatus = strings.TrimSpace(psiStatus.String)
		meta.GateReason = strings.TrimSpace(gateReason.String)
		meta.DSR = dsr.Float64
		meta.RankICMean = icMean.Float64
		meta.PITVerified = pitVerified.Valid && pitVerified.Int64 == 1
		meta.CoverageRatio = coverage.Float64
		meta.UniverseVersion = universeVersion.String
		meta.CostModelVersion = costVersion.String
		meta.ModelVersion = modelVersion.String
		// Fail-closed: 模型门控必须通过、PSI 未严重漂移、且评估日期不过度陈旧
		stale := meta.AsOf == "" || meta.AsOf < shiftDate(effDate, -21)
		meta.GatePassed = gateInt.Int64 == 1 && !strings.EqualFold(meta.PSIStatus, "drift") && !stale && (!pitVerified.Valid || pitVerified.Int64 == 1)
		switch {
		case pitVerified.Valid && pitVerified.Int64 != 1:
			meta.GateReason = "评估未通过点时验证，ML门控拒绝"
		case stale:
			meta.GateReason = "模型评估缺失或已过期，ML门控拒绝"
		case strings.EqualFold(meta.PSIStatus, "drift"):
			meta.GateReason = "PSI严重漂移，ML门控拒绝"
		case gateInt.Int64 != 1:
			if meta.GateReason == "" {
				meta.GateReason = "模型评估门控未通过"
			}
		}
	} else {
		if err == sql.ErrNoRows {
			meta.GateReason = "无不晚于决策日期的模型评估，ML门控拒绝"
		} else {
			meta.GateReason = "模型评估查询失败，ML门控拒绝"
		}
	}

	return meta
}

func (s *Service) loadTopMLSymbols(ctx context.Context, mkt, tradeDate string, limit int) []market.Candidate {
	if s == nil || s.db == nil || limit <= 0 {
		return nil
	}
	query := `SELECT ranked.symbol, IFNULL(h.name, '') FROM (
  SELECT p.symbol, p.trade_date, p.ensemble_score, ROW_NUMBER() OVER (PARTITION BY p.symbol ORDER BY p.trade_date DESC) AS rn
  FROM algo_ml_prediction p WHERE p.market = ? AND p.horizon = 5`
	args := []any{mkt}
	if tradeDate != "" {
		query += ` AND p.trade_date <= ? AND p.trade_date >= ?`
		args = append(args, tradeDate, shiftDate(tradeDate, -14))
	}
	query += ` AND p.symbol NOT LIKE '^%'
) ranked LEFT JOIN market_heat_snapshot h ON h.market = ? AND h.symbol = ranked.symbol`
	args = append(args, mkt)
	if tradeDate != "" {
		query += ` AND h.trade_date = ?`
		args = append(args, tradeDate)
	} else {
		query += " AND h.trade_date = (SELECT MAX(h2.trade_date) FROM market_heat_snapshot h2 WHERE h2.market = ? AND h2.symbol = ranked.symbol)"
		args = append(args, mkt)
	}
	query += ` WHERE ranked.rn = 1 AND UPPER(IFNULL(h.name,'')) NOT LIKE '%ST%' ORDER BY ranked.ensemble_score DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []market.Candidate{}
	for rows.Next() {
		var sym, name string
		if rows.Scan(&sym, &name) == nil && strings.TrimSpace(sym) != "" && !market.IsIndexSymbol(sym, "") {
			if strings.TrimSpace(name) == "" {
				name = sym
			}
			out = append(out, market.Candidate{Symbol: sym, Name: name, Market: mkt})
		}
	}
	return out
}

func (s *Service) loadPickAIABStateAsOf(ctx context.Context, mkt, tradeDate string) aiABState {
	st := aiABState{}
	if s == nil || s.db == nil {
		return st
	}
	var delta, tstat sql.NullFloat64
	var picks, degraded sql.NullInt64
	var reason sql.NullString
	effDate := strings.TrimSpace(tradeDate)
	if effDate == "" {
		effDate = strings.TrimSpace(pickMarketToday(mkt))
	}
	if _, err := time.Parse(pickAsOfLayout, effDate); err != nil {
		return st
	}
	err := s.db.QueryRowContext(ctx, `
SELECT IFNULL(ai_degraded,0), IFNULL(delta_alpha,0), IFNULL(t_stat,0), IFNULL(sample_picks,0), IFNULL(degrade_reason,'')
FROM algo_ai_ab_attribution
WHERE market = ? AND horizon = 5 AND as_of <= ?
ORDER BY as_of DESC LIMIT 1`, mkt, effDate).Scan(&degraded, &delta, &tstat, &picks, &reason)
	if err != nil {
		return st
	}
	st.Degraded = degraded.Int64 == 1
	st.DeltaAlpha = delta.Float64
	st.TStat = tstat.Float64
	st.SamplePicks = int(picks.Int64)
	st.Reason = strings.TrimSpace(reason.String)
	return st
}

func (s *Service) loadPickRolloutConfig(ctx context.Context, mkt, module string) pickRolloutConfig {
	cfg := pickRolloutConfig{Mode: "active"}
	if s == nil || s.db == nil {
		return cfg
	}
	var mode sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT mode FROM algo_feature_rollout_config WHERE market = ? AND module = ? LIMIT 1`, mkt, module).Scan(&mode)
	if err == nil {
		switch strings.ToLower(strings.TrimSpace(mode.String)) {
		case "legacy", "shadow", "active":
			cfg.Mode = strings.ToLower(strings.TrimSpace(mode.String))
		}
	}
	return cfg
}

func pickP5BlendScoreWithML(mkt, regime string, rule float64, pred pickMLPred, rankIC float64, gate bool) (float64, float64, bool) {
	score, weight, used := blendPickScoreWithMLV3(mkt, regime, rule, pred.EnsembleScore, pred.EnsembleScore10d, rankIC, pred.CalibratedProb, pred.Has10d, pred.Resonance, gate)
	if !used {
		return score, weight, used
	}
	if pred.HasUncertainty {
		weight *= math.Max(0.4, math.Min(1.0, 1.0-0.35*pred.PredUncertainty))
		weight = math.Round(weight*10000) / 10000
		target := pred.EnsembleScore
		if pred.Has10d && pred.EnsembleScore10d > 0 && pred.EnsembleScore10d <= 100 {
			w5 := 0.60
			switch strings.ToUpper(strings.TrimSpace(mkt)) {
			case "US":
				w5 = 0.62
			case "HK":
				w5 = 0.58
			}
			switch strings.ToLower(strings.TrimSpace(regime)) {
			case "low_vol_trend":
				w5 = math.Min(0.78, w5+0.12)
			case "high_vol_chop":
				w5 = 0.52
			case "bear":
				w5 = 0.58
			}
			target = w5*pred.EnsembleScore + (1-w5)*pred.EnsembleScore10d
			if pred.Resonance {
				target = math.Min(100, target+2)
			}
		}
		score = math.Round(((1-weight)*rule+weight*target)*100) / 100
	}
	if pred.HasCILow && pred.PredCILow > 0 {
		score = math.Min(100, score+1.5)
	}
	return score, weight, used
}

func blendPickScoreWithMLV2(rule, ml5, ml10, rankIC, calibrated float64, has10, resonance, gate bool) (float64, float64, bool) {
	if !gate || ml5 <= 0 || math.IsNaN(ml5) || math.IsInf(ml5, 0) {
		return rule, 0, false
	}
	ic := math.Max(0, math.Min(1, rankIC/0.12))
	prob := math.Max(0, math.Min(1, calibrated))
	w := 0.20 + 0.12*ic + 0.06*math.Max(0, math.Min(1, (prob-0.5)*2))
	if resonance && has10 {
		w += 0.04
	}
	w = math.Max(0.20, math.Min(0.42, w))
	w = math.Round(w*10000) / 10000
	target := ml5
	if has10 && ml10 > 0 && !math.IsNaN(ml10) && !math.IsInf(ml10, 0) {
		target = 0.65*ml5 + 0.35*ml10
	}
	if resonance {
		target = math.Min(100, target+2)
	}
	return math.Round(((1-w)*rule+w*target)*100) / 100, w, true
}

// blendPickScoreWithMLV3 adjusts horizon and ML influence by market regime.
// Invalid or gated predictions always leave the rule score untouched.
func blendPickScoreWithMLV3(mkt, regime string, rule, ml5, ml10, rankIC, calibrated float64, has10, resonance, gate bool) (float64, float64, bool) {
	if !gate || ml5 <= 0 || ml5 > 100 || math.IsNaN(ml5) || math.IsInf(ml5, 0) || math.IsNaN(rankIC) || math.IsInf(rankIC, 0) || math.IsNaN(calibrated) || math.IsInf(calibrated, 0) {
		return rule, 0, false
	}
	weight5 := 0.65
	maxBlend := 0.42
	switch strings.ToUpper(strings.TrimSpace(mkt)) {
	case "US":
		weight5 = 0.62
	case "HK":
		weight5 = 0.58
	case "CN":
		weight5 = 0.60
	}
	switch strings.ToLower(strings.TrimSpace(regime)) {
	case "low_vol_trend":
		weight5 = math.Min(0.78, weight5+0.12)
	case "high_vol_chop":
		weight5 = 0.52
		maxBlend = 0.32
	case "bear":
		weight5 = 0.58
		maxBlend = 0.34
	case "neutral":
	}
	w := 0.20 + 0.12*math.Max(0, math.Min(1, rankIC/0.12)) + 0.06*math.Max(0, math.Min(1, (calibrated-0.5)*2))
	valid10 := has10 && ml10 > 0 && ml10 <= 100 && !math.IsNaN(ml10) && !math.IsInf(ml10, 0)
	if resonance && valid10 {
		w += 0.04
	}
	w = math.Round(math.Max(0.20, math.Min(maxBlend, w))*10000) / 10000
	target := ml5
	if valid10 {
		target = weight5*ml5 + (1-weight5)*ml10
	}
	if resonance && valid10 {
		target = math.Min(100, target+2)
	}
	return math.Round(((1-w)*rule+w*target)*100) / 100, w, true
}
