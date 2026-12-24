package backtest

import (
	"fmt"
	"math"
	"testing"
)

func TestSimulateLongOnlyNoLookaheadAndNextOpenExecution(t *testing.T) {
	// Day 0 signal BUY must execute on Day 1 Open (104), NOT Day 0 Close (100).
	// Day 2 signal SELL must execute on Day 3 Open (112), NOT Day 2 Close (120).
	klines := []Kline{
		{Date: "2024-01-01", Open: 99, High: 101, Low: 98, Close: 100, Volume: 1000},
		{Date: "2024-01-02", Open: 104, High: 106, Low: 103, Close: 105, Volume: 1000},
		{Date: "2024-01-03", Open: 105, High: 121, Low: 104, Close: 120, Volume: 1000},
		{Date: "2024-01-04", Open: 112, High: 113, Low: 110, Close: 111, Volume: 1000},
	}
	signals := []string{"BUY", "HOLD", "SELL", "HOLD"}
	res := SimulateLongOnly(klines, signals, 10000, 0, 0)
	if !res.OK {
		t.Fatalf("expected ok result")
	}
	if res.Trades != 2 || res.RoundTrips != 1 {
		t.Fatalf("expected 2 trades / 1 round-trip, got trades=%d rt=%d", res.Trades, res.RoundTrips)
	}
	// Exact return with zero fee/slippage: buy at 104, sell at 112 -> 10000 * (112/104) = 10769.23
	wantEquity := round2(10000.0 * (112.0 / 104.0))
	if res.FinalEquity != wantEquity {
		t.Fatalf("finalEquity=%.2f, want %.2f (must fill on T+1 open without lookahead)", res.FinalEquity, wantEquity)
	}
	if res.WinRate != 100 {
		t.Fatalf("winRate=%.2f, want 100", res.WinRate)
	}
	if res.Equity[0].Equity != 10000 {
		t.Fatalf("day 0 equity=%.2f, want 10000 (cannot execute before next day)", res.Equity[0].Equity)
	}
	if res.Turnover <= 0 {
		t.Fatalf("expected positive turnover, got %v", res.Turnover)
	}
}

func TestSimulateLongOnlySignalOnLastBarDoesNotExecuteSameDay(t *testing.T) {
	klines := []Kline{
		{Date: "2024-01-01", Open: 100, Close: 100, Volume: 1000},
		{Date: "2024-01-02", Open: 102, Close: 102, Volume: 1000},
		{Date: "2024-01-03", Open: 104, Close: 104, Volume: 1000},
	}
	// BUY signal on the last bar cannot be filled in-sample.
	signals := []string{"HOLD", "HOLD", "BUY"}
	res := SimulateLongOnly(klines, signals, 10000, 0, 0)
	if res.Trades != 0 || res.FinalEquity != 10000 {
		t.Fatalf("expected 0 trades and 10000 equity, got trades=%d equity=%.2f", res.Trades, res.FinalEquity)
	}
}

func TestSimulateLongOnlyZeroVolumeSuspensionBlocksFill(t *testing.T) {
	klines := []Kline{
		{Date: "2024-01-01", Open: 100, Close: 100, Volume: 1000},
		{Date: "2024-01-02", Open: 105, Close: 105, Volume: 0}, // suspended!
		{Date: "2024-01-03", Open: 106, Close: 108, Volume: 1000},
	}
	// BUY generated on Day 0 tries to execute on Day 1 (suspended Volume == 0), so no fill.
	signals := []string{"BUY", "HOLD", "HOLD"}
	res := SimulateLongOnly(klines, signals, 10000, 0, 0)
	if res.Trades != 0 || res.FinalEquity != 10000 {
		t.Fatalf("expected suspended day not to fill, got trades=%d equity=%.2f", res.Trades, res.FinalEquity)
	}
}

