package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

type quoteCall struct {
	market  string
	symbols []string
}

type fakeBroker struct {
	account        tradeexec.Account
	positions      []tradeexec.Position
	todayOrders    []tradeexec.Order
	todayOrdersErr error
	quotes         []tradeexec.Quote
	quotesByMkt    map[string][]tradeexec.Quote
	quoteCalls     []quoteCall
	submits        []tradeexec.SubmitReq
	submitOK       bool
	submitUnknown  bool
	orderID        string
}

func (f *fakeBroker) AccountBalance(context.Context, tradeexec.Creds) (tradeexec.Account, error) {
	return f.account, nil
}
func (f *fakeBroker) Positions(context.Context, tradeexec.Creds) ([]tradeexec.Position, error) {
	return f.positions, nil
}
func (f *fakeBroker) TodayOrders(context.Context, tradeexec.Creds) ([]tradeexec.Order, error) {
	return f.todayOrders, f.todayOrdersErr
}
func (f *fakeBroker) HistoryOrders(context.Context, tradeexec.Creds, int) ([]tradeexec.Order, error) {
	return nil, nil
}
func (f *fakeBroker) FindOrder(context.Context, tradeexec.Creds, string) (tradeexec.Order, string, bool, error) {
	return tradeexec.Order{}, "", false, nil
}
func (f *fakeBroker) CancelOrder(context.Context, tradeexec.Creds, string) (bool, string) {
	return true, "ok"
}
func (f *fakeBroker) RealtimeQuotes(_ context.Context, _ tradeexec.Creds, symbols []string, market string) ([]tradeexec.Quote, error) {
	cp := append([]string(nil), symbols...)
	f.quoteCalls = append(f.quoteCalls, quoteCall{market: market, symbols: cp})
	if f.quotesByMkt != nil {
		if q, ok := f.quotesByMkt[market]; ok {
			return q, nil
		}
	}
	return f.quotes, nil
}
func (f *fakeBroker) SubmitOrder(_ context.Context, _ tradeexec.Creds, req tradeexec.SubmitReq) tradeexec.SubmitResult {
	f.submits = append(f.submits, req)
	if !f.submitOK {
		return tradeexec.SubmitResult{Configured: true, OK: false, Unknown: f.submitUnknown, Message: "simulated reject"}
	}
	oid := f.orderID
	if oid == "" {
		oid = fmt.Sprintf("OID-%d", len(f.submits))
	}
	return tradeexec.SubmitResult{Configured: true, OK: true, OrderID: oid, Message: "下单已提交"}
}

type fakeStrategy struct{ signals []StrategySignal }

func (f fakeStrategy) Evaluate(context.Context, string, int, []Target) ([]StrategySignal, error) {
	return f.signals, nil
}

// memKV implements kvStore in memory without requiring a TCP connection.
type memKV struct {
	mu    sync.Mutex
	vals  map[string]string
	ttls  map[string]time.Duration
	errOn map[string]error
}

func newMemKV() *memKV {
	return &memKV{vals: map[string]string{}, ttls: map[string]time.Duration{}, errOn: map[string]error{}}
}

func (m *memKV) Get(_ context.Context, key string) *redis.StringCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.errOn[key]; err != nil {
		return redis.NewStringResult("", err)
	}
	v, ok := m.vals[key]
	if !ok {
		return redis.NewStringResult("", redis.Nil)
	}
	return redis.NewStringResult(v, nil)
}

func (m *memKV) SetNX(_ context.Context, key string, value interface{}, expiration time.Duration) *redis.BoolCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.errOn[key]; err != nil {
		return redis.NewBoolResult(false, err)
	}
	if _, exists := m.vals[key]; exists {
		return redis.NewBoolResult(false, nil)
	}
	m.vals[key] = fmt.Sprint(value)
	m.ttls[key] = expiration
	return redis.NewBoolResult(true, nil)
}

func (m *memKV) Set(_ context.Context, key string, value interface{}, expiration time.Duration) *redis.StatusCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.errOn[key]; err != nil {
		return redis.NewStatusResult("", err)
	}
	m.vals[key] = fmt.Sprint(value)
	m.ttls[key] = expiration
	return redis.NewStatusResult("OK", nil)
}

func (m *memKV) Exists(_ context.Context, keys ...string) *redis.IntCmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, k := range keys {
		if _, ok := m.vals[k]; ok {
			n++
		}
	}
	return redis.NewIntResult(n, nil)
}

func (m *memKV) Eval(_ context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(keys) > 0 && len(args) > 0 && m.vals[keys[0]] == fmt.Sprint(args[0]) {
		if strings.Contains(script, "PEXPIRE") {
			return redis.NewCmdResult(int64(1), nil)
		}
		delete(m.vals, keys[0])
		delete(m.ttls, keys[0])
		return redis.NewCmdResult(int64(1), nil)
	}
	return redis.NewCmdResult(int64(0), nil)
}

type recordedRisk struct {
	userID                                         int
	level, title, content, symbol, review, handled string
}

type memRepo struct {
	users            []int
	creds            tradeexec.Creds
	settings         tradeexec.UserSettings
	profile          string
	watch            []Target
	heat             []Target
	todayOrders      int
	todayNotional    float64
	todayBought      map[string]struct{}
	queuedItems      []DailyItem
	claimOK          map[int64]bool
	updatedItems     []DailyItem
	decisions        []DecisionRow
	risks            []recordedRisk
	pendingRisk      map[string]bool
	runLogs          []RunLog
	readmodels       []string
	sentimentBlocked map[string]string
	stopLossPct      map[string]float64
}

