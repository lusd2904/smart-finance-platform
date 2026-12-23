package llmwire

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestURLHelpers(t *testing.T) {
	if !IsResponsesURL("https://example.com/v1/responses/") {
		t.Fatal("expected IsResponsesURL true")
	}
	if IsResponsesURL("https://example.com/v1") {
		t.Fatal("expected IsResponsesURL false")
	}
	if got := ChatCompletionsURL("https://example.com/v1"); got != "https://example.com/v1/chat/completions" {
		t.Fatalf("unexpected chat url: %s", got)
	}
	if got := ChatCompletionsURL("https://example.com/v1/responses/"); got != "https://example.com/v1/chat/completions" {
		t.Fatalf("unexpected chat url from responses: %s", got)
	}
	if got := ResponsesURL("https://example.com/v1/chat/completions"); got != "https://example.com/v1/responses" {
		t.Fatalf("unexpected responses url from chat: %s", got)
	}
	if got := ResponsesURL("https://example.com/v1/"); got != "https://example.com/v1/responses" {
		t.Fatalf("unexpected responses url: %s", got)
	}
}

func TestShouldFallbackToResponses(t *testing.T) {
	if !ShouldFallbackToResponses(404, "not found") {
		t.Fatal("404 should fallback")
	}
	if !ShouldFallbackToResponses(405, "") {
		t.Fatal("405 should fallback")
	}
	if !ShouldFallbackToResponses(400, "Please use /v1/responses endpoint") {
		t.Fatal("400 responses hint should fallback")
	}
	if ShouldFallbackToResponses(400, "invalid api key") {
		t.Fatal("unrelated 400 must not fallback")
	}
	if ShouldFallbackToResponses(400, "tools is not supported") {
		t.Fatal("tools-unsupported 400 must not fallback to responses")
	}
	if ShouldFallbackToResponses(429, "rate limit") {
		t.Fatal("429 must not fallback")
	}
}

func TestBuildResponsesPayloadAndTools(t *testing.T) {
	temp := 0.2
	msgs := []map[string]interface{}{
		{"role": "system", "content": "You are concise."},
		{"role": "user", "content": "Check AAPL"},
		{
			"role": "assistant",
			"tool_calls": []ToolCall{
				{ID: "call_1", Type: "function", Function: ToolFunction{Name: "get_quote", Arguments: `{"symbol":"AAPL"}`}},
			},
		},
		{"role": "tool", "tool_call_id": "call_1", "content": `{"price":200}`},
	}
	tools := []map[string]interface{}{
		{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "get_quote",
				"description": "quote",
				"parameters":  map[string]interface{}{"type": "object"},
			},
		},
	}
	p := BuildResponsesPayload("gpt-6.2-sol", msgs, &temp, 256, true, tools, nil)
	if p["instructions"] != "You are concise." {
		t.Fatalf("unexpected instructions: %v", p["instructions"])
	}
	if p["max_output_tokens"] != 256 || p["stream"] != true || p["temperature"] != temp {
		t.Fatalf("unexpected params: %v", p)
	}
	inp, ok := p["input"].([]interface{})
	if !ok || len(inp) != 3 {
		t.Fatalf("unexpected input: %#v", p["input"])
	}
	convTools, ok := p["tools"].([]map[string]interface{})
	if !ok || len(convTools) != 1 || convTools[0]["name"] != "get_quote" {
		t.Fatalf("unexpected tools: %#v", p["tools"])
	}
}

func TestDecodeNonStreamResponsesAndChat(t *testing.T) {
	chatRaw := []byte(`{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`)
	env, err := DecodeNonStreamEnvelope(chatRaw)
	if err != nil || env.Content != "OK" || env.FinishReason != "stop" || env.Usage == nil || env.Usage.TotalTokens != 12 {
		t.Fatalf("chat decode failed: env=%+v err=%v", env, err)
	}

	respRaw := []byte(`{"object":"response","status":"completed","output":[{"type":"reasoning","summary":[{"text":"hmm"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"DONE"}]},{"type":"function_call","call_id":"c1","name":"foo","arguments":"{}"}],"usage":{"input_tokens":5,"output_tokens":7,"total_tokens":12}}`)
	env, err = DecodeNonStreamEnvelope(respRaw)
	if err != nil {
		t.Fatalf("responses decode failed: %v", err)
	}
	if env.Content != "DONE" || env.Reasoning != "hmm" || len(env.ToolCalls) != 1 || env.ToolCalls[0].ID != "c1" || env.FinishReason != "tool_calls" {
		t.Fatalf("unexpected responses env: %+v", env)
	}

	incRaw := []byte(`{"object":"response","status":"incomplete","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"half"}]}]}`)
	env, err = DecodeNonStreamEnvelope(incRaw)
	if err != nil || env.FinishReason != "length" {
		t.Fatalf("expected length finish reason, got env=%+v err=%v", env, err)
	}
}

