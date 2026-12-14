package service

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/repo"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

type memRedis struct {
	mu       sync.Mutex
	kv       map[string]string
	rlCounts map[string]int64
	failGet  bool
	failSet  bool
}

func newMemRedis(t *testing.T) (*redis.Client, *memRedis) {
	t.Helper()
	srv := &memRedis{kv: map[string]string{}, rlCounts: map[string]int64{}}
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
	return rdb, srv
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
				_, _ = conn.Write([]byte("-ERR redis get failed\r\n"))
				continue
			}
			v, ok := m.kv[args[1]]
			m.mu.Unlock()
			if !ok {
				_, _ = conn.Write([]byte("$-1\r\n"))
			} else {
				_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(v), v)
			}
		case "SET":
			nx := false
			for i := 3; i < len(args); i++ {
				if strings.EqualFold(args[i], "NX") {
					nx = true
				}
			}
			m.mu.Lock()
			if m.failSet {
				m.mu.Unlock()
				_, _ = conn.Write([]byte("-ERR redis set failed\r\n"))
				continue
			}
			_, exists := m.kv[args[1]]
			if nx && exists {
				m.mu.Unlock()
				_, _ = conn.Write([]byte("$-1\r\n"))
			} else {
				m.kv[args[1]] = args[2]
				m.mu.Unlock()
				_, _ = conn.Write([]byte("+OK\r\n"))
			}
		case "EVALSHA":
			_, _ = conn.Write([]byte("-NOSCRIPT No matching script. Please use EVAL.\r\n"))
		case "EVAL":
			if len(args) >= 4 && strings.Contains(args[1], "INCR") {
				m.mu.Lock()
				m.rlCounts[args[3]]++
				cur := m.rlCounts[args[3]]
				m.mu.Unlock()
				_, _ = fmt.Fprintf(conn, ":%d\r\n", cur)
				continue
			}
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

type fakeRepo struct {
	creds          tradeexec.Creds
	settings       tradeexec.UserSettings
	settingsErr    error
	intents        []string
	sentGuardDeny  map[string]string
	exitStates     []repo.PositionExitState
	exitStatesErr  error
	exitStatesUser int
}

func (f *fakeRepo) LoadCreds(context.Context, int) (tradeexec.Creds, error) { return f.creds, nil }
func (f *fakeRepo) ListPositionExitStates(_ context.Context, userID int) ([]repo.PositionExitState, error) {
	f.exitStatesUser = userID
	return f.exitStates, f.exitStatesErr
}
func (f *fakeRepo) LoadSettings(context.Context, int) (tradeexec.UserSettings, error) {
	return f.settings, f.settingsErr
}
func (f *fakeRepo) CheckSentimentGuard(_ context.Context, _ int, symbol, _ string) (bool, string) {
	if msg, ok := f.sentGuardDeny[strings.ToUpper(strings.TrimSpace(symbol))]; ok {
		return true, msg
	}
	return false, ""
}
func (f *fakeRepo) SaveAutoSettings(context.Context, int, bool, float64, float64) error {
	return nil
}
func (f *fakeRepo) CreatePendingOrderIntent(_ context.Context, clientOrderID string, userID int, _, symbol, _, _ string, _, _ float64, _ string) error {
	f.intents = append(f.intents, fmt.Sprintf("pending:%s:%d:%s", clientOrderID, userID, symbol))
	return nil
}
func (f *fakeRepo) UpdateOrderIntent(_ context.Context, clientOrderID string, userID int, status, brokerOrderID, _ string) error {
	f.intents = append(f.intents, fmt.Sprintf("update:%s:%d:%s:%s", clientOrderID, userID, status, brokerOrderID))
	return nil
}

func TestPositionExitStatesUserValidationAndList(t *testing.T) {
	want := []repo.PositionExitState{{Market: "US", Symbol: "AAPL", TPStage: 2}}
	rp := &fakeRepo{exitStates: want}
	svc := &Trade{Repo: rp}
	if _, err := svc.PositionExitStates(context.Background(), 0); err == nil {
		t.Fatal("missing user must fail closed")
	}
	if rp.exitStatesUser != 0 {
		t.Fatalf("invalid user unexpectedly queried repo: %d", rp.exitStatesUser)
	}
	got, err := svc.PositionExitStates(context.Background(), 27)
	if err != nil || len(got) != 1 || got[0].Symbol != "AAPL" || rp.exitStatesUser != 27 {
		t.Fatalf("unexpected exit states: got=%+v user=%d err=%v", got, rp.exitStatesUser, err)
	}
}

