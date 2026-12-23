package tradeexec

import (
	"fmt"
	"math"
	"strings"
)

var (
	buySides  = map[string]struct{}{"buy": {}, "b": {}, "买": {}, "买入": {}}
	sellSides = map[string]struct{}{"sell": {}, "s": {}, "卖": {}, "卖出": {}}
)

func NormalizeSide(side string) string {
	text := strings.ToLower(strings.TrimSpace(side))
	if _, ok := buySides[text]; ok {
		return "buy"
	}
	if _, ok := sellSides[text]; ok {
		return "sell"
	}
	return text
}

func IsBuySide(side string) bool { return NormalizeSide(side) == "buy" }

func OrderNotional(quantity, price float64) float64 {
	qD, qok := decFromFloatSafe(quantity)
	pD, pok := decFromFloatSafe(price)
	if !qok || !pok || qD.Sign() <= 0 || pD.Sign() <= 0 {
		return 0
	}
	return decRoundFloat(qD.Mul(pD), 2)
}

// NormalizeOrderStatus strips spaces/underscores/trailing "status" so Longbridge
// PascalCase enums (e.g. PartialFilledStatus, CanceledStatus, WaitToNew) and
// snake_case strings compare identically.
func NormalizeOrderStatus(status string) string {
	s := strings.ToLower(strings.TrimSpace(status))
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, " ", "")
	s = strings.TrimSuffix(s, "status")
	return s
}

func IsCancelledLikeStatus(status string) bool {
	if IsOpenOrderStatus(status) {
		return false
	}
	s := NormalizeOrderStatus(status)
	switch s {
	case "cancelled", "canceled", "rejected", "expired", "failed", "partialwithdrawal":
		return true
	case "pendingreplace", "replaced":
		return false
	}
	return strings.Contains(s, "cancel") || strings.Contains(s, "reject") ||
		strings.Contains(s, "expire") || strings.Contains(s, "fail")
}

func IsOpenOrderStatus(status string) bool {
	s := NormalizeOrderStatus(status)
	switch s {
	case "submitted", "new", "notreported", "waittonew", "partialfilled", "waittocancel", "waittoverify", "replacednotreported":
		return true
	}
	return strings.Contains(s, "partialfilled") || strings.Contains(s, "waittonew") || strings.Contains(s, "waittocancel")
}

func TodayBuyNotionalFromOrders(orders []Order) (count int, notional float64) {
	return TodayBuyNotionalFromOrdersUSD(orders, NewFxRates())
}

func orderBuyNotionalUSD(row Order, fx FxRates) float64 {
	if !IsBuySide(row.Side) {
		return 0
	}
	cancelled := IsCancelledLikeStatus(row.Status)
	var qty, price float64
	if cancelled {
		qty = row.ExecutedQuantity
		price = row.ExecutedPrice
		if price <= 0 {
			price = row.Price
		}
	} else {
		qty = row.Quantity
		if qty <= 0 {
			qty = row.ExecutedQuantity
		}
		price = row.Price
		if price <= 0 {
			price = row.ExecutedPrice
		}
	}
	if qty <= 0 || price <= 0 {
		return 0
	}
	cur := strings.ToUpper(strings.TrimSpace(row.Currency))
	if cur == "" {
		_, mkt := ParseSymbolMarket(row.Symbol, "US")
		cur = fx.OrderCurrency(mkt)
	}
	return fx.ToUSD(qty*price, cur)
}

// TodayBuyNotionalFromOrdersUSD counts active/executed orders and converts all
// buy notionals into USD. Partially-filled cancelled orders contribute their
// executed notional instead of being ignored or overcounted.
func TodayBuyNotionalFromOrdersUSD(orders []Order, fx FxRates) (count int, notionalUSD float64) {
	if fx.USDHKD <= 0 || fx.USDCNY <= 0 {
		fx = NewFxRates()
	}
	for _, row := range orders {
		cancelled := IsCancelledLikeStatus(row.Status)
		if cancelled && row.ExecutedQuantity <= 0 {
			continue
		}
		count++
		notionalUSD += orderBuyNotionalUSD(row, fx)
	}
	return count, math.Round(notionalUSD*100) / 100
}

