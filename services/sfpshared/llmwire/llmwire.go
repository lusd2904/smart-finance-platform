// Package llmwire adapts OpenAI-compatible requests and responses across both
// /v1/chat/completions and /v1/responses endpoints.
package llmwire

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ToolFunction describes a function call invoked by the model.
type ToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCall uses the platform's OpenAI Chat-compatible tool call representation.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// Usage captures normalized token accounting from either protocol.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Envelope is the normalized non-streaming completion output.
type Envelope struct {
	Content      string
	Reasoning    string
	FinishReason string
	ToolCalls    []ToolCall
	Usage        *Usage
}

// SSEDelta is a normalized event extracted from a Responses API SSE data line.
type SSEDelta struct {
	Content      string
	Reasoning    string
	FinishReason string
	Usage        *Usage
	Error        string
	Done         bool
}

// IsResponsesURL reports whether baseURL explicitly targets a /responses endpoint.
func IsResponsesURL(baseURL string) bool {
	u := strings.ToLower(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	return strings.HasSuffix(u, "/responses")
}

// ChatCompletionsURL normalizes a model base URL to a /chat/completions URL.
func ChatCompletionsURL(baseURL string) string {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	lower := strings.ToLower(u)
	switch {
	case strings.HasSuffix(lower, "/chat/completions"):
		return u
	case strings.HasSuffix(lower, "/responses"):
		return u[:len(u)-len("/responses")] + "/chat/completions"
	default:
		return u + "/chat/completions"
	}
}

// ResponsesURL normalizes a model base URL to a /responses URL.
func ResponsesURL(baseURL string) string {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	lower := strings.ToLower(u)
	switch {
	case strings.HasSuffix(lower, "/responses"):
		return u
	case strings.HasSuffix(lower, "/chat/completions"):
		return u[:len(u)-len("/chat/completions")] + "/responses"
	default:
		return u + "/responses"
	}
}

// ShouldFallbackToResponses returns true when a /chat/completions error strongly
// indicates that the upstream only supports the /responses protocol.
func ShouldFallbackToResponses(statusCode int, body string) bool {
	switch statusCode {
	case 404, 405, 501:
		return true
	case 400, 422:
		lower := strings.ToLower(body)
		if (strings.Contains(lower, "tool") || strings.Contains(lower, "function_call")) &&
			!strings.Contains(lower, "responses") &&
			!strings.Contains(lower, "chat/completions") {
			return false
		}
		for _, kw := range []string{
			"responses",
			"not supported",
			"unsupported",
			"chat/completions",
			"unknown url",
			"invalid url",
			"not found",
			"endpoint",
		} {
			if strings.Contains(lower, kw) {
				return true
			}
		}
	}
	return false
}

// StringMessagesToAny converts simple role/content maps to generic message maps.
func StringMessagesToAny(messages []map[string]string) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(messages))
	for _, m := range messages {
		if m == nil {
			continue
		}
		item := make(map[string]interface{}, len(m))
		for k, v := range m {
			item[k] = v
		}
		out = append(out, item)
	}
	return out
}

// BuildResponsesPayload translates Chat Completions parameters into an OpenAI
// Responses API request body.
func BuildResponsesPayload(
	model string,
	messages []map[string]interface{},
	temperature *float64,
	maxTokens int,
	stream bool,
	tools []map[string]interface{},
	toolChoice interface{},
) map[string]interface{} {
	var instructions []string
	input := make([]interface{}, 0, len(messages))

	for _, msg := range messages {
		if msg == nil {
			continue
		}
		role, _ := msg["role"].(string)
		role = strings.ToLower(strings.TrimSpace(role))
		if role == "ai" {
			role = "assistant"
		}
		switch role {
		case "system", "developer":
			if txt := extractMessageText(msg["content"]); txt != "" {
				instructions = append(instructions, txt)
			}
		case "tool":
			callID, _ := msg["tool_call_id"].(string)
			input = append(input, map[string]interface{}{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  extractMessageText(msg["content"]),
			})
		case "assistant":
			if content := convertMessageContent(msg["content"], "output_text"); content != nil {
				input = append(input, map[string]interface{}{
					"type":    "message",
					"role":    "assistant",
					"content": content,
				})
			}
			for _, tc := range extractToolCalls(msg["tool_calls"]) {
				input = append(input, map[string]interface{}{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Function.Name,
					"arguments": tc.Function.Arguments,
				})
			}
		default:
			if role == "" {
				role = "user"
			}
			if content := convertMessageContent(msg["content"], "input_text"); content != nil {
				input = append(input, map[string]interface{}{
					"type":    "message",
					"role":    role,
					"content": content,
				})
			}
		}
	}

	payload := map[string]interface{}{
		"model": model,
		"input": input,
	}
	if len(instructions) > 0 {
		payload["instructions"] = strings.Join(instructions, "\n\n")
	}
	if temperature != nil {
		payload["temperature"] = *temperature
	}
	if maxTokens > 0 {
		payload["max_output_tokens"] = maxTokens
	}
	if stream {
		payload["stream"] = true
	}
	if convertedTools := convertTools(tools); len(convertedTools) > 0 {
		payload["tools"] = convertedTools
		if toolChoice != nil {
			payload["tool_choice"] = convertToolChoice(toolChoice)
		} else {
			payload["tool_choice"] = "auto"
		}
	}
	return payload
}

