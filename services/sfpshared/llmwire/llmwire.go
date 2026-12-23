// Package llmwire adapts OpenAI-compatible requests and responses across both
// /v1/chat/completions and /v1/responses endpoints.
package llmwire

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const maxSSELineBytes = 16 << 20 // 16 MiB safety cap per SSE line (eliminates 64KB Scanner truncation)

var (
	// ErrSSETruncated indicates the SSE stream reached EOF without [DONE] or a terminal event.
	ErrSSETruncated = errors.New("sse stream truncated before completion")
	// ErrSSEIncomplete indicates the model stopped due to output length limit / incomplete status.
	ErrSSEIncomplete = errors.New("sse response incomplete (length limit)")
)

// SSEFrame represents a single blank-line-delimited Server-Sent Event frame.
type SSEFrame struct {
	Event string
	Data  string
	ID    string
}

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
	FullText     string
	Reasoning    string
	FinishReason string
	Usage        *Usage
	Error        string
	Done         bool
	Incomplete   bool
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

// ShouldFallbackToResponses returns true ONLY when a /chat/completions error
// strongly indicates that the upstream endpoint/protocol does not support
// /chat/completions and requires /responses (preventing retry storms on
// ordinary parameter errors, missing models, auth failures, rate limits, or
// unsupported tools).
func ShouldFallbackToResponses(statusCode int, body string) bool {
	lower := strings.ToLower(body)
	switch statusCode {
	case 405, 501:
		return true
	case 404:
		// Do not retry /responses when the 404 explicitly states the model itself does not exist.
		if isModelNotFoundBody(lower) && !hasResponsesHint(lower) && !strings.Contains(lower, "chat/completions") {
			return false
		}
		return true
	case 400, 422:
		if isAuthOrQuotaBody(lower) {
			return false
		}
		if hasResponsesHint(lower) {
			return true
		}
		if isModelNotFoundBody(lower) {
			return false
		}
		if isToolOrParamRejectionBody(lower) && !mentionsChatCompletionsPath(lower) {
			return false
		}
		if mentionsChatCompletionsPath(lower) {
			for _, kw := range []string{
				"not supported",
				"unsupported",
				"not available",
				"not found",
				"deprecated",
				"only",
				"invalid",
				"unknown",
				"disabled",
				"use ",
			} {
				if strings.Contains(lower, kw) {
					return true
				}
			}
		}
		for _, kw := range []string{
			"unknown url",
			"invalid url",
			"unknown path",
			"invalid path",
			"unknown endpoint",
			"invalid endpoint",
			"unsupported endpoint",
			"endpoint not found",
			"endpoint is not supported",
			"route not found",
			"path not found",
			"not a chat model",
		} {
			if strings.Contains(lower, kw) {
				return true
			}
		}
	}
	return false
}

