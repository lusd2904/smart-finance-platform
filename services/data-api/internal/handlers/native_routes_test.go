package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/cache"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

type memRedis struct {
	mu      sync.Mutex
	kv      map[string]string
	failGet bool
}

func newTestCache(t *testing.T) (*cache.Cache, *memRedis) {
	t.Helper()
	srv := &memRedis{kv: map[string]string{}}
	rdb := redis.NewClient(&redis.Options{
		Addr:     "mempipe:6379",
		Protocol: 2,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			cConn, sConn := net.Pipe()
			go srv.serveConn(sConn)
			return cConn, nil
		},
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return cache.NewWithClient(rdb), srv
}

func (m *memRedis) serveConn(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		args, err := readRESP(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		switch strings.ToUpper(args[0]) {
		case "HELLO":
			_, _ = conn.Write([]byte("-ERR unknown command 'HELLO'\r\n"))
		case "PING":
			_, _ = conn.Write([]byte("+PONG\r\n"))
		case "CLIENT", "SELECT":
			_, _ = conn.Write([]byte("+OK\r\n"))
		case "GET":
			m.mu.Lock()
			if m.failGet {
				m.mu.Unlock()
				_, _ = conn.Write([]byte("-ERR redis unavailable\r\n"))
				continue
			}
			v, ok := m.kv[args[1]]
			m.mu.Unlock()
			if !ok {
				_, _ = conn.Write([]byte("$-1\r\n"))
			} else {
				_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(v), v)
			}
		case "SET", "SETEX":
			m.mu.Lock()
			key := args[1]
			if strings.EqualFold(args[0], "SETEX") && len(args) >= 4 {
				m.kv[key] = args[3]
				m.mu.Unlock()
				_, _ = conn.Write([]byte("+OK\r\n"))
				continue
			}
			nx := false
			for i := 3; i < len(args); i++ {
				if strings.EqualFold(args[i], "NX") {
					nx = true
				}
			}
			_, exists := m.kv[key]
			if nx && exists {
				m.mu.Unlock()
				_, _ = conn.Write([]byte("$-1\r\n"))
			} else {
				m.kv[key] = args[2]
				m.mu.Unlock()
				_, _ = conn.Write([]byte("+OK\r\n"))
			}
		case "EVAL":
			m.mu.Lock()
			res := 0
			if len(args) >= 5 && m.kv[args[3]] == args[4] {
				if strings.Contains(args[1], "PEXPIRE") {
					res = 1
				} else {
					delete(m.kv, args[3])
					res = 1
				}
			}
			m.mu.Unlock()
			_, _ = fmt.Fprintf(conn, ":%d\r\n", res)
		default:
			_, _ = conn.Write([]byte("+OK\r\n"))
		}
	}
}

func readRESP(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		sz, err := strconv.Atoi(strings.TrimPrefix(hdr, "$"))
		if err != nil {
			return nil, err
		}
		buf := make([]byte, sz+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:sz]))
	}
	return args, nil
}

type fakeDailyStore struct {
	claimOK     bool
	claimErr    error
	claims      int
	updates     []dailyUpdate
	settings    tradeexec.UserSettings
	users       []int64
	credsByUser map[int64]tradeexec.Creds
}

type dailyUpdate struct {
	itemID  int64
	status  string
	orderID string
	errText string
	qty     int
}

func (f *fakeDailyStore) ClaimDailyListItem(ctx context.Context, itemID, userID int64) (bool, error) {
	f.claims++
	return f.claimOK, f.claimErr
}

func (f *fakeDailyStore) UpdateDailyListItem(ctx context.Context, itemID int64, status string, orderID, errText string, qty int) error {
	f.updates = append(f.updates, dailyUpdate{itemID: itemID, status: status, orderID: orderID, errText: errText, qty: qty})
	return nil
}

func (f *fakeDailyStore) LoadTradeSettings(ctx context.Context, userID int64) tradeexec.UserSettings {
	return f.settings
}

func (f *fakeDailyStore) ListConfiguredLongbridgeUsers(ctx context.Context) ([]int64, error) {
	return f.users, nil
}

