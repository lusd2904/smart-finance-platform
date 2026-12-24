package tradeexec

import (
	"math"
	"strings"
	"testing"
)

func TestValidateOrderInputWithMarketStrictRules(t *testing.T) {
	// 1. Limit order must have price > 0
	for _, tc := range []struct {
		name      string
		orderType string
		price     float64
		hasPrice  bool
	}{
		{"LO_negative_price", "LO", -10.5, true},
		{"LO_zero_price", "LO", 0, true},
		{"LO_missing_price", "LO", 0, false},
		{"LO_NaN_price", "LO", math.NaN(), true},
		{"LO_Inf_price", "LO", math.Inf(1), true},
		{"ELO_negative_price", "ELO", -1, true},
		{"AO_zero_price", "AO", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if msg := ValidateOrderInputWithMarket("AAPL", "US", "buy", 10, tc.orderType, tc.price, tc.hasPrice); msg == "" {
				t.Fatalf("%s must be rejected", tc.name)
			}
		})
	}

	// MO allows omitted/zero price, but rejects negative/NaN/Inf price
	if msg := ValidateOrderInputWithMarket("AAPL", "US", "buy", 10, "MO", 0, false); msg != "" {
		t.Fatalf("MO without price should pass, got %q", msg)
	}
	if msg := ValidateOrderInputWithMarket("AAPL", "US", "buy", 10, "MO", 0, true); msg != "" {
		t.Fatalf("MO with 0 price should pass, got %q", msg)
	}
	if msg := ValidateOrderInputWithMarket("AAPL", "US", "buy", 10, "MO", -10.5, true); msg == "" {
		t.Fatal("MO with negative price must be rejected")
	}

	// 2. Quantity must be a positive integer (reject fractional, zero, negative, NaN, Inf, >1e9)
	for _, badQty := range []float64{0, -1, -100, 0.5, 1.5, 100.1, math.NaN(), math.Inf(1), math.Inf(-1), 1e10} {
		if msg := ValidateOrderInputWithMarket("AAPL", "US", "buy", badQty, "LO", 100, true); msg == "" {
			t.Fatalf("quantity=%v must be rejected", badQty)
		}
		if msg := ValidateOrderInput("AAPL", "buy", badQty, "LO", 100, true); msg == "" {
			t.Fatalf("ValidateOrderInput quantity=%v must be rejected", badQty)
		}
	}

	// 3. CN A-share buy enforces 100-share board lot (1, 50, 150 rejected; 100, 200 allowed)
	for _, tc := range []struct {
		sym    string
		market string
		qty    float64
	}{
		{"000700", "CN", 1},
		{"000700", "CN", 50},
		{"000700", "CN", 150},
		{"600519.SH", "CN", 150},
		{"600519.SH", "", 150},
		{"000858.SZ", "", 1},
		{"430047.BJ", "", 150},
	} {
		msg := ValidateOrderInputWithMarket(tc.sym, tc.market, "buy", tc.qty, "LO", 10, true)
		if msg == "" || !strings.Contains(msg, "100") {
			t.Fatalf("CN buy (%s, %s, qty=%v) must be rejected for 100-share lot, got %q", tc.sym, tc.market, tc.qty, msg)
		}
	}
	for _, tc := range []struct {
		sym    string
		market string
		qty    float64
	}{
		{"000700", "CN", 100},
		{"600519.SH", "CN", 200},
		{"000858.SZ", "", 1000},
		{"AAPL", "US", 1},
		{"AAPL", "US", 150},
	} {
		if msg := ValidateOrderInputWithMarket(tc.sym, tc.market, "buy", tc.qty, "LO", 10, true); msg != "" {
			t.Fatalf("valid order (%s, %s, qty=%v) unexpectedly rejected: %q", tc.sym, tc.market, tc.qty, msg)
		}
	}
}