type fakeTradeBroker struct {
	account   tradeexec.Account
	positions []tradeexec.Position
	orders    []tradeexec.Order
	quotes    []tradeexec.Quote
	submitted []tradeexec.SubmitReq
}

func (b *fakeTradeBroker) AccountBalance(context.Context, tradeexec.Creds) (tradeexec.Account, error) {
	return b.account, nil
}
func (b *fakeTradeBroker) Positions(context.Context, tradeexec.Creds) ([]tradeexec.Position, error) {
	return b.positions, nil
}
func (b *fakeTradeBroker) TodayOrders(context.Context, tradeexec.Creds) ([]tradeexec.Order, error) {
	return b.orders, nil
}
func (b *fakeTradeBroker) HistoryOrders(context.Context, tradeexec.Creds, int) ([]tradeexec.Order, error) {
	return nil, nil
}
func (b *fakeTradeBroker) FindOrder(context.Context, tradeexec.Creds, string) (tradeexec.Order, string, bool, error) {
	return tradeexec.Order{}, "", false, nil
}
func (b *fakeTradeBroker) CancelOrder(context.Context, tradeexec.Creds, string) (bool, string) {
	return true, "ok"
}
func (b *fakeTradeBroker) RealtimeQuotes(context.Context, tradeexec.Creds, []string, string) ([]tradeexec.Quote, error) {
	return b.quotes, nil
}
func (b *fakeTradeBroker) SubmitOrder(_ context.Context, _ tradeexec.Creds, req tradeexec.SubmitReq) tradeexec.SubmitResult {
	b.submitted = append(b.submitted, req)
	return tradeexec.SubmitResult{Configured: true, OK: true, OrderID: fmt.Sprintf("ORD-%d", len(b.submitted)), Symbol: req.Symbol}
}

func TestReadHaltFailClosedAndGlobalVsUserScope(t *testing.T) {
	// 1. Nil Redis -> Fail-Closed
	nilSvc := &Trade{}
	if h := nilSvc.ReadHalt(context.Background(), 1); !h.Halted {
		t.Fatalf("expected Fail-Closed when redis client is nil")
	}

	// 2. Redis GET error -> Fail-Closed
	rdb, mem := newMemRedis(t)
	svc := &Trade{Redis: rdb}
	if h := svc.ReadHalt(context.Background(), 10); h.Halted {
		t.Fatalf("expected unhalted on redis.Nil, got %+v", h)
	}
	mem.failGet = true
	if h := svc.ReadHalt(context.Background(), 10); !h.Halted {
		t.Fatalf("expected Fail-Closed on redis GET error")
	}
	mem.failGet = false

	// 3. User-level halt isolates user 10 from user 11
	if _, err := svc.WriteHalt(context.Background(), true, "user halt", 10, false); err != nil {
		t.Fatal(err)
	}
	if h := svc.ReadHalt(context.Background(), 10); !h.Halted {
		t.Fatalf("expected user 10 to be halted")
	}
	if h := svc.ReadHalt(context.Background(), 11); h.Halted {
		t.Fatalf("expected user 11 NOT to be halted by user 10 halt")
	}

	// 4. Global halt stops all users
	if _, err := svc.WriteHalt(context.Background(), true, "global halt", 1, true); err != nil {
		t.Fatal(err)
	}
	if h := svc.ReadHalt(context.Background(), 11); !h.Halted {
		t.Fatalf("expected user 11 to be halted by global halt")
	}

	// 5. WriteHalt surfaces Redis write errors
	mem.failSet = true
	if _, err := svc.WriteHalt(context.Background(), false, "", 1, true); err == nil {
		t.Fatalf("expected WriteHalt to return Redis write error")
	}
}

