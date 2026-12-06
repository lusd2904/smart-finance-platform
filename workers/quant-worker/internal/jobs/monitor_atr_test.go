package jobs

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

func TestComputeATR14AndEvaluateDynamicExitRules(t *testing.T) {
	bars := make([]factor.Bar, 0, 20)
	for i := 0; i < 20; i++ {
		bars = append(bars, factor.Bar{
			Date:  time.Date(2026, 11, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02"),
			Open:  100,
			High:  102,
			Low:   98,
			Close: 100,
		})
	}
	atr := ComputeATR14(bars)
	if math.Abs(atr-4.0) > 0.01 {
		t.Fatalf("expected ATR14=4.0, got %.4f", atr)
	}

	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)

	// 1. 保底硬止损优先
	dHard := EvaluateDynamicExit(DynamicExitInput{
		EntryPrice: 100, CurPrice: 91, HighWaterMark: 118, ATR14: 2, HardStopPct: -8.0, TPStage: 0, EntryDate: "2026-12-01", Now: now,
	})
	if !dHard.ShouldExit || dHard.Action != "hard_stop" || dHard.SellRatio != 1.0 || !dHard.IsRiskStop {
		t.Fatalf("expected hard_stop, got %+v", dHard)
	}

	// 2. ATR14 追踪止损（最高点 120, ATR=3 -> 追踪线 120 - 2.5*3 = 112.5；现价跌破 111 触发全平）
	dTrail := EvaluateDynamicExit(DynamicExitInput{
		EntryPrice: 100, CurPrice: 111, HighWaterMark: 120, ATR14: 3, HardStopPct: -8.0, TrailMult: 2.5, TPStage: 0, EntryDate: "2026-12-01", Now: now,
	})
	if !dTrail.ShouldExit || dTrail.Action != "atr_trail_stop" || dTrail.SellRatio != 1.0 || !dTrail.IsRiskStop {
		t.Fatalf("expected atr_trail_stop, got %+v", dTrail)
	}

	// 3. 分批止盈一档 (+12% -> 卖 50%，NextStage=1)
	dTP1 := EvaluateDynamicExit(DynamicExitInput{
		EntryPrice: 100, CurPrice: 113, HighWaterMark: 113, ATR14: 2, HardStopPct: -8.0, TPStage: 0, EntryDate: "2026-12-01", Now: now,
	})
	if !dTP1.ShouldExit || dTP1.Action != "tp_stage1" || dTP1.SellRatio != 0.50 || dTP1.NextStage != 1 || dTP1.IsRiskStop {
		t.Fatalf("expected tp_stage1 sell 50%%, got %+v", dTP1)
	}

	// 4. 分批止盈二档 (+22% -> 卖剩余 50%，NextStage=2)
	dTP2 := EvaluateDynamicExit(DynamicExitInput{
		EntryPrice: 100, CurPrice: 123, HighWaterMark: 123, ATR14: 2, HardStopPct: -8.0, TPStage: 1, EntryDate: "2026-12-01", Now: now,
	})
	if !dTP2.ShouldExit || dTP2.Action != "tp_stage2" || dTP2.SellRatio != 0.50 || dTP2.NextStage != 2 || dTP2.IsRiskStop {
		t.Fatalf("expected tp_stage2 sell 50%%, got %+v", dTP2)
	}

	// 5. 时间止损（持仓 >= 20 天且浮盈 < 3%）
	dTime := EvaluateDynamicExit(DynamicExitInput{
		EntryPrice: 100, CurPrice: 101.5, HighWaterMark: 102, ATR14: 2, HardStopPct: -8.0, TPStage: 0, EntryDate: "2026-11-10", Now: now,
	})
	if !dTime.ShouldExit || dTime.Action != "time_stop" || dTime.SellRatio != 1.0 || !dTime.IsRiskStop {
		t.Fatalf("expected time_stop, got %+v", dTime)
	}
}

type atrLocalKV struct {
	mu   sync.Mutex
	vals map[string]string
}

func newATRLocalKV() *atrLocalKV { return &atrLocalKV{vals: map[string]string{}} }

func (k *atrLocalKV) Get(_ context.Context, key string) *redis.StringCmd {
	k.mu.Lock()
	defer k.mu.Unlock()
	if v, ok := k.vals[key]; ok {
		return redis.NewStringResult(v, nil)
	}
	return redis.NewStringResult("", redis.Nil)
}

