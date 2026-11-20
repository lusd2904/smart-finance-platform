package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

type TradeRepo interface {
	LoadCreds(ctx context.Context, userID int) (tradeexec.Creds, error)
	LoadSettings(ctx context.Context, userID int) tradeexec.UserSettings
	SaveAutoSettings(ctx context.Context, userID int, enabled bool, dailyBuyRatio, maxSymbolPct float64) error
	RecordOrderIntent(ctx context.Context, clientOrderID string, userID int, market, symbol, side, orderType string, qty, price float64, status, brokerOrderID, message string) error
}

const (
	userTradeLockTTL  = 15 * time.Second
	idempotencyTTL    = 24 * time.Hour
	unlockLuaScript   = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
)

type haltUserCtxKey struct{}

// WithHaltUser binds userID to ctx so SDKBroker.HaltCheck can verify both global and user-level halts.
func WithHaltUser(ctx context.Context, userID int) context.Context {
	return context.WithValue(ctx, haltUserCtxKey{}, userID)
}

func haltUserFromCtx(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if uid, ok := ctx.Value(haltUserCtxKey{}).(int); ok && uid > 0 {
		return uid
	}
	if u := auth.UserFrom(ctx); u != nil && u.UserID > 0 {
		return int(u.UserID)
	}
	return 0
}

// UserHaltRedisKey returns the Redis key for per-user trading halt.
func UserHaltRedisKey(userID int) string {
	return fmt.Sprintf("sfp:trade:halt:user:%d", userID)
}

// UserLockRedisKey returns the Redis key for per-user trade serial lock.
func UserLockRedisKey(userID int) string {
	return fmt.Sprintf("sfp:trade:lock:user:%d", userID)
}

type Trade struct {
	Broker tradeexec.Broker
	Repo   TradeRepo
	Redis  *redis.Client
}

func (s *Trade) creds(ctx context.Context, userID int) (tradeexec.Creds, error) {
	return s.Repo.LoadCreds(ctx, userID)
}

func (s *Trade) readHaltKey(ctx context.Context, key string) (tradeexec.HaltState, error) {
	if s == nil || s.Redis == nil {
		return tradeexec.HaltState{Halted: true, Reason: "停机状态校验异常(Redis未初始化，Fail-Closed)"}, fmt.Errorf("redis client is nil")
	}
	raw, err := s.Redis.Get(ctx, key).Result()
	if err == redis.Nil {
		return tradeexec.HaltState{}, nil
	}
	if err != nil {
		return tradeexec.HaltState{Halted: true, Reason: "停机状态校验异常(Fail-Closed): " + err.Error()}, err
	}
	if strings.TrimSpace(raw) == "" {
		return tradeexec.HaltState{}, nil
	}
	return tradeexec.ParseHalt(raw), nil
}

// ReadGlobalHalt reads global sfp:trade:halt with Fail-Closed semantics (only redis.Nil is unhalted).
func (s *Trade) ReadGlobalHalt(ctx context.Context) (tradeexec.HaltState, error) {
	return s.readHaltKey(ctx, tradeexec.HaltRedisKey)
}

// CheckHalt verifies global halt and optional per-user halt with Fail-Closed semantics.
func (s *Trade) CheckHalt(ctx context.Context, userID int) (tradeexec.HaltState, error) {
	gh, err := s.ReadGlobalHalt(ctx)
	if err != nil || gh.Halted {
		return gh, err
	}
	if userID > 0 {
		uh, uerr := s.readHaltKey(ctx, UserHaltRedisKey(userID))
		if uerr != nil || uh.Halted {
			return uh, uerr
		}
	}
	return tradeexec.HaltState{}, nil
}

// BrokerHaltCheck satisfies SDKBroker.HaltCheck using context user ID when available.
func (s *Trade) BrokerHaltCheck(ctx context.Context) (tradeexec.HaltState, error) {
	return s.CheckHalt(ctx, haltUserFromCtx(ctx))
}

