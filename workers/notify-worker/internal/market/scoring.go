package market

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

const (
	CandidateCap        = 80
	PicksPerMarket      = 10
	AIPerMarket         = 10
	BuyScoreThreshold   = 62.0
	WatchScoreThreshold = 58.0
)

var SentimentField = map[string]string{
	"US": "usScore",
	"HK": "hkScore",
	"CN": "aScore",
}

type Candidate struct {
	Symbol   string
	Name     string
	Market   string
	Category string
}

func ClampScore(value *float64, defaultVal float64) float64 {
	if value == nil {
		return defaultVal
	}
	if *value < 0 {
		return 0
	}
	if *value > 100 {
		return 100
	}
	return *value
}

func NormalizeSentiment(raw *float64) float64 {
	if raw == nil {
		return 50
	}
	normalized := (*raw + 10) * 5
	return ClampScore(&normalized, 50)
}

func IsIndexSymbol(symbol, category string) bool {
	code := strings.TrimSpace(symbol)
	if code == "" {
		return true
	}
	if strings.EqualFold(category, "index") {
		return true
	}
	return strings.HasPrefix(code, "^")
}

func MergeCandidates(top50, featured []Candidate, cap int) []Candidate {
	if cap <= 0 {
		cap = CandidateCap
	}
	seen := map[string]bool{}
	out := []Candidate{}
	rows := make([]Candidate, 0, len(top50)+len(featured))
	rows = append(rows, top50...)
	rows = append(rows, featured...)
	for _, row := range rows {
		symbol := strings.TrimSpace(row.Symbol)
		mkt := strings.ToUpper(strings.TrimSpace(row.Market))
		if mkt == "" {
			mkt = "US"
		}
		if IsIndexSymbol(symbol, row.Category) || (mkt != "US" && mkt != "HK" && mkt != "CN") {
			continue
		}
		key := strings.ToUpper(symbol) + "|" + mkt
		if seen[key] {
			continue
		}
		seen[key] = true
		name := strings.TrimSpace(row.Name)
		if name == "" {
			name = symbol
		}
		out = append(out, Candidate{Symbol: symbol, Name: name, Market: mkt, Category: row.Category})
		if len(out) >= cap {
			break
		}
	}
	return out
}

// NormalizeSymbolSentiment maps algo_symbol_sentiment score (-100..100) to 0..100.
func NormalizeSymbolSentiment(raw *float64) float64 {
	if raw == nil {
		return 50
	}
	normalized := (*raw + 100) / 2
	return ClampScore(&normalized, 50)
}

// ExposureScale maps market heat + index into a 0.55..1.0 risk scale.
// Missing heat → 1.0 (no gate). Used to tighten 买入 thresholds, not to add a constant to every stock.
func ExposureScale(heatScore, indexChange *float64, indexOpen bool) float64 {
	if !indexOpen || heatScore == nil {
		return 1.0
	}
	heat := ClampScore(heatScore, 50)
	idx := 50.0
	if indexChange != nil {
		idxValue := 50 + *indexChange*8
		idx = ClampScore(&idxValue, 50)
	}
	avg := 0.6*heat + 0.4*idx
	s := (avg - 20) / 50
	if s < 0.55 {
		s = 0.55
	}
	if s > 1 {
		s = 1
	}
	return s
}

// BuyThresholdForExposure raises the 买入 bar when market risk scale is weak.
func BuyThresholdForExposure(exposure float64) float64 {
	switch {
	case exposure < 0.60:
		return BuyScoreThreshold + 6 // 68
	case exposure < 0.75:
		return BuyScoreThreshold + 3 // 65
	default:
		return BuyScoreThreshold
	}
}

// CombinePickScore ranks by factor + sentiment only (0..100 sentiment).
// heat/index must NOT be passed as additive constants — use ExposureScale / BuyThresholdForExposure.
func CombinePickScore(factorTotal *float64, sentiment01to100 *float64, indexOpen bool) float64 {
	factor := ClampScore(factorTotal, 0)
	sent := 50.0
	if sentiment01to100 != nil {
		sent = ClampScore(sentiment01to100, 50)
	}
	if !indexOpen {
		return round2(0.72*factor + 0.28*sent)
	}
	return round2(0.75*factor + 0.25*sent)
}

// CombinePickScoreLegacy kept for tests/rollback reference (market-level additive heat/idx).
func CombinePickScoreLegacy(factorTotal *float64, sentimentRaw, heatScore, indexChange *float64, indexOpen bool) float64 {
	factor := ClampScore(factorTotal, 0)
	sent := NormalizeSentiment(sentimentRaw)
	if !indexOpen {
		return round2(0.72*factor + 0.28*sent)
	}
	heat := ClampScore(heatScore, 50)
	idx := 50.0
	if indexChange != nil {
		idxValue := 50 + *indexChange*8
		idx = ClampScore(&idxValue, 50)
	}
	return round2(0.55*factor + 0.20*sent + 0.15*heat + 0.10*idx)
}

func RecoFromSignal(signal string, pickScore float64) (string, string) {
	return RecoFromSignalThreshold(signal, pickScore, BuyScoreThreshold)
}

