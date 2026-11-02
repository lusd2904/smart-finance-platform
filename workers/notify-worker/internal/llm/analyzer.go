package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const DefaultMaxTokens = 4096

var (
	// GatewayFailoverCodes are HTTP statuses that should try the next configured model.
	// 429 is intentionally excluded so the caller can stop and surface rate-limit.
	GatewayFailoverCodes = map[int]bool{
		401: true, 402: true, 403: true, 408: true,
		502: true, 503: true, 524: true, 529: true,
	}
	trailingCommaRe = regexp.MustCompile(`,\s*([}\]])`)
	codeBlockRe     = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")
)

// ShouldFailover reports whether Analyze should try the next configured model.
func ShouldFailover(code int) bool {
	return GatewayFailoverCodes[code]
}

const systemPrompt = `你是一名资深宏观与市场策略分析师。用户会给你一批最新财经舆情快讯，请你综合分析这批舆情对全球主要股指的短期（1-3个交易日）的影响。

请严格按以下JSON格式输出（不要输出任何JSON以外的内容，不要用markdown代码块包裹）：
{
  "summary": "本批舆情的整体综述，150字以内",
  "us": {"direction": "利多|利空|中性", "score": -10到10的数字, "reason": "对美股三大指数（道琼斯、纳斯达克、标普500）的影响分析，100字以内"},
  "hk": {"direction": "利多|利空|中性", "score": -10到10的数字, "reason": "对港股恒生指数的影响分析，100字以内"},
  "a": {"direction": "利多|利空|中性", "score": -10到10的数字, "reason": "对A股上证指数、深证成指的影响分析，100字以内"},
  "risk_events": "值得重点关注的风险事件或催化剂，没有则填'无'"
}

评分标准：score为影响强度，正数利多负数利空，绝对值越大影响越强；0为中性。`

type NewsItem struct {
	Source  string
	Title   string
	Content string
	PubTime string
}

type MarketScore struct {
	Direction string  `json:"direction"`
	Score     float64 `json:"score"`
	Reason    string  `json:"reason"`
}

type AnalysisResult struct {
	Summary    string      `json:"summary"`
	US         MarketScore `json:"us"`
	HK         MarketScore `json:"hk"`
	A          MarketScore `json:"a"`
	RiskEvents string      `json:"risk_events"`
}

type AnalyzeResponse struct {
	OK         bool
	Result     *AnalysisResult
	Raw        string
	Error      string
	Code       int
	RetryAfter int
}

type Client struct {
	http *http.Client
}

func NewClient() *Client {
	return &Client{http: &http.Client{Timeout: 300 * time.Second}}
}

func (c *Client) Analyze(ctx context.Context, baseURL, apiKey, model string, news []NewsItem, temperature float64) AnalyzeResponse {
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	payload := chatPayload(model, []map[string]string{
		{"role": "system", "content": systemPrompt},
		{"role": "user", "content": buildUserPrompt(news)},
	}, temperature)
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return AnalyzeResponse{OK: false, Error: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return AnalyzeResponse{OK: false, Error: err.Error()}
	}
	defer resp.Body.Close()
	rawBytes, _ := io.ReadAll(resp.Body)
	raw := string(rawBytes)
	if resp.StatusCode == 429 {
		retry := 60
		if v := resp.Header.Get("Retry-After"); v != "" {
			fmt.Sscanf(v, "%d", &retry)
		}
		return AnalyzeResponse{OK: false, Error: "模型调用过于频繁，请稍后再试", Code: 429, RetryAfter: retry}
	}
	if GatewayFailoverCodes[resp.StatusCode] {
		return AnalyzeResponse{OK: false, Error: fmt.Sprintf("网关错误 %d", resp.StatusCode), Code: resp.StatusCode, Raw: truncate(raw, 2000)}
	}
	if resp.StatusCode >= 400 {
		return AnalyzeResponse{OK: false, Error: fmt.Sprintf("http %d: %s", resp.StatusCode, truncate(raw, 500)), Code: resp.StatusCode, Raw: truncate(raw, 2000)}
	}
	var data struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawBytes, &data); err != nil {
		return AnalyzeResponse{OK: false, Error: "解析模型响应失败", Raw: truncate(raw, 2000)}
	}
	if len(data.Choices) == 0 {
		return AnalyzeResponse{OK: false, Error: "模型返回为空", Raw: truncate(raw, 2000)}
	}
	content := data.Choices[0].Message.Content
	parsed, err := parseJSON(content)
	if err != nil {
		return AnalyzeResponse{OK: false, Error: err.Error(), Raw: truncate(content, 2000)}
	}
	return AnalyzeResponse{OK: true, Result: parsed, Raw: truncate(content, 60000)}
}

func (c *Client) ChatCompletion(ctx context.Context, baseURL, apiKey, model string, system string, history []map[string]string, userText string, temperature float64) (string, error) {
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	messages := []map[string]string{{"role": "system", "content": system}}
	for _, item := range history {
		role := item["role"]
		if role == "ai" {
			role = "assistant"
		}
		messages = append(messages, map[string]string{"role": role, "content": item["content"]})
	}
	messages = append(messages, map[string]string{"role": "user", "content": userText})
	payload := chatPayload(model, messages, temperature)
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	rawBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("http %d: %s", resp.StatusCode, truncate(string(rawBytes), 500))
	}
	var data struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawBytes, &data); err != nil {
		return "", err
	}
	if len(data.Choices) == 0 {
		return "", fmt.Errorf("empty model response")
	}
	return data.Choices[0].Message.Content, nil
}