// DecodeNonStreamEnvelope parses either a Chat Completions JSON envelope or a
// Responses API JSON envelope into a normalized Envelope.
func DecodeNonStreamEnvelope(raw []byte) (Envelope, error) {
	var probe struct {
		Object  string            `json:"object"`
		Choices []json.RawMessage `json:"choices"`
		Output  []json.RawMessage `json:"output"`
		Text    *string           `json:"output_text"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return Envelope{}, err
	}
	if len(probe.Choices) > 0 {
		return parseChatEnvelope(raw)
	}
	if strings.EqualFold(probe.Object, "response") || len(probe.Output) > 0 || probe.Text != nil {
		return ParseResponsesJSON(raw)
	}
	return parseChatEnvelope(raw)
}

func parseChatEnvelope(raw []byte) (Envelope, error) {
	var data struct {
		Choices []struct {
			Message struct {
				Content          string     `json:"content"`
				ReasoningContent string     `json:"reasoning_content"`
				ToolCalls        []ToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *Usage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return Envelope{}, err
	}
	if len(data.Choices) == 0 {
		return Envelope{}, fmt.Errorf("模型返回为空")
	}
	ch := data.Choices[0]
	return Envelope{
		Content:      ch.Message.Content,
		Reasoning:    ch.Message.ReasoningContent,
		FinishReason: ch.FinishReason,
		ToolCalls:    ch.Message.ToolCalls,
		Usage:        data.Usage,
	}, nil
}

type responsesEnvelope struct {
	Status     string `json:"status"`
	OutputText string `json:"output_text"`
	Error      *struct {
		Message string `json:"message"`
	} `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []struct {
		Type      string `json:"type"`
		Role      string `json:"role"`
		ID        string `json:"id"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Summary   []struct {
			Text string `json:"text"`
		} `json:"summary"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Usage *struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

// ParseResponsesJSON parses an OpenAI Responses API JSON body.
func ParseResponsesJSON(raw []byte) (Envelope, error) {
	var resp responsesEnvelope
	if err := json.Unmarshal(raw, &resp); err != nil {
		return Envelope{}, err
	}
	if resp.Error != nil && strings.TrimSpace(resp.Error.Message) != "" {
		return Envelope{}, fmt.Errorf("responses error: %s", resp.Error.Message)
	}
	env := Envelope{}
	var textBuf, reasonBuf strings.Builder
	for _, item := range resp.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text", "text", "":
					textBuf.WriteString(part.Text)
				case "reasoning", "reasoning_text", "summary_text":
					reasonBuf.WriteString(part.Text)
				}
			}
		case "reasoning":
			for _, s := range item.Summary {
				reasonBuf.WriteString(s.Text)
			}
			for _, part := range item.Content {
				reasonBuf.WriteString(part.Text)
			}
		case "function_call":
			callID := item.CallID
			if callID == "" {
				callID = item.ID
			}
			env.ToolCalls = append(env.ToolCalls, ToolCall{
				ID:       callID,
				Type:     "function",
				Function: ToolFunction{Name: item.Name, Arguments: item.Arguments},
			})
		}
	}
	env.Content = textBuf.String()
	if env.Content == "" && resp.OutputText != "" {
		env.Content = resp.OutputText
	}
	env.Reasoning = reasonBuf.String()
	if resp.Usage != nil {
		total := resp.Usage.TotalTokens
		if total == 0 {
			total = resp.Usage.InputTokens + resp.Usage.OutputTokens
		}
		env.Usage = &Usage{
			PromptTokens:     resp.Usage.InputTokens,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      total,
		}
	}
	switch strings.ToLower(strings.TrimSpace(resp.Status)) {
	case "incomplete":
		env.FinishReason = "length"
	case "failed":
		return env, fmt.Errorf("responses status failed")
	case "completed":
		if len(env.ToolCalls) > 0 {
			env.FinishReason = "tool_calls"
		} else {
			env.FinishReason = "stop"
		}
	}
	if env.Content == "" && len(env.ToolCalls) == 0 && env.Reasoning == "" && env.FinishReason != "length" {
		return env, fmt.Errorf("模型返回为空")
	}
	return env, nil
}

