package store

import (
	"fmt"
	"math"
	"testing"
)

func TestComputeWatchlistBacktest(t *testing.T) {
	bars := []DailyPriceBar{
		{Date: "2026-11-01", Close: 100},
		{Date: "2026-11-02", Close: 105},
		{Date: "2026-11-03", Close: 102},
		{Date: "2026-11-04", Close: 104},
		{Date: "2026-11-05", Close: 106},
		{Date: "2026-11-06", Close: 110},
		{Date: "2026-11-07", Close: 98},
	}
	barsByKey := map[string][]DailyPriceBar{"AAPL|US": bars}
	rows := []watchlistAnalysisRow{
		{
			AnalysisTime: "2026-11-01 20:00:00", AnalysisDate: "2026-11-01",
			Symbol: "AAPL.US", Market: "US", Price: 100, Recommendation: "买入",
		},
		{
			AnalysisTime: "2026-11-02 20:00:00", AnalysisDate: "2026-11-02",
			Symbol: "AAPL", Market: "US", Price: 105, Recommendation: "回避",
		},
	}
	res := computeWatchlistBacktest(rows, barsByKey)
	if res["count"] != 2 || res["scoredCount"] != 2 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	// Row 1 (买入 at 100): T+1=105 (+5%, hit=true), T+5=110 (+10%, hit=true)
	// Row 2 (回避 at 105): T+1=102 (-2.86%, hit=true), T+5=98 (-6.67%, hit=true)
	if hr1, ok := res["hitRate1"].(float64); !ok || math.Abs(hr1-1.0) > 1e-6 {
		t.Fatalf("hitRate1=%v want 1.0", res["hitRate1"])
	}
	if hr5, ok := res["hitRate5"].(float64); !ok || math.Abs(hr5-1.0) > 1e-6 {
		t.Fatalf("hitRate5=%v want 1.0", res["hitRate5"])
	}
}

func TestComputeCorrelationMatrix(t *testing.T) {
	a := map[string]float64{}
	b := map[string]float64{}
	c := map[string]float64{}
	for i := 0; i < 12; i++ {
		d := fmt.Sprintf("2026-11-%02d", i+1)
		v := float64(i%4+1) * 0.01
		a[d] = v
		b[d] = -2.0 * v // perfectly negatively correlated
		if i < 5 {
			c[d] = v // < 10 overlap days
		}
	}
	mat := computeCorrelationMatrix(3, []map[string]float64{a, b, c})
	if mat[0][0] != 1.0 || mat[1][1] != 1.0 {
		t.Fatalf("diagonal must be 1.0: %+v", mat)
	}
	if corrAB, ok := mat[0][1].(float64); !ok || math.Abs(corrAB-(-1.0)) > 1e-3 {
		t.Fatalf("corr(A,B)=%v want -1.0", mat[0][1])
	}
	if mat[0][2] != nil {
		t.Fatalf("overlap < 10 days must return nil, got %v", mat[0][2])
	}
}