func (m *memRepo) ListConfiguredUserIDs(context.Context) ([]int, error)  { return m.users, nil }
func (m *memRepo) DistinctWatchlistUsers(context.Context) ([]int, error) { return m.users, nil }
func (m *memRepo) LoadCreds(context.Context, int, string, string, string) (tradeexec.Creds, error) {
	return m.creds, nil
}
func (m *memRepo) LoadSettings(context.Context, int) tradeexec.UserSettings { return m.settings }
func (m *memRepo) BoundProfile(context.Context, int, string) string {
	if m.profile != "" {
		return m.profile
	}
	return "balanced"
}
func (m *memRepo) EnabledWatchlist(context.Context, int) ([]Target, error) { return m.watch, nil }
func (m *memRepo) HeatUniverse(context.Context) ([]Target, error)          { return m.heat, nil }
func (m *memRepo) TodayStats(context.Context, int, ...tradeexec.FxRates) (int, float64, error) {
	return m.todayOrders, m.todayNotional, nil
}
func (m *memRepo) TodayBought(context.Context, int) (map[string]struct{}, error) {
	if m.todayBought == nil {
		return map[string]struct{}{}, nil
	}
	return m.todayBought, nil
}
func (m *memRepo) InsertDecision(_ context.Context, d DecisionRow) error {
	m.decisions = append(m.decisions, d)
	return nil
}
func (m *memRepo) InsertRiskEvent(_ context.Context, userID int, level, title, content, symbol, review, handled string) error {
	m.risks = append(m.risks, recordedRisk{userID, level, title, content, symbol, review, handled})
	return nil
}
func (m *memRepo) HasPendingRisk(_ context.Context, _ int, sym string) (bool, error) {
	return m.pendingRisk[sym], nil
}
func (m *memRepo) InsertRunLog(_ context.Context, row RunLog) error {
	m.runLogs = append(m.runLogs, row)
	return nil
}
func (m *memRepo) InsertReadmodel(_ context.Context, kind string, _ interface{}) error {
	m.readmodels = append(m.readmodels, kind)
	return nil
}
func (m *memRepo) CheckSentimentGuard(_ context.Context, _ int, symbol, _ string) (bool, string) {
	if msg, ok := m.sentimentBlocked[strings.ToUpper(strings.TrimSpace(symbol))]; ok && msg != "" {
		return true, msg
	}
	return false, ""
}
func (m *memRepo) EffectiveStopLossPct(_ context.Context, _ int, symbol, _ string) float64 {
	if v, ok := m.stopLossPct[strings.ToUpper(strings.TrimSpace(symbol))]; ok && v < 0 {
		return v
	}
	return StopLossPct
}
func (m *memRepo) ListQueuedItems(context.Context) ([]DailyItem, error) { return m.queuedItems, nil }
func (m *memRepo) ClaimDailyItem(_ context.Context, itemID int64) (bool, error) {
	if m.claimOK != nil {
		ok := m.claimOK[itemID]
		m.claimOK[itemID] = false // second claim must fail
		return ok, nil
	}
	return true, nil
}
func (m *memRepo) UpdateDailyItem(_ context.Context, it DailyItem) error {
	m.updatedItems = append(m.updatedItems, it)
	return nil
}

func testCreds() tradeexec.Creds {
	return tradeexec.Creds{UserID: 1, AppKey: "k", AppSecret: "s", AccessToken: "t"}
}

func TestPlaceOrQueueIdempotentAndHalt(t *testing.T) {
	ctx := context.Background()
	broker := &fakeBroker{submitOK: true, orderID: "OID-1", account: tradeexec.Account{
		Configured: true,
		Balances:   []tradeexec.Balance{{Currency: "USD", NetAssets: 20000, AvailableCash: 20000}},
	}}
	repo := &Repo{}
	row := DailyItem{ItemID: 9, Status: "submitted", OrderID: "OLD"}
	out := placeOrQueue(ctx, repo, broker, testCreds(), row, true, "")
	if out["idempotent"] != true {
		t.Fatalf("%v", out)
	}
	if len(broker.submits) != 0 {
		t.Fatal("idempotent must not submit")
	}

	nyLoc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load NY tz: %v", err)
	}
	openMon := time.Date(2026, 11, 23, 10, 0, 0, 0, nyLoc)
	row = DailyItem{ItemID: 10, Status: "listed", Symbol: "AAPL", Market: "US", Price: 100}
	out = placeOrQueueWithRisk(ctx, repo, broker, testCreds(), row, true, "紧急停机中，禁止新委托", openMon, nil)
	if out["ok"] != false || !strings.Contains(fmtString(out["message"]), "停机") {
		t.Fatalf("%v", out)
	}
	// unknown 状态同样触发幂等拦截，禁止重复下单
	rowUnknown := DailyItem{ItemID: 11, Status: "unknown", OrderID: ""}
	out = placeOrQueueWithRisk(ctx, repo, broker, testCreds(), rowUnknown, true, "", openMon, nil)
	if out["ok"] != true || !strings.Contains(fmtString(out["message"]), "已提交") {
		t.Fatalf("unknown idempotent expected ok=true, got %v", out)
	}
	if len(broker.submits) != 0 {
		t.Fatal("halt must not submit")
	}
}

func TestPlaceOrQueueSubmitsCollarLOAndAtomicClaim(t *testing.T) {
	ctx := context.Background()
	mr := &memRepo{
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.15},
		claimOK:  map[int64]bool{11: true, 12: false},
	}
	repo := &Repo{mock: mr}
	broker := &fakeBroker{
		submitOK: true, orderID: "OID-2",
		account: tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 20000, AvailableCash: 20000}}},
		quotes:  []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 80}},
	}
	// Monday regular US market session: 2026-06-08 10:00 ET
	et, _ := time.LoadLocation("America/New_York")
	openTime := time.Date(2026, 6, 8, 10, 0, 0, 0, et)

	row := DailyItem{ItemID: 11, UserID: 1, Status: "queued", Symbol: "AAPL", Market: "US", Price: 80}
	out := placeOrQueueWithRisk(ctx, repo, broker, testCreds(), row, true, "", openTime, nil)
	if out["ok"] != true {
		t.Fatalf("%+v", out)
	}
	if len(broker.submits) != 1 || broker.submits[0].OrderType != "LO" {
		t.Fatalf("expected collared LO order, got %+v", broker.submits)
	}
	wantCollar := tradeexec.CollarLimitPrice(80, "buy", "US", 0.015)
	if broker.submits[0].Price != wantCollar {
		t.Fatalf("price=%v want=%v", broker.submits[0].Price, wantCollar)
	}
	if broker.submits[0].Side != "buy" {
		t.Fatal(broker.submits[0].Side)
	}

	// Second attempt on item 11 or unclaimable item 12 must not double-submit.
	outDup := placeOrQueueWithRisk(ctx, repo, broker, testCreds(), row, true, "", openTime, nil)
	if outDup["idempotent"] != true || len(broker.submits) != 1 {
		t.Fatalf("expected idempotent skip on second claim, got %+v submits=%d", outDup, len(broker.submits))
	}
	row12 := DailyItem{ItemID: 12, UserID: 1, Status: "queued", Symbol: "MSFT", Market: "US", Price: 100}
	out12 := placeOrQueueWithRisk(ctx, repo, broker, testCreds(), row12, true, "", openTime, nil)
	if out12["idempotent"] != true || len(broker.submits) != 1 {
		t.Fatalf("expected claim failure skip for item 12, got %+v", out12)
	}
}

