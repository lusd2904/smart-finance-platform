package heatsnap

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCallLLMWithResponsesFallback(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
			return
		}
		if r.URL.Path == "/v1/responses" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"市场情绪稳健\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":4}}}\n\n"))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLM_ALLOWED_PRIVATE_HOSTS", u.Host)

	txt, err := callLLMWith(context.Background(), &llmModel{
		BaseURL: srv.URL + "/v1",
		Key:     "k",
		Code:    "deepseek-v4.1-flash",
	}, "sys", "user", llmExtra)
	if err != nil || !strings.Contains(txt, "市场情绪稳健") {
		t.Fatalf("callLLMWith fallback failed: txt=%q err=%v", txt, err)
	}
	if len(paths) != 2 || paths[0] != "/v1/chat/completions" || paths[1] != "/v1/responses" {
		t.Fatalf("unexpected paths: %v", paths)
	}
}

func TestCallLLMNon200PreservesSanitizedTruncatedErrorBody(t *testing.T) {
	secretLeak := `{"error":{"message":"quota exceeded for Bearer secretToken999 and sk-live1234567890abcd ` + strings.Repeat("详细错误原因", 80) + `"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(secretLeak))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLM_ALLOWED_PRIVATE_HOSTS", u.Host)

	_, err = callLLMWith(context.Background(), &llmModel{
		BaseURL: srv.URL + "/v1",
		Key:     "k",
		Code:    "deepseek-v4.1-flash",
	}, "sys", "user", llmExtra)
	if err == nil {
		t.Fatal("expected error for HTTP 429")
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "llm http 429: ") {
		t.Fatalf("expected error body included after status, got %q", msg)
	}
	if strings.Contains(msg, "secretToken999") || strings.Contains(msg, "sk-live1234567890abcd") {
		t.Fatalf("credentials must be redacted from error message: %q", msg)
	}
	bodyPart := strings.TrimPrefix(msg, "llm http 429: ")
	if len(bodyPart) > 300 {
		t.Fatalf("sanitized error body exceeded 300 bytes: len=%d", len(bodyPart))
	}
}
