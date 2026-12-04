package tradeexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/longbridge/openapi-go/config"
	"github.com/longbridge/openapi-go/trade"
	"github.com/shopspring/decimal"
)

// SDKBroker talks to Longbridge via github.com/longbridge/openapi-go.
// Trade calls use HTTP-only TradeContext (no WS). Quotes use the same signed HTTP client.
type SDKBroker struct {
	// HaltCheck, when set, enforces global emergency halt (Fail-Closed) inside
	// SubmitOrder so no order entry point can bypass halt checks.
	HaltCheck func(ctx context.Context) (HaltState, error)
}

func NewSDKBroker() *SDKBroker { return &SDKBroker{} }

func NewSDKBrokerWithHalt(check func(ctx context.Context) (HaltState, error)) *SDKBroker {
	return &SDKBroker{HaltCheck: check}
}

func buildConfig(creds Creds) (*config.Config, error) {
	plan, err := PlanClient(creds)
	if err != nil {
		return nil, err
	}
	if plan.AppKey == "" || plan.AccessToken == "" {
		return nil, fmt.Errorf("长桥凭据未配置")
	}
	if plan.UseHMAC && strings.TrimSpace(creds.AppSecret) == "" {
		return nil, fmt.Errorf("长桥凭据未配置")
	}

	var cfg *config.Config
	if plan.AuthorizationBearer {
		// OAuth RS256 / m_ tokens: Bearer only. Do not HMAC-sign with the JWT.
		cfg = &config.Config{
			AppKey:      plan.AppKey,
			AccessToken: plan.AccessToken,
		}
		cfg.WithHeader("Authorization", "Bearer "+plan.AccessToken)
	} else {
		cfg, err = config.New(config.WithConfigKey(plan.AppKey, creds.AppSecret, plan.AccessToken))
		if err != nil {
			return nil, err
		}
	}
	applyRegion(cfg, creds.Region)
	if plan.Paper {
		cfg.WithHeader(paperHeaderKey, paperHeaderValue)
	}
	cfg.EnableOvernight = true
	return cfg, nil
}

func applyRegion(cfg *config.Config, region string) {
	region = strings.ToLower(strings.TrimSpace(region))
	if region == "" || region == "cn" || isPaperRegion(region) {
		cfg.Region = config.RegionCN
		cfg.HttpURL = "https://openapi.longbridge.cn"
		cfg.QuoteUrl = "wss://openapi-quote.longbridge.cn"
		cfg.TradeUrl = "wss://openapi-trade.longbridge.cn"
		return
	}
	cfg.HttpURL = "https://openapi.longbridge.com"
	cfg.QuoteUrl = "wss://openapi-quote.longbridge.com"
	cfg.TradeUrl = "wss://openapi-trade.longbridge.com"
}

func decFloat(d *decimal.Decimal) float64 {
	if d == nil {
		return 0
	}
	f, _ := d.Float64()
	return f
}