func TestPlaceOrQueueSkipsWhenZeroQtyOrBlockedByRisk(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openTime := time.Date(2026, 6, 8, 10, 0, 0, 0, et)

	// Small account cannot afford 1 lot (100 shares) of HK stock at 500 HKD => SizeDailyListOrder returns 0.
	mr := &memRepo{
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.15},
		claimOK:  map[int64]bool{20: true, 21: true},
	}
	broker := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 1000, AvailableCash: 1000}}},
		quotes:   []tradeexec.Quote{{Symbol: "0700.HK", LastDone: 500}},
	}
	row := DailyItem{ItemID: 20, UserID: 1, Status: "queued", Symbol: "0700.HK", Market: "HK", Price: 500}
	out := placeOrQueueWithRisk(ctx, &Repo{mock: mr}, broker, testCreds(), row, true, "", openTime, nil)
	if out["ok"] != false || len(broker.submits) != 0 {
		t.Fatalf("expected skip when qty==0, got %+v submits=%d", out, len(broker.submits))
	}
	if len(mr.updatedItems) == 0 || mr.updatedItems[0].Status != "skipped" {
		t.Fatalf("expected DB status skipped, got %+v", mr.updatedItems)
	}

	// Held symbol blocked by ShouldSkipHeldBuy
	broker.positions = []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 5, AvailableQuantity: 5}}
	broker.account.Balances[0] = tradeexec.Balance{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}
	broker.quotes = []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 100}}
	row2 := DailyItem{ItemID: 21, UserID: 1, Status: "queued", Symbol: "AAPL", Market: "US", Price: 100}
	out2 := placeOrQueueWithRisk(ctx, &Repo{mock: mr}, broker, testCreds(), row2, true, "", openTime, nil)
	if out2["ok"] != false || len(broker.submits) != 0 || !strings.Contains(fmtString(out2["message"]), "已持有") {
		t.Fatalf("expected held symbol skip, got %+v", out2)
	}
}

func TestAutoScanSellNotBlockedByLowConfOrZeroCashAndDistinguishesSides(t *testing.T) {
	ctx := context.Background()
	kv := newMemKV()
	mr := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10},
		watch: []Target{
			{Symbol: "AAPL", Market: "US"},
			{Symbol: "MSFT", Market: "US"},
			{Symbol: "0700.HK", Market: "HK"},
		},
	}
	// Cash is 0 and gross exposure is 100% (existing NVDA position = 100000 == netAssets),
	// yet SELL on AAPL with conf=55 (< 65) MUST still execute!
	broker := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 0}}},
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, MarketValue: 1000},
			{Symbol: "NVDA.US", Quantity: 100, AvailableQuantity: 100, MarketValue: 99000},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"US": {{Symbol: "AAPL.US", LastDone: 100}},
		},
	}
	strat := fakeStrategy{signals: []StrategySignal{
		// SELL with conf=55 (< minConf 65): must NOT be filtered out!
		{Symbol: "AAPL", Market: "US", Signal: "SELL", Confidence: 55, Score: 30, Price: 100, Reason: "趋势转弱"},
		// BUY when cash=0: skipped for BUY without blocking SELL above!
		{Symbol: "MSFT", Market: "US", Signal: "BUY", Confidence: 80, Score: 80, Price: 200, Reason: "突破"},
	}}

	res, err := runWatchlistCycleWithStore(ctx, &Repo{mock: mr}, broker, strat, kv, EncKeys{}, 1, "balanced")
	if err != nil {
		t.Fatal(err)
	}
	// Verify USDHKD.US was never queried
	for _, qc := range broker.quoteCalls {
		for _, s := range qc.symbols {
			if strings.Contains(s, "USDHKD") || strings.Contains(s, "USDCNH") {
				t.Fatalf("must skip invalid FX ticker, saw %v", qc)
			}
		}
	}
	if len(broker.submits) != 1 || broker.submits[0].Symbol != "AAPL" || broker.submits[0].Side != "SELL" {
		t.Fatalf("expected SELL AAPL to execute despite conf=55 and cash=0, submits=%+v", broker.submits)
	}
	if broker.submits[0].OrderType != "LO" || broker.submits[0].Price != tradeexec.CollarLimitPrice(100, "SELL", "US", 0.015) {
		t.Fatalf("unexpected sell order: %+v", broker.submits[0])
	}
	if res["submittedOrdersCount"] != 1 {
		t.Fatalf("submittedOrdersCount=%v", res["submittedOrdersCount"])
	}
	// Distributed lock must be released on exit
	if _, stillLocked := kv.vals[userTradeLockKey(1)]; stillLocked {
		t.Fatal("user trade lock was not released")
	}
}

