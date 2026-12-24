package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/llmwire"
)

func allowTestServer(t *testing.T, srv *httptest.Server) {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	t.Setenv("LLM_ALLOWED_PRIVATE_HOSTS", u.Host)
}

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
	allowTestServer(t, srv)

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
	allowTestServer(t, srv)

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

func TestExecuteToolCallsParallelAndOrdered(t *testing.T) {
	calls := []ToolCall{{ID: "a", Function: ToolCallFunction{Name: "slow"}}, {ID: "b", Function: ToolCallFunction{Name: "fast"}}}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	type result struct {
		values []string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		values, err := executeToolCalls(context.Background(), calls, func(ctx context.Context, name, _ string) (string, error) {
			entered <- struct{}{}
			<-release
			return name, nil
		}, nil)
		done <- result{values, err}
	}()
	<-entered
	<-entered
	close(release)
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.values[0] != "slow" || got.values[1] != "fast" {
		t.Fatalf("results not ordered: %#v", got.values)
	}
}

func TestExecuteToolCallsSerializesConcurrentEvents(t *testing.T) {
	calls := []ToolCall{{ID: "a", Function: ToolCallFunction{Name: "a"}}, {ID: "b", Function: ToolCallFunction{Name: "b"}}}
	var inEvent atomic.Int32
	_, err := executeToolCalls(context.Background(), calls, func(context.Context, string, string) (string, error) { time.Sleep(time.Millisecond); return "ok", nil }, func(_ int, _ ToolCall, _ string, _ bool) error {
		if inEvent.Add(1) != 1 {
			t.Error("event callback ran concurrently")
		}
		time.Sleep(time.Millisecond)
		inEvent.Add(-1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCompleteChatWithToolsReturnsErrorOnCanceledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"finish_reason": "tool_calls",
					"message": map[string]interface{}{
						"role":    "assistant",
						"content": "",
						"tool_calls": []map[string]interface{}{
							{
								"id":       "call_1",
								"type":     "function",
								"function": map[string]string{"name": "t1", "arguments": `{}`},
							},
							{
								"id":       "call_2",
								"type":     "function",
								"function": map[string]string{"name": "t2", "arguments": `{}`},
							},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()
	allowTestServer(t, srv)

	ctx, cancel := context.WithCancel(context.Background())
	client := NewStreamClient(5 * time.Second)
	var reported llmwire.Usage
	_, err := client.CompleteChatWithTools(ctx, StreamRequest{
		BaseURL:  srv.URL,
		APIKey:   "test-key",
		Model:    "mock-model",
		Messages: []ChatMessage{{Role: "user", Content: "test"}},
		Tools:    []ToolDef{{Type: "function", Function: ToolFunctionDef{Name: "t1"}}},
		OnUsage: func(u llmwire.Usage) {
			reported = u
		},
	}, func(_ context.Context, _ string, _ string) (string, error) {
		cancel()
		return "", context.Canceled
	}, 3)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if reported.TotalTokens <= 0 {
		t.Fatalf("expected defer OnUsage accounting even after cancel, got %+v", reported)
	}
}

func TestFinalSynthesisKeepsToolsWithNoneAndAccumulatesAllRoundUsage(t *testing.T) {
	var round int32
	var finalSawTools bool
	var finalToolChoice interface{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&round, 1)
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if n <= 2 {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"choices": []map[string]interface{}{{
					"finish_reason": "tool_calls",
					"message": map[string]interface{}{
						"role":    "assistant",
						"content": "",
						"tool_calls": []map[string]interface{}{{
							"id":   "call_" + string(rune('0'+n)),
							"type": "function",
							"function": map[string]string{
								"name":      "get_kline_indicators",
								"arguments": `{"symbol":"AAPL"}`,
							},
						}},
					},
				}},
				"usage": map[string]int{"prompt_tokens": 100 * int(n), "completion_tokens": 20 * int(n), "total_tokens": 120 * int(n)},
			})
			return
		}
		_, finalSawTools = body["tools"]
		finalToolChoice = body["tool_choice"]
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"最终流式结论\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":300,\"completion_tokens\":50,\"total_tokens\":350}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{
				"finish_reason": "stop",
				"message":       map[string]interface{}{"role": "assistant", "content": "最终非流式结论"},
			}},
			"usage": map[string]int{"prompt_tokens": 300, "completion_tokens": 50, "total_tokens": 350},
		})
	}))
	defer srv.Close()
	allowTestServer(t, srv)

	client := NewStreamClient(5 * time.Second)
	var completeUsage llmwire.Usage
	reply, err := client.CompleteChatWithTools(context.Background(), StreamRequest{
		BaseURL:  srv.URL,
		APIKey:   "k",
		Model:    "mock-model",
		Messages: []ChatMessage{{Role: "user", Content: "分析AAPL"}},
		Tools:    []ToolDef{{Type: "function", Function: ToolFunctionDef{Name: "get_kline_indicators"}}},
		OnUsage:  func(u llmwire.Usage) { completeUsage = u },
	}, func(context.Context, string, string) (string, error) {
		return `{"close":190.5}`, nil
	}, 2)
	if err != nil {
		t.Fatalf("CompleteChatWithTools failed: %v", err)
	}
	if reply != "最终非流式结论" || !finalSawTools || finalToolChoice != "none" {
		t.Fatalf("unexpected complete final synthesis: reply=%q sawTools=%v toolChoice=%v", reply, finalSawTools, finalToolChoice)
	}
	// Round 1 (100+20=120) + Round 2 (200+40=240) + Final (300+50=350) = 710
	if completeUsage.PromptTokens != 600 || completeUsage.CompletionTokens != 110 || completeUsage.TotalTokens != 710 {
		t.Fatalf("expected cumulative usage 600/110/710, got %+v", completeUsage)
	}

	// Verify StreamChatWithTools as well
	atomic.StoreInt32(&round, 0)
	finalSawTools = false
	finalToolChoice = nil
	var streamUsage llmwire.Usage
	res, serr := client.StreamChatWithTools(context.Background(), StreamRequest{
		BaseURL:  srv.URL,
		APIKey:   "k",
		Model:    "mock-model",
		Messages: []ChatMessage{{Role: "user", Content: "分析AAPL"}},
		Tools:    []ToolDef{{Type: "function", Function: ToolFunctionDef{Name: "get_kline_indicators"}}},
		OnUsage:  func(u llmwire.Usage) { streamUsage = u },
	}, "run-synth", func(context.Context, string, string) (string, error) {
		return `{"close":190.5}`, nil
	}, 2, func(StreamEvent) error { return nil })
	if serr != nil {
		t.Fatalf("StreamChatWithTools failed: %v", serr)
	}
	if res.Content != "最终流式结论" || !finalSawTools || finalToolChoice != "none" {
		t.Fatalf("unexpected stream final synthesis: res=%+v sawTools=%v toolChoice=%v", res, finalSawTools, finalToolChoice)
	}
	if streamUsage.TotalTokens != 710 || res.Metrics["totalTokens"] != 710 {
		t.Fatalf("expected cumulative stream usage 710, got usage=%+v metrics=%+v", streamUsage, res.Metrics)
	}
}