// LocalBuyRecord represents a same-day local DB order record from
// plat_auto_trade_decision, quant_daily_list_item, or trade_order_intent.
type LocalBuyRecord struct {
	Source        string  // optional source tag: "decision" / "daily_list" / "manual_intent"
	OrderID       string  // broker order_id if already assigned
	ClientOrderID string  // client_order_id / broker Remark for pre-ack deduplication
	Symbol        string  // bare or suffixed symbol
	Market        string  // US / HK / CN (optional when symbol has suffix)
	Side          string  // buy / sell (empty defaults to buy)
	Status        string  // pending / submitting / submitted / filled / unknown / rejected / cancelled ...
	Quantity      float64 // ordered quantity
	Price         float64 // local-currency limit/reference price
	Currency      string  // optional currency override; empty derives from market
	NotionalUSD   float64 // optional precomputed USD notional
}

// TodayBuyExposure is the unified daily order/exposure summary merged across
// broker TodayOrders and local DB tables (decisions, daily list, manual intents).
type TodayBuyExposure struct {
	OrderCount     int                 // total deduplicated active/executed orders (aligned with CheckDailyLimits)
	BuyCount       int                 // deduplicated active/executed buy orders
	BuyNotionalUSD float64             // deduplicated buy notional in USD (2dp)
	BoughtSymbols  map[string]struct{} // market-scoped canonical symbols bought today (e.g. "AAPL.US", "700.HK")
}

func isInactiveLocalOrderStatus(status string) bool {
	s := NormalizeOrderStatus(status)
	if s == "" {
		return false
	}
	if IsOpenOrderStatus(status) {
		return false
	}
	switch s {
	case "pending", "submitting", "submitted", "filled", "unknown", "open", "active", "pendingreplace", "replaced":
		return false
	case "skipped", "queued", "draft", "cancelled", "canceled", "rejected", "expired", "failed", "partialwithdrawal":
		return true
	}
	return IsCancelledLikeStatus(status)
}

func localRecordBuyNotionalUSD(rec LocalBuyRecord, fx FxRates) float64 {
	var calc float64
	if rec.Quantity > 0 && rec.Price > 0 {
		cur := strings.ToUpper(strings.TrimSpace(rec.Currency))
		if cur == "" {
			_, mkt := ParseSymbolMarket(rec.Symbol, rec.Market)
			cur = fx.OrderCurrency(NormalizeMarket(mkt))
		}
		calc = fx.ToUSD(rec.Quantity*rec.Price, cur)
	}
	if rec.NotionalUSD > calc && !math.IsNaN(rec.NotionalUSD) && !math.IsInf(rec.NotionalUSD, 0) {
		calc = rec.NotionalUSD
	}
	if calc < 0 || math.IsNaN(calc) || math.IsInf(calc, 0) {
		return 0
	}
	return calc
}