// ReadHalt checks global halt and optional user-level halt (Fail-Closed).
func (s *Trade) ReadHalt(ctx context.Context, userID ...int) tradeexec.HaltState {
	uid := 0
	if len(userID) > 0 {
		uid = userID[0]
	}
	h, _ := s.CheckHalt(ctx, uid)
	return h
}

// WriteHalt persists global or per-user halt state and returns any Redis write error.
func (s *Trade) WriteHalt(ctx context.Context, halted bool, reason string, userID int, global ...bool) (tradeexec.HaltState, error) {
	if s == nil || s.Redis == nil {
		return tradeexec.HaltState{}, fmt.Errorf("redis client is nil")
	}
	isGlobal := true
	if len(global) > 0 {
		isGlobal = global[0]
	}
	key := tradeexec.HaltRedisKey
	if !isGlobal {
		if userID <= 0 {
			return tradeexec.HaltState{}, fmt.Errorf("无法识别用户，不能写入用户级停机状态")
		}
		key = UserHaltRedisKey(userID)
	}
	payload := tradeexec.HaltState{
		Halted: halted,
		Reason: strings.TrimSpace(reason),
		By:     userID,
		At:     tradeexec.BeijingNow(),
	}
	if halted && payload.Reason == "" {
		if isGlobal {
			payload.Reason = "紧急停机"
		} else {
			payload.Reason = "账户紧急停机"
		}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return tradeexec.HaltState{}, err
	}
	if err := s.Redis.Set(ctx, key, string(b), 0).Err(); err != nil {
		return tradeexec.HaltState{}, err
	}
	return payload, nil
}

func (s *Trade) Account(ctx context.Context, userID int) (map[string]interface{}, error) {
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	acc, err := s.Broker.AccountBalance(ctx, creds)
	if err != nil {
		return nil, tradeexec.ClassifyBrokerError(err)
	}
	return tradeexec.FlattenAccount(acc), nil
}

func (s *Trade) Positions(ctx context.Context, userID int) (map[string]interface{}, error) {
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !creds.Configured() {
		return map[string]interface{}{"configured": false, "message": "长桥凭据未配置", "positions": []interface{}{}}, nil
	}
	positions, err := s.Broker.Positions(ctx, creds)
	if err != nil {
		return nil, tradeexec.ClassifyBrokerError(err)
	}
	byMarket := map[string][]string{}
	seen := map[string]struct{}{}
	for _, p := range positions {
		if p.Symbol == "" {
			continue
		}
		code, mkt := tradeexec.ParseSymbolMarket(p.Symbol, "US")
		lb := tradeexec.ToLongbridgeSymbol(code, mkt)
		key := mkt + "|" + lb
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		byMarket[mkt] = append(byMarket[mkt], lb)
	}
	var quotes []tradeexec.Quote
	for mkt, syms := range byMarket {
		if q, qerr := s.Broker.RealtimeQuotes(ctx, creds, syms, mkt); qerr == nil {
			quotes = append(quotes, q...)
		}
	}
	return map[string]interface{}{
		"configured":   true,
		"positions":    tradeexec.MergePositionQuotes(positions, quotes),
		"quotesSource": "longbridge",
	}, nil
}

func (s *Trade) Orders(ctx context.Context, userID int, scope string) (map[string]interface{}, error) {
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !creds.Configured() {
		return map[string]interface{}{"configured": false, "message": "长桥凭据未配置", "orders": []interface{}{}}, nil
	}
	var orders []tradeexec.Order
	if strings.EqualFold(scope, "history") {
		orders, err = s.Broker.HistoryOrders(ctx, creds, 100)
	} else {
		orders, err = s.Broker.TodayOrders(ctx, creds)
	}
	if err != nil {
		return nil, err
	}
	return tradeexec.OrdersPayload(orders), nil
}

