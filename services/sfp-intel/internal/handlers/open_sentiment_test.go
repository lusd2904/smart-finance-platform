package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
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
	// Bearer, X-API-Token, X-Sentiment-Token all accepted
	for _, hdr := range []struct {
		k string
		v string
	}{
		{"X-Sentiment-Token", "test-token"},
		{"X-API-Token", "test-token"},
		{"Authorization", "Bearer test-token"},
		{"Authorization", "bearer test-token"},
	} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/open/sentiment/nope", nil)
		req.Header.Set(hdr.k, hdr.v)
		o.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s=%q unknown path: got %d", hdr.k, hdr.v, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "analysis") {
			t.Fatalf("expected 404 body to mention /analysis route, got %s", rec.Body.String())
		}
	}
	rec = httptest.NewRecorder()
	o.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/sentiment/market", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: got %d", rec.Code)
	}
}

func TestOpenSentimentParamHelpers(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/open/sentiment/news?skip_analysis=1", nil)
	if v := parseSkipFilter(req); v == nil || *v != 1 {
		t.Fatalf("skip_analysis=1 -> %v", v)
	}
	for _, tp := range []string{"brief", "morning", "zaobao", "早报"} {
		r := httptest.NewRequest(http.MethodGet, "/open/sentiment/news?type="+tp, nil)
		if v := parseSkipFilter(r); v == nil || *v != 1 {
			t.Fatalf("type=%s -> %v", tp, v)
		}
	}
	for _, tp := range []string{"single", "news", "单条"} {
		r := httptest.NewRequest(http.MethodGet, "/open/sentiment/news?type="+tp, nil)
		if v := parseSkipFilter(r); v == nil || *v != 0 {
			t.Fatalf("type=%s -> %v", tp, v)
		}
	}
	if v := parseSkipFilter(httptest.NewRequest(http.MethodGet, "/open/sentiment/news?type=other", nil)); v != nil {
		t.Fatalf("invalid type should return nil, got %v", *v)
	}

	rTime := httptest.NewRequest(http.MethodGet, "/open/sentiment/news?start=2026-11-20+09:30:00", nil)
	ts := parseTimeParam(rTime, "start")
	if ts.IsZero() || ts.UTC().Hour() != 1 || ts.Minute() != 30 {
		t.Fatalf("unexpected CST->UTC parsed time: %v", ts.UTC())
	}
	rDate := httptest.NewRequest(http.MethodGet, "/open/sentiment/analysis?updated_since=2026-11-20", nil)
	td := parseTimeParam(rDate, "updated_since")
	if td.IsZero() || td.Format("2006-01-02") != "2026-11-20" {
		t.Fatalf("unexpected date parse: %v", td)
	}
}

func TestOpenSentimentRateLimitAndCacheHitOrder(t *testing.T) {
	sum := sha256.Sum256([]byte("rate-tok"))
	t.Setenv("OPEN_SENTIMENT_TOKEN_SHA256", hex.EncodeToString(sum[:]))
	t.Setenv("OPEN_SENTIMENT_RATE_PER_MIN", "2")
	o := NewOpenSentiment(nil)

	// Pre-populate cache entry for /open/sentiment/market?
	o.mu.Lock()
	o.cache["/open/sentiment/market?"] = cacheEntry{
		body: []byte(`{"code":200,"data":{"cached":true}}`),
		exp:  time.Now().Add(time.Minute),
	}
	o.mu.Unlock()

	// Cache hits must NOT consume rate limit quota even beyond o.rate (2).
	for i := 0; i < 5; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/open/sentiment/market", nil)
		req.Header.Set("X-Sentiment-Token", "rate-tok")
		o.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Cache") != "HIT" {
			t.Fatalf("cached request %d expected 200 HIT, got %d X-Cache=%q", i, rec.Code, rec.Header().Get("X-Cache"))
		}
	}

	// Uncached requests consume quota (first 2 hit switch -> 404 on /nope, 3rd triggers 429).
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/open/sentiment/nope?i=%d", i), nil)
		req.Header.Set("X-Sentiment-Token", "rate-tok")
		o.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("uncached req %d expected 404, got %d", i, rec.Code)
		}
	}
	rec429 := httptest.NewRecorder()
	req429 := httptest.NewRequest(http.MethodGet, "/open/sentiment/nope?i=3", nil)
	req429.Header.Set("X-Sentiment-Token", "rate-tok")
	o.ServeHTTP(rec429, req429)
	if rec429.Code != http.StatusTooManyRequests || rec429.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After, got %d Retry-After=%q", rec429.Code, rec429.Header().Get("Retry-After"))
	}

	// Even when rate-limited on misses, cached responses still serve cleanly.
	recHit := httptest.NewRecorder()
	reqHit := httptest.NewRequest(http.MethodGet, "/open/sentiment/market", nil)
	reqHit.Header.Set("X-Sentiment-Token", "rate-tok")
	o.ServeHTTP(recHit, reqHit)
	if recHit.Code != http.StatusOK || recHit.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("expected cached hit while miss-limited, got %d", recHit.Code)
	}
}

