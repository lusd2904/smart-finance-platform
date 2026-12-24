package tradeexec

import "testing"

func TestEvaluateManualOrderBuyBlockedByHalt(t *testing.T) {
	acc := Account{Configured: true, Balances: []Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 5000}}}
	eval := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "AAPL", Side: "buy", Quantity: 1, Price: 100, Market: "US",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
		Fx:       NewFxRates(),
		Halted:   HaltState{Halted: true, Reason: "test"},
	}, 100)
	if eval.OK || !eval.Blocked {
		t.Fatalf("expected halt block, got %+v", eval)
	}
}

func TestEvaluateManualOrderSellExceedsPosition(t *testing.T) {
	pos := []Position{{Symbol: "AAPL.US", Quantity: 5, AvailableQuantity: 5}}
	acc := Account{Configured: true}
	eval := EvaluateManualOrder(acc, pos, nil, ManualEvalInput{
		Symbol: "AAPL", Side: "sell", Quantity: 10, Market: "US",
		Settings: UserSettings{}, Fx: NewFxRates(),
	}, 0)
	if eval.OK {
		t.Fatalf("expected sell block, got %+v", eval)
	}
}

func TestEvaluateManualOrderHKDConvertedToUSDAndOpenSellDeducted(t *testing.T) {
	fx := FxRates{USDHKD: 7.8, USDCNY: 7.2}
	// $10,000 USD net assets, 10% single symbol cap = $1,000 USD = 7,800 HKD.
	// Buying 100 shares @ 70 HKD = 7,000 HKD ≈ $897.44 USD -> MUST PASS (previously treated as $7,000 USD and falsely rejected).
	acc := Account{Configured: true, Balances: []Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 5000}}}
	eval := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "0700.HK", Side: "buy", Quantity: 100, Price: 70, Market: "HK",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
		Fx:       fx,
	}, 70)
	if !eval.OK {
		t.Fatalf("HKD buy within USD cap should pass, got %+v", eval)
	}
	// Open sell order of 3 shares leaves only 2 shares available out of 5 -> selling 3 more must be blocked.
	pos := []Position{{Symbol: "AAPL.US", Quantity: 5, AvailableQuantity: 5}}
	openSells := []Order{{Symbol: "AAPL.US", Side: "Sell", Status: "SubmittedStatus", Quantity: 3}}
	evalSell := EvaluateManualOrder(acc, pos, openSells, ManualEvalInput{
		Symbol: "AAPL", Side: "sell", Quantity: 3, Market: "US",
		Fx: fx,
	}, 100)
	if evalSell.OK {
		t.Fatalf("expected open sell deduction to block oversell, got %+v", evalSell)
	}
	// Fat-finger limit order > 15% away from live price must be blocked.
	evalFF := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "AAPL", Side: "buy", Quantity: 1, Price: 150, Market: "US",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
		Fx:       fx,
	}, 100)
	if evalFF.OK {
		t.Fatalf("expected fat-finger rejection, got %+v", evalFF)
	}
}

