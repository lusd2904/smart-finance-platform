package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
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
	localBuyRecs   []tradeexec.LocalBuyRecord
	localBuyErr    error
}

func (f *fakeRepo) LoadTodayLocalBuyRecords(context.Context, int) ([]tradeexec.LocalBuyRecord, error) {
	return f.localBuyRecs, f.localBuyErr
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

type fakeHaltDB struct {
	mu       sync.Mutex
	rows     map[string]sharedhalt.State
	failRead bool
	failSave bool
}

func (f *fakeHaltDB) ReadHaltState(_ context.Context, haltKey string) (sharedhalt.State, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failRead {
		return sharedhalt.State{Halted: true, Reason: "db error"}, false, errors.New("mysql read timeout")
	}
	st, ok := f.rows[haltKey]
	return st, ok, nil
}

func (f *fakeHaltDB) WriteHaltState(_ context.Context, haltKey string, st sharedhalt.State) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failSave {
		return errors.New("mysql write denied")
	}
	if f.rows == nil {
		f.rows = map[string]sharedhalt.State{}
	}
	f.rows[haltKey] = st
	return nil
}

func TestHaltMySQLSourceOfTruthRoundTripAndRedisMiss(t *testing.T) {
	rdb, mem := newMemRedis(t)
	hdb := &fakeHaltDB{rows: map[string]sharedhalt.State{}}
	svc := &Trade{Redis: rdb, HaltDB: hdb}
	ctx := context.Background()

	// 1. WriteHalt writes to MySQL (with string by="42") AND Redis cache.
	wrote, err := svc.WriteHalt(ctx, true, "风控熔断", 42, true)
	if err != nil {
		t.Fatalf("WriteHalt failed: %v", err)
	}
	if !wrote.Halted || wrote.By != "42" {
		t.Fatalf("expected Halted=true By=\"42\", got %+v", wrote)
	}
	mem.mu.Lock()
	rawRedis := mem.kv[sharedhalt.GlobalKey]
	mem.mu.Unlock()
	var wire map[string]interface{}
	if err := json.Unmarshal([]byte(rawRedis), &wire); err != nil {
		t.Fatalf("invalid redis halt json %q: %v", rawRedis, err)
	}
	if byStr, ok := wire["by"].(string); !ok || byStr != "42" {
		t.Fatalf("expected JSON string by=\"42\", got %#v (%s)", wire["by"], rawRedis)
	}

	// 2. Simulate Redis eviction (redis.Nil) -> ReadGlobalHalt / CheckHalt MUST recover halted=true from MySQL!
	mem.mu.Lock()
	delete(mem.kv, sharedhalt.GlobalKey)
	mem.mu.Unlock()
	gh, err := svc.ReadGlobalHalt(ctx)
	if err != nil || !gh.Halted || gh.Reason != "风控熔断" || gh.By != "42" {
		t.Fatalf("expected Redis miss to fall back to MySQL halted=true, got %+v err=%v", gh, err)
	}

	// Empty string in Redis must also fall back to MySQL.
	mem.mu.Lock()
	mem.kv[sharedhalt.GlobalKey] = ""
	mem.mu.Unlock()
	ch, err := svc.CheckHalt(ctx, 99)
	if err != nil || !ch.Halted {
		t.Fatalf("expected empty Redis value to fall back to MySQL halted=true, got %+v err=%v", ch, err)
	}

	// 3. Unhalt round-trip: WriteHalt(false) -> clear Redis -> CheckHalt returns Halted=false.
	if _, err := svc.WriteHalt(ctx, false, "恢复交易", 42, true); err != nil {
		t.Fatalf("WriteHalt unhalt failed: %v", err)
	}
	mem.mu.Lock()
	delete(mem.kv, sharedhalt.GlobalKey)
	mem.mu.Unlock()
	ch, err = svc.CheckHalt(ctx, 99)
	if err != nil || ch.Halted {
		t.Fatalf("expected unhalted after DB update + Redis miss, got %+v err=%v", ch, err)
	}

	// 4. User-level halt survives Redis miss and isolates other users.
	if _, err := svc.WriteHalt(ctx, true, "账户止损", 15, false); err != nil {
		t.Fatalf("WriteHalt user failed: %v", err)
	}
	mem.mu.Lock()
	delete(mem.kv, sharedhalt.UserKey(15))
	mem.mu.Unlock()
	if h15, err := svc.CheckHalt(ctx, 15); err != nil || !h15.Halted {
		t.Fatalf("expected user 15 halted from DB on Redis miss, got %+v err=%v", h15, err)
	}
	if h16, err := svc.CheckHalt(ctx, 16); err != nil || h16.Halted {
		t.Fatalf("expected user 16 unaffected by user 15 halt, got %+v err=%v", h16, err)
	}

	// 5. MySQL write failure fails closed and does NOT mutate Redis.
	hdb.failSave = true
	if _, err := svc.WriteHalt(ctx, true, "should fail", 1, true); err == nil {
		t.Fatal("expected WriteHalt to fail when MySQL write fails")
	}
	mem.mu.Lock()
	_, redisWritten := mem.kv[sharedhalt.GlobalKey]
	mem.mu.Unlock()
	if redisWritten {
		t.Fatal("Redis must not be written when MySQL source-of-truth write fails")
	}
	hdb.failSave = false

	// 6. Redis miss + MySQL read error fails closed (Halted=true).
	hdb.failRead = true
	if failH, err := svc.ReadGlobalHalt(ctx); err == nil || !failH.Halted {
		t.Fatalf("expected Fail-Closed Halted=true on DB read error, got %+v err=%v", failH, err)
	}
}

