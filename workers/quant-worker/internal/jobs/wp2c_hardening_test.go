package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

type wp2cBroker struct {
	fakeBroker
	posErr        error
	histDaysCalls []struct{ days, maxCount int }
	histOrders    []tradeexec.Order
	onPositions   func()
	onTodayOrders func()
}

func (b *wp2cBroker) Positions(ctx context.Context, creds tradeexec.Creds) ([]tradeexec.Position, error) {
	if b.onPositions != nil {
		b.onPositions()
	}
	if b.posErr != nil {
		return nil, b.posErr
	}
	return b.fakeBroker.Positions(ctx, creds)
}

func (b *wp2cBroker) TodayOrders(ctx context.Context, creds tradeexec.Creds) ([]tradeexec.Order, error) {
	if b.onTodayOrders != nil {
		b.onTodayOrders()
	}
	return b.fakeBroker.TodayOrders(ctx, creds)
}

func (b *wp2cBroker) HistoryOrdersDays(_ context.Context, _ tradeexec.Creds, days, maxCount int) ([]tradeexec.Order, error) {
	b.histDaysCalls = append(b.histDaysCalls, struct{ days, maxCount int }{days: days, maxCount: maxCount})
	return b.histOrders, nil
}

func TestAutoScanFailClosedOnPositionsOrOrdersError(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	usOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, et)

	cases := []struct {
		name   string
		posErr error
		ordErr error
	}{
		{"positions_error", errors.New("positions rpc fail"), nil},
		{"today_orders_error", nil, errors.New("orders rpc fail")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mr := &memRepo{
				users:    []int{1},
				creds:    testCreds(),
				settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.20},
				watch:    []Target{{Symbol: "NVDA", Market: "US"}},
			}
			br := &wp2cBroker{
				fakeBroker: fakeBroker{
					submitOK:       true,
					todayOrdersErr: tc.ordErr,
					account:        tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 100000}}},
					quotes:         []tradeexec.Quote{{Symbol: "NVDA.US", LastDone: 100}},
				},
				posErr: tc.posErr,
			}
			strat := fakeStrategy{signals: []StrategySignal{{Symbol: "NVDA", Market: "US", Signal: "BUY", Confidence: 90, Score: 90, Price: 100}}}
			res, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, br, strat, newMemKV(), EncKeys{}, 1, "balanced", usOpen)
			if err != nil {
				t.Fatal(err)
			}
			if res["submitAllowed"] != false || res["submittedOrdersCount"] != 0 || len(br.submits) != 0 {
				t.Fatalf("expected Fail-Closed when %s, got res=%+v submits=%+v", tc.name, res, br.submits)
			}
		})
	}
}