func (k *atrLocalKV) SetNX(_ context.Context, key string, value interface{}, _ time.Duration) *redis.BoolCmd {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.vals[key]; ok {
		return redis.NewBoolResult(false, nil)
	}
	k.vals[key] = toStr(value)
	return redis.NewBoolResult(true, nil)
}

func (k *atrLocalKV) Set(_ context.Context, key string, value interface{}, _ time.Duration) *redis.StatusCmd {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.vals[key] = toStr(value)
	return redis.NewStatusResult("OK", nil)
}

func (k *atrLocalKV) Exists(_ context.Context, keys ...string) *redis.IntCmd {
	k.mu.Lock()
	defer k.mu.Unlock()
	var n int64
	for _, key := range keys {
		if _, ok := k.vals[key]; ok {
			n++
		}
	}
	return redis.NewIntResult(n, nil)
}

func (k *atrLocalKV) Eval(_ context.Context, _ string, keys []string, _ ...interface{}) *redis.Cmd {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(keys) > 0 {
		delete(k.vals, keys[0])
	}
	return redis.NewCmdResult(int64(1), nil)
}

func toStr(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return "1"
}

type atrLocalBroker struct {
	positions []tradeexec.Position
	submits   []tradeexec.SubmitReq
}

func (b *atrLocalBroker) AccountBalance(context.Context, tradeexec.Creds) (tradeexec.Account, error) {
	return tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 50000}}}, nil
}
func (b *atrLocalBroker) Positions(context.Context, tradeexec.Creds) ([]tradeexec.Position, error) {
	return b.positions, nil
}
func (b *atrLocalBroker) TodayOrders(context.Context, tradeexec.Creds) ([]tradeexec.Order, error) {
	return nil, nil
}
func (b *atrLocalBroker) HistoryOrders(context.Context, tradeexec.Creds, int) ([]tradeexec.Order, error) {
	return nil, nil
}
func (b *atrLocalBroker) FindOrder(context.Context, tradeexec.Creds, string) (tradeexec.Order, string, bool, error) {
	return tradeexec.Order{}, "", false, nil
}
func (b *atrLocalBroker) CancelOrder(context.Context, tradeexec.Creds, string) (bool, string) {
	return true, ""
}
func (b *atrLocalBroker) RealtimeQuotes(context.Context, tradeexec.Creds, []string, string) ([]tradeexec.Quote, error) {
	return nil, nil
}
func (b *atrLocalBroker) SubmitOrder(_ context.Context, _ tradeexec.Creds, req tradeexec.SubmitReq) tradeexec.SubmitResult {
	b.submits = append(b.submits, req)
	return tradeexec.SubmitResult{OK: true, OrderID: "ORD-ATR-1"}
}

type atrLocalRepo struct {
	mu       sync.Mutex
	states   map[string]PositionExitState
	deleted  []string
	bars     map[string][]factor.Bar
	decision []DecisionRow
	risks    []string
}

func (r *atrLocalRepo) ListConfiguredUserIDs(context.Context) ([]int, error) { return []int{7}, nil }
func (r *atrLocalRepo) DistinctWatchlistUsers(context.Context) ([]int, error) { return nil, nil }
func (r *atrLocalRepo) LoadCreds(_ context.Context, uid int, _, _, _ string) (tradeexec.Creds, error) {
	return tradeexec.Creds{UserID: uid, AppKey: "ak", AppSecret: "sk", AccessToken: "tok", Region: "us"}, nil
}
func (r *atrLocalRepo) LoadSettings(_ context.Context, uid int) tradeexec.UserSettings {
	return tradeexec.UserSettings{UserID: uid, HasKeys: true, AutoTradeEnabled: true, DailyBuyRatio: 0.25, MaxSymbolPositionPct: 0.25}
}
func (r *atrLocalRepo) BoundProfile(context.Context, int, string) string { return "balanced" }
func (r *atrLocalRepo) EnabledWatchlist(context.Context, int) ([]Target, error) {
	return nil, nil
}
func (r *atrLocalRepo) HeatUniverse(context.Context) ([]Target, error) { return nil, nil }
func (r *atrLocalRepo) TodayStats(context.Context, int, ...tradeexec.FxRates) (int, float64, error) {
	return 0, 0, nil
}
func (r *atrLocalRepo) TodayBought(context.Context, int) (map[string]struct{}, error) {
	return map[string]struct{}{}, nil
}
func (r *atrLocalRepo) InsertDecision(_ context.Context, d DecisionRow) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.decision = append(r.decision, d)
	return nil
}
func (r *atrLocalRepo) InsertRiskEvent(_ context.Context, _ int, _, title, _, _ string, _, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.risks = append(r.risks, title)
	return nil
}
func (r *atrLocalRepo) HasPendingRisk(context.Context, int, string) (bool, error) { return false, nil }
func (r *atrLocalRepo) InsertRunLog(context.Context, RunLog) error              { return nil }
func (r *atrLocalRepo) InsertReadmodel(context.Context, string, interface{}) error {
	return nil
}
func (r *atrLocalRepo) ListQueuedItems(context.Context) ([]DailyItem, error) { return nil, nil }
func (r *atrLocalRepo) ClaimDailyItem(context.Context, int64) (bool, error)  { return false, nil }
func (r *atrLocalRepo) UpdateDailyItem(context.Context, DailyItem) error     { return nil }

