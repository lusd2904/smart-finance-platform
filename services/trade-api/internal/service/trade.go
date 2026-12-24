package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/repo"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

// HaltStore persists and reads authoritative trading halt state from MySQL trade_halt_state.
type HaltStore interface {
	ReadHaltState(ctx context.Context, haltKey string) (sharedhalt.State, bool, error)
	WriteHaltState(ctx context.Context, haltKey string, st sharedhalt.State) error
}

type todayLocalExposureLoader interface {
	LoadTodayLocalBuyRecords(ctx context.Context, userID int) ([]tradeexec.LocalBuyRecord, error)
}

type TradeRepo interface {
	LoadCreds(ctx context.Context, userID int) (tradeexec.Creds, error)
	ListPositionExitStates(ctx context.Context, userID int) ([]repo.PositionExitState, error)
	LoadSettings(ctx context.Context, userID int) (tradeexec.UserSettings, error)
	SaveAutoSettings(ctx context.Context, userID int, enabled bool, dailyBuyRatio, maxSymbolPct float64) error
	CreatePendingOrderIntent(ctx context.Context, clientOrderID string, userID int, market, symbol, side, orderType string, qty, price float64, message string) error
	UpdateOrderIntent(ctx context.Context, clientOrderID string, userID int, status, brokerOrderID, message string) error
}

var orderRateScript = redis.NewScript(httpx.FixedWindowLuaScript)

type tradeRateCounter struct{ rdb *redis.Client }

func (c tradeRateCounter) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	return orderRateScript.Run(ctx, c.rdb, []string{key}, ttl.Milliseconds()).Int64()
}

const (
	// FIX 2026-11-22 (T2c): 下单路径需串行调用多次券商接口，锁 TTL 由 15s 提高到 60s 并由看门狗续期。
	userTradeLockTTL = 60 * time.Second
	idempotencyTTL   = 24 * time.Hour
	// keylessDedupeTTL：请求未携带 Idempotency-Key 时，按订单内容指纹做短窗口防重（T2a）。
	keylessDedupeTTL  = 30 * time.Second
	idemPendingMarker = `{"status":"pending"}`
	unlockLuaScript   = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) else return 0 end`
	renewLuaScript    = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("PEXPIRE", KEYS[1], ARGV[2]) else return 0 end`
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
	Broker  tradeexec.Broker
	Repo    TradeRepo
	HaltDB  HaltStore
	Redis   *redis.Client
	Metrics *metrics.Registry
}

func (s *Trade) creds(ctx context.Context, userID int) (tradeexec.Creds, error) {
	return s.Repo.LoadCreds(ctx, userID)
}

func (s *Trade) haltStore() HaltStore {
	if s == nil {
		return nil
	}
	if s.HaltDB != nil {
		return s.HaltDB
	}
	if hs, ok := s.Repo.(HaltStore); ok {
		return hs
	}
	return nil
}

func (s *Trade) haltCheckArgs() (sharedhalt.ReadFunc, sharedhalt.IsMissFunc, sharedhalt.DBReadFunc) {
	var readFn sharedhalt.ReadFunc
	if s != nil && s.Redis != nil {
		readFn = func(c context.Context, key string) (string, error) {
			return s.Redis.Get(c, key).Result()
		}
	}
	isMiss := func(err error) bool {
		return errors.Is(err, redis.Nil)
	}
	var dbRead sharedhalt.DBReadFunc
	if hs := s.haltStore(); hs != nil {
		dbRead = hs.ReadHaltState
	}
	return readFn, isMiss, dbRead
}

func toTradeExecHalt(st sharedhalt.State) tradeexec.HaltState {
	return tradeexec.HaltState{
		Halted: st.Halted,
		Reason: st.Reason,
		By:     st.By,
		At:     st.At,
	}
}

