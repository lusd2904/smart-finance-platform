package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/llmwire"
)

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
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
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
		"model":       model,
		"temperature": temperature,
		"messages":    messages,
		"stream":      false,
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
	temp := req.Temperature
	respPayload := llmwire.BuildResponsesPayload(req.Model, chatMessagesToAny(req.Messages), &temp, req.MaxTokens, true, nil, nil)
	if llmwire.IsResponsesURL(req.BaseURL) {
		body, err := json.Marshal(respPayload)
		if err != nil {
			return nil, err
		}
		res, _, err := c.doStreamHTTP(ctx, llmwire.ResponsesURL(req.BaseURL), req.APIKey, body, req.Reasoning, runID, true, emit)
		return res, err
	}
	payload := map[string]interface{}{
		"model":       req.Model,
		"temperature": req.Temperature,
		"stream":      true,
		"messages":    req.Messages,
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	res, fallback, err := c.doStreamHTTP(ctx, chatCompletionsURL(req.BaseURL), req.APIKey, body, req.Reasoning, runID, false, emit)
	if fallback {
		rbody, merr := json.Marshal(respPayload)
		if merr != nil {
			return nil, merr
		}
		res, _, err = c.doStreamHTTP(ctx, llmwire.ResponsesURL(req.BaseURL), req.APIKey, rbody, req.Reasoning, runID, true, emit)
	}
	return res, err
}

func (c *Client) doStreamHTTP(ctx context.Context, url, apiKey string, body []byte, reasoning bool, runID string, isResponses bool, emit func(StreamEvent) error) (*StreamResult, bool, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		return nil, false, fmt.Errorf("模型调用过于频繁，请稍后再试")
	}
	if GatewayFailoverCodes[resp.StatusCode] {
		return nil, false, fmt.Errorf("网关错误 %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		rawStr := string(raw)
		if !isResponses && llmwire.ShouldFallbackToResponses(resp.StatusCode, rawStr) {
			return nil, true, fmt.Errorf("http %d: %s", resp.StatusCode, truncate(rawStr, 500))
		}
		return nil, false, fmt.Errorf("http %d: %s", resp.StatusCode, truncate(rawStr, 500))
	}

	if err := emit(StreamEvent{Type: "run_info", RunID: runID}); err != nil {
		return nil, false, err
	}

	result := &StreamResult{}
	if !strings.Contains(resp.Header.Get("Content-Type"), "event-stream") {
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
			if err := emit(StreamEvent{Type: "reasoning", Content: env.Reasoning}); err != nil {
				return result, false, err
			}
		}
		if env.Content != "" {
			result.Content = env.Content
			if err := emit(StreamEvent{Type: "content", Content: env.Content}); err != nil {
				return result, false, err
			}
		}
		if env.Usage != nil {
			result.Metrics = usageMetrics(&usagePayload{PromptTokens: env.Usage.PromptTokens, CompletionTokens: env.Usage.CompletionTokens, TotalTokens: env.Usage.TotalTokens})
			_ = emit(StreamEvent{Type: "metrics", Metrics: result.Metrics})
		}
		return result, false, nil
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return result, false, ctx.Err()
		default:
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		if isResponses {
			delta, ok := llmwire.ParseResponsesSSELine(data)
			if !ok {
				continue
			}
			if delta.Error != "" {
				return result, false, fmt.Errorf("%s", delta.Error)
			}
			if delta.Usage != nil {
				result.Metrics = usageMetrics(&usagePayload{PromptTokens: delta.Usage.PromptTokens, CompletionTokens: delta.Usage.CompletionTokens, TotalTokens: delta.Usage.TotalTokens})
			}
			if delta.Reasoning != "" && reasoning {
				result.Reasoning += delta.Reasoning
				if err := emit(StreamEvent{Type: "reasoning", Content: delta.Reasoning}); err != nil {
					return result, false, err
				}
			}
			if delta.Content != "" {
				result.Content += delta.Content
				if err := emit(StreamEvent{Type: "content", Content: delta.Content}); err != nil {
					return result, false, err
				}
			}
			if delta.Done {
				break
			}
			continue
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil {
			result.Metrics = usageMetrics(chunk.Usage)
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		if delta.ReasoningContent != "" && reasoning {
			result.Reasoning += delta.ReasoningContent
			if err := emit(StreamEvent{Type: "reasoning", Content: delta.ReasoningContent}); err != nil {
				return result, false, err
			}
		}
		if delta.Content != "" {
			result.Content += delta.Content
			if err := emit(StreamEvent{Type: "content", Content: delta.Content}); err != nil {
				return result, false, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return result, false, err
	}
	if result.Metrics != nil {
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
		return "", &HTTPStatusError{StatusCode: status, Body: truncate(string(rawBytes), 500)}
	}
	env, err := llmwire.DecodeNonStreamEnvelope(rawBytes)
	if err != nil {
		if err.Error() == "模型返回为空" {
			return "", err
		}
		return "", fmt.Errorf("解析模型响应失败")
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
	return &Client{http: httpx.NewLLMHTTPClient(timeout)}
}
