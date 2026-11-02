package store

import (
	"fmt"
	"testing"
)

func TestComputeDetailSplit(t *testing.T) {
	var b []dBar
	for i := 0; i < 300; i++ {
		p := 2000.0 + float64(i)
		if i >= 200 {
			p = (2000.0 + float64(i)) / 10
		}
		b = append(b, dBar{D: fmt.Sprintf("d%03d", i), O: p, H: p * 1.01, L: p * 0.99, C: p, V: 100})
	}
	r := computeDetail("US", "X", b, "d299")
	if r.Split == "" || *r.High52 > 300 {
		t.Fatalf("split not adjusted: %+v", r)
	}
	if r.RSI == nil || r.ATR == nil || r.Trend != "UP" {
		t.Fatalf("bad: rsi=%v atr=%v trend=%s", r.RSI, r.ATR, r.Trend)
	}
}
