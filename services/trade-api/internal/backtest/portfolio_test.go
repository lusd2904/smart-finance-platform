package backtest

import (
	"math"
	"testing"
	"time"
)

func mkPortfolioKlines(days int, startPrice, drift, amp float64) []Kline {
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	bars := make([]Kline, 0, days)
	p := startPrice
	for i := 0; i < days; i++ {
		dt := base.AddDate(0, 0, i).Format("2006-01-02")
		r := drift + math.Sin(float64(i)*0.4)*amp
		openPx := p
		closePx := p * (1.0 + r)
		hi := math.Max(openPx, closePx) * 1.008
		lo := math.Min(openPx, closePx) * 0.992
		bars = append(bars, Kline{
			Date: dt, Open: openPx, High: hi, Low: lo, Close: closePx, Volume: 2_000_000,
		})
		p = closePx
	}
	return bars
}

func TestSimulatePortfolioSensitivityAlphaBetaAndExecutionConstraints(t *testing.T) {
	nDays := 85
	a1 := PortfolioAssetInput{
		Symbol: "AAPL", Market: "US", Industry: "Tech", LotSize: 1,
		Bars: mkPortfolioKlines(nDays, 100, 0.004, 0.006),
	}
	a2 := PortfolioAssetInput{
		Symbol: "0700.HK", Market: "HK", Industry: "Communication", LotSize: 100,
		Bars: mkPortfolioKlines(nDays, 300, 0.002, 0.012),
	}
	cnBars := mkPortfolioKlines(nDays, 20, 0.001, 0.005)
	// Inject a suspended day (missing bar) at day 21 (first rebalance execution t+1)
	// and an extreme limit-up day at day 26 (second rebalance execution t+1).
	cnBarsMod := make([]Kline, 0, len(cnBars)-1)
	for idx, b := range cnBars {
		if idx == 21 {
			continue
		}
		if idx == 26 {
			prevC := cnBars[25].Close
			b.Open = prevC * 1.10
			b.Low = prevC * 1.10
			b.High = prevC * 1.10
			b.Close = prevC * 1.10
		}
		cnBarsMod = append(cnBarsMod, b)
	}

	a3 := PortfolioAssetInput{
		Symbol: "600519.SH", Market: "CN", Industry: "Consumer", LotSize: 100,
		Bars: cnBarsMod,
	}
	bench := mkPortfolioKlines(nDays, 5000, 0.0015, 0.004)

	res := SimulatePortfolio(
		[]PortfolioAssetInput{a1, a2, a3},
		bench,
		PortfolioRequest{
			Days: 85, RebalanceDays: 5, InitialCapital: 200000, SlippageBps: 5, UseRegime: true, UseRiskParity: true,
		},
	)
	if !res.OK {
		t.Fatalf("SimulatePortfolio failed: %s", res.Message)
	}
	if res.Trades == 0 || len(res.EquityCurve) != nDays {
		t.Fatalf("expected trades > 0 and %d curve points, got trades=%d len=%d", nDays, res.Trades, len(res.EquityCurve))
	}
	if len(res.Sensitivity) != 4 {
		t.Fatalf("expected 4 sensitivity levels (0/5/15/30 bps), got %+v", res.Sensitivity)
	}
	if res.Sensitivity[3].ReturnPct >= res.Sensitivity[0].ReturnPct {
		t.Fatalf("expected higher slippage (30bps) to reduce net return vs 0bps, got 0bps=%.4f%% 30bps=%.4f%%",
			res.Sensitivity[0].ReturnPct, res.Sensitivity[3].ReturnPct)
	}
	if res.SkippedSuspendDays == 0 || res.SkippedLimitDays == 0 {
		t.Fatalf("expected both suspension and limit-up skipped days recorded, got suspend=%d limit=%d",
			res.SkippedSuspendDays, res.SkippedLimitDays)
	}
}

func TestMarketFeesAndLotRules(t *testing.T) {
	cnSellFee := tradeFeeForMarket("CN", "SELL", 100000)
	cnBuyFee := tradeFeeForMarket("CN", "BUY", 100000)
	if math.Abs((cnSellFee-cnBuyFee)-50.0) > 1e-6 {
		t.Fatalf("expected CN sell stamp duty 0.05%% ($50 on $100k), got sell=%.2f buy=%.2f", cnSellFee, cnBuyFee)
	}
	hkFee := tradeFeeForMarket("HK", "BUY", 100000)
	if hkFee < 130 {
		t.Fatalf("expected HK double stamp duty + commission >= 130, got %.2f", hkFee)
	}
	if portfolioLotSize("HK", 500) != 500 || portfolioLotSize("CN", 0) != 100 || portfolioLotSize("US", 0) != 1 {
		t.Fatalf("unexpected lot sizes: HK500=%d CN=%d US=%d",
			portfolioLotSize("HK", 500), portfolioLotSize("CN", 0), portfolioLotSize("US", 0))
	}
}