func TestSimulateLongOnlyWinRateAccountsForFeesAndSlippage(t *testing.T) {
	// Price rises only slightly (100 -> 100.10, +0.10%), which is wiped out by 0.1% fee + 0.1% slippage per side.
	klines := []Kline{
		{Date: "2024-01-01", Open: 100, Close: 100, Volume: 1000},
		{Date: "2024-01-02", Open: 100, Close: 100, Volume: 1000},
		{Date: "2024-01-03", Open: 100, Close: 100, Volume: 1000},
		{Date: "2024-01-04", Open: 100.10, Close: 100.10, Volume: 1000},
	}
	signals := []string{"BUY", "HOLD", "SELL", "HOLD"}
	res := SimulateLongOnly(klines, signals, 10000, 0.001, 0.001)
	if res.RoundTrips != 1 {
		t.Fatalf("expected 1 round trip, got %d", res.RoundTrips)
	}
	if res.FinalEquity >= 10000 {
		t.Fatalf("expected net loss after double-sided fee & slippage, got %.2f", res.FinalEquity)
	}
	if res.WinRate != 0 {
		t.Fatalf("expected winRate=0 when netProceeds <= netBuyCost, got %.2f", res.WinRate)
	}
}

func TestSimulateLongOnlyZeroFeeAndSlippageRespected(t *testing.T) {
	klines := []Kline{
		{Date: "2024-01-01", Close: 100},
		{Date: "2024-01-02", Close: 100},
		{Date: "2024-01-03", Close: 110},
		{Date: "2024-01-04", Close: 110},
	}
	signals := []string{"BUY", "HOLD", "SELL", "HOLD"}
	res := SimulateLongOnly(klines, signals, 10000, 0, 0)
	if res.FinalEquity != 11000 {
		t.Fatalf("expected zero fee/slippage to yield 11000.00, got %.2f", res.FinalEquity)
	}
}

func TestSimulateLongOnlyRiskMetricsComputed(t *testing.T) {
	klines := make([]Kline, 30)
	signals := make([]string, 30)
	for i := range klines {
		px := 100.0 + float64(i)*0.5
		if i%4 == 2 {
			px -= 1.5
		}
		klines[i] = Kline{
			Date:   fmt.Sprintf("2024-01-%02d", i+1),
			Open:   px - 0.2,
			High:   px + 0.5,
			Low:    px - 0.5,
			Close:  px,
			Volume: 10000,
		}
		signals[i] = "HOLD"
	}
	signals[0] = "BUY"
	signals[28] = "SELL"
	res := SimulateLongOnly(klines, signals, 100000, DefaultFee, DefaultSlip)
	if res.MaxDrawdown <= 0 {
		t.Fatalf("expected positive maxDrawdown, got %v", res.MaxDrawdown)
	}
	if math.IsNaN(res.Sharpe) || math.IsNaN(res.Sortino) || math.IsNaN(res.Calmar) || math.IsNaN(res.AnnualReturnPct) {
		t.Fatalf("unexpected NaN in metrics: %+v", res)
	}
	if res.Sharpe == 0 || res.Sortino == 0 || res.Calmar == 0 || res.AnnualReturnPct == 0 {
		t.Fatalf("expected non-zero Sharpe/Sortino/Calmar/CAGR, got %+v", res)
	}
}

