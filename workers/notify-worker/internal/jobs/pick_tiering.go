package jobs

// 2026-11-01 选股评级按分位数分层：入选列表里按 pickScore 排序，
// 前 10%（且 pickScore >= buyTh）→ 买入/偏多，后 20% → 观望/中性，其余 → 关注/偏多。
// 弱市允许 0 只买入；「回避」（SELL 信号或 AI 判断偏空）与 AI 明确的「观望」保持不变。SFP_PICK_TIERING=0 关闭。

import (
	"math"
	"os"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

func applyPickTiering(picked []map[string]interface{}, buyTh float64) {
	if strings.TrimSpace(os.Getenv("SFP_PICK_TIERING")) == "0" || len(picked) == 0 {
		return
	}
	if buyTh <= 0 {
		buyTh = market.BuyScoreThreshold
	}
	watchTh := math.Min(market.WatchScoreThreshold, buyTh)
	var idx []int
	for i, row := range picked {
		if boolFrom(row["sentimentBlocked"], false) {
			continue
		}
		rec := stringFrom(row["recommendation"])
		if rec == "回避" {
			continue
		}
		// Never overwrite explicit AI "观望" (or high-score "观望") into "买入"/"关注"
		if rec == "观望" && (stringFrom(row["source"]) == "ai" || floatFrom(row["pickScore"]) >= buyTh) {
			continue
		}
		idx = append(idx, i)
	}
	n := len(idx)
	if n == 0 {
		return
	}
	sort.SliceStable(idx, func(a, b int) bool {
		return floatFrom(picked[idx[a]]["pickScore"]) > floatFrom(picked[idx[b]]["pickScore"])
	})
	top := int(math.Max(1, math.Round(float64(n)*0.10)))
	bottom := int(math.Round(float64(n) * 0.20))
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
		if op := stringFrom(row["operationAdvice"]); op == "" || op == "买入" || op == "关注" || op == "观望" {
			row["operationAdvice"] = reco
		}
	}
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