func TestAutoScanSellUsesSellableQuantityAndDoesNotReleaseCashBeforeFill(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	usOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, et)

	// 1) Frozen position (Quantity=10, AvailableQuantity=0) must NOT sell.
	mrFrozen := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.20},
		watch:    []Target{{Symbol: "AAPL", Market: "US"}},
	}
	brFrozen := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 0, CostPrice: 100, LastPrice: 100},
		},
		quotes: []tradeexec.Quote{{Symbol: "AAPL.US", LastDone: 100}},
	}
	resFrozen, err := runWatchlistCycleAt(ctx, &Repo{mock: mrFrozen}, brFrozen, fakeStrategy{signals: []StrategySignal{
		{Symbol: "AAPL", Market: "US", Signal: "SELL", Confidence: 90, Score: 20, Price: 100},
	}}, newMemKV(), EncKeys{}, 1, "balanced", usOpen)
	if err != nil {
		t.Fatal(err)
	}
	if len(brFrozen.submits) != 0 || resFrozen["submittedOrdersCount"] != 0 {
		t.Fatalf("frozen T+1 position must not sell, submits=%+v res=%+v", brFrozen.submits, resFrozen)
	}

	// 2) Submitted LO SELL must NOT increase availableCash or reduce totalMV for a subsequent BUY in the same cycle.
	mrCash := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.50, MaxSymbolPositionPct: 0.30},
		watch:    []Target{{Symbol: "AAPL", Market: "US"}, {Symbol: "NVDA", Market: "US"}},
	}
	brCash := &fakeBroker{
		submitOK: true,
		// AvailableCash is 1000 (< NVDA lot / target), TotalMV is 99,500 out of 100,000 NAV -> grossRoom = 500.
		// Selling 100 AAPL @ 100 ($10,000) in LO status MUST NOT release cash or grossRoom to buy more than $500 of NVDA!
		account: tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 1000}}},
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 100, AvailableQuantity: 100, CostPrice: 100, LastPrice: 100, MarketValue: 10000},
			{Symbol: "MSFT.US", Quantity: 895, AvailableQuantity: 895, CostPrice: 100, LastPrice: 100, MarketValue: 89500},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"US": {
				{Symbol: "AAPL.US", LastDone: 100},
				{Symbol: "MSFT.US", LastDone: 100},
				{Symbol: "NVDA.US", LastDone: 600}, // 1 share at collar ~609 > grossRoom $500
			},
		},
	}
	stratCash := fakeStrategy{signals: []StrategySignal{
		{Symbol: "AAPL", Market: "US", Signal: "SELL", Confidence: 95, Score: 95, Price: 100},
		{Symbol: "NVDA", Market: "US", Signal: "BUY", Confidence: 90, Score: 90, Price: 600},
	}}
	resCash, err := runWatchlistCycleAt(ctx, &Repo{mock: mrCash}, brCash, stratCash, newMemKV(), EncKeys{}, 1, "balanced", usOpen)
	if err != nil {
		t.Fatal(err)
	}
	if len(brCash.submits) != 1 || brCash.submits[0].Side != "SELL" || brCash.submits[0].Symbol != "AAPL" {
		t.Fatalf("submitted LO SELL must not fund NVDA BUY before fill; submits=%+v res=%+v", brCash.submits, resCash)
	}
}

func TestAutoScanSizesByCollarOrderPrice(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	usOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, et)

	mr := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.50, MaxSymbolPositionPct: 0.30},
		watch:    []Target{{Symbol: "NVDA", Market: "US"}},
	}
	// Cash is strictly $1000, rt=$100 -> collar limit price = $101.50.
	// Sizing by orderPrice yields floor(1000 / 101.50) = 9 shares ($913.50 <= $1000), NEVER 10 shares ($1015 > $1000).
	br := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 1000}}},
		quotes:   []tradeexec.Quote{{Symbol: "NVDA.US", LastDone: 100}},
	}
	res, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, br, fakeStrategy{signals: []StrategySignal{
		{Symbol: "NVDA", Market: "US", Signal: "BUY", Confidence: 90, Score: 90, Price: 100},
	}}, newMemKV(), EncKeys{}, 1, "balanced", usOpen)
	if err != nil {
		t.Fatal(err)
	}
	if len(br.submits) != 1 || br.submits[0].Quantity != 9 {
		t.Fatalf("expected 9 shares sized by collar orderPrice=101.50 (<= $1000 cash), got submits=%+v res=%+v", br.submits, res)
	}
	if br.submits[0].Quantity*br.submits[0].Price > 1000.0+1e-6 {
		t.Fatalf("order notional %v exceeded available cash 1000", br.submits[0].Quantity*br.submits[0].Price)
	}
}