func TestParseResponsesSSELine(t *testing.T) {
	if d, ok := ParseResponsesSSELine(`{"type":"response.output_text.delta","delta":"hi"}`); !ok || d.Content != "hi" {
		t.Fatalf("delta failed: %+v ok=%v", d, ok)
	}
	if d, ok := ParseResponsesSSELine(`{"type":"response.reasoning_summary_text.delta","delta":"think"}`); !ok || d.Reasoning != "think" {
		t.Fatalf("reasoning delta failed: %+v ok=%v", d, ok)
	}
	if d, ok := ParseResponsesSSELine(`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":3,"output_tokens":4}}}`); !ok || !d.Done || d.Usage == nil || d.Usage.TotalTokens != 7 {
		t.Fatalf("completed failed: %+v ok=%v", d, ok)
	}
	if d, ok := ParseResponsesSSELine(`{"type":"response.failed","response":{"error":{"message":"boom"}}}`); !ok || d.Error != "boom" || !d.Done {
		t.Fatalf("failed event failed: %+v ok=%v", d, ok)
	}
	if d, ok := ParseResponsesSSELine(`[DONE]`); !ok || !d.Done {
		t.Fatalf("[DONE] failed: %+v ok=%v", d, ok)
	}
	if d, ok := ParseResponsesSSELine(`{"type":"response.output_text.done","text":"full fallback"}`); !ok || d.FullText != "full fallback" || d.Content != "" {
		t.Fatalf("output_text.done failed: %+v ok=%v", d, ok)
	}
	if d, ok := ParseResponsesSSELine(`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`); !ok || !d.Done || !d.Incomplete || d.FinishReason != "length" {
		t.Fatalf("incomplete event failed: %+v ok=%v", d, ok)
	}
	if d, ok := ParseResponsesSSELine(`{"type":"response.completed","response":{"status":"incomplete","output_text":"partial"}}`); !ok || !d.Done || !d.Incomplete || d.FinishReason != "length" || d.FullText != "partial" {
		t.Fatalf("completed-with-incomplete status failed: %+v ok=%v", d, ok)
	}
}

func TestShouldFallbackToResponsesNarrowed(t *testing.T) {
	shouldFallback := []struct {
		code int
		body string
	}{
		{404, "not found"},
		{404, "404 page not found"},
		{405, ""},
		{501, "not implemented"},
		{400, "This model is only supported in v1/responses and not in v1/chat/completions."},
		{400, "chat/completions is not supported for this model"},
		{400, "unknown url /v1/chat/completions"},
		{422, "unsupported endpoint"},
		{422, "Please use the responses API"},
	}
	for _, tc := range shouldFallback {
		if !ShouldFallbackToResponses(tc.code, tc.body) {
			t.Errorf("ShouldFallbackToResponses(%d, %q) = false, want true", tc.code, tc.body)
		}
	}

	mustNotFallback := []struct {
		code int
		body string
	}{
		{401, "invalid api key"},
		{403, "forbidden"},
		{429, "rate limit exceeded"},
		{500, "internal server error"},
		{502, "bad gateway"},
		{404, `{"error":{"code":"model_not_found","message":"The model 'gpt-nope' does not exist"}}`},
		{400, "invalid api key"},
		{400, "tools is not supported"},
		{400, "Unsupported parameter: 'temperature' is not supported with this model"},
		{400, "max_tokens is unsupported, use max_completion_tokens"},
		{400, "model gpt-missing not found"},
		{400, "response_format json_schema is not supported"},
		{400, "context_length_exceeded: maximum context length"},
		{422, "field required: messages"},
		{422, "parameter top_p is not supported"},
	}
	for _, tc := range mustNotFallback {
		if ShouldFallbackToResponses(tc.code, tc.body) {
			t.Errorf("ShouldFallbackToResponses(%d, %q) = true, want false", tc.code, tc.body)
		}
	}
}