func RecoFromSignalThreshold(signal string, pickScore, buyThreshold float64) (string, string) {
	sig := strings.ToUpper(strings.TrimSpace(signal))
	if sig == "" {
		sig = "HOLD"
	}
	if buyThreshold <= 0 {
		buyThreshold = BuyScoreThreshold
	}
	switch {
	case sig == "BUY" && pickScore >= buyThreshold:
		return "买入", "偏多"
	case sig == "BUY":
		return "关注", "偏多"
	case sig == "SELL":
		return "回避", "偏空"
	case pickScore >= WatchScoreThreshold:
		return "关注", "偏多"
	default:
		return "观望", "中性"
	}
}

func SelectTopPicks(rows []map[string]interface{}, perMarket int) []map[string]interface{} {
	return SelectTopPicksDiversified(rows, perMarket, 0)
}

// SelectTopPicksDiversified ranks picks per market (BUY first, then pickScore desc)
// while capping same-industry concentration at maxPerIndustry (0 = unlimited).
// If fewer than perMarket distinct-industry candidates exist, overflow picks backfill to perMarket.
func SelectTopPicksDiversified(rows []map[string]interface{}, perMarket, maxPerIndustry int) []map[string]interface{} {
	if perMarket <= 0 {
		perMarket = PicksPerMarket
	}
	buckets := map[string][]map[string]interface{}{"US": {}, "HK": {}, "CN": {}}
	for _, row := range rows {
		mkt := strings.ToUpper(stringFrom(row["market"]))
		if _, ok := buckets[mkt]; ok {
			buckets[mkt] = append(buckets[mkt], row)
		}
	}
	picked := []map[string]interface{}{}
	marketOrder := []string{"CN", "HK", "US"}
	for _, mkt := range marketOrder {
		items := buckets[mkt]
		sort.Slice(items, func(i, j int) bool {
			si := 0
			if strings.ToUpper(stringFrom(items[i]["signal"])) == "BUY" {
				si = 1
			}
			sj := 0
			if strings.ToUpper(stringFrom(items[j]["signal"])) == "BUY" {
				sj = 1
			}
			if si != sj {
				return si > sj
			}
			return floatFrom(items[i]["pickScore"]) > floatFrom(items[j]["pickScore"])
		})
		chosen := make([]map[string]interface{}, 0, perMarket)
		deferred := make([]map[string]interface{}, 0)
		indCount := map[string]int{}
		for _, item := range items {
			ind := strings.TrimSpace(stringFrom(item["industry"]))
			if maxPerIndustry > 0 && ind != "" && indCount[ind] >= maxPerIndustry {
				deferred = append(deferred, item)
				continue
			}
			if ind != "" {
				indCount[ind]++
			}
			chosen = append(chosen, item)
			if len(chosen) >= perMarket {
				break
			}
		}
		for _, item := range deferred {
			if len(chosen) >= perMarket {
				break
			}
			chosen = append(chosen, item)
		}
		for rank, item := range chosen {
			row := map[string]interface{}{}
			for k, v := range item {
				row[k] = v
			}
			row["rankNo"] = rank + 1
			row["market"] = mkt
			picked = append(picked, row)
		}
	}
	sort.Slice(picked, func(i, j int) bool {
		order := map[string]int{"CN": 0, "HK": 1, "US": 2}
		mi := order[stringFrom(picked[i]["market"])]
		mj := order[stringFrom(picked[j]["market"])]
		if mi != mj {
			return mi < mj
		}
		return intFrom(picked[i]["rankNo"]) < intFrom(picked[j]["rankNo"])
	})
	return picked
}

var (
	validAIStances = map[string]bool{"偏多": true, "偏空": true, "中性": true}
	validAIRecos   = map[string]bool{"买入": true, "关注": true, "观望": true, "回避": true}
)

func ApplyAIResult(row map[string]interface{}, parsed map[string]interface{}) {
	if parsed == nil {
		return
	}
	row["source"] = "ai"
	if v := stringFrom(parsed["stance"]); validAIStances[v] {
		row["stance"] = v
	}
	if v := stringFrom(parsed["recommendation"]); validAIRecos[v] {
		row["recommendation"] = v
	}
	if v := parsed["confidence"]; v != nil {
		row["confidence"] = clampInt(v, 0, 100)
	}
	ApplyAIResultAdvisoryOnly(row, parsed)
}

// ApplyAIResultAdvisoryOnly applies only AI narrative explanations and risk warning,
// preserving rule recommendation, stance, confidence, and source ("rule") when AI is degraded by A/B negative alpha.
func ApplyAIResultAdvisoryOnly(row map[string]interface{}, parsed map[string]interface{}) {
	if parsed == nil {
		return
	}
	if v := parsed["summary"]; v != nil && v != "" {
		row["summary"] = v
	}
	if v := parsed["indicator_review"]; v != nil && v != "" {
		row["indicatorReview"] = v
	}
	if v := parsed["sentiment_review"]; v != nil && v != "" {
		row["sentimentReview"] = v
	}
	if v := parsed["operation_advice"]; v != nil && v != "" {
		row["operationAdvice"] = v
	}
	if v := parsed["risk_warning"]; v != nil && v != "" {
		row["riskWarning"] = v
	}
}

func stringFrom(v interface{}) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func floatFrom(v interface{}) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}

func intFrom(v interface{}) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func clampInt(v interface{}, lo, hi int) int {
	n := intFrom(v)
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