func TestAutoScanAndDailyListMergeBrokerTodayExposureAndMarketScopedDedupe(t *testing.T) {
	ctx := context.Background()
	hkLoc, _ := time.LoadLocation("Asia/Hong_Kong")
	hkOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, hkLoc)

	mr := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.20},
		watch:    []Target{{Symbol: "00700.HK", Market: "HK"}, {Symbol: "9988.HK", Market: "HK"}},
	}
	// Broker TodayOrders has a manual BUY on 700.HK (7800 HKD = $1000 USD) when DB has 0 records.
	// 1) 00700.HK must be skipped via ShouldSkipDuplicateBuyMarket (canonical "700.HK").
	// 2) Remaining daily cap = 20% * 10000 - 1000 = $1000 -> 9988.HK must respect merged notional.
	br := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 10000}}},
		todayOrders: []tradeexec.Order{
			{OrderID: "MAN-1", Symbol: "700.HK", Side: "Buy", Status: "Filled", Quantity: 100, Price: 78, Currency: "HKD"},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"HK": {
				{Symbol: "0700.HK", LastDone: 78},
				{Symbol: "9988.HK", LastDone: 50},
			},
		},
	}
	strat := fakeStrategy{signals: []StrategySignal{
		{Symbol: "00700.HK", Market: "HK", Signal: "BUY", Confidence: 95, Score: 95, Price: 78},
		{Symbol: "9988.HK", Market: "HK", Signal: "BUY", Confidence: 90, Score: 90, Price: 50},
	}}
	res, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, br, strat, newMemKV(), EncKeys{}, 1, "balanced", hkOpen)
	if err != nil {
		t.Fatal(err)
	}
	if len(br.submits) != 1 || br.submits[0].Symbol != "9988.HK" {
		t.Fatalf("expected 00700.HK deduped via broker TodayOrders and only 9988.HK submitted, submits=%+v res=%+v", br.submits, res)
	}

	// DailyList loadUserDailyRiskState must fail closed when broker.TodayOrders returns error.
	brErr := &fakeBroker{
		account:        br.account,
		todayOrdersErr: errors.New("today orders timeout"),
	}
	st := loadUserDailyRiskState(ctx, &Repo{mock: mr}, brErr, testCreds(), 1)
	if st.loaded || !strings.Contains(st.loadErr, "Fail-Closed") {
		t.Fatalf("expected loadUserDailyRiskState fail-closed on TodayOrders error, got %+v", st)
	}
}

func TestAutoScanAndDailyListRejectExtendedHoursAndHalfDays(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	hkLoc, _ := time.LoadLocation("Asia/Hong_Kong")

	blockedCases := []struct {
		name   string
		market string
		symbol string
		now    time.Time
	}{
		{"us_premarket", "US", "AAPL", time.Date(2026, 6, 8, 8, 0, 0, 0, et)},
		{"us_overnight", "US", "AAPL", time.Date(2026, 6, 8, 21, 0, 0, 0, et)},
		{"us_halfday_after_1300", "US", "AAPL", time.Date(2026, 11, 27, 14, 0, 0, 0, et)},
		{"hk_halfday_afternoon", "HK", "0700.HK", time.Date(2026, 12, 24, 14, 0, 0, 0, hkLoc)},
	}

	for _, tc := range blockedCases {
		t.Run("autoscan_"+tc.name, func(t *testing.T) {
			mr := &memRepo{
				users:    []int{1},
				creds:    testCreds(),
				settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.20},
				watch:    []Target{{Symbol: tc.symbol, Market: tc.market}},
			}
			br := &fakeBroker{
				submitOK: true,
				account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
				quotes:   []tradeexec.Quote{{Symbol: tradeexec.ToLongbridgeSymbol(tc.symbol, tc.market), LastDone: 100}},
			}
			res, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, br, fakeStrategy{signals: []StrategySignal{
				{Symbol: tc.symbol, Market: tc.market, Signal: "BUY", Confidence: 90, Score: 90, Price: 100},
			}}, newMemKV(), EncKeys{}, 1, "balanced", tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if len(br.submits) != 0 || res["submittedOrdersCount"] != 0 {
				t.Fatalf("%s must block BUY in autoscan, submits=%+v res=%+v", tc.name, br.submits, res)
			}
		})

		t.Run("dailylist_"+tc.name, func(t *testing.T) {
			mr := &memRepo{
				creds:       testCreds(),
				settings:    tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.20},
				queuedItems: []DailyItem{{ItemID: 88, UserID: 1, Symbol: tc.symbol, Market: tc.market, Status: "queued", Price: 100}},
				claimOK:     map[int64]bool{88: true},
			}
			br := &fakeBroker{
				submitOK: true,
				account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 50000, AvailableCash: 50000}}},
				quotes:   []tradeexec.Quote{{Symbol: tradeexec.ToLongbridgeSymbol(tc.symbol, tc.market), LastDone: 100}},
			}
			out, err := runDailyListOpenWithStore(ctx, &Repo{mock: mr}, br, newMemKV(), EncKeys{}, tc.now)
			if err != nil {
				t.Fatal(err)
			}
			if len(br.submits) != 0 || out["count"] != 0 {
				t.Fatalf("%s must not trigger dailylist open, submits=%+v out=%+v", tc.name, br.submits, out)
			}
			// Even direct forceSubmit must reject non-regular sessions.
			outForce := placeOrQueueWithRisk(ctx, &Repo{mock: mr}, br, testCreds(), mr.queuedItems[0], true, "", tc.now, &dailyListRiskState{
				loaded: true, account: br.account, netAssets: 50000, availableCash: 50000, fx: tradeexec.NewFxRates(),
				settings: mr.settings, todayBought: map[string]struct{}{},
			})
			if outForce["ok"] != false || len(br.submits) != 0 {
				t.Fatalf("%s must block forceSubmit in non-regular session, out=%+v submits=%+v", tc.name, outForce, br.submits)
			}
		})
	}
}