func TestFactorSignalsUsesQuantfactorAndWeights(t *testing.T) {
	klines := make([]Kline, 60)
	for i := range klines {
		px := 100.0 + float64(i)*0.8
		klines[i] = Kline{
			Date:   fmt.Sprintf("2024-02-%02d", (i%28)+1),
			Open:   px - 0.3,
			High:   px + 0.6,
			Low:    px - 0.5,
			Close:  px,
			Volume: 100000 + float64(i)*2000,
		}
	}
	signals := FactorSignals(klines, "aggressive", map[string]float64{"trend": 0.6, "momentum": 0.4})
	if len(signals) != len(klines) {
		t.Fatalf("signal length mismatch")
	}
	hasBuy := false
	for i := Lookback; i < len(signals); i++ {
		if signals[i] == "BUY" {
			hasBuy = true
			break
		}
	}
	if !hasBuy {
		t.Fatalf("expected quantfactor signals on steady uptrend to produce BUY, got %v", signals[Lookback:])
	}

	// Compare against a downtrending series: should emit SELL.
	down := make([]Kline, 60)
	for i := range down {
		px := 200.0 - float64(i)*1.5
		down[i] = Kline{
			Date:   fmt.Sprintf("2024-03-%02d", (i%28)+1),
			Open:   px + 0.4,
			High:   px + 0.7,
			Low:    px - 0.5,
			Close:  px,
			Volume: 150000,
		}
	}
	downSignals := FactorSignals(down, "balanced", nil)
	hasSell := false
	for i := Lookback; i < len(downSignals); i++ {
		if downSignals[i] == "SELL" {
			hasSell = true
			break
		}
	}
	if !hasSell {
		t.Fatalf("expected quantfactor signals on downtrend to produce SELL, got %v", downSignals[Lookback:])
	}
}

func TestSimulateLongOnlyOptionsLotLimitAndShortSample(t *testing.T) {
	// Q5b board lot=100 + Q5d short sample warning & risk-free deduction
	klines := make([]Kline, 10)
	signals := make([]string, 10)
	for i := range klines {
		px := 50.0 + float64(i)
		klines[i] = Kline{Date: fmt.Sprintf("2026-11-%02d", i+1), Open: px, High: px + 0.5, Low: px - 0.5, Close: px, Volume: 10000}
		signals[i] = "HOLD"
	}
	signals[0] = "BUY"
	res := SimulateLongOnlyWithOptions(klines, signals, 12000, 0, 0, SimOptions{
		LotSize: 100, ShortSampleMinDays: 60, RiskFreeRate: 0.03,
	})
	if res.SampleWarning == "" {
		t.Fatal("expected SampleWarning for short sample < 60 bars")
	}
	if res.AnnualReturnPct != res.ReturnPct {
		t.Fatalf("short sample must not extrapolate CAGR: annual=%v return=%v", res.AnnualReturnPct, res.ReturnPct)
	}
	// With capital 12000 and open=51 at bar 1, max 100-share lots = 200 shares (cost 10200), remaining cash 1800 -> final equity at close=59 is 1800+200*59 = 13600.
	if res.FinalEquity != 13600 {
		t.Fatalf("expected board-lot=100 equity 13600, got %.2f", res.FinalEquity)
	}

	// Q5c: limit-up one-tick locked bar blocks BUY fill.
	limitBars := []Kline{
		{Date: "2026-11-01", Open: 10, High: 10, Low: 10, Close: 10, Volume: 1000},
		{Date: "2026-11-02", Open: 11, High: 11, Low: 11, Close: 11, Volume: 1000}, // +10% one-tick locked limit up
		{Date: "2026-11-03", Open: 11, High: 12, Low: 10, Close: 12, Volume: 1000},
	}
	resLimit := SimulateLongOnlyWithOptions(limitBars, []string{"BUY", "HOLD", "HOLD"}, 10000, 0, 0, SimOptions{LimitMovePct: 0.095})
	if resLimit.Trades != 0 {
		t.Fatalf("expected limit-up locked bar to block buy fill, got trades=%d", resLimit.Trades)
	}
}

