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
