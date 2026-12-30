package heatsnap

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/llmwire"
)

var ccyName = map[string]string{"CNY": "元", "HKD": "港元", "USD": "美元"}

func amt(v float64, ccy string) string {
	u := ccyName[ccy]
	a := math.Abs(v)
	switch {
	case a >= 1e12:
		return fmt.Sprintf("%.2f万亿%s", v/1e12, u)
	case a >= 1e8:
		return fmt.Sprintf("%.2f亿%s", v/1e8, u)
	case a >= 1e4:
		return fmt.Sprintf("%.0f万%s", v/1e4, u)
	}
	return fmt.Sprintf("%.0f%s", v, u)
}

func pc(v float64) string { return fmt.Sprintf("%+.2f%%", v) }
func pcp(p *float64) string {
	if p == nil {
		return "—"
	}
	return pc(*p)
}
func p1(v float64) string { return fmt.Sprintf("%.1f%%", v) }

func moversText(ms []Mover, ccy string, extra func(Mover) string) string {
	parts := []string{}
	for _, m := range ms {
		s := fmt.Sprintf("%s(%s) %s 成交%s", m.Name, m.Symbol, pc(m.ChangePct), amt(m.Turnover, ccy))
		if extra != nil {
			s += extra(m)
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		return "无"
	}
	return strings.Join(parts, "；")
}

func indText(fs []IndustryFact) string {
	parts := []string{}
	for _, f := range fs {
		s := fmt.Sprintf("%s(%d只, 成交额加权%s, 平均%s, 上涨占比%s, 成交占比%s", f.Name, f.Count, pc(f.WeightedChange), pc(f.AvgChange), p1(f.UpRatio), p1(f.TurnoverShare))
		if f.LimitUp > 0 {
			s += fmt.Sprintf(", 涨停%d只", f.LimitUp)
		}
		if f.TopName != "" {
			s += fmt.Sprintf(", 领涨%s %s", f.TopName, pc(f.TopChange))
		}
		if f.PrevRank != nil {
			s += fmt.Sprintf(", 上一交易日领涨榜第%d", *f.PrevRank)
		}
		parts = append(parts, s+")")
	}
	if len(parts) == 0 {
		return "行业数据不足"
	}
	return strings.Join(parts, "；")
}

func heatName(k string) string {
	return map[string]string{"breadth": "广度(上涨占比)", "activity": "活跃度(成交节奏)", "momentum": "动量(主指数涨跌)", "strength": "强度(大涨减大跌)"}[k]
}

var compOrder = []string{"breadth", "activity", "momentum", "strength"}

func watchFacts(s *Summary) []string {
	out := []string{}
	ccy := s.Turnover.Currency
	if len(s.Indices) > 0 {
		ix := s.Indices[0]
		if ix.VsMA20 != nil && ix.MA20 != nil {
			side := "上方"
			if *ix.VsMA20 < 0 {
				side = "下方"
			}
			out = append(out, fmt.Sprintf("%s收于20日均线%.2f%s(偏离%s)", ix.Name, *ix.MA20, side, pc(*ix.VsMA20)))
		}
		if ix.Pos60 != nil && ix.High60 != nil && ix.Low60 != nil {
			out = append(out, fmt.Sprintf("%s处于60日区间%.2f-%.2f的%s位置", ix.Name, *ix.Low60, *ix.High60, p1(*ix.Pos60)))
		}
	}
	if s.Turnover.Pace != nil && !s.Final {
		out = append(out, fmt.Sprintf("按交易进度折算成交额较5日均%s", pc(*s.Turnover.Pace)))
	} else if s.Turnover.RatioAvg5 != nil {
		out = append(out, fmt.Sprintf("成交额%s较5日均%s", amt(s.Turnover.Total, ccy), pc(*s.Turnover.RatioAvg5)))
	}
	if len(s.Mainline) > 0 {
		m := s.Mainline[0]
		out = append(out, fmt.Sprintf("成交最集中行业%s占比%s、加权涨跌%s", m.Name, p1(m.TurnoverShare), pc(m.WeightedChange)))
	}
	for _, l := range s.Leaders {
		if l.PrevRank != nil {
			out = append(out, fmt.Sprintf("%s连续两日位列领涨行业(上一交易日第%d)", l.Name, *l.PrevRank))
		}
	}
	if s.New52wHigh > 0 {
		out = append(out, fmt.Sprintf("距52周高点1%%以内的活跃股%d只", s.New52wHigh))
	}
	if len(s.StreakLeaders) > 0 {
		m := s.StreakLeaders[0]
		out = append(out, fmt.Sprintf("连涨最长的活跃股%s已连涨%d天", m.Name, m.UpDays))
	}
	if s.Breadth.LimitDown > 0 {
		out = append(out, fmt.Sprintf("%s家数%d", s.Breadth.LimitLabel[1], s.Breadth.LimitDown))
	}
	return out
}

// factsText renders every number the analysis may use, pre-formatted.
func factsText(s *Summary) string {
	ccy := s.Turnover.Currency
	var b strings.Builder
	state := "盘中快照"
	if s.Final {
		state = "收盘快照"
	}
	fmt.Fprintf(&b, "市场: %s; 交易日: %s; 快照时间(北京): %s; %s; 交易进度: %s\n", s.Label, s.TradeDate, s.SnapTime, state, p1(s.SessionProgress))
	b.WriteString("[指数表现与位置]\n")
	for _, ix := range s.Indices {
		fmt.Fprintf(&b, "- %s: 点位%.2f, 涨跌%s", ix.Name, ix.Last, pcp(ix.ChangePct))
		if ix.Chg5 != nil {
			fmt.Fprintf(&b, ", 5日%s", pc(*ix.Chg5))
		}
		if ix.Chg20 != nil {
			fmt.Fprintf(&b, ", 20日%s", pc(*ix.Chg20))
		}
		if ix.MA20 != nil {
			fmt.Fprintf(&b, ", MA20=%.2f(偏离%s)", *ix.MA20, pc(*ix.VsMA20))
		}
		if ix.MA60 != nil {
			fmt.Fprintf(&b, ", MA60=%.2f(偏离%s)", *ix.MA60, pc(*ix.VsMA60))
		}
		if ix.Pos60 != nil {
			fmt.Fprintf(&b, ", 60日区间%.2f-%.2f内位置%s", *ix.Low60, *ix.High60, p1(*ix.Pos60))
		}
		b.WriteString("\n")
	}
	br := s.Breadth
	fmt.Fprintf(&b, "[涨跌家数与赚钱效应]\n- 有成交%d只: 上涨%d, 下跌%d, 平盘%d, 上涨占比%s; %s%d, %s%d; 涨超5%% %d只, 跌超5%% %d只; 涨跌幅中位数%s, 平均%s; 成交额加权上涨占比(赚钱效应)%s\n",
		br.Total, br.Advance, br.Decline, br.Flat, p1(br.AdvanceRatio), br.LimitLabel[0], br.LimitUp, br.LimitLabel[1], br.LimitDown, br.BigUp, br.BigDown,
		pc(br.MedianChange), pc(br.MeanChange), p1(br.ProfitEffect))
	t := s.Turnover
	fmt.Fprintf(&b, "[成交额]\n- 当前累计成交额%s", amt(t.Total, ccy))
	if t.Avg5 != nil {
		src := "历史快照"
		if t.Avg5Source != "snapshot" {
			src = "日K估算"
		}
		fmt.Fprintf(&b, "; 近5日均%s(%s); 较5日均%s", amt(*t.Avg5, ccy), src, pcp(t.RatioAvg5))
		if t.Pace != nil && !s.Final {
			fmt.Fprintf(&b, "; 按交易进度折算较5日均%s", pc(*t.Pace))
		}
	}
	if t.PrevTotal != nil {
		fmt.Fprintf(&b, "; 上一交易日%s", amt(*t.PrevTotal, ccy))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "[行业] (覆盖%s的个股)\n- 领涨: %s\n- 领跌: %s\n- 成交额占比最高(主线): %s\n", p1(s.IndustryCovered), indText(s.Leaders), indText(s.Laggards), indText(s.Mainline))
	fmt.Fprintf(&b, "[资金集中度]\n- 成交额前10占比%s, 前50占比%s", p1(s.Top10Share), p1(s.Top50Share))
	if s.PrevTop50Share != nil {
		fmt.Fprintf(&b, "(上一交易日前50占比%s)", p1(*s.PrevTop50Share))
	}
	fmt.Fprintf(&b, "\n- 成交额前列: %s\n", moversText(s.TurnoverLeaders, ccy, nil))
	vr := func(m Mover) string {
		if m.VolumeRatio != nil {
			return fmt.Sprintf(" 量比%.2f", *m.VolumeRatio)
		}
		return ""
	}
	ud := func(m Mover) string { return fmt.Sprintf(" 连涨%d天", m.UpDays) }
	fmt.Fprintf(&b, "[异动个股] (成交额≥%s的活跃股)\n- 涨幅居前: %s\n- 跌幅居前: %s\n- 放量(量比≥2.5): %s\n- 连涨: %s\n- 距52周高点1%%以内: %d只, 代表: %s\n",
		amt(markets[s.Market].LiquidMin, ccy), moversText(s.Gainers, ccy, nil), moversText(s.Losers, ccy, nil), moversText(s.VolumeSpikes, ccy, vr),
		moversText(s.StreakLeaders, ccy, ud), s.New52wHigh, moversText(s.New52wHighList, ccy, nil))
	h := s.Heat
	fmt.Fprintf(&b, "[市场热度分]\n- 当前%.1f(满分100)", h.Score)
	for _, k := range compOrder {
		fmt.Fprintf(&b, "; %s%.1f(权重%.0f%%)", heatName(k), h.Components[k], h.Weights[k]*100)
	}
	if h.PrevScore != nil {
		fmt.Fprintf(&b, "\n- 上一交易日(%s)%.1f, 变化%+.1f; 分项变化:", h.PrevDate, *h.PrevScore, *h.Delta)
		for _, k := range compOrder {
			fmt.Fprintf(&b, " %s%+.1f", heatName(k), h.CompDelta[k])
		}
	} else {
		b.WriteString("\n- 无上一交易日热度记录")
	}
	b.WriteString("\n[明日关注要点(已计算)]\n")
	for _, w := range s.Watch {
		b.WriteString("- " + w + "\n")
	}
	return b.String()
}

var sections = []string{"指数表现与位置", "涨跌家数与赚钱效应", "成交额变化", "领涨领跌行业与主线", "资金集中度", "异动个股", "热度分变化原因", "明日关注点"}

func templateAnalysis(s *Summary) string {
	ccy := s.Turnover.Currency
	var b strings.Builder
	w := func(title, body string) { fmt.Fprintf(&b, "### %s\n%s\n\n", title, body) }
	parts := []string{}
	for _, ix := range s.Indices {
		x := fmt.Sprintf("%s报%.2f，涨跌%s", ix.Name, ix.Last, pcp(ix.ChangePct))
		if ix.VsMA20 != nil {
			x += fmt.Sprintf("，较20日均线偏离%s", pc(*ix.VsMA20))
		}
		if ix.Pos60 != nil {
			x += fmt.Sprintf("，位于60日区间的%s分位", p1(*ix.Pos60))
		}
		parts = append(parts, x)
	}
	w(sections[0], strings.Join(parts, "；")+"。")
	br := s.Breadth
	tone := "赚钱效应偏弱"
	if br.AdvanceRatio >= 60 {
		tone = "赚钱效应较好"
	} else if br.AdvanceRatio >= 45 {
		tone = "涨跌大致均衡"
	}
	w(sections[1], fmt.Sprintf("有成交的%d只个股中上涨%d只、下跌%d只，上涨占比%s，%s%d只、%s%d只，涨跌幅中位数%s，%s。",
		br.Total, br.Advance, br.Decline, p1(br.AdvanceRatio), br.LimitLabel[0], br.LimitUp, br.LimitLabel[1], br.LimitDown, pc(br.MedianChange), tone))
	t := s.Turnover
	x := fmt.Sprintf("当前累计成交额%s", amt(t.Total, ccy))
	if t.Avg5 != nil {
		x += fmt.Sprintf("，近5日均值%s，较均值%s", amt(*t.Avg5, ccy), pcp(t.RatioAvg5))
		if t.Pace != nil && !s.Final {
			x += fmt.Sprintf("；按交易进度折算较均值%s", pc(*t.Pace))
		}
	}
	w(sections[2], x+"。")
	x = "领涨行业：" + indNames(s.Leaders) + "；领跌行业：" + indNames(s.Laggards)
	if len(s.Mainline) > 0 {
		x += fmt.Sprintf("。成交主线集中在%s(成交占比%s)", s.Mainline[0].Name, p1(s.Mainline[0].TurnoverShare))
	}
	w(sections[3], x+"。")
	x = fmt.Sprintf("成交额前10只个股占比%s，前50只占比%s", p1(s.Top10Share), p1(s.Top50Share))
	if s.PrevTop50Share != nil {
		x += fmt.Sprintf("(上一交易日%s)", p1(*s.PrevTop50Share))
	}
	w(sections[4], x+"。")
	x = "涨幅居前：" + shortMovers(s.Gainers, 4) + "；跌幅居前：" + shortMovers(s.Losers, 4)
	if len(s.VolumeSpikes) > 0 {
		x += "；放量：" + shortMovers(s.VolumeSpikes, 4)
	}
	w(sections[5], x+"。")
	h := s.Heat
	x = fmt.Sprintf("市场热度分%.1f", h.Score)
	if h.PrevScore != nil {
		x += fmt.Sprintf("，较上一交易日%+.1f。分项：", *h.Delta)
		ps := []string{}
		for _, k := range compOrder {
			ps = append(ps, fmt.Sprintf("%s%.1f(%+.1f)", heatName(k), h.Components[k], h.CompDelta[k]))
		}
		x += strings.Join(ps, "，")
	} else {
		ps := []string{}
		for _, k := range compOrder {
			ps = append(ps, fmt.Sprintf("%s%.1f", heatName(k), h.Components[k]))
		}
		x += "。分项：" + strings.Join(ps, "，")
	}
	w(sections[6], x+"。")
	ws := []string{}
	for _, f := range s.Watch {
		ws = append(ws, "- "+f)
	}
	if len(ws) == 0 {
		ws = []string{"- 暂无"}
	}
	w(sections[7], strings.Join(ws, "\n"))
	return strings.TrimSpace(b.String())
}

func indNames(fs []IndustryFact) string {
	p := []string{}
	for _, f := range fs {
		p = append(p, fmt.Sprintf("%s(%s)", f.Name, pc(f.WeightedChange)))
	}
	if len(p) == 0 {
		return "数据不足"
	}
	return strings.Join(p, "、")
}

func shortMovers(ms []Mover, n int) string {
	p := []string{}
	for i, m := range ms {
		if i >= n {
			break
		}
		p = append(p, fmt.Sprintf("%s %s", m.Name, pc(m.ChangePct)))
	}
	if len(p) == 0 {
		return "无"
	}
	return strings.Join(p, "、")
}

type llmModel struct {
	BaseURL, Key, Code string
}

func pickModel(ctx context.Context, db *sql.DB) (*llmModel, error) {
	var base, key, code sql.NullString
	err := db.QueryRowContext(ctx, `SELECT base_url, api_key, model_code FROM ai_models
WHERE status='0' AND model_code LIKE 'deepseek%flash%' AND base_url<>'' ORDER BY model_sort, model_id LIMIT 1`).Scan(&base, &key, &code)
	if err == sql.ErrNoRows {
		err = db.QueryRowContext(ctx, `SELECT base_url, api_key, model_code FROM ai_models
WHERE status='0' AND base_url<>'' ORDER BY model_sort, model_id LIMIT 1`).Scan(&base, &key, &code)
	}
	if err != nil {
		return nil, err
	}
	m := &llmModel{BaseURL: strings.TrimRight(strings.TrimSpace(base.String), "/"), Key: decryptCredential(strings.TrimSpace(key.String)), Code: strings.TrimSpace(code.String)}
	if m.BaseURL == "" || m.Key == "" {
		return nil, fmt.Errorf("model not configured")
	}
	return m, nil
}

var thinkRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

// llmMaxTokens caps the write-up length (~8 short sections). A smaller cap
// keeps the slow model's latency well under the client timeout.
const llmMaxTokens = 2000

// llmTimeout bounds one call. The tailnet route has no 100s proxy limit, and
// streaming keeps the connection busy, so a long but healthy answer can finish.
// Intraday callers pass a shorter ctx (90s) which still wins.
const llmTimeout = 300 * time.Second

var llmHTTPClient = httpx.NewLLMHTTPClient(llmTimeout)

// llmExtra is merged into every request body. Thinking is switched off: with
// it on, deepseek-v4-flash spent the whole 2000-token budget on reasoning
// (finish=length, empty content). Off: ~800 tokens, 40-60s (probe 2026-10-29).
var llmExtra = map[string]any{
	"thinking":             map[string]any{"type": "disabled"},
	"enable_thinking":      false,
	"chat_template_kwargs": map[string]any{"enable_thinking": false, "thinking": false},
}

func callLLM(ctx context.Context, m *llmModel, system, user string) (string, error) {
	return callLLMWith(ctx, m, system, user, llmExtra)
}

func callLLMWith(ctx context.Context, m *llmModel, system, user string, extra map[string]any) (string, error) {
	msgs := []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}}
	reqBody := map[string]any{
		"model": m.Code, "temperature": 0.3, "max_tokens": llmMaxTokens, "stream": true,
		"stream_options": map[string]any{"include_usage": true},
		"messages":       msgs,
	}
	for k, v := range extra {
		reqBody[k] = v
	}
	temp := 0.3
	respBodyMap := llmwire.BuildResponsesPayload(m.Code, llmwire.StringMessagesToAny(msgs), &temp, llmMaxTokens, true, nil, nil)
	chatBody, _ := json.Marshal(reqBody)
	respBody, _ := json.Marshal(respBodyMap)

	cctx, cancel := context.WithTimeout(ctx, llmTimeout)
	defer cancel()
	t0 := time.Now()
	useResponses := llmwire.IsResponsesURL(m.BaseURL)
	targetURL, body := llmwire.ChatCompletionsURL(m.BaseURL), chatBody
	if useResponses {
		targetURL, body = llmwire.ResponsesURL(m.BaseURL), respBody
	}
	txt, finish, reasoningLen, usage, fallback, err := doHeatLLMStream(cctx, targetURL, m.Key, body, useResponses, t0)
	if fallback {
		txt, finish, reasoningLen, usage, _, err = doHeatLLMStream(cctx, llmwire.ResponsesURL(m.BaseURL), m.Key, respBody, true, t0)
	}
	if err != nil {
		return "", err
	}
	txt = strings.TrimSpace(thinkRe.ReplaceAllString(txt, ""))
	if txt == "" {
		return "", fmt.Errorf("llm empty content: finish=%s reasoning=%d usage=%v", finish, reasoningLen, usage)
	}
	log.Printf("heatsnap llm ok: model=%s took=%s finish=%s chars=%d usage=%v", m.Code, time.Since(t0).Round(time.Second), finish, len([]rune(txt)), usage)
	return txt, nil
}

