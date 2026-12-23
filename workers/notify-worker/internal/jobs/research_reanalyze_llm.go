package jobs

// research_reanalyze LLM conversation, streaming, and JSON validation helpers.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/llmwire"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

var rrLLMHTTP = httpx.NewLLMHTTPClient(430 * time.Second)

type rrHTTPStatusError struct {
	code int
	body string
}

func (e *rrHTTPStatusError) Error() string {
	return fmt.Sprintf("http %d: %s", e.code, rrTrunc(e.body, 300))
}

func rrChat(ctx context.Context, baseURL, apiKey, model string, messages []map[string]string, temp float64, maxTokens int, extra map[string]interface{}, stream bool) (string, rrUsage, error) {
	useResponses := llmwire.IsResponsesURL(baseURL)
	chatURL := llmwire.ChatCompletionsURL(baseURL)
	respURL := llmwire.ResponsesURL(baseURL)
	// 流式调用：sub2api 在 Cloudflare 后面，非流式长输出会 524 超时
	req := map[string]interface{}{"model": model, "messages": messages, "max_tokens": maxTokens}
	if !llmwire.IsReasoningModel(model) {
		req["temperature"] = temp
	}
	if stream {
		req["stream"] = true
		req["stream_options"] = map[string]interface{}{"include_usage": true}
	}
	for k, v := range extra { // research_prompt.params_json.extra_body，可在库里调参
		req[k] = v
	}
	chatBody, _ := json.Marshal(req)
	tVal := temp
	respReq := llmwire.BuildResponsesPayload(model, llmwire.StringMessagesToAny(messages), &tVal, maxTokens, stream, nil, nil, extra)
	respBody, _ := json.Marshal(respReq)

	var lastErr error
	var waitNext time.Duration
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			if waitNext <= 0 {
				waitNext = 5 * time.Second
			}
			if err := ctxutil.Sleep(ctx, waitNext); err != nil {
				return "", rrUsage{}, err
			}
		}
		targetURL, body := chatURL, chatBody
		if useResponses {
			targetURL, body = respURL, respBody
		}
		content, u, retry, wait, err := rrChatStream(ctx, targetURL, apiKey, body, useResponses)
		if err != nil && !useResponses {
			if httpErr, ok := err.(*rrHTTPStatusError); ok && llmwire.ShouldFallbackToResponses(httpErr.code, httpErr.body) {
				useResponses = true
				content, u, retry, wait, err = rrChatStream(ctx, respURL, apiKey, respBody, true)
			}
		}
		if err == nil {
			if strings.TrimSpace(content) == "" {
				return "", u, fmt.Errorf("empty model response")
			}
			return content, u, nil
		}
		lastErr = err
		waitNext = wait
		if !retry {
			return "", u, err
		}
	}
	return "", rrUsage{}, lastErr
}

