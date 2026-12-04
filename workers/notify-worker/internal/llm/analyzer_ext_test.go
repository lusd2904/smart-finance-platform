package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnalyzeAndChatRejectFinishReasonLength(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"finish_reason":"length","message":{"content":"partial output"}}]}`)
	}))
	defer srv.Close()

	c := &Client{http: srv.Client()}
	resp := c.Analyze(context.Background(), srv.URL, "k", "m", []NewsItem{{Title: "t"}}, 0.2)
	if resp.OK || !strings.Contains(resp.Error, "length") {
		t.Fatalf("expected Analyze length error, got %+v", resp)
	}
	if _, err := c.ChatCompletion(context.Background(), srv.URL, "k", "m", "sys", nil, "hi", 0.2); err == nil || !strings.Contains(err.Error(), "length") {
		t.Fatalf("expected ChatCompletion length error, got %v", err)
	}
}

func TestParseJSONRejectsMissingMarketBlocks(t *testing.T) {
	raw := `{"summary":"综述","us":{"direction":"利多","score":3,"reason":"ok"}}`
	if _, err := parseJSON(raw); err == nil {
		t.Fatal("expected parseJSON to reject missing hk/a blocks")
	}
}