func TestBlockedSellPreservedWarmupSkippedAndBoardLimits(t *testing.T) {
	// 1. Limit-down / suspended day must NOT wipe pending SELL signal
	bars := []Kline{
		{Date: "2026-11-01", Open: 10, High: 10, Low: 10, Close: 10, Volume: 1000},
		{Date: "2026-11-02", Open: 10, High: 10.5, Low: 9.8, Close: 10, Volume: 1000}, // BUY fills at open=10
		{Date: "2026-11-03", Open: 10, High: 10.2, Low: 9.5, Close: 9.5, Volume: 1000}, // SELL emitted here
		{Date: "2026-11-04", Open: 9.5, High: 9.5, Low: 9.5, Close: 9.0, Volume: 0},    // suspended: pending SELL blocked, must NOT be overwritten by HOLD
		{Date: "2026-11-05", Open: 9.2, High: 9.4, Low: 9.1, Close: 9.3, Volume: 1000}, // reopened: retries pending SELL and fills
	}
	res := SimulateLongOnlyWithOptions(bars, []string{"BUY", "HOLD", "SELL", "HOLD", "HOLD"}, 10000, 0, 0, SimOptions{})
	if res.RoundTrips != 1 || res.Trades != 2 {
		t.Fatalf("expected blocked pending SELL to retry and fill on day 4 open, got trades=%d rt=%d", res.Trades, res.RoundTrips)
	}

	// 2. WarmupBars skips leading HOLD warmup in return/risk denominator
	warmBars := make([]Kline, 15)
	for i := range warmBars {
		px := 100.0 + float64(i)
		warmBars[i] = Kline{Date: fmt.Sprintf("2026-11-%02d", i+1), Open: px, Close: px, Volume: 1000}
	}
	warmSigs := make([]string, 15)
	for i := range warmSigs {
		warmSigs[i] = "HOLD"
	}
	warmSigs[10] = "BUY"
	resWarm := SimulateLongOnlyWithOptions(warmBars, warmSigs, 10000, 0, 0, SimOptions{WarmupBars: 10})
	if len(resWarm.Equity) != 15 {
		t.Fatalf("equity curve length = %d, want 15", len(resWarm.Equity))
	}
	if resWarm.AnnualReturnPct == 0 || resWarm.Sharpe == 0 {
		t.Fatalf("expected non-zero post-warmup stats, got %+v", resWarm)
	}

	// 3. Board-aware limit thresholds
	if got := LimitMovePctForSymbol("CN", "600519", ""); got != 0.095 {
		t.Fatalf("CN main board limit=%v, want 0.095", got)
	}
	if got := LimitMovePctForSymbol("CN", "300750", ""); got != 0.195 {
		t.Fatalf("ChiNext limit=%v, want 0.195", got)
	}
	if got := LimitMovePctForSymbol("CN", "688001", ""); got != 0.195 {
		t.Fatalf("STAR limit=%v, want 0.195", got)
	}
	if got := LimitMovePctForSymbol("CN", "920001", ""); got != 0.295 {
		t.Fatalf("BSE limit=%v, want 0.295", got)
	}
	if got := LimitMovePctForSymbol("CN", "600000", "ST某某"); got != 0.048 {
		t.Fatalf("ST limit=%v, want 0.048", got)
	}
	if got := LimitMovePctForSymbol("US", "AAPL", ""); got != 0 {
		t.Fatalf("US limit=%v, want 0", got)
	}
}

func TestHistoricalVaRCVaR95NonNegativeLossSemantics(t *testing.T) {
	// 20 daily returns: worst 5% (tailN=1) is -0.04, second worst is -0.02.
	rets := make([]float64, 20)
	for i := range rets {
		rets[i] = 0.005
	}
	rets[0] = -0.04
	rets[1] = -0.02
	v95, cvar95 := HistoricalVaRCVaR95(rets)
	if math.Abs(v95-0.04) > 1e-9 || math.Abs(cvar95-0.04) > 1e-9 {
		t.Fatalf("expected positive loss VaR95=0.04 CVaR95=0.04, got var=%v cvar=%v", v95, cvar95)
	}
	// All positive returns -> 0 loss (never negative).
	pos := []float64{0.01, 0.02, 0.03, 0.01, 0.02}
	pv, pc := HistoricalVaRCVaR95(pos)
	if pv != 0 || pc != 0 {
		t.Fatalf("expected 0 loss on all-positive returns, got var=%v cvar=%v", pv, pc)
	}
}
