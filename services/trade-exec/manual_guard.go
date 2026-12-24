package tradeexec

import (
	"context"
	"fmt"
	"math"
	"strings"
)

// ManualEvalInput is the portal manual-order guard context.
type ManualEvalInput struct {
	Symbol         string
	Side           string
	Quantity       float64
	Price          float64
	Market         string
	Settings       UserSettings
	Fx             FxRates
	Halted         HaltState
	MaxDailyOrders int               // optional override; <=0 defaults to DefaultMaxDailyOrders
	TodayExposure  *TodayBuyExposure // optional merged broker+DB daily exposure (Wave 2)
}

// ManualEvalResult matches Python evaluate_manual_order return shape.
type ManualEvalResult struct {
	OK       bool    `json:"ok"`
	Blocked  bool    `json:"blocked"`
	Message  string  `json:"message"`
	Reason   string  `json:"reason,omitempty"`
	Notional float64 `json:"notional,omitempty"`
}

func RejectManual(message string) ManualEvalResult {
	return ManualEvalResult{OK: false, Blocked: true, Message: message, Reason: message}
}

// EvaluateManualOrder is the pure guard path before broker submit.
func EvaluateManualOrder(
	account Account,
	positions []Position,
	todayOrders []Order,
	in ManualEvalInput,
	lastPrice float64,
) ManualEvalResult {
	if block := HaltBlockReason(in.Halted); block != "" {
		return RejectManual(block)
	}
	if !account.Configured {
		return RejectManual("长桥凭据未配置")
	}
	if strings.TrimSpace(in.Symbol) == "" {
		return RejectManual("标的代码不能为空")
	}
	// D1-01: Reject explicit symbol market suffix vs in.Market conflicts (Fail-Closed)
	// and never overwrite the suffix-derived market with in.Market.
	if conflict := ValidateSymbolMarketConflict(in.Symbol, in.Market); conflict != "" {
		return RejectManual(conflict)
	}
	code, mkt := ParseSymbolMarket(in.Symbol, in.Market)
	mkt = NormalizeMarket(mkt)
	if mkt == "" {
		mkt = "US"
	}
	if math.IsNaN(in.Quantity) || math.IsInf(in.Quantity, 0) || in.Quantity < 1 || in.Quantity > 1e9 || in.Quantity != math.Trunc(in.Quantity) {
		return RejectManual("下单数量必须为 1 到 10^9 之间的正整数")
	}
	if math.IsNaN(in.Price) || math.IsInf(in.Price, 0) || in.Price < 0 {
		return RejectManual("委托价格必须为非负有效数值")
	}
	// Fat-finger price collar: reject limit orders deviating > 15% from live reference price.
	if lastPrice > 0 && in.Price > 0 {
		dev := math.Abs(in.Price-lastPrice) / lastPrice
		if dev > 0.15 {
			return RejectManual(fmt.Sprintf("委托价 %.4f 偏离当前参考价 %.4f 超过 15%%，已触发乌龙指保护", in.Price, lastPrice))
		}
	}
	if NormalizeSide(in.Side) == "sell" {
		pos := MatchPosition(positions, code, mkt)
		avail := SellableQuantity(pos) - OpenSellQuantity(todayOrders, code, mkt)
		if avail < 0 {
			avail = 0
		}
		if reason := SellBlockedReason(in.Quantity, avail); reason != "" {
			return RejectManual(reason)
		}
		if IsCNMarket(mkt, code) && int64(in.Quantity)%100 != 0 && math.Abs(in.Quantity-avail) > 1e-6 {
			return RejectManual("A 股卖出数量必须为 100 股的整数倍（一次性清仓全部可用碎股除外）")
		}
		return ManualEvalResult{OK: true, Blocked: false, Message: ""}
	}
	if IsCNMarket(mkt, code) && int64(in.Quantity)%100 != 0 {
		return RejectManual("A 股买入数量必须为 100 股的整数倍")
	}
	// FIX 2026-11-22 (T8): 买单取不到实时参考价时无法做乌龙指校验，名义金额也会按用户报价低估，直接拒绝。
	if lastPrice <= 0 {
		return RejectManual("未能获取实时参考价，为保护资金安全拒绝买入委托")
	}
	px := in.Price
	if px <= 0 {
		// Market buy order: reserve 5% slippage buffer on top of live reference price.
		px = lastPrice * 1.05
	} else if lastPrice > px {
		// Prevent artificially low limit price from bypassing notional risk caps.
		px = lastPrice
	}
	fx := in.Fx
	if fx.USDHKD <= 0 || fx.USDCNY <= 0 {
		fx = NewFxRates()
	}
	todayCount, todayNotionalUSD := TodayBuyNotionalFromOrdersUSD(todayOrders, fx)
	if in.TodayExposure != nil {
		if in.TodayExposure.OrderCount > todayCount {
			todayCount = in.TodayExposure.OrderCount
		}
		if in.TodayExposure.BuyNotionalUSD > todayNotionalUSD {
			todayNotionalUSD = in.TodayExposure.BuyNotionalUSD
		}
	}
	netAssets := PickNetAssets(account, fx)
	availableCash := PickAvailableCash(account, fx)
	lbSymbol := ToLongbridgeSymbol(code, mkt)
	lastPrices := map[string]float64{}
	if lastPrice > 0 {
		lastPrices[lbSymbol] = lastPrice
	} else if px > 0 {
		lastPrices[lbSymbol] = px
	}
	totalMV := TotalPositionMarketValue(positions, &fx, lastPrices)
	pos := MatchPosition(positions, code, mkt)
	existingMV := ExistingPositionMarketValue(pos, lastPrice, &fx)
	notionalUSD := fx.OrderNotionalUSD(in.Quantity, px, mkt)
	if notionalUSD <= 0 {
		return RejectManual("无法估算买入金额（需要有效价格与数量）")
	}
	if netAssets <= 0 {
		return RejectManual("账户净资产为 0，无法计算仓位上限")
	}
	maxDailyOrders := in.MaxDailyOrders
	if maxDailyOrders <= 0 {
		maxDailyOrders = DefaultMaxDailyOrders
	}
	maxDaily := DailyBuyCap(netAssets, ClampDailyBuyRatio(in.Settings.DailyBuyRatio))
	if reason := CheckDailyLimits(todayCount, maxDailyOrders, todayNotionalUSD, maxDaily); reason != "" {
		return RejectManual(reason)
	}
	if reason := BuyBlockedReason(
		notionalUSD, netAssets, availableCash, totalMV, existingMV, todayNotionalUSD,
		in.Settings.DailyBuyRatio, in.Settings.MaxSymbolPositionPct,
	); reason != "" {
		return RejectManual(reason)
	}
	return ManualEvalResult{OK: true, Blocked: false, Message: "", Notional: notionalUSD}
}

// BrokerSnapshot loads account/positions/orders for manual guard (testable).
type BrokerSnapshot struct {
	Account     Account
	Positions   []Position
	TodayOrders []Order
}

func LoadBrokerSnapshot(ctx context.Context, broker Broker, creds Creds) (BrokerSnapshot, error) {
	acc, err := broker.AccountBalance(ctx, creds)
	if err != nil {
		return BrokerSnapshot{}, err
	}
	pos, err := broker.Positions(ctx, creds)
	if err != nil {
		return BrokerSnapshot{}, err
	}
	orders, err := broker.TodayOrders(ctx, creds)
	if err != nil {
		return BrokerSnapshot{}, err
	}
	return BrokerSnapshot{Account: acc, Positions: pos, TodayOrders: orders}, nil
}