func doHeatLLMStream(ctx context.Context, targetURL, apiKey string, body []byte, isResponses bool, t0 time.Time) (string, string, int, map[string]any, bool, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", targetURL, bytes.NewReader(body))
	if err != nil {
		return "", "", 0, nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := llmHTTPClient.Do(req)
	if err != nil {
		return "", "", 0, nil, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		snippet := sanitizeLLMErrorBody(raw, 300)
		errOut := fmt.Errorf("llm http %d", resp.StatusCode)
		if snippet != "" {
			errOut = fmt.Errorf("llm http %d: %s", resp.StatusCode, snippet)
		}
		if !isResponses && llmwire.ShouldFallbackToResponses(resp.StatusCode, string(raw)) {
			return "", "", 0, nil, true, errOut
		}
		return "", "", 0, nil, false, errOut
	}
	var content, reasoning strings.Builder
	finish := ""
	var usage map[string]any
	if strings.Contains(resp.Header.Get("Content-Type"), "event-stream") {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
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
					return "", "", 0, nil, false, fmt.Errorf("llm stream error: %s", delta.Error)
				}
				content.WriteString(delta.Content)
				reasoning.WriteString(delta.Reasoning)
				if delta.FinishReason != "" {
					finish = delta.FinishReason
				}
				if delta.Usage != nil {
					usage = map[string]any{"prompt_tokens": delta.Usage.PromptTokens, "completion_tokens": delta.Usage.CompletionTokens, "total_tokens": delta.Usage.TotalTokens}
				}
				if delta.Done {
					break
				}
				continue
			}
			var ev struct {
				Choices []struct {
					Delta struct {
						Content          string `json:"content"`
						ReasoningContent string `json:"reasoning_content"`
					} `json:"delta"`
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
				Usage map[string]any `json:"usage"`
			}
			if json.Unmarshal([]byte(data), &ev) != nil {
				continue
			}
			if ev.Usage != nil {
				usage = ev.Usage
			}
			for _, c := range ev.Choices {
				content.WriteString(c.Delta.Content)
				reasoning.WriteString(c.Delta.ReasoningContent)
				if c.FinishReason != nil && *c.FinishReason != "" {
					finish = *c.FinishReason
				}
			}
		}
		if err := sc.Err(); err != nil {
			return "", "", 0, nil, false, fmt.Errorf("llm stream: %w (got %d chars in %s)", err, content.Len(), time.Since(t0).Round(time.Second))
		}
	} else {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		env, derr := llmwire.DecodeNonStreamEnvelope(raw)
		if derr != nil {
			return "", "", 0, nil, false, fmt.Errorf("llm bad response")
		}
		content.WriteString(env.Content)
		reasoning.WriteString(env.Reasoning)
		finish = env.FinishReason
		if env.Usage != nil {
			usage = map[string]any{"prompt_tokens": env.Usage.PromptTokens, "completion_tokens": env.Usage.CompletionTokens, "total_tokens": env.Usage.TotalTokens}
		}
	}
	return content.String(), finish, len([]rune(reasoning.String())), usage, false, nil
}

