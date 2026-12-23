package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/llmwire"
)

const (
	defaultToolMaxRounds  = 3
	maxToolResultRunes    = 4000
	toolFinalSynthesisMsg = "工具信息已采集完毕，请立即基于以上工具返回数据给出完整、准确、简洁的最终回答，不要再调用任何工具。"
)

// ToolDef describes an OpenAI-compatible function tool schema.
type ToolDef struct {
	Type     string          `json:"type"`
	Function ToolFunctionDef `json:"function"`
}

// ToolFunctionDef describes a tool name, purpose, and JSON Schema parameters.
type ToolFunctionDef struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Parameters  map[string]interface{} `json:"parameters"`
}

// ToolCall represents a single model-issued function call request.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction holds the invoked function name and JSON-encoded arguments.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolExecutor executes one named read-only tool call with JSON arguments.
type ToolExecutor func(ctx context.Context, name string, argsJSON string) (string, error)

// IsToolsUnsupportedError detects upstream OpenAI-compatible gateways that reject tools/tool_choice.
func IsToolsUnsupportedError(err error) bool {
	if err == nil {
		return false
	}
	var statusErr *HTTPStatusError
	if errors.As(err, &statusErr) {
		if statusErr.StatusCode == 401 || statusErr.StatusCode == 403 || statusErr.StatusCode == 429 || statusErr.StatusCode >= 500 {
			return false
		}
		if statusErr.StatusCode == 400 || statusErr.StatusCode == 404 || statusErr.StatusCode == 422 {
			body := strings.ToLower(statusErr.Body)
			for _, kw := range []string{"tool", "function", "unsupported", "unrecognized", "unknown field", "not supported", "not allowed", "extra inputs"} {
				if strings.Contains(body, kw) {
					return true
				}
			}
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "tools") && (strings.Contains(msg, "unsupported") || strings.Contains(msg, "not support") || strings.Contains(msg, "unrecognized"))
}

func stripToolsFromRequest(req StreamRequest) StreamRequest {
	clean := req
	clean.Tools = nil
	clean.ToolChoice = nil
	filtered := make([]ChatMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		if m.Role == "tool" || len(m.ToolCalls) > 0 {
			continue
		}
		filtered = append(filtered, m)
	}
	clean.Messages = filtered
	return clean
}

// completeChatRound executes a single non-streaming round with optional Tools.
func (c *Client) completeChatRound(ctx context.Context, req StreamRequest) (string, []ToolCall, *usagePayload, string, error) {
	status, _, rawBytes, err := c.postChatOrResponses(ctx, req.BaseURL, req.APIKey, req.Model, chatMessagesToAny(req.Messages), req.Temperature, req.MaxTokens, toolsToAny(req.Tools), req.ToolChoice)
	if err != nil {
		if status > 0 {
			return "", nil, nil, "", fmt.Errorf("读取模型响应失败: %w", err)
		}
		return "", nil, nil, "", err
	}
	if status >= 400 {
		return "", nil, nil, "", &HTTPStatusError{StatusCode: status, Body: truncate(string(rawBytes), 500)}
	}
	env, err := llmwire.DecodeNonStreamEnvelope(rawBytes)
	if err != nil {
		if err.Error() == "模型返回为空" {
			return "", nil, nil, "", err
		}
		return "", nil, nil, "", fmt.Errorf("解析模型响应失败")
	}
	toolCalls := make([]ToolCall, 0, len(env.ToolCalls))
	for _, tc := range env.ToolCalls {
		toolCalls = append(toolCalls, ToolCall{
			ID:       tc.ID,
			Type:     tc.Type,
			Function: ToolCallFunction{Name: tc.Function.Name, Arguments: tc.Function.Arguments},
		})
	}
	var usage *usagePayload
	if env.Usage != nil {
		usage = &usagePayload{
			PromptTokens:     env.Usage.PromptTokens,
			CompletionTokens: env.Usage.CompletionTokens,
			TotalTokens:      env.Usage.TotalTokens,
		}
	}
	if env.FinishReason == "length" && len(toolCalls) == 0 {
		return "", nil, nil, env.FinishReason, fmt.Errorf("模型输出被截断(finish_reason=length)")
	}
	return env.Content, toolCalls, usage, env.FinishReason, nil
}

// executeToolCalls bounds parallel work and stores each result at its original call index.
func executeToolCalls(ctx context.Context, calls []ToolCall, exec ToolExecutor, event func(int, ToolCall, string, bool) error) ([]string, error) {
	results := make([]string, len(calls))
	if len(calls) <= 1 {
		for i, tc := range calls {
			if event != nil {
				if err := event(i, tc, "running", false); err != nil {
					return nil, err
				}
			}
			out, err := exec(ctx, tc.Function.Name, tc.Function.Arguments)
			if err != nil {
				b, _ := json.Marshal(map[string]string{"error": err.Error()})
				out = string(b)
			}
			results[i] = out
			if event != nil {
				if e := event(i, tc, "done", err == nil); e != nil {
					return nil, e
				}
			}
		}
		return results, nil
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, tc := range calls {
		if workCtx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(i int, tc ToolCall) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-workCtx.Done():
				return
			}
			defer func() { <-sem }()
			if event != nil {
				mu.Lock()
				e := event(i, tc, "running", false)
				if e != nil && firstErr == nil {
					firstErr = e
					cancel()
				}
				mu.Unlock()
				if e != nil {
					return
				}
			}
			out, err := exec(workCtx, tc.Function.Name, tc.Function.Arguments)
			if err != nil {
				b, _ := json.Marshal(map[string]string{"error": err.Error()})
				out = string(b)
			}
			results[i] = out
			if event != nil {
				mu.Lock()
				e := event(i, tc, "done", err == nil)
				if e != nil && firstErr == nil {
					firstErr = e
					cancel()
				}
				mu.Unlock()
			}
		}(i, tc)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

// CompleteChatWithTools runs up to maxRounds (default 3) read-only tool-calling rounds,
// gracefully falling back to plain CompleteChat if the upstream gateway rejects `tools`.
func (c *Client) CompleteChatWithTools(ctx context.Context, req StreamRequest, exec ToolExecutor, maxRounds int) (string, error) {
	if len(req.Tools) == 0 || exec == nil {
		return c.CompleteChat(ctx, stripToolsFromRequest(req))
	}
	if maxRounds <= 0 || maxRounds > 5 {
		maxRounds = defaultToolMaxRounds
	}

	msgs := append([]ChatMessage(nil), req.Messages...)
	for round := 0; round < maxRounds; round++ {
		roundReq := req
		roundReq.Messages = msgs
		content, toolCalls, _, _, err := c.completeChatRound(ctx, roundReq)
		if err != nil {
			if round == 0 && IsToolsUnsupportedError(err) {
				return c.CompleteChat(ctx, stripToolsFromRequest(req))
			}
			return "", err
		}
		if len(toolCalls) == 0 {
			return content, nil
		}
		msgs = append(msgs, ChatMessage{
			Role:      "assistant",
			Content:   content,
			ToolCalls: toolCalls,
		})
		results, runErr := executeToolCalls(ctx, toolCalls, exec, nil)
		if runErr != nil {
			return "", runErr
		}
		for i, tc := range toolCalls {
			msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: ClipRunes(results[i], maxToolResultRunes)})
		}
	}

	finalReq := stripToolsFromRequest(req)
	// Preserve original non-tool history + appended assistant/tool chain for synthesis
	finalReq.Messages = append(append([]ChatMessage(nil), msgs...), ChatMessage{
		Role:    "user",
		Content: toolFinalSynthesisMsg,
	})
	// Keep raw payload via completeChatRound without Tools so server never rejects tool/tool_calls roles
	content, _, _, _, err := c.completeChatRound(ctx, finalReq)
	return content, err
}

