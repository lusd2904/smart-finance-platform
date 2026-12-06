package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompleteChatWithToolsMultiRoundAndFallback(t *testing.T) {
	var callNum int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&callNum, 1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"finish_reason": "tool_calls",
						"message": map[string]interface{}{
							"role":    "assistant",
							"content": "",
							"tool_calls": []map[string]interface{}{
								{
									"id":   "call_1",
									"type": "function",
									"function": map[string]string{
										"name":      "get_kline_indicators",
										"arguments": `{"symbol":"AAPL","market":"US"}`,
									},
								},
							},
						},
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"finish_reason": "stop",
					"message": map[string]interface{}{
						"role":    "assistant",
						"content": "AAPL RSI=58 处于强势震荡区间",
					},
				},
			},
		})
	}))
	defer srv.Close()

	client := NewStreamClient(5 * time.Second)
	var toolCalled bool
	reply, err := client.CompleteChatWithTools(context.Background(), StreamRequest{
		BaseURL: srv.URL,
		APIKey:  "test-key",
		Model:   "mock-model",
		Messages: []ChatMessage{
			{Role: "user", Content: "分析AAPL"},
		},
		Tools: []ToolDef{{Type: "function", Function: ToolFunctionDef{Name: "get_kline_indicators"}}},
	}, func(_ context.Context, name, _ string) (string, error) {
		toolCalled = name == "get_kline_indicators"
		return `{"rsi14":58.2}`, nil
	}, 3)
	if err != nil {
		t.Fatalf("CompleteChatWithTools err: %v", err)
	}
	if !toolCalled || !strings.Contains(reply, "RSI=58") {
		t.Fatalf("expected toolCalled=true and reply containing RSI=58, got called=%v reply=%q", toolCalled, reply)
	}
}

func TestToolsUnsupportedAutoFallback(t *testing.T) {
	var seenWithTools, seenWithoutTools int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, hasTools := body["tools"]; hasTools {
			atomic.AddInt32(&seenWithTools, 1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"tools parameter is unsupported on this model"}}`))
			return
		}
		atomic.AddInt32(&seenWithoutTools, 1)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"回退流式结果\"}}]}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"回退纯文本结果"}}]}`))
	}))
	defer srv.Close()

	client := NewStreamClient(5 * time.Second)
	req := StreamRequest{
		BaseURL:  srv.URL,
		APIKey:   "k",
		Model:    "legacy-model",
		Messages: []ChatMessage{{Role: "user", Content: "hello"}},
		Tools:    []ToolDef{{Type: "function", Function: ToolFunctionDef{Name: "get_financials"}}},
	}

	reply, err := client.CompleteChatWithTools(context.Background(), req, func(context.Context, string, string) (string, error) {
		return "{}", nil
	}, 3)
	if err != nil || reply != "回退纯文本结果" {
		t.Fatalf("expected Complete fallback success, got reply=%q err=%v", reply, err)
	}

	var events []StreamEvent
	sres, serr := client.StreamChatWithTools(context.Background(), req, "run-1", func(context.Context, string, string) (string, error) {
		return "{}", nil
	}, 3, func(ev StreamEvent) error {
		events = append(events, ev)
		return nil
	})
	if serr != nil || sres == nil || sres.Content != "回退流式结果" {
		t.Fatalf("expected Stream fallback success, got res=%+v err=%v", sres, serr)
	}
	if atomic.LoadInt32(&seenWithTools) != 2 || atomic.LoadInt32(&seenWithoutTools) != 2 {
		t.Fatalf("unexpected call counts withTools=%d withoutTools=%d", seenWithTools, seenWithoutTools)
	}
}
