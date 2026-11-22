package jobs

import (
	"context"
	"errors"
	"testing"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type fakeReconcileStore struct {
	decisions  []unresolvedDecision
	dailyItems []unresolvedDailyItem
	intents    []unresolvedOrderIntent
	creds      tradeexec.Creds

	resolvedDecisions []string
	resolvedItems     []string
	resolvedIntents   []string
}

func (f *fakeReconcileStore) LoadCreds(context.Context, int, string, string, string) (tradeexec.Creds, error) {
	return f.creds, nil
}
func (f *fakeReconcileStore) ListUnresolvedDecisions(context.Context) ([]unresolvedDecision, error) {
	return f.decisions, nil
}
func (f *fakeReconcileStore) ResolveDecision(_ context.Context, id int64, status, orderID, _ string) error {
	f.resolvedDecisions = append(f.resolvedDecisions, status+":"+orderID)
	return nil
}
func (f *fakeReconcileStore) ListUnresolvedDailyItems(context.Context) ([]unresolvedDailyItem, error) {
	return f.dailyItems, nil
}
func (f *fakeReconcileStore) ResolveDailyItem(_ context.Context, id int64, status, orderID, _ string) error {
	f.resolvedItems = append(f.resolvedItems, status+":"+orderID)
	return nil
}
func (f *fakeReconcileStore) ListUnresolvedOrderIntents(context.Context) ([]unresolvedOrderIntent, error) {
	return f.intents, nil
}
func (f *fakeReconcileStore) ResolveOrderIntent(_ context.Context, cid string, _ int, status, orderID, _ string) error {
	f.resolvedIntents = append(f.resolvedIntents, cid+"="+status+":"+orderID)
	return nil
}

type fakeReconcileBroker struct {
	today    []tradeexec.Order
	history  []tradeexec.Order
	todayErr error
}

func (f *fakeReconcileBroker) AccountBalance(context.Context, tradeexec.Creds) (tradeexec.Account, error) {
	return tradeexec.Account{}, nil
}
func (f *fakeReconcileBroker) Positions(context.Context, tradeexec.Creds) ([]tradeexec.Position, error) {
	return nil, nil
}
func (f *fakeReconcileBroker) TodayOrders(context.Context, tradeexec.Creds) ([]tradeexec.Order, error) {
	return f.today, f.todayErr
}
func (f *fakeReconcileBroker) HistoryOrders(context.Context, tradeexec.Creds, int) ([]tradeexec.Order, error) {
	return f.history, nil
}
func (f *fakeReconcileBroker) FindOrder(context.Context, tradeexec.Creds, string) (tradeexec.Order, string, bool, error) {
	return tradeexec.Order{}, "", false, nil
}
func (f *fakeReconcileBroker) CancelOrder(context.Context, tradeexec.Creds, string) (bool, string) {
	return false, ""
}
func (f *fakeReconcileBroker) RealtimeQuotes(context.Context, tradeexec.Creds, []string, string) ([]tradeexec.Quote, error) {
	return nil, nil
}
func (f *fakeReconcileBroker) SubmitOrder(context.Context, tradeexec.Creds, tradeexec.SubmitReq) tradeexec.SubmitResult {
	return tradeexec.SubmitResult{}
}

func TestRunReconcileUnknownOrders(t *testing.T) {
	ctx := context.Background()
	st := &fakeReconcileStore{
		creds: testCreds(),
		decisions: []unresolvedDecision{
			{DecisionID: 1, UserID: 1, Symbol: "AAPL", Market: "US", Error: "cid=auto_c1_AAPL 下单结果未知，待对账", AgeMinutes: 6},
			{DecisionID: 2, UserID: 1, Symbol: "MSFT", Market: "US", Error: "cid=auto_c1_MSFT 下单结果未知", AgeMinutes: 10}, // fresh <30m stays unresolved
			{DecisionID: 3, UserID: 1, Symbol: "NVDA", Market: "US", Error: "cid=auto_c0_NVDA 下单结果未知", AgeMinutes: 45}, // stale >30m expires
		},
		dailyItems: []unresolvedDailyItem{
			{ItemID: 55, ListID: 12, UserID: 1, Symbol: "TSLA", Market: "US", Error: "cid=dl_55_12345 下单结果未知", AgeMinutes: 8},
		},
		intents: []unresolvedOrderIntent{
			{ClientOrderID: "man-cid-9", UserID: 1, Symbol: "AMZN", Market: "US", AgeMinutes: 12},
		},
	}
	br := &fakeReconcileBroker{
		today: []tradeexec.Order{
			{OrderID: "LB-101", Remark: "auto_c1_AAPL", Status: "Filled"},
			{OrderID: "LB-102", Remark: "dl_55_12345", Status: "Submitted"},
		},
		history: []tradeexec.Order{
			{OrderID: "LB-103", Remark: "man-cid-9", Status: "Canceled"},
		},
	}

	out, err := runReconcileUnknownOrdersWithStore(ctx, st, br, EncKeys{})
	if err != nil {
		t.Fatal(err)
	}
	if out["reconciled"] != 3 || out["staleExpired"] != 1 {
		t.Fatalf("unexpected reconcile summary: %+v", out)
	}
	if len(st.resolvedDecisions) != 2 || st.resolvedDecisions[0] != "filled:LB-101" || st.resolvedDecisions[1] != "rejected:" {
		t.Fatalf("unexpected decision resolutions: %+v", st.resolvedDecisions)
	}
	if len(st.resolvedItems) != 1 || st.resolvedItems[0] != "submitted:LB-102" {
		t.Fatalf("unexpected daily item resolutions: %+v", st.resolvedItems)
	}
	if len(st.resolvedIntents) != 1 || st.resolvedIntents[0] != "man-cid-9=rejected:LB-103" {
		t.Fatalf("unexpected intent resolutions: %+v", st.resolvedIntents)
	}

	// Broker error must never falsely expire rows
	stErr := &fakeReconcileStore{
		creds:     testCreds(),
		decisions: []unresolvedDecision{{DecisionID: 9, UserID: 1, Error: "cid=x", AgeMinutes: 90}},
	}
	outErr, err := runReconcileUnknownOrdersWithStore(ctx, stErr, &fakeReconcileBroker{todayErr: errors.New("rpc fail")}, EncKeys{})
	if err != nil {
		t.Fatal(err)
	}
	if outErr["reconciled"] != 0 || outErr["staleExpired"] != 0 || len(stErr.resolvedDecisions) != 0 {
		t.Fatalf("broker query error must preserve unresolved rows: %+v", outErr)
	}
}