func chatPayload(model string, messages []map[string]string, temperature float64) map[string]interface{} {
	return map[string]interface{}{
		"model":       model,
		"temperature": temperature,
		"max_tokens":  DefaultMaxTokens,
		"messages":    messages,
	}
}

func buildUserPrompt(news []NewsItem) string {
	var b strings.Builder
	b.WriteString("以下是最新采集的财经舆情快讯（含正文，请基于正文分析，不要只看标题；方括号内时间均为北京时间 UTC+8）：\n\n")
	for i, n := range news {
		title := TruncateRunes(n.Title, 200)
		content := strings.TrimSpace(n.Content)
		if content == "" {
			content = title
		}
		content = TruncateRunes(content, 600)
		fmt.Fprintf(&b, "%d. [%s][%s] %s\n", i+1, n.PubTime, n.Source, title)
		if content != "" && content != title {
			fmt.Fprintf(&b, "   正文: %s\n", content)
		}
	}
	b.WriteString("\n请按系统提示词要求的JSON格式输出分析结果。")
	return b.String()
}

func parseJSON(text string) (*AnalysisResult, error) {
	cleaned := strings.TrimSpace(text)
	if m := codeBlockRe.FindStringSubmatch(cleaned); len(m) > 1 {
		cleaned = m[1]
	} else {
		start, end := strings.Index(cleaned, "{"), strings.LastIndex(cleaned, "}")
		if start >= 0 && end > start {
			cleaned = cleaned[start : end+1]
		} else if start >= 0 {
			cleaned = cleaned[start:]
		}
	}
	var out AnalysisResult
	err := json.Unmarshal([]byte(cleaned), &out)
	if err != nil {
		// 2026-10-30: 模型常见两类格式错：字符串里夹了未转义的英文双引号；少写一个 }（risk_events 落进 "a" 里）。
		repaired := RepairJSON(cleaned)
		var out2 AnalysisResult
		if err2 := json.Unmarshal([]byte(repaired), &out2); err2 == nil {
			out, err = out2, nil
			if out.RiskEvents == "" {
				var nested struct {
					A struct {
						RiskEvents string `json:"risk_events"`
					} `json:"a"`
				}
				if json.Unmarshal([]byte(repaired), &nested) == nil {
					out.RiskEvents = nested.A.RiskEvents
				}
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("JSON解析失败: %w", err)
	}
	if out.Summary == "" && out.US.Direction == "" && out.HK.Direction == "" && out.A.Direction == "" {
		return nil, fmt.Errorf("JSON解析失败: 结果字段为空")
	}
	return &out, nil
}

// RepairJSON fixes unescaped ASCII quotes inside string values (a quote is treated as the
// closing quote only when the next non-space char is , } ] or :) and appends missing
// closing brackets / quote when the output was cut short.
func RepairJSON(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	var stack []byte
	inStr := false
	esc := false
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		if inStr {
			if esc {
				esc = false
				b.WriteRune(c)
				continue
			}
			switch c {
			case '\\':
				esc = true
				b.WriteRune(c)
			case '"':
				j := i + 1
				for j < len(rs) && (rs[j] == ' ' || rs[j] == '\n' || rs[j] == '\r' || rs[j] == '\t') {
					j++
				}
				if j >= len(rs) || rs[j] == ',' || rs[j] == '}' || rs[j] == ']' || rs[j] == ':' {
					inStr = false
					b.WriteRune(c)
				} else {
					b.WriteString(`\"`)
				}
			case '\n':
				b.WriteString(`\n`)
			case '\r':
			case '\t':
				b.WriteString(`\t`)
			default:
				b.WriteRune(c)
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
			if len(stack) > 1 && isTopLevelKeyAt(rs, i) {
				// 模型漏写了市场对象的 }：遇到顶层键时补齐
				for len(stack) > 1 && stack[len(stack)-1] == '}' {
					b.WriteString("},")
					stack = stack[:len(stack)-1]
				}
			}
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
		b.WriteRune(c)
	}
	if inStr {
		b.WriteByte('"')
	}
	for i := len(stack) - 1; i >= 0; i-- {
		b.WriteByte(stack[i])
	}
	return trailingCommaRe.ReplaceAllString(b.String(), "$1")
}

var topLevelKeys = map[string]bool{"summary": true, "us": true, "hk": true, "a": true, "risk_events": true}

// isTopLevelKeyAt reports whether rs[i] opens one of the top-level object keys ("key":).
func isTopLevelKeyAt(rs []rune, i int) bool {
	j := i + 1
	for j < len(rs) && rs[j] != '"' && j-i < 20 {
		j++
	}
	if j >= len(rs) || rs[j] != '"' {
		return false
	}
	key := string(rs[i+1 : j])
	if !topLevelKeys[key] {
		return false
	}
	k := j + 1
	for k < len(rs) && (rs[k] == ' ' || rs[k] == '\n' || rs[k] == '\r' || rs[k] == '\t') {
		k++
	}
	return k < len(rs) && rs[k] == ':'
}

// TruncateRunes cuts s to at most n runes (never splits a UTF-8 character).
func TruncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