func parseFloat(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

func (s *SDKBroker) AccountBalance(ctx context.Context, creds Creds) (Account, error) {
	if !creds.Configured() {
		return Account{Configured: false, Message: "长桥凭据未配置"}, nil
	}
	tctx, err := acquireTradeCtxCtx(ctx, creds)
	if err != nil {
		return Account{Configured: true, Reason: "unavailable", Message: err.Error()}, err
	}
	rows, err := tctx.AccountBalance(ctx, &trade.GetAccountBalance{})
	if err != nil {
		return Account{Configured: true, Message: "获取账户资金失败: " + err.Error()}, err
	}
	out := Account{Configured: true}
	for _, b := range rows {
		avail := decFloat(b.TotalCash)
		for _, ci := range b.CashInfos {
			if ci == nil {
				continue
			}
			if ci.Currency == "" || ci.Currency == b.Currency {
				if ci.AvailableCash != nil {
					avail = decFloat(ci.AvailableCash)
					break
				}
			}
		}
		out.Balances = append(out.Balances, Balance{
			Currency:         b.Currency,
			TotalCash:        decFloat(b.TotalCash),
			AvailableCash:    avail,
			NetAssets:        decFloat(b.NetAssets),
			MaxFinanceAmount: decFloat(b.MaxFinanceAmount),
		})
	}
	return out, nil
}

func (s *SDKBroker) Positions(ctx context.Context, creds Creds) ([]Position, error) {
	if !creds.Configured() {
		return nil, nil
	}
	tctx, err := acquireTradeCtxCtx(ctx, creds)
	if err != nil {
		return nil, err
	}
	channels, err := tctx.StockPositions(ctx, nil)
	if err != nil {
		return nil, err
	}
	var out []Position
	for _, ch := range channels {
		if ch == nil {
			continue
		}
		for _, p := range ch.Positions {
			if p == nil {
				continue
			}
			out = append(out, Position{
				Symbol:            p.Symbol,
				SymbolName:        p.SymbolName,
				Quantity:          parseFloat(p.Quantity),
				AvailableQuantity: parseFloat(p.AvailableQuantity),
				CostPrice:         decFloat(p.CostPrice),
				Currency:          p.Currency,
			})
		}
	}
	return out, nil
}

func mapSDKOrder(o *trade.Order) Order {
	if o == nil {
		return Order{}
	}
	qty := parseFloat(o.Quantity)
	execQty := parseFloat(o.ExecutedQuantity)
	status := string(o.Status)
	return Order{
		OrderID:          o.OrderId,
		Symbol:           o.Symbol,
		StockName:        o.StockName,
		Side:             string(o.Side),
		Status:           status,
		StatusLabel:      orderStatusLabel(status),
		OrderType:        string(o.OrderType),
		Quantity:         qty,
		Price:            decFloat(o.Price),
		ExecutedQuantity: execQty,
		ExecutedPrice:    decFloat(o.ExecutedPrice),
		Currency:         o.Currency,
		SubmittedAt:      o.SubmittedAt,
		UpdatedAt:        o.UpdatedAt,
		Remark:           o.Remark,
		Msg:              o.Msg,
		Filled:           execQty > 0 && qty > 0 && execQty >= qty,
		Open:             isOpenStatus(status),
	}
}

func (s *SDKBroker) TodayOrders(ctx context.Context, creds Creds) ([]Order, error) {
	if !creds.Configured() {
		return nil, nil
	}
	tctx, err := acquireTradeCtxCtx(ctx, creds)
	if err != nil {
		return nil, err
	}
	rows, err := tctx.TodayOrders(ctx, &trade.GetTodayOrders{})
	if err != nil {
		return nil, err
	}
	out := make([]Order, 0, len(rows))
	for _, o := range rows {
		if o == nil {
			continue
		}
		out = append(out, mapSDKOrder(o))
	}
	return out, nil
}

func (s *SDKBroker) HistoryOrders(ctx context.Context, creds Creds, limit int) ([]Order, error) {
	if !creds.Configured() {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 1000 {
		limit = 1000
	}
	tctx, err := acquireTradeCtxCtx(ctx, creds)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	rows, hasMore, err := tctx.HistoryOrders(ctx, &trade.GetHistoryOrders{
		StartAt: now.Add(-14 * 24 * time.Hour).Unix(),
		EndAt:   now.Unix(),
	})
	if err != nil {
		return nil, err
	}
	_ = hasMore
	if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]Order, 0, len(rows))
	for _, o := range rows {
		if o == nil {
			continue
		}
		out = append(out, mapSDKOrder(o))
	}
	return out, nil
}

func (s *SDKBroker) FindOrder(ctx context.Context, creds Creds, orderID string) (Order, string, bool, error) {
	oid := strings.TrimSpace(orderID)
	if oid == "" {
		return Order{}, "", false, nil
	}
	today, err := s.TodayOrders(ctx, creds)
	if err != nil {
		return Order{}, "", false, err
	}
	for _, o := range today {
		if o.OrderID == oid {
			return o, "today", true, nil
		}
	}
	history, err := s.HistoryOrders(ctx, creds, 100)
	if err != nil {
		return Order{}, "", false, err
	}
	for _, o := range history {
		if o.OrderID == oid {
			return o, "history", true, nil
		}
	}
	return Order{}, "", false, nil
}

func (s *SDKBroker) CancelOrder(ctx context.Context, creds Creds, orderID string) (bool, string) {
	if !creds.Configured() {
		return false, "长桥凭据未配置"
	}
	oid := strings.TrimSpace(orderID)
	if oid == "" {
		return false, "订单号为空"
	}
	tctx, err := acquireTradeCtxCtx(ctx, creds)
	if err != nil {
		return false, "撤单失败: " + err.Error()
	}
	if err := tctx.CancelOrder(ctx, oid); err != nil {
		return false, "撤单失败: " + err.Error()
	}
	return true, "撤单已提交"
}