func TestPrefetchPositionRealtimePricesPreventsCostUnderestimation(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	usOpen := time.Date(2026, 6, 8, 10, 0, 0, 0, et)

	mr := &memRepo{
		users:    []int{1},
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.50, MaxSymbolPositionPct: 0.30},
		watch:    []Target{{Symbol: "NVDA", Market: "US"}},
	}
	// Held position cost = 500 * $100 = $50,000 (MarketValue=0, LastPrice=0, matching SDKBroker.Positions),
	// but live quote doubled to $200 => real totalMV = $100,000 == 100% of NAV ($100,000)!
	// Without batch live price prefetch, cost-basis MV would look like $50,000 and wrongly permit BUY NVDA.
	br := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 50000}}},
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 500, AvailableQuantity: 500, CostPrice: 100, LastPrice: 0, MarketValue: 0, Currency: "USD"},
		},
		quotesByMkt: map[string][]tradeexec.Quote{
			"US": {
				{Symbol: "AAPL.US", LastDone: 200},
				{Symbol: "NVDA.US", LastDone: 100},
			},
		},
	}
	res, err := runWatchlistCycleAt(ctx, &Repo{mock: mr}, br, fakeStrategy{signals: []StrategySignal{
		{Symbol: "NVDA", Market: "US", Signal: "BUY", Confidence: 90, Score: 90, Price: 100},
	}}, newMemKV(), EncKeys{}, 1, "balanced", usOpen)
	if err != nil {
		t.Fatal(err)
	}
	if len(br.submits) != 0 || res["submittedOrdersCount"] != 0 {
		t.Fatalf("live position MV ($100k == 100%% NAV) must block new BUY, submits=%+v res=%+v", br.submits, res)
	}

	// DailyList loadUserDailyRiskState must also reflect live $100k totalMV.
	st := loadUserDailyRiskState(ctx, &Repo{mock: mr}, br, testCreds(), 1)
	if !st.loaded || st.totalMV != 100000 {
		t.Fatalf("expected live totalMV=100000 in dailyListRiskState, got %+v", st)
	}
}