// ReadGlobalHalt reads global sfp:trade:halt with Fail-Closed semantics via
// sfpshared/halt.ReadFailClosedWithDB (Redis cache + MySQL trade_halt_state fallback).
func (s *Trade) ReadGlobalHalt(ctx context.Context) (tradeexec.HaltState, error) {
	readFn, isMiss, dbRead := s.haltCheckArgs()
	st, err := sharedhalt.ReadFailClosedWithDB(ctx, readFn, isMiss, dbRead)
	return toTradeExecHalt(st), err
}

// CheckHalt verifies global halt and optional per-user halt with Fail-Closed semantics
// via sfpshared/halt.ReadFailClosedWithDB (Redis cache + MySQL trade_halt_state fallback).
func (s *Trade) CheckHalt(ctx context.Context, userID int) (tradeexec.HaltState, error) {
	readFn, isMiss, dbRead := s.haltCheckArgs()
	var (
		st  sharedhalt.State
		err error
	)
	if userID > 0 {
		st, err = sharedhalt.ReadFailClosedWithDB(ctx, readFn, isMiss, dbRead, int64(userID))
	} else {
		st, err = sharedhalt.ReadFailClosedWithDB(ctx, readFn, isMiss, dbRead)
	}
	return toTradeExecHalt(st), err
}

