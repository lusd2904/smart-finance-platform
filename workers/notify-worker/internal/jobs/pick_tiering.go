package jobs

import (
	"math"
	"os"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

func applyPickTiering(picked []map[string]interface{}, buyTh float64) {
	// Backward-compatible legacy entry point retained for existing callers/tests.
	if strings.TrimSpace(os.Getenv("SFP_PICK_TIERING")) == "0" || len(picked) == 0 {
		return
	}
	if buyTh <= 0 {
		buyTh = market.BuyScoreThreshold
	}
	watchTh := math.Min(market.WatchScoreThreshold, buyTh)
	idx := []int{}
	for i, row := range picked {
		if stringFrom(row["source"]) == "ai" && stringFrom(row["stance"]) == "偏空" {
			continue
		}
		if boolFrom(row["sentimentBlocked"], false) || debateDowngraded(row) || stringFrom(row["recommendation"]) == "回避" {
			continue
		}
		if stringFrom(row["recommendation"]) == "观望" && (stringFrom(row["source"]) == "ai" || floatFrom(row["pickScore"]) >= buyTh) {
			continue
		}
		idx = append(idx, i)
	}
	sort.SliceStable(idx, func(a, b int) bool {
		return floatFrom(picked[idx[a]]["pickScore"]) > floatFrom(picked[idx[b]]["pickScore"])
	})
	n := len(idx)
	if n == 0 {
		return
	}
	top := int(math.Max(1, math.Round(float64(n)*.10)))
	bottom := int(math.Round(float64(n) * .20))
	for rank, i := range idx {
		row := picked[i]
		score := floatFrom(row["pickScore"])
		reco, stance := "关注", "偏多"
		switch {
		case rank < top && score >= buyTh:
			reco, stance = "买入", "偏多"
		case (n >= 5 && rank >= n-bottom) || score < watchTh:
			reco, stance = "观望", "中性"
		}
		row["recommendation"], row["stance"] = reco, stance
		op := stringFrom(row["operationAdvice"])
		if op == "" || op == "买入" || op == "关注" || op == "观望" {
			row["operationAdvice"] = reco
		}
	}
}

func applyPickTieringWithRegime(picked []map[string]interface{}, buyTh float64, regime string) {
	if strings.TrimSpace(os.Getenv("SFP_PICK_TIERING")) == "0" || len(picked) == 0 {
		return
	}
	if buyTh <= 0 {
		buyTh = market.BuyScoreThreshold
	}
	watchTh := math.Min(market.WatchScoreThreshold, buyTh)
	var idx []int
	for i, row := range picked {
		if stringFrom(row["source"]) == "ai" && stringFrom(row["stance"]) == "偏空" {
			continue
		}
		if boolFrom(row["sentimentBlocked"], false) || debateDowngraded(row) || stringFrom(row["recommendation"]) == "回避" {
			continue
		}
		if stringFrom(row["recommendation"]) == "观望" && stringFrom(row["source"]) == "ai" {
			continue
		}
		idx = append(idx, i)
	}
	sort.SliceStable(idx, func(a, b int) bool {
		return floatFrom(picked[idx[a]]["pickScore"]) > floatFrom(picked[idx[b]]["pickScore"])
	})
	n := len(idx)
	if n == 0 {
		return
	}
	var limit int
	switch strings.ToLower(strings.TrimSpace(regime)) {
	case "bull":
		limit = min(4, int(math.Ceil(float64(n)*0.40)))
	case "high_vol":
		limit = 1
		buyTh += 10
	case "bear":
		limit = 1
		buyTh += 5
	default:
		limit = min(2, int(math.Ceil(float64(n)*0.25)))
	}
	buys := 0
	topScore := floatFrom(picked[idx[0]]["pickScore"])
	bottom := int(math.Ceil(float64(n) * 0.20))
	for rank, i := range idx {
		row := picked[i]
		score := floatFrom(row["pickScore"])
		reco, stance := "关注", "偏多"
		if score < watchTh || (rank >= n-bottom && topScore-score >= 12 && score < buyTh) {
			reco, stance = "观望", "中性"
		} else if score >= buyTh && buys < limit {
			reco, stance = "买入", "偏多"
			buys++
		}
		row["recommendation"], row["stance"] = reco, stance
		if op := stringFrom(row["operationAdvice"]); op == "" || op == "买入" || op == "关注" || op == "观望" {
			row["operationAdvice"] = reco
		}
	}
}

func debateDowngraded(row map[string]interface{}) bool {
	m, _ := row["metrics"].(map[string]interface{})
	return m != nil && boolFrom(m["debateDowngraded"], false)
}

func floatFrom(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case *float64:
		if x != nil {
			return *x
		}
	}
	return 0
}
