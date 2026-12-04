package tradeexec

import (
	"math"
	"strings"

	"github.com/shopspring/decimal"
)

var lotSize = map[string]int{"US": 1, "HK": 100, "CN": 100}

const (
	DailyListMaxPositionRatio = 0.15
	DailyListMaxNameNotional  = 8000.0
)

func LotForMarket(market string) int {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if n, ok := lotSize[mkt]; ok {
		return n
	}
	return 1
}

// SizeDailyListOrder computes board-lot-aligned order quantity using USD-normalized
// net assets. Returns 0 (skip order) whenever net assets, price, or budget cannot
// afford at least 1 board lot—never forcing an unbacked minimum lot.
func SizeDailyListOrder(account Account, market string, rowPrice, quoteLast float64, fxOpt ...FxRates) int {
	return SizeDailyListOrderWithLot(account, market, rowPrice, quoteLast, 0, fxOpt...)
}

// SizeDailyListOrderWithLot computes board-lot-aligned order quantity using an explicit
// lot size (e.g. from static_info.lot_size for HK stocks) when lot > 0.
func SizeDailyListOrderWithLot(account Account, market string, rowPrice, quoteLast float64, lot int, fxOpt ...FxRates) int {
	fx := NewFxRates()
	if len(fxOpt) > 0 && fxOpt[0].USDHKD > 0 && fxOpt[0].USDCNY > 0 {
		fx = fxOpt[0]
	}
	netUSD := PickNetAssets(account, fx)
	if netUSD <= 0 {
		return 0
	}
	price := quoteLast
	if price <= 0 {
		price = rowPrice
	}
	if price <= 0 {
		return 0
	}
	notionalUSD := math.Min(netUSD*DailyListMaxPositionRatio, DailyListMaxNameNotional)
	return BuyQuantityWithLot(notionalUSD, price, market, lot, fx)
}

// BuyQuantityFromUSD converts a USD budget into local currency and floors to the
// market board lot. Returns 0 when the budget cannot afford one board lot.
func BuyQuantityFromUSD(targetUSD, realtimePrice float64, market string, fx FxRates) int {
	return BuyQuantityWithLot(targetUSD, realtimePrice, market, 0, fx)
}

// BuyQuantityWithLot converts a USD budget into local currency and floors to the
// given board lot (falling back to LotForMarket when lot <= 0).
func BuyQuantityWithLot(targetUSD, realtimePrice float64, market string, lot int, fx FxRates) int {
	if targetUSD <= 0 || realtimePrice <= 0 {
		return 0
	}
	if fx.USDHKD <= 0 || fx.USDCNY <= 0 {
		fx = NewFxRates()
	}
	if lot <= 0 {
		lot = LotForMarket(market)
	}
	if lot <= 0 {
		lot = 1
	}
	orderAmount := fx.FromUSD(targetUSD, fx.OrderCurrency(market))
	amtD, aok := decFromFloatSafe(orderAmount)
	pxD, pok := decFromFloatSafe(realtimePrice)
	if !aok || !pok || amtD.Sign() <= 0 || pxD.Sign() <= 0 {
		return 0
	}
	rawDec := amtD.Div(pxD).Floor()
	if !rawDec.IsInteger() || rawDec.GreaterThan(decimal.NewFromInt(math.MaxInt32)) {
		return 0
	}
	raw := int(rawDec.IntPart())
	qty := raw - (raw % lot)
	if qty < lot {
		return 0
	}
	return qty
}

func ClampDailyBuyRatio(ratio float64) float64 {
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio <= 0 {
		ratio = DailyBuyPositionRatio
	}
	if ratio < 0.05 {
		return 0.05
	}
	if ratio > 0.50 {
		return 0.50
	}
	return ratio
}