// ParseResponsesSSELine extracts incremental output from a single SSE data payload.
// The second return value is false when the event should be ignored.
func ParseResponsesSSELine(data string) (SSEDelta, bool) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return SSEDelta{}, false
	}
	if trimmed == "[DONE]" {
		return SSEDelta{Done: true}, true
	}
	var ev struct {
		Type     string `json:"type"`
		Delta    string `json:"delta"`
		Message  string `json:"message"`
		Response *struct {
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
			Usage *struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
				TotalTokens  int `json:"total_tokens"`
			} `json:"usage"`
		} `json:"response"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
		return SSEDelta{}, false
	}
	switch ev.Type {
	case "response.output_text.delta":
		if ev.Delta == "" {
			return SSEDelta{}, false
		}
		return SSEDelta{Content: ev.Delta}, true
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if ev.Delta == "" {
			return SSEDelta{}, false
		}
		return SSEDelta{Reasoning: ev.Delta}, true
	case "response.completed", "response.incomplete":
		d := SSEDelta{Done: true}
		if ev.Type == "response.incomplete" {
			d.FinishReason = "length"
		} else {
			d.FinishReason = "stop"
		}
		if ev.Response != nil && ev.Response.Usage != nil {
			total := ev.Response.Usage.TotalTokens
			if total == 0 {
				total = ev.Response.Usage.InputTokens + ev.Response.Usage.OutputTokens
			}
			d.Usage = &Usage{
				PromptTokens:     ev.Response.Usage.InputTokens,
				CompletionTokens: ev.Response.Usage.OutputTokens,
				TotalTokens:      total,
			}
		}
		return d, true
	case "response.failed":
		msg := "responses stream failed"
		if ev.Response != nil && ev.Response.Error != nil && strings.TrimSpace(ev.Response.Error.Message) != "" {
			msg = ev.Response.Error.Message
		}
		return SSEDelta{Error: msg, Done: true}, true
	case "error":
		msg := strings.TrimSpace(ev.Message)
		if msg == "" && ev.Error != nil {
			msg = strings.TrimSpace(ev.Error.Message)
		}
		if msg == "" {
			msg = "responses stream error"
		}
		return SSEDelta{Error: msg, Done: true}, true
	default:
		return SSEDelta{}, false
	}
}

func extractMessageText(v interface{}) string {
	switch c := v.(type) {
	case string:
		return c
	case []interface{}:
		var parts []string
		for _, item := range c {
			if m, ok := item.(map[string]interface{}); ok {
				if txt, ok := m["text"].(string); ok && txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		return strings.Join(parts, "\n")
	case []map[string]interface{}:
		var parts []string
		for _, m := range c {
			if txt, ok := m["text"].(string); ok && txt != "" {
				parts = append(parts, txt)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func convertMessageContent(v interface{}, defaultTextType string) interface{} {
	switch c := v.(type) {
	case string:
		if c == "" {
			return nil
		}
		return c
	case []interface{}:
		out := make([]map[string]interface{}, 0, len(c))
		for _, item := range c {
			m, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			out = append(out, convertContentPart(m, defaultTextType))
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []map[string]interface{}:
		out := make([]map[string]interface{}, 0, len(c))
		for _, m := range c {
			out = append(out, convertContentPart(m, defaultTextType))
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}

func convertContentPart(m map[string]interface{}, defaultTextType string) map[string]interface{} {
	t, _ := m["type"].(string)
	switch t {
	case "text", "input_text", "output_text", "":
		txt, _ := m["text"].(string)
		return map[string]interface{}{"type": defaultTextType, "text": txt}
	case "image_url":
		urlVal := ""
		switch u := m["image_url"].(type) {
		case string:
			urlVal = u
		case map[string]interface{}:
			urlVal, _ = u["url"].(string)
		}
		return map[string]interface{}{"type": "input_image", "image_url": urlVal}
	default:
		cp := make(map[string]interface{}, len(m))
		for k, v := range m {
			cp[k] = v
		}
		return cp
	}
}

func extractToolCalls(v interface{}) []ToolCall {
	switch raw := v.(type) {
	case []ToolCall:
		return raw
	case nil:
		return nil
	default:
		b, err := json.Marshal(raw)
		if err != nil {
			return nil
		}
		var calls []ToolCall
		if err := json.Unmarshal(b, &calls); err != nil {
			return nil
		}
		return calls
	}
}

func convertTools(tools []map[string]interface{}) []map[string]interface{} {
	if len(tools) == 0 {
		return nil
	}
	out := make([]map[string]interface{}, 0, len(tools))
	for _, t := range tools {
		if t == nil {
			continue
		}
		if fn, ok := t["function"].(map[string]interface{}); ok {
			item := map[string]interface{}{
				"type": "function",
			}
			for _, k := range []string{"name", "description", "parameters", "strict"} {
				if v, exists := fn[k]; exists {
					item[k] = v
				}
			}
			out = append(out, item)
			continue
		}
		cp := make(map[string]interface{}, len(t))
		for k, v := range t {
			cp[k] = v
		}
		out = append(out, cp)
	}
	return out
}

func convertToolChoice(choice interface{}) interface{} {
	m, ok := choice.(map[string]interface{})
	if !ok {
		return choice
	}
	if fn, ok := m["function"].(map[string]interface{}); ok {
		if name, ok := fn["name"].(string); ok && name != "" {
			return map[string]interface{}{"type": "function", "name": name}
		}
	}
	return choice
}
