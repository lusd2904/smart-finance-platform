package influx

import (
	"context"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/config"
)

func TestNewWriterOptionalAndNonBlocking(t *testing.T) {
	w, err := NewWriter(config.Config{InfluxURL: "", InfluxToken: ""})
	if err != nil {
		t.Fatalf("empty INFLUX_TOKEN must not fail NewWriter: %v", err)
	}
	n, err := w.WriteDaily(context.Background(), "US", []Bar{{Symbol: "AAPL", TradeDate: time.Now(), Close: 100}})
	if err != nil || n != 0 {
		t.Fatalf("disabled writer want (0,nil), got (%d,%v)", n, err)
	}
}