// MergeTodayBuyExposure merges broker TodayOrders with local DB records
// (plat_auto_trade_decision, quant_daily_list_item, trade_order_intent).
// Matching deduplicates by OrderID first and ClientOrderID/Remark second; when
// both sides report an order, buy notional takes the conservative max. Unkeyed
// active local records are retained conservatively so manual/auto/daily-list
// channels share one consistent daily exposure ceiling.
func MergeTodayBuyExposure(brokerOrders []Order, localRecords []LocalBuyRecord, fx FxRates) TodayBuyExposure {
	if fx.USDHKD <= 0 || fx.USDCNY <= 0 {
		fx = NewFxRates()
	}
	brokerCount, brokerNotional := TodayBuyNotionalFromOrdersUSD(brokerOrders, fx)

	type mergedEntry struct {
		orderID     string
		clientID    string
		isBuy       bool
		canonical   string
		notionalUSD float64
		absorbed    bool
	}
	entries := make([]mergedEntry, 0, len(brokerOrders)+len(localRecords))
	byOrderID := make(map[string]int, len(brokerOrders)+len(localRecords))
	byClientID := make(map[string]int, len(brokerOrders)+len(localRecords))
	cancelledOrderID := make(map[string]struct{})
	cancelledClientID := make(map[string]struct{})

	mergeInto := func(dstIdx int, oid, cid string, isBuy bool, canonical string, notional float64) {
		dst := &entries[dstIdx]
		if dst.orderID == "" && oid != "" {
			dst.orderID = oid
		}
		if dst.clientID == "" && cid != "" {
			dst.clientID = cid
		}
		if isBuy {
			dst.isBuy = true
			if dst.canonical == "" && canonical != "" {
				dst.canonical = canonical
			}
			if notional > dst.notionalUSD {
				dst.notionalUSD = notional
			}
		}
		if oid != "" {
			byOrderID[oid] = dstIdx
		}
		if cid != "" {
			byClientID[cid] = dstIdx
		}
	}

	upsert := func(oid, cid string, isBuy bool, canonical string, notional float64) {
		idx1, ok1 := -1, false
		if oid != "" {
			idx1, ok1 = byOrderID[oid]
		}
		idx2, ok2 := -1, false
		if cid != "" {
			idx2, ok2 = byClientID[cid]
		}
		switch {
		case ok1 && ok2 && idx1 != idx2:
			src := entries[idx2]
			entries[idx2].absorbed = true
			for k, v := range byOrderID {
				if v == idx2 {
					byOrderID[k] = idx1
				}
			}
			for k, v := range byClientID {
				if v == idx2 {
					byClientID[k] = idx1
				}
			}
			mergeInto(idx1, src.orderID, src.clientID, src.isBuy, src.canonical, src.notionalUSD)
			mergeInto(idx1, oid, cid, isBuy, canonical, notional)
		case ok1:
			mergeInto(idx1, oid, cid, isBuy, canonical, notional)
		case ok2:
			mergeInto(idx2, oid, cid, isBuy, canonical, notional)
		default:
			idx := len(entries)
			entries = append(entries, mergedEntry{
				orderID:     oid,
				clientID:    cid,
				isBuy:       isBuy,
				canonical:   canonical,
				notionalUSD: notional,
			})
			if oid != "" {
				byOrderID[oid] = idx
			}
			if cid != "" {
				byClientID[cid] = idx
			}
		}
	}

	for _, row := range brokerOrders {
		oid := strings.TrimSpace(row.OrderID)
		cid := strings.TrimSpace(row.Remark)
		if IsCancelledLikeStatus(row.Status) && row.ExecutedQuantity <= 0 {
			if oid != "" {
				cancelledOrderID[oid] = struct{}{}
			}
			if cid != "" {
				cancelledClientID[cid] = struct{}{}
			}
			continue
		}
		isBuy := IsBuySide(row.Side)
		canonical := ""
		notional := 0.0
		if isBuy {
			canonical = CanonicalMarketSymbol(row.Symbol, "US")
			notional = orderBuyNotionalUSD(row, fx)
		}
		upsert(oid, cid, isBuy, canonical, notional)
	}

	for _, rec := range localRecords {
		if isInactiveLocalOrderStatus(rec.Status) {
			continue
		}
		oid := strings.TrimSpace(rec.OrderID)
		cid := strings.TrimSpace(rec.ClientOrderID)
		if oid != "" {
			if _, dead := cancelledOrderID[oid]; dead {
				continue
			}
		}
		if cid != "" {
			if _, dead := cancelledClientID[cid]; dead {
				continue
			}
		}
		side := strings.TrimSpace(rec.Side)
		isBuy := side == "" || IsBuySide(side)
		canonical := ""
		notional := 0.0
		if isBuy {
			canonical = CanonicalMarketSymbol(rec.Symbol, rec.Market)
			notional = localRecordBuyNotionalUSD(rec, fx)
		}
		upsert(oid, cid, isBuy, canonical, notional)
	}

	out := TodayBuyExposure{
		BoughtSymbols: make(map[string]struct{}),
	}
	for _, e := range entries {
		if e.absorbed {
			continue
		}
		out.OrderCount++
		if e.isBuy {
			out.BuyCount++
			out.BuyNotionalUSD += e.notionalUSD
			if e.canonical != "" {
				out.BoughtSymbols[e.canonical] = struct{}{}
			}
		}
	}
	out.BuyNotionalUSD = math.Round(out.BuyNotionalUSD*100) / 100
	if brokerCount > out.OrderCount {
		out.OrderCount = brokerCount
	}
	if brokerNotional > out.BuyNotionalUSD {
		out.BuyNotionalUSD = brokerNotional
	}
	return out
}