func hasResponsesHint(lower string) bool {
	for _, kw := range []string{
		"/responses",
		"v1/responses",
		"responses api",
		"responses endpoint",
		"only supported in responses",
		"use responses",
		"use the responses",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func mentionsChatCompletionsPath(lower string) bool {
	return strings.Contains(lower, "chat/completions") || strings.Contains(lower, "chat completions")
}

func isAuthOrQuotaBody(lower string) bool {
	for _, kw := range []string{
		"api key",
		"unauthorized",
		"authentication",
		"forbidden",
		"permission denied",
		"rate limit",
		"too many requests",
		"quota",
		"billing",
		"insufficient",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func isModelNotFoundBody(lower string) bool {
	for _, kw := range []string{
		"model_not_found",
		"model not found",
		"does not exist",
		"unknown model",
		"no such model",
		"invalid model",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func isToolOrParamRejectionBody(lower string) bool {
	for _, kw := range []string{
		"tools is not supported",
		"tool_choice",
		"function_call",
		"function calling",
		"tool",
		"temperature",
		"max_tokens",
		"max_completion_tokens",
		"top_p",
		"stream_options",
		"response_format",
		"json_schema",
		"context_length",
		"context length",
		"maximum context",
		"token limit",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// IsReasoningModel reports whether model is a known reasoning model family
// (e.g. o1/o3/o4, gpt-5, deepseek-r1/reasoner, qwq) where sampling fields like
// temperature/top_p are unsupported or rejected on Responses endpoints.
func IsReasoningModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	switch {
	case m == "o1" || strings.HasPrefix(m, "o1-"):
		return true
	case m == "o3" || strings.HasPrefix(m, "o3-"):
		return true
	case m == "o4" || strings.HasPrefix(m, "o4-"):
		return true
	case m == "gpt-5" || strings.HasPrefix(m, "gpt-5-") || strings.HasPrefix(m, "gpt-5."):
		return true
	case m == "deepseek-reasoner" || strings.Contains(m, "deepseek-r1"):
		return true
	case m == "qwq" || strings.HasPrefix(m, "qwq-"):
		return true
	default:
		return false
	}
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
// Responses API request body. Optional trailing extraBody maps are filtered
// through a strict safe allowlist (e.g. reasoning, thinking, enable_thinking,
// chat_template_kwargs, reasoning_effort) so untrusted extra_body configs cannot
// overwrite core protocol fields.
func BuildResponsesPayload(
	model string,
	messages []map[string]interface{},
	temperature *float64,
	maxTokens int,
	stream bool,
	tools []map[string]interface{},
	toolChoice interface{},
	extraBody ...map[string]interface{},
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

	reasoningModel := IsReasoningModel(model)
	payload := map[string]interface{}{
		"model": model,
		"input": input,
	}
	if len(instructions) > 0 {
		payload["instructions"] = strings.Join(instructions, "\n\n")
	}
	if temperature != nil && !reasoningModel {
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
		if tc := convertToolChoice(toolChoice); tc != nil {
			payload["tool_choice"] = tc
		} else {
			payload["tool_choice"] = "auto"
		}
	} else if s, ok := toolChoice.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
		payload["tool_choice"] = "none"
	}

	applySafeResponsesExtraBody(payload, reasoningModel, extraBody...)
	return payload
}

func applySafeResponsesExtraBody(payload map[string]interface{}, reasoningModel bool, extras ...map[string]interface{}) {
	for _, extra := range extras {
		if len(extra) == 0 {
			continue
		}
		for k, v := range extra {
			if v == nil {
				continue
			}
			switch k {
			case "reasoning", "thinking", "enable_thinking", "chat_template_kwargs",
				"text", "truncation", "parallel_tool_calls", "store", "include", "service_tier":
				payload[k] = cloneExtraValue(v)
			case "top_p":
				if !reasoningModel {
					payload[k] = v
				}
			case "reasoning_effort":
				if effort, ok := v.(string); ok && strings.TrimSpace(effort) != "" {
					if _, exists := payload["reasoning"]; !exists {
						payload["reasoning"] = map[string]interface{}{
							"effort": strings.TrimSpace(effort),
						}
					}
				}
			}
		}
	}
}

func cloneExtraValue(v interface{}) interface{} {
	switch m := v.(type) {
	case map[string]interface{}:
		cp := make(map[string]interface{}, len(m))
		for k, val := range m {
			cp[k] = cloneExtraValue(val)
		}
		return cp
	case []interface{}:
		cp := make([]interface{}, len(m))
		for i, val := range m {
			cp[i] = cloneExtraValue(val)
		}
		return cp
	case []string:
		cp := make([]string, len(m))
		copy(cp, m)
		return cp
	default:
		return v
	}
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
		if resp.IncompleteDetails != nil && strings.TrimSpace(resp.IncompleteDetails.Reason) != "" {
			env.FinishReason = "length"
		} else if len(env.ToolCalls) > 0 {
			env.FinishReason = "tool_calls"
		} else {
			env.FinishReason = "stop"
		}
	default:
		if resp.IncompleteDetails != nil && strings.TrimSpace(resp.IncompleteDetails.Reason) != "" {
			env.FinishReason = "length"
		}
	}
	if env.Content == "" && len(env.ToolCalls) == 0 && env.Reasoning == "" && env.FinishReason != "length" {
		return env, fmt.Errorf("模型返回为空")
	}
	return env, nil
}

// ParseResponsesSSELine extracts incremental output from a single SSE data payload.
// The second return value is false when the event should be ignored.
//
// For response.output_text.done (and completed/incomplete payloads containing full
// output text), the full text is returned in SSEDelta.FullText rather than
// SSEDelta.Content so callers that already streamed response.output_text.delta
// chunks do not duplicate text, while callers that saw zero delta chunks can fall
// back to FullText.
func ParseResponsesSSELine(data string) (SSEDelta, bool) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return SSEDelta{}, false
	}
	if trimmed == "[DONE]" {
		return SSEDelta{Done: true}, true
	}
	var ev struct {
		Type     string             `json:"type"`
		Delta    string             `json:"delta"`
		Text     string             `json:"text"`
		Message  string             `json:"message"`
		Response *responsesEnvelope `json:"response"`
		Error    *struct {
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
	case "response.output_text.done":
		txt := ev.Text
		if txt == "" {
			txt = ev.Delta
		}
		if txt == "" {
			return SSEDelta{}, false
		}
		return SSEDelta{FullText: txt}, true
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if ev.Delta == "" {
			return SSEDelta{}, false
		}
		return SSEDelta{Reasoning: ev.Delta}, true
	case "response.completed", "response.incomplete":
		d := SSEDelta{Done: true}
		isIncomplete := ev.Type == "response.incomplete"
		if ev.Response != nil {
			if strings.EqualFold(strings.TrimSpace(ev.Response.Status), "incomplete") {
				isIncomplete = true
			}
			if ev.Response.IncompleteDetails != nil && strings.TrimSpace(ev.Response.IncompleteDetails.Reason) != "" {
				isIncomplete = true
			}
			if ev.Response.Usage != nil {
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
			if ft := extractResponsesEnvelopeText(ev.Response); ft != "" {
				d.FullText = ft
			}
		}
		if isIncomplete {
			d.FinishReason = "length"
			d.Incomplete = true
		} else {
			d.FinishReason = "stop"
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

func extractResponsesEnvelopeText(resp *responsesEnvelope) string {
	if resp == nil {
		return ""
	}
	var sb strings.Builder
	for _, item := range resp.Output {
		if item.Type != "message" {
			continue
		}
		for _, part := range item.Content {
			switch part.Type {
			case "output_text", "text", "":
				sb.WriteString(part.Text)
			}
		}
	}
	if sb.Len() > 0 {
		return sb.String()
	}
	return resp.OutputText
}

// ReadSSEFrames reads Server-Sent Event frames from r using bufio.Reader (no
// 64KB bufio.Scanner line-length truncation limit), joins multi-line data:
// fields per blank-line-delimited frame, preserves event:/id: fields, and
// invokes onFrame for each frame.
//
// Return semantics:
//   - sawDone is true when data "[DONE]" or a Responses API terminal event
//     (response.completed / response.incomplete / response.failed) was observed.
//   - err wraps ErrSSEIncomplete when the stream terminated due to length limit /
//     incomplete status (response.incomplete, status=incomplete, or finish_reason=length).
//   - err wraps ErrSSETruncated when EOF was reached without observing completion.
func ReadSSEFrames(ctx context.Context, r io.Reader, onFrame func(SSEFrame) error) (sawDone bool, err error) {
	if r == nil {
		return false, errors.New("sse reader is nil")
	}
	br := bufio.NewReaderSize(r, 64*1024)
	var eventName, eventID string
	var dataLines []string
	var incomplete bool

	dispatch := func() (stop bool, cbErr error) {
		if len(dataLines) == 0 && eventName == "" && eventID == "" {
			return false, nil
		}
		data := strings.Join(dataLines, "\n")
		frame := SSEFrame{
			Event: eventName,
			Data:  data,
			ID:    eventID,
		}
		eventName = ""
		eventID = ""
		dataLines = dataLines[:0]

		if strings.TrimSpace(data) == "[DONE]" {
			sawDone = true
			return true, nil
		}

		frameDone, frameIncomplete := inspectSSEFrame(frame)
		if frameIncomplete {
			incomplete = true
		}
		if frameDone {
			sawDone = true
		}
		if onFrame != nil {
			if err := onFrame(frame); err != nil {
				return true, err
			}
		}
		if frameDone {
			return true, nil
		}
		return false, nil
	}

	for {
		if ctx != nil && ctx.Err() != nil {
			return sawDone, ctx.Err()
		}
		line, eof, rerr := readSSELine(br, maxSSELineBytes)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return sawDone, rerr
		}
		if !errors.Is(rerr, io.EOF) {
			if line == "" {
				stop, cbErr := dispatch()
				if cbErr != nil {
					return sawDone, cbErr
				}
				if stop {
					break
				}
			} else if !strings.HasPrefix(line, ":") {
				field, val, hasColon := strings.Cut(line, ":")
				if hasColon && strings.HasPrefix(val, " ") {
					val = val[1:]
				}
				switch field {
				case "event":
					eventName = val
				case "data":
					dataLines = append(dataLines, val)
				case "id":
					eventID = val
				}
			}
		}
		if eof {
			stop, cbErr := dispatch()
			if cbErr != nil {
				return sawDone, cbErr
			}
			_ = stop
			break
		}
	}

	if incomplete {
		return sawDone, ErrSSEIncomplete
	}
	if !sawDone {
		return false, ErrSSETruncated
	}
	return true, nil
}

func readSSELine(br *bufio.Reader, maxBytes int) (line string, eof bool, err error) {
	var buf []byte
	for {
		frag, rerr := br.ReadSlice('\n')
		if len(frag) > 0 {
			if len(buf)+len(frag) > maxBytes {
				return "", false, fmt.Errorf("sse line exceeds maximum length (%d bytes)", maxBytes)
			}
			buf = append(buf, frag...)
		}
		if rerr == nil {
			return strings.TrimRight(string(buf), "\r\n"), false, nil
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(rerr, io.EOF) {
			if len(buf) == 0 {
				return "", true, io.EOF
			}
			return strings.TrimRight(string(buf), "\r\n"), true, nil
		}
		return "", false, rerr
	}
}

func inspectSSEFrame(frame SSEFrame) (done, incomplete bool) {
	trimmed := strings.TrimSpace(frame.Data)
	if trimmed == "" || trimmed[0] != '{' {
		switch strings.TrimSpace(frame.Event) {
		case "response.completed", "response.failed":
			return true, false
		case "response.incomplete":
			return true, true
		default:
			return false, false
		}
	}
	var probe struct {
		Type     string `json:"type"`
		Response *struct {
			Status            string `json:"status"`
			IncompleteDetails *struct {
				Reason string `json:"reason"`
			} `json:"incomplete_details"`
		} `json:"response"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(trimmed), &probe) != nil {
		return false, false
	}
	evType := strings.TrimSpace(probe.Type)
	if evType == "" {
		evType = strings.TrimSpace(frame.Event)
	}
	switch evType {
	case "response.completed":
		done = true
		if probe.Response != nil {
			if strings.EqualFold(strings.TrimSpace(probe.Response.Status), "incomplete") ||
				(probe.Response.IncompleteDetails != nil && strings.TrimSpace(probe.Response.IncompleteDetails.Reason) != "") {
				incomplete = true
			}
		}
	case "response.incomplete":
		done = true
		incomplete = true
	case "response.failed":
		done = true
	}
	for _, ch := range probe.Choices {
		if strings.EqualFold(strings.TrimSpace(ch.FinishReason), "length") {
			incomplete = true
		}
	}
	return done, incomplete
}

// ReadResponsesSSE parses an OpenAI Responses API SSE stream end-to-end via
// ReadSSEFrames, applying response.output_text.done (and completed response text)
// as a fallback when no incremental response.output_text.delta chunks arrived.
func ReadResponsesSSE(ctx context.Context, r io.Reader, onDelta func(SSEDelta) error) (Envelope, bool, error) {
	var env Envelope
	var contentBuf, reasonBuf strings.Builder
	var sawTextDelta bool
	var fallbackText string
	var streamErr error

	sawDone, readErr := ReadSSEFrames(ctx, r, func(frame SSEFrame) error {
		delta, ok := ParseResponsesSSELine(frame.Data)
		if !ok {
			return nil
		}
		if delta.Error != "" {
			streamErr = errors.New(delta.Error)
			return streamErr
		}
		if delta.Content != "" {
			sawTextDelta = true
			contentBuf.WriteString(delta.Content)
		}
		if delta.Reasoning != "" {
			reasonBuf.WriteString(delta.Reasoning)
		}
		if delta.FullText != "" && !sawTextDelta {
			fallbackText = delta.FullText
		}
		if delta.Usage != nil {
			env.Usage = delta.Usage
		}
		if delta.FinishReason != "" {
			env.FinishReason = delta.FinishReason
		}
		if onDelta != nil && (delta.Content != "" || delta.Reasoning != "" || delta.Usage != nil || delta.Done) {
			if err := onDelta(delta); err != nil {
				return err
			}
		}
		return nil
	})

	env.Content = contentBuf.String()
	env.Reasoning = reasonBuf.String()
	if !sawTextDelta && fallbackText != "" && streamErr == nil {
		env.Content = fallbackText
		if onDelta != nil {
			if cbErr := onDelta(SSEDelta{Content: fallbackText, FullText: fallbackText}); cbErr != nil {
				return env, sawDone, cbErr
			}
		}
	}
	if streamErr != nil {
		return env, sawDone, streamErr
	}
	return env, sawDone, readErr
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
	if choice == nil {
		return nil
	}
	if s, ok := choice.(string); ok {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return nil
		}
		lower := strings.ToLower(trimmed)
		switch lower {
		case "none", "auto", "required":
			return lower
		default:
			return trimmed
		}
	}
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
