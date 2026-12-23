package jobs

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type dailyPortfolioRepo struct {
	*atrLocalRepo
	industries map[string]string
	bars       map[string][]factor.Bar
	claimOK    map[int64]bool
	updated    []DailyItem
}

func (r *dailyPortfolioRepo) ClaimDailyItem(_ context.Context, id int64) (bool, error) {
	if r.claimOK == nil {
		return true, nil
	}
	ok := r.claimOK[id]
	r.claimOK[id] = false
	return ok, nil
}

func (r *dailyPortfolioRepo) UpdateDailyItem(_ context.Context, item DailyItem) error {
	r.updated = append(r.updated, item)
	return nil
}

func (r *dailyPortfolioRepo) LoadIndustriesByMarket(_ context.Context, market string, symbols []string) map[string]string {
	out := map[string]string{}
	for _, symbol := range symbols {
		if industry := r.industries[strings.ToUpper(market)+":"+strings.ToUpper(symbol)]; industry != "" {
			out[strings.ToUpper(symbol)] = industry
		}
	}
	return out
}

func (r *dailyPortfolioRepo) LoadDailyBars(_ context.Context, _ string, symbol string, _ int) ([]factor.Bar, error) {
	return r.bars[strings.ToUpper(symbol)], nil
}

func dailyPortfolioBars(returns []float64) []factor.Bar {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	price := 100.0
	bars := []factor.Bar{{Date: start.Format("2006-01-02"), Open: price, High: price, Low: price, Close: price, Volume: 1e6}}
	for i, ret := range returns {
		price *= 1 + ret
		bars = append(bars, factor.Bar{Date: start.AddDate(0, 0, i+1).Format("2006-01-02"), Open: price, High: price, Low: price, Close: price, Volume: 1e6})
	}
	return bars
}

func dailyOpenTime() time.Time {
	loc, _ := time.LoadLocation("America/New_York")
	return time.Date(2026, 11, 23, 10, 0, 0, 0, loc)
}

func dailyPortfolioFixture() (*dailyPortfolioRepo, *fakeBroker) {
	r := &dailyPortfolioRepo{atrLocalRepo: &atrLocalRepo{}, industries: map[string]string{}, bars: map[string][]factor.Bar{}}
	b := &fakeBroker{
		account:  tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", AvailableCash: 50000, NetAssets: 100000}}},
		quotes:   []tradeexec.Quote{{Symbol: "AAA", Last: 100}},
		submitOK: true,
	}
	return r, b
}

func TestDailyListPortfolioBearExposureAppliedOnce(t *testing.T) {
	rets := make([]float64, 45)
	for i := range rets {
		rets[i] = -0.008 - float64(i%2)*0.004
	}
	repo := &Repo{mock: &portfolioOverlayMock{industries: map[string]string{}, barsBySym: map[string][]factor.Bar{"^GSPC": mkBarsFromRets(rets), "AAA": mkBarsFromRets(rets)}}}
	res := ApplyPortfolioRiskOverlay(context.Background(), repo,
		[]map[string]interface{}{{"symbol": "AAA", "market": "US", "signal": "BUY", "confidence": 90}}, nil, 100000, 50000, 0, tradeexec.NewFxRates(), 1)
	if !res.Applied || res.ExposureMultiplier != 0.31 {
		t.Fatalf("expected applied continuous bear overlay at 0.31, got applied=%v multiplier=%v", res.Applied, res.ExposureMultiplier)
	}
	target := res.FilteredCands[0]["portfolioTargetUSD"].(float64)
	if math.Abs(target-31000) > 0.01 {
		t.Fatalf("expected single-scaled allocation $31000, got $%.2f", target)
	}
}

func TestDailyListOpenEndToEndBearSingleScaleWithSideOnly(t *testing.T) {
	repo, broker := dailyPortfolioFixture()
	// Bear exposure caps gross room at 31% of net assets; available cash alone must not bypass it.
	broker.account = tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", AvailableCash: 10000, NetAssets: 10000}}}
	rets := make([]float64, 45)
	for i := range rets {
		rets[i] = -0.008 - float64(i%2)*0.004
	}
	repo.bars["^GSPC"] = dailyPortfolioBars(rets)
	repo.bars["AAA"] = dailyPortfolioBars(rets)
	// 模拟真实 ListQueuedItems SQL 返回形态：仅填充 Side="BUY"，Signal 为空
	item := DailyItem{ItemID: 100, UserID: 1, Symbol: "AAA", Market: "US", Side: "BUY", Signal: "", Status: "queued", Price: 100}
	repo.claimOK = map[int64]bool{100: true}
	out := executeUserDailyListOpen(context.Background(), &Repo{mock: repo}, broker, newMemKV(), testCreds(), 1, []DailyItem{item}, "", dailyOpenTime(), func() {})
	if len(out) != 1 || len(broker.submits) != 1 {
		t.Fatalf("expected 1 submitted order, outcomes=%+v submits=%d", out, len(broker.submits))
	}
	// Limit collar price = 100 * 1.015 = 101.5 -> floor(1500 / 101.5) = 14 shares (1421 USD <= 15% cap $1500).
	if broker.submits[0].Quantity != 14 {
		t.Fatalf("expected bear order to respect the 15%% per-symbol cap at collar limit price, got %v", broker.submits[0].Quantity)
	}
}

