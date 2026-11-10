package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenSentimentAuth(t *testing.T) {
	t.Setenv("OPEN_SENTIMENT_TOKEN_SHA256", "")
	o := NewOpenSentiment(nil)
	rec := httptest.NewRecorder()
	o.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/sentiment/market", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured: got %d", rec.Code)
	}
	sum := sha256.Sum256([]byte("test-token"))
	t.Setenv("OPEN_SENTIMENT_TOKEN_SHA256", hex.EncodeToString(sum[:]))
	o = NewOpenSentiment(nil)
	for _, tok := range []string{"", "wrong"} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/open/sentiment/market", nil)
		if tok != "" {
			req.Header.Set("X-Sentiment-Token", tok)
		}
		o.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: got %d", tok, rec.Code)
		}
	}
	// Bearer accepted
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/open/sentiment/nope", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	o.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bearer unknown path: got %d", rec.Code)
	}
	// X-API-Token accepted
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/open/sentiment/nope", nil)
	req.Header.Set("X-API-Token", "test-token")
	o.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("x-api-token unknown path: got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	o.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/sentiment/market", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: got %d", rec.Code)
	}
}
