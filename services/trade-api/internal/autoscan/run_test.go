package autoscan

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/platform"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

// --- in-memory RESP2 Redis test server over net.Pipe (zero TCP sockets) ---

type memRedis struct {
	mu           sync.Mutex
	kv           map[string]string
	failGet      bool
	failSet      bool
	failRenew    bool
	renewLost    bool
	renewCalls   int
}

func newMemRedisClient(t *testing.T) (*redis.Client, *memRedis) {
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
	return rdb, srv
}

func (m *memRedis) serveConn(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	for {
		args, err := readRESPArray(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])
		switch cmd {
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
				_, _ = conn.Write([]byte("-ERR simulated redis failure\r\n"))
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
				_, _ = conn.Write([]byte("-ERR simulated redis failure\r\n"))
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
		case "DEL":
			m.mu.Lock()
			deleted := 0
			for _, k := range args[1:] {
				if _, ok := m.kv[k]; ok {
					delete(m.kv, k)
					deleted++
				}
			}
			m.mu.Unlock()
			_, _ = fmt.Fprintf(conn, ":%d\r\n", deleted)
		case "EVAL":
			// Handles unlock (DEL) and renew (PEXPIRE) scripts: args = [EVAL script numkeys key val ...]
			m.mu.Lock()
			isRenew := len(args) >= 2 && strings.Contains(args[1], "PEXPIRE")
			if isRenew {
				m.renewCalls++
				if m.failRenew {
					m.mu.Unlock()
					_, _ = conn.Write([]byte("-ERR simulated renew failure\r\n"))
					continue
				}
				res := 0
				if !m.renewLost && len(args) >= 5 && m.kv[args[3]] == args[4] {
					res = 1
				}
				m.mu.Unlock()
				_, _ = fmt.Fprintf(conn, ":%d\r\n", res)
				continue
			}
			deleted := 0
			if len(args) >= 5 && m.kv[args[3]] == args[4] {
				delete(m.kv, args[3])
				deleted = 1
			}
			m.mu.Unlock()
			_, _ = fmt.Fprintf(conn, ":%d\r\n", deleted)
		default:
			_, _ = conn.Write([]byte("+OK\r\n"))
		}
	}
}

