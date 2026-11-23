package influx

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseStartDate(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if got := parseStartDate("-30d", now); got != "2026-10-21" {
		t.Fatalf("-30d got %s", got)
	}
	if got := parseStartDate("-1y", now); got != "2025-11-20" {
		t.Fatalf("-1y got %s", got)
	}
	if got := parseStartDate("2026-09-01", now); got != "2026-09-01" {
		t.Fatalf("explicit date got %s", got)
	}
}

func TestReaderNilSafe(t *testing.T) {
	var r *Reader
	ctx := context.Background()
	bars, err := r.QueryKlines(ctx, "US", "AAPL", "-30d", 8)
	if err != nil || len(bars) != 0 {
		t.Fatalf("nil reader QueryKlines=%v err=%v", bars, err)
	}
	syms, err := NewReader(nil).ListSymbols(ctx, "US")
	if err != nil || len(syms) != 0 {
		t.Fatalf("nil db ListSymbols=%v err=%v", syms, err)
	}
}

func TestReaderUsesMySQLNotInfluxHTTP(t *testing.T) {
	src, err := os.ReadFile("reader.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	for _, banned := range []string{"/api/v2/query", "from(bucket", "InfluxURL", "InfluxToken"} {
		if strings.Contains(text, banned) {
			t.Fatalf("reader.go must not contain Flux/Influx HTTP reference %q", banned)
		}
	}
	if !strings.Contains(text, "market_price_history_daily") {
		t.Fatal("reader.go must query market_price_history_daily")
	}
}