func TestBuildResponsesPayloadExtraBodyToolChoiceAndReasoning(t *testing.T) {
	temp := 0.3
	msgs := []map[string]interface{}{
		{"role": "system", "content": "sys"},
		{"role": "user", "content": "hi"},
	}

	// 1. Safe extra_body passthrough + blocking unsafe overrides + tool_choice:"none" without tools.
	extra := map[string]interface{}{
		"reasoning":            map[string]interface{}{"effort": "medium"},
		"thinking":             map[string]interface{}{"type": "disabled"},
		"enable_thinking":      false,
		"chat_template_kwargs": map[string]interface{}{"enable_thinking": false},
		"model":                "hijacked-model",
		"input":                "hijacked-input",
		"authorization":        "Bearer leaked",
		"unknown_unsafe":       true,
	}
	p := BuildResponsesPayload("deepseek-v3", msgs, &temp, 512, true, nil, "none", extra)
	if p["model"] != "deepseek-v3" {
		t.Fatalf("extra_body must not overwrite model, got %v", p["model"])
	}
	if _, leaked := p["authorization"]; leaked {
		t.Fatal("unsafe key authorization must not pass through")
	}
	if _, leaked := p["unknown_unsafe"]; leaked {
		t.Fatal("unknown key must not pass through")
	}
	if p["tool_choice"] != "none" {
		t.Fatalf("tool_choice=none must be preserved even without tools, got %v", p["tool_choice"])
	}
	if p["enable_thinking"] != false {
		t.Fatalf("enable_thinking not passed through: %v", p["enable_thinking"])
	}
	if th, ok := p["thinking"].(map[string]interface{}); !ok || th["type"] != "disabled" {
		t.Fatalf("thinking not passed through: %#v", p["thinking"])
	}
	if r, ok := p["reasoning"].(map[string]interface{}); !ok || r["effort"] != "medium" {
		t.Fatalf("reasoning not passed through: %#v", p["reasoning"])
	}

	// 2. Reasoning model omits temperature/top_p and translates reasoning_effort -> reasoning.effort.
	rp := BuildResponsesPayload("openai/o3-mini", msgs, &temp, 1024, false, nil, nil, map[string]interface{}{
		"reasoning_effort": "high",
		"top_p":            0.9,
	})
	if _, hasTemp := rp["temperature"]; hasTemp {
		t.Fatalf("reasoning model must omit temperature, got %v", rp["temperature"])
	}
	if _, hasTopP := rp["top_p"]; hasTopP {
		t.Fatalf("reasoning model must omit top_p, got %v", rp["top_p"])
	}
	if r, ok := rp["reasoning"].(map[string]interface{}); !ok || r["effort"] != "high" {
		t.Fatalf("reasoning_effort must map to reasoning.effort, got %#v", rp["reasoning"])
	}
}

func TestReadSSEFramesMultilineLargeAndErrors(t *testing.T) {
	// 1. Multi-line data + event + id + >64KB payload (128KB).
	largeVal := strings.Repeat("A", 128*1024)
	stream := ": keepalive comment\n\n" +
		"event: custom.event\n" +
		"id: evt-1\n" +
		"data: line1\n" +
		"data: line2\n\n" +
		"event: big\n" +
		"data: {\"payload\":\"" + largeVal + "\"}\n\n" +
		"data: [DONE]\n\n"

	var frames []SSEFrame
	sawDone, err := ReadSSEFrames(context.Background(), strings.NewReader(stream), func(f SSEFrame) error {
		frames = append(frames, f)
		return nil
	})
	if err != nil || !sawDone {
		t.Fatalf("ReadSSEFrames failed: sawDone=%v err=%v", sawDone, err)
	}
	if len(frames) != 2 {
		t.Fatalf("expected 2 frames, got %d", len(frames))
	}
	if frames[0].Event != "custom.event" || frames[0].ID != "evt-1" || frames[0].Data != "line1\nline2" {
		t.Fatalf("unexpected multiline frame: %+v", frames[0])
	}
	if len(frames[1].Data) < 128*1024 || !strings.Contains(frames[1].Data, largeVal) {
		t.Fatalf("128KB SSE line was truncated: len=%d", len(frames[1].Data))
	}

	// 2. Premature EOF without [DONE] -> sawDone=false, ErrSSETruncated.
	truncated := "data: {\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n"
	sawDone, err = ReadSSEFrames(context.Background(), strings.NewReader(truncated), func(SSEFrame) error { return nil })
	if sawDone || !errors.Is(err, ErrSSETruncated) {
		t.Fatalf("expected ErrSSETruncated, got sawDone=%v err=%v", sawDone, err)
	}

	// 3. Chat Completions finish_reason=length -> ErrSSEIncomplete.
	lenStream := "data: {\"choices\":[{\"delta\":{\"content\":\"cut\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"
	sawDone, err = ReadSSEFrames(context.Background(), strings.NewReader(lenStream), func(SSEFrame) error { return nil })
	if !sawDone || !errors.Is(err, ErrSSEIncomplete) {
		t.Fatalf("expected sawDone=true ErrSSEIncomplete, got sawDone=%v err=%v", sawDone, err)
	}

	// 4. ReadResponsesSSE fallback via response.output_text.done when no deltas arrive.
	doneOnly := "event: response.output_text.done\n" +
		"data: {\"type\":\"response.output_text.done\",\"text\":\"兜底完整回答\"}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n"
	var emitted strings.Builder
	env, sawDone, err := ReadResponsesSSE(context.Background(), strings.NewReader(doneOnly), func(d SSEDelta) error {
		emitted.WriteString(d.Content)
		return nil
	})
	if err != nil || !sawDone || env.Content != "兜底完整回答" || emitted.String() != "兜底完整回答" || env.Usage == nil || env.Usage.TotalTokens != 15 {
		t.Fatalf("ReadResponsesSSE fallback failed: env=%+v emitted=%q sawDone=%v err=%v", env, emitted.String(), sawDone, err)
	}

	// 5. ReadResponsesSSE with BOTH deltas and response.output_text.done must NOT duplicate text.
	both := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Hel\"}\n\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"lo\"}\n\n" +
		"data: {\"type\":\"response.output_text.done\",\"text\":\"Hello\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"
	env, sawDone, err = ReadResponsesSSE(context.Background(), strings.NewReader(both), nil)
	if err != nil || !sawDone || env.Content != "Hello" {
		t.Fatalf("ReadResponsesSSE must not duplicate text, got env=%+v sawDone=%v err=%v", env, sawDone, err)
	}

	// 6. ReadResponsesSSE with response.incomplete reports ErrSSEIncomplete + FinishReason=length.
	incStream := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n" +
		"data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\"}}\n\n"
	env, sawDone, err = ReadResponsesSSE(context.Background(), strings.NewReader(incStream), nil)
	if !sawDone || !errors.Is(err, ErrSSEIncomplete) || env.FinishReason != "length" || env.Content != "partial" {
		t.Fatalf("ReadResponsesSSE incomplete mismatch: env=%+v sawDone=%v err=%v", env, sawDone, err)
	}
}