func TestAutoScanPrefilterMaxSymbolsGroupedQuotesAndBuyAccounting(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	hkLoc, _ := time.LoadLocation("Asia/Hong_Kong")
	usOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, et)
	hkOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, hkLoc)

	// 1) US regular session: first 3 opportunities are invalid (held BUY, duplicate today BUY, unheld SELL);
	// maxSymbols=3 must keep the next 3 valid US opportunities (NVDA, META, AMZN) and skip HK closed session.
	kv := newMemKV()
	mr := &memRepo{
		users:       []int{1},
		creds:       testCreds(),
		settings:    tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.80, MaxSymbolPositionPct: 0.20},
		todayBought: map[string]struct{}{"ALREADY": {}},
		watch: []Target{
			{Symbol: "HELD", Market: "US"},
			{Symbol: "ALREADY", Market: "US"},
			{Symbol: "NOHOLD", Market: "US"},
			{Symbol: "NVDA", Market: "US"},
			{Symbol: "META", Market: "US"},
			{Symbol: "AMZN", Market: "US"},
			{Symbol: "0700.HK", Market: "HK"},
		},
	}
	broker := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 100000}}},
		positions: []tradeexec.Position{
			{Symbol: "HELD.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"US": {
				{Symbol: "HELD.US", LastDone: 100},
				{Symbol: "NVDA.US", LastDone: 100},
				{Symbol: "META.US", LastDone: 200},
				{Symbol: "AMZN.US", LastDone: 150},
			},
			"HK": {
				{Symbol: "0700.HK", LastDone: 300},
			},
		},
	}
	strat := fakeStrategy{signals: []StrategySignal{
		{Symbol: "HELD", Market: "US", Signal: "BUY", Confidence: 95, Score: 95, Price: 100},
		{Symbol: "ALREADY", Market: "US", Signal: "BUY", Confidence: 92, Score: 92, Price: 100},
		{Symbol: "NOHOLD", Market: "US", Signal: "SELL", Confidence: 90, Score: 90, Price: 100},
		{Symbol: "0700.HK", Market: "HK", Signal: "BUY", Confidence: 89, Score: 89, Price: 300},
		{Symbol: "NVDA", Market: "US", Signal: "BUY", Confidence: 88, Score: 88, Price: 100},
		{Symbol: "META", Market: "US", Signal: "BUY", Confidence: 85, Score: 85, Price: 200},
		{Symbol: "AMZN", Market: "US", Signal: "BUY", Confidence: 82, Score: 82, Price: 150},
	}}

	res, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, broker, strat, kv, EncKeys{}, 1, "balanced", usOpen)
	if err != nil {
		t.Fatal(err)
	}
	if res["submittedOrdersCount"] != 3 {
		t.Fatalf("expected all 3 valid US candidates submitted after filtering invalid/closed ones, got %v skipped=%v", res["submittedOrdersCount"], res["skippedReasons"])
	}
	sawUS := false
	for _, qc := range broker.quoteCalls {
		if qc.market == "US" && len(qc.symbols) == 3 {
			sawUS = true
		}
	}
	if !sawUS {
		t.Fatalf("expected grouped US candidate quote lookup, got %+v", broker.quoteCalls)
	}

	// 2) HK regular session: HK BUYs execute with grouped HK quote lookup while US BUY is blocked by regular session check.
	brokerHK := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 100000}}},
		quotesByMkt: map[string][]tradeexec.Quote{
			"HK": {
				{Symbol: "0700.HK", LastDone: 300},
				{Symbol: "9988.HK", LastDone: 100},
			},
			"US": {{Symbol: "NVDA.US", LastDone: 100}},
		},
	}
	stratHK := fakeStrategy{signals: []StrategySignal{
		{Symbol: "NVDA", Market: "US", Signal: "BUY", Confidence: 90, Score: 90, Price: 100},
		{Symbol: "0700.HK", Market: "HK", Signal: "BUY", Confidence: 85, Score: 85, Price: 300},
		{Symbol: "9988.HK", Market: "HK", Signal: "BUY", Confidence: 82, Score: 82, Price: 100},
	}}
	resHK, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, brokerHK, stratHK, kv, EncKeys{}, 1, "balanced", hkOpen)
	if err != nil {
		t.Fatal(err)
	}
	if resHK["submittedOrdersCount"] != 2 {
		t.Fatalf("expected 2 HK candidates submitted during HK regular session, got %v skipped=%v", resHK["submittedOrdersCount"], resHK["skippedReasons"])
	}
	sawHK := false
	for _, qc := range brokerHK.quoteCalls {
		if qc.market == "HK" && len(qc.symbols) == 2 {
			sawHK = true
		}
	}
	if !sawHK {
		t.Fatalf("expected grouped HK candidate quote lookup, got %+v", brokerHK.quoteCalls)
	}
}

func TestAutoScanLockAndStopLossCooldown(t *testing.T) {
	ctx := context.Background()
	kv := newMemKV()
	// Pre-acquire distributed user lock
	kv.vals[userTradeLockKey(1)] = "other-worker"
	mr := &memRepo{users: []int{1}, creds: testCreds()}
	res, err := runWatchlistCycleWithStore(ctx, &Repo{mock: mr}, &fakeBroker{}, fakeStrategy{}, kv, EncKeys{}, 1, "balanced")
	if err != nil {
		t.Fatal(err)
	}
	if res["skipped"] != true {
		t.Fatalf("expected skip when user lock held, got %+v", res)
	}

	// Release lock, set stop-loss cooldown on AAPL.US
	delete(kv.vals, userTradeLockKey(1))
	kv.vals[stopLossCooldownKey(1, "AAPL", "US")] = "1"
	mr.settings = tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}
	mr.watch = []Target{{Symbol: "AAPL", Market: "US"}}
	broker := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 20000, AvailableCash: 20000}}},
		quotes:   []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 100}},
	}
	et, _ := time.LoadLocation("America/New_York")
	usOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, et)
	strat := fakeStrategy{signals: []StrategySignal{{Symbol: "AAPL", Market: "US", Signal: "BUY", Confidence: 90, Score: 90, Price: 100}}}
	res2, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, broker, strat, kv, EncKeys{}, 1, "balanced", usOpen)
	if err != nil {
		t.Fatal(err)
	}
	if res2["submittedOrdersCount"] != 0 || len(broker.submits) != 0 {
		t.Fatalf("expected cooldown to block order, got %+v submits=%+v", res2, broker.submits)
	}
}

