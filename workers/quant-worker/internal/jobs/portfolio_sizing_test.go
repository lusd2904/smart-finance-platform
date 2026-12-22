package jobs

import (
	"context"
	"math"
	"testing"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type portfolioOverlayMock struct {
	atrLocalRepo
	industries map[string]string
	barsBySym  map[string][]factor.Bar
}

func (m *portfolioOverlayMock) LoadIndustriesByMarket(_ context.Context, _ string, _ []string) map[string]string {
	return m.industries
}

func (m *portfolioOverlayMock) LoadDailyBars(_ context.Context, _ string, sym string, _ int) ([]factor.Bar, error) {
	return m.barsBySym[sym], nil
}

func mkBarsFromRets(rets []float64) []factor.Bar {
	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	bars := make([]factor.Bar, 0, len(rets)+1)
	p := 100.0
	bars = append(bars, factor.Bar{Date: base.Format("2006-01-02"), Open: p, High: p, Low: p, Close: p, Volume: 1e6})
	for i, r := range rets {
		p *= 1.0 + r
		bars = append(bars, factor.Bar{
			Date: base.AddDate(0, 0, i+1).Format("2006-01-02"),
			Open: p, High: p * 1.01, Low: p * 0.99, Close: p, Volume: 1e6,
		})
	}
	return bars
}

func TestApplyPortfolioRiskOverlayRegimeCorrIndCapAndRiskParity(t *testing.T) {
	rCommon := make([]float64, 45)
	rUncorr := make([]float64, 45)
	rLowVol := make([]float64, 45)
	rBearIdx := make([]float64, 45)
	rUnkCos := make([]float64, 45)
	for i := 0; i < 45; i++ {
		if i%2 == 0 {
			rCommon[i] = 0.032
			rUncorr[i] = -0.025
		} else {
			rCommon[i] = -0.028
			rUncorr[i] = 0.022
		}
		rLowVol[i] = math.Sin(float64(i)*1.3) * 0.004
		rBearIdx[i] = -0.006 - float64(i%2)*0.004
		rUnkCos[i] = math.Cos(float64(i)*0.77) * 0.012
	}

	mock := &portfolioOverlayMock{
		industries: map[string]string{
			"HELD_FIN": "Finance",
			"CAP_FIN":  "Finance",
			"TOP_TECH": "Tech",
			"DUP_TECH": "Consumer", // different sector but corr == 1.0 with TOP_TECH
			"LOW_ENG":  "Energy",
			// UNK_IND intentionally omitted: unknown industry must NOT be blocked
		},
		barsBySym: map[string][]factor.Bar{
			"^GSPC":    mkBarsFromRets(rBearIdx),
			"TOP_TECH": mkBarsFromRets(rCommon),
			"DUP_TECH": mkBarsFromRets(rCommon),
			"HELD_FIN": mkBarsFromRets(rUncorr),
			"CAP_FIN":  mkBarsFromRets(rLowVol),
			"UNK_IND":  mkBarsFromRets(rUnkCos),
			"LOW_ENG":  mkBarsFromRets(rLowVol),
		},
	}

	positions := []tradeexec.Position{
		// Finance held market value = 40,000 / 100,000 = 40% >= 35% cap
		{Symbol: "HELD_FIN.US", Quantity: 400, CostPrice: 100, LastPrice: 100, MarketValue: 40000, Currency: "USD"},
	}

	cands := []map[string]interface{}{
		{"symbol": "SELL_X", "market": "US", "signal": "SELL", "confidence": 80, "score": 30.0},
		{"symbol": "TOP_TECH", "market": "US", "signal": "BUY", "confidence": 85, "score": 88.0},
		{"symbol": "DUP_TECH", "market": "US", "signal": "BUY", "confidence": 82, "score": 85.0},
		{"symbol": "CAP_FIN", "market": "US", "signal": "BUY", "confidence": 80, "score": 84.0},
		{"symbol": "LOW_ENG", "market": "US", "signal": "BUY", "confidence": 79, "score": 80.0},
		{"symbol": "UNK_IND", "market": "US", "signal": "BUY", "confidence": 75, "score": 76.0},
	}

	res := ApplyPortfolioRiskOverlay(
		context.Background(),
		&Repo{mock: mock},
		cands,
		positions,
		100000, // netAssets
		50000,  // availableCash
		0,      // totalMV (keep deployable room available for the risk parity assertions)
		tradeexec.NewFxRates(),
		5,
	)
	if !res.Applied {
		t.Fatalf("expected overlay applied")
	}
	if res.Regime.Regime != factor.RegimeBear || math.Abs(res.ExposureMultiplier-0.31) > 1e-6 {
		t.Fatalf("expected bear regime scaling to 0.31, got regime=%+v mult=%.2f", res.Regime, res.ExposureMultiplier)
	}

	kept := map[string]map[string]interface{}{}
	for _, row := range res.FilteredCands {
		kept[row["symbol"].(string)] = row
	}
	if _, ok := kept["SELL_X"]; !ok {
		t.Fatalf("SELL signal must never be filtered by BUY portfolio overlay")
	}
	if _, ok := kept["DUP_TECH"]; ok {
		t.Fatalf("expected DUP_TECH filtered out due to corr > 0.75 with TOP_TECH")
	}
	if _, ok := kept["CAP_FIN"]; ok {
		t.Fatalf("expected CAP_FIN filtered out due to Finance industry >= 35%% exposure")
	}
	if _, ok := kept["UNK_IND"]; !ok {
		t.Fatalf("expected UNK_IND (or HELD_FIN corr check) — wait UNK_IND correlated with HELD_FIN")
	}
	// Check Risk Parity budget: LOW_ENG (lower volatility) > TOP_TECH (high volatility)
	tLow, _ := kept["LOW_ENG"]["portfolioTargetUSD"].(float64)
	tHigh, _ := kept["TOP_TECH"]["portfolioTargetUSD"].(float64)
	if tLow <= tHigh || tLow <= 0 || tHigh <= 0 {
		t.Fatalf("expected Risk Parity to grant larger USD target to LOW_ENG than TOP_TECH, got LOW_ENG=%.2f TOP_TECH=%.2f", tLow, tHigh)
	}
}

func TestPortfolioRiskBearTargetUsesSingleExposureScale(t *testing.T) {
	rets := make([]float64, 45)
	for i := range rets {
		rets[i] = -0.008 - float64(i%2)*0.004
	}
	mock := &portfolioOverlayMock{
		industries: map[string]string{},
		barsBySym: map[string][]factor.Bar{
			"^GSPC": mkBarsFromRets(rets),
			"AAA":   mkBarsFromRets(rets),
		},
	}
	res := ApplyPortfolioRiskOverlay(context.Background(), &Repo{mock: mock},
		[]map[string]interface{}{{"symbol": "AAA", "market": "US", "signal": "BUY", "confidence": 90}},
		nil, 100000, 50000, 0, tradeexec.NewFxRates(), 1)
	if !res.Applied || math.Abs(res.ExposureMultiplier-0.31) > 1e-6 {
		t.Fatalf("expected bear multiplier 0.31, got applied=%v multiplier=%.4f", res.Applied, res.ExposureMultiplier)
	}
	target := res.FilteredCands[0]["portfolioTargetUSD"].(float64)
	if math.Abs(target-31000) > 0.01 {
		t.Fatalf("expected $31000 after one exposure scale, got $%.2f", target)
	}
}