func MergeRuntimeConfig(custom map[string]interface{}) map[string]interface{} {
	cfg := map[string]interface{}{
		"enabled":                   true,
		"auto_execute":              false,
		"interval":                  900,
		"strategy_profile":          "balanced",
		"max_symbols":               3,
		"max_amount_per_symbol":     0.0,
		"max_daily_orders":          10,
		"max_daily_notional_amount": 0.0,
		"max_position_ratio":        DailyBuyPositionRatio,
		"max_symbol_position_pct":   DefaultMaxSymbolPositionPct,
		"min_confidence":            65,
		"price_slippage_tolerance":  0.03,
		"max_gross_exposure_pct":    MaxGrossExposurePct,
		"skip_held_buy":             true,
		"skip_cn":                   true,
	}
	allowed := map[string]struct{}{
		"max_symbols": {}, "min_confidence": {}, "strategy_profile": {}, "custom_thresholds": {},
	}
	for key, val := range custom {
		if _, ok := allowed[key]; ok && val != nil {
			cfg[key] = val
		}
	}
	cfg["max_symbols"] = clampInt(asInt(cfg["max_symbols"], 3), 1, 20)
	cfg["min_confidence"] = clampInt(asInt(cfg["min_confidence"], 65), 0, 100)
	cfg["max_daily_orders"] = clampInt(asInt(cfg["max_daily_orders"], DefaultMaxDailyOrders), 1, 50)
	return cfg
}

// DefaultMaxDailyOrders 是日内最大自动 / 手动买入订单数的默认值（T14）。
const DefaultMaxDailyOrders = 10

// MaxDailyOrdersFromConfig 从运行时配置读取 max_daily_orders（T14：不再在调用处写死 10）。
// 注意：max_daily_orders 属于风控上限，仍不在用户自定义白名单内（见 guard_test），只能由服务端配置调整。
func MaxDailyOrdersFromConfig(cfg map[string]interface{}) int {
	if cfg == nil {
		return DefaultMaxDailyOrders
	}
	return clampInt(asInt(cfg["max_daily_orders"], DefaultMaxDailyOrders), 1, 50)
}

func asInt(v interface{}, fallback int) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case float32:
		return int(x)
	default:
		return fallback
	}
}

func clampInt(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

// RoundLimitPrice rounds to the official market tick size (including the full
// HKEX price spread table) so broker limit submissions are never rejected for invalid tick.
func RoundLimitPrice(price float64, market string) float64 {
	priceD, ok := decFromFloatSafe(price)
	if !ok || priceD.Sign() <= 0 {
		return 0
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	tick := "0.01"
	if mkt == "HK" {
		switch {
		case price < 0.25:
			tick = "0.001"
		case price < 0.50:
			tick = "0.005"
		case price < 10.0:
			tick = "0.01"
		case price < 20.0:
			tick = "0.02"
		case price < 100.0:
			tick = "0.05"
		case price < 200.0:
			tick = "0.10"
		case price < 500.0:
			tick = "0.20"
		case price < 1000.0:
			tick = "0.50"
		case price < 2000.0:
			tick = "1.00"
		case price < 5000.0:
			tick = "2.00"
		default:
			tick = "5.00"
		}
	} else if price < 1 {
		tick = "0.0001"
	}
	tickD, _ := decimal.NewFromString(tick)
	steps := priceD.Div(tickD).Round(0)
	rounded := steps.Mul(tickD)
	if rounded.Sign() <= 0 {
		return 0
	}
	out, _ := rounded.Float64()
	return out
}

// CollarLimitPrice builds a marketable limit price with a slippage collar
// (buy: last*(1+slip), sell: last*(1-slip)), avoiding unexecutable MO orders
// during US extended/overnight hours and protecting against flash crashes.
func CollarLimitPrice(lastPrice float64, side, market string, maxSlippage float64) float64 {
	pxD, ok := decFromFloatSafe(lastPrice)
	if !ok || pxD.Sign() <= 0 {
		return 0
	}
	if math.IsNaN(maxSlippage) || math.IsInf(maxSlippage, 0) || maxSlippage <= 0 || maxSlippage > 0.10 {
		maxSlippage = 0.015
	}
	slipD := decimal.NewFromFloat(maxSlippage)
	factor := decimal.NewFromInt(1).Add(slipD)
	if NormalizeSide(side) == "sell" {
		factor = decimal.NewFromInt(1).Sub(slipD)
	}
	raw, _ := pxD.Mul(factor).Float64()
	return RoundLimitPrice(raw, market)
}
