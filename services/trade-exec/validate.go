package tradeexec

import (
	"fmt"
	"math"
	"strings"
)

var allowedOrderTypes = map[string]struct{}{"LO": {}, "MO": {}, "ELO": {}, "AO": {}}

// ValidateOrderInput mirrors Python TradeClientMixin._validate_order_input.
func ValidateOrderInput(symbol, side string, quantity float64, orderType string, price float64, hasPrice bool) string {
	return ValidateOrderInputWithMarket(symbol, "", side, quantity, orderType, price, hasPrice)
}

// ValidateOrderInputWithMarket validates order input including positive-integer quantity,
// limit price > 0, explicit symbol/market consistency, and CN A-share 100-share board-lot rules.
func ValidateOrderInputWithMarket(symbol, market, side string, quantity float64, orderType string, price float64, hasPrice bool) string {
	if strings.TrimSpace(symbol) == "" {
		return "标的代码不能为空"
	}
	if conflict := ValidateSymbolMarketConflict(symbol, market); conflict != "" {
		return conflict
	}
	norm := NormalizeSide(side)
	if norm != "buy" && norm != "sell" {
		return fmt.Sprintf("无效交易方向: %q（仅支持 buy/sell）", side)
	}
	if math.IsNaN(quantity) || math.IsInf(quantity, 0) || quantity <= 0 {
		return "下单数量必须为大于0的正整数"
	}
	if quantity < 1 || quantity > 1e9 || quantity != math.Trunc(quantity) {
		return "下单数量必须为 1 到 10^9 之间的正整数"
	}
	_, resolvedMkt := ParseSymbolMarket(symbol, market)
	if IsCNMarket(resolvedMkt, symbol) {
		qtyInt := int64(quantity)
		if norm == "buy" && qtyInt%100 != 0 {
			return "A 股买入数量必须为 100 股的整数倍"
		}
	}
	ot := strings.ToUpper(strings.TrimSpace(orderType))
	if ot == "" {
		ot = "LO"
	}
	if _, ok := allowedOrderTypes[ot]; !ok {
		return fmt.Sprintf("不支持的订单类型: %q（仅支持 LO/MO/ELO/AO）", orderType)
	}
	if ot == "MO" {
		if hasPrice && (math.IsNaN(price) || math.IsInf(price, 0) || price < 0) {
			return "市价单价格参数无效"
		}
		return ""
	}
	if !hasPrice || math.IsNaN(price) || math.IsInf(price, 0) || price <= 0 {
		return fmt.Sprintf("%s 订单必须提供大于0的有效价格", ot)
	}
	return ""
}

func NormalizeOrderType(orderType string) string {
	ot := strings.ToUpper(strings.TrimSpace(orderType))
	if ot == "" {
		return "LO"
	}
	return ot
}

func ExtractOrderID(res SubmitResult) string {
	if !res.OK || res.OrderID == "" {
		return ""
	}
	return res.OrderID
}

func ExtractLastPrice(quotes []Quote, symbol string) float64 {
	if symbol != "" {
		target := strings.ToUpper(strings.TrimSpace(symbol))
		lb := strings.ToUpper(ToLongbridgeSymbol(target, "US"))
		for _, q := range quotes {
			qSym := strings.ToUpper(q.Symbol)
			if qSym == target || qSym == lb {
				if q.LastDone > 0 {
					return q.LastDone
				}
				return q.Last
			}
		}
	}
	if len(quotes) > 0 {
		if quotes[0].LastDone > 0 {
			return quotes[0].LastDone
		}
		return quotes[0].Last
	}
	return 0
}

func QuoteLastForSymbol(quotes []Quote, symbol, market string, remainingCount int) float64 {
	lb := ToLongbridgeSymbol(symbol, market)
	keys := SymbolMatchKeys(symbol)
	for k := range SymbolMatchKeys(lb) {
		keys[k] = struct{}{}
	}
	var matched []Quote
	for _, row := range quotes {
		if keysIntersect(keys, SymbolMatchKeys(row.Symbol)) {
			matched = append(matched, row)
		}
	}
	// FIX 2026-11-22 (T8b): 未匹配到标的时不再回退使用列表中的任意一条行情；
	// 仅当券商只返回一条且未携带代码的行情时才兜底使用。
	if len(matched) == 0 && remainingCount == 1 && len(quotes) == 1 && strings.TrimSpace(quotes[0].Symbol) == "" {
		matched = quotes
	}
	return ExtractLastPrice(matched, lb)
}