// MergeExposureTotals conservatively merges two exposure snapshots using max
// for counts/notionals and set union for BoughtSymbols.
func MergeExposureTotals(a, b TodayBuyExposure) TodayBuyExposure {
	out := TodayBuyExposure{
		OrderCount:     a.OrderCount,
		BuyCount:       a.BuyCount,
		BuyNotionalUSD: a.BuyNotionalUSD,
		BoughtSymbols:  make(map[string]struct{}, len(a.BoughtSymbols)+len(b.BoughtSymbols)),
	}
	if b.OrderCount > out.OrderCount {
		out.OrderCount = b.OrderCount
	}
	if b.BuyCount > out.BuyCount {
		out.BuyCount = b.BuyCount
	}
	if b.BuyNotionalUSD > out.BuyNotionalUSD {
		out.BuyNotionalUSD = b.BuyNotionalUSD
	}
	out.BuyNotionalUSD = math.Round(out.BuyNotionalUSD*100) / 100
	for k := range a.BoughtSymbols {
		out.BoughtSymbols[k] = struct{}{}
	}
	for k := range b.BoughtSymbols {
		out.BoughtSymbols[k] = struct{}{}
	}
	return out
}

// OpenSellQuantity sums remaining unfilled shares on open sell orders for the
// target symbol so stop-loss and manual sells cannot over-sell / open shorts.
func OpenSellQuantity(orders []Order, symbol, market string) float64 {
	_, targetMkt := ParseSymbolMarket(symbol, market)
	targetMkt = NormalizeMarket(targetMkt)
	if targetMkt == "" {
		targetMkt = "US"
	}
	targetLB := ToLongbridgeSymbol(symbol, targetMkt)
	targetKeys := SymbolMatchKeys(targetLB)
	var sum float64
	for _, row := range orders {
		if !IsOpenOrderStatus(row.Status) || NormalizeSide(row.Side) != "sell" {
			continue
		}
		_, rowMkt := ParseSymbolMarket(row.Symbol, targetMkt)
		if NormalizeMarket(rowMkt) != targetMkt {
			continue
		}
		if !keysIntersect(targetKeys, SymbolMatchKeys(row.Symbol)) {
			continue
		}
		rem := row.Quantity - row.ExecutedQuantity
		if rem > 0 {
			sum += rem
		}
	}
	return sum
}

func DailyBuyCap(netAssets, ratio float64) float64 {
	aD, aok := decFromFloatSafe(math.Max(0, netAssets))
	rD, rok := decFromFloatSafe(ratio)
	if !aok || !rok {
		return 0
	}
	return decRoundFloat(aD.Mul(rD), 2)
}

const DefaultMaxSymbolPositionPct = 0.10

func ClampMaxSymbolPositionPct(pct float64) float64 {
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		pct = DefaultMaxSymbolPositionPct
	}
	if pct < 0.05 {
		return 0.05
	}
	if pct > 0.30 {
		return 0.30
	}
	return pct
}

func SymbolPositionCap(netAssets, pct float64) float64 {
	aD, aok := decFromFloatSafe(math.Max(0, netAssets))
	pD, pok := decFromFloatSafe(ClampMaxSymbolPositionPct(pct))
	if !aok || !pok {
		return 0
	}
	return decRoundFloat(aD.Mul(pD), 2)
}

