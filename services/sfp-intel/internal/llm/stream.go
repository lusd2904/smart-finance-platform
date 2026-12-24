package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/llmwire"
)

// ErrCircuitOpen is returned when the per-gateway circuit breaker is open.
var ErrCircuitOpen = errors.New("上游模型服务暂时熔断，请稍后再试")

type HTTPStatusError struct {
	StatusCode int
	Body       string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("http %d: %s", e.StatusCode, e.Body)
}

type ChatMessage struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Images     []string   `json:"images,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

func isValidImageURL(raw string) (string, bool) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", false
	}
	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "data:image/") || strings.HasPrefix(lower, "https://") {
		return u, true
	}
	return "", false
}

// MarshalJSON encodes plain text messages as strings and valid multimodal messages
// as OpenAI-compatible content part arrays.
func (m ChatMessage) MarshalJSON() ([]byte, error) {
	validImages := make([]string, 0, len(m.Images))
	for _, img := range m.Images {
		if u, ok := isValidImageURL(img); ok {
			validImages = append(validImages, u)
		}
	}
	if len(validImages) == 0 {
		return json.Marshal(struct {
			Role       string     `json:"role"`
			Content    string     `json:"content"`
			ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
			ToolCallID string     `json:"tool_call_id,omitempty"`
			Name       string     `json:"name,omitempty"`
		}{
			Role:       m.Role,
			Content:    m.Content,
			ToolCalls:  m.ToolCalls,
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
		})
	}
	parts := make([]map[string]interface{}, 0, 1+len(validImages))
	parts = append(parts, map[string]interface{}{
		"type": "text",
		"text": m.Content,
	})
	for _, img := range validImages {
		parts = append(parts, map[string]interface{}{
			"type": "image_url",
			"image_url": map[string]string{
				"url": img,
			},
		})
	}
	return json.Marshal(struct {
		Role    string                   `json:"role"`
		Content []map[string]interface{} `json:"content"`
	}{
		Role:    m.Role,
		Content: parts,
	})
}

type StreamRequest struct {
	BaseURL     string
	APIKey      string
	Model       string
	Temperature float64
	MaxTokens   int
	Messages    []ChatMessage
	Reasoning   bool
	Tools       []ToolDef
	ToolChoice  interface{}
	OnUsage     func(llmwire.Usage)
}

type StreamEvent struct {
	Type       string                 `json:"type"`
	SessionID  string                 `json:"session_id,omitempty"`
	RunID      string                 `json:"run_id,omitempty"`
	ToolCallID string                 `json:"toolCallId,omitempty"`
	Content    string                 `json:"content,omitempty"`
	Error      string                 `json:"error,omitempty"`
	Metrics    map[string]interface{} `json:"metrics,omitempty"`
	Meta       map[string]interface{} `json:"meta,omitempty"`
}

type StreamResult struct {
	Content   string
	Reasoning string
	Metrics   map[string]interface{}
}

func chatCompletionsURL(baseURL string) string {
	return llmwire.ChatCompletionsURL(baseURL)
}

func chatMessagesToAny(msgs []ChatMessage) []map[string]interface{} {
	raw, err := json.Marshal(msgs)
	if err != nil {
		return nil
	}
	var out []map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func toolsToAny(tools []ToolDef) []map[string]interface{} {
	if len(tools) == 0 {
		return nil
	}
	raw, err := json.Marshal(tools)
	if err != nil {
		return nil
	}
	var out []map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func (c *Client) postJSON(ctx context.Context, targetURL, apiKey string, payload map[string]interface{}) (int, http.Header, []byte, error) {
	cb := c.circuitBreakerFor(targetURL)
	if cb != nil && !cb.Allow() {
		return 0, nil, nil, ErrCircuitOpen
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(httpReq)
	if err != nil {
		if cb != nil && !errors.Is(err, context.Canceled) {
			cb.RecordFailure()
		}
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	if cb != nil {
		if llmwire.IsCircuitFailureStatus(resp.StatusCode) {
			cb.RecordFailure()
		} else {
			cb.RecordSuccess()
		}
	}
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxLLMResponseBytes))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, rawBytes, nil
}

func (c *Client) postChatOrResponses(ctx context.Context, baseURL, apiKey, model string, messages []map[string]interface{}, temperature float64, maxTokens int, tools []map[string]interface{}, toolChoice interface{}) (int, http.Header, []byte, error) {
	temp := temperature
	if llmwire.IsResponsesURL(baseURL) {
		payload := llmwire.BuildResponsesPayload(model, messages, &temp, maxTokens, false, tools, toolChoice)
		return c.postJSON(ctx, llmwire.ResponsesURL(baseURL), apiKey, payload)
	}
	chatPayload := map[string]interface{}{
		"model":    model,
		"messages": messages,
		"stream":   false,
	}
	if !llmwire.IsReasoningModel(model) {
		chatPayload["temperature"] = temperature
	}
	if maxTokens > 0 {
		chatPayload["max_tokens"] = maxTokens
	}
	if len(tools) > 0 {
		chatPayload["tools"] = tools
		if toolChoice != nil {
			chatPayload["tool_choice"] = toolChoice
		} else {
			chatPayload["tool_choice"] = "auto"
		}
	} else if s, ok := toolChoice.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
		chatPayload["tool_choice"] = "none"
	}
	status, hdr, rawBytes, err := c.postJSON(ctx, llmwire.ChatCompletionsURL(baseURL), apiKey, chatPayload)
	if err != nil {
		return status, hdr, rawBytes, err
	}
	if llmwire.ShouldFallbackToResponses(status, string(rawBytes)) {
		respPayload := llmwire.BuildResponsesPayload(model, messages, &temp, maxTokens, false, tools, toolChoice)
		return c.postJSON(ctx, llmwire.ResponsesURL(baseURL), apiKey, respPayload)
	}
	return status, hdr, rawBytes, nil
}

func (c *Client) StreamChat(ctx context.Context, req StreamRequest, runID string, emit func(StreamEvent) error) (*StreamResult, error) {
	return c.streamChatInternal(ctx, req, runID, emit, false, false)
}

func (c *Client) streamChatInternal(ctx context.Context, req StreamRequest, runID string, emit func(StreamEvent) error, suppressRunInfo, suppressMetrics bool) (*StreamResult, error) {
	temp := req.Temperature
	toolsAny := toolsToAny(req.Tools)
	respPayload := llmwire.BuildResponsesPayload(req.Model, chatMessagesToAny(req.Messages), &temp, req.MaxTokens, true, toolsAny, req.ToolChoice)
	var (
		res *StreamResult
		err error
	)
	if llmwire.IsResponsesURL(req.BaseURL) {
		body, merr := json.Marshal(respPayload)
		if merr != nil {
			return nil, merr
		}
		res, _, err = c.doStreamHTTP(ctx, llmwire.ResponsesURL(req.BaseURL), req.APIKey, body, req.Reasoning, runID, true, suppressRunInfo, suppressMetrics, emit)
	} else {
		payload := map[string]interface{}{
			"model":          req.Model,
			"stream":         true,
			"messages":       req.Messages,
			"stream_options": map[string]interface{}{"include_usage": true},
		}
		if !llmwire.IsReasoningModel(req.Model) {
			payload["temperature"] = req.Temperature
		}
		if req.MaxTokens > 0 {
			payload["max_tokens"] = req.MaxTokens
		}
		if len(req.Tools) > 0 {
			payload["tools"] = req.Tools
			if req.ToolChoice != nil {
				payload["tool_choice"] = req.ToolChoice
			} else {
				payload["tool_choice"] = "auto"
			}
		} else if s, ok := req.ToolChoice.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
			payload["tool_choice"] = "none"
		}
		body, merr := json.Marshal(payload)
		if merr != nil {
			return nil, merr
		}
		var fallback bool
		res, fallback, err = c.doStreamHTTP(ctx, chatCompletionsURL(req.BaseURL), req.APIKey, body, req.Reasoning, runID, false, suppressRunInfo, suppressMetrics, emit)
		if fallback {
			rbody, rerr := json.Marshal(respPayload)
			if rerr != nil {
				return nil, rerr
			}
			res, _, err = c.doStreamHTTP(ctx, llmwire.ResponsesURL(req.BaseURL), req.APIKey, rbody, req.Reasoning, runID, true, suppressRunInfo, suppressMetrics, emit)
		}
	}
	if req.OnUsage != nil && !suppressMetrics {
		var acc usageAccumulator
		if res != nil && res.Metrics != nil {
			acc.addMetricsMap(res.Metrics)
		} else if err == nil || (res != nil && (res.Content != "" || res.Reasoning != "")) {
			var outC, outR string
			if res != nil {
				outC, outR = res.Content, res.Reasoning
			}
			acc.addFallback(req.Messages, outC, outR, nil)
		}
		if u := acc.toUsage(); u.TotalTokens > 0 {
			req.OnUsage(u)
		}
	}
	return res, err
}

func (c *Client) doStreamHTTP(ctx context.Context, targetURL, apiKey string, body []byte, reasoning bool, runID string, isResponses, suppressRunInfo, suppressMetrics bool, emit func(StreamEvent) error) (*StreamResult, bool, error) {
	cb := c.circuitBreakerFor(targetURL)
	if cb != nil && !cb.Allow() {
		return nil, false, ErrCircuitOpen
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		if cb != nil && !errors.Is(err, context.Canceled) {
			cb.RecordFailure()
		}
		return nil, false, err
	}
	defer resp.Body.Close()

	if cb != nil {
		if llmwire.IsCircuitFailureStatus(resp.StatusCode) {
			cb.RecordFailure()
		} else {
			cb.RecordSuccess()
		}
	}

	if resp.StatusCode == 429 {
		return nil, false, fmt.Errorf("模型调用过于频繁，请稍后再试")
	}
	if GatewayFailoverCodes[resp.StatusCode] {
		return nil, false, &HTTPStatusError{StatusCode: resp.StatusCode, Body: fmt.Sprintf("网关错误 %d", resp.StatusCode)}
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		rawStr := string(raw)
		safeBody := SanitizeUpstreamError(rawStr, upstreamErrMaxLen)
		if !isResponses && llmwire.ShouldFallbackToResponses(resp.StatusCode, rawStr) {
			return nil, true, &HTTPStatusError{StatusCode: resp.StatusCode, Body: safeBody}
		}
		return nil, false, &HTTPStatusError{StatusCode: resp.StatusCode, Body: safeBody}
	}

	if !suppressRunInfo && emit != nil {
		if err := emit(StreamEvent{Type: "run_info", RunID: runID}); err != nil {
			return nil, false, err
		}
	}

	result := &StreamResult{}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "event-stream") {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxLLMResponseBytes))
		if rerr != nil {
			return result, false, rerr
		}
		env, derr := llmwire.DecodeNonStreamEnvelope(raw)
		if derr != nil {
			return result, false, derr
		}
		if env.Reasoning != "" && reasoning {
			result.Reasoning = env.Reasoning
			if emit != nil {
				if err := emit(StreamEvent{Type: "reasoning", Content: env.Reasoning}); err != nil {
					return result, false, err
				}
			}
		}
		if env.Content != "" {
			result.Content = env.Content
			if emit != nil {
				if err := emit(StreamEvent{Type: "content", Content: env.Content}); err != nil {
					return result, false, err
				}
			}
		}
		if env.Usage != nil {
			result.Metrics = usageMetrics(&usagePayload{PromptTokens: env.Usage.PromptTokens, CompletionTokens: env.Usage.CompletionTokens, TotalTokens: env.Usage.TotalTokens})
			if !suppressMetrics && emit != nil {
				_ = emit(StreamEvent{Type: "metrics", Metrics: result.Metrics})
			}
		}
		if env.FinishReason == "length" {
			return result, false, fmt.Errorf("模型输出被截断(finish_reason=length)")
		}
		return result, false, nil
	}

	if isResponses {
		env, sawDone, rerr := llmwire.ReadResponsesSSE(ctx, resp.Body, func(delta llmwire.SSEDelta) error {
			if delta.Usage != nil {
				result.Metrics = usageMetrics(&usagePayload{
					PromptTokens:     delta.Usage.PromptTokens,
					CompletionTokens: delta.Usage.CompletionTokens,
					TotalTokens:      delta.Usage.TotalTokens,
				})
			}
			if delta.Reasoning != "" && reasoning {
				result.Reasoning += delta.Reasoning
				if emit != nil {
					if err := emit(StreamEvent{Type: "reasoning", Content: delta.Reasoning}); err != nil {
						return err
					}
				}
			}
			if delta.Content != "" {
				result.Content += delta.Content
				if emit != nil {
					if err := emit(StreamEvent{Type: "content", Content: delta.Content}); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if env.Usage != nil && result.Metrics == nil {
			result.Metrics = usageMetrics(&usagePayload{
				PromptTokens:     env.Usage.PromptTokens,
				CompletionTokens: env.Usage.CompletionTokens,
				TotalTokens:      env.Usage.TotalTokens,
			})
		}
		if rerr != nil {
			switch {
			case errors.Is(rerr, llmwire.ErrSSEIncomplete):
				return result, false, fmt.Errorf("模型输出被截断(incomplete): %w", rerr)
			case errors.Is(rerr, llmwire.ErrSSETruncated):
				return result, false, fmt.Errorf("模型流式响应异常中断: %w", rerr)
			default:
				return result, false, rerr
			}
		}
		if !sawDone {
			return result, false, fmt.Errorf("模型流式响应异常中断: %w", llmwire.ErrSSETruncated)
		}
		if !suppressMetrics && result.Metrics != nil && emit != nil {
			_ = emit(StreamEvent{Type: "metrics", Metrics: result.Metrics})
		}
		return result, false, nil
	}

	sawDone, rerr := llmwire.ReadSSEFrames(ctx, resp.Body, func(frame llmwire.SSEFrame) error {
		data := strings.TrimSpace(frame.Data)
		if data == "" {
			return nil
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil //nolint:nilerr // 忽略单帧解析异常，继续读取后续 SSE 帧
		}
		if chunk.Usage != nil {
			result.Metrics = usageMetrics(chunk.Usage)
		}
		if len(chunk.Choices) == 0 {
			return nil
		}
		delta := chunk.Choices[0].Delta
		reasonDelta := delta.ReasoningContent
		if reasonDelta == "" {
			reasonDelta = delta.Reasoning
		}
		if reasonDelta != "" && reasoning {
			result.Reasoning += reasonDelta
			if emit != nil {
				if err := emit(StreamEvent{Type: "reasoning", Content: reasonDelta}); err != nil {
					return err
				}
			}
		}
		if delta.Content != "" {
			result.Content += delta.Content
			if emit != nil {
				if err := emit(StreamEvent{Type: "content", Content: delta.Content}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if rerr != nil {
		switch {
		case errors.Is(rerr, llmwire.ErrSSEIncomplete):
			return result, false, fmt.Errorf("模型输出被截断(incomplete): %w", rerr)
		case errors.Is(rerr, llmwire.ErrSSETruncated):
			return result, false, fmt.Errorf("模型流式响应异常中断: %w", rerr)
		default:
			return result, false, rerr
		}
	}
	if !sawDone {
		return result, false, fmt.Errorf("模型流式响应异常中断: %w", llmwire.ErrSSETruncated)
	}
	if !suppressMetrics && result.Metrics != nil && emit != nil {
		_ = emit(StreamEvent{Type: "metrics", Metrics: result.Metrics})
	}
	return result, false, nil
}

func (c *Client) CompleteChat(ctx context.Context, req StreamRequest) (string, error) {
	status, _, rawBytes, err := c.postChatOrResponses(ctx, req.BaseURL, req.APIKey, req.Model, chatMessagesToAny(req.Messages), req.Temperature, req.MaxTokens, nil, nil)
	if err != nil {
		if status > 0 {
			return "", fmt.Errorf("读取模型响应失败: %w", err)
		}
		return "", err
	}
	if status >= 400 {
		return "", &HTTPStatusError{StatusCode: status, Body: SanitizeUpstreamError(string(rawBytes), upstreamErrMaxLen)}
	}
	env, err := llmwire.DecodeNonStreamEnvelope(rawBytes)
	if err != nil {
		if err.Error() == "模型返回为空" {
			return "", err
		}
		return "", fmt.Errorf("解析模型响应失败")
	}
	if req.OnUsage != nil {
		var acc usageAccumulator
		if env.Usage != nil {
			acc.addUsage(&usagePayload{
				PromptTokens:     env.Usage.PromptTokens,
				CompletionTokens: env.Usage.CompletionTokens,
				TotalTokens:      env.Usage.TotalTokens,
			})
		} else {
			acc.addFallback(req.Messages, env.Content, env.Reasoning, nil)
		}
		if u := acc.toUsage(); u.TotalTokens > 0 {
			req.OnUsage(u)
		}
	}
	if env.FinishReason == "length" {
		return "", fmt.Errorf("模型输出被截断(finish_reason=length)")
	}
	return env.Content, nil
}

type streamToolCallDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string                `json:"content"`
			ReasoningContent string                `json:"reasoning_content"`
			Reasoning        string                `json:"reasoning"`
			ToolCalls        []streamToolCallDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *usagePayload `json:"usage"`
}

type streamRoundResult struct {
	Content     string
	Reasoning   string
	ToolCalls   []ToolCall
	Metrics     map[string]interface{}
	RunInfoSent bool
	Streamed    bool
}

func (c *Client) streamChatRound(ctx context.Context, req StreamRequest, runID string, emit func(StreamEvent) error, suppressRunInfo bool) (*streamRoundResult, error) {
	temp := req.Temperature
	toolsAny := toolsToAny(req.Tools)
	respPayload := llmwire.BuildResponsesPayload(req.Model, chatMessagesToAny(req.Messages), &temp, req.MaxTokens, true, toolsAny, req.ToolChoice)
	if llmwire.IsResponsesURL(req.BaseURL) {
		body, err := json.Marshal(respPayload)
		if err != nil {
			return nil, err
		}
		res, _, err := c.doStreamRoundHTTP(ctx, llmwire.ResponsesURL(req.BaseURL), req.APIKey, body, req.Reasoning, runID, true, suppressRunInfo, emit)
		return res, err
	}
	payload := map[string]interface{}{
		"model":          req.Model,
		"stream":         true,
		"messages":       req.Messages,
		"stream_options": map[string]interface{}{"include_usage": true},
	}
	if !llmwire.IsReasoningModel(req.Model) {
		payload["temperature"] = req.Temperature
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
		if req.ToolChoice != nil {
			payload["tool_choice"] = req.ToolChoice
		} else {
			payload["tool_choice"] = "auto"
		}
	} else if s, ok := req.ToolChoice.(string); ok && strings.EqualFold(strings.TrimSpace(s), "none") {
		payload["tool_choice"] = "none"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	res, fallback, err := c.doStreamRoundHTTP(ctx, chatCompletionsURL(req.BaseURL), req.APIKey, body, req.Reasoning, runID, false, suppressRunInfo, emit)
	if fallback {
		rbody, rerr := json.Marshal(respPayload)
		if rerr != nil {
			return nil, rerr
		}
		res, _, err = c.doStreamRoundHTTP(ctx, llmwire.ResponsesURL(req.BaseURL), req.APIKey, rbody, req.Reasoning, runID, true, suppressRunInfo, emit)
	}
	return res, err
}

func (c *Client) doStreamRoundHTTP(ctx context.Context, targetURL, apiKey string, body []byte, reasoning bool, runID string, isResponses, suppressRunInfo bool, emit func(StreamEvent) error) (*streamRoundResult, bool, error) {
	cb := c.circuitBreakerFor(targetURL)
	if cb != nil && !cb.Allow() {
		return nil, false, ErrCircuitOpen
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		if cb != nil && !errors.Is(err, context.Canceled) {
			cb.RecordFailure()
		}
		return nil, false, err
	}
	defer resp.Body.Close()

	if cb != nil {
		if llmwire.IsCircuitFailureStatus(resp.StatusCode) {
			cb.RecordFailure()
		} else {
			cb.RecordSuccess()
		}
	}

	if resp.StatusCode == 429 {
		return nil, false, fmt.Errorf("模型调用过于频繁，请稍后再试")
	}
	if GatewayFailoverCodes[resp.StatusCode] {
		return nil, false, &HTTPStatusError{StatusCode: resp.StatusCode, Body: fmt.Sprintf("网关错误 %d", resp.StatusCode)}
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		rawStr := string(raw)
		safeBody := SanitizeUpstreamError(rawStr, upstreamErrMaxLen)
		if !isResponses && llmwire.ShouldFallbackToResponses(resp.StatusCode, rawStr) {
			return nil, true, &HTTPStatusError{StatusCode: resp.StatusCode, Body: safeBody}
		}
		return nil, false, &HTTPStatusError{StatusCode: resp.StatusCode, Body: safeBody}
	}

	result := &streamRoundResult{}
	if !suppressRunInfo && emit != nil {
		if err := emit(StreamEvent{Type: "run_info", RunID: runID}); err != nil {
			return result, false, err
		}
		result.RunInfoSent = true
	}

	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "event-stream") {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxLLMResponseBytes))
		if rerr != nil {
			return result, false, rerr
		}
		env, derr := llmwire.DecodeNonStreamEnvelope(raw)
		if derr != nil {
			return result, false, derr
		}
		for _, tc := range env.ToolCalls {
			result.ToolCalls = append(result.ToolCalls, ToolCall{
				ID:       tc.ID,
				Type:     tc.Type,
				Function: ToolCallFunction(tc.Function),
			})
		}
		if env.Usage != nil {
			result.Metrics = usageMetrics(&usagePayload{
				PromptTokens:     env.Usage.PromptTokens,
				CompletionTokens: env.Usage.CompletionTokens,
				TotalTokens:      env.Usage.TotalTokens,
			})
		}
		if env.Reasoning != "" && reasoning {
			result.Reasoning = env.Reasoning
			result.Streamed = true
			if emit != nil {
				if err := emit(StreamEvent{Type: "reasoning", Content: env.Reasoning}); err != nil {
					return result, false, err
				}
			}
		}
		result.Content = env.Content
		if len(result.ToolCalls) == 0 {
			if env.Content != "" {
				result.Streamed = true
				if emit != nil {
					if err := emit(StreamEvent{Type: "content", Content: env.Content}); err != nil {
						return result, false, err
					}
				}
			}
			if env.FinishReason == "length" {
				return result, false, fmt.Errorf("模型输出被截断(finish_reason=length)")
			}
		}
		return result, false, nil
	}

	if isResponses {
		return result, false, readResponsesRoundSSE(ctx, resp.Body, reasoning, emit, result)
	}
	return result, false, readChatRoundSSE(ctx, resp.Body, reasoning, emit, result)
}

func readChatRoundSSE(ctx context.Context, body io.Reader, reasoning bool, emit func(StreamEvent) error, result *streamRoundResult) error {
	toolCallsByIdx := make(map[int]*ToolCall)
	nextToolIdx := 0

	sawDone, rerr := llmwire.ReadSSEFrames(ctx, body, func(frame llmwire.SSEFrame) error {
		data := strings.TrimSpace(frame.Data)
		if data == "" {
			return nil
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil //nolint:nilerr // 忽略单帧解析异常，继续读取后续 SSE 帧
		}
		if chunk.Usage != nil {
			result.Metrics = usageMetrics(chunk.Usage)
		}
		if len(chunk.Choices) == 0 {
			return nil
		}
		delta := chunk.Choices[0].Delta
		reasonDelta := delta.ReasoningContent
		if reasonDelta == "" {
			reasonDelta = delta.Reasoning
		}
		if reasonDelta != "" && reasoning {
			result.Reasoning += reasonDelta
			result.Streamed = true
			if emit != nil {
				if err := emit(StreamEvent{Type: "reasoning", Content: reasonDelta}); err != nil {
					return err
				}
			}
		}
		if delta.Content != "" {
			result.Content += delta.Content
			result.Streamed = true
			if emit != nil {
				if err := emit(StreamEvent{Type: "content", Content: delta.Content}); err != nil {
					return err
				}
			}
		}
		for _, tcDelta := range delta.ToolCalls {
			idx := 0
			if tcDelta.Index != nil {
				idx = *tcDelta.Index
				if idx >= nextToolIdx {
					nextToolIdx = idx + 1
				}
			} else if tcDelta.ID != "" || nextToolIdx == 0 {
				idx = nextToolIdx
				nextToolIdx++
			} else {
				idx = nextToolIdx - 1
			}
			slot := toolCallsByIdx[idx]
			if slot == nil {
				slot = &ToolCall{Type: "function"}
				toolCallsByIdx[idx] = slot
			}
			if tcDelta.ID != "" {
				slot.ID = tcDelta.ID
			}
			if tcDelta.Type != "" {
				slot.Type = tcDelta.Type
			}
			if tcDelta.Function.Name != "" {
				slot.Function.Name += tcDelta.Function.Name
			}
			if tcDelta.Function.Arguments != "" {
				slot.Function.Arguments += tcDelta.Function.Arguments
			}
		}
		return nil
	})
	result.ToolCalls = collectOrderedToolCalls(toolCallsByIdx)
	if rerr != nil && (!errors.Is(rerr, llmwire.ErrSSEIncomplete) || len(result.ToolCalls) == 0) {
		switch {
		case errors.Is(rerr, llmwire.ErrSSEIncomplete):
			return fmt.Errorf("模型输出被截断(incomplete): %w", rerr)
		case errors.Is(rerr, llmwire.ErrSSETruncated):
			return fmt.Errorf("模型流式响应异常中断: %w", rerr)
		default:
			return rerr
		}
	}
	if !sawDone {
		return fmt.Errorf("模型流式响应异常中断: %w", llmwire.ErrSSETruncated)
	}
	return nil
}

func readResponsesRoundSSE(ctx context.Context, body io.Reader, reasoning bool, emit func(StreamEvent) error, result *streamRoundResult) error {
	toolCallsByIdx := make(map[int]*ToolCall)
	toolCallsByItemID := make(map[string]*ToolCall)
	nextIdx := 0
	var sawTextDelta bool
	var fallbackText string
	var streamErr error

	sawDone, rerr := llmwire.ReadSSEFrames(ctx, body, func(frame llmwire.SSEFrame) error {
		trimmed := strings.TrimSpace(frame.Data)
		if trimmed == "" {
			return nil
		}
		var ev struct {
			Type        string `json:"type"`
			OutputIndex *int   `json:"output_index"`
			ItemID      string `json:"item_id"`
			Delta       string `json:"delta"`
			Arguments   string `json:"arguments"`
			Item        *struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"item"`
			Response *struct {
				Output []struct {
					Type      string `json:"type"`
					ID        string `json:"id"`
					CallID    string `json:"call_id"`
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"output"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(trimmed), &ev) == nil {
			switch ev.Type {
			case "response.output_item.added", "response.output_item.done":
				if ev.Item != nil && ev.Item.Type == "function_call" {
					idx := nextIdx
					if ev.OutputIndex != nil {
						idx = *ev.OutputIndex
						if idx >= nextIdx {
							nextIdx = idx + 1
						}
					} else {
						nextIdx++
					}
					slot := toolCallsByIdx[idx]
					if slot == nil && ev.Item.ID != "" {
						slot = toolCallsByItemID[ev.Item.ID]
					}
					if slot == nil {
						slot = &ToolCall{Type: "function"}
						toolCallsByIdx[idx] = slot
					}
					if ev.Item.ID != "" {
						toolCallsByItemID[ev.Item.ID] = slot
					}
					callID := strings.TrimSpace(ev.Item.CallID)
					if callID == "" {
						callID = strings.TrimSpace(ev.Item.ID)
					}
					if callID != "" {
						slot.ID = callID
					}
					if ev.Item.Name != "" {
						slot.Function.Name = ev.Item.Name
					}
					if ev.Item.Arguments != "" {
						slot.Function.Arguments = ev.Item.Arguments
					}
				}
			case "response.function_call_arguments.delta":
				var slot *ToolCall
				if ev.ItemID != "" {
					slot = toolCallsByItemID[ev.ItemID]
				}
				if slot == nil && ev.OutputIndex != nil {
					slot = toolCallsByIdx[*ev.OutputIndex]
				}
				if slot != nil {
					slot.Function.Arguments += ev.Delta
				}
			case "response.function_call_arguments.done":
				var slot *ToolCall
				if ev.ItemID != "" {
					slot = toolCallsByItemID[ev.ItemID]
				}
				if slot == nil && ev.OutputIndex != nil {
					slot = toolCallsByIdx[*ev.OutputIndex]
				}
				if slot != nil && ev.Arguments != "" {
					slot.Function.Arguments = ev.Arguments
				}
			case "response.completed", "response.incomplete":
				if ev.Response != nil && len(toolCallsByIdx) == 0 {
					for i, item := range ev.Response.Output {
						if item.Type != "function_call" {
							continue
						}
						callID := strings.TrimSpace(item.CallID)
						if callID == "" {
							callID = strings.TrimSpace(item.ID)
						}
						toolCallsByIdx[i] = &ToolCall{
							ID:       callID,
							Type:     "function",
							Function: ToolCallFunction{Name: item.Name, Arguments: item.Arguments},
						}
					}
				}
			}
		}

		delta, ok := llmwire.ParseResponsesSSELine(trimmed)
		if !ok {
			return nil
		}
		if delta.Error != "" {
			streamErr = errors.New(delta.Error)
			return streamErr
		}
		if delta.Usage != nil {
			result.Metrics = usageMetrics(&usagePayload{
				PromptTokens:     delta.Usage.PromptTokens,
				CompletionTokens: delta.Usage.CompletionTokens,
				TotalTokens:      delta.Usage.TotalTokens,
			})
		}
		if delta.Reasoning != "" && reasoning {
			result.Reasoning += delta.Reasoning
			result.Streamed = true
			if emit != nil {
				if err := emit(StreamEvent{Type: "reasoning", Content: delta.Reasoning}); err != nil {
					return err
				}
			}
		}
		if delta.Content != "" {
			sawTextDelta = true
			result.Content += delta.Content
			result.Streamed = true
			if emit != nil {
				if err := emit(StreamEvent{Type: "content", Content: delta.Content}); err != nil {
					return err
				}
			}
		}
		if delta.FullText != "" && !sawTextDelta {
			fallbackText = delta.FullText
		}
		return nil
	})

	result.ToolCalls = collectOrderedToolCalls(toolCallsByIdx)
	if !sawTextDelta && fallbackText != "" && len(result.ToolCalls) == 0 && streamErr == nil {
		result.Content = fallbackText
		result.Streamed = true
		if emit != nil {
			if err := emit(StreamEvent{Type: "content", Content: fallbackText}); err != nil {
				return err
			}
		}
	}
	if streamErr != nil {
		return streamErr
	}
	if rerr != nil && (!errors.Is(rerr, llmwire.ErrSSEIncomplete) || len(result.ToolCalls) == 0) {
		switch {
		case errors.Is(rerr, llmwire.ErrSSEIncomplete):
			return fmt.Errorf("模型输出被截断(incomplete): %w", rerr)
		case errors.Is(rerr, llmwire.ErrSSETruncated):
			return fmt.Errorf("模型流式响应异常中断: %w", rerr)
		default:
			return rerr
		}
	}
	if !sawDone {
		return fmt.Errorf("模型流式响应异常中断: %w", llmwire.ErrSSETruncated)
	}
	return nil
}

func collectOrderedToolCalls(byIdx map[int]*ToolCall) []ToolCall {
	if len(byIdx) == 0 {
		return nil
	}
	keys := make([]int, 0, len(byIdx))
	for k := range byIdx {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make([]ToolCall, 0, len(keys))
	for _, k := range keys {
		tc := byIdx[k]
		if tc == nil || strings.TrimSpace(tc.Function.Name) == "" {
			continue
		}
		out = append(out, *tc)
	}
	return out
}

type usagePayload struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func usageMetrics(u *usagePayload) map[string]interface{} {
	if u == nil {
		return nil
	}
	return map[string]interface{}{
		"inputTokens":  u.PromptTokens,
		"outputTokens": u.CompletionTokens,
		"totalTokens":  u.TotalTokens,
	}
}

func NewStreamClient(timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	return &Client{
		http:     httpx.NewLLMHTTPClient(timeout),
		breakers: map[string]*llmwire.CircuitBreaker{},
	}
}