type quoteHTTPResp struct {
	List []struct {
		Symbol    string `json:"symbol"`
		LastDone  string `json:"last_done"`
		PrevClose string `json:"prev_close"`
	} `json:"list"`
}

func (s *SDKBroker) RealtimeQuotes(ctx context.Context, creds Creds, symbols []string, market string) ([]Quote, error) {
	if !creds.Configured() || len(symbols) == 0 {
		return nil, nil
	}
	client, err := acquireTradeHTTPCtx(ctx, creds)
	if err != nil {
		return nil, err
	}
	normalized := make([]string, 0, len(symbols))
	seen := map[string]struct{}{}
	for _, raw := range symbols {
		lb := ToLongbridgeSymbol(raw, market)
		if lb == "" {
			continue
		}
		if _, ok := seen[lb]; ok {
			continue
		}
		seen[lb] = struct{}{}
		normalized = append(normalized, lb)
	}
	if len(normalized) == 0 {
		return nil, nil
	}
	q := url.Values{}
	q.Set("symbol", strings.Join(normalized, ","))
	var resp quoteHTTPResp
	if err := client.Get(ctx, "/v1/quote/quote", q, &resp); err != nil {
		return nil, err
	}
	out := make([]Quote, 0, len(resp.List))
	for _, row := range resp.List {
		last := parseFloat(row.LastDone)
		out = append(out, Quote{
			Symbol:    row.Symbol,
			LastDone:  last,
			Last:      last,
			PrevClose: parseFloat(row.PrevClose),
		})
	}
	return out, nil
}

func (s *SDKBroker) SubmitOrder(ctx context.Context, creds Creds, req SubmitReq) SubmitResult {
	if s == nil || s.HaltCheck == nil {
		return SubmitResult{Configured: creds.Configured(), OK: false, Message: "停机状态校验未配置(Fail-Closed)，已阻断下单"}
	}
	h, err := s.HaltCheck(ctx)
	if err != nil {
		return SubmitResult{Configured: creds.Configured(), OK: false, Message: "停机状态校验异常(Fail-Closed)，已阻断下单: " + err.Error()}
	}
	if reason := HaltBlockReason(h); reason != "" {
		return SubmitResult{Configured: creds.Configured(), OK: false, Message: reason}
	}
	if !creds.Configured() {
		return SubmitResult{Configured: false, OK: false, Message: "长桥凭据未配置"}
	}
	ot := NormalizeOrderType(req.OrderType)
	price := req.Price
	_, realMarket := ParseSymbolMarket(req.Symbol, req.Market)
	lb := ToLongbridgeSymbol(req.Symbol, realMarket)
	outside := ""
	if IsUSListed(lb, realMarket) {
		mode := USOutsideRTHMode(time.Time{})
		outside = mode
		// US extended/overnight hours prohibit pure market orders (MO).
		// Convert to a collared limit order if reference price is provided, otherwise reject cleanly.
		if ot == "MO" && !IsUSRegularSessionOpen(time.Now().In(usLocation)) {
			if price > 0 {
				ot = "LO"
				price = CollarLimitPrice(price, req.Side, "US", 0.015)
			} else {
				return SubmitResult{Configured: true, OK: false, Message: "美股非正盘时段不支持无价市价单(MO)，请使用带保护价的限价单(LO)"}
			}
		}
	}
	hasPrice := price > 0
	if msg := ValidateOrderInput(req.Symbol, req.Side, req.Quantity, ot, price, hasPrice); msg != "" {
		return SubmitResult{Configured: true, OK: false, Message: msg}
	}
	// FIX 2026-11-22 (T7): 数量必须为不小于 1 且不超过合理上限的整数，防止浮点截断与 uint64 溢出。
	if req.Quantity < 1 || req.Quantity > 1e9 || math.IsNaN(req.Quantity) || math.IsInf(req.Quantity, 0) || req.Quantity != math.Trunc(req.Quantity) {
		return SubmitResult{Configured: true, OK: false, Message: "下单数量必须为 1 到 10^9 之间的整数"}
	}
	var roundedLimit float64
	if ot != "MO" {
		roundedLimit = RoundLimitPrice(price, realMarket)
		if roundedLimit <= 0 || math.IsNaN(roundedLimit) || math.IsInf(roundedLimit, 0) {
			return SubmitResult{Configured: true, OK: false, Message: "限价单价格经价差取整后无效，已拒绝下单"}
		}
	}
	tctx, err := acquireTradeCtxCtx(ctx, creds)
	if err != nil {
		return SubmitResult{Configured: true, OK: false, Message: "下单失败: " + err.Error()}
	}

	side := trade.OrderSideBuy
	if NormalizeSide(req.Side) == "sell" {
		side = trade.OrderSideSell
	}
	params := &trade.SubmitOrder{
		Symbol:            lb,
		OrderType:         trade.OrderType(ot),
		Side:              side,
		SubmittedQuantity: uint64(req.Quantity),
		TimeInForce:       trade.TimeTypeDay,
		Remark:            strings.TrimSpace(req.ClientOrderID),
	}
	if ot != "MO" {
		pxD, ok := decFromFloatSafe(roundedLimit)
		if !ok || pxD.Sign() <= 0 {
			return SubmitResult{Configured: true, OK: false, Message: "限价单价格无效，已拒绝下单"}
		}
		params.SubmittedPrice = pxD
	}
	if IsUSListed(lb, realMarket) {
		if outside == "overnight" {
			params.OutsideRTH = trade.OutsideRTHOvernight
		} else {
			params.OutsideRTH = trade.OutsideRTHAny
		}
	}
	orderID, err := tctx.SubmitOrder(ctx, params)
	if err != nil {
		msg := err.Error()
		unknown := isAmbiguousTransportErr(err)
		return SubmitResult{Configured: true, OK: false, Unknown: unknown, Message: "下单失败: " + msg}
	}
	return SubmitResult{
		Configured: true,
		OK:         true,
		OrderID:    orderID,
		Symbol:     lb,
		OutsideRTH: outside,
		Message:    "下单已提交",
	}
}

