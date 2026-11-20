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