func TestEvaluateManualOrderRejectsMarketSuffixConflict(t *testing.T) {
	fx := FxRates{USDHKD: 7.8, USDCNY: 7.2}
	acc := Account{
		Configured: true,
		Balances:   []Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 10000}},
	}
	pos := []Position{
		{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10},
		{Symbol: "00700.HK", Quantity: 200, AvailableQuantity: 200, Currency: "HKD"},
	}
	openSells := []Order{
		{Symbol: "AAPL.US", Side: "Sell", Status: "SubmittedStatus", Quantity: 8},
	}

	// D1-01: AAPL.US + market="HK" BUY must be Fail-Closed rejected (would otherwise shrink USD notional by 7.80x).
	buyConflict := EvaluateManualOrder(acc, pos, nil, ManualEvalInput{
		Symbol: "AAPL.US", Side: "buy", Quantity: 10, Price: 200, Market: "HK",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
		Fx:       fx,
	}, 200)
	if buyConflict.OK || !buyConflict.Blocked {
		t.Fatalf("expected AAPL.US + market=HK buy to be rejected fail-closed, got %+v", buyConflict)
	}

	// D1-01: AAPL.US + market="HK" SELL must also be Fail-Closed rejected (would otherwise bypass open sell deduction).
	sellConflict := EvaluateManualOrder(acc, pos, openSells, ManualEvalInput{
		Symbol: "AAPL.US", Side: "sell", Quantity: 5, Price: 200, Market: "HK",
		Fx: fx,
	}, 200)
	if sellConflict.OK || !sellConflict.Blocked {
		t.Fatalf("expected AAPL.US + market=HK sell to be rejected fail-closed, got %+v", sellConflict)
	}

	// Additional explicit suffix conflicts (.HK/.SH/.SZ/.BJ)
	for _, tc := range []struct{ sym, mkt, side string }{
		{"00700.HK", "US", "buy"},
		{"00700.HK", "US", "sell"},
		{"600519.SH", "HK", "buy"},
		{"600519.SH", "SZ", "buy"},
		{"000858.SZ", "US", "buy"},
		{"430047.BJ", "HK", "buy"},
	} {
		res := EvaluateManualOrder(acc, pos, nil, ManualEvalInput{
			Symbol: tc.sym, Side: tc.side, Quantity: 1, Price: 100, Market: tc.mkt,
			Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
			Fx:       fx,
		}, 100)
		if res.OK || !res.Blocked {
			t.Fatalf("expected conflict (%s, %s, %s) to be blocked, got %+v", tc.sym, tc.mkt, tc.side, res)
		}
	}

	// Consistent or omitted market must still pass (including class-share symbols like BRK.B).
	okCases := []ManualEvalInput{
		{Symbol: "AAPL.US", Side: "buy", Quantity: 1, Price: 100, Market: "", Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}, Fx: fx},
		{Symbol: "AAPL.US", Side: "buy", Quantity: 1, Price: 100, Market: "US", Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}, Fx: fx},
		{Symbol: "BRK.B", Side: "buy", Quantity: 1, Price: 100, Market: "US", Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}, Fx: fx},
		{Symbol: "600519.SH", Side: "buy", Quantity: 100, Price: 100, Market: "CN", Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.2}, Fx: fx},
	}
	for _, in := range okCases {
		res := EvaluateManualOrder(acc, nil, nil, in, 100)
		if !res.OK {
			t.Fatalf("expected valid order (%s, %s) to pass, got %+v", in.Symbol, in.Market, res)
		}
	}
}

func TestEvaluateManualOrderEnforcesDailyOrderCountLimit(t *testing.T) {
	fx := NewFxRates()
	acc := Account{
		Configured: true,
		Balances:   []Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 100000}},
	}
	// Build DefaultMaxDailyOrders (10) tiny active orders well below the daily notional cap ($20,000).
	orders := make([]Order, 0, DefaultMaxDailyOrders)
	for i := 0; i < DefaultMaxDailyOrders; i++ {
		orders = append(orders, Order{
			OrderID:  "ORD-" + itoa(i+1),
			Symbol:   "AAPL.US",
			Side:     "Buy",
			Status:   "FilledStatus",
			Quantity: 1,
			Price:    10,
		})
	}
	blocked := EvaluateManualOrder(acc, nil, orders, ManualEvalInput{
		Symbol: "MSFT.US", Side: "buy", Quantity: 1, Price: 100, Market: "US",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
		Fx:       fx,
	}, 100)
	if blocked.OK || !blocked.Blocked {
		t.Fatalf("expected manual buy to be blocked after %d daily orders, got %+v", DefaultMaxDailyOrders, blocked)
	}

	// 9 active orders + 3 zero-fill cancelled orders must still allow the 10th order.
	nineActive := append([]Order(nil), orders[:DefaultMaxDailyOrders-1]...)
	for i := 0; i < 3; i++ {
		nineActive = append(nineActive, Order{
			OrderID: "CXL-" + itoa(i+1), Symbol: "AAPL.US", Side: "Buy",
			Status: "CanceledStatus", Quantity: 10, Price: 100, ExecutedQuantity: 0,
		})
	}
	allowed := EvaluateManualOrder(acc, nil, nineActive, ManualEvalInput{
		Symbol: "MSFT.US", Side: "buy", Quantity: 1, Price: 100, Market: "US",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
		Fx:       fx,
	}, 100)
	if !allowed.OK {
		t.Fatalf("expected 10th order with 9 active + 3 cancelled to pass, got %+v", allowed)
	}

	// Optional merged TodayExposure (Wave 2) must also enforce order count & notional caps when broker orders lag.
	mergedBlock := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "MSFT.US", Side: "buy", Quantity: 1, Price: 100, Market: "US",
		Settings:      UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1},
		Fx:            fx,
		TodayExposure: &TodayBuyExposure{OrderCount: DefaultMaxDailyOrders, BuyNotionalUSD: 500},
	}, 100)
	if mergedBlock.OK || !mergedBlock.Blocked {
		t.Fatalf("expected merged TodayExposure order count to block manual buy, got %+v", mergedBlock)
	}
}