func TestOpenSentimentCacheEvictionKeepsWarmEntries(t *testing.T) {
	o := NewOpenSentiment(nil)
	now := time.Now()

	// Insert 100 expired + 450 active entries (550 >= 500).
	for i := 0; i < 100; i++ {
		o.cache[fmt.Sprintf("exp-%d", i)] = cacheEntry{exp: now.Add(-time.Second)}
	}
	for i := 0; i < 450; i++ {
		o.cache[fmt.Sprintf("live-%d", i)] = cacheEntry{exp: now.Add(time.Duration(i+1) * time.Second)}
	}
	o.mu.Lock()
	o.evictCacheLocked(now)
	o.mu.Unlock()
	if len(o.cache) != 450 {
		t.Fatalf("expected only expired entries evicted when remaining < 500, got %d", len(o.cache))
	}

	// Fill up to 500 active entries and verify only oldest 25% (125) are evicted.
	for i := 450; i < 500; i++ {
		o.cache[fmt.Sprintf("live-%d", i)] = cacheEntry{exp: now.Add(time.Duration(i+1) * time.Second)}
	}
	o.mu.Lock()
	o.evictCacheLocked(now)
	o.mu.Unlock()
	if len(o.cache) != 375 {
		t.Fatalf("expected 375 entries remaining after 25%% eviction, got %d", len(o.cache))
	}
	if _, ok := o.cache["live-0"]; ok {
		t.Fatal("expected oldest entry live-0 to be evicted")
	}
	if _, ok := o.cache["live-499"]; !ok {
		t.Fatal("expected newest entry live-499 to be retained")
	}
}

func TestOpenSentimentConcurrentNoRace(t *testing.T) {
	sum := sha256.Sum256([]byte("race-tok"))
	t.Setenv("OPEN_SENTIMENT_TOKEN_SHA256", hex.EncodeToString(sum[:]))
	t.Setenv("OPEN_SENTIMENT_RATE_PER_MIN", "3")
	o := NewOpenSentiment(nil)

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/open/sentiment/nope?g=%d", id), nil)
				req.Header.Set("X-Sentiment-Token", "race-tok")
				o.ServeHTTP(rec, req)
			}
		}(g)
	}
	wg.Wait()
}

func TestCanonicalQueryWhitelistsParameters(t *testing.T) {
	reqMarket := httptest.NewRequest(http.MethodGet, "/open/sentiment/market?evil=1&page=2", nil)
	if got := canonicalQuery("/open/sentiment/market", reqMarket); got != "" {
		t.Fatalf("market should ignore query params, got %q", got)
	}
	reqSym := httptest.NewRequest(http.MethodGet, "/open/sentiment/symbols?junk=99&symbols=AAPL&limit=10", nil)
	if got := canonicalQuery("/open/sentiment/symbols", reqSym); got != "limit=10&symbols=AAPL&" {
		t.Fatalf("expected whitelisted symbols query, got %q", got)
	}
}
