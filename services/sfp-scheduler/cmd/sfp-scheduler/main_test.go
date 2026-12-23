package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
)

type stubMetricsEngine struct {
	depth   int64
	jobs    int
	misfire int64
	leader  bool
}

func (s stubMetricsEngine) QueueDepth(context.Context) int64 { return s.depth }
func (s stubMetricsEngine) JobCount() int                    { return s.jobs }
func (s stubMetricsEngine) MisfireSkipped() int64            { return s.misfire }
func (s stubMetricsEngine) IsLeader() bool                   { return s.leader }

func TestMetricsHandlerEmitsMisfireAsCounterAndChecksAuth(t *testing.T) {
	t.Setenv("METRICS_TOKEN", "secret-metrics-token")
	reg := metrics.New("sfp-scheduler")
	h := newMetricsHandler(reg, stubMetricsEngine{depth: 3, jobs: 15, misfire: 7, leader: true})

	// Unauthorized request rejected.
	recUnauth := httptest.NewRecorder()
	h.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recUnauth.Code)
	}

	// Authorized request emits sfp_scheduler_misfire_total as counter.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer secret-metrics-token")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "# TYPE sfp_scheduler_misfire_total counter\n") {
		t.Fatalf("sfp_scheduler_misfire_total must be counter type:\n%s", body)
	}
	if strings.Contains(body, "# TYPE sfp_scheduler_misfire_total gauge") {
		t.Fatalf("sfp_scheduler_misfire_total must NOT be emitted as gauge:\n%s", body)
	}
	if !strings.Contains(body, `sfp_scheduler_misfire_total{service="sfp-scheduler"} 7`) {
		t.Fatalf("missing expected misfire counter value 7:\n%s", body)
	}
}