func TestSubmitManualOrderFatFingerLiveQuoteAndIdempotencyAndUserLock(t *testing.T) {
	rdb, mem := newMemRedis(t)
	repo := &fakeRepo{
		creds:    tradeexec.Creds{UserID: 7, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		settings: tradeexec.UserSettings{UserID: 7, DailyBuyRatio: 0.50, MaxSymbolPositionPct: 0.30},
	}
	broker := &fakeTradeBroker{
		account: tradeexec.Account{
			Configured: true,
			Balances:   []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 100000}},
		},
		quotes: []tradeexec.Quote{
			{Symbol: "AAPL.US", LastDone: 100.0},
		},
	}
	svc := &Trade{Broker: broker, Repo: repo, Redis: rdb}

	// 1. Fat-finger protection: even though limit price is specified (500.0), live reference quote (100.0) MUST be fetched and reject >15% deviation!
	res, err := svc.SubmitManualOrder(context.Background(), 7, SubmitInput{
		Symbol: "AAPL", Side: "BUY", Quantity: 10, OrderType: "LO", Price: 500.0, HasPrice: true, Market: "US",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res["ok"] != false || res["blocked"] != true || !strings.Contains(fmt.Sprint(res["message"]), "乌龙指") {
		t.Fatalf("expected fat-finger rejection against live quote 100.0, got %+v", res)
	}
	if len(broker.submitted) != 0 {
		t.Fatalf("fat-finger order must not hit broker")
	}

	// 2. Valid order with Idempotency-Key submits once and second retry returns idempotent cached result without hitting broker again.
	first, err := svc.SubmitManualOrder(context.Background(), 7, SubmitInput{
		Symbol: "AAPL", Side: "BUY", Quantity: 10, OrderType: "LO", Price: 102.0, HasPrice: true, Market: "US", ClientOrderID: "idem-key-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first["ok"] != true || first["orderId"] != "ORD-1" {
		t.Fatalf("expected first order OK, got %+v", first)
	}
	second, err := svc.SubmitManualOrder(context.Background(), 7, SubmitInput{
		Symbol: "AAPL", Side: "BUY", Quantity: 10, OrderType: "LO", Price: 102.0, HasPrice: true, Market: "US", ClientOrderID: "idem-key-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second["idempotent"] != true || second["orderId"] != "ORD-1" || len(broker.submitted) != 1 {
		t.Fatalf("expected second request to be idempotent without second broker call, got %+v submitted=%d", second, len(broker.submitted))
	}

	// 3. User-level lock prevents concurrent order submission for same user.
	mem.mu.Lock()
	mem.kv[UserLockRedisKey(7)] = "busy-token"
	mem.mu.Unlock()
	lockedRes, err := svc.SubmitManualOrder(context.Background(), 7, SubmitInput{
		Symbol: "AAPL", Side: "BUY", Quantity: 10, OrderType: "LO", Price: 102.0, HasPrice: true, Market: "US", ClientOrderID: "idem-key-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if lockedRes["blocked"] != true || len(broker.submitted) != 1 {
		t.Fatalf("expected user lock to block concurrent manual order, got %+v", lockedRes)
	}
}

func TestSubmitOrderSentimentGuardBlocksBuyAllowsSell(t *testing.T) {
	rdb, _ := newMemRedis(t)
	repo := &fakeRepo{
		creds: tradeexec.Creds{UserID: 9, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		settings: tradeexec.UserSettings{
			UserID: 9, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.25,
		},
		sentGuardDeny: map[string]string{
			"TSLA": "触发负面舆情熔断：近72h舆情分 -72.0 <= -50.0",
		},
	}
	broker := &fakeTradeBroker{
		account: tradeexec.Account{
			Configured: true,
			Balances:   []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 50000}},
		},
		positions: []tradeexec.Position{
			{Symbol: "TSLA.US", Quantity: 20, AvailableQuantity: 20, CostPrice: 250, LastPrice: 200},
		},
		quotes: []tradeexec.Quote{
			{Symbol: "TSLA.US", LastDone: 200.0},
		},
	}
	svc := &Trade{Broker: broker, Repo: repo, Redis: rdb}

	// 1. BUY must be blocked by sentiment_guard before reaching broker
	buyRes, err := svc.SubmitManualOrder(context.Background(), 9, SubmitInput{
		Symbol: "TSLA", Side: "BUY", Quantity: 10, OrderType: "LO", Price: 200.0, HasPrice: true, Market: "US", ClientOrderID: "sg-buy-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if buyRes["blocked"] != true || !strings.Contains(fmt.Sprint(buyRes["message"]), "负面舆情熔断") || len(broker.submitted) != 0 {
		t.Fatalf("expected BUY blocked by sentiment_guard, got %+v submitted=%d", buyRes, len(broker.submitted))
	}

	// 2. SELL must NEVER be blocked by sentiment_guard
	sellRes, err := svc.SubmitManualOrder(context.Background(), 9, SubmitInput{
		Symbol: "TSLA", Side: "SELL", Quantity: 10, OrderType: "LO", Price: 200.0, HasPrice: true, Market: "US", ClientOrderID: "sg-sell-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sellRes["ok"] != true || len(broker.submitted) != 1 || broker.submitted[0].Side != "SELL" {
		t.Fatalf("expected SELL allowed even under sentiment_guard, got %+v submitted=%+v", sellRes, broker.submitted)
	}
}
