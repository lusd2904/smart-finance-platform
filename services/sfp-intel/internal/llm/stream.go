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
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	return url
}

func (c *Client) StreamChat(ctx context.Context, req StreamRequest, runID string, emit func(StreamEvent) error) (*StreamResult, error) {
	url := chatCompletionsURL(req.BaseURL)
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
	return c.doStreamHTTP(ctx, url, req.APIKey, body, req.Reasoning, runID, emit)
}

func (c *Client) doStreamHTTP(ctx context.Context, url, apiKey string, body []byte, reasoning bool, runID string, emit func(StreamEvent) error) (*StreamResult, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == 429 {
		return nil, fmt.Errorf("模型调用过于频繁，请稍后再试")
	}
	if GatewayFailoverCodes[resp.StatusCode] {
		return nil, fmt.Errorf("网关错误 %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return nil, fmt.Errorf("http %d: %s", resp.StatusCode, truncate(string(raw), 500))
	}

	if err := emit(StreamEvent{Type: "run_info", RunID: runID}); err != nil {
		return nil, err
	}

	result := &StreamResult{}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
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
				return result, err
			}
		}
		if delta.Content != "" {
			result.Content += delta.Content
			if err := emit(StreamEvent{Type: "content", Content: delta.Content}); err != nil {
				return result, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return result, err
	}
	if result.Metrics != nil {
		_ = emit(StreamEvent{Type: "metrics", Metrics: result.Metrics})
	}
	return result, nil
}

func (c *Client) CompleteChat(ctx context.Context, req StreamRequest) (string, error) {
	url := strings.TrimRight(req.BaseURL, "/")
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	payload := map[string]interface{}{
		"model":       req.Model,
		"temperature": req.Temperature,
		"messages":    req.Messages,
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Authorization", "Bearer "+req.APIKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxLLMResponseBytes))
	if err != nil {
		return "", fmt.Errorf("读取模型响应失败: %w", err)
	}
	if resp.StatusCode >= 400 {
		return "", &HTTPStatusError{StatusCode: resp.StatusCode, Body: truncate(string(rawBytes), 500)}
	}
	var data struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawBytes, &data); err != nil {
		return "", fmt.Errorf("解析模型响应失败")
	}
	if len(data.Choices) == 0 {
		return "", fmt.Errorf("模型返回为空")
	}
	if data.Choices[0].FinishReason == "length" {
		return "", fmt.Errorf("模型输出被截断(finish_reason=length)")
	}
	return data.Choices[0].Message.Content, nil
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