// isAmbiguousTransportErr 判断下单错误是否属于"结果未知"（券商侧可能已受理）。
// FIX 2026-11-22 (T3): 覆盖 ctx 取消 / 超时、net.Error、连接中断与网关 5xx；
// 宁可误判为 unknown（调用方据此阻止重复下单并等待对账），也不要把已受理的委托当作 rejected。
func isAmbiguousTransportErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	low := strings.ToLower(err.Error())
	for _, kw := range []string{
		"timeout", "deadline exceeded", "context canceled", "eof", "connection reset", "broken pipe",
		"connection closed", "server closed", "bad gateway", "service unavailable", "gateway timeout",
		"status code: 500", "status code: 502", "status code: 503", "status code: 504",
		"http 500", "http 502", "http 503", "http 504",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func orderStatusLabel(status string) string {
	text := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(status, "_", ""), " ", ""))
	checks := []struct{ key, label string }{
		{"partialfilled", "部分成交"},
		{"waittocancel", "待撤"},
		{"waittonew", "待报"},
		{"submitted", "已提交"},
		{"cancelled", "已撤"},
		{"canceled", "已撤"},
		{"rejected", "已拒绝"},
		{"expired", "已过期"},
		{"filled", "已成交"},
	}
	for _, c := range checks {
		if strings.Contains(text, c.key) {
			return c.label
		}
	}
	if text == "new" || text == "notreported" {
		return "待成交"
	}
	if status == "" {
		return "--"
	}
	return status
}

func isOpenStatus(status string) bool {
	return IsOpenOrderStatus(status)
}

// HaltState is the Redis sfp:trade:halt payload.
type HaltState struct {
	Halted bool   `json:"halted"`
	Reason string `json:"reason"`
	By     any    `json:"by"`
	At     string `json:"at"`
}

// ParseHalt parses sfp:trade:halt JSON with Fail-Closed semantics:
// corrupt non-empty payloads are treated as halted instead of silently allowing orders.
func ParseHalt(raw string) HaltState {
	if strings.TrimSpace(raw) == "" {
		return HaltState{}
	}
	var h HaltState
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		return HaltState{Halted: true, Reason: "停机配置解析异常(Fail-Closed)"}
	}
	return h
}

func HaltBlockReason(h HaltState) string {
	if !h.Halted {
		return ""
	}
	extra := strings.TrimSpace(h.Reason)
	if extra != "" {
		return "紧急停机中，禁止新委托：" + extra
	}
	return "紧急停机中，禁止新委托"
}