func TestEvaluateManualOrderCNBoardLotAndFractionalValidation(t *testing.T) {
	fx := FxRates{USDHKD: 7.8, USDCNY: 7.2}
	acc := Account{
		Configured: true,
		Balances:   []Balance{{Currency: "USD", NetAssets: 100000, AvailableCash: 100000}},
	}

	// Fractional quantity and negative price must be blocked.
	if res := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "AAPL", Side: "buy", Quantity: 1.5, Price: 100, Market: "US",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}, Fx: fx,
	}, 100); res.OK {
		t.Fatalf("fractional quantity must be rejected, got %+v", res)
	}
	if res := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "AAPL", Side: "buy", Quantity: 10, Price: -10.5, Market: "US",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}, Fx: fx,
	}, 100); res.OK {
		t.Fatalf("negative price must be rejected, got %+v", res)
	}

	// CN BUY: 150 shares rejected, 100 shares allowed.
	if res := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "000700", Side: "buy", Quantity: 150, Price: 20, Market: "CN",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}, Fx: fx,
	}, 20); res.OK || !res.Blocked {
		t.Fatalf("CN buy 150 shares must be rejected, got %+v", res)
	}
	if res := EvaluateManualOrder(acc, nil, nil, ManualEvalInput{
		Symbol: "000700", Side: "buy", Quantity: 100, Price: 20, Market: "CN",
		Settings: UserSettings{DailyBuyRatio: 0.2, MaxSymbolPositionPct: 0.1}, Fx: fx,
	}, 20); !res.OK {
		t.Fatalf("CN buy 100 shares should pass, got %+v", res)
	}

	// CN SELL: partial odd-lot (150 of 300) rejected; full odd-lot liquidation (150 of 150) allowed; board-lot sell (200 of 300) allowed.
	pos300 := []Position{{Symbol: "000700.SZ", Quantity: 300, AvailableQuantity: 300, Currency: "CNY"}}
	if res := EvaluateManualOrder(acc, pos300, nil, ManualEvalInput{
		Symbol: "000700", Side: "sell", Quantity: 150, Price: 20, Market: "CN", Fx: fx,
	}, 20); res.OK || !res.Blocked {
		t.Fatalf("CN partial odd-lot sell 150/300 must be rejected, got %+v", res)
	}
	if res := EvaluateManualOrder(acc, pos300, nil, ManualEvalInput{
		Symbol: "000700", Side: "sell", Quantity: 200, Price: 20, Market: "CN", Fx: fx,
	}, 20); !res.OK {
		t.Fatalf("CN board-lot sell 200/300 should pass, got %+v", res)
	}
	pos150 := []Position{{Symbol: "000700.SZ", Quantity: 150, AvailableQuantity: 150, Currency: "CNY"}}
	if res := EvaluateManualOrder(acc, pos150, nil, ManualEvalInput{
		Symbol: "000700", Side: "sell", Quantity: 150, Price: 20, Market: "CN", Fx: fx,
	}, 20); !res.OK {
		t.Fatalf("CN full odd-lot liquidation 150/150 should pass, got %+v", res)
	}
}
