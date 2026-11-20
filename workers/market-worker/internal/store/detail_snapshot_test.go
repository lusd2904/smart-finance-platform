package store

import (
	"fmt"
	"testing"
)

func TestComputeDetailNoBlindSplitAdjust(t *testing.T) {
	var b []dBar
	for i := 0; i < 300; i++ {
		p := 2000.0 + float64(i)
		if i >= 200 {
			p = (2000.0 + float64(i)) / 10
		}
		b = append(b, dBar{D: fmt.Sprintf("d%03d", i), O: p, H: p * 1.01, L: p * 0.99, C: p, V: 100})
	}
	r := computeDetail("US", "X", b, "d299")
	if r.Split != "" {
		t.Fatalf("must not apply heuristic ungrounded split adjustment, got Split=%q", r.Split)
	}
	if r.High52 == nil || *r.High52 < 2000 {
		t.Fatalf("prices must stay unadjusted without verified split event, got High52=%v", r.High52)
	}
	if r.RSI == nil || r.ATR == nil {
		t.Fatalf("bad indicators: rsi=%v atr=%v", r.RSI, r.ATR)
	}
}