func TestFinalSynthesisFlattensWhenToolChoiceNoneUnsupported(t *testing.T) {
	var callNum int32
	var sawFlattened bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&callNum, 1)
		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"choices": []map[string]interface{}{{
					"finish_reason": "tool_calls",
					"message": map[string]interface{}{
						"role": "assistant",
						"tool_calls": []map[string]interface{}{{
							"id":       "call_1",
							"type":     "function",
							"function": map[string]string{"name": "get_financials", "arguments": `{}`},
						}},
					},
				}},
			})
			return
		}
		if body["tool_choice"] == "none" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"tool_choice none is not supported"}}`))
			return
		}
		if _, hasTools := body["tools"]; !hasTools {
			rawMsgs, _ := json.Marshal(body["messages"])
			if strings.Contains(string(rawMsgs), "REV_100B") && !strings.Contains(string(rawMsgs), `"role":"tool"`) {
				sawFlattened = true
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{
				"finish_reason": "stop",
				"message":       map[string]interface{}{"role": "assistant", "content": "扁平化回退成功"},
			}},
		})
	}))
	defer srv.Close()
	allowTestServer(t, srv)

	client := NewStreamClient(5 * time.Second)
	reply, err := client.CompleteChatWithTools(context.Background(), StreamRequest{
		BaseURL:  srv.URL,
		APIKey:   "k",
		Model:    "quirky-model",
		Messages: []ChatMessage{{Role: "user", Content: "查财报"}},
		Tools:    []ToolDef{{Type: "function", Function: ToolFunctionDef{Name: "get_financials"}}},
	}, func(context.Context, string, string) (string, error) {
		return `{"rev":"REV_100B"}`, nil
	}, 1)
	if err != nil {
		t.Fatalf("expected flattened fallback success, got err=%v", err)
	}
	if !sawFlattened || reply != "扁平化回退成功" {
		t.Fatalf("expected flattened synthesis, sawFlattened=%v reply=%q", sawFlattened, reply)
	}
}

func TestEnsureUniqueToolCallIDs(t *testing.T) {
	calls := []ToolCall{
		{ID: "", Function: ToolCallFunction{Name: "get_market_heat_and_anomalies"}},
		{ID: "dup_id", Function: ToolCallFunction{Name: "get_market_heat_and_anomalies"}},
		{ID: "dup_id", Function: ToolCallFunction{Name: "get_market_heat_and_anomalies"}},
	}
	got := ensureUniqueToolCallIDs(calls, 0)
	seen := map[string]bool{}
	for i, tc := range got {
		if tc.ID == "" {
			t.Fatalf("call[%d] has empty ID", i)
		}
		if seen[tc.ID] {
			t.Fatalf("duplicate toolCallId generated: %q", tc.ID)
		}
		seen[tc.ID] = true
	}
}

func TestStreamChatWithToolsUniqueToolCallIDsAndTrueStreamingWithReasoning(t *testing.T) {
	var roundNum int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&roundNum, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// Stream reasoning + two parallel same-name tool calls in round 1 (one without upstream ID).
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"先查三地热度。\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_cn\",\"type\":\"function\",\"function\":{\"name\":\"get_market_heat_and_anomalies\",\"arguments\":\"{\\\"market\\\":\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"CN\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"type\":\"function\",\"function\":{\"name\":\"get_market_heat_and_anomalies\",\"arguments\":\"{\\\"market\\\":\\\"US\\\"}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":30,\"total_tokens\":130}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		// Round 2 (before maxRounds=3) streams incremental reasoning AND multiple content chunks!
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"汇总CN与US数据，\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"形成最终结论。\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"A股热度\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"稳健，\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"美股偏强。\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":200,\"completion_tokens\":60,\"total_tokens\":260}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()
	allowTestServer(t, srv)

	client := NewStreamClient(5 * time.Second)
	var events []StreamEvent
	res, err := client.StreamChatWithTools(context.Background(), StreamRequest{
		BaseURL:   srv.URL,
		APIKey:    "k",
		Model:     "deepseek-v4.1-flash",
		Reasoning: true,
		Messages:  []ChatMessage{{Role: "user", Content: "概括三地市场热度"}},
		Tools:     []ToolDef{{Type: "function", Function: ToolFunctionDef{Name: "get_market_heat_and_anomalies"}}},
	}, "run-stream-tools", func(_ context.Context, _ string, args string) (string, error) {
		return `{"args":` + args + `}`, nil
	}, 3, func(ev StreamEvent) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamChatWithTools failed: %v", err)
	}
	if res.Content != "A股热度稳健，美股偏强。" {
		t.Fatalf("unexpected content: %q", res.Content)
	}
	if !strings.Contains(res.Reasoning, "先查三地热度。") || !strings.Contains(res.Reasoning, "汇总CN与US数据，形成最终结论。") {
		t.Fatalf("expected reasoning preserved across rounds, got %q", res.Reasoning)
	}
	if res.Metrics["totalTokens"] != 390 {
		t.Fatalf("expected aggregated totalTokens=390, got %+v", res.Metrics)
	}

	var runInfoCount, reasoningChunks, contentChunks, metricsCount int
	runningIDs := map[string]bool{}
	doneIDs := map[string]bool{}
	for _, ev := range events {
		switch ev.Type {
		case "run_info":
			runInfoCount++
		case "reasoning":
			reasoningChunks++
		case "content":
			contentChunks++
		case "metrics":
			metricsCount++
		case "tool_call":
			id, _ := ev.Meta["toolCallId"].(string)
			if id == "" || ev.ToolCallID != id {
				t.Fatalf("tool_call missing matching toolCallId: ev=%+v", ev)
			}
			if ev.Meta["status"] == "running" {
				runningIDs[id] = true
			} else if ev.Meta["status"] == "done" {
				doneIDs[id] = true
			}
		}
	}
	if runInfoCount != 1 || metricsCount != 1 {
		t.Fatalf("expected run_info=1 metrics=1, got %d/%d", runInfoCount, metricsCount)
	}
	if reasoningChunks < 3 {
		t.Fatalf("expected incremental reasoning chunks >= 3, got %d", reasoningChunks)
	}
	if contentChunks != 3 {
		t.Fatalf("expected 3 true streaming content chunks (no single-chunk buffering), got %d", contentChunks)
	}
	if len(runningIDs) != 2 || len(doneIDs) != 2 {
		t.Fatalf("expected 2 distinct toolCallIds for same-name parallel calls, running=%v done=%v", runningIDs, doneIDs)
	}
}
