package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
)

func TestWriteMetricsPreinitializesUnknownOrdersCounter(t *testing.T) {
	reg := metrics.New("trade-api")

	// 1. Fresh startup (zero orders): sfp_orders_total{service="trade-api",outcome="unknown"} 0 must be emitted.
	var buf1 bytes.Buffer
	writeMetrics(&buf1, reg)
	out1 := buf1.String()
	if strings.Count(out1, "# TYPE sfp_orders_total counter") != 1 {
		t.Fatalf("expected exactly one TYPE line for sfp_orders_total:\n%s", out1)
	}
	if !strings.Contains(out1, `sfp_orders_total{service="trade-api",outcome="unknown"} 0`) {
		t.Fatalf("expected preinitialized unknown=0 counter:\n%s", out1)
	}

	// 2. After submitted order only: still emits unknown=0 without duplicating TYPE header.
	reg.IncCounter("sfp_orders_total", "outcome", "submitted")
	var buf2 bytes.Buffer
	writeMetrics(&buf2, reg)
	out2 := buf2.String()
	if strings.Count(out2, "# TYPE sfp_orders_total counter") != 1 {
		t.Fatalf("expected single TYPE line after submitted counter:\n%s", out2)
	}
	if !strings.Contains(out2, `sfp_orders_total{service="trade-api",outcome="submitted"} 1`) ||
		!strings.Contains(out2, `sfp_orders_total{service="trade-api",outcome="unknown"} 0`) {
		t.Fatalf("missing submitted=1 or unknown=0:\n%s", out2)
	}

	// 3. After an unknown order: emits unknown=1 and never duplicates unknown=0.
	reg.IncCounter("sfp_orders_total", "outcome", "unknown")
	var buf3 bytes.Buffer
	writeMetrics(&buf3, reg)
	out3 := buf3.String()
	if strings.Count(out3, `sfp_orders_total{service="trade-api",outcome="unknown"}`) != 1 {
		t.Fatalf("unknown counter duplicated:\n%s", out3)
	}
	if !strings.Contains(out3, `sfp_orders_total{service="trade-api",outcome="unknown"} 1`) {
		t.Fatalf("expected unknown=1:\n%s", out3)
	}
}

func TestGracefulShutdownTimeoutAndBarkRoutes(t *testing.T) {
	if gracefulShutdownTimeout != 35*time.Second {
		t.Fatalf("gracefulShutdownTimeout = %v, want 35s", gracefulShutdownTimeout)
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	for _, want := range []string{
		`"GET /trade/bark/config":`,
		`wrap([]string{"trade:feishu:query"}, srv.GetBarkConfig)`,
		`"PUT /trade/bark/config":`,
		`wrap([]string{"trade:feishu:edit"}, srv.PutBarkConfig)`,
		`"POST /trade/bark/test":`,
		`wrap([]string{"trade:feishu:test"}, srv.TestBark)`,
		`"GET /trade/bark/logs":`,
		`wrap([]string{"trade:feishu:query"}, srv.GetBarkLogs)`,
		`HaltDB: platformRepo`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("main.go missing expected wiring: %s", want)
		}
	}
}