func rrChatStream(ctx context.Context, url, apiKey string, body []byte, isResponses bool) (string, rrUsage, bool, time.Duration, error) {
	cctx, cancel := context.WithTimeout(ctx, 420*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", rrUsage{}, false, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := rrLLMHTTP.Do(req)
	if err != nil {
		return "", rrUsage{}, true, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		e := &rrHTTPStatusError{code: resp.StatusCode, body: string(raw)}
		var wait time.Duration
		if ra, perr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); perr == nil && ra > 0 && ra <= 60 {
			wait = time.Duration(ra) * time.Second
		}
		return "", rrUsage{}, resp.StatusCode == 429 || resp.StatusCode >= 500, wait, e
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "event-stream") {
		// 网关不支持流式时退回整包 JSON
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if rerr != nil {
			return "", rrUsage{}, true, 0, fmt.Errorf("read response: %w", rerr)
		}
		env, err := llmwire.DecodeNonStreamEnvelope(raw)
		if err != nil {
			return "", rrUsage{}, false, 0, err
		}
		var u rrUsage
		if env.Usage != nil {
			u = rrUsage{Prompt: env.Usage.PromptTokens, Completion: env.Usage.CompletionTokens}
		}
		if env.FinishReason == "length" {
			return env.Content, u, false, 0, fmt.Errorf("输出被截断(finish_reason=length)")
		}
		return env.Content, u, false, 0, nil
	}
	var sb strings.Builder
	var u rrUsage
	finish := ""
	sawDone := false
	reasoning := 0
	started := time.Now()
	if isResponses {
		env, done, rerr := llmwire.ReadResponsesSSE(cctx, resp.Body, func(delta llmwire.SSEDelta) error {
			sb.WriteString(delta.Content)
			reasoning += len([]rune(delta.Reasoning))
			if delta.FinishReason != "" {
				finish = delta.FinishReason
			}
			if delta.Usage != nil {
				u.Prompt, u.Completion = delta.Usage.PromptTokens, delta.Usage.CompletionTokens
			}
			return nil
		})
		sawDone = done
		if env.Usage != nil && u.Prompt == 0 && u.Completion == 0 {
			u.Prompt, u.Completion = env.Usage.PromptTokens, env.Usage.CompletionTokens
		}
		if rerr != nil {
			if errors.Is(rerr, llmwire.ErrSSEIncomplete) {
				diag := fmt.Sprintf("elapsed=%ds content=%d reasoning=%d finish=%q done=%v", int(time.Since(started).Seconds()), len([]rune(sb.String())), reasoning, finish, sawDone)
				return sb.String(), u, false, 0, fmt.Errorf("输出被截断(%s)", diag)
			}
			if errors.Is(rerr, llmwire.ErrSSETruncated) {
				diag := fmt.Sprintf("elapsed=%ds content=%d reasoning=%d finish=%q done=%v", int(time.Since(started).Seconds()), len([]rune(sb.String())), reasoning, finish, sawDone)
				return sb.String(), u, true, 0, fmt.Errorf("流中断(%s)", diag)
			}
			return sb.String(), u, false, 0, rerr
		}
	} else {
		var rerr error
		sawDone, rerr = llmwire.ReadSSEFrames(cctx, resp.Body, func(frame llmwire.SSEFrame) error {
			d := strings.TrimSpace(frame.Data)
			if d == "" {
				return nil
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content   string `json:"content"`
						Reasoning string `json:"reasoning_content"`
					} `json:"delta"`
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
				Usage *struct {
					Prompt     int `json:"prompt_tokens"`
					Completion int `json:"completion_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal([]byte(d), &chunk) != nil {
				return nil //nolint:nilerr // 忽略单帧解析异常，继续读取后续 SSE 帧
			}
			for _, c := range chunk.Choices {
				sb.WriteString(c.Delta.Content)
				reasoning += len([]rune(c.Delta.Reasoning))
				if c.FinishReason != nil && *c.FinishReason != "" {
					finish = *c.FinishReason
				}
			}
			if chunk.Usage != nil {
				u.Prompt, u.Completion = chunk.Usage.Prompt, chunk.Usage.Completion
			}
			return nil
		})
		if rerr != nil {
			diag := fmt.Sprintf("elapsed=%ds content=%d reasoning=%d finish=%q done=%v", int(time.Since(started).Seconds()), len([]rune(sb.String())), reasoning, finish, sawDone)
			if errors.Is(rerr, llmwire.ErrSSEIncomplete) {
				return sb.String(), u, false, 0, fmt.Errorf("输出被截断(%s)", diag)
			}
			if errors.Is(rerr, llmwire.ErrSSETruncated) {
				if finish != "" && finish != "length" && strings.TrimSpace(sb.String()) != "" {
					sawDone = true
				} else {
					return sb.String(), u, true, 0, fmt.Errorf("流中断(%s)", diag)
				}
			} else {
				return sb.String(), u, true, 0, fmt.Errorf("stream read: %w", rerr)
			}
		}
	}
	diag := fmt.Sprintf("elapsed=%ds content=%d reasoning=%d finish=%q done=%v", int(time.Since(started).Seconds()), len([]rune(sb.String())), reasoning, finish, sawDone)
	if !sawDone && finish == "" {
		return sb.String(), u, true, 0, fmt.Errorf("流中断(%s)", diag)
	}
	if strings.TrimSpace(sb.String()) == "" {
		return "", u, false, 0, fmt.Errorf("模型无正文输出(%s)", diag)
	}
	if finish == "length" {
		return sb.String(), u, false, 0, fmt.Errorf("输出被截断(%s)", diag)
	}
	return sb.String(), u, false, 0, nil
}

var rrJSONBlockRe = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")

var rrScoreKeys = []string{"valuation", "growth", "moat", "financial_quality", "shareholder_return", "catalyst_sentiment"}

func rrBand(total float64) string {
	switch {
	case total >= 22:
		return "建议买入"
	case total >= 18:
		return "逢低关注"
	case total >= 14:
		return "持有观望"
	default:
		return "不建议买入"
	}
}

// rrValidate 返回 (markdown, json, error)
func rrValidate(content, sym string, prior rrRating, params map[string]interface{}) (string, map[string]interface{}, error) {
	content = llm.StripThinkTags(content)
	ms := rrJSONBlockRe.FindAllStringSubmatchIndex(content, -1)
	if len(ms) == 0 {
		return "", nil, fmt.Errorf("缺少最后的 ```json 代码块")
	}
	last := ms[len(ms)-1]
	js := content[last[2]:last[3]]
	md := strings.TrimSpace(content[:last[0]])
	var j map[string]interface{}
	if err := json.Unmarshal([]byte(js), &j); err != nil {
		repaired := llm.RepairJSON(js)
		if err2 := json.Unmarshal([]byte(repaired), &j); err2 != nil {
			return "", nil, fmt.Errorf("json 解析失败: %w", err)
		}
	}
	errs := []string{}
	if s := strings.ToUpper(strOr(j["symbol"])); s != "" && s != strings.ToUpper(sym) {
		errs = append(errs, "symbol 不一致")
	}
	sc, _ := j["scores"].(map[string]interface{})
	sum := 0.0
	for _, k := range rrScoreKeys {
		v, ok := sc[k].(float64)
		if !ok {
			errs = append(errs, "scores 缺 "+k)
			continue
		}
		if v < 1 || v > 5 || v != math.Trunc(v) {
			errs = append(errs, fmt.Sprintf("scores.%s=%v 不在 1–5 整数", k, v))
		}
		sum += v
	}
	total, ok := j["total_score"].(float64)
	if !ok {
		errs = append(errs, "缺 total_score")
	} else if total != sum {
		errs = append(errs, fmt.Sprintf("分项和 %v ≠ total_score %v", sum, total))
	}
	rating := strOr(j["rating"])
	hard := strings.TrimSpace(strOr(j["hard_flaw"]))
	if hard == "null" || hard == "无" || hard == "<nil>" {
		hard = ""
		j["hard_flaw"] = nil
	}
	exp := rrBand(sum)
	if hard != "" {
		exp = "不建议买入"
	}
	if rating != exp {
		errs = append(errs, fmt.Sprintf("评级 %s 与规则不符（按分数/硬伤应为 %s）", rating, exp))
	}
	sections := []string{"为什么能买", "最大的担忧", "要认清的风险", "操作方案", "失效条件", "结论"}
	if arr, ok := params["sections"].([]interface{}); ok && len(arr) > 0 {
		sections = sections[:0]
		for _, a := range arr {
			sections = append(sections, fmt.Sprint(a))
		}
	}
	for _, sec := range sections {
		if !strings.Contains(md, sec) {
			errs = append(errs, "缺章节 "+sec)
		}
	}
	if idx := strings.LastIndex(md, "结论"); idx >= 0 && rating != "" && !strings.Contains(md[idx:], rating) {
		errs = append(errs, "结论段未写评级")
	}
	if len([]rune(md)) < 600 {
		errs = append(errs, "报告过短")
	}
	acct := toF(params["account_size"])
	if acct <= 0 {
		switch strOr(params["market"]) {
		case "HK":
			acct = 700000
		case "CN":
			acct = 650000
		default:
			acct = 90000
		}
	}
	maxPct := toF(params["max_position_pct"])
	if maxPct <= 0 {
		maxPct = 8
	}
	if plan, ok := j["plan"].([]interface{}); ok {
		spent := 0.0
		for _, x := range plan {
			if m, ok := x.(map[string]interface{}); ok {
				px := toF(m["price"])
				if px == 0 {
					px = toF(m["price_below"])
				}
				spent += toF(m["shares"]) * px
			}
		}
		if spent > acct*(maxPct+0.5)/100 {
			errs = append(errs, fmt.Sprintf("仓位 %s%.0f 超过约 %.0f%%", rrP4Currency(strOr(params["market"])), spent, maxPct))
		}
	}
	if strings.Contains(prior.AccountRule, "不符合") && !strings.Contains(strOr(j["account_rule"]), "不符合") {
		errs = append(errs, "原账户规则为不符合，新结果未标注")
	}
	if strings.Contains(strOr(j["account_rule"]), "不符合") {
		head := md
		if r := []rune(md); len(r) > 400 {
			head = string(r[:400])
		}
		if !strings.Contains(head, "不符合") {
			errs = append(errs, "账户规则不符合未在开头标注")
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return md, j, fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return md, j, nil
}

func rrPlanText(j map[string]interface{}, market ...string) string {
	plan, _ := j["plan"].([]interface{})
	mkt := "US"
	if len(market) > 0 {
		mkt = market[0]
	}
	parts := []string{}
	for _, x := range plan {
		m, ok := x.(map[string]interface{})
		if !ok || toF(m["shares"]) == 0 {
			continue
		}
		if toF(m["price"]) > 0 {
			parts = append(parts, fmt.Sprintf("第%v笔：约%s%v买%v股", m["tranche"], rrP4Currency(mkt), m["price"], m["shares"]))
		} else if toF(m["price_below"]) > 0 {
			parts = append(parts, fmt.Sprintf("第%v笔：跌破约%s%v再买%v股", m["tranche"], rrP4Currency(mkt), m["price_below"], m["shares"]))
		}
	}
	if len(parts) == 0 {
		return "暂不建仓"
	}
	return strings.Join(parts, "；")
}
