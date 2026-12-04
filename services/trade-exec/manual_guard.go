package tradeexec

import (
	"context"
	"fmt"
	"math"
)

// ManualEvalInput is the portal manual-order guard context.
type ManualEvalInput struct {
	Symbol   string
	Side     string
	Quantity float64
	Price    float64
	Market   string
	Settings UserSettings
	Fx       FxRates
	Halted   HaltState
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
	code, mkt := ParseSymbolMarket(in.Symbol, in.Market)
	if in.Market != "" {
		mkt = in.Market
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
		return ManualEvalResult{OK: true, Blocked: false, Message: ""}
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
	_, todayNotionalUSD := TodayBuyNotionalFromOrdersUSD(todayOrders, fx)
	netAssets := PickNetAssets(account, fx)
	availableCash := PickAvailableCash(account, fx)
	lastPrices := map[string]float64{}
	if lastPrice > 0 {
		lastPrices[code] = lastPrice
	} else if px > 0 {
		lastPrices[code] = px
	}
	totalMV := TotalPositionMarketValue(positions, &fx, lastPrices)
	pos := MatchPosition(positions, code, mkt)
	existingMV := ExistingPositionMarketValue(pos, lastPrices[code], &fx)
	notionalUSD := fx.OrderNotionalUSD(in.Quantity, px, mkt)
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