func readRESPArray(r *bufio.Reader) ([]string, error) {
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

// --- fakes ---

type fakeKlineSource struct {
	byMarket map[string]map[string][]klineread.Bar
	calls    []string
}

func (f *fakeKlineSource) QueryDailyMany(ctx context.Context, market string, symbols []string, start string, limit int) (map[string][]klineread.Bar, error) {
	f.calls = append(f.calls, market)
	return f.byMarket[market], nil
}

type fakeStore struct {
	settings      tradeexec.UserSettings
	creds         tradeexec.Creds
	credsErr      error
	targets       []platform.Target
	todayOrders   int
	todayBuyUSD   float64
	todayBought   map[string]struct{}
	decisions     []string
	runLogs       int
	sentGuardDeny map[string]string
	haltRows      map[string]sharedhalt.State
	haltReadErr   error
}

func (f *fakeStore) ReadHaltState(_ context.Context, haltKey string) (sharedhalt.State, bool, error) {
	if f.haltReadErr != nil {
		return sharedhalt.State{Halted: true, Reason: "db err"}, false, f.haltReadErr
	}
	if f.haltRows == nil {
		return sharedhalt.State{}, false, nil
	}
	st, ok := f.haltRows[haltKey]
	return st, ok, nil
}

func (f *fakeStore) CheckSentimentGuard(_ context.Context, _ int, symbol, _ string) (bool, string) {
	if msg, ok := f.sentGuardDeny[strings.ToUpper(strings.TrimSpace(symbol))]; ok {
		return true, msg
	}
	return false, ""
}

func (f *fakeStore) BoundProfile(ctx context.Context, userID int, override string) string {
	if override != "" {
		return override
	}
	return "balanced"
}
func (f *fakeStore) LoadSettings(ctx context.Context, userID int) (tradeexec.UserSettings, error) {
	return f.settings, nil
}
func (f *fakeStore) LoadCreds(ctx context.Context, userID int, _, _, _ string) (tradeexec.Creds, error) {
	return f.creds, f.credsErr
}
func (f *fakeStore) HeatUniverse(ctx context.Context) ([]platform.Target, error) {
	return f.targets, nil
}
func (f *fakeStore) EnabledWatchlist(ctx context.Context, userID int) ([]platform.Target, error) {
	return nil, nil
}
func (f *fakeStore) TodayStats(ctx context.Context, userID int) (int, float64, error) {
	return f.todayOrders, f.todayBuyUSD, nil
}
func (f *fakeStore) TodayBought(ctx context.Context, userID int) (map[string]struct{}, error) {
	return f.todayBought, nil
}
func (f *fakeStore) InsertDecision(ctx context.Context, userID int, cycleID, symbol, market, side string, qty int, price float64, confidence int, status, reason, source, orderID, errText string) error {
	f.decisions = append(f.decisions, fmt.Sprintf("%s:%s:%s:%d:%.2f:%s", symbol, market, side, qty, price, status))
	return nil
}
func (f *fakeStore) InsertRunLog(ctx context.Context, userID int, row map[string]interface{}) error {
	f.runLogs++
	return nil
}

type fakeBroker struct {
	account     tradeexec.Account
	positions   []tradeexec.Position
	posErr      error
	todayOrders []tradeexec.Order
	ordersErr   error
	quotesByMkt map[string][]tradeexec.Quote
	quoteCalls  []string
	submitted   []tradeexec.SubmitReq
}

func (b *fakeBroker) AccountBalance(context.Context, tradeexec.Creds) (tradeexec.Account, error) {
	return b.account, nil
}
func (b *fakeBroker) Positions(context.Context, tradeexec.Creds) ([]tradeexec.Position, error) {
	return b.positions, b.posErr
}
func (b *fakeBroker) TodayOrders(context.Context, tradeexec.Creds) ([]tradeexec.Order, error) {
	return b.todayOrders, b.ordersErr
}
func (b *fakeBroker) HistoryOrders(context.Context, tradeexec.Creds, int) ([]tradeexec.Order, error) {
	return nil, nil
}
func (b *fakeBroker) FindOrder(context.Context, tradeexec.Creds, string) (tradeexec.Order, string, bool, error) {
	return tradeexec.Order{}, "", false, nil
}
func (b *fakeBroker) CancelOrder(context.Context, tradeexec.Creds, string) (bool, string) {
	return true, "ok"
}
func (b *fakeBroker) RealtimeQuotes(_ context.Context, _ tradeexec.Creds, symbols []string, market string) ([]tradeexec.Quote, error) {
	b.quoteCalls = append(b.quoteCalls, market+":"+strings.Join(symbols, ","))
	return b.quotesByMkt[market], nil
}
func (b *fakeBroker) SubmitOrder(_ context.Context, _ tradeexec.Creds, req tradeexec.SubmitReq) tradeexec.SubmitResult {
	b.submitted = append(b.submitted, req)
	return tradeexec.SubmitResult{Configured: true, OK: true, OrderID: "ORD-" + req.Symbol, Symbol: req.Symbol}
}

type fakeStrategyRunner struct {
	signals []StrategySignal
}

func (f *fakeStrategyRunner) Evaluate(context.Context, string, int, []platform.Target) ([]StrategySignal, error) {
	return f.signals, nil
}

func makeTrendBars(start, step float64, n int) []klineread.Bar {
	out := make([]klineread.Bar, n)
	for i := 0; i < n; i++ {
		c := start + float64(i)*step
		o := c - step*0.3
		h := c + 0.5
		l := c - 0.5
		v := 100000.0 + float64(i)*1000
		out[i] = klineread.Bar{
			Date:   time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("2006-01-02"),
			Open:   &o,
			High:   &h,
			Low:    &l,
			Close:  &c,
			Volume: &v,
		}
	}
	return out
}

func TestLocalQuantfactorStrategyEvaluator(t *testing.T) {
	klines := &fakeKlineSource{
		byMarket: map[string]map[string][]klineread.Bar{
			"US": {"AAPL": makeTrendBars(100, 1.0, 65)},
			"HK": {"0700": makeTrendBars(400, -3.0, 65)},
		},
	}
	eval := &StrategyEvaluator{Klines: klines}
	sigs, err := eval.Evaluate(context.Background(), "balanced", 1, []platform.Target{
		{Symbol: "AAPL", Market: "US"},
		{Symbol: "0700.HK", Market: "HK"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sigs) != 2 {
		t.Fatalf("expected 2 signals, got %d", len(sigs))
	}
	if sigs[0].Symbol != "AAPL" || sigs[0].Signal != "BUY" || sigs[0].Confidence < 65 {
		t.Fatalf("expected AAPL BUY signal, got %+v", sigs[0])
	}
	if sigs[1].Symbol != "0700" || sigs[1].Market != "HK" || sigs[1].Signal != "SELL" {
		t.Fatalf("expected 0700 HK SELL signal, got %+v", sigs[1])
	}
}

func TestStrategyEvaluatorRequiresKlineSource(t *testing.T) {
	if _, err := (&StrategyEvaluator{}).Evaluate(context.Background(), "balanced", 1, []platform.Target{{Symbol: "AAPL", Market: "US"}}); err == nil {
		t.Fatal("expected missing kline source error")
	}
}

func TestRunWatchlistCycleDoesNotStarveSellWhenLowCashAndFullGross(t *testing.T) {
	rdb, _ := newMemRedisClient(t)
	store := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 2, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		creds:    tradeexec.Creds{UserID: 2, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		targets:  []platform.Target{{Symbol: "AAPL", Market: "US"}, {Symbol: "0700", Market: "HK"}},
	}
	broker := &fakeBroker{
		account: tradeexec.Account{
			Configured: true,
			Balances:   []tradeexec.Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 10}}, // low cash!
		},
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 50, AvailableQuantity: 50, MarketValue: 10000, Currency: "USD"}, // full exposure!
			{Symbol: "0700.HK", Quantity: 100, AvailableQuantity: 100, LastPrice: 300, MarketValue: 30000, Currency: "HKD"},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"US": {{Symbol: "USDHKD", LastDone: 7.80}, {Symbol: "AAPL.US", LastDone: 200}},
			"HK": {{Symbol: "0700.HK", LastDone: 300}},
		},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{
			{Symbol: "NVDA", Market: "US", Signal: "BUY", Score: 90, Confidence: 90, Price: 100},
			{Symbol: "0700", Market: "HK", Signal: "SELL", Score: 25, Confidence: 80, Price: 300},
		},
	}

	out, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 2, Source: "test", CustomSymbols: []platform.Target{{Symbol: "NVDA", Market: "US"}, {Symbol: "0700", Market: "HK"}},
		CustomConfig: map[string]interface{}{"max_symbols": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["submittedOrdersCount"] != 1 {
		t.Fatalf("expected 1 SELL order submitted despite low cash & max_symbols=1, got %v (decisions=%v)", out["submittedOrdersCount"], store.decisions)
	}
	if len(broker.submitted) != 1 || broker.submitted[0].Symbol != "0700" || broker.submitted[0].Side != "SELL" {
		t.Fatalf("expected 0700 SELL order with CollarLimitPrice, got %+v", broker.submitted)
	}
	if broker.submitted[0].OrderType != "LO" || broker.submitted[0].Price >= 300 {
		t.Fatalf("expected collared LO sell price < 300, got %+v", broker.submitted[0])
	}
	// Verify HK quote was requested under HK market (not "US").
	foundHKQuoteCall := false
	for _, qc := range broker.quoteCalls {
		if strings.HasPrefix(qc, "HK:") {
			foundHKQuoteCall = true
		}
	}
	if !foundHKQuoteCall {
		t.Fatalf("expected quote fetch grouped under HK market, got %v", broker.quoteCalls)
	}
}

