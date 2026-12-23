package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	Type      string                 `json:"type"`
	SessionID string                 `json:"session_id,omitempty"`
	RunID     string                 `json:"run_id,omitempty"`
	Content   string                 `json:"content,omitempty"`
	Error     string                 `json:"error,omitempty"`
	Metrics   map[string]interface{} `json:"metrics,omitempty"`
	Meta      map[string]interface{} `json:"meta,omitempty"`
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
		if delta.ReasoningContent != "" && reasoning {
			result.Reasoning += delta.ReasoningContent
			if emit != nil {
				if err := emit(StreamEvent{Type: "reasoning", Content: delta.ReasoningContent}); err != nil {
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

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *usagePayload `json:"usage"`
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