func (f *fakeDailyStore) LoadLongbridgeCreds(ctx context.Context, userID int64, credKey, jwtSecret, appEnv string) (tradeexec.Creds, error) {
	if c, ok := f.credsByUser[userID]; ok {
		return c, nil
	}
	return tradeexec.Creds{}, nil
}

type fakeTradeBroker struct {
	account     tradeexec.Account
	positions   []tradeexec.Position
	todayOrders []tradeexec.Order
	ordersErr   error
	quotes      []tradeexec.Quote
	submitted   []tradeexec.SubmitReq
	submitRes   tradeexec.SubmitResult
}

func (b *fakeTradeBroker) AccountBalance(ctx context.Context, creds tradeexec.Creds) (tradeexec.Account, error) {
	return b.account, nil
}
func (b *fakeTradeBroker) Positions(ctx context.Context, creds tradeexec.Creds) ([]tradeexec.Position, error) {
	return b.positions, nil
}
func (b *fakeTradeBroker) TodayOrders(ctx context.Context, creds tradeexec.Creds) ([]tradeexec.Order, error) {
	return b.todayOrders, b.ordersErr
}
func (b *fakeTradeBroker) HistoryOrders(ctx context.Context, creds tradeexec.Creds, limit int) ([]tradeexec.Order, error) {
	return nil, nil
}
func (b *fakeTradeBroker) FindOrder(ctx context.Context, creds tradeexec.Creds, orderID string) (tradeexec.Order, string, bool, error) {
	return tradeexec.Order{}, "", false, nil
}
func (b *fakeTradeBroker) CancelOrder(ctx context.Context, creds tradeexec.Creds, orderID string) (bool, string) {
	return false, ""
}
func (b *fakeTradeBroker) RealtimeQuotes(ctx context.Context, creds tradeexec.Creds, symbols []string, market string) ([]tradeexec.Quote, error) {
	return b.quotes, nil
}
func (b *fakeTradeBroker) SubmitOrder(ctx context.Context, creds tradeexec.Creds, req tradeexec.SubmitReq) tradeexec.SubmitResult {
	b.submitted = append(b.submitted, req)
	return b.submitRes
}

func testCreds(uid int) tradeexec.Creds {
	return tradeexec.Creds{UserID: uid, AppKey: "app-key", AppSecret: "app-sec", AccessToken: "tok"}
}

func testItem() map[string]interface{} {
	return map[string]interface{}{
		"itemId": float64(34),
		"listId": float64(12),
		"symbol": "AAPL",
		"market": "US",
		"status": "listed",
		"price":  float64(100),
	}
}

func TestPlaceDailyListOrder_FailClosedHaltAndClaim(t *testing.T) {
	ctx := context.Background()
	creds := testCreds(7)

	// 1. Redis 未初始化 -> Fail-Closed 拦截（不抢占 SQL）
	db := &fakeDailyStore{claimOK: true}
	broker := &fakeTradeBroker{}
	out := (&Server{}).placeDailyListOrderWithStore(ctx, db, broker, creds, 7, testItem())
	if out["ok"] != false || db.claims != 0 || len(broker.submitted) != 0 {
		t.Fatalf("expected Fail-Closed block with nil cache, got out=%+v claims=%d", out, db.claims)
	}

	// 2. 全局 halt 生效 -> 拦截
	c, r := newTestCache(t)
	srv := &Server{Cache: c}
	r.mu.Lock()
	r.kv[tradeexec.HaltRedisKey] = `{"halted":true,"reason":"全局风控停机"}`
	r.mu.Unlock()
	out = srv.placeDailyListOrderWithStore(ctx, db, broker, creds, 7, testItem())
	if out["ok"] != false || !strings.Contains(fmt.Sprint(out["message"]), "全局风控停机") || db.claims != 0 {
		t.Fatalf("expected global halt block, got %+v", out)
	}

	// 3. 用户级 halt 生效 -> 拦截
	r.mu.Lock()
	delete(r.kv, tradeexec.HaltRedisKey)
	r.kv["sfp:trade:halt:user:7"] = `{"halted":true,"reason":"账户停机"}`
	r.mu.Unlock()
	out = srv.placeDailyListOrderWithStore(ctx, db, broker, creds, 7, testItem())
	if out["ok"] != false || !strings.Contains(fmt.Sprint(out["message"]), "账户停机") || db.claims != 0 {
		t.Fatalf("expected user halt block, got %+v", out)
	}

	// 4. Redis 查询失败 -> Fail-Closed 拦截
	r.mu.Lock()
	delete(r.kv, "sfp:trade:halt:user:7")
	r.failGet = true
	r.mu.Unlock()
	out = srv.placeDailyListOrderWithStore(ctx, db, broker, creds, 7, testItem())
	if out["ok"] != false || !strings.Contains(fmt.Sprint(out["message"]), "Fail-Closed") || db.claims != 0 {
		t.Fatalf("expected Fail-Closed on redis error, got %+v", out)
	}

	// 5. SQL 原子抢占失败 -> 阻止重复下单
	r.mu.Lock()
	r.failGet = false
	r.mu.Unlock()
	db.claimOK = false
	out = srv.placeDailyListOrderWithStore(ctx, db, broker, creds, 7, testItem())
	if out["ok"] != false || db.claims != 1 || len(broker.submitted) != 0 {
		t.Fatalf("expected claim rejection, got out=%+v claims=%d", out, db.claims)
	}
}

