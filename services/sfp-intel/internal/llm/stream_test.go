package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/llmwire"
)

func TestUsageMetrics(t *testing.T) {
	m := usageMetrics(&usagePayload{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15})
	if m["inputTokens"] != 10 || m["outputTokens"] != 5 || m["totalTokens"] != 15 {
		t.Fatalf("unexpected metrics: %#v", m)
	}
}

func TestRunRegistryCancel(t *testing.T) {
	reg := NewRunRegistry()
	cancelled := false
	reg.Register("run1", func() { cancelled = true })
	if !reg.Cancel("run1") {
		t.Fatal("expected cancel ok")
	}
	if !cancelled {
		t.Fatal("cancel func not invoked")
	}
	if reg.Cancel("run1") {
		t.Fatal("second cancel should fail")
	}
}

func TestChatMessageMarshalMultimodalAndFilterInvalid(t *testing.T) {
	plain, err := json.Marshal(ChatMessage{Role: "user", Content: "你好"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plain), `"content":"你好"`) {
		t.Fatalf("expected string content for text-only msg: %s", plain)
	}

	invalidOnly, err := json.Marshal(ChatMessage{
		Role:    "user",
		Content: "看图",
		Images:  []string{"http://insecure.local/a.png", "javascript:alert(1)", "file:///etc/passwd", "  "},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(invalidOnly), `"content":"看图"`) {
		t.Fatalf("invalid image schemes must be stripped back to plain text: %s", invalidOnly)
	}

	multi, err := json.Marshal(ChatMessage{
		Role:    "user",
		Content: "分析这张K线",
		Images: []string{
			"data:image/png;base64,AAAA",
			"https://cdn.example.com/chart.png",
			"http://bad.example.com/x.png",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Role    string                   `json:"role"`
		Content []map[string]interface{} `json:"content"`
	}
	if err := json.Unmarshal(multi, &decoded); err != nil {
		t.Fatalf("multimodal content should decode as array: %v (%s)", err, multi)
	}
	if len(decoded.Content) != 3 {
		t.Fatalf("expected 1 text + 2 valid images, got %d parts: %s", len(decoded.Content), multi)
	}
	if decoded.Content[0]["type"] != "text" || decoded.Content[1]["type"] != "image_url" || decoded.Content[2]["type"] != "image_url" {
		t.Fatalf("unexpected multimodal parts: %+v", decoded.Content)
	}
}

func TestStreamSSELongLineTruncatedAndIncomplete(t *testing.T) {
	// 1. SSE line > 64KB must not fail with bufio.Scanner token too long
	longChunk := strings.Repeat("A", 90*1024)
	srvLong := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		payload, _ := json.Marshal(map[string]interface{}{
			"choices": []map[string]interface{}{{"delta": map[string]string{"content": longChunk}}},
		})
		_, _ = w.Write([]byte("data: " + string(payload) + "\n\ndata: [DONE]\n\n"))
	}))
	defer srvLong.Close()
	allowTestServer(t, srvLong)

	client := NewStreamClient(5 * time.Second)
	res, err := client.StreamChat(context.Background(), StreamRequest{
		BaseURL:  srvLong.URL,
		APIKey:   "k",
		Model:    "mock-model",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	}, "run-long", func(StreamEvent) error { return nil })
	if err != nil {
		t.Fatalf("expected >64KB SSE frame to succeed, got %v", err)
	}
	if len(res.Content) != len(longChunk) {
		t.Fatalf("expected %d bytes content, got %d", len(longChunk), len(res.Content))
	}

	// 2. Missing [DONE] must surface ErrSSETruncated
	srvTrunc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n"))
	}))
	defer srvTrunc.Close()
	allowTestServer(t, srvTrunc)
	_, err = client.StreamChat(context.Background(), StreamRequest{
		BaseURL:  srvTrunc.URL,
		APIKey:   "k",
		Model:    "mock-model",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	}, "run-trunc", func(StreamEvent) error { return nil })
	if !errors.Is(err, llmwire.ErrSSETruncated) {
		t.Fatalf("expected ErrSSETruncated, got %v", err)
	}

	// 3. finish_reason=length must surface ErrSSEIncomplete
	srvInc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"cut\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer srvInc.Close()
	allowTestServer(t, srvInc)
	_, err = client.StreamChat(context.Background(), StreamRequest{
		BaseURL:  srvInc.URL,
		APIKey:   "k",
		Model:    "mock-model",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	}, "run-inc", func(StreamEvent) error { return nil })
	if !errors.Is(err, llmwire.ErrSSEIncomplete) {
		t.Fatalf("expected ErrSSEIncomplete, got %v", err)
	}
}

func TestCircuitBreakerOpensAfterConsecutive5xx(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"upstream crash Bearer secret12345678"}`))
	}))
	defer srv.Close()
	allowTestServer(t, srv)

	client := NewStreamClient(5 * time.Second)
	req := StreamRequest{
		BaseURL:  srv.URL,
		APIKey:   "sk-supersecret123456",
		Model:    "mock-model",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
	}
	for i := 0; i < llmwire.DefaultCircuitFailureThreshold; i++ {
		_, err := client.CompleteChat(context.Background(), req)
		if err == nil {
			t.Fatalf("expected 500 error at attempt %d", i)
		}
		if strings.Contains(err.Error(), "secret12345678") {
			t.Fatalf("error body leaked bearer secret: %v", err)
		}
	}
	_, err := client.CompleteChat(context.Background(), req)
	if !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen after threshold failures, got %v", err)
	}
	if atomic.LoadInt32(&hits) != int32(llmwire.DefaultCircuitFailureThreshold) {
		t.Fatalf("expected circuit open to block extra network call, hits=%d", hits)
	}
}

func TestSanitizeUpstreamErrorRedactsSecretsAndTruncates(t *testing.T) {
	raw := "failed auth: Bearer eyJhbGciOiJIUzI1NiJ9.abcdef with sk-1234567890abcdef and api_key=my_secret_token_999\n" + strings.Repeat("x", 400)
	got := SanitizeUpstreamError(raw, 120)
	for _, leaked := range []string{"eyJhbGciOiJIUzI1NiJ9", "sk-1234567890abcdef", "my_secret_token_999", "\n"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("SanitizeUpstreamError leaked %q in %q", leaked, got)
		}
	}
	if len([]rune(got)) > 120 {
		t.Fatalf("expected truncated length <= 120, got %d", len([]rune(got)))
	}
}
