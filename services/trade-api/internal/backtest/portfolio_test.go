package backtest

import (
	"encoding/json"
	"math"
	"strings"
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
	wantEvalDays := nDays - PortfolioWarmupDays
	if res.Trades == 0 || len(res.EquityCurve) != wantEvalDays || res.Days != wantEvalDays {
		t.Fatalf("expected trades > 0 and %d post-warmup curve points, got trades=%d len=%d days=%d", wantEvalDays, res.Trades, len(res.EquityCurve), res.Days)
	}
	if res.EquityCurve[0].Date != a1.Bars[PortfolioWarmupDays].Date {
		t.Fatalf("expected first equity curve point after 20-day warmup (%s), got %s", a1.Bars[PortfolioWarmupDays].Date, res.EquityCurve[0].Date)
	}
	if res.Beta == nil {
		t.Fatal("expected non-nil Beta when benchmark bars are provided")
	}
	if res.CVaR95 < 0 {
		t.Fatalf("expected non-negative CVaR95 loss ratio, got %v", res.CVaR95)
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

func TestSimulatePortfolioMissingBenchmarkReturnsNullBetaAndUnifiedMetrics(t *testing.T) {
	nDays := 80
	a1 := PortfolioAssetInput{
		Symbol: "AAPL", Market: "US", Industry: "Tech", LotSize: 1,
		Bars: mkPortfolioKlines(nDays, 100, 0.012, 0.015),
	}
	a2 := PortfolioAssetInput{
		Symbol: "MSFT", Market: "US", Industry: "Tech", LotSize: 1,
		Bars: mkPortfolioKlines(nDays, 200, 0.010, 0.018),
	}

	res := SimulatePortfolio(
		[]PortfolioAssetInput{a1, a2},
		nil, // missing benchmark bars
		PortfolioRequest{
			Days: 80, RebalanceDays: 5, InitialCapital: 100000, SlippageBps: 5, UseRegime: false, UseRiskParity: false,
		},
	)
	if !res.OK {
		t.Fatalf("SimulatePortfolio failed: %s", res.Message)
	}
	if res.Beta != nil {
		t.Fatalf("expected Beta=nil when benchmark is missing, got %v", *res.Beta)
	}
	if res.Alpha != 0 || res.InformationRatio != 0 || res.BenchmarkReturnPct != 0 {
		t.Fatalf("expected Alpha/IR/BenchmarkReturnPct=0 without benchmark, got alpha=%v ir=%v bench=%v",
			res.Alpha, res.InformationRatio, res.BenchmarkReturnPct)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"beta":null`) {
		t.Fatalf("expected JSON to serialize missing beta as null, got %s", string(raw))
	}
	if res.CVaR95 < 0 {
		t.Fatalf("expected non-negative CVaR95 loss ratio, got %v", res.CVaR95)
	}

	// Verify computePortfolioStats uses unified rf=0.02 identical to single-asset riskAdjustedRatiosWithRF.
	eq := make([]float64, 0, len(res.EquityCurve))
	eqSum := 0.0
	for _, pt := range res.EquityCurve {
		eq = append(eq, pt.Equity)
		eqSum += pt.Equity
	}
	singleSharpe, singleSortino := riskAdjustedRatiosWithRF(eq, DefaultRiskFreeRate)
	if math.Abs(res.Sharpe-singleSharpe) > 0.05 || math.Abs(res.Sortino-singleSortino) > 0.05 {
		t.Fatalf("portfolio vs single-asset rf=0.02 Sharpe/Sortino mismatch: port=(%v,%v) single=(%v,%v)",
			res.Sharpe, res.Sortino, singleSharpe, singleSortino)
	}
	// Verify average equity exceeds initial capital on strong uptrend and turnover uses avgEquity (finite positive).
	avgEq := eqSum / float64(len(eq))
	if avgEq <= 100000 || res.AnnualTurnover <= 0 {
		t.Fatalf("expected rising avgEquity > 100000 and positive turnover, got avgEq=%.2f turnover=%.4f", avgEq, res.AnnualTurnover)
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
