package llmwire

import (
	"testing"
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
}