func (r *atrLocalRepo) LoadPositionExitState(_ context.Context, uid int, sym, mkt string) (*PositionExitState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[mkt+":"+sym]
	if !ok {
		return nil, nil
	}
	copySt := st
	copySt.UserID = uid
	return &copySt, nil
}

func (r *atrLocalRepo) UpsertPositionExitState(_ context.Context, st PositionExitState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states == nil {
		r.states = map[string]PositionExitState{}
	}
	r.states[st.Market+":"+st.Symbol] = st
	return nil
}

func (r *atrLocalRepo) DeletePositionExitState(_ context.Context, _ int, sym, mkt string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.states, mkt+":"+sym)
	r.deleted = append(r.deleted, mkt+":"+sym)
	return nil
}

func (r *atrLocalRepo) LoadDailyBars(_ context.Context, _ string, sym string, _ int) ([]factor.Bar, error) {
	return r.bars[sym], nil
}

func TestRunPositionMonitorP7DynamicTrailingStopAndPartialTakeProfit(t *testing.T) {
	now := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC) // Friday US market open hours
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

	mr := &atrLocalRepo{
		states: map[string]PositionExitState{
			// AAPL had high water mark 120, ATR=2 -> trailing stop = 115; cur=112 triggers full ATR trail stop
			"US:AAPL": {UserID: 7, Market: "US", Symbol: "AAPL", EntryDate: "2026-11-25", EntryPrice: 100, HighWaterMark: 120, TPStage: 0},
			// MSFT entry=100, cur=114 (+14% >= +12%), stage=0 -> partial take profit 50% (5 shares out of 10)
			"US:MSFT": {UserID: 7, Market: "US", Symbol: "MSFT", EntryDate: "2026-11-25", EntryPrice: 100, HighWaterMark: 114, TPStage: 0},
		},
		bars: map[string][]factor.Bar{
			"AAPL": bars,
			"MSFT": bars,
		},
	}
	broker := &atrLocalBroker{
		positions: []tradeexec.Position{
			{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 112},
			{Symbol: "MSFT.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 114},
		},
	}
	kv := newATRLocalKV()

	res, err := runPositionMonitorWithStore(context.Background(), &Repo{mock: mr}, broker, kv, EncKeys{}, nil, now)
	if err != nil {
		t.Fatalf("runPositionMonitorWithStore err: %v", err)
	}
	if res["soldCount"] != 2 {
		t.Fatalf("expected 2 dynamic exit orders submitted, got res=%+v", res)
	}
	if len(broker.submits) != 2 {
		t.Fatalf("expected 2 broker submits, got %+v", broker.submits)
	}

	bySym := map[string]tradeexec.SubmitReq{}
	for _, s := range broker.submits {
		bySym[s.Symbol] = s
	}
	if bySym["AAPL"].Quantity != 10 {
		t.Fatalf("expected AAPL full exit qty=10 via ATR trail stop, got %+v", bySym["AAPL"])
	}
	if bySym["MSFT"].Quantity != 5 {
		t.Fatalf("expected MSFT 50%% partial TP qty=5, got %+v", bySym["MSFT"])
	}
	if _, stillHasAAPL := mr.states["US:AAPL"]; stillHasAAPL {
		t.Fatalf("expected AAPL exit state deleted after full exit")
	}
	if stMSFT, ok := mr.states["US:MSFT"]; !ok || stMSFT.TPStage != 1 {
		t.Fatalf("expected MSFT exit state tp_stage advanced to 1, got %+v (ok=%v)", stMSFT, ok)
	}
}