func (s *Trade) OrderDetail(ctx context.Context, userID int, orderID string) (map[string]interface{}, error) {
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !creds.Configured() {
		return map[string]interface{}{"configured": false, "ok": false, "message": "长桥凭据未配置", "order": nil}, nil
	}
	order, scope, found, err := s.Broker.FindOrder(ctx, creds, orderID)
	if err != nil {
		return nil, err
	}
	if !found {
		return map[string]interface{}{"configured": true, "ok": false, "message": "未找到该订单", "order": nil}, nil
	}
	return map[string]interface{}{
		"configured": true,
		"ok":         true,
		"scope":      scope,
		"order":      tradeexec.OrderToMap(order),
	}, nil
}

func (s *Trade) RealtimeQuotes(ctx context.Context, userID int, symbols []string, market string) (map[string]interface{}, error) {
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !creds.Configured() {
		return map[string]interface{}{"configured": false, "quotes": []interface{}{}, "message": "长桥凭据未配置"}, nil
	}
	if len(symbols) == 0 {
		return map[string]interface{}{"configured": true, "quotes": []interface{}{}, "message": "标的列表为空"}, nil
	}
	quotes, err := s.Broker.RealtimeQuotes(ctx, creds, symbols, market)
	if err != nil {
		return nil, err
	}
	items := make([]map[string]interface{}, 0, len(quotes))
	for _, q := range quotes {
		last := q.LastDone
		if last == 0 {
			last = q.Last
		}
		items = append(items, map[string]interface{}{
			"symbol":    q.Symbol,
			"lastDone":  last,
			"last":      last,
			"prevClose": q.PrevClose,
		})
	}
	return map[string]interface{}{"configured": true, "quotes": items}, nil
}

type SubmitInput struct {
	Symbol        string
	Side          string
	Quantity      float64
	OrderType     string
	Price         float64
	HasPrice      bool
	Market        string
	ClientOrderID string
}

// SubmitManualOrder acquires per-user lock, enforces idempotency and Fail-Closed halt checks,
// fetches mandatory live reference prices, validates risk caps, and submits the order.
func (s *Trade) SubmitManualOrder(ctx context.Context, userID int, in SubmitInput) (map[string]interface{}, error) {
	return s.SubmitOrder(ctx, userID, in)
}

