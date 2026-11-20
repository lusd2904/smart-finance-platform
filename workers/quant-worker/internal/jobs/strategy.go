package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/internaljobs"
)

// LocalFactorStrategy evaluates auto-trade signals natively in Go using
// klineread + quantfactor.EvaluateSymbol + active weights from algo_model_versions,
// removing the hard dependency on the deprecated Python STRATEGY_EVAL_URL bridge.
type LocalFactorStrategy struct {
	DB     *sql.DB
	Reader *klineread.Reader
}

func (s *LocalFactorStrategy) Evaluate(ctx context.Context, profile string, userID int, targets []Target) ([]StrategySignal, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	if s == nil || s.Reader == nil {
		return nil, fmt.Errorf("local factor strategy reader is not configured")
	}
	profile = quantfactor.NormalizeProfile(profile)
	profileCfg := loadStrategyProfileConfig(ctx, s.DB, profile, userID)

	byMarket := map[string][]string{}
	seenByMkt := map[string]map[string]struct{}{}
	for _, t := range targets {
		sym := strings.ToUpper(strings.TrimSpace(t.Symbol))
		if sym == "" {
			continue
		}
		mkt := strings.ToUpper(strings.TrimSpace(t.Market))
		if mkt == "" {
			mkt = "US"
		}
		if seenByMkt[mkt] == nil {
			seenByMkt[mkt] = map[string]struct{}{}
		}
		if _, ok := seenByMkt[mkt][sym]; !ok {
			seenByMkt[mkt][sym] = struct{}{}
			byMarket[mkt] = append(byMarket[mkt], sym)
		}
	}

	klinesByMkt := map[string]map[string][]klineread.ValueBar{}
	modelWeightsByMkt := map[string]map[string]float64{}
	for mkt, syms := range byMarket {
		fetched, err := s.Reader.QueryDailyManyValues(ctx, mkt, syms, "-1y", 320)
		if err != nil {
			return nil, fmt.Errorf("query klines for %s: %w", mkt, err)
		}
		klinesByMkt[mkt] = fetched
		modelWeightsByMkt[mkt] = resolveAlgoMarketWeights(ctx, s.DB, mkt)
	}

	signals := make([]StrategySignal, 0, len(targets))
	for _, t := range targets {
		sym := strings.ToUpper(strings.TrimSpace(t.Symbol))
		if sym == "" {
			continue
		}
		mkt := strings.ToUpper(strings.TrimSpace(t.Market))
		if mkt == "" {
			mkt = "US"
		}
		evalCfg := mergeEvalConfigWithWeights(profileCfg, modelWeightsByMkt[mkt])
		bars := toQuantFactorBars(klinesByMkt[mkt][sym])
		res := quantfactor.EvaluateSymbol(sym, mkt, profile, bars, evalCfg)
		price := res.Metrics.Get("latestClose", 0)
		if res.Price != nil && *res.Price > 0 {
			price = *res.Price
		}
		signals = append(signals, StrategySignal{
			Symbol:     res.Symbol,
			Market:     mkt,
			Signal:     strings.ToUpper(res.Signal),
			Score:      res.Score,
			Confidence: res.Confidence,
			Reason:     res.Reason,
			Price:      price,
		})
	}
	return signals, nil
}

func toQuantFactorBars(bars []klineread.ValueBar) []quantfactor.Bar {
	out := make([]quantfactor.Bar, len(bars))
	for i, b := range bars {
		out[i] = quantfactor.Bar{
			Date:   b.Date,
			Open:   b.Open,
			High:   b.High,
			Low:    b.Low,
			Close:  b.Close,
			Volume: b.Volume,
		}
	}
	return out
}