func SymbolBuyRoom(netAssets, pct, existingMV float64) float64 {
	held := existingMV
	if math.IsNaN(held) || math.IsInf(held, 0) || held < 0 {
		held = 0
	}
	capD, _ := decFromFloatSafe(SymbolPositionCap(netAssets, pct))
	heldD, _ := decFromFloatSafe(held)
	return decRoundFloat(capD.Sub(heldD), 2)
}

const MaxGrossExposurePct = 1.0

func RemainingGrossRoom(netAssets, totalMV, maxPct float64) float64 {
	if maxPct <= 0 {
		maxPct = 0
	}
	aD, _ := decFromFloatSafe(math.Max(0, netAssets))
	mD, _ := decFromFloatSafe(maxPct)
	hD, _ := decFromFloatSafe(math.Max(0, totalMV))
	return decRoundFloat(aD.Mul(mD).Sub(hD), 2)
}

func BuyBlockedReason(notional, netAssets, availableCash, totalMV, existingMV, todayNotional, dailyBuyRatio, maxSymbolPct float64) string {
	dailyBuyRatio = ClampDailyBuyRatio(dailyBuyRatio)
	if notional <= 0 {
		return "无法估算买入金额（需要有效价格与数量）"
	}
	if netAssets <= 0 {
		return "账户净资产为 0，无法计算仓位上限"
	}
	maxDaily := DailyBuyCap(netAssets, dailyBuyRatio)
	remainingDaily := math.Max(0, maxDaily-math.Max(0, todayNotional))
	if notional > remainingDaily+1e-6 {
		return fmt.Sprintf("超过日内买入上限：本单 $%.2f，剩余 $%.2f（净资产 %d%% = $%.2f）",
			notional, remainingDaily, int(dailyBuyRatio*100), maxDaily)
	}
	room := SymbolBuyRoom(netAssets, maxSymbolPct, existingMV)
	if notional > room+1e-6 {
		return fmt.Sprintf("超过单标的仓位上限（净资产 %d%%）", int(ClampMaxSymbolPositionPct(maxSymbolPct)*100))
	}
	gross := RemainingGrossRoom(netAssets, totalMV, MaxGrossExposurePct)
	if notional > gross+1e-6 {
		return fmt.Sprintf("总持仓已接近或超过净资产（持仓 $%.0f / 净资产 $%.0f），停止买入", totalMV, netAssets)
	}
	if notional > availableCash+1e-6 {
		return fmt.Sprintf("可用现金不足（需要 $%.2f，可用 $%.2f）", notional, availableCash)
	}
	return ""
}

func SellBlockedReason(quantity, availableQty float64) string {
	if quantity <= 0 {
		return "卖出数量必须大于 0"
	}
	if availableQty <= 0 {
		return "无可用持仓，无法卖出"
	}
	if quantity > availableQty+1e-6 {
		return fmt.Sprintf("卖出数量 %g 超过可用持仓 %g", quantity, availableQty)
	}
	return ""
}

// PositionQuantity returns total held quantity (for market value / exposure checks),
// preferring Quantity and falling back to AvailableQuantity.
func PositionQuantity(pos *Position) float64 {
	if pos == nil {
		return 0
	}
	for _, qty := range []float64{pos.Quantity, pos.AvailableQuantity} {
		if qty > 0 {
			return qty
		}
	}
	return 0
}

// SellableQuantity strictly returns AvailableQuantity without falling back to locked Quantity.
func SellableQuantity(pos *Position) float64 {
	if pos == nil || pos.AvailableQuantity <= 0 {
		return 0
	}
	return pos.AvailableQuantity
}

func ExistingPositionMarketValue(pos *Position, lastPrice float64, fx *FxRates) float64 {
	if pos == nil {
		return 0
	}
	currency := strings.ToUpper(strings.TrimSpace(pos.Currency))
	localMV := pos.MarketValue
	if localMV <= 0 {
		qty := PositionQuantity(pos)
		if qty <= 0 {
			return 0
		}
		if lastPrice > 0 {
			localMV = qty * lastPrice
		} else if pos.CostPrice > 0 {
			localMV = qty * pos.CostPrice
		} else if pos.LastPrice > 0 {
			localMV = qty * pos.LastPrice
		}
	}
	if localMV <= 0 {
		return 0
	}
	if fx == nil {
		return localMV
	}
	if currency == "" {
		_, mkt := ParseSymbolMarket(pos.Symbol, "US")
		currency = fx.OrderCurrency(mkt)
	}
	return math.Round(fx.ToUSD(localMV, currency)*100) / 100
}