func TestPositionMonitorGuardsOpenSellSessionHaltAndConfirmed(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openET := time.Date(2026, 6, 8, 10, 30, 0, 0, et)    // Monday regular open
	weekendET := time.Date(2026, 6, 6, 10, 30, 0, 0, et) // Saturday closed

	mr := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true},
	}
	broker := &fakeBroker{
		submitOK: true,
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 80}, // -20% <= -8%
		},
		todayOrders: []tradeexec.Order{
			{Symbol: "AAPL.US", Side: "SELL", Status: "Submitted", Quantity: 4, ExecutedQuantity: 0},
		},
	}

	// 1. Fail-Closed halt when Redis errors
	kvErr := newMemKV()
	kvErr.errOn[tradeexec.HaltRedisKey] = errors.New("redis down")
	outHalt, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr}, broker, kvErr, EncKeys{}, nil, openET)
	if err != nil || outHalt["soldCount"] != 0 || len(broker.submits) != 0 {
		t.Fatalf("fail-closed halt must block sell: out=%+v submits=%+v err=%v", outHalt, broker.submits, err)
	}

	// 2. Closed market session blocks sell
	kv := newMemKV()
	outClosed, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr}, broker, kv, EncKeys{}, nil, weekendET)
	if err != nil || outClosed["soldCount"] != 0 || len(broker.submits) != 0 {
		t.Fatalf("closed session must block sell: out=%+v submits=%+v err=%v", outClosed, broker.submits, err)
	}

	// 3. Valid session: deducts OpenSellQuantity (10 - 4 = 6), sends collared LO, writes confirmed risk event
	mr.risks = nil
	outOK, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr}, broker, kv, EncKeys{}, nil, openET)
	if err != nil || outOK["soldCount"] != 1 || len(broker.submits) != 1 {
		t.Fatalf("expected 1 sell submitted, got out=%+v submits=%+v err=%v", outOK, broker.submits, err)
	}
	sub := broker.submits[0]
	if sub.Quantity != 6 || sub.OrderType != "LO" || sub.Price != tradeexec.CollarLimitPrice(80, "SELL", "US", 0.015) {
		t.Fatalf("unexpected stop-loss order: %+v", sub)
	}
	if len(mr.risks) != 1 || mr.risks[0].review != "confirmed" || mr.risks[0].handled != "1" {
		t.Fatalf("expected risk review_status=confirmed, got %+v", mr.risks)
	}

	// 4. Cooldown lock prevents duplicate stop-loss sell on next poll
	outDup, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr}, broker, kv, EncKeys{}, nil, openET)
	if err != nil || outDup["soldCount"] != 0 || len(broker.submits) != 1 {
		t.Fatalf("expected cooldown lock to block second stop-loss sell: out=%+v submits=%d", outDup, len(broker.submits))
	}
}

func TestLocalFactorStrategyEvaluate(t *testing.T) {
	ctx := context.Background()
	mem := klineread.NewMemStore()
	base := time.Now().AddDate(0, 0, -90)
	for i := 0; i < 80; i++ {
		p := 100.0 + float64(i)*0.8
		mem.UpsertDaily(klineread.DailyRow{
			Symbol:    "AAPL",
			Market:    "US",
			TradeDate: base.AddDate(0, 0, i).Format("2006-01-02"),
			Open:      p * 0.99,
			High:      p * 1.01,
			Low:       p * 0.98,
			Close:     p,
			Volume:    1000000.0 + float64(i)*10000,
		})
	}

	strat := &LocalFactorStrategy{Reader: klineread.New(mem)}
	got, err := strat.Evaluate(ctx, "balanced", 1, []Target{{Symbol: "AAPL", Market: "US"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Symbol != "AAPL" || got[0].Market != "US" || got[0].Price <= 0 {
		t.Fatalf("unexpected local strategy signal: %+v", got)
	}
	if got[0].Signal != "BUY" && got[0].Signal != "HOLD" && got[0].Signal != "SELL" {
		t.Fatalf("invalid signal %q", got[0].Signal)
	}
}

type memDriverConn struct {
	query     string
	execQuery string
	rows      [][]driver.Value
	affected  int64
}

func (c *memDriverConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *memDriverConn) Driver() driver.Driver                        { return nil }
func (c *memDriverConn) Prepare(string) (driver.Stmt, error)          { return nil, nil }
func (c *memDriverConn) Close() error                                 { return nil }
func (c *memDriverConn) Begin() (driver.Tx, error)                    { return nil, nil }
func (c *memDriverConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.query = q
	return &memDriverRows{rows: c.rows}, nil
}
func (c *memDriverConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.execQuery = q
	return driver.RowsAffected(c.affected), nil
}

type memDriverRows struct {
	rows [][]driver.Value
	idx  int
}

func (r *memDriverRows) Columns() []string { return []string{"market", "symbol", "quantity", "price"} }
func (r *memDriverRows) Close() error      { return nil }
func (r *memDriverRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestTodayStatsBuyOnlyAndUSDConversion(t *testing.T) {
	conn := &memDriverConn{
		rows: [][]driver.Value{
			{"US", "AAPL", float64(10), float64(100)},    // 1000 USD
			{"HK", "0700.HK", float64(100), float64(78)}, // 7800 HKD = 1000 USD
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	repo := &Repo{DB: db}
	fx := tradeexec.FxRates{USDHKD: 7.8, USDCNY: 7.2}
	cnt, usd, err := repo.TodayStats(context.Background(), 1, fx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conn.query, "UPPER(side) = 'BUY'") {
		t.Fatalf("TodayStats must filter side='BUY', got SQL: %s", conn.query)
	}
	if cnt != 2 || math.Abs(usd-2000) > 1e-6 {
		t.Fatalf("cnt=%d usd=%v want cnt=2 usd=2000", cnt, usd)
	}
}

func TestClaimDailyItemSQLAndRowsAffected(t *testing.T) {
	conn := &memDriverConn{affected: 1}
	db := sql.OpenDB(conn)
	defer db.Close()
	repo := &Repo{DB: db}

	ok, err := repo.ClaimDailyItem(context.Background(), 42)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if !strings.Contains(conn.execQuery, "SET status='submitting'") || !strings.Contains(conn.execQuery, "status IN ('listed','queued')") {
		t.Fatalf("unexpected claim SQL: %s", conn.execQuery)
	}

	conn.affected = 0
	ok2, err := repo.ClaimDailyItem(context.Background(), 42)
	if err != nil || ok2 {
		t.Fatalf("expected false when RowsAffected==0, ok=%v err=%v", ok2, err)
	}
}

func TestDailyListScanUsesMarketTradingDay(t *testing.T) {
	// 2026-05-04 is CN Labor Day holiday (closed in CN) while US/HK are open.
	cnDay := time.Date(2026, 5, 4, 10, 0, 0, 0, time.UTC)
	if tradeexec.IsTradingDay("CN", cnDay) {
		t.Fatal("2026-05-04 must be closed in CN")
	}
	if !tradeexec.IsTradingDay("US", cnDay) || !tradeexec.IsTradingDay("HK", cnDay) {
		t.Fatal("2026-05-04 must be open in US and HK")
	}
}

func TestMergeTargetsDropsCN(t *testing.T) {
	got := mergeTargets([]Target{{Symbol: "AAPL", Market: "US"}, {Symbol: "600519", Market: "CN"}, {Symbol: "700", Market: "HK"}})
	if len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func fmtString(v interface{}) string {
	if v == nil {
		return ""
	}
	return v.(string)
}

func TestDailyListOpenRespectsUserTradeLockAndRecordsClientOrderIDOnUnknown(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openET := time.Date(2026, 11, 23, 10, 0, 0, 0, et)

	kv := newMemKV()
	kv.vals[userTradeLockKey(1)] = "other-cycle"
	mr := &memRepo{
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.2},
	}
	// Daily list open skips locked user while still leaving item queued
	broker := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 20000, AvailableCash: 20000}}},
		quotes:   []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 100}},
	}
	mrLock := &memRepo{
		creds:       testCreds(),
		settings:    tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.2},
		queuedItems: []DailyItem{{ItemID: 54, UserID: 1, Symbol: "AAPL", Market: "US", Status: "queued", Price: 100}},
		claimOK:     map[int64]bool{54: true},
	}
	lockRes, err := runDailyListOpenWithStore(ctx, &Repo{mock: mrLock}, broker, kv, EncKeys{}, openET)
	if err != nil {
		t.Fatal(err)
	}
	if len(broker.submits) != 0 || lockRes["count"] != 0 {
		t.Fatalf("expected locked user daily list skipped, got res=%+v submits=%+v", lockRes, broker.submits)
	}

	// Submitting persists cid=dl_<listId>_<itemId>_<unix> BEFORE SubmitOrder, and unknown keeps it in Error
	item := DailyItem{ItemID: 55, ListID: 12, UserID: 1, Symbol: "AAPL", Market: "US", Status: "queued", Price: 100}
	res := placeOrQueueWithRisk(ctx, &Repo{mock: mr}, &fakeBroker{submitUnknown: true, quotes: broker.quotes}, testCreds(), item, true, "", openET, &dailyListRiskState{
		loaded: true, account: broker.account, netAssets: 20000, availableCash: 20000, fx: tradeexec.NewFxRates(),
		settings: mr.settings, todayBought: map[string]struct{}{},
	})
	if res["unknown"] != true {
		t.Fatalf("expected unknown=true in return, got %+v", res)
	}
	wantCID := fmt.Sprintf("dl_12_55_%d", openET.Unix())
	if len(mr.updatedItems) < 2 ||
		mr.updatedItems[0].Status != "submitting" || mr.updatedItems[0].Error != "cid="+wantCID ||
		mr.updatedItems[len(mr.updatedItems)-1].Status != "unknown" ||
		!strings.Contains(mr.updatedItems[len(mr.updatedItems)-1].Error, "cid="+wantCID) {
		t.Fatalf("expected submitting pre-persist and unknown cid=%s, got %+v", wantCID, mr.updatedItems)
	}
}