func TestCircuitBreakerLifecycleAndConcurrency(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cb := NewCircuitBreaker(0, 0) // defaults: 5 failures, 60s open
	cb.nowFn = func() time.Time { return now }

	// 4 failures keep breaker closed; success resets counter.
	for i := 0; i < 4; i++ {
		if !cb.Allow() {
			t.Fatalf("failure %d should remain closed", i)
		}
		cb.RecordFailure()
	}
	if cb.State() != CircuitClosed {
		t.Fatalf("expected closed after 4 failures, got %s", cb.State())
	}
	cb.RecordSuccess()

	// Sliding window expiry: 3 failures at t=0, advance 61s, 3 more -> still closed (only 3 in window).
	for i := 0; i < 3; i++ {
		cb.RecordFailure()
	}
	now = now.Add(61 * time.Second)
	for i := 0; i < 3; i++ {
		cb.RecordFailure()
	}
	if cb.State() != CircuitClosed || !cb.Allow() {
		t.Fatalf("expired failures should not trip breaker, state=%s", cb.State())
	}

	// 2 more failures (total 5 within window) trip the breaker for 60s.
	cb.RecordFailure()
	cb.RecordFailure()
	if cb.State() != CircuitOpen || cb.Allow() {
		t.Fatalf("expected open after 5 failures, state=%s", cb.State())
	}

	// Still open at +59s.
	now = now.Add(59 * time.Second)
	if cb.Allow() {
		t.Fatal("breaker must stay open at +59s")
	}

	// At +60s, half-open admits exactly one probe; concurrent callers are blocked.
	now = now.Add(1 * time.Second)
	if !cb.Allow() {
		t.Fatal("expected half-open probe to be admitted at +60s")
	}
	if cb.Allow() {
		t.Fatal("second concurrent call while half-open probe in flight must be rejected")
	}

	// Probe fails -> re-opens immediately for another 60s.
	cb.RecordFailure()
	if cb.State() != CircuitOpen || cb.Allow() {
		t.Fatalf("failed half-open probe must re-open breaker, state=%s", cb.State())
	}

	// Advance 60s, probe succeeds -> closes breaker.
	now = now.Add(60 * time.Second)
	if !cb.Allow() {
		t.Fatal("expected second half-open probe to be admitted")
	}
	cb.RecordSuccess()
	if cb.State() != CircuitClosed || !cb.Allow() {
		t.Fatalf("successful probe must close breaker, state=%s", cb.State())
	}

	// Concurrent stress test under -race.
	raceCB := NewCircuitBreaker(5, 10*time.Millisecond)
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				if raceCB.Allow() {
					if (id+i)%3 == 0 {
						raceCB.RecordFailure()
					} else {
						raceCB.RecordSuccess()
					}
				}
				_ = raceCB.State()
			}
		}(g)
	}
	wg.Wait()
}