func TestRunWatchlistCycleFilterBeforeTruncateAndUSDAccounting(t *testing.T) {
	rdb, _ := newMemRedisClient(t)
	store := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 3, AutoTradeEnabled: true, DailyBuyRatio: 0.30, MaxSymbolPositionPct: 0.20},
		creds:    tradeexec.Creds{UserID: 3, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		targets:  []platform.Target{{Symbol: "AAPL", Market: "US"}, {Symbol: "0700", Market: "HK"}},
	}
	broker := &fakeBroker{
		account: tradeexec.Account{
			Configured: true,
			Balances:   []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 50000}},
		},
		positions: []tradeexec.Position{
			// AAPL is already held -> should be filtered BEFORE truncating to max_symbols=1!
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, MarketValue: 2000, Currency: "USD"},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"US": {{Symbol: "USDHKD", LastDone: 7.80}},
			"HK": {{Symbol: "0700.HK", LastDone: 390}}, // 390 HKD = 50 USD -> 100 shares = $5000 USD
		},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{
			{Symbol: "AAPL", Market: "US", Signal: "BUY", Score: 92, Confidence: 95, Price: 200},
			{Symbol: "0700", Market: "HK", Signal: "BUY", Score: 85, Confidence: 85, Price: 390},
		},
	}

	out, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 3, Source: "test", CustomSymbols: store.targets,
		CustomConfig: map[string]interface{}{"max_symbols": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["submittedOrdersCount"] != 1 {
		t.Fatalf("expected 1 order after filtering held AAPL before max_symbols=1 truncation, got %v", out["submittedOrdersCount"])
	}
	if len(broker.submitted) != 1 || broker.submitted[0].Symbol != "0700" {
		t.Fatalf("expected 0700 BUY submitted, got %+v", broker.submitted)
	}
}