func TestPositionMonitorLockAndClientOrderIDIncludesSymbol(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openET := time.Date(2026, 11, 23, 10, 0, 0, 0, et)

	// 1) User lock held -> stop-loss submit skipped while alert is still recorded
	kv := newMemKV()
	kv.vals[userTradeLockKey(1)] = "other-cycle"
	mr := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true},
	}
	broker := &fakeBroker{
		submitOK: true,
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 80},
		},
	}
	out, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr}, broker, kv, EncKeys{}, nil, openET)
	if err != nil {
		t.Fatal(err)
	}
	if out["soldCount"] != 0 || len(broker.submits) != 0 {
		t.Fatalf("expected lock to defer stop-loss sell, got %+v submits=%+v", out, broker.submits)
	}
	if len(mr.risks) != 1 || !strings.Contains(mr.risks[0].content, "并发自动交易任务") {
		t.Fatalf("expected alert still recorded with lock notice, got %+v", mr.risks)
	}

	// 2) Lock released + unknown submit -> ClientOrderID contains symbol and decision keeps cid=
	delete(kv.vals, userTradeLockKey(1))
	mr2 := &memRepo{users: []int{1}, creds: testCreds(), settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true}}
	broker2 := &fakeBroker{
		submitUnknown: true,
		positions:     []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 80}},
	}
	if _, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr2}, broker2, kv, EncKeys{}, nil, openET); err != nil {
		t.Fatal(err)
	}
	if len(broker2.submits) != 1 || !strings.Contains(broker2.submits[0].ClientOrderID, "AAPL") {
		t.Fatalf("expected ClientOrderID to include symbol AAPL, got %+v", broker2.submits)
	}
	if len(mr2.decisions) != 1 || mr2.decisions[0].Status != "unknown" || !strings.Contains(mr2.decisions[0].Error, "cid=sl_1_AAPL_") {
		t.Fatalf("expected unknown stop-loss decision with cid, got %+v", mr2.decisions)
	}
	if _, stillLocked := kv.vals[userTradeLockKey(1)]; stillLocked {
		t.Fatal("user trade lock must be released after position monitor finishes")
	}
}