func loadStrategyProfileConfig(ctx context.Context, db *sql.DB, profile string, userID int) map[string]any {
	if db == nil {
		return map[string]any{}
	}
	var raw sql.NullString
	if userID > 0 {
		_ = db.QueryRowContext(ctx, `
SELECT config_json FROM plat_strategy_profile_user
WHERE user_id = ? AND profile_code = ?`, userID, profile).Scan(&raw)
	}
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		_ = db.QueryRowContext(ctx, `
SELECT config_json FROM plat_strategy_profile WHERE profile_code = ?`, profile).Scan(&raw)
	}
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return map[string]any{}
	}
	var cfg map[string]any
	if json.Unmarshal([]byte(raw.String), &cfg) != nil || cfg == nil {
		return map[string]any{}
	}
	return cfg
}

func resolveAlgoMarketWeights(ctx context.Context, db *sql.DB, market string) map[string]float64 {
	if db != nil {
		var raw []byte
		err := db.QueryRowContext(ctx, `
SELECT params FROM algo_model_versions
WHERE learner='pick_weights' AND market=? AND active=1
ORDER BY id DESC LIMIT 1`, market).Scan(&raw)
		if err == nil && len(raw) > 0 {
			var parsed struct {
				Weights map[string]float64 `json:"weights"`
			}
			if json.Unmarshal(raw, &parsed) == nil && len(parsed.Weights) > 0 {
				return quantfactor.NormalizeWeights(parsed.Weights)
			}
		}
	}
	return quantfactor.MarketWeights(market)
}

func mergeEvalConfigWithWeights(base map[string]any, learned map[string]float64) map[string]any {
	out := make(map[string]any, len(base)+1)
	for k, v := range base {
		out[k] = v
	}
	if len(learned) == 0 {
		return out
	}
	if _, hasCustom := out["weights"]; hasCustom {
		return out
	}
	wMap := make(map[string]any, len(learned))
	for k, v := range learned {
		wMap[k] = v
	}
	out["weights"] = wMap
	return out
}

// InternalJobsStrategy evaluates auto-trade signals via Go sfp-backend /internal/jobs/run.
// Kept for backwards compatibility in tests; production uses LocalFactorStrategy.
type InternalJobsStrategy struct {
	Client *internaljobs.Client
}

func (p *InternalJobsStrategy) Evaluate(ctx context.Context, profile string, userID int, targets []Target) ([]StrategySignal, error) {
	if p == nil || p.Client == nil {
		return nil, fmt.Errorf("strategy evaluate client is not configured")
	}
	symbols := make([]map[string]string, 0, len(targets))
	for _, t := range targets {
		symbols = append(symbols, map[string]string{"symbol": t.Symbol, "market": t.Market})
	}
	out, err := p.Client.Run(ctx, "strategy_evaluate", map[string]interface{}{
		"profile": profile,
		"userId":  userID,
		"symbols": symbols,
	})
	if err != nil {
		return nil, err
	}
	raw := out["result"]
	if raw == nil {
		raw = out["signals"]
	}
	result, _ := raw.(map[string]interface{})
	var list []interface{}
	if result != nil {
		list, _ = result["signals"].([]interface{})
	}
	if list == nil {
		if direct, ok := out["signals"].([]interface{}); ok {
			list = direct
		}
	}
	signals := make([]StrategySignal, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		sig := StrategySignal{
			Symbol:     strings.TrimSpace(fmt.Sprint(m["symbol"])),
			Market:     strings.ToUpper(strings.TrimSpace(fmt.Sprint(m["market"]))),
			Signal:     strings.ToUpper(strings.TrimSpace(fmt.Sprint(m["signal"]))),
			Score:      asFloat(m["score"]),
			Confidence: int(asFloat(m["confidence"])),
			Reason:     fmt.Sprint(m["reason"]),
			Price:      asFloat(m["price"]),
		}
		if sig.Market == "" || sig.Market == "<NIL>" {
			sig.Market = "US"
		}
		if sig.Reason == "<nil>" {
			sig.Reason = ""
		}
		signals = append(signals, sig)
	}
	return signals, nil
}

func asFloat(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return 0
	}
}