func TestSubmitOrderSymbolMarketConflictAndMergedLocalExposure(t *testing.T) {
	rdb, _ := newMemRedis(t)
	rp := &fakeRepo{
		creds:    tradeexec.Creds{UserID: 21, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		settings: tradeexec.UserSettings{UserID: 21, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.30},
	}
	broker := &fakeTradeBroker{
		account: tradeexec.Account{
			Configured: true,
			Balances:   []tradeexec.Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 10000}},
		},
		quotes: []tradeexec.Quote{
			{Symbol: "AAPL.US", LastDone: 100.0},
		},
	}
	svc := &Trade{Broker: broker, Repo: rp, Redis: rdb}

	// 1. Symbol/market conflict rejected immediately before broker calls.
	conflictRes, err := svc.SubmitManualOrder(context.Background(), 21, SubmitInput{
		Symbol: "00700.HK", Side: "BUY", Quantity: 100, OrderType: "LO", Price: 300, HasPrice: true, Market: "US",
	})
	if err != nil {
		t.Fatal(err)
	}
	if conflictRes["ok"] != false || conflictRes["blocked"] != true || !strings.Contains(fmt.Sprint(conflictRes["message"]), "冲突") {
		t.Fatalf("expected symbol/market conflict rejection, got %+v", conflictRes)
	}

	// 2. Local DB pending/unknown buy exposure ($1800) + new buy ($500) exceeds daily cap ($2000 = 20% of $10000)
	// even though broker TodayOrders is empty!
	rp.localBuyRecs = []tradeexec.LocalBuyRecord{
		{Source: "manual_intent", ClientOrderID: "cid-pending-1", Symbol: "MSFT", Market: "US", Side: "BUY", Status: "unknown", Quantity: 18, Price: 100},
	}
	blockedRes, err := svc.SubmitManualOrder(context.Background(), 21, SubmitInput{
		Symbol: "AAPL", Side: "BUY", Quantity: 5, OrderType: "LO", Price: 100, HasPrice: true, Market: "US", ClientOrderID: "buy-exceed-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if blockedRes["ok"] != false || blockedRes["blocked"] != true || len(broker.submitted) != 0 {
		t.Fatalf("expected merged local exposure to block buy over daily cap, got %+v submitted=%d", blockedRes, len(broker.submitted))
	}

	// 3. Local exposure DB failure on BUY fails closed.
	rp.localBuyErr = errors.New("exposure db unavailable")
	if _, err := svc.SubmitManualOrder(context.Background(), 21, SubmitInput{
		Symbol: "AAPL", Side: "BUY", Quantity: 1, OrderType: "LO", Price: 100, HasPrice: true, Market: "US", ClientOrderID: "buy-dberr-1",
	}); err == nil {
		t.Fatal("expected BUY to fail closed when local exposure DB read fails")
	}
	if len(broker.submitted) != 0 {
		t.Fatalf("failed exposure check must not submit to broker")
	}
}

