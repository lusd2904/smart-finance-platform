package handler

import (
	"context"
	"testing"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/queue"
)

func TestHeatAndContentAreNative(t *testing.T) {
	for _, jobType := range []string{"market_heat_collect", "symbol_content"} {
		if !nativeJobs[jobType] {
			t.Fatalf("%s should be native", jobType)
		}
	}
}

func TestUnknownJobRejected(t *testing.T) {
	h := New(nil)
	if _, err := h.Handle(context.Background(), queue.Job{Type: "unknown_python_job"}); err == nil {
		t.Fatal("expected unsupported job type error")
	}
}

func TestExistingNativeJobsUnchanged(t *testing.T) {
	for _, jobType := range []string{
		"market_sync", "eod_kline_sync", "klines_slow",
		"board_warmup", "listings_sync", "finance_briefings",
	} {
		if !nativeJobs[jobType] {
			t.Fatalf("regression: %s left native set", jobType)
		}
	}
}

func TestEmptyMarketDefaultsToAllForPhase5Jobs(t *testing.T) {
	if got := marketOrAll(map[string]interface{}{}); got != "ALL" {
		t.Fatalf("empty payload market=%q, want ALL", got)
	}
	if got := marketOrAll(map[string]interface{}{"market": "HK"}); got != "HK" {
		t.Fatalf("explicit market=%q, want HK", got)
	}
}
