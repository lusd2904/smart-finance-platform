package metrics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizePathAndCardinality(t *testing.T) {
	if got := NormalizePath("/orders/123456/detail"); got != "/orders/:id/detail" {
		t.Fatalf("NormalizePath digits = %q", got)
	}
	if got := NormalizePath("/jobs/abcdef0123456789abcd"); got != "/jobs/:id" {
		t.Fatalf("NormalizePath hex = %q", got)
	}
	if got := NormalizePath("/symbols/AAPL/kline"); got != "/symbols/:param/kline" {
		t.Fatalf("NormalizePath symbol = %q", got)
	}

	reg := New("svc")
	for i := 0; i < maxLabelCounters+5; i++ {
		reg.IncCounter("custom_total", "k", strings.Repeat("x", i+1))
	}
	if len(reg.counters) != maxLabelCounters+1 { // maxLabelCounters distinct + 1 "other"
		t.Fatalf("counter cardinality exceeded cap: %d", len(reg.counters))
	}
}

func TestMiddlewareHandlerAndReadyz(t *testing.T) {
	reg := New("test-svc")
	reg.SetGauge("queue_depth", 7)
	reg.IncCounter("jobs_done_total", "queue", "market")

	next := reg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	req1 := httptest.NewRequest(http.MethodGet, "/symbols/AAPL", nil)
	rec1 := httptest.NewRecorder()
	next.ServeHTTP(rec1, req1)
	if rec1.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing X-Request-ID response header")
	}

	req2 := httptest.NewRequest(http.MethodGet, "/missing", nil)
	req2.Header.Set("X-Request-ID", "upstream-rid-1")
	rec2 := httptest.NewRecorder()
	next.ServeHTTP(rec2, req2)
	if rec2.Header().Get("X-Request-ID") != "upstream-rid-1" {
		t.Fatalf("should preserve X-Request-ID, got %q", rec2.Header().Get("X-Request-ID"))
	}

	t.Setenv("METRICS_TOKEN", "secret-prom-token")
	unauth := httptest.NewRecorder()
	reg.Handler().ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauth.Code)
	}

	authReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	authReq.Header.Set("Authorization", "Bearer secret-prom-token")
	authRec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", authRec.Code)
	}
	prom := authRec.Body.String()
	for _, want := range []string{
		`http_requests_total{service="test-svc",method="GET",path="/symbols/:param",status="200"} 1`,
		`http_requests_total{service="test-svc",method="GET",path="/:unmatched",status="404"} 1`,
		`queue_depth{service="test-svc"} 7`,
		`jobs_done_total{service="test-svc",queue="market"} 1`,
	} {
		if !strings.Contains(prom, want) {
			t.Fatalf("prometheus output missing %q:\n%s", want, prom)
		}
	}

	readyOK := httptest.NewRecorder()
	ReadyzHandler("test-svc", Check{Name: "mysql", Fn: func(context.Context) error { return nil }}).ServeHTTP(readyOK, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if readyOK.Code != http.StatusOK {
		t.Fatalf("expected 200 readyz, got %d", readyOK.Code)
	}

	readyFail := httptest.NewRecorder()
	ReadyzHandler("test-svc",
		Check{Name: "mysql", Fn: func(context.Context) error { return nil }},
		Check{Name: "redis", Fn: func(context.Context) error { return errors.New("dial tcp 10.0.0.5:6379: connection refused") }},
	).ServeHTTP(readyFail, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if readyFail.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 degraded readyz, got %d", readyFail.Code)
	}
	var payload map[string]any
	if err := json.NewDecoder(bytes.NewReader(readyFail.Body.Bytes())).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload["status"] != "degraded" {
		t.Fatalf("unexpected readyz payload: %+v", payload)
	}
	if strings.Contains(readyFail.Body.String(), "10.0.0.5") {
		t.Fatalf("readyz must not leak internal dependency addresses: %s", readyFail.Body.String())
	}

	// Custom HTTP methods and invalid X-Request-ID must be sanitized/normalized
	reqBad := httptest.NewRequest("FOOBAR_CUSTOM", "/symbols/AAPL", nil)
	reqBad.Header.Set("X-Request-ID", "bad\nid")
	recBad := httptest.NewRecorder()
	next.ServeHTTP(recBad, reqBad)
	if rid := recBad.Header().Get("X-Request-ID"); rid == "" || strings.Contains(rid, "bad") {
		t.Fatalf("expected sanitized X-Request-ID, got %q", rid)
	}
	reg.ObserveHTTP("WEIRD", "/health", http.StatusUnauthorized, 0)
	var b2 strings.Builder
	reg.WritePrometheus(&b2)
	if !strings.Contains(b2.String(), `http_requests_total{service="test-svc",method="OTHER",path="/:rejected",status="401"} 1`) {
		t.Fatalf("expected normalized method/path for 401:\n%s", b2.String())
	}

	// Bearer prefix must be enforced
	noBearer := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	noBearer.Header.Set("Authorization", "secret-prom-token")
	noBearerRec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(noBearerRec, noBearer)
	if noBearerRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Bearer prefix, got %d", noBearerRec.Code)
	}
}