var (
	llmBearerSecretRe = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._\-+/=]{6,}`)
	llmKeySecretRe    = regexp.MustCompile(`(?i)\b(?:sk-[A-Za-z0-9_\-]{8,}|(?:api[_-]?key|token|secret)\s*[:=]\s*["']?[A-Za-z0-9._\-+/=]{6,}["']?)`)
)

// sanitizeLLMErrorBody strips potential credentials, collapses whitespace, and
// truncates to at most maxBytes bytes without splitting multi-byte UTF-8 runes.
func sanitizeLLMErrorBody(raw []byte, maxBytes int) string {
	if len(raw) == 0 || maxBytes <= 0 {
		return ""
	}
	s := strings.Join(strings.Fields(string(raw)), " ")
	s = llmBearerSecretRe.ReplaceAllString(s, "Bearer [REDACTED]")
	s = llmKeySecretRe.ReplaceAllString(s, "[REDACTED]")
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

var numRe = regexp.MustCompile(`\d+(?:\.\d+)?`)

// unknownNumbers lists numbers in text that do not appear (within rounding)
// in the facts. Small integers (<=10) and dates/years are tolerated.
func unknownNumbers(text, facts string) []string {
	allowed := []float64{}
	for _, f := range numRe.FindAllString(facts, -1) {
		if v, err := strconv.ParseFloat(f, 64); err == nil {
			allowed = append(allowed, v)
		}
	}
	bad := []string{}
	for _, f := range numRe.FindAllString(text, -1) {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil || v <= 10 && !strings.Contains(f, ".") {
			continue
		}
		if strings.Contains(facts, f) {
			continue
		}
		dec := 0
		if i := strings.IndexByte(f, '.'); i >= 0 {
			dec = len(f) - i - 1
		}
		ok := false
		pow := math.Pow(10, float64(dec))
		for _, a := range allowed {
			if math.Abs(math.Round(a*pow)/pow-v) < 1e-9 || math.Abs(math.Round(-a*pow)/pow+v) < 1e-9 {
				ok = true
				break
			}
		}
		if !ok {
			bad = append(bad, f)
		}
	}
	return bad
}

const systemPrompt = `你是严谨的市场复盘分析师。只能使用用户提供的【事实数据】中的数字，禁止编造、推算或引入任何事实数据中没有的数字、价格、比例、日期或新闻事件；可以做定性解读（强/弱、扩张/收缩、集中/分散等）。
输出格式要求：使用中文，严格包含以下8个小节，每节以"### 标题"开头，顺序与标题文字完全一致：
### 指数表现与位置
### 涨跌家数与赚钱效应
### 成交额变化
### 领涨领跌行业与主线
### 资金集中度
### 异动个股
### 热度分变化原因
### 明日关注点
每节写2-4句通顺的分析段落（明日关注点可用3-5条"- "列表），引用数字时保持与事实数据相同的写法和单位。不要输出免责声明，不要输出其它标题。`

func generateAnalysis(ctx context.Context, db *sql.DB, s *Summary) (string, string) {
	if ctx != nil && ctx.Err() != nil {
		return "", ""
	}
	facts := factsText(s)
	m, err := pickModel(ctx, db)
	if err != nil {
		log.Printf("heatsnap %s: llm model unavailable: %v", s.Market, err)
	}
	if err == nil {
		// Intraday write-ups are refreshed every 25 min anyway: one try with a
		// shorter budget so a slow model cannot hold the market queue for
		// minutes. The closing (final) write-up keeps two full attempts.
		attempts, lctx := 2, ctx
		if !s.Final {
			var cancel context.CancelFunc
			lctx, cancel = context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			attempts = 1
		}
		for attempt := 0; attempt < attempts; attempt++ {
			if ctx != nil && ctx.Err() != nil {
				return "", ""
			}
			txt, err := callLLM(lctx, m, systemPrompt, "【事实数据】\n"+facts+"\n请按要求输出复盘分析。")
			if ctx != nil && ctx.Err() != nil {
				return "", ""
			}
			if err != nil || len(txt) < 200 {
				log.Printf("heatsnap %s: llm attempt %d failed: err=%v len=%d", s.Market, attempt+1, err, len(txt))
				continue
			}
			missing := 0
			for _, sec := range sections {
				if !strings.Contains(txt, "### "+sec) {
					missing++
				}
			}
			bad := unknownNumbers(txt, facts)
			if missing <= 1 && len(bad) <= 2 {
				return txt, "llm:" + m.Code
			}
			log.Printf("heatsnap %s: llm output rejected: missingSections=%d unknownNumbers=%v", s.Market, missing, bad)
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return "", ""
	}
	return templateAnalysis(s), "template"
}