func (s *Trade) SubmitOrder(ctx context.Context, userID int, in SubmitInput) (map[string]interface{}, error) {
	if userID <= 0 {
		return nil, fmt.Errorf("无法识别当前用户")
	}
	if s.Redis == nil {
		return map[string]interface{}{
			"configured": false,
			"ok":         false,
			"blocked":    true,
			"message":    "停机状态校验异常(Redis未初始化，Fail-Closed)",
		}, nil
	}

	lockKey := UserLockRedisKey(userID)
	lockToken := uuid.NewString()
	locked, err := s.Redis.SetNX(ctx, lockKey, lockToken, userTradeLockTTL).Result()
	if err != nil {
		return nil, fmt.Errorf("获取账户交易锁失败: %w", err)
	}
	if !locked {
		return map[string]interface{}{
			"configured": true,
			"ok":         false,
			"blocked":    true,
			"message":    "该账户正在处理另一笔委托，请稍后重试",
			"reason":     "该账户正在处理另一笔委托，请稍后重试",
		}, nil
	}
	defer func() {
		_, _ = s.Redis.Eval(context.Background(), unlockLuaScript, []string{lockKey}, lockToken).Result()
	}()

	clientOrderID := strings.TrimSpace(in.ClientOrderID)
	idemKey := ""
	if clientOrderID != "" {
		idemKey = fmt.Sprintf("sfp:trade:idem:user:%d:%s", userID, clientOrderID)
		cachedRaw, gerr := s.Redis.Get(ctx, idemKey).Result()
		if gerr == nil && strings.TrimSpace(cachedRaw) != "" {
			var cached map[string]interface{}
			if json.Unmarshal([]byte(cachedRaw), &cached) == nil && cached != nil {
				cached["idempotent"] = true
				return cached, nil
			}
		} else if gerr != nil && gerr != redis.Nil {
			return nil, fmt.Errorf("幂等校验失败: %w", gerr)
		}
	}

	halt := s.ReadHalt(ctx, userID)
	if block := tradeexec.HaltBlockReason(halt); block != "" {
		return map[string]interface{}{
			"configured": true,
			"ok":         false,
			"blocked":    true,
			"message":    block,
			"reason":     block,
		}, nil
	}

	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	settings := s.Repo.LoadSettings(ctx, userID)
	snap, err := tradeexec.LoadBrokerSnapshot(ctx, s.Broker, creds)
	if err != nil {
		return nil, err
	}

	fx := tradeexec.NewFxRates()
	if fxQuotes, qerr := s.Broker.RealtimeQuotes(ctx, creds, []string{"USDHKD", "USDCNH"}, "US"); qerr == nil {
		fx.USDHKD, fx.Sources["USDHKD"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDHKD", tradeexec.FallbackUSDHKD)
		fx.USDCNY, fx.Sources["USDCNH"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDCNH", tradeexec.FallbackUSDCNY)
	}

	// Always query live reference quote to enforce the 15% fat-finger collar even when limit price is specified.
	quotes, _ := s.Broker.RealtimeQuotes(ctx, creds, []string{in.Symbol}, in.Market)
	last := tradeexec.QuoteLastForSymbol(quotes, in.Symbol, in.Market, 1)
	if last <= 0 {
		if pos := tradeexec.MatchPosition(snap.Positions, in.Symbol, in.Market); pos != nil && pos.LastPrice > 0 {
			last = pos.LastPrice
		}
	}
	if last <= 0 && strings.EqualFold(strings.TrimSpace(in.OrderType), "MO") {
		msg := "未能获取实时参考价，为保护资金安全拒绝无参考市价单"
		return map[string]interface{}{
			"configured": creds.Configured(),
			"ok":         false,
			"blocked":    true,
			"message":    msg,
			"reason":     msg,
		}, nil
	}

	eval := tradeexec.EvaluateManualOrder(snap.Account, snap.Positions, snap.TodayOrders, tradeexec.ManualEvalInput{
		Symbol: in.Symbol, Side: in.Side, Quantity: in.Quantity, Price: in.Price, Market: in.Market,
		Settings: settings, Fx: fx, Halted: halt,
	}, last)
	if !eval.OK {
		return map[string]interface{}{
			"configured": creds.Configured(),
			"ok":         false,
			"blocked":    true,
			"message":    eval.Message,
			"reason":     eval.Reason,
		}, nil
	}

	reqPrice := in.Price
	if reqPrice <= 0 && last > 0 && strings.EqualFold(strings.TrimSpace(in.OrderType), "MO") {
		reqPrice = last
	}
	submitCtx := WithHaltUser(ctx, userID)
	res := s.Broker.SubmitOrder(submitCtx, creds, tradeexec.SubmitReq{
		Symbol: in.Symbol, Side: in.Side, Quantity: in.Quantity,
		OrderType: in.OrderType, Price: reqPrice, Market: in.Market,
		ClientOrderID: clientOrderID,
	})
	out := map[string]interface{}{
		"configured": res.Configured,
		"ok":         res.OK,
		"message":    res.Message,
	}
	if res.Unknown {
		out["unknown"] = true
	}
	if res.OrderID != "" {
		out["orderId"] = res.OrderID
	}
	if res.Symbol != "" {
		out["symbol"] = res.Symbol
	}
	if res.OutsideRTH != "" {
		out["outsideRth"] = res.OutsideRTH
	}

	if idemKey != "" && (res.OK || res.Unknown) {
		if raw, merr := json.Marshal(out); merr == nil {
			_ = s.Redis.Set(ctx, idemKey, string(raw), idempotencyTTL).Err()
		}
		status := "submitted"
		if res.Unknown {
			status = "unknown"
		}
		_ = s.Repo.RecordOrderIntent(ctx, clientOrderID, userID, in.Market, in.Symbol, in.Side, in.OrderType, in.Quantity, reqPrice, status, res.OrderID, res.Message)
	}
	return out, nil
}

func (s *Trade) CancelOrder(ctx context.Context, userID int, orderID string) (map[string]interface{}, error) {
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	ok, msg := s.Broker.CancelOrder(ctx, creds, orderID)
	return map[string]interface{}{"configured": creds.Configured(), "ok": ok, "message": msg}, nil
}

func (s *Trade) AutoStatus(ctx context.Context, userID int) (map[string]interface{}, error) {
	settings := s.Repo.LoadSettings(ctx, userID)
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	configured := creds.Configured()
	halt := s.ReadHalt(ctx, userID)
	submitAllowed, submitReason := tradeexec.ResolveSubmitPermission(true, configured, settings.AutoTradeEnabled)
	if block := tradeexec.HaltBlockReason(halt); block != "" {
		submitAllowed = false
		submitReason = block
	}
	fx := tradeexec.NewFxRates()
	netAssets := 0.0
	if configured {
		if fxQuotes, qerr := s.Broker.RealtimeQuotes(ctx, creds, []string{"USDHKD", "USDCNH"}, "US"); qerr == nil {
			fx.USDHKD, fx.Sources["USDHKD"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDHKD", tradeexec.FallbackUSDHKD)
			fx.USDCNY, fx.Sources["USDCNH"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDCNH", tradeexec.FallbackUSDCNY)
		}
		acc, err := s.Broker.AccountBalance(ctx, creds)
		if err == nil {
			netAssets = tradeexec.PickNetAssets(acc, fx)
		}
	}
	maxDaily := tradeexec.DailyBuyCap(netAssets, settings.DailyBuyRatio)
	maxSymbol := tradeexec.SymbolPositionCap(netAssets, settings.MaxSymbolPositionPct)
	todayOrders := 0
	todayNotional := 0.0
	if configured {
		orders, err := s.Broker.TodayOrders(ctx, creds)
		if err == nil {
			todayOrders, todayNotional = tradeexec.TodayBuyNotionalFromOrdersUSD(orders, fx)
		}
	}
	msg := ""
	if !configured {
		msg = "长桥凭据未配置，自动交易仅扫描、不会下单"
	} else if !settings.AutoTradeEnabled {
		msg = "自动交易未开启，仅扫描不下单"
	}
	return map[string]interface{}{
		"configured":        configured,
		"message":           msg,
		"autoTradeEnabled":  settings.AutoTradeEnabled,
		"submitAllowed":     submitAllowed,
		"submitBlockReason": submitReason,
		"guardrails": map[string]interface{}{
			"todayOrdersCount":       todayOrders,
			"maxDailyOrders":         10,
			"todayNotionalAmount":    todayNotional,
			"maxDailyNotionalAmount": maxDaily,
			"dailyBuyRatio":          settings.DailyBuyRatio,
			"maxSymbolPositionPct":   settings.MaxSymbolPositionPct,
			"maxPerSymbolNotional":   maxSymbol,
			"halted":                 halt.Halted,
			"isOrderLimitReached":    todayOrders >= 10,
			"isAmountLimitReached":   todayNotional >= maxDaily,
		},
		"config": map[string]interface{}{
			"autoTradeEnabled":     settings.AutoTradeEnabled,
			"dailyBuyRatio":        settings.DailyBuyRatio,
			"maxSymbolPositionPct": settings.MaxSymbolPositionPct,
		},
	}, nil
}

func (s *Trade) SaveAutoSettings(ctx context.Context, userID int, enabled bool, dailyBuyRatio, maxSymbolPct float64) (map[string]interface{}, error) {
	if err := s.Repo.SaveAutoSettings(ctx, userID, enabled, dailyBuyRatio, maxSymbolPct); err != nil {
		return nil, err
	}
	return s.AutoStatus(ctx, userID)
}