func lookupLastPrice(lastPrices map[string]float64, symbol string) float64 {
	if len(lastPrices) == 0 {
		return 0
	}
	if p := lastPrices[symbol]; p > 0 {
		return p
	}
	_, posMkt := ParseSymbolMarket(symbol, "US")
	posKeys := SymbolMatchKeys(symbol)
	for k, p := range lastPrices {
		if p <= 0 {
			continue
		}
		_, kMkt := ParseSymbolMarket(k, posMkt)
		if kMkt != posMkt {
			continue
		}
		if keysIntersect(posKeys, SymbolMatchKeys(k)) {
			return p
		}
	}
	return 0
}

func TotalPositionMarketValue(positions []Position, fx *FxRates, lastPrices map[string]float64) float64 {
	var total float64
	for i := range positions {
		last := lookupLastPrice(lastPrices, positions[i].Symbol)
		total += ExistingPositionMarketValue(&positions[i], last, fx)
	}
	return math.Round(total*100) / 100
}

func ShouldSkipHeldBuy(pos *Position) bool { return PositionQuantity(pos) > 0 }

func ShouldSkipDuplicateBuy(symbol string, todayBought map[string]struct{}) bool {
	return ShouldSkipDuplicateBuyMarket(symbol, "", todayBought)
}

// ShouldSkipDuplicateBuyMarket checks whether (symbol, market) was already bought today.
// It supports both market-scoped keys produced by MergeTodayBuyExposure (e.g. "AAPL.US",
// "700.HK") and legacy bare-code sets (e.g. "AAPL", "00700") without cross-market collisions.
func ShouldSkipDuplicateBuyMarket(symbol, market string, todayBought map[string]struct{}) bool {
	if len(todayBought) == 0 {
		return false
	}
	code, mkt := ParseSymbolMarket(symbol, market)
	if code == "" {
		return false
	}
	canonical := CanonicalMarketSymbol(symbol, mkt)
	if canonical != "" {
		if _, ok := todayBought[canonical]; ok {
			return true
		}
	}
	if _, ok := todayBought[code]; ok {
		return true
	}
	if mkt == "HK" && isDigits(code) {
		stripped := strings.TrimLeft(code, "0")
		if stripped == "" {
			stripped = "0"
		}
		if _, ok := todayBought[stripped]; ok {
			return true
		}
	}
	return false
}

const MinTargetAmountUSD = 50
const DailyBuyPositionRatio = 0.20

func CheckDailyLimits(todayOrders, maxOrders int, todayNotional, maxNotional float64) string {
	if todayOrders >= maxOrders {
		return fmt.Sprintf("已达日内最大订单数限制 (%d/%d)", todayOrders, maxOrders)
	}
	if todayNotional >= maxNotional {
		return fmt.Sprintf("已达日内名义本金上限 ($%.2f/$%.2f)", todayNotional, maxNotional)
	}
	return ""
}

func SlippageExceeded(signalPrice, realtimePrice, tolerance float64) bool {
	if realtimePrice <= 0 {
		return true
	}
	if signalPrice <= 0 {
		return false
	}
	return math.Abs(realtimePrice-signalPrice)/signalPrice > tolerance
}

func ResolveSubmitPermission(execute, configured, autoTradeEnabled bool) (allowed bool, reason string) {
	if !execute {
		return false, "仅扫描不下单"
	}
	if !configured {
		return false, "长桥凭据未配置，已跳过委托"
	}
	if !autoTradeEnabled {
		return false, "当前账户未开启自动交易，已跳过委托"
	}
	return true, ""
}