func TestAutoScanDailyListSentimentGuardAndDynamicStopLoss(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openET := time.Date(2026, 11, 23, 10, 0, 0, 0, et)

	// 1) riskSymbolCandidates handles HK 4/5-digit zero padding and US bare/suffixed codes
	hkCands := riskSymbolCandidates("700", "HK")
	if !containsFoldCandidate(hkCands, "0700.HK") || !containsFoldCandidate(hkCands, "00700.HK") {
		t.Fatalf("unexpected HK candidates: %v", hkCands)
	}
	usCands := riskSymbolCandidates("aapl.us", "US")
	if !containsFoldCandidate(usCands, "AAPL") || !containsFoldCandidate(usCands, "AAPL.US") {
		t.Fatalf("unexpected US candidates: %v", usCands)
	}

	// 2) autoscan blocks BUY on sentiment_guard but never blocks SELL exits
	mrAuto := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.2},
		watch: []Target{
			{Symbol: "TSLA", Market: "US"},
			{Symbol: "AAPL", Market: "US"},
		},
		sentimentBlocked: map[string]string{
			"TSLA": "触发负面舆情熔断(舆情Guard)：近72h舆情分 -65.0 <= -50.0",
			"AAPL": "触发负面舆情熔断(舆情Guard)：近72h舆情分 -65.0 <= -50.0",
		},
	}
	brokerAuto := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 150, LastPrice: 155},
		},
		quotes: []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 155}, {Symbol: "TSLA.US", LastDone: 220}},
	}
	stratAuto := &fakeStrategy{signals: []StrategySignal{
		{Symbol: "TSLA", Market: "US", Signal: "BUY", Confidence: 85, Score: 80, Price: 220},
		{Symbol: "AAPL", Market: "US", Signal: "SELL", Confidence: 80, Score: 40, Price: 155},
	}}
	autoRes, err := runAutoTradeScanAt(ctx, &Repo{mock: mrAuto}, brokerAuto, stratAuto, newMemKV(), EncKeys{}, map[string]interface{}{"userId": 1}, openET)
	if err != nil {
		t.Fatal(err)
	}
	if len(brokerAuto.submits) != 1 || brokerAuto.submits[0].Symbol != "AAPL" || brokerAuto.submits[0].Side != "SELL" {
		t.Fatalf("expected only SELL AAPL submitted while BUY TSLA blocked, submits=%+v res=%+v", brokerAuto.submits, autoRes)
	}
	skips, _ := autoRes["skippedReasons"].([]map[string]string)
	foundTSLABlock := false
	for _, s := range skips {
		if s["symbol"] == "TSLA" && strings.Contains(s["reason"], "负面舆情熔断") {
			foundTSLABlock = true
		}
	}
	if !foundTSLABlock {
		t.Fatalf("expected TSLA blocked reason in skippedReasons, got %+v", skips)
	}

	// 3) dailylist open blocks BUY when CheckSentimentGuard triggers
	mrDL := &memRepo{
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.2},
		claimOK:  map[int64]bool{61: true},
		sentimentBlocked: map[string]string{
			"NVDA": "触发负面舆情熔断(测试)：近72h舆情分 -72.0 <= -50.0",
		},
	}
	dlItem := DailyItem{ItemID: 61, ListID: 9, UserID: 1, Symbol: "NVDA", Market: "US", Status: "queued", Price: 120}
	dlRes := placeOrQueueWithRisk(ctx, &Repo{mock: mrDL}, brokerAuto, testCreds(), dlItem, true, "", openET, &dailyListRiskState{
		loaded: true, account: brokerAuto.account, netAssets: 50000, availableCash: 50000, fx: tradeexec.NewFxRates(),
		settings: mrDL.settings, todayBought: map[string]struct{}{},
	})
	if dlRes["ok"] != false || !strings.Contains(fmt.Sprint(dlRes["message"]), "负面舆情熔断") || len(mrDL.updatedItems) == 0 || mrDL.updatedItems[len(mrDL.updatedItems)-1].Status != "skipped" {
		t.Fatalf("expected dailylist BUY skipped by sentiment guard, got res=%+v updated=%+v", dlRes, mrDL.updatedItems)
	}

	// 4) position monitor uses custom -5.0% stop_loss rule (triggers on -6% drop while default -8% wouldn't)
	mrMon := &memRepo{
		users:       []int{1},
		creds:       testCreds(),
		settings:    tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true},
		stopLossPct: map[string]float64{"MSFT": -5.0},
	}
	brokerMon := &fakeBroker{
		submitOK: true,
		positions: []tradeexec.Position{
			{Symbol: "MSFT.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 94},
		},
	}
	monOut, err := runPositionMonitorWithStore(ctx, &Repo{mock: mrMon}, brokerMon, newMemKV(), EncKeys{}, nil, openET)
	if err != nil {
		t.Fatal(err)
	}
	if monOut["soldCount"] != 1 || len(brokerMon.submits) != 1 || brokerMon.submits[0].Symbol != "MSFT" {
		t.Fatalf("expected custom -5.0%% stop_loss to trigger sell on -6%% drop, out=%+v submits=%+v", monOut, brokerMon.submits)
	}
}

type quantHRGuardConn struct{}

func (c *quantHRGuardConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *quantHRGuardConn) Driver() driver.Driver                        { return nil }
func (c *quantHRGuardConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *quantHRGuardConn) Close() error                                 { return nil }
func (c *quantHRGuardConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *quantHRGuardConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM plat_risk_rule") {
		return &quantHRGuardRows{
			cols: []string{"rule_name", "symbol", "threshold"},
			vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
		}, nil
	}
	if strings.Contains(query, "FROM sentiment_entity_impact") {
		return &quantHRGuardRows{
			cols: []string{"event_type", "summary", "sentiment", "surprise"},
			vals: [][]driver.Value{{"delisting_risk", "收到退市风险警示", -0.95, -2.0}},
		}, nil
	}
	return &quantHRGuardRows{}, nil
}

type quantHRGuardRows struct {
	cols []string
	vals [][]driver.Value
	idx  int
}