func TestRunWatchlistCycleFailClosedOnRedisError(t *testing.T) {
	rdb, mem := newMemRedisClient(t)
	mem.failGet = true
	store := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 4, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		creds:    tradeexec.Creds{UserID: 4, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
	}
	broker := &fakeBroker{
		account: tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{{Symbol: "AAPL", Market: "US", Signal: "BUY", Score: 90, Confidence: 90, Price: 100}},
	}
	out, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 4, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["submitAllowed"] != false || len(broker.submitted) != 0 {
		t.Fatalf("expected Fail-Closed halt on redis error, got out=%v submitted=%v", out, broker.submitted)
	}
}

func TestRunWatchlistCycleUserLockBlocksConcurrentSubmit(t *testing.T) {
	rdb, mem := newMemRedisClient(t)
	mem.mu.Lock()
	mem.kv["sfp:trade:lock:user:5"] = "other-worker"
	mem.mu.Unlock()
	store := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 5, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		creds:    tradeexec.Creds{UserID: 5, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
	}
	broker := &fakeBroker{
		account: tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{{Symbol: "AAPL", Market: "US", Signal: "BUY", Score: 90, Confidence: 90, Price: 100}},
	}
	out, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 5, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["submitAllowed"] != false || len(broker.submitted) != 0 {
		t.Fatalf("expected user lock to block concurrent orders, got out=%v", out)
	}
	if !errors.Is(nil, nil) {
		t.Fatal("unreachable")
	}
}

