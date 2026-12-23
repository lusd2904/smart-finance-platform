package kline

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientGetRetryOn429And503NoRetryOn404(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		switch r.URL.Path {
		case "/flaky":
			if n == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if n == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok-body"))
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var waits int
	client := &Client{
		httpClient: srv.Client(),
		maxRetries: 2,
		retryWait:  func(time.Duration) { waits++ },
	}

	body, err := client.get(context.Background(), srv.URL+"/flaky", nil)
	if err != nil || string(body) != "ok-body" {
		t.Fatalf("expected retry recovery to return ok-body, got body=%q err=%v", string(body), err)
	}
	if hits.Load() != 3 || waits != 2 {
		t.Fatalf("expected 3 attempts and 2 waits, got hits=%d waits=%d", hits.Load(), waits)
	}

	hits.Store(0)
	waits = 0
	if _, err := client.get(context.Background(), srv.URL+"/missing", nil); err == nil {
		t.Fatal("expected 404 to return error")
	}
	if hits.Load() != 1 || waits != 0 {
		t.Fatalf("expected 404 not to retry, got hits=%d waits=%d", hits.Load(), waits)
	}

	// Canceled context must abort immediately without making HTTP requests.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	hits.Store(0)
	if _, err := client.get(canceled, srv.URL+"/flaky", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("canceled ctx must not issue HTTP request, hits=%d", hits.Load())
	}
}