// StreamChatWithTools runs read-only tool-calling rounds emitting StreamEvent{Type:"tool_call"} events,
// then streams the final answer cleanly, falling back to plain StreamChat when tools are unsupported.
func (c *Client) StreamChatWithTools(ctx context.Context, req StreamRequest, runID string, exec ToolExecutor, maxRounds int, emit func(StreamEvent) error) (*StreamResult, error) {
	if len(req.Tools) == 0 || exec == nil {
		return c.StreamChat(ctx, stripToolsFromRequest(req), runID, emit)
	}
	if maxRounds <= 0 || maxRounds > 5 {
		maxRounds = defaultToolMaxRounds
	}

	msgs := append([]ChatMessage(nil), req.Messages...)
	runInfoSent := false
	for round := 0; round < maxRounds; round++ {
		roundReq := req
		roundReq.Messages = msgs
		content, toolCalls, usage, _, err := c.completeChatRound(ctx, roundReq)
		if err != nil {
			if round == 0 && IsToolsUnsupportedError(err) {
				return c.StreamChat(ctx, stripToolsFromRequest(req), runID, emit)
			}
			return nil, err
		}
		if !runInfoSent && emit != nil {
			if eerr := emit(StreamEvent{Type: "run_info", RunID: runID}); eerr != nil {
				return nil, eerr
			}
			runInfoSent = true
		}
		if len(toolCalls) == 0 {
			if content != "" && emit != nil {
				if eerr := emit(StreamEvent{Type: "content", Content: content}); eerr != nil {
					return nil, eerr
				}
			}
			var metricsMap map[string]interface{}
			if usage != nil {
				metricsMap = usageMetrics(usage)
			}
			if metricsMap != nil && emit != nil {
				_ = emit(StreamEvent{Type: "metrics", Metrics: metricsMap})
			}
			return &StreamResult{
				Content: content,
				Metrics: metricsMap,
			}, nil
		}

		msgs = append(msgs, ChatMessage{
			Role:      "assistant",
			Content:   content,
			ToolCalls: toolCalls,
		})
		results, runErr := executeToolCalls(ctx, toolCalls, exec, func(i int, tc ToolCall, status string, ok bool) error {
			if emit == nil {
				return nil
			}
			meta := map[string]interface{}{"name": tc.Function.Name, "status": status, "round": round + 1}
			if status == "running" {
				meta["arguments"] = ClipRunes(strings.TrimSpace(tc.Function.Arguments), 240)
			} else {
				meta["ok"] = ok
			}
			return emit(StreamEvent{Type: "tool_call", Content: tc.Function.Name, Meta: meta})
		})
		if runErr != nil {
			return nil, runErr
		}
		for i, tc := range toolCalls {
			msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: ClipRunes(results[i], maxToolResultRunes)})
		}
	}

	finalReq := req
	finalReq.Tools = nil
	finalReq.ToolChoice = nil
	finalReq.Messages = append(append([]ChatMessage(nil), msgs...), ChatMessage{
		Role:    "user",
		Content: toolFinalSynthesisMsg,
	})
	return c.StreamChatWithMessagesPayload(ctx, finalReq, runID, emit)
}

// StreamChatWithMessagesPayload streams chat completions preserving full ChatMessage fields (tool roles)
// with automatic /responses compatibility.
func (c *Client) StreamChatWithMessagesPayload(ctx context.Context, req StreamRequest, runID string, emit func(StreamEvent) error) (*StreamResult, error) {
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
	url := chatCompletionsURL(req.BaseURL)
	payload := map[string]interface{}{
		"model":          req.Model,
		"messages":       req.Messages,
		"temperature":    req.Temperature,
		"stream":         true,
		"stream_options": map[string]interface{}{"include_usage": true},
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	res, fallback, err := c.doStreamHTTP(ctx, url, req.APIKey, body, req.Reasoning, runID, false, emit)
	if fallback {
		rbody, merr := json.Marshal(respPayload)
		if merr != nil {
			return nil, merr
		}
		res, _, err = c.doStreamHTTP(ctx, llmwire.ResponsesURL(req.BaseURL), req.APIKey, rbody, req.Reasoning, runID, true, emit)
	}
	return res, err
}
