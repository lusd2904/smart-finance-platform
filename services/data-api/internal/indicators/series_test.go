package indicators

import (
	"fmt"
	"math"
	"testing"
)

func TestCalculateDelegatesToSharedONAndFixesKDJ(t *testing.T) {
	bars := make([]Bar, 65)
	for i := range bars {
		c := 100.0 + float64(i)*0.5
		bars[i] = Bar{
			Date:   fmt.Sprintf("2025-01-%02d", (i%28)+1),
			Open:   c - 0.2,
			High:   c + 1.0,
			Low:    c - 1.0,
			Close:  c,
			Volume: 10000 + float64(i)*100,
		}
	}
	res := Calculate(bars)
	dates, ok := res["dates"].([]string)
	if !ok || len(dates) != 65 {
		t.Fatalf("unexpected dates: %T len=%d", res["dates"], len(dates))
	}
	kdj, _ := res["kdj"].(map[string][]interface{})
	kSeries := kdj["k"]
	dSeries := kdj["d"]
	if len(kSeries) != 65 || len(dSeries) != 65 {
		t.Fatalf("unexpected KDJ length")
	}
	// With length=9, bar index 8 is the first valid K/D seeded from K=50, D=50 with 1/3 smoothing:
	// RSV on steady uptrend = (close[8]-low_min)/(high_max-low_min)*100 -> ~83.33,
	// so K[8] = 2/3*50 + 1/3*RSV != RSV (unlike old broken code setting K[8]=RSV).
	k8, ok := kSeries[8].(float64)
	if !ok {
		t.Fatalf("expected float64 at k[8], got %T", kSeries[8])
	}
	// RSV = (104 - 99) / (105 - 99) * 100 = 83.3333; K = 2/3*50 + 1/3*83.3333 = 61.11
	if math.Abs(k8-61.11) > 0.05 {
		t.Fatalf("expected standard 1/3 smoothed KDJ starting from 50 (~61.11), got %v", k8)
	}
	if _, ok := res["cci"].([]interface{}); !ok {
		t.Fatalf("missing cci series")
	}
	if _, ok := res["boll"].(map[string][]interface{}); !ok {
		t.Fatalf("missing boll series")
	}
}
