package influx

import (
	"context"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
)

func TestQueryKlinesFromMySQLStore(t *testing.T) {
	mem := klineread.NewMemStore()
	mem.UpsertDaily(klineread.DailyRow{Symbol: "AAPL", Market: "US", TradeDate: "2026-10-10", Open: 200, High: 210, Low: 198, Close: 205, Volume: 1000})
	mem.UpsertDaily(klineread.DailyRow{Symbol: "AAPL", Market: "US", TradeDate: "2026-10-11", Open: 205, High: 215, Low: 204, Close: 212, Volume: 1200})
	mem.UpsertDaily(klineread.DailyRow{Symbol: "MSFT", Market: "US", TradeDate: "2026-10-11", Open: 400, High: 410, Low: 398, Close: 408, Volume: 800})

	r := NewReaderWithStore(mem)
	grouped, err := r.QueryKlinesMany(context.Background(), "US", []string{"AAPL", "MSFT"}, "-400d", 320)
	if err != nil {
		t.Fatalf("QueryKlinesMany: %v", err)
	}
	if len(grouped["AAPL"]) != 2 || grouped["AAPL"][1].Close != 212 {
		t.Fatalf("unexpected AAPL bars: %+v", grouped["AAPL"])
	}
	if len(grouped["MSFT"]) != 1 || grouped["MSFT"][0].Close != 408 {
		t.Fatalf("unexpected MSFT bars: %+v", grouped["MSFT"])
	}
}

func TestQueryLatestKlinesRespectsLimit(t *testing.T) {
	mem := klineread.NewMemStore()
	mem.UpsertDaily(klineread.DailyRow{Symbol: "000001.SH", Market: "CN", TradeDate: "2026-10-08", Close: 3100})
	mem.UpsertDaily(klineread.DailyRow{Symbol: "000001.SH", Market: "CN", TradeDate: "2026-10-09", Close: 3150})
	mem.UpsertDaily(klineread.DailyRow{Symbol: "000001.SH", Market: "CN", TradeDate: "2026-10-10", Close: 3200})

	r := NewReaderWithStore(mem)
	grouped, err := r.QueryLatestKlines(context.Background(), "CN", []string{"000001.SH"}, 2, "-400d")
	if err != nil {
		t.Fatalf("QueryLatestKlines: %v", err)
	}
	bars := grouped["000001.SH"]
	if len(bars) != 2 || bars[0].Close != 3150 || bars[1].Close != 3200 {
		t.Fatalf("expected last 2 bars, got %+v", bars)
	}
}

func TestNoInfluxClientOnReadPath(t *testing.T) {
	r := NewReaderWithStore(klineread.NewMemStore())
	bars, err := r.QueryKlines(context.Background(), "HK", "HSI", "-60d", 2)
	if err != nil || len(bars) != 0 {
		t.Fatalf("expected empty bars with no error, got %+v err=%v", bars, err)
	}
}