func TestAutoStatusTopLevelHaltSyncAndAmountLimitReached(t *testing.T) {
	rdb, _ := newMemRedis(t)
	hdb := &fakeHaltDB{rows: map[string]sharedhalt.State{}}
	rp := &fakeRepo{
		creds:    tradeexec.Creds{UserID: 31, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		settings: tradeexec.UserSettings{UserID: 31, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
	}
	broker := &fakeTradeBroker{
		// NetAssets == 0 -> maxDaily == 0 -> isAmountLimitReached MUST be false (never 0 >= 0)
		account: tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 0, AvailableCash: 0}}},
	}
	svc := &Trade{Broker: broker, Repo: rp, HaltDB: hdb, Redis: rdb}
	ctx := context.Background()

	// 1. Unhalted + maxDaily == 0
	st, err := svc.AutoStatus(ctx, 31)
	if err != nil {
		t.Fatalf("AutoStatus failed: %v", err)
	}
	gr := st["guardrails"].(map[string]interface{})
	if st["halted"] != false || st["haltReason"] != "" || st["haltScope"] != "" {
		t.Fatalf("expected top-level unhalted fields empty, got halted=%v reason=%v scope=%v", st["halted"], st["haltReason"], st["haltScope"])
	}
	if gr["halted"] != false || gr["haltReason"] != "" || gr["haltScope"] != "" {
		t.Fatalf("expected guardrails halt fields synced, got %+v", gr)
	}
	if gr["isAmountLimitReached"] != false {
		t.Fatalf("expected isAmountLimitReached=false when maxDaily==0, got %v", gr["isAmountLimitReached"])
	}

	// 2. User-level halt exposes top-level halted/haltReason/haltScope="user" synced with guardrails
	if _, err := svc.WriteHalt(ctx, true, "策略配置页手动停机", 31, false); err != nil {
		t.Fatal(err)
	}
	stUser, err := svc.AutoStatus(ctx, 31)
	if err != nil {
		t.Fatal(err)
	}
	grUser := stUser["guardrails"].(map[string]interface{})
	if stUser["halted"] != true || stUser["haltReason"] != "策略配置页手动停机" || stUser["haltScope"] != "user" {
		t.Fatalf("unexpected user halt top-level fields: %+v", stUser)
	}
	if grUser["halted"] != true || grUser["haltReason"] != "策略配置页手动停机" || grUser["haltScope"] != "user" || stUser["submitAllowed"] != false {
		t.Fatalf("guardrails not synced with user halt: gr=%+v submitAllowed=%v", grUser, stUser["submitAllowed"])
	}

	// 3. Global halt takes precedence with haltScope="global"
	if _, err := svc.WriteHalt(ctx, true, "全局熔断", 1, true); err != nil {
		t.Fatal(err)
	}
	stGlobal, err := svc.AutoStatus(ctx, 31)
	if err != nil {
		t.Fatal(err)
	}
	grGlobal := stGlobal["guardrails"].(map[string]interface{})
	if stGlobal["halted"] != true || stGlobal["haltReason"] != "全局熔断" || stGlobal["haltScope"] != "global" {
		t.Fatalf("unexpected global halt top-level fields: %+v", stGlobal)
	}
	if grGlobal["halted"] != true || grGlobal["haltReason"] != "全局熔断" || grGlobal["haltScope"] != "global" {
		t.Fatalf("guardrails not synced with global halt: %+v", grGlobal)
	}

	// 4. Positive maxDaily: below cap -> false, at/above cap -> true
	broker.account = tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 10000}}}
	// maxDaily = 10000 * 0.20 = 2000
	broker.orders = []tradeexec.Order{{OrderID: "O1", Symbol: "AAPL.US", Side: "Buy", Status: "FilledStatus", Quantity: 10, Price: 100}} // 1000 < 2000
	stUnder, err := svc.AutoStatus(ctx, 31)
	if err != nil {
		t.Fatal(err)
	}
	if stUnder["guardrails"].(map[string]interface{})["isAmountLimitReached"] != false {
		t.Fatalf("expected isAmountLimitReached=false below cap, got %+v", stUnder["guardrails"])
	}
	broker.orders = []tradeexec.Order{{OrderID: "O2", Symbol: "AAPL.US", Side: "Buy", Status: "FilledStatus", Quantity: 20, Price: 100}} // 2000 >= 2000
	stReached, err := svc.AutoStatus(ctx, 31)
	if err != nil {
		t.Fatal(err)
	}
	if stReached["guardrails"].(map[string]interface{})["isAmountLimitReached"] != true {
		t.Fatalf("expected isAmountLimitReached=true at cap, got %+v", stReached["guardrails"])
	}
}
