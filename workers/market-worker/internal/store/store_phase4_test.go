package store

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"
)

func TestPhase4DateAndSymbolAliases(t *testing.T) {
	for _, input := range []string{"", "2026-13-40", "2026-01"} {
		if _, err := parseISODateInput(input); err == nil {
			t.Errorf("accepted invalid date %q", input)
		}
	}
	if got, err := parseISODateInput("2026-09-25T12:00:00Z"); err != nil || got != "2026-09-25" {
		t.Fatalf("date=%q err=%v", got, err)
	}
	for _, tc := range []struct{ symbol, market, alias string }{{"430047", "CN", "430047.BJ"}, {"BRK.B", "US", "BRK-B"}, {"BRK-B", "US", "BRK.B"}} {
		found := false
		for _, alias := range priceSymbolAliases(tc.symbol, tc.market) {
			if alias == tc.alias {
				found = true
			}
		}
		if !found {
			t.Errorf("%s missing %s", tc.symbol, tc.alias)
		}
	}
	for _, alias := range priceSymbolAliases("HSI", "HK") {
		if alias == "0HSI.HK" {
			t.Fatal("non-numeric HK symbol got zero padded")
		}
	}
	got := mapClosesByAlias([]string{"BRK.B"}, map[string]float64{"BRK-B.US": 42, "BRK.B.US": 41}, "US")
	if got["BRK.B"] != 41 {
		t.Fatalf("unstable alias choice: %v", got)
	}
}

func TestPhase4AdjNoiseAndTencentPrefixes(t *testing.T) {
	if got := tencentCodeForAdj("512880.SH", "CN"); got != "sh512880" {
		t.Fatalf("ETF code=%q", got)
	}
	if got := tencentCodeForAdj("123001.SZ", "CN"); got != "sz123001" {
		t.Fatalf("bond code=%q", got)
	}
	raw := map[string]float64{"2026-01-01": 0.01, "2026-01-02": 0.01}
	qfq := map[string]float64{"2026-01-01": 0.005, "2026-01-02": 0.01}
	rows := buildSparseAdjRows("CN", "000001.SZ", raw, qfq)
	if len(rows) < 2 || math.Abs(rows[0].SplitFactor-1) > 1e-9 {
		t.Fatalf("penny noise classified as split: %+v", rows)
	}
}

func TestPhase4HolidayFallback(t *testing.T) {
	for _, date := range []string{"2026-09-25", "2027-02-08", "2027-10-01"} {
		d, err := time.Parse("2006-01-02", date)
		if err != nil || !isMarketHoliday("CN", d) {
			t.Errorf("holiday fallback missed %s", date)
		}
	}
}

func TestPhase4CIKCacheConcurrentReads(t *testing.T) {
	cikCache.Lock()
	oldMap, oldAt := cikCache.m, cikCache.at
	cikCache.m = map[string]string{"AAPL": "0000320193"}
	cikCache.at = time.Now()
	cikCache.Unlock()
	defer func() { cikCache.Lock(); cikCache.m, cikCache.at = oldMap, oldAt; cikCache.Unlock() }()
	const n = 32
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			m, err := (&Service{}).secTickerCIKs(context.Background())
			if err != nil || m["AAPL"] != "0000320193" {
				t.Errorf("cache read m=%v err=%v", m, err)
			}
		}()
	}
	wg.Wait()
}