func TestMonitorLockBeforePositionsAndForbidsKlineDrivenSell(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openET := time.Date(2026, 6, 8, 10, 30, 0, 0, et)

	// 1) Verify lock is acquired BEFORE broker.Positions and broker.TodayOrders (eliminates TOCTOU).
	kv := newMemKV()
	var events []string
	var mu sync.Mutex
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}
	br := &wp2cBroker{
		fakeBroker: fakeBroker{
			submitOK: true,
			positions: []tradeexec.Position{
				{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 80},
			},
		},
		onPositions: func() {
			kv.mu.Lock()
			_, locked := kv.vals[userTradeLockKey(1)]
			kv.mu.Unlock()
			record(fmt.Sprintf("positions:locked=%v", locked))
		},
		onTodayOrders: func() {
			kv.mu.Lock()
			_, locked := kv.vals[userTradeLockKey(1)]
			kv.mu.Unlock()
			record(fmt.Sprintf("todayOrders:locked=%v", locked))
		},
	}
	mr := &memRepo{users: []int{1}, creds: testCreds(), settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true}}
	if _, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr}, br, kv, EncKeys{}, nil, openET); err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 || events[0] != "positions:locked=true" || events[1] != "todayOrders:locked=true" {
		t.Fatalf("lock must be held before Positions and TodayOrders, got events=%v", events)
	}

	// 2) Historical daily kline fallback MUST only alert, NEVER drive live stop-loss sell!
	mrKline := &memRepo{users: []int{1}, creds: testCreds(), settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true}}
	brKline := &fakeBroker{
		submitOK: true,
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 0},
		},
		quotes: nil, // No realtime quote
	}
	klineFn := func(context.Context, string, []string) (map[string]float64, error) {
		return map[string]float64{"AAPL": 80}, nil // -20% historical close
	}
	out, err := runPositionMonitorWithStore(ctx, &Repo{mock: mrKline}, brKline, newMemKV(), EncKeys{}, klineFn, openET)
	if err != nil {
		t.Fatal(err)
	}
	if out["alertCount"] != 1 || out["soldCount"] != 0 || len(brKline.submits) != 0 {
		t.Fatalf("historical kline must alert only and never submit sell: out=%+v submits=%+v", out, brKline.submits)
	}
	if len(mrKline.risks) != 1 || !strings.Contains(mrKline.risks[0].content, "仅告警不触发自动止损卖出") {
		t.Fatalf("expected clear alert-only notice, got risks=%+v", mrKline.risks)
	}
}

func TestMonitorATRCooldownFailClosedOnRedisErrorAndNilKV(t *testing.T) {
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
	bars := make([]factor.Bar, 0, 20)
	for i := 0; i < 20; i++ {
		bars = append(bars, factor.Bar{
			Date:  time.Date(2026, 11, 10+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02"),
			Open:  110,
			High:  111,
			Low:   109,
			Close: 110, // ATR14 == 2.0
		})
	}
	repo := &atrLocalRepo{
		states: map[string]PositionExitState{
			"US:AAPL": {UserID: 7, Market: "US", Symbol: "AAPL", EntryDate: "2026-11-25", EntryPrice: 100, HighWaterMark: 120, TPStage: 0},
		},
		bars: map[string][]factor.Bar{"AAPL": bars},
	}
	br := &atrLocalBroker{
		positions: []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 112}},
	}
	// 1) Redis SetNX error on cooldown key -> Fail-Closed (no submit)
	kvErr := newMemKV()
	kvErr.errOn[stopLossCooldownKey(7, "AAPL", "US")] = errors.New("redis cooldown timeout")
	sub, unk, _, _ := processPositionDynamicExit(
		context.Background(), &Repo{mock: repo}, br, testCreds(), kvErr, 7,
		br.positions[0], "AAPL", "US", 100, 112, -8.0, now, true, 10,
	)
	if sub || unk || len(br.submits) != 0 {
		t.Fatalf("cooldown Redis error must fail closed in monitor_atr, sub=%v submits=%+v", sub, br.submits)
	}

	// 2) nil kv -> Fail-Closed (no submit)
	sub2, unk2, _, _ := processPositionDynamicExit(
		context.Background(), &Repo{mock: repo}, br, testCreds(), nil, 7,
		br.positions[0], "AAPL", "US", 100, 112, -8.0, now, true, 10,
	)
	if sub2 || unk2 || len(br.submits) != 0 {
		t.Fatalf("nil kv must fail closed in monitor_atr, sub=%v submits=%+v", sub2, br.submits)
	}
}

