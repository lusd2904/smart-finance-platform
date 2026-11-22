package tradeexec

import (
	"math"

	"github.com/shopspring/decimal"
)

// FIX 2026-11-22 (T9): 金额 / 汇率 / 委托价格核心换算使用 shopspring/decimal，
// 避免 IEEE-754 浮点误差（例如 7800/78=99.99999999999999 下取整少 1 股、价格乘滑点毛刺）。
func decFromFloatSafe(v float64) (decimal.Decimal, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return decimal.Zero, false
	}
	return decimal.NewFromFloat(v), true
}

func decRoundFloat(d decimal.Decimal, places int32) float64 {
	f, _ := d.Round(places).Float64()
	if f == 0 {
		return 0
	}
	return f
}