// BrokerHaltCheck satisfies SDKBroker.HaltCheck using context user ID when available.
func (s *Trade) BrokerHaltCheck(ctx context.Context) (tradeexec.HaltState, error) {
	uid := haltUserFromCtx(ctx)
	if uid == 0 {
		uid = int(tradeexec.HaltUserIDFromContext(ctx))
	}
	return s.CheckHalt(ctx, uid)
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

// WriteHalt persists global or per-user halt state to MySQL trade_halt_state (source of truth)
// and synchronizes the Redis cache. Any MySQL write failure fails closed and returns an error.
func (s *Trade) WriteHalt(ctx context.Context, halted bool, reason string, userID int, global ...bool) (tradeexec.HaltState, error) {
	if s == nil {
		return tradeexec.HaltState{}, fmt.Errorf("trade service is nil")
	}
	hs := s.haltStore()
	if hs == nil && s.Redis == nil {
		return tradeexec.HaltState{}, fmt.Errorf("redis client is nil")
	}
	isGlobal := true
	if len(global) > 0 {
		isGlobal = global[0]
	}
	key := sharedhalt.GlobalKey
	if !isGlobal {
		if userID <= 0 {
			return tradeexec.HaltState{}, fmt.Errorf("无法识别用户，不能写入用户级停机状态")
		}
		key = sharedhalt.UserKey(int64(userID))
	}
	trimmedReason := strings.TrimSpace(reason)
	if halted && trimmedReason == "" {
		if isGlobal {
			trimmedReason = "紧急停机"
		} else {
			trimmedReason = "账户紧急停机"
		}
	}
	byStr := strconv.Itoa(userID)
	nowUTC := time.Now().UTC().Format(time.RFC3339)
	st := sharedhalt.State{
		Halted: halted,
		Reason: trimmedReason,
		By:     byStr,
		At:     nowUTC,
	}
	if hs != nil {
		if err := hs.WriteHaltState(ctx, key, st); err != nil {
			return tradeexec.HaltState{}, fmt.Errorf("持久化停机状态失败: %w", err)
		}
	}
	payload := tradeexec.HaltState{
		Halted: st.Halted,
		Reason: st.Reason,
		By:     byStr,
		At:     st.At,
	}
	if s.Redis == nil {
		return tradeexec.HaltState{}, fmt.Errorf("redis client is nil")
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return tradeexec.HaltState{}, err
	}
	if err := s.Redis.Set(ctx, key, string(b), 0).Err(); err != nil {
		if halted {
			delCtx, delCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = s.Redis.Del(delCtx, key).Err()
			delCancel()
		}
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

func (s *Trade) PositionExitStates(ctx context.Context, userID int) ([]repo.PositionExitState, error) {
	if userID <= 0 {
		return nil, fmt.Errorf("invalid user ID")
	}
	if s == nil || s.Repo == nil {
		return nil, fmt.Errorf("trade repo is nil")
	}
	return s.Repo.ListPositionExitStates(ctx, userID)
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
		return nil, tradeexec.ClassifyBrokerError(err)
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
		return nil, tradeexec.ClassifyBrokerError(err)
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
		return nil, tradeexec.ClassifyBrokerError(err)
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

type sentimentGuardChecker interface {
	CheckSentimentGuard(ctx context.Context, userID int, symbol, market string) (bool, string)
}

type SubmitInput struct {
	Symbol               string
	Side                 string
	Quantity             float64
	OrderType            string
	Price                float64
	HasPrice             bool
	Market               string
	ClientOrderID        string
	IgnoreSentimentGuard bool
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
	if conflict := tradeexec.ValidateSymbolMarketConflict(in.Symbol, in.Market); conflict != "" {
		return map[string]interface{}{
			"configured": true,
			"ok":         false,
			"blocked":    true,
			"message":    conflict,
			"reason":     conflict,
		}, nil
	}
	if vmsg := tradeexec.ValidateOrderInputWithMarket(in.Symbol, in.Market, in.Side, in.Quantity, in.OrderType, in.Price, in.HasPrice); vmsg != "" {
		return map[string]interface{}{
			"configured": true,
			"ok":         false,
			"blocked":    true,
			"message":    vmsg,
			"reason":     vmsg,
		}, nil
	}
	if s.Redis == nil {
		return map[string]interface{}{
			"configured": false,
			"ok":         false,
			"blocked":    true,
			"message":    "停机状态校验异常(Redis未初始化，Fail-Closed)",
		}, nil
	}

	if s.orderRateLimited(ctx, userID) {
		return map[string]interface{}{
			"configured": true,
			"ok":         false,
			"blocked":    true,
			"message":    "下单过于频繁，请稍后再试",
			"reason":     "下单过于频繁，请稍后再试",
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
		uCtx, uCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = s.Redis.Eval(uCtx, unlockLuaScript, []string{lockKey}, lockToken).Result()
		uCancel()
	}()
	renewCtx, stopRenew := s.startLockRenewal(ctx, lockKey, lockToken)
	defer stopRenew()

	// FIX 2026-11-22 (T2a/T2b): 幂等键强制化 + SETNX 预占 pending。
	// - 携带 Idempotency-Key：按 user+key 预占 24h；
	// - 未携带：服务端生成 clientOrderID（用于券商 Remark 与对账），并按订单内容指纹做 30s 短窗口防重。
	clientOrderID := strings.TrimSpace(in.ClientOrderID)
	idemTTL := idempotencyTTL
	var idemKey string
	if clientOrderID != "" {
		idemKey = fmt.Sprintf("sfp:trade:idem:user:%d:%s", userID, clientOrderID)
	} else {
		clientOrderID = "srv" + strings.ReplaceAll(uuid.NewString(), "-", "")
		idemKey = fmt.Sprintf("sfp:trade:idem:user:%d:fp:%s", userID, orderFingerprint(in))
		idemTTL = keylessDedupeTTL
	}
	reserved, rerr := s.Redis.SetNX(renewCtx, idemKey, idemPendingMarker, idemTTL).Result()
	if rerr != nil {
		return nil, fmt.Errorf("幂等校验失败: %w", rerr)
	}
	if !reserved {
		return s.idempotentReplay(renewCtx, idemKey)
	}
	// 未真正提交到券商（被停机 / 风控拦截 / 出错）时释放预占，允许用同一个键重试。
	keepReservation := false
	defer func() {
		if !keepReservation {
			relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			_ = s.Redis.Del(relCtx, idemKey).Err()
			relCancel()
		}
	}()

	halt := s.ReadHalt(renewCtx, userID)
	if block := tradeexec.HaltBlockReason(halt); block != "" {
		return map[string]interface{}{
			"configured": true,
			"ok":         false,
			"blocked":    true,
			"message":    block,
			"reason":     block,
		}, nil
	}
	if !in.IgnoreSentimentGuard && tradeexec.IsBuySide(in.Side) {
		if sg, ok := s.Repo.(sentimentGuardChecker); ok {
			if blocked, guardReason := sg.CheckSentimentGuard(renewCtx, userID, in.Symbol, in.Market); blocked {
				return map[string]interface{}{
					"configured": true,
					"ok":         false,
					"blocked":    true,
					"message":    guardReason,
					"reason":     guardReason,
				}, nil
			}
		}
	}

	creds, err := s.creds(renewCtx, userID)
	if err != nil {
		return nil, err
	}
	settings, err := s.Repo.LoadSettings(renewCtx, userID)
	if err != nil {
		return nil, fmt.Errorf("加载账户风控配置失败: %w", err)
	}
	snap, err := tradeexec.LoadBrokerSnapshot(renewCtx, s.Broker, creds)
	if err != nil {
		return nil, err
	}

	fx := tradeexec.NewFxRates()
	if fxQuotes, qerr := s.Broker.RealtimeQuotes(renewCtx, creds, []string{"USDHKD", "USDCNH"}, "US"); qerr == nil {
		fx.USDHKD, fx.Sources["USDHKD"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDHKD", tradeexec.FallbackUSDHKD)
		fx.USDCNY, fx.Sources["USDCNH"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDCNH", tradeexec.FallbackUSDCNY)
	}

	// Always query live reference quote to enforce the 15% fat-finger collar even when limit price is specified.
	quotes, _ := s.Broker.RealtimeQuotes(renewCtx, creds, []string{in.Symbol}, in.Market)
	last := tradeexec.QuoteLastForSymbol(quotes, in.Symbol, in.Market, 1)
	if last <= 0 {
		if pos := tradeexec.MatchPosition(snap.Positions, in.Symbol, in.Market); pos != nil && pos.LastPrice > 0 {
			last = pos.LastPrice
		}
	}
	// FIX 2026-11-22 (T8): 取不到参考价时，限价单同样无法做 15% 乌龙指校验、名义金额也会按用户报价低估，
	// 因此任何订单类型都拒绝（原先只拒绝市价单）。
	if last <= 0 {
		msg := "未能获取实时参考价，为保护资金安全拒绝下单"
		return map[string]interface{}{
			"configured": creds.Configured(),
			"ok":         false,
			"blocked":    true,
			"message":    msg,
			"reason":     msg,
		}, nil
	}

	var localRecords []tradeexec.LocalBuyRecord
	if loader, ok := s.Repo.(todayLocalExposureLoader); ok {
		recs, lerr := loader.LoadTodayLocalBuyRecords(renewCtx, userID)
		if lerr != nil {
			if tradeexec.IsBuySide(in.Side) {
				return nil, fmt.Errorf("加载当日委托敞口失败(Fail-Closed): %w", lerr)
			}
		} else {
			localRecords = recs
		}
	}
	exposure := tradeexec.MergeTodayBuyExposure(snap.TodayOrders, localRecords, fx)

	eval := tradeexec.EvaluateManualOrder(snap.Account, snap.Positions, snap.TodayOrders, tradeexec.ManualEvalInput{
		Symbol: in.Symbol, Side: in.Side, Quantity: in.Quantity, Price: in.Price, Market: in.Market,
		Settings: settings, Fx: fx, Halted: halt, TodayExposure: &exposure,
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
	if renewCtx.Err() != nil {
		return nil, fmt.Errorf("账户交易锁已失效或请求已取消，请重试")
	}
	// T2d: 先严格 INSERT pending 意向，冲突或落库失败则不下单（不再 ON DUPLICATE OVERWRITE）。
	if ierr := s.Repo.CreatePendingOrderIntent(renewCtx, clientOrderID, userID, in.Market, in.Symbol, in.Side, in.OrderType, in.Quantity, reqPrice, ""); ierr != nil {
		return nil, fmt.Errorf("委托意向落库失败，已取消下单: %w", ierr)
	}
	if renewCtx.Err() != nil {
		return nil, fmt.Errorf("账户交易锁已失效，请确认委托状态后重试")
	}
	keepReservation = true
	// T2b: 提交与结果写回不随客户端断开而取消（保留 ctx 中的用户信息用于停机校验）。
	submitCtx, submitCancel := context.WithTimeout(context.WithoutCancel(WithHaltUser(renewCtx, userID)), 30*time.Second)
	defer submitCancel()
	res := s.Broker.SubmitOrder(submitCtx, creds, tradeexec.SubmitReq{
		Symbol: in.Symbol, Side: in.Side, Quantity: in.Quantity,
		OrderType: in.OrderType, Price: reqPrice, Market: in.Market,
		ClientOrderID: clientOrderID,
	})
	out := map[string]interface{}{
		"configured":    res.Configured,
		"ok":            res.OK,
		"message":       res.Message,
		"clientOrderId": clientOrderID,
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

	status := "rejected"
	if res.OK {
		status = "submitted"
	} else if res.Unknown {
		status = "unknown" // T3: 交给对账按 Remark=clientOrderID 回查 TodayOrders
	}
	s.Metrics.IncCounter("sfp_orders_total", "outcome", status)
	// T2d: 所有结果（含被拒绝）都写回意向表，错误不再被吞掉。
	if ierr := s.Repo.UpdateOrderIntent(submitCtx, clientOrderID, userID, status, res.OrderID, res.Message); ierr != nil {
		log.Printf("trade: update order intent user=%d cid=%s status=%s failed: %v", userID, clientOrderID, status, ierr)
		out["intentWarning"] = "委托意向记录写入失败，请以券商委托列表为准"
	}
	if res.OK || res.Unknown {
		if raw, merr := json.Marshal(out); merr == nil {
			if serr := s.Redis.Set(submitCtx, idemKey, string(raw), idemTTL).Err(); serr != nil {
				// 写回失败时预占的 pending 标记仍在（TTL 内重试会得到"处理中"），不会重复下单。
				log.Printf("trade: write idempotency result user=%d cid=%s failed: %v", userID, clientOrderID, serr)
			}
		}
	} else {
		// 券商明确拒绝：未产生委托，释放预占以允许修正后重试。
		_ = s.Redis.Del(submitCtx, idemKey).Err()
	}
	return out, nil
}

// orderRateLimitPerMin 是单用户每分钟手动下单请求上限（S13e，应用层限流）。
const orderRateLimitPerMin = 20

// orderRateLimited 基于 Redis Lua 原子固定窗口计数；限流不是风控底线，Redis 异常时放行
// （停机校验、幂等预占仍为 Fail-Closed）。
func (s *Trade) orderRateLimited(ctx context.Context, userID int) bool {
	if s == nil || s.Redis == nil || userID <= 0 {
		return false
	}
	key := httpx.FixedWindowKey("sfp:trade:rl:order", userID, time.Minute, time.Now())
	allowed, _, err := httpx.AllowFixedWindow(ctx, tradeRateCounter{rdb: s.Redis}, key, orderRateLimitPerMin, time.Minute)
	if err != nil {
		return false
	}
	return !allowed
}

// idempotentReplay 返回已预占幂等键的结果：pending 表示同一委托仍在处理中。
func (s *Trade) idempotentReplay(ctx context.Context, idemKey string) (map[string]interface{}, error) {
	processing := map[string]interface{}{
		"configured": true,
		"ok":         false,
		"blocked":    true,
		"idempotent": true,
		"pending":    true,
		"message":    "该委托正在处理中，请勿重复提交",
		"reason":     "该委托正在处理中，请勿重复提交",
	}
	raw, err := s.Redis.Get(ctx, idemKey).Result()
	if err == redis.Nil {
		return processing, nil
	}
	if err != nil {
		return nil, fmt.Errorf("幂等校验失败: %w", err)
	}
	var cached map[string]interface{}
	if json.Unmarshal([]byte(raw), &cached) != nil || cached == nil {
		return processing, nil //nolint:nilerr // 缓存反序列化异常时安全视为仍在处理中，阻止重复下单
	}
	if st, _ := cached["status"].(string); st == "pending" {
		return processing, nil
	}
	cached["idempotent"] = true
	return cached, nil
}

// orderFingerprint 生成订单内容指纹（无 Idempotency-Key 时的短窗口防重键）。
func orderFingerprint(in SubmitInput) string {
	raw := fmt.Sprintf("%s|%s|%g|%s|%g|%s",
		strings.ToUpper(strings.TrimSpace(in.Symbol)), strings.ToUpper(strings.TrimSpace(in.Side)), in.Quantity,
		strings.ToUpper(strings.TrimSpace(in.OrderType)), in.Price, strings.ToUpper(strings.TrimSpace(in.Market)))
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:16])
}

// startLockRenewal 在下单期间定期续期用户交易锁（T2c）；若锁丢失或连续续期失败立即取消派生 ctx。
func (s *Trade) startLockRenewal(parent context.Context, lockKey, lockToken string) (context.Context, func()) {
	renewCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(userTradeLockTTL / 3)
		defer ticker.Stop()
		failCount := 0
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				rctx, rcancel := context.WithTimeout(context.Background(), 2*time.Second)
				val, err := s.Redis.Eval(rctx, renewLuaScript, []string{lockKey}, lockToken, userTradeLockTTL.Milliseconds()).Int64()
				rcancel()
				if err == nil && val == 0 {
					cancel()
					return
				}
				if err != nil {
					failCount++
					if failCount >= 2 {
						cancel()
						return
					}
					continue
				}
				failCount = 0
			}
		}
	}()
	var once sync.Once
	return renewCtx, func() {
		once.Do(func() {
			close(done)
			wg.Wait()
			cancel()
		})
	}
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
	settings, err := s.Repo.LoadSettings(ctx, userID)
	if err != nil {
		return nil, err
	}
	creds, err := s.creds(ctx, userID)
	if err != nil {
		return nil, err
	}
	configured := creds.Configured()
	gh, gerr := s.ReadGlobalHalt(ctx)
	halt := s.ReadHalt(ctx, userID)
	haltReason := ""
	haltScope := ""
	if halt.Halted {
		haltReason = halt.Reason
		if gerr != nil || gh.Halted {
			haltScope = "global"
		} else {
			haltScope = "user"
		}
	}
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
		var localRecords []tradeexec.LocalBuyRecord
		if loader, ok := s.Repo.(todayLocalExposureLoader); ok {
			if recs, lerr := loader.LoadTodayLocalBuyRecords(ctx, userID); lerr == nil {
				localRecords = recs
			}
		}
		orders, err := s.Broker.TodayOrders(ctx, creds)
		if err == nil {
			exp := tradeexec.MergeTodayBuyExposure(orders, localRecords, fx)
			todayOrders = exp.OrderCount
			todayNotional = exp.BuyNotionalUSD
		} else if len(localRecords) > 0 {
			exp := tradeexec.MergeTodayBuyExposure(nil, localRecords, fx)
			todayOrders = exp.OrderCount
			todayNotional = exp.BuyNotionalUSD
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
		"halted":            halt.Halted,
		"haltReason":        haltReason,
		"haltScope":         haltScope,
		"guardrails": map[string]interface{}{
			"todayOrdersCount":       todayOrders,
			"maxDailyOrders":         tradeexec.DefaultMaxDailyOrders, // T14
			"todayNotionalAmount":    todayNotional,
			"maxDailyNotionalAmount": maxDaily,
			"dailyBuyRatio":          settings.DailyBuyRatio,
			"maxSymbolPositionPct":   settings.MaxSymbolPositionPct,
			"maxPerSymbolNotional":   maxSymbol,
			"halted":                 halt.Halted,
			"haltReason":             haltReason,
			"haltScope":              haltScope,
			"isOrderLimitReached":    todayOrders >= tradeexec.DefaultMaxDailyOrders,
			"isAmountLimitReached":   maxDaily > 0 && todayNotional >= maxDaily,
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
