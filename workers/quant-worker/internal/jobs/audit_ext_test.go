package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func TestExtractCIDFromTextFormats(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"cid=as_1_abc123 下单结果未知", "as_1_abc123"},
		{"clientOrderId=dl_12_55_1700000000, timeout", "dl_12_55_1700000000"},
		{"止损单 sl_1_AAPL_20261204100000；超时", "sl_1_AAPL_20261204100000"},
		{"裸单号 dl_8_9_10", "dl_8_9_10"},
		{"bare as_2_ff001122)", "as_2_ff001122"},
		{"无单号说明", ""},
	}
	for _, tc := range cases {
		if got := extractCIDFromText(tc.in); got != tc.want {
			t.Fatalf("extractCIDFromText(%q)=%q want=%q", tc.in, got, tc.want)
		}
	}
}

type failPendingRepo struct {
	*memRepo
	pendingErr error
}

func (f *failPendingRepo) InsertPendingDecision(context.Context, DecisionRow) (int64, error) {
	return 0, f.pendingErr
}

type errUsersRepo struct {
	*memRepo
	err1 error
	err2 error
}

func (e *errUsersRepo) DistinctWatchlistUsers(context.Context) ([]int, error) {
	return nil, e.err1
}
func (e *errUsersRepo) ListConfiguredUserIDs(context.Context) ([]int, error) {
	return nil, e.err2
}

func TestMonitorFailClosedOnZeroSellableAndDecisionError(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openET := time.Date(2026, 11, 23, 10, 0, 0, 0, et)

	// 1) T+1 frozen (Quantity=10, AvailableQuantity=0) -> skipped
	kv := newMemKV()
	mr := &memRepo{users: []int{1}, creds: testCreds(), settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true}}
	broker := &fakeBroker{
		submitOK:  true,
		positions: []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 0, CostPrice: 100, LastPrice: 80}},
	}
	out, err := runPositionMonitorWithStore(ctx, &Repo{mock: mr}, broker, kv, EncKeys{}, nil, openET)
	if err != nil {
		t.Fatal(err)
	}
	if out["soldCount"] != 0 || len(broker.submits) != 0 {
		t.Fatalf("expected zero sellable skipped, got %+v submits=%+v", out, broker.submits)
	}
	if len(mr.risks) != 1 || !strings.Contains(mr.risks[0].content, "无可卖持仓") {
		t.Fatalf("expected T+1 notice, got %+v", mr.risks)
	}

	// 2) InsertPendingDecision fails -> Fail-Closed, do not submit
	mrFail := &failPendingRepo{
		memRepo:    &memRepo{users: []int{1}, creds: testCreds(), settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true}},
		pendingErr: errors.New("db write fail"),
	}
	broker2 := &fakeBroker{
		submitOK:  true,
		positions: []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, CostPrice: 100, LastPrice: 80}},
	}
	kv2 := newMemKV()
	out2, err := runPositionMonitorWithStore(ctx, &Repo{mock: mrFail}, broker2, kv2, EncKeys{}, nil, openET)
	if err != nil {
		t.Fatal(err)
	}
	if out2["soldCount"] != 0 || len(broker2.submits) != 0 {
		t.Fatalf("expected Fail-Closed skip submit, got %+v submits=%+v", out2, broker2.submits)
	}
	if len(mrFail.risks) != 1 || !strings.Contains(mrFail.risks[0].content, "决策落库失败(Fail-Closed)") {
		t.Fatalf("expected Fail-Closed risk content, got %+v", mrFail.risks)
	}
}

func TestDailyListOpenSkipsWhenRealtimeQuoteMissing(t *testing.T) {
	ctx := context.Background()
	et, _ := time.LoadLocation("America/New_York")
	openET := time.Date(2026, 11, 23, 10, 0, 0, 0, et)

	mr := &memRepo{
		creds:    testCreds(),
		settings: tradeexec.UserSettings{UserID: 1, AutoTradeEnabled: true, DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.2},
		claimOK:  map[int64]bool{66: true},
	}
	broker := &fakeBroker{
		submitOK: true,
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 20000, AvailableCash: 20000}}},
		quotes:   nil, // No realtime quote
	}
	item := DailyItem{ItemID: 66, ListID: 3, UserID: 1, Symbol: "AAPL", Market: "US", Status: "queued", Price: 100}
	out := placeOrQueueWithRisk(ctx, &Repo{mock: mr}, broker, testCreds(), item, true, "", openET, &dailyListRiskState{
		loaded: true, account: broker.account, netAssets: 20000, availableCash: 20000, fx: tradeexec.NewFxRates(),
		settings: mr.settings, todayBought: map[string]struct{}{},
	})
	if out["ok"] != false || len(broker.submits) != 0 || !strings.Contains(fmtString(out["message"]), "未能获取有效实时报价") {
		t.Fatalf("expected missing quote Fail-Closed skip, got %+v submits=%d", out, len(broker.submits))
	}
}

func TestAutoScanUserLookupNoSilentUser1Fallback(t *testing.T) {
	ctx := context.Background()
	mrErr := &errUsersRepo{memRepo: &memRepo{}, err1: errors.New("db down 1"), err2: errors.New("db down 2")}
	if _, err := runAutoTradeScanWithStore(ctx, &Repo{mock: mrErr}, &fakeBroker{}, fakeStrategy{}, newMemKV(), EncKeys{}, nil); err == nil {
		t.Fatal("expected error when both user queries fail")
	}

	mrEmpty := &memRepo{users: []int{}}
	out, err := runAutoTradeScanWithStore(ctx, &Repo{mock: mrEmpty}, &fakeBroker{}, fakeStrategy{}, newMemKV(), EncKeys{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out["skipped"] != true || out["reason"] != "no_users" {
		t.Fatalf("expected skipped no_users, got %+v", out)
	}
}