func TestPlaceDailyListOrder_GuardrailsAndCollarLO(t *testing.T) {
	ctx := context.Background()
	c, _ := newTestCache(t)
	srv := &Server{Cache: c}
	creds := testCreds(7)

	baseAccount := tradeexec.Account{
		Configured: true,
		Balances: []tradeexec.Balance{{
			Currency:      "USD",
			TotalCash:     20000,
			AvailableCash: 20000,
			NetAssets:     50000,
		}},
	}
	baseSettings := tradeexec.UserSettings{
		UserID:               7,
		AutoTradeEnabled:     true,
		DailyBuyRatio:        0.2,
		MaxSymbolPositionPct: 0.2,
	}

	// 1. 已持有标的跳过买入
	dbHeld := &fakeDailyStore{claimOK: true, settings: baseSettings}
	brokerHeld := &fakeTradeBroker{
		account:   baseAccount,
		positions: []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 10}},
	}
	out := srv.placeDailyListOrderWithStore(ctx, dbHeld, brokerHeld, creds, 7, testItem())
	if out["ok"] != false || len(brokerHeld.submitted) != 0 || len(dbHeld.updates) == 0 || dbHeld.updates[0].status != "skipped" {
		t.Fatalf("expected held position skip, got out=%+v updates=%+v", out, dbHeld.updates)
	}

	// 2. 现金不足触发 skipped
	dbLowCash := &fakeDailyStore{claimOK: true, settings: baseSettings}
	brokerLowCash := &fakeTradeBroker{
		account: tradeexec.Account{
			Configured: true,
			Balances:   []tradeexec.Balance{{Currency: "USD", AvailableCash: 5, NetAssets: 50000}},
		},
		quotes: []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 100}},
	}
	out = srv.placeDailyListOrderWithStore(ctx, dbLowCash, brokerLowCash, creds, 7, testItem())
	if out["ok"] != false || len(brokerLowCash.submitted) != 0 || dbLowCash.updates[0].status != "skipped" {
		t.Fatalf("expected low cash skip, got out=%+v updates=%+v", out, dbLowCash.updates)
	}

	// 3. 合法买入使用 CollarLimitPrice LO 单并写入 ClientOrderID
	dbBuy := &fakeDailyStore{claimOK: true, settings: baseSettings}
	brokerBuy := &fakeTradeBroker{
		account:   baseAccount,
		quotes:    []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 100}},
		submitRes: tradeexec.SubmitResult{Configured: true, OK: true, OrderID: "ord-1", Message: "已提交"},
	}
	out = srv.placeDailyListOrderWithStore(ctx, dbBuy, brokerBuy, creds, 7, testItem())
	if out["ok"] != true || len(brokerBuy.submitted) != 1 {
		t.Fatalf("expected successful LO submission, got out=%+v submitted=%+v", out, brokerBuy.submitted)
	}
	req := brokerBuy.submitted[0]
	if req.OrderType != "LO" || req.Side != "BUY" || math.Abs(req.Price-101.5) > 1e-6 || req.ClientOrderID != "dl_12_34" {
		t.Fatalf("unexpected LO submit req: %+v", req)
	}
	if dbBuy.updates[0].status != "submitted" || dbBuy.updates[0].orderID != "ord-1" {
		t.Fatalf("unexpected DB status update: %+v", dbBuy.updates[0])
	}

	// 4. Broker 返回 Unknown (超时待对账) -> 状态必须标记 unknown
	dbUnk := &fakeDailyStore{claimOK: true, settings: baseSettings}
	brokerUnk := &fakeTradeBroker{
		account:   baseAccount,
		quotes:    []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 100}},
		submitRes: tradeexec.SubmitResult{Configured: true, OK: false, Unknown: true, Message: "超时待对账"},
	}
	_ = srv.placeDailyListOrderWithStore(ctx, dbUnk, brokerUnk, creds, 7, testItem())
	if dbUnk.updates[0].status != "unknown" {
		t.Fatalf("expected status unknown on timeout, got %+v", dbUnk.updates[0])
	}
}

