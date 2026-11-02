package jobs

// 2026-11-01 选股评级按分位数分层：入选列表里按 pickScore 排序，
// 前 10%（至少 1 只）→ 买入/偏多，后 20% → 观望/中性，其余 → 关注/偏多。
// 「回避」（SELL 信号或 AI 判断偏空）保持不变。SFP_PICK_TIERING=0 关闭。

import (
	"math"
	"os"
	"sort"
	"strings"
)

func applyPickTiering(picked []map[string]interface{}) {
	if strings.TrimSpace(os.Getenv("SFP_PICK_TIERING")) == "0" || len(picked) == 0 {
		return
	}
	var idx []int
	for i, row := range picked {
		if stringFrom(row["recommendation"]) != "回避" {
			idx = append(idx, i)
		}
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
		reco, stance := "关注", "偏多"
		switch {
		case rank < top:
			reco, stance = "买入", "偏多"
		case n >= 5 && rank >= n-bottom:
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
