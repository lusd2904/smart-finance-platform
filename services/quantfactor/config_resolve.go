package quantfactor

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strings"
)

// LoadActiveModelWeights loads active learned factor weights from algo_model_versions
// for the given market, falling back to MarketWeights(market) on missing rows or errors.
func LoadActiveModelWeights(ctx context.Context, db *sql.DB, market string) map[string]float64 {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	if db != nil {
		var raw []byte
		err := db.QueryRowContext(ctx, `
SELECT params FROM algo_model_versions
WHERE learner = 'pick_weights' AND market = ? AND active = 1
ORDER BY id DESC LIMIT 1`, mkt).Scan(&raw)
		if err == nil && len(raw) > 0 {
			var wrapped struct {
				Weights map[string]float64 `json:"weights"`
			}
			if json.Unmarshal(raw, &wrapped) == nil && len(wrapped.Weights) > 0 {
				if norm := NormalizeWeights(wrapped.Weights); len(norm) > 0 {
					return norm
				}
			}
			var direct map[string]float64
			if json.Unmarshal(raw, &direct) == nil && len(direct) > 0 {
				if norm := NormalizeWeights(direct); len(norm) > 0 {
					return norm
				}
			}
		}
	}
	return MarketWeights(mkt)
}

func hasExplicitWeightEntries(raw map[string]any) bool {
	if len(raw) == 0 {
		return false
	}
	hasValid := false
	for k, v := range raw {
		canon := k
		if mapped, ok := weightAliases[k]; ok {
			canon = mapped
		}
		if !canonicalFactorSet[canon] {
			continue
		}
		if fv, ok := floatFromProfileVal(v); ok && !math.IsNaN(fv) && !math.IsInf(fv, 0) && fv > 0 {
			hasValid = true
			break
		}
	}
	return hasValid
}

// MergeEvalConfig shallow-copies userCfg (preserving thresholds and risk overrides)
// and injects modelWeights (or MarketWeights(market)) whenever the user has not
// explicitly configured custom factor weights.
func MergeEvalConfig(profile, market string, modelWeights map[string]float64, userCfg map[string]any) map[string]any {
	out := make(map[string]any, len(userCfg)+2)
	for k, v := range userCfg {
		out[k] = v
	}
	_ = NormalizeProfile(profile)

	if nested, ok := out["weights"].(map[string]any); ok && hasExplicitWeightEntries(nested) {
		return out
	}
	if hasExplicitWeightEntries(out) {
		return out
	}

	eff := NormalizeWeights(modelWeights)
	if len(eff) == 0 {
		eff = MarketWeights(market)
	}
	if len(eff) == 0 {
		return out
	}
	wMap := make(map[string]any, len(eff))
	for k, v := range eff {
		wMap[k] = v
	}
	out["weights"] = wMap
	return out
}

// LoadFactorQCStates reads the latest 5-day horizon QC evaluation statuses per factor key.
// Degrades gracefully (nil, nil) when the DB is nil or P5 columns have not yet been migrated.
func LoadFactorQCStates(ctx context.Context, db *sql.DB, market string) ([]FactorQCState, error) {
	if db == nil {
		return nil, nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	rows, err := db.QueryContext(ctx, `
SELECT factor_key, horizon, IFNULL(ic_mean, 0), IFNULL(rolling_ic_mean, IFNULL(ic_mean, 0)),
       fail_streak, IFNULL(qc_status, 'active'), weight_mult, IFNULL(status_reason, ''), IFNULL(payload_json, '')
FROM quant_factor_qc
WHERE market = ? AND horizon = 5`, mkt)
	if err != nil {
		return loadFactorQCLegacy(ctx, db, mkt), nil
	}
	defer rows.Close()
	var out []FactorQCState
	for rows.Next() {
		var st FactorQCState
		var payloadRaw string
		if rows.Scan(&st.FactorKey, &st.Horizon, &st.ICMean, &st.RollingICMean,
			&st.FailStreak, &st.QCStatus, &st.WeightMult, &st.Reason, &payloadRaw) != nil {
			continue
		}
		parsePayloadQCState(payloadRaw, &st)
		out = append(out, st)
	}
	return out, rows.Err()
}

func loadFactorQCLegacy(ctx context.Context, db *sql.DB, mkt string) []FactorQCState {
	rows, err := db.QueryContext(ctx, `
SELECT factor_key, horizon, IFNULL(ic_mean, 0), IFNULL(payload_json, '')
FROM quant_factor_qc
WHERE market = ? AND horizon = 5`, mkt)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []FactorQCState
	for rows.Next() {
		var fk, payloadRaw string
		var h int
		var ic float64
		if rows.Scan(&fk, &h, &ic, &payloadRaw) != nil {
			continue
		}
		st := FactorQCState{FactorKey: fk, Horizon: h, ICMean: ic, RollingICMean: ic, QCStatus: QCStatusActive, WeightMult: 1.0}
		parsePayloadQCState(payloadRaw, &st)
		out = append(out, st)
	}
	return out
}

func parsePayloadQCState(raw string, st *FactorQCState) {
	if raw == "" || st == nil {
		return
	}
	var payload struct {
		TStat  *float64 `json:"tStat"`
		Status string   `json:"qcStatus"`
		Mult   *float64 `json:"weightMult"`
		Reason string   `json:"statusReason"`
	}
	if json.Unmarshal([]byte(raw), &payload) != nil {
		return
	}
	if payload.TStat != nil {
		st.TStat = *payload.TStat
	}
	if st.QCStatus == "" && payload.Status != "" {
		st.QCStatus = payload.Status
	}
	if st.WeightMult <= 0 && payload.Mult != nil {
		st.WeightMult = *payload.Mult
	}
	if st.Reason == "" && payload.Reason != "" {
		st.Reason = payload.Reason
	}
}

// LoadEffectiveWeightsWithQC resolves market multi-source weights (blending any active learned technical weights
// when baseWeights is nil) and applies QC automatic pruning / decay multipliers.
func LoadEffectiveWeightsWithQC(ctx context.Context, db *sql.DB, market string, baseWeights map[string]float64) (map[string]float64, []string) {
	base := baseWeights
	if len(base) == 0 {
		base = DefaultMultiSourceWeights(market)
		if db != nil {
			learned := LoadActiveModelWeights(ctx, db, market)
			if len(learned) > 0 {
				// Blend learned 8-family weights inside the ~0.68 technical allocation, keeping P5 multi-source shares.
				merged := copyFloatMap(base)
				techShare := 0.0
				for k := range canonicalFactorSet {
					techShare += merged[k]
				}
				if techShare <= 0 {
					techShare = 0.68
				}
				for k := range canonicalFactorSet {
					merged[k] = learned[k] * techShare
				}
				base = NormalizeAllWeights(merged)
			}
		}
	} else {
		base = NormalizeAllWeights(base)
	}
	states, err := LoadFactorQCStates(ctx, db, market)
	if err != nil || len(states) == 0 {
		return base, nil
	}
	return ApplyQCDynamicWeights(base, states)
}
