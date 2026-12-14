package tradeexec

import (
	"math"
	"testing"

	"github.com/shopspring/decimal"
)

func TestDecRoundFloatNormalizesNegativeZero(t *testing.T) {
	negZero := decimal.NewFromFloat(-0.0001)
	got := decRoundFloat(negZero, 2)
	if got != 0 || math.Signbit(got) {
		t.Fatalf("expected positive +0.0, got %v signbit=%v", got, math.Signbit(got))
	}
}

func TestValidateOrderInputRejectsEmptyAndInvalidSides(t *testing.T) {
	for _, badSide := range []string{"", "   ", "short", "hold", "long"} {
		msg := ValidateOrderInput("AAPL.US", badSide, 10, "LO", 100.0, true)
		if msg == "" {
			t.Fatalf("side=%q must be rejected by ValidateOrderInput", badSide)
		}
	}
	for _, okSide := range []string{"buy", "BUY", "sell", "Sell"} {
		if msg := ValidateOrderInput("AAPL.US", okSide, 10, "LO", 100.0, true); msg != "" {
			t.Fatalf("valid side=%q unexpectedly rejected: %s", okSide, msg)
		}
	}
}