func TestRunWatchlistCycleLowConfSellAllowedAndPositionsErrFailClosed(t *testing.T) {
	rdb, _ := newMemRedisClient(t)
	store := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 6, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		creds:    tradeexec.Creds{UserID: 6, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
	}

	// 1) Low confidence SELL must NOT be gated out by min_confidence (risk reduction exit)
	brokerSell := &fakeBroker{
		account:     tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
		positions:   []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 95}},
		quotesByMkt: map[string][]tradeexec.Quote{"US": {{Symbol: "AAPL.US", LastDone: 95}}},
	}
	stratSell := &fakeStrategyRunner{
		signals: []StrategySignal{{Symbol: "AAPL", Market: "US", Signal: "SELL", Score: 30, Confidence: 10, Price: 95}},
	}
	out, err := runWatchlistCycle(context.Background(), store, brokerSell, stratSell, rdb, Keys{}, RunInput{
		UserID: 6, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["submittedOrdersCount"] != 1 || len(brokerSell.submitted) != 1 || brokerSell.submitted[0].Side != "SELL" {
		t.Fatalf("expected low-conf SELL to execute, got out=%+v submitted=%+v", out, brokerSell.submitted)
	}

	// 2) Positions broker error must fail-closed (no buys or sells)
	brokerErr := &fakeBroker{
		account: tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
		posErr:  errors.New("positions rpc error"),
	}
	stratBuy := &fakeStrategyRunner{
		signals: []StrategySignal{{Symbol: "MSFT", Market: "US", Signal: "BUY", Score: 90, Confidence: 90, Price: 100}},
	}
	out2, err := runWatchlistCycle(context.Background(), store, brokerErr, stratBuy, rdb, Keys{}, RunInput{
		UserID: 6, CustomSymbols: []platform.Target{{Symbol: "MSFT", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out2["submitAllowed"] != false || len(brokerErr.submitted) != 0 {
		t.Fatalf("expected Positions error to fail-closed, got out=%+v submitted=%+v", out2, brokerErr.submitted)
	}
}

func TestRunWatchlistCycleRejectsInvalidUserAndZeroSellableQty(t *testing.T) {
	rdb, _ := newMemRedisClient(t)
	store := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 7, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		creds:    tradeexec.Creds{UserID: 7, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
	}
	broker := &fakeBroker{
		account:     tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
		positions:   []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 20, AvailableQuantity: 0, CostPrice: 100, LastPrice: 100}},
		quotesByMkt: map[string][]tradeexec.Quote{"US": {{Symbol: "AAPL.US", LastDone: 100}}},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{{Symbol: "AAPL", Market: "US", Signal: "SELL", Score: 25, Confidence: 80, Price: 100}},
	}
	// 1. Missing userID must fail rather than falling back to userID=1
	if _, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 0, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	}); err == nil {
		t.Fatal("expected userID <= 0 to return an error instead of falling back to userID=1")
	}
	// 2. Position with Quantity=20 but AvailableQuantity=0 must NOT sell
	out, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 7, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["submittedOrdersCount"] != 0 || len(broker.submitted) != 0 {
		t.Fatalf("expected T+1 locked position (AvailableQuantity=0) not to sell, got submitted=%+v", broker.submitted)
	}
}

func TestRunWatchlistCycleSentimentGuardBlocksBuyAllowsSell(t *testing.T) {
	rdb, _ := newMemRedisClient(t)
	store := &fakeStore{
		settings:      tradeexec.UserSettings{UserID: 8, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.25},
		creds:         tradeexec.Creds{UserID: 8, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		sentGuardDeny: map[string]string{"NVDA": "负面舆情熔断(-68分)", "AAPL": "负面舆情熔断(-65分)"},
	}
	broker := &fakeBroker{
		account: tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 95},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"US": {{Symbol: "NVDA.US", LastDone: 120}, {Symbol: "AAPL.US", LastDone: 95}},
		},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{
			{Symbol: "NVDA", Market: "US", Signal: "BUY", Score: 85, Confidence: 85, Price: 120},
			{Symbol: "AAPL", Market: "US", Signal: "SELL", Score: 30, Confidence: 80, Price: 95},
		},
	}
	out, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 8, CustomSymbols: []platform.Target{{Symbol: "NVDA", Market: "US"}, {Symbol: "AAPL", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(broker.submitted) != 1 || broker.submitted[0].Symbol != "AAPL" || broker.submitted[0].Side != "SELL" {
		t.Fatalf("expected BUY NVDA blocked and SELL AAPL allowed, got out=%+v submitted=%+v", out, broker.submitted)
	}
}

func TestAcquireAutoscanUserLockRenewalCancelsOnLossOrConsecutiveErrors(t *testing.T) {
	orig := autoscanLockRenewInterval
	autoscanLockRenewInterval = 15 * time.Millisecond
	t.Cleanup(func() { autoscanLockRenewInterval = orig })

	// 1. Renew Lua returns 0 (lock lost) -> lockCtx cancelled immediately
	rdb1, mem1 := newMemRedisClient(t)
	mem1.renewLost = true
	lockCtx1, locked1, rel1, err := acquireAutoscanUserLock(context.Background(), rdb1, 31, "tok-1")
	if err != nil || !locked1 {
		t.Fatalf("acquire lock1 failed: locked=%v err=%v", locked1, err)
	}
	defer rel1()
	select {
	case <-lockCtx1.Done():
	case <-time.After(time.Second):
		t.Fatal("expected lockCtx cancelled when renew Lua returns 0")
	}

	// 2. Renew Lua fails twice consecutively -> lockCtx cancelled
	rdb2, mem2 := newMemRedisClient(t)
	mem2.failRenew = true
	lockCtx2, locked2, rel2, err := acquireAutoscanUserLock(context.Background(), rdb2, 32, "tok-2")
	if err != nil || !locked2 {
		t.Fatalf("acquire lock2 failed: locked=%v err=%v", locked2, err)
	}
	defer rel2()
	select {
	case <-lockCtx2.Done():
	case <-time.After(time.Second):
		t.Fatal("expected lockCtx cancelled after consecutive renew errors")
	}
	mem2.mu.Lock()
	calls := mem2.renewCalls
	mem2.mu.Unlock()
	if calls < 2 {
		t.Fatalf("expected at least 2 renew attempts before cancel, got %d", calls)
	}
}

type slowQuoteBroker struct {
	fakeBroker
	onQuote func()
}

func (b *slowQuoteBroker) RealtimeQuotes(ctx context.Context, creds tradeexec.Creds, symbols []string, market string) ([]tradeexec.Quote, error) {
	if b.onQuote != nil {
		b.onQuote()
	}
	return b.fakeBroker.RealtimeQuotes(ctx, creds, symbols, market)
}

func TestRunWatchlistCycleLockLossBlocksSubmitOrder(t *testing.T) {
	orig := autoscanLockRenewInterval
	autoscanLockRenewInterval = 15 * time.Millisecond
	t.Cleanup(func() { autoscanLockRenewInterval = orig })

	rdb, mem := newMemRedisClient(t)
	store := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 33, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.25},
		creds:    tradeexec.Creds{UserID: 33, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
	}
	broker := &slowQuoteBroker{
		fakeBroker: fakeBroker{
			account:     tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
			quotesByMkt: map[string][]tradeexec.Quote{"US": {{Symbol: "AAPL.US", LastDone: 100}}},
		},
		onQuote: func() {
			// Simulate lock stolen before SubmitOrder runs, wait until renew tick detects loss.
			mem.mu.Lock()
			mem.kv["sfp:trade:lock:user:33"] = "other-owner"
			mem.mu.Unlock()
			time.Sleep(50 * time.Millisecond)
		},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{{Symbol: "AAPL", Market: "US", Signal: "BUY", Score: 90, Confidence: 90, Price: 100}},
	}
	out, err := runWatchlistCycle(context.Background(), store, broker, strat, rdb, Keys{}, RunInput{
		UserID: 33, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(broker.submitted) != 0 || out["submittedOrdersCount"] != 0 {
		t.Fatalf("SubmitOrder must not execute after lockCtx is cancelled, got out=%+v submitted=%+v", out, broker.submitted)
	}
}

func TestRunWatchlistCycleLoadCredsErrorAndCustomSymbolsCapAndDBHaltFallback(t *testing.T) {
	rdb, _ := newMemRedisClient(t)

	// 1. LoadCreds error must propagate (not swallowed)
	storeErr := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 40, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		credsErr: errors.New("mysql creds query failed"),
	}
	if _, err := runWatchlistCycle(context.Background(), storeErr, &fakeBroker{}, &fakeStrategyRunner{}, rdb, Keys{}, RunInput{
		UserID: 40, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	}); err == nil || !strings.Contains(err.Error(), "凭据") {
		t.Fatalf("expected LoadCreds error to propagate, got %v", err)
	}

	// 2. >50 custom symbols rejected
	tooMany := make([]platform.Target, 51)
	for i := range tooMany {
		tooMany[i] = platform.Target{Symbol: fmt.Sprintf("SYM%d", i), Market: "US"}
	}
	if _, err := runWatchlistCycle(context.Background(), &fakeStore{}, &fakeBroker{}, &fakeStrategyRunner{}, rdb, Keys{}, RunInput{
		UserID: 40, CustomSymbols: tooMany,
	}); err == nil {
		t.Fatal("expected >50 custom symbols rejected")
	}

	// 3. Redis miss falls back to DB halt state (halted=true blocks submission)
	storeHalt := &fakeStore{
		settings: tradeexec.UserSettings{UserID: 41, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		creds:    tradeexec.Creds{UserID: 41, AppKey: "ak", AppSecret: "sk", AccessToken: "tok"},
		haltRows: map[string]sharedhalt.State{
			sharedhalt.GlobalKey: {Halted: true, Reason: "MySQL停机真源生效", By: "1"},
		},
	}
	broker := &fakeBroker{
		account:     tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
		quotesByMkt: map[string][]tradeexec.Quote{"US": {{Symbol: "AAPL.US", LastDone: 100}}},
	}
	strat := &fakeStrategyRunner{
		signals: []StrategySignal{{Symbol: "AAPL", Market: "US", Signal: "BUY", Score: 90, Confidence: 90, Price: 100}},
	}
	out, err := runWatchlistCycle(context.Background(), storeHalt, broker, strat, rdb, Keys{}, RunInput{
		UserID: 41, CustomSymbols: []platform.Target{{Symbol: "AAPL", Market: "US"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out["submitAllowed"] != false || len(broker.submitted) != 0 {
		t.Fatalf("expected DB halt fallback on Redis miss to block orders, got out=%+v submitted=%+v", out, broker.submitted)
	}
}