func TestDailyListPortfolioCorrelationSkipClaimsBeforeUpdating(t *testing.T) {
	repo, broker := dailyPortfolioFixture()
	rets := make([]float64, 40)
	for i := range rets {
		if i%2 == 0 {
			rets[i] = 0.02
		} else {
			rets[i] = -0.015
		}
	}
	repo.bars["^GSPC"] = dailyPortfolioBars(rets)
	repo.bars["HELD"] = dailyPortfolioBars(rets)
	repo.bars["AAA"] = dailyPortfolioBars(rets)
	broker.positions = []tradeexec.Position{{Symbol: "HELD.US", Quantity: 100, LastPrice: 100, MarketValue: 10000, Currency: "USD"}}
	item := DailyItem{ItemID: 101, UserID: 1, Symbol: "AAA", Market: "US", Side: "BUY", Signal: "", Status: "queued"}
	repo.claimOK = map[int64]bool{101: true}
	out := executeUserDailyListOpen(context.Background(), &Repo{mock: repo}, broker, newMemKV(), testCreds(), 1, []DailyItem{item}, "", dailyOpenTime(), func() {})
	if len(out) != 1 || len(broker.submits) != 0 || len(repo.updated) != 1 || repo.updated[0].Status != "skipped" || !strings.Contains(repo.updated[0].Error, "相关性") {
		t.Fatalf("expected correlated item to be claimed and skipped with reason, outcomes=%+v updates=%+v submits=%d", out, repo.updated, len(broker.submits))
	}
}

func TestDailyListPortfolioIndustryCapSkip(t *testing.T) {
	repo, broker := dailyPortfolioFixture()
	repo.industries["US:AAA"] = "科技"
	repo.industries["US:HELD"] = "科技"
	repo.bars["^GSPC"] = dailyPortfolioBars(make([]float64, 40))
	repo.bars["AAA"] = dailyPortfolioBars(make([]float64, 40))
	broker.positions = []tradeexec.Position{{Symbol: "HELD.US", Quantity: 400, LastPrice: 100, MarketValue: 40000, Currency: "USD"}}
	item := DailyItem{ItemID: 102, UserID: 1, Symbol: "AAA", Market: "US", Signal: "BUY", Status: "queued"}
	repo.claimOK = map[int64]bool{102: true}
	out := executeUserDailyListOpen(context.Background(), &Repo{mock: repo}, broker, newMemKV(), testCreds(), 1, []DailyItem{item}, "", dailyOpenTime(), func() {})
	if len(out) != 1 || len(broker.submits) != 0 || len(repo.updated) != 1 || repo.updated[0].Status != "skipped" || !strings.Contains(repo.updated[0].Error, "35%") {
		t.Fatalf("expected industry cap skip with clear reason, outcomes=%+v updates=%+v submits=%d", out, repo.updated, len(broker.submits))
	}
}

func TestDailyListPortfolioMissingDataFallsBackToOrder(t *testing.T) {
	repo, broker := dailyPortfolioFixture()
	item := DailyItem{ItemID: 103, UserID: 1, Symbol: "AAA", Market: "US", Signal: "BUY", Status: "queued", Price: 100}
	repo.claimOK = map[int64]bool{103: true}
	out := executeUserDailyListOpen(context.Background(), &Repo{mock: repo}, broker, newMemKV(), testCreds(), 1, []DailyItem{item}, "", dailyOpenTime(), func() {})
	if len(out) != 1 || len(broker.submits) != 1 || len(repo.updated) != 2 || repo.updated[1].Status != "submitted" {
		t.Fatalf("expected normal order when portfolio data is absent, outcomes=%+v updates=%+v submits=%d", out, repo.updated, len(broker.submits))
	}
}
