package jobs

import (
	"context"
	"database/sql"
	"math"
	"strings"
)

type pickMLPred struct {
	TradeDate         string
	ModelVersion      string
	RidgeScore        float64
	HasRidge          bool
	LGBMScore         float64
	HasLGBM           bool
	EnsembleScore     float64
	PredExcessPct     float64
	HasPredExcess     bool
	CalibratedProb    float64
	HasCalibratedProb bool
	CalibrationMethod string
	PSIStatus         string
}

type pickMLEvalMeta struct {
	GatePassed  bool
	GateReason  string
	PSIStatus   string
	AsOf        string
	DSR         float64
	RankICMean  float64
	Horizon     int
	EvalPresent bool
}

type aiABState struct {
	Degraded    bool
	DeltaAlpha  float64
	TStat       float64
	SamplePicks int
	Reason      string
}

func (s *Service) loadPickMLPredictions(ctx context.Context, mkt, tradeDate string, symbols []string) (map[string]pickMLPred, pickMLEvalMeta) {
	out := map[string]pickMLPred{}
	meta := pickMLEvalMeta{Horizon: 5, PSIStatus: "ok"}
	if s == nil || s.db == nil {
		return out, meta
	}

	var asOf, psiStatus, gateReason sql.NullString
	var gateInt sql.NullInt64
	var dsr, icMean sql.NullFloat64
	err := s.db.QueryRowContext(ctx, `
SELECT as_of, IFNULL(psi_status,'ok'), IFNULL(gate_passed,0), IFNULL(gate_reason,''), IFNULL(dsr,0), IFNULL(rank_ic_mean,0)
FROM algo_ml_model_eval
WHERE market = ? AND horizon = 5 AND model_name = 'ensemble'
ORDER BY as_of DESC LIMIT 1`, mkt).Scan(&asOf, &psiStatus, &gateInt, &gateReason, &dsr, &icMean)
	if err == nil {
		meta.EvalPresent = true
		meta.AsOf = strings.TrimSpace(asOf.String)
		meta.PSIStatus = strings.TrimSpace(psiStatus.String)
		meta.GateReason = strings.TrimSpace(gateReason.String)
		meta.DSR = dsr.Float64
		meta.RankICMean = icMean.Float64
		// Fail-closed: 模型门控必须通过、PSI 未严重漂移、且评估日期不过度陈旧
		stale := tradeDate != "" && meta.AsOf != "" && meta.AsOf < shiftDate(tradeDate, -21)
		meta.GatePassed = gateInt.Int64 == 1 && !strings.EqualFold(meta.PSIStatus, "drift") && !stale
	}

	if len(symbols) == 0 {
		return out, meta
	}
	args := make([]any, 0, len(symbols)+3)
	args = append(args, mkt)
	whereDate := ""
	if tradeDate != "" {
		whereDate = " AND trade_date <= ? AND trade_date >= ?"
		args = append(args, tradeDate, shiftDate(tradeDate, -14))
	}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, trade_date, IFNULL(model_version,''), ridge_score, lgbm_score, ensemble_score,
       pred_excess_pct, calibrated_prob, IFNULL(calibration_method,''), IFNULL(psi_status,'ok')
FROM algo_ml_prediction
WHERE market = ? AND horizon = 5`+whereDate+` AND symbol IN (`+inPlaceholders(len(symbols))+`)
ORDER BY trade_date DESC`, args...)
	if err != nil {
		return out, meta
	}
	defer rows.Close()
	for rows.Next() {
		var sym, td, ver, calMethod, psiSt string
		var ridge, lgbm, predEx, calProb sql.NullFloat64
		var ens float64
		if err := rows.Scan(&sym, &td, &ver, &ridge, &lgbm, &ens, &predEx, &calProb, &calMethod, &psiSt); err != nil {
			continue
		}
		if _, exists := out[sym]; exists {
			continue
		}
		out[sym] = pickMLPred{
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
		}
	}
	return out, meta
}

func (s *Service) loadPickAIABState(ctx context.Context, mkt string) aiABState {
	st := aiABState{}
	if s == nil || s.db == nil {
		return st
	}
	var delta, tstat sql.NullFloat64
	var picks, degraded sql.NullInt64
	var reason sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT IFNULL(ai_degraded,0), IFNULL(delta_alpha,0), IFNULL(t_stat,0), IFNULL(sample_picks,0), IFNULL(degrade_reason,'')
FROM algo_ai_ab_attribution
WHERE market = ? AND horizon = 5
ORDER BY as_of DESC LIMIT 1`, mkt).Scan(&degraded, &delta, &tstat, &picks, &reason)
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

// blendPickScoreWithML merges rule pickScore and ML ensemble score only when ML CV+DSR+PSI gate passes.
func blendPickScoreWithML(rulePickScore, mlEnsembleScore float64, gatePassed bool) (float64, bool) {
	if !gatePassed || mlEnsembleScore <= 0 || math.IsNaN(mlEnsembleScore) || math.IsInf(mlEnsembleScore, 0) {
		return rulePickScore, false
	}
	blended := 0.70*rulePickScore + 0.30*mlEnsembleScore
	return math.Round(blended*100) / 100, true
}
