package httpx

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLimitRequestBody(t *testing.T) {
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				http.Error(w, "too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})

	h := LimitRequestBody(16, map[string]int64{
		"/upload": 64,
	}, echo)

	// Within default limit
	req := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader("hello"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("small body expected 200, got %d (%q)", rec.Code, rec.Body.String())
	}

	// Declared Content-Length over default limit is rejected before reaching handler
	req = httptest.NewRequest(http.MethodPost, "/api/test", bytes.NewReader(make([]byte, 32)))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized default route expected 413, got %d", rec.Code)
	}

	// Chunked (-1 ContentLength) over limit hits MaxBytesReader
	req = httptest.NewRequest(http.MethodPost, "/api/test", bytes.NewReader(make([]byte, 32)))
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized chunked body expected 413, got %d", rec.Code)
	}

	// Route override allows larger body up to its override ceiling
	req = httptest.NewRequest(http.MethodPost, "/upload/file", bytes.NewReader(make([]byte, 32)))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("override route 32B expected 200, got %d", rec.Code)
	}

	// WebSocket upgrade bypasses body wrapper ONLY on GET /ws/* with Connection: Upgrade
	req = httptest.NewRequest(http.MethodGet, "/ws/jobs", bytes.NewReader(make([]byte, 32)))
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("websocket upgrade should bypass body limit, got %d", rec.Code)
	}

	// Spoofed Upgrade header on POST or non-ws routes must NOT bypass body limit
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/test"},
		{http.MethodPost, "/ws/jobs"},
		{http.MethodGet, "/api/test"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, bytes.NewReader(make([]byte, 32)))
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Connection", "Upgrade")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s %s with spoofed Upgrade header must get 413, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestNewLLMHTTPClient(t *testing.T) {
	c := NewLLMHTTPClient(45 * time.Second)
	if c == nil || c == http.DefaultClient {
		t.Fatal("must return dedicated http.Client instance")
	}
	if c.Timeout != 45*time.Second {
		t.Fatalf("expected Timeout 45s, got %s", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatal("expected explicit *http.Transport")
	}
	if tr.TLSHandshakeTimeout != 10*time.Second || tr.ResponseHeaderTimeout != 45*time.Second {
		t.Fatalf("unexpected transport timeouts: tls=%s header=%s", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
	}
}