func TestRunPositionMonitor_HaltOpenSellAndCollarLO(t *testing.T) {
	ctx := context.Background()
	c, r := newTestCache(t)
	db := &fakeDailyStore{
		users:       []int64{7},
		settings:    tradeexec.UserSettings{UserID: 7, AutoTradeEnabled: true},
		credsByUser: map[int64]tradeexec.Creds{7: testCreds(7)},
	}
	pos := tradeexec.Position{Symbol: "TSLA.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 90}

	// 1. 停机激活：保留止损告警，但禁止自动卖出
	r.mu.Lock()
	r.kv[tradeexec.HaltRedisKey] = `{"halted":true,"reason":"手工停机"}`
	r.mu.Unlock()
	brokerHalt := &fakeTradeBroker{positions: []tradeexec.Position{pos}}
	srv := &Server{Cache: c, Broker: brokerHalt}
	res, err := srv.runPositionMonitorWithStore(ctx, db)
	if err != nil {
		t.Fatalf("monitor halted err: %v", err)
	}
	if res["alertCount"] != 1 || res["soldCount"] != 0 || len(brokerHalt.submitted) != 0 {
		t.Fatalf("expected 1 alert and 0 sells when halted, got res=%+v submitted=%d", res, len(brokerHalt.submitted))
	}

	// 2. 存在在途卖单覆盖全部持仓 -> 跳过重复止损卖出
	r.mu.Lock()
	delete(r.kv, tradeexec.HaltRedisKey)
	r.mu.Unlock()
	brokerOpen := &fakeTradeBroker{
		positions: []tradeexec.Position{pos},
		todayOrders: []tradeexec.Order{{
			Symbol: "TSLA.US", Side: "Sell", Status: "Submitted", Quantity: 10, Open: true,
		}},
	}
	srv.Broker = brokerOpen
	res, err = srv.runPositionMonitorWithStore(ctx, db)
	if err != nil || res["soldCount"] != 0 || len(brokerOpen.submitted) != 0 {
		t.Fatalf("expected open sell to block duplicate sell, got res=%+v err=%v", res, err)
	}

	// 3. 允许卖出：获取用户锁并按 CollarLimitPrice 下 LO 卖单
	brokerSell := &fakeTradeBroker{
		positions: []tradeexec.Position{pos},
		submitRes: tradeexec.SubmitResult{Configured: true, OK: true, OrderID: "sl-1", Message: "ok"},
	}
	srv.Broker = brokerSell
	res, err = srv.runPositionMonitorWithStore(ctx, db)
	if err != nil || res["soldCount"] != 1 || len(brokerSell.submitted) != 1 {
		t.Fatalf("expected 1 collar LO sell, got res=%+v err=%v submitted=%+v", res, err, brokerSell.submitted)
	}
	sReq := brokerSell.submitted[0]
	if sReq.OrderType != "LO" || sReq.Side != "SELL" || math.Abs(sReq.Price-88.65) > 1e-6 {
		t.Fatalf("unexpected stop-loss sell order: %+v", sReq)
	}
}

func TestRunPositionMonitor_OrdErrBlocksSellAndUnknownKeepsCooldown(t *testing.T) {
	ctx := context.Background()
	c, r := newTestCache(t)
	db := &fakeDailyStore{
		users:       []int64{7},
		credsByUser: map[int64]tradeexec.Creds{7: testCreds(7)},
		settings:    tradeexec.UserSettings{UserID: 7, AutoTradeEnabled: true},
	}
	pos := tradeexec.Position{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 80}

	// 1) TodayOrders error must fail-closed (no blind sell)
	brokerErr := &fakeTradeBroker{
		positions: []tradeexec.Position{pos},
		ordersErr: fmt.Errorf("longbridge timeout"),
	}
	srv := &Server{Cache: c, Broker: brokerErr}
	res, err := srv.runPositionMonitorWithStore(ctx, db)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res["soldCount"] != 0 || len(brokerErr.submitted) != 0 {
		t.Fatalf("TodayOrders err must block stop-loss sell, got res=%+v submitted=%+v", res, brokerErr.submitted)
	}

	// 2) Unknown order result keeps 4h cooldown so next poll won't duplicate sell
	brokerUnk := &fakeTradeBroker{
		positions: []tradeexec.Position{pos},
		submitRes: tradeexec.SubmitResult{Configured: true, OK: false, Unknown: true, Message: "502"},
	}
	srv.Broker = brokerUnk
	if _, err := srv.runPositionMonitorWithStore(ctx, db); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(brokerUnk.submitted) != 1 {
		t.Fatalf("expected 1 sell attempt, got %d", len(brokerUnk.submitted))
	}
	r.mu.Lock()
	coolVal := r.kv["sfp:trade:stoploss:cool:7:AAPL.US"]
	r.mu.Unlock()
	if coolVal != "1" {
		t.Fatalf("expected unknown order to keep cooldown lock '1', got %q", coolVal)
	}
	if _, err := srv.runPositionMonitorWithStore(ctx, db); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(brokerUnk.submitted) != 1 {
		t.Fatalf("expected cooldown to suppress duplicate sell on second poll, got %d submits", len(brokerUnk.submitted))
	}

	// 3) Locked position (Quantity > 0, AvailableQuantity == 0) must not trigger sell
	lockedPos := tradeexec.Position{Symbol: "600519.SH", Quantity: 100, AvailableQuantity: 0, CostPrice: 100, LastPrice: 80}
	brokerLocked := &fakeTradeBroker{positions: []tradeexec.Position{lockedPos}}
	srv.Broker = brokerLocked
	resLocked, err := srv.runPositionMonitorWithStore(ctx, db)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if resLocked["soldCount"] != 0 || len(brokerLocked.submitted) != 0 {
		t.Fatalf("locked T+1 shares must not trigger sell, got res=%+v submitted=%+v", resLocked, brokerLocked.submitted)
	}
}

func TestBrokerHaltCheckReadsHaltUserIDFromContext(t *testing.T) {
	c, r := newTestCache(t)
	r.mu.Lock()
	r.kv["sfp:trade:halt:user:42"] = `{"halted":true,"reason":"风控停机"}`
	r.mu.Unlock()
	srv := &Server{Cache: c}
	ctx := tradeexec.WithHaltUserID(context.Background(), 42)
	st, err := srv.BrokerHaltCheck(ctx)
	if err != nil || !st.Halted || !strings.Contains(st.Reason, "风控停机") {
		t.Fatalf("expected user halt state from HaltUserID context, got st=%+v err=%v", st, err)
	}
}

func TestMarketIndicators_RedisCacheHit(t *testing.T) {
	c, r := newTestCache(t)
	payload, _ := json.Marshal(map[string]interface{}{
		"symbol": "AAPL",
		"market": "US",
		"cached": true,
	})
	r.mu.Lock()
	r.kv["sfp:data:indicators:US:AAPL:-2y:now()"] = string(payload)
	r.mu.Unlock()

	srv := &Server{Cache: c} // Influx nil verifies cache short-circuit
	req := httptest.NewRequest(http.MethodGet, "/market/indicators?symbol=aapl&market=us", nil)
	rec := httptest.NewRecorder()
	srv.MarketIndicators(rec, req)

	var body struct {
		Code    int                    `json:"code"`
		Success bool                   `json:"success"`
		Data    map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal response: %v (%s)", err, rec.Body.String())
	}
	if body.Code != 200 || !body.Success || body.Data["cached"] != true {
		t.Fatalf("expected cache hit payload, got %+v", body)
	}
}