func (r *quantHRGuardRows) Columns() []string { return r.cols }
func (r *quantHRGuardRows) Close() error      { return nil }
func (r *quantHRGuardRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

func TestRepoCheckSentimentGuardHighRiskFastCircuit(t *testing.T) {
	db := sql.OpenDB(&quantHRGuardConn{})
	defer db.Close()
	repo := &Repo{DB: db}
	blocked, reason := repo.CheckSentimentGuard(context.Background(), 1, "0700.HK", "HK")
	if !blocked || !strings.Contains(reason, "高危事件直通熔断") || !strings.Contains(reason, "delisting_risk") {
		t.Fatalf("expected immediate high-risk circuit breaker block, got blocked=%v reason=%q", blocked, reason)
	}
}

type quantPhase3GuardConn struct {
	fn      func(query string, args []driver.Value) (driver.Rows, error)
	queries []string
	args    [][]driver.Value
}

func (c *quantPhase3GuardConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *quantPhase3GuardConn) Driver() driver.Driver                        { return nil }
func (c *quantPhase3GuardConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *quantPhase3GuardConn) Close() error                                 { return nil }
func (c *quantPhase3GuardConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *quantPhase3GuardConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	args := make([]driver.Value, len(named))
	for i, nv := range named {
		args[i] = nv.Value
	}
	c.queries = append(c.queries, query)
	c.args = append(c.args, args)
	if c.fn != nil {
		return c.fn(query, args)
	}
	return &quantHRGuardRows{}, nil
}

func TestCheckSentimentGuardPhase3RevokedMarketAndLegacyFallback(t *testing.T) {
	t.Run("revoked_excluded_and_market_isolated", func(t *testing.T) {
		conn := &quantPhase3GuardConn{
			fn: func(query string, args []driver.Value) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM plat_risk_rule"):
					return &quantHRGuardRows{
						cols: []string{"rule_name", "symbol", "threshold"},
						vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
					}, nil
				case strings.Contains(query, "FROM sentiment_entity_impact"):
					if !strings.Contains(query, "COALESCE(revoked, 0) = 0") || !strings.Contains(query, "UPPER(IFNULL(market,''))") {
						t.Fatalf("expected revoked and market filter in query: %s", query)
					}
					if len(args) < 3 || args[0] != "HK" || args[1] != "HK" {
						t.Fatalf("expected HK market args first, got %#v", args)
					}
					return &quantHRGuardRows{cols: []string{"event_type", "summary", "sentiment", "surprise"}}, nil
				case strings.Contains(query, "FROM algo_symbol_sentiment"):
					if !strings.Contains(query, "UPPER(IFNULL(market,''))") || len(args) < 3 || args[0] != "HK" {
						t.Fatalf("expected HK market filter in sentiment query: %s args=%#v", query, args)
					}
					return &quantHRGuardRows{cols: []string{"score", "news_count", "last_title"}}, nil
				default:
					return &quantHRGuardRows{}, nil
				}
			},
		}
		db := sql.OpenDB(conn)
		defer db.Close()
		blocked, reason := (&Repo{DB: db}).CheckSentimentGuard(context.Background(), 2, "0700.HK", "HK")
		if blocked || reason != "" {
			t.Fatalf("expected no block when revoked/other-market rows filtered out, got blocked=%v reason=%q", blocked, reason)
		}
	})

	t.Run("legacy_fallback_missing_revoked_and_market", func(t *testing.T) {
		impactCalls := 0
		wantCandLen := len(riskSymbolCandidates("0700.HK", "HK"))
		conn := &quantPhase3GuardConn{
			fn: func(query string, args []driver.Value) (driver.Rows, error) {
				if strings.Contains(query, "FROM plat_risk_rule") {
					return &quantHRGuardRows{
						cols: []string{"rule_name", "symbol", "threshold"},
						vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
					}, nil
				}
				if strings.Contains(query, "FROM sentiment_entity_impact") {
					impactCalls++
					switch impactCalls {
					case 1:
						return nil, errors.New("Error 1054 (42S22): Unknown column 'revoked' in 'where clause'")
					case 2:
						return nil, errors.New("Error 1054 (42S22): Unknown column 'market' in 'where clause'")
					default:
						if len(args) != wantCandLen {
							t.Fatalf("expected %d symbol candidate args after stripping market/revoked, got %d (%#v)", wantCandLen, len(args), args)
						}
						return &quantHRGuardRows{
							cols: []string{"event_type", "summary", "sentiment", "surprise"},
							vals: [][]driver.Value{{"regulatory_probe", "兼容旧库高危事件", -0.88, -1.6}},
						}, nil
					}
				}
				return &quantHRGuardRows{}, nil
			},
		}
		db := sql.OpenDB(conn)
		defer db.Close()
		blocked, reason := (&Repo{DB: db}).CheckSentimentGuard(context.Background(), 2, "0700.HK", "HK")
		if !blocked || !strings.Contains(reason, "regulatory_probe") || impactCalls != 3 {
			t.Fatalf("expected legacy 2-step fallback block (calls=%d), got blocked=%v reason=%q", impactCalls, blocked, reason)
		}
	})

	t.Run("sentiment_score_market_fallback_blocks", func(t *testing.T) {
		sentCalls := 0
		wantCandLen := len(riskSymbolCandidates("AAPL", "US"))
		conn := &quantPhase3GuardConn{
			fn: func(query string, args []driver.Value) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM plat_risk_rule"):
					return &quantHRGuardRows{
						cols: []string{"rule_name", "symbol", "threshold"},
						vals: [][]driver.Value{{"负面风控", "", 40.0}},
					}, nil
				case strings.Contains(query, "FROM sentiment_entity_impact"):
					return &quantHRGuardRows{cols: []string{"event_type", "summary", "sentiment", "surprise"}}, nil
				case strings.Contains(query, "FROM algo_symbol_sentiment"):
					sentCalls++
					if sentCalls == 1 {
						return nil, errors.New("Error 1054 (42S22): Unknown column 'market' in 'where clause'")
					}
					if len(args) != wantCandLen {
						t.Fatalf("expected %d candidate args after stripping market, got %d", wantCandLen, len(args))
					}
					return &quantHRGuardRows{
						cols: []string{"score", "news_count", "last_title"},
						vals: [][]driver.Value{{-58.5, int64(6), "指引下调"}},
					}, nil
				default:
					return &quantHRGuardRows{}, nil
				}
			},
		}
		db := sql.OpenDB(conn)
		defer db.Close()
		blocked, reason := (&Repo{DB: db}).CheckSentimentGuard(context.Background(), 3, "AAPL", "US")
		if !blocked || !strings.Contains(reason, "负面舆情熔断") || sentCalls != 2 {
			t.Fatalf("expected sentiment market fallback block (calls=%d), got blocked=%v reason=%q", sentCalls, blocked, reason)
		}
	})
}
