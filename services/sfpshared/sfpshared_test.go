package sfpshared_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
)

func TestJobSpecContainsAllNewJobs(t *testing.T) {
	required := map[string]jobspec.QueueName{
		"learner_run":              jobspec.QueueLLM,
		"research_reanalyze":       jobspec.QueueLLM,
		"symbol_ai_digest":         jobspec.QueueLLM,
		"split_adjust":             jobspec.QueueMarket,
		"earnings_calendar_sync":   jobspec.QueueMarket,
		"market_heat_snapshot":     jobspec.QueueMarket,
		"symbol_detail_snapshot":   jobspec.QueueMarket,
		"factor_scan":              jobspec.QueueQuant,
		"auto_trade_scan":          jobspec.QueueQuant,
		"reconcile_unknown_orders": jobspec.QueueQuant,
	}
	for jt, wantQ := range required {
		if !jobspec.KnownType(jt) {
			t.Fatalf("missing job type %q", jt)
		}
		if got := jobspec.GroupFor(jt); got != wantQ {
			t.Fatalf("job %q queue = %q, want %q", jt, got, wantQ)
		}
	}
}

func TestFernetStrictAndRotation(t *testing.T) {
	if _, err := crypto.EncryptCredentialStrict("secret", "", ""); err == nil {
		t.Fatal("expected error when both keys are empty")
	}
	enc, err := crypto.EncryptCredentialStrict("my-api-key", "cred-key-1", "jwt-secret")
	if err != nil {
		t.Fatalf("encrypt failed: %v", err)
	}
	if !strings.HasPrefix(enc, "v1:") || strings.Contains(enc, "my-api-key") {
		t.Fatalf("unexpected ciphertext: %q", enc)
	}
	if got := crypto.DecryptCredential(enc, "cred-key-1", "jwt-secret"); got != "my-api-key" {
		t.Fatalf("decrypt got %q, want my-api-key", got)
	}
	// Legacy token encrypted with JWT secret should still decrypt when new credentialKey is configured.
	legacy, err := crypto.EncryptFernet("legacy-key", "jwt-secret")
	if err != nil {
		t.Fatalf("legacy encrypt failed: %v", err)
	}
	if got := crypto.DecryptCredential(legacy, "cred-key-1", "jwt-secret"); got != "legacy-key" {
		t.Fatalf("rotation decrypt got %q, want legacy-key", got)
	}
	if !crypto.ConstantTimeEqual("abc", "abc") || crypto.ConstantTimeEqual("abc", "abd") || crypto.ConstantTimeEqual("", "") {
		t.Fatal("ConstantTimeEqual failed")
	}

	// Versioned KeyRing v2:<kid>:<token> rotation and strict ciphertext protection
	kr := crypto.ParseKeyRing("k2", "k1=old-key-1,k2=new-key-2", "fallback-cred", "jwt-secret")
	encV2, err := kr.Encrypt("broker-secret")
	if err != nil {
		t.Fatalf("keyring encrypt failed: %v", err)
	}
	if !strings.HasPrefix(encV2, "v2:k2:") {
		t.Fatalf("expected v2:k2 prefix, got %q", encV2)
	}
	if plain, err := kr.DecryptStrict(encV2); err != nil || plain != "broker-secret" {
		t.Fatalf("keyring decrypt v2 failed: plain=%q err=%v", plain, err)
	}
	if got := crypto.ParseKeyRing("k3", "k3=wrong-key").DecryptOrRaw(encV2); got != "" {
		t.Fatalf("failed v2 decrypt must return empty string, got %q", got)
	}
	if _, err := crypto.EncryptCredentialStrictForEnv("secret", "", "jwt-only", "prod"); err == nil {
		t.Fatal("prod must reject JWT fallback when CREDENTIAL_ENCRYPTION_KEY is empty")
	}
	if encDev, err := crypto.EncryptCredentialStrictForEnv("secret", "", "jwt-only", "dev"); err != nil || encDev == "" {
		t.Fatalf("dev should allow JWT fallback, got enc=%q err=%v", encDev, err)
	}
}

func TestMetricsAndReadyz(t *testing.T) {
	reg := metrics.New("test-svc")
	reg.IncCounter("sfp_orders_total", "outcome", "submitted")
	reg.IncCounter("sfp_orders_total", "outcome", "submitted")
	reg.IncCounter("sfp_orders_total", "outcome", "unknown")
	h := reg.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	req := httptest.NewRequest(http.MethodGet, "/market/symbols/AAPL/history", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	var buf bytes.Buffer
	reg.WritePrometheus(&buf)
	out := buf.String()
	if !strings.Contains(out, `http_requests_total{service="test-svc",method="GET",path="/market/symbols/:param/history",status="201"} 1`) {
		t.Fatalf("unexpected prometheus output:\n%s", out)
	}

	okRec := httptest.NewRecorder()
	metrics.ReadyzHandler("test-svc", metrics.Check{Name: "db", Fn: func(context.Context) error { return nil }})(okRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if okRec.Code != http.StatusOK {
		t.Fatalf("readyz ok code = %d", okRec.Code)
	}
	failRec := httptest.NewRecorder()
	metrics.ReadyzHandler("test-svc", metrics.Check{Name: "db", Fn: func(context.Context) error { time.Sleep(time.Millisecond); return errors.New("down") }})(failRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if failRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz fail code = %d, want 503", failRec.Code)
	}
}
