package jobs

import (
	"context"
	"database/sql"
	"math"
	"strings"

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
	meta := s.loadPickMLEvalMeta(ctx, mkt, tradeDate)
	if s == nil || s.db == nil {
		return out, meta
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
	// Load the latest 10-day ensemble prediction independently; missing/old schemas fail closed.
	args10 := make([]any, 0, len(symbols)+3)
	args10 = append(args10, mkt)
	where10 := ""
	if tradeDate != "" {
		where10 = " AND trade_date <= ? AND trade_date >= ?"
		args10 = append(args10, tradeDate, shiftDate(tradeDate, -14))
	}
	for _, sym := range symbols {
		args10 = append(args10, sym)
	}
	rows10, err10 := s.db.QueryContext(ctx, `SELECT symbol, ensemble_score, pred_excess_pct FROM algo_ml_prediction WHERE market = ? AND horizon = 10`+where10+` AND symbol IN (`+inPlaceholders(len(symbols))+`) ORDER BY trade_date DESC`, args10...)
	if err10 == nil {
		defer rows10.Close()
		for rows10.Next() {
			var sym string
			var score float64
			var excess sql.NullFloat64
			if rows10.Scan(&sym, &score, &excess) == nil {
				if p, ok := out[sym]; ok && !p.Has10d {
					p.EnsembleScore10d = score
					p.Has10d = true
					p.PredExcess10d = excess.Float64
					p.HasPredExcess10d = excess.Valid
					p.Resonance = (p.EnsembleScore >= 60 && score >= 60) || (p.HasPredExcess && excess.Valid && p.PredExcessPct > 0 && excess.Float64 > 0)
					out[sym] = p
				}
			}
		}
	}
	return out, meta
}

func (s *Service) loadPickMLEvalMeta(ctx context.Context, mkt, tradeDate string) pickMLEvalMeta {
	meta := pickMLEvalMeta{Horizon: 5, PSIStatus: "ok"}
	if s == nil || s.db == nil {
		return meta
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

// blendPickScoreWithML merges rule pickScore and ML ensemble score only when ML CV+DSR+PSI gate passes.
func blendPickScoreWithML(rulePickScore, mlEnsembleScore float64, gatePassed bool) (float64, bool) {
	if !gatePassed || mlEnsembleScore <= 0 || math.IsNaN(mlEnsembleScore) || math.IsInf(mlEnsembleScore, 0) {
		return rulePickScore, false
	}
	blended := 0.70*rulePickScore + 0.30*mlEnsembleScore
	return math.Round(blended*100) / 100, true
}