type failRenewKV struct {
	*memKV
	failRenew bool
}

func (f *failRenewKV) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	if strings.Contains(script, "PEXPIRE") && f.failRenew {
		return redis.NewCmdResult(int64(0), errors.New("redis renew failed"))
	}
	return f.memKV.Eval(ctx, script, keys, args...)
}

func TestAcquireUserTradeLockFailClosedAndCancelsOnRenewFailure(t *testing.T) {
	// 1) kv == nil must return error (no Fail-Open)
	if lctx, acq, rel, err := acquireUserTradeLock(context.Background(), nil, 1, "tok"); err == nil || acq || lctx != nil {
		if rel != nil {
			rel()
		}
		t.Fatalf("nil kv must fail closed, got lctx=%v acq=%v err=%v", lctx, acq, err)
	}

	// 2) Renew failure must immediately cancel lockCtx
	origInterval := userTradeLockRenewInterval
	userTradeLockRenewInterval = 10 * time.Millisecond
	t.Cleanup(func() { userTradeLockRenewInterval = origInterval })

	kv := &failRenewKV{memKV: newMemKV(), failRenew: true}
	lockCtx, acq, release, err := acquireUserTradeLock(context.Background(), kv, 7, "tok-1")
	if err != nil || !acq || lockCtx == nil {
		t.Fatalf("expected lock acquired, acq=%v err=%v", acq, err)
	}
	defer release()

	select {
	case <-lockCtx.Done():
	case <-time.After(1 * time.Second):
		t.Fatal("expected lockCtx cancelled immediately on lock renewal failure")
	}
}

func TestCheckSentimentGuardFailClosedOnDBErrors(t *testing.T) {
	errCases := []struct {
		name      string
		failTable string
	}{
		{"rule_query_error", "plat_risk_rule"},
		{"impact_query_error", "sentiment_entity_impact"},
		{"sentiment_query_error", "algo_symbol_sentiment"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			conn := &quantPhase3GuardConn{
				fn: func(query string, _ []driver.Value) (driver.Rows, error) {
					if strings.Contains(query, tc.failTable) {
						return nil, errors.New("mysql timeout")
					}
					if strings.Contains(query, "FROM plat_risk_rule") {
						return &quantHRGuardRows{
							cols: []string{"rule_name", "symbol", "threshold"},
							vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
						}, nil
					}
					return &quantHRGuardRows{cols: []string{"c1", "c2", "c3", "c4"}}, nil
				},
			}
			db := sql.OpenDB(conn)
			defer db.Close()
			blocked, reason := (&Repo{DB: db}).CheckSentimentGuard(context.Background(), 1, "AAPL", "US")
			if !blocked || !strings.Contains(reason, "Fail-Closed") {
				t.Fatalf("%s must fail closed, got blocked=%v reason=%q", tc.name, blocked, reason)
			}
		})
	}
}

func TestReadHaltFailClosedWithDBMySQLFallback(t *testing.T) {
	ctx := context.Background()
	kv := newMemKV() // Redis miss (redis.Nil)

	conn := &quantPhase3GuardConn{
		fn: func(query string, args []driver.Value) (driver.Rows, error) {
			if !strings.Contains(query, "FROM trade_halt_state") {
				t.Fatalf("unexpected query: %s", query)
			}
			if len(args) >= 1 && args[0] == "user:42" {
				return &quantHRGuardRows{
					cols: []string{"halted", "reason", "by_user", "updated_at"},
					vals: [][]driver.Value{{int64(1), "DB用户级停机", "ops", "2026-12-23 00:00:00"}},
				}, nil
			}
			return &quantHRGuardRows{cols: []string{"halted", "reason", "by_user", "updated_at"}}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	repo := &Repo{DB: db}

	st, err := readHaltFailClosedWithRepo(ctx, kv, repo, 42)
	if err != nil || !st.Halted || st.Reason != "DB用户级停机" {
		t.Fatalf("expected MySQL trade_halt_state fallback to halt user 42, got st=%+v err=%v", st, err)
	}
	stOther, errOther := readHaltFailClosedWithRepo(ctx, kv, repo, 99)
	if errOther != nil || stOther.Halted {
		t.Fatalf("expected user 99 not halted, got st=%+v err=%v", stOther, errOther)
	}

	// Verify haltDBHook interface compiles and works with custom DBReadFunc
	var _ sharedhalt.DBReadFunc = NewDBHaltReader(db)
}

func TestReconcileCallsHistoryOrdersDaysAndSQLUsesUTCTimestamp(t *testing.T) {
	ctx := context.Background()
	st := &fakeReconcileStore{
		creds: testCreds(),
		decisions: []unresolvedDecision{
			{DecisionID: 1, UserID: 1, Symbol: "AAPL", Market: "US", Error: "cid=as_1_abc", AgeMinutes: 10},
		},
	}
	br := &wp2cBroker{
		histOrders: []tradeexec.Order{{OrderID: "LB-HIST-1", Remark: "as_1_abc", Status: "Filled"}},
	}
	out, err := runReconcileUnknownOrdersWithStore(ctx, st, br, EncKeys{})
	if err != nil {
		t.Fatal(err)
	}
	if len(br.histDaysCalls) != 1 || br.histDaysCalls[0].days != 7 || br.histDaysCalls[0].maxCount != tradeexec.DefaultHistoryOrdersLimit {
		t.Fatalf("expected HistoryOrdersDays(7, %d), got %+v", tradeexec.DefaultHistoryOrdersLimit, br.histDaysCalls)
	}
	if out["reconciled"] != 1 {
		t.Fatalf("expected 1 reconciled order, got %+v", out)
	}

	// Verify SQL queries in sqlReconcileStore use UTC_TIMESTAMP() instead of NOW().
	var seenQueries []string
	conn := &quantPhase3GuardConn{
		fn: func(query string, _ []driver.Value) (driver.Rows, error) {
			seenQueries = append(seenQueries, query)
			return &quantHRGuardRows{cols: []string{"a", "b", "c", "d", "e", "f", "g", "h"}}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	sqlSt := &sqlReconcileStore{repo: &Repo{DB: db}}
	_, _ = sqlSt.ListUnresolvedDecisions(ctx)
	_, _ = sqlSt.ListUnresolvedDailyItems(ctx)
	_, _ = sqlSt.ListUnresolvedOrderIntents(ctx)
	if len(seenQueries) != 3 {
		t.Fatalf("expected 3 queries, got %d", len(seenQueries))
	}
	for _, q := range seenQueries {
		if !strings.Contains(q, "UTC_TIMESTAMP()") || strings.Contains(q, "NOW()") {
			t.Fatalf("reconcile query must use UTC_TIMESTAMP() and not NOW(): %s", q)
		}
	}
}

func TestToQuantFactorBarsPassesTurnover(t *testing.T) {
	got := toQuantFactorBars([]klineread.ValueBar{
		{Date: "2026-12-20", Open: 100, High: 105, Low: 99, Close: 104, Volume: 1000, Turnover: 103500},
	})
	if len(got) != 1 || got[0].Turnover != 103500 {
		t.Fatalf("expected Turnover=103500 passed through, got %+v", got)
	}
}
