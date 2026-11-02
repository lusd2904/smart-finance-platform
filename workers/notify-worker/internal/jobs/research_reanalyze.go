package jobs

// 美股研究：财报发布后重分析（research_reanalyze，llm 队列）。
// 提示词来自 research_prompt(is_active=1)，模型来自 ai_models(model_id)；输出 SPGI 风格 markdown + 评分 JSON，
// 校验通过后写入新版本(research_company_rating_version)，并更新最新批次评级行与 report_type='earnings' 报告。

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const rrPromptKey = "earnings_reanalyze"

var rrHTTP = &http.Client{Timeout: 40 * time.Second}

func rrSecUA() string {
	if v := strings.TrimSpace(os.Getenv("SEC_USER_AGENT")); v != "" {
		return v
	}
	return "SFP Research research@luapi.top"
}

type rrPrompt struct {
	Key         string
	Version     int
	ModelID     int64
	Temperature float64
	MaxTokens   int
	System      string
	User        string
	Params      map[string]interface{}
}

type rrTask struct {
	ID       int64
	Symbol   string
	Acc      string
	Form     string
	FiledAt  sql.NullTime
	Trigger  string
	Attempts int
}

type rrUsage struct{ Prompt, Completion int }

func (s *Service) RunResearchReanalyze(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	logger := slog.Default()
	// 回收卡住的 running（>30 分钟）
	_, _ = s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET status='failed', last_error=CONCAT(IFNULL(last_error,''),' | stale running reset')
WHERE status='running' AND started_at < UTC_TIMESTAMP() - INTERVAL 30 MINUTE`)

	if sym := strings.ToUpper(strings.TrimSpace(stringFrom(payload["symbol"]))); sym != "" && rrInt(payload["task_id"], 0) == 0 {
		// 手动：symbol [+ accession]；未给 accession 时取 EDGAR 最近 120 天的财报发布
		acc := strings.TrimSpace(stringFrom(payload["accession"]))
		form := ""
		var filed string
		if acc == "" {
			hit, err := rrLatestRelease(ctx, s.db, sym)
			if err != nil {
				return map[string]interface{}{"ok": false, "error": err.Error()}, nil
			}
			acc, form, filed = hit.Acc, hit.Form, hit.Accepted
		}
		trig := stringFrom(payload["trigger"])
		if trig == "" {
			trig = "manual"
		}
		var filedArg interface{}
		if filed != "" {
			filedArg = filed
		}
		if boolFrom(payload["force"], false) {
			_, _ = s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET status='pending', attempts=0 WHERE symbol=? AND accession_no=?`, sym, acc)
		}
		if _, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO research_reanalysis_task(symbol,accession_no,form,filed_at,trigger_type,status) VALUES(?,?,?,?,?,'pending')`,
			sym, acc, nullStr(form), filedArg, trig); err != nil {
			return nil, err
		}
		var id int64
		if err := s.db.QueryRowContext(ctx, `SELECT id FROM research_reanalysis_task WHERE symbol=? AND accession_no=?`, sym, acc).Scan(&id); err != nil {
			return nil, err
		}
		payload["task_id"] = float64(id)
	}
	maxAttempts := rrInt(payload["max_attempts"], 3)
	if tid := int64(rrInt(payload["task_id"], 0)); tid > 0 {
		res := s.rrRunTask(ctx, tid, maxAttempts, logger)
		return res, nil
	}
	// 扫描：pending + failed(attempts<3)
	limit := rrInt(payload["limit"], 20)
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM research_reanalysis_task WHERE status='pending' OR (status='failed' AND attempts<?) ORDER BY id LIMIT ?`, maxAttempts, limit)
	if err != nil {
		return nil, err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	deadline := time.Now().Add(8 * time.Minute)
	conc := rrInt(payload["concurrency"], 3)
	sem := make(chan struct{}, conc)
	var mu sync.Mutex
	results := []map[string]interface{}{}
	var wg sync.WaitGroup
	for _, id := range ids {
		if time.Now().After(deadline) {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(id int64) {
			defer func() { <-sem; wg.Done() }()
			r := s.rrRunTask(ctx, id, maxAttempts, logger)
			mu.Lock()
			results = append(results, r)
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return map[string]interface{}{"ok": true, "picked": len(ids), "results": results}, nil
}

func nullStr(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func (s *Service) rrRunTask(ctx context.Context, id int64, maxAttempts int, logger *slog.Logger) map[string]interface{} {
	res, err := s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET status='running', attempts=attempts+1, started_at=UTC_TIMESTAMP(), last_error=NULL
WHERE id=? AND (status='pending' OR (status='failed' AND attempts<?))`, id, maxAttempts)
	if err != nil {
		return map[string]interface{}{"task_id": id, "ok": false, "error": err.Error()}
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return map[string]interface{}{"task_id": id, "ok": false, "skipped": "not claimable"}
	}
	var t rrTask
	var form sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT id,symbol,accession_no,form,filed_at,trigger_type,attempts FROM research_reanalysis_task WHERE id=?`, id).
		Scan(&t.ID, &t.Symbol, &t.Acc, &form, &t.FiledAt, &t.Trigger, &t.Attempts); err != nil {
		return map[string]interface{}{"task_id": id, "ok": false, "error": err.Error()}
	}
	t.Form = form.String
	start := time.Now()
	out, usage, model, perr := s.rrProcess(ctx, t)
	dur := time.Since(start).Milliseconds()
	cost := rrCost(usage, out)
	if perr != nil {
		_, _ = s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET status='failed', last_error=?, prompt_tokens=?, completion_tokens=?, cost_usd=?, duration_ms=?, model=?, finished_at=UTC_TIMESTAMP() WHERE id=?`,
			rrTrunc(perr.Error(), 4000), usage.Prompt, usage.Completion, cost, dur, nullStr(model), id)
		_, _ = s.db.ExecContext(ctx, `UPDATE research_earnings_calendar SET status='failed' WHERE accession_no=? AND symbol=? AND status='released' AND ?>=3`, t.Acc, t.Symbol, t.Attempts)
		logger.Error("research_reanalyze task failed", "task_id", id, "symbol", t.Symbol, "accession", t.Acc, "attempt", t.Attempts, "error", rrTrunc(perr.Error(), 500))
		return map[string]interface{}{"task_id": id, "symbol": t.Symbol, "ok": false, "error": rrTrunc(perr.Error(), 500), "attempt": t.Attempts}
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET status='done', prompt_tokens=?, completion_tokens=?, cost_usd=?, duration_ms=?, model=?, finished_at=UTC_TIMESTAMP() WHERE id=?`,
		usage.Prompt, usage.Completion, cost, dur, model, id)
	logger.Info("research_reanalyze task done", "task_id", id, "symbol", t.Symbol, "rating", out["rating"], "prompt_tokens", usage.Prompt, "completion_tokens", usage.Completion, "cost_usd", cost)
	out["task_id"], out["ok"], out["prompt_tokens"], out["completion_tokens"], out["cost_usd"], out["duration_ms"] = id, true, usage.Prompt, usage.Completion, cost, dur
	delete(out, "_params")
	return out
}

func rrCost(u rrUsage, out map[string]interface{}) float64 {
	pin, pout := 0.091, 0.182
	if out != nil {
		if p, ok := out["_params"].(map[string]interface{}); ok {
			if v, ok := p["price_input_per_m"].(float64); ok {
				pin = v
			}
			if v, ok := p["price_output_per_m"].(float64); ok {
				pout = v
			}
		}
	}
	return math.Round((float64(u.Prompt)*pin+float64(u.Completion)*pout)/1e6*1e6) / 1e6
}

func (s *Service) rrLoadPrompt(ctx context.Context) (rrPrompt, error) {
	var p rrPrompt
	var params sql.NullString
	var modelID sql.NullInt64
	var temp sql.NullFloat64
	var maxTok sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT prompt_key,version,model_id,temperature,max_tokens,system_prompt,user_template,params_json
FROM research_prompt WHERE prompt_key=? AND is_active=1 ORDER BY version DESC LIMIT 1`, rrPromptKey).
		Scan(&p.Key, &p.Version, &modelID, &temp, &maxTok, &p.System, &p.User, &params)
	if err != nil {
		return p, fmt.Errorf("load prompt: %w", err)
	}
	p.ModelID, p.Temperature, p.MaxTokens = modelID.Int64, temp.Float64, int(maxTok.Int64)
	if p.MaxTokens <= 0 {
		p.MaxTokens = 8192
	}
	p.Params = map[string]interface{}{}
	if params.Valid {
		_ = json.Unmarshal([]byte(params.String), &p.Params)
	}
	return p, nil
}

type rrRating struct {
	ID          int64
	BatchID     int64
	IndexCode   string
	Fields      map[string]interface{}
	AccountRule string
	Rating      string
	Score       sql.NullFloat64
	Price       sql.NullFloat64
}

func (s *Service) rrLoadRatings(ctx context.Context, sym string) ([]rrRating, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,batch_id,index_code,name_en,name_cn,sector,sub_industry,rating,total_score,score_valuation,score_growth,score_moat,
 score_financial,score_return,score_catalyst,conclusion,price,market_cap_b,off_52w_high,chg_1y,fwd_pe,ttm_pe,hist_pe,ev_ebitda,rev_growth,eps_growth,op_margin,
 fcf_yield,net_debt_ebitda,div_yield_pct,shareholder_yield,target_price,target_upside,analyst_rating,next_earnings,account_rule,action_plan,as_of_date,version_no
FROM v_research_latest WHERE symbol=? ORDER BY FIELD(index_code,'SP500') DESC, batch_id DESC`, sym)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	out := []rrRating{}
	for rows.Next() {
		vals := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := map[string]interface{}{}
		for i, c := range cols {
			v := vals[i]
			switch x := v.(type) {
			case []byte:
				str := string(x)
				if f, e := strconv.ParseFloat(str, 64); e == nil && c != "hist_pe" && c != "symbol" {
					v = f
				} else {
					v = str
				}
			case time.Time:
				v = x.Format("2006-01-02")
			}
			m[c] = v
		}
		r := rrRating{Fields: m}
		r.ID = int64(toF(m["id"]))
		r.BatchID = int64(toF(m["batch_id"]))
		r.IndexCode = fmt.Sprint(m["index_code"])
		r.AccountRule = strOr(m["account_rule"])
		r.Rating = strOr(m["rating"])
		if f, ok := m["total_score"].(float64); ok {
			r.Score = sql.NullFloat64{Float64: f, Valid: true}
		}
		if f, ok := m["price"].(float64); ok {
			r.Price = sql.NullFloat64{Float64: f, Valid: true}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func toF(v interface{}) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}

func strOr(v interface{}) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func (s *Service) rrProcess(ctx context.Context, t rrTask) (map[string]interface{}, rrUsage, string, error) {
	var usage rrUsage
	p, err := s.rrLoadPrompt(ctx)
	if err != nil {
		return nil, usage, "", err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET prompt_key=?, prompt_version=?, model_id=? WHERE id=?`, p.Key, p.Version, p.ModelID, t.ID)
	carry := map[string]interface{}{"_params": p.Params}
	ratings, err := s.rrLoadRatings(ctx, t.Symbol)
	if err != nil {
		return carry, usage, "", err
	}
	if len(ratings) == 0 {
		return carry, usage, "", fmt.Errorf("%s 不在最新研究批次中", t.Symbol)
	}
	primary := ratings[0]
	model, err := s.resolveReqModel(ctx, p.ModelID)
	if err != nil {
		return carry, usage, "", err
	}
	if model.BaseURL == "" || model.APIKey == "" || model.ModelCode == "" {
		return carry, usage, "", fmt.Errorf("ai_models %d 配置不完整", p.ModelID)
	}
	// 新闻稿
	maxChars := int(toF(p.Params["press_release_max_chars"]))
	if maxChars <= 0 {
		maxChars = 60000
	}
	pr, prURL, err := rrFetchPressRelease(ctx, s.db, t.Symbol, t.Acc, p.Params, maxChars)
	if err != nil {
		return carry, usage, model.ModelCode, fmt.Errorf("新闻稿获取失败: %w", err)
	}
	priceBlock := s.rrPriceBlock(ctx, t.Symbol, primary)
	cj := map[string]interface{}{}
	for k, v := range primary.Fields {
		if v == nil || k == "id" || k == "batch_id" || k == "version_no" {
			continue
		}
		if sv, ok := v.(string); ok && len(sv) > 1500 {
			v = sv[:1500]
		}
		cj[k] = v
	}
	cjRaw, _ := json.MarshalIndent(cj, "", " ")
	filed := ""
	if t.FiledAt.Valid {
		filed = t.FiledAt.Time.Format("2006-01-02 15:04") + " UTC"
	}
	meta := fmt.Sprintf("SEC %s 已发布（accession %s，%s），原文：%s", strings.TrimSpace(t.Form), t.Acc, filed, prURL)
	today := nowBeijing().Format("2006-01-02")
	vars := map[string]string{"symbol": t.Symbol, "company_json": string(cjRaw), "press_release": pr, "price_block": priceBlock,
		"today": today, "filing_meta": meta}
	for k, v := range p.Params {
		switch x := v.(type) {
		case string:
			vars[k] = x
		case float64:
			vars[k] = strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	system := rrRender(p.System, vars)
	user := rrRender(p.User, vars)
	_, _ = s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET input_chars=?, model=? WHERE id=?`, len([]rune(system))+len([]rune(user)), model.ModelCode, t.ID)
	messages := []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}}
	var content string
	var parsed map[string]interface{}
	var md string
	var verr error
	for round := 0; round < 2; round++ {
		extra, _ := p.Params["extra_body"].(map[string]interface{})
		c, u, err := rrChat(ctx, model.BaseURL, model.APIKey, model.ModelCode, messages, p.Temperature, p.MaxTokens, extra, boolFrom(p.Params["stream"], true))
		usage.Prompt += u.Prompt
		usage.Completion += u.Completion
		if err != nil {
			return carry, usage, model.ModelCode, fmt.Errorf("LLM 调用失败: %w", err)
		}
		content = c
		md, parsed, verr = rrValidate(content, t.Symbol, primary, p.Params)
		if verr == nil {
			break
		}
		messages = append(messages, map[string]string{"role": "assistant", "content": content},
			map[string]string{"role": "user", "content": "校验失败：" + verr.Error() + "。请修正后完整重新输出（markdown 报告 + 最后的 json 代码块）。"})
	}
	if verr != nil {
		return carry, usage, model.ModelCode, fmt.Errorf("校验失败(2轮): %v", verr)
	}
	if !strings.Contains(md, "sec.gov") && prURL != "" {
		md += "\n\n- SEC 原文：" + prURL + "\n"
	}
	verID, verNo, err := s.rrPersist(ctx, t, p, model.ModelCode, ratings, parsed, md, prURL)
	if err != nil {
		return carry, usage, model.ModelCode, fmt.Errorf("写库失败: %w", err)
	}
	newRating := strOr(parsed["rating"])
	newScore := toF(parsed["total_score"])
	_, _ = s.db.ExecContext(ctx, `UPDATE research_reanalysis_task SET old_rating=?, new_rating=?, old_score=?, new_score=?, version_id=? WHERE id=?`,
		nullStr(primary.Rating), newRating, primary.Score, newScore, verID, t.ID)
	carry["symbol"], carry["rating"], carry["total_score"], carry["old_rating"], carry["version_no"], carry["version_id"] = t.Symbol, newRating, newScore, primary.Rating, verNo, verID
	return carry, usage, model.ModelCode, nil
}

var rrVarRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_]+)\s*\}\}`)

func rrRender(tpl string, vars map[string]string) string {
	// 两遍：style_example 等参数里也可能带占位符
	for i := 0; i < 2; i++ {
		tpl = rrVarRe.ReplaceAllStringFunc(tpl, func(m string) string {
			k := rrVarRe.FindStringSubmatch(m)[1]
			if v, ok := vars[k]; ok {
				return v
			}
			return m
		})
	}
	return tpl
}

func (s *Service) rrPriceBlock(ctx context.Context, sym string, r rrRating) string {
	rows, err := s.db.QueryContext(ctx, `SELECT trade_date, close FROM market_price_history_daily WHERE symbol=? ORDER BY trade_date DESC LIMIT 5`, sym)
	var b strings.Builder
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var d string
			var c sql.NullFloat64
			if rows.Scan(&d, &c) == nil && c.Valid {
				fmt.Fprintf(&b, "- %s 收盘 $%.2f\n", d, c.Float64)
			}
		}
	}
	if b.Len() == 0 && r.Price.Valid {
		fmt.Fprintf(&b, "- 研究库价格 $%.2f（批次 %v）\n", r.Price.Float64, r.Fields["as_of_date"])
	}
	if b.Len() == 0 {
		return "（平台暂无价格，请勿编造现价，操作方案以新闻稿口径给区间）"
	}
	return "平台日K（美东交易日）：\n" + b.String()
}

type rrChatResp struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
}

func rrChat(ctx context.Context, baseURL, apiKey, model string, messages []map[string]string, temp float64, maxTokens int, extra map[string]interface{}, stream bool) (string, rrUsage, error) {
	url := strings.TrimRight(baseURL, "/")
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	// 流式调用：sub2api 在 Cloudflare 后面，非流式长输出会 524 超时
	req := map[string]interface{}{"model": model, "messages": messages, "temperature": temp, "max_tokens": maxTokens}
	if stream {
		req["stream"] = true
		req["stream_options"] = map[string]interface{}{"include_usage": true}
	}
	for k, v := range extra { // research_prompt.params_json.extra_body，可在库里调参
		req[k] = v
	}
	body, _ := json.Marshal(req)
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			time.Sleep(5 * time.Second)
		}
		content, u, retry, err := rrChatStream(ctx, url, apiKey, body)
		if err == nil {
			if strings.TrimSpace(content) == "" {
				return "", u, fmt.Errorf("empty model response")
			}
			return content, u, nil
		}
		lastErr = err
		if !retry {
			return "", u, err
		}
	}
	return "", rrUsage{}, lastErr
}

func rrChatStream(ctx context.Context, url, apiKey string, body []byte) (string, rrUsage, bool, error) {
	cctx, cancel := context.WithTimeout(ctx, 420*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", rrUsage{}, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		e := fmt.Errorf("http %d: %s", resp.StatusCode, rrTrunc(string(raw), 300))
		return "", rrUsage{}, resp.StatusCode == 429 || resp.StatusCode >= 500, e
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "event-stream") {
		// 网关不支持流式时退回整包 JSON
		raw, _ := io.ReadAll(resp.Body)
		var data rrChatResp
		if err := json.Unmarshal(raw, &data); err != nil {
			return "", rrUsage{}, false, err
		}
		u := rrUsage{Prompt: data.Usage.Prompt, Completion: data.Usage.Completion}
		if len(data.Choices) == 0 {
			return "", u, false, fmt.Errorf("empty model response")
		}
		return data.Choices[0].Message.Content, u, false, nil
	}
	var sb strings.Builder
	var u rrUsage
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	finish := ""
	sawDone := false
	reasoning := 0
	started := time.Now()
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		d := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if d == "[DONE]" {
			sawDone = true
			break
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
			continue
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
	}
	if err := sc.Err(); err != nil {
		return sb.String(), u, true, fmt.Errorf("stream read: %w", err)
	}
	diag := fmt.Sprintf("elapsed=%ds content=%d reasoning=%d finish=%q done=%v", int(time.Since(started).Seconds()), len([]rune(sb.String())), reasoning, finish, sawDone)
	if !sawDone && finish == "" {
		return sb.String(), u, true, fmt.Errorf("流中断(%s)", diag)
	}
	if strings.TrimSpace(sb.String()) == "" {
		return "", u, false, fmt.Errorf("模型无正文输出(%s)", diag)
	}
	if finish == "length" {
		return sb.String(), u, false, fmt.Errorf("输出被截断(%s)", diag)
	}
	return sb.String(), u, false, nil
}

var rrJSONBlockRe = regexp.MustCompile("(?s)```json\\s*(\\{.*?\\})\\s*```")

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
	ms := rrJSONBlockRe.FindAllStringSubmatchIndex(content, -1)
	if len(ms) == 0 {
		return "", nil, fmt.Errorf("缺少最后的 ```json 代码块")
	}
	last := ms[len(ms)-1]
	js := content[last[2]:last[3]]
	md := strings.TrimSpace(content[:last[0]])
	var j map[string]interface{}
	if err := json.Unmarshal([]byte(js), &j); err != nil {
		return "", nil, fmt.Errorf("json 解析失败: %v", err)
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
		acct = 90000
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
			errs = append(errs, fmt.Sprintf("仓位 $%.0f 超过约 %.0f%%", spent, maxPct))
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

func rrPlanText(j map[string]interface{}) string {
	plan, _ := j["plan"].([]interface{})
	parts := []string{}
	for _, x := range plan {
		m, ok := x.(map[string]interface{})
		if !ok || toF(m["shares"]) == 0 {
			continue
		}
		if toF(m["price"]) > 0 {
			parts = append(parts, fmt.Sprintf("第%v笔：约$%v买%v股", m["tranche"], m["price"], m["shares"]))
		} else if toF(m["price_below"]) > 0 {
			parts = append(parts, fmt.Sprintf("第%v笔：跌破约$%v再买%v股", m["tranche"], m["price_below"], m["shares"]))
		}
	}
	if len(parts) == 0 {
		return "暂不建仓"
	}
	return strings.Join(parts, "；")
}

func (s *Service) rrPersist(ctx context.Context, t rrTask, p rrPrompt, modelCode string, ratings []rrRating, j map[string]interface{}, md, prURL string) (int64, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	primary := ratings[0]
	var maxVer sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(version_no) FROM research_company_rating_version WHERE symbol=? FOR UPDATE`, t.Symbol).Scan(&maxVer); err != nil {
		return 0, 0, err
	}
	var prevID sql.NullInt64
	if !maxVer.Valid {
		// 首次：把导入版本快照为 v1
		var repMD sql.NullString
		_ = tx.QueryRowContext(ctx, `SELECT content_md FROM research_company_report WHERE batch_id=? AND symbol=? ORDER BY FIELD(report_type,'featured','ndx','sector') LIMIT 1`, primary.BatchID, t.Symbol).Scan(&repMD)
		r, err := tx.ExecContext(ctx, `INSERT INTO research_company_rating_version(symbol,version_no,batch_id,rating_id,trigger_type,rating,total_score,score_valuation,score_growth,
 score_financial,score_return,score_moat,score_catalyst,account_rule,conclusion,action_plan,target_price,price,content_md,create_time)
SELECT symbol,1,batch_id,id,'import',rating,total_score,score_valuation,score_growth,score_financial,score_return,score_moat,score_catalyst,account_rule,conclusion,action_plan,target_price,price,?,create_time
FROM research_company_rating WHERE id=?`, repMD, primary.ID)
		if err != nil {
			return 0, 0, err
		}
		id, _ := r.LastInsertId()
		prevID = sql.NullInt64{Int64: id, Valid: true}
		maxVer = sql.NullInt64{Int64: 1, Valid: true}
	} else {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM research_company_rating_version WHERE symbol=? AND version_no=?`, t.Symbol, maxVer.Int64).Scan(&id); err == nil {
			prevID = sql.NullInt64{Int64: id, Valid: true}
		}
	}
	verNo := int(maxVer.Int64) + 1
	sc, _ := j["scores"].(map[string]interface{})
	jraw, _ := json.Marshal(j)
	var target interface{}
	if v := toF(j["target_price"]); v > 0 {
		target = v
	}
	var price interface{}
	if v := toF(j["price"]); v > 0 {
		price = v
	}
	hard := strOr(j["hard_flaw"])
	if j["hard_flaw"] == nil {
		hard = ""
	}
	plan := rrPlanText(j)
	conclusion := strOr(j["conclusion"])
	acct := strOr(j["account_rule"])
	r, err := tx.ExecContext(ctx, `INSERT INTO research_company_rating_version(symbol,version_no,batch_id,rating_id,trigger_type,source_accession,source_url,task_id,rating,total_score,
 score_valuation,score_growth,score_financial,score_return,score_moat,score_catalyst,hard_flaw,account_rule,conclusion,action_plan,target_price,price,result_json,content_md,model,prompt_key,prompt_version)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.Symbol, verNo, primary.BatchID, primary.ID, t.Trigger, t.Acc, prURL, t.ID, j["rating"], j["total_score"],
		sc["valuation"], sc["growth"], sc["financial_quality"], sc["shareholder_return"], sc["moat"], sc["catalyst_sentiment"],
		nullStr(hard), nullStr(acct), conclusion, plan, target, price, string(jraw), md, modelCode, p.Key, p.Version)
	if err != nil {
		return 0, 0, err
	}
	verID, _ := r.LastInsertId()
	var lastEarn interface{}
	if t.FiledAt.Valid {
		lastEarn = t.FiledAt.Time.Format("2006-01-02")
	}
	for _, rt := range ratings {
		if _, err := tx.ExecContext(ctx, `UPDATE research_company_rating SET rating=?, total_score=?, score_valuation=?, score_growth=?, score_financial=?, score_return=?,
 score_moat=?, score_catalyst=?, conclusion=?, action_plan=?, target_price=COALESCE(?,target_price),
 target_upside=IF(COALESCE(?,target_price) IS NOT NULL AND price>0, COALESCE(?,target_price)/price-1, target_upside),
 account_rule=COALESCE(?,account_rule), version_no=?, trigger_type=?, prev_version_id=?, source_accession=?, analyzed_at=UTC_TIMESTAMP(),
 last_earnings=COALESCE(?,last_earnings) WHERE id=?`,
			j["rating"], j["total_score"], sc["valuation"], sc["growth"], sc["financial_quality"], sc["shareholder_return"], sc["moat"], sc["catalyst_sentiment"],
			conclusion, plan, target, target, target, nullStr(acct), verNo, t.Trigger, prevID, t.Acc, lastEarn, rt.ID); err != nil {
			return 0, 0, err
		}
		title := fmt.Sprintf("%s 财报后更新 v%d", t.Symbol, verNo)
		if _, err := tx.ExecContext(ctx, `INSERT INTO research_company_report(batch_id,symbol,report_type,title,source_doc,content_md) VALUES(?,?,'earnings',?,?,?)
ON DUPLICATE KEY UPDATE title=VALUES(title), source_doc=VALUES(source_doc), content_md=VALUES(content_md)`,
			rt.BatchID, t.Symbol, title, rrTrunc(prURL, 250), md); err != nil {
			return 0, 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE research_earnings_calendar SET status='analyzed' WHERE symbol=? AND accession_no=?`, t.Symbol, t.Acc); err != nil {
		return 0, 0, err
	}
	return verID, verNo, tx.Commit()
}

// ---------- SEC 新闻稿 ----------

func rrSecGet(ctx context.Context, url string) ([]byte, error) {
	time.Sleep(150 * time.Millisecond)
	var lastErr error
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		req.Header.Set("User-Agent", rrSecUA())
		resp, err := rrHTTP.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(2 * time.Second)
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
		resp.Body.Close()
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("sec http %d", resp.StatusCode)
			time.Sleep(3 * time.Second)
			continue
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("sec http %d %s", resp.StatusCode, url)
		}
		return b, nil
	}
	return nil, lastErr
}

func rrCIK(ctx context.Context, db *sql.DB, sym string) (string, error) {
	var cik sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT cik FROM research_earnings_calendar WHERE symbol=? AND cik IS NOT NULL AND cik<>'' LIMIT 1`, sym).Scan(&cik)
	if cik.String != "" {
		return cik.String, nil
	}
	b, err := rrSecGet(ctx, "https://www.sec.gov/files/company_tickers.json")
	if err != nil {
		return "", err
	}
	var raw map[string]struct {
		CIK    int64  `json:"cik_str"`
		Ticker string `json:"ticker"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return "", err
	}
	want := strings.ReplaceAll(strings.ToUpper(sym), ".", "-")
	for _, v := range raw {
		if strings.ToUpper(v.Ticker) == want {
			return fmt.Sprintf("%010d", v.CIK), nil
		}
	}
	return "", fmt.Errorf("SEC 无 %s 的 CIK", sym)
}

type rrHit struct{ Acc, Form, Accepted string }

// rrLatestRelease 手动触发：最近 120 天的 8-K(2.02) / 6-K / 20-F / 40-F（6-K 取正文像财报的那一份）。
func rrLatestRelease(ctx context.Context, db *sql.DB, sym string) (rrHit, error) {
	cik, err := rrCIK(ctx, db, sym)
	if err != nil {
		return rrHit{}, err
	}
	b, err := rrSecGet(ctx, "https://data.sec.gov/submissions/CIK"+cik+".json")
	if err != nil {
		return rrHit{}, err
	}
	var sub struct {
		Filings struct {
			Recent struct {
				Acc   []string `json:"accessionNumber"`
				Date  []string `json:"filingDate"`
				Acpt  []string `json:"acceptanceDateTime"`
				Form  []string `json:"form"`
				Items []string `json:"items"`
				Doc   []string `json:"primaryDocument"`
			} `json:"recent"`
		} `json:"filings"`
	}
	if err := json.Unmarshal(b, &sub); err != nil {
		return rrHit{}, err
	}
	r := sub.Filings.Recent
	since := time.Now().AddDate(0, 0, -120).Format("2006-01-02")
	for i := range r.Acc {
		if i >= len(r.Date) || r.Date[i] < since {
			break
		}
		acpt := strings.Replace(strings.TrimSuffix(r.Acpt[i], ".000Z"), "T", " ", 1)
		switch r.Form[i] {
		case "8-K":
			if i < len(r.Items) && strings.Contains(r.Items[i], "2.02") {
				return rrHit{r.Acc[i], r.Form[i], acpt}, nil
			}
		case "6-K":
			doc, err := rrSecGet(ctx, rrDocURL(cik, r.Acc[i], r.Doc[i]))
			if err == nil && rrEarnRe.MatchString(rrStrip(string(doc))) {
				return rrHit{r.Acc[i], r.Form[i], acpt}, nil
			}
			// 6-K 正文通常在 EX-99；看索引里的展品
			if txt, _, err := rrExhibitText(ctx, cik, r.Acc[i], 20000); err == nil && rrEarnRe.MatchString(txt) {
				return rrHit{r.Acc[i], r.Form[i], acpt}, nil
			}
		case "20-F", "40-F":
			return rrHit{r.Acc[i], r.Form[i], acpt}, nil
		}
	}
	return rrHit{}, fmt.Errorf("%s 近 120 天无财报发布信号", sym)
}

var rrEarnRe = regexp.MustCompile(`(?i)(quarter|q[1-4]|half[- ]year|full[- ]year|annual)[^.]{0,120}(results|net sales|revenue|earnings)|(results|earnings)[^.]{0,80}(quarter|q[1-4]|fiscal)`)

func rrDocURL(cik, acc, doc string) string {
	return fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%s/%s/%s", strings.TrimLeft(cik, "0"), strings.ReplaceAll(acc, "-", ""), doc)
}

var (
	rrScriptRe = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)>`)
	rrBrRe     = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/tr|/li|/h[1-6]|/table)[^>]*>`)
	rrTdRe     = regexp.MustCompile(`(?i)<\s*/t[dh][^>]*>`)
	rrTagRe    = regexp.MustCompile(`(?s)<[^>]*>`)
	rrSpRe     = regexp.MustCompile(`[ \t\x{00a0}]+`)
	rrNlRe     = regexp.MustCompile(`\n\s*\n+`)
	rrPipeRe   = regexp.MustCompile(`(\|\s*){2,}`)
)

func rrStrip(h string) string {
	h = rrScriptRe.ReplaceAllString(h, " ")
	h = rrBrRe.ReplaceAllString(h, "\n")
	h = rrTdRe.ReplaceAllString(h, " | ")
	h = rrTagRe.ReplaceAllString(h, " ")
	h = html.UnescapeString(h)
	h = rrSpRe.ReplaceAllString(h, " ")
	lines := strings.Split(h, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		l = rrPipeRe.ReplaceAllString(l, "| ")
		l = strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "|"))
		if l != "" {
			out = append(out, l)
		}
	}
	return rrNlRe.ReplaceAllString(strings.Join(out, "\n"), "\n")
}

// rrExhibitText 取 filing 索引中的 EX-99.x（优先 99.1），无则取主文档。
func rrExhibitText(ctx context.Context, cik, acc string, maxChars int) (string, string, error) {
	base := fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%s/%s/", strings.TrimLeft(cik, "0"), strings.ReplaceAll(acc, "-", ""))
	b, err := rrSecGet(ctx, base+"index.json")
	if err != nil {
		return "", "", err
	}
	var idx struct {
		Directory struct {
			Item []struct {
				Name string `json:"name"`
				Size string `json:"size"`
			} `json:"item"`
		} `json:"directory"`
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		return "", "", err
	}
	type cand struct {
		name  string
		score int
		size  int
	}
	cs := []cand{}
	for _, it := range idx.Directory.Item {
		n := strings.ToLower(it.Name)
		if !(strings.HasSuffix(n, ".htm") || strings.HasSuffix(n, ".html") || strings.HasSuffix(n, ".txt")) || strings.Contains(n, "index") {
			continue
		}
		sz, _ := strconv.Atoi(it.Size)
		sc := 0
		compact := strings.NewReplacer("-", "", "_", "", ".", "").Replace(n)
		switch {
		case strings.Contains(compact, "ex991") || strings.Contains(compact, "exhibit991") || strings.Contains(compact, "ex9901"):
			sc = 100
		case strings.Contains(compact, "ex99") || strings.Contains(compact, "exhibit99"):
			sc = 80
		case strings.Contains(n, "press") || strings.Contains(n, "earn") || strings.Contains(n, "result"):
			sc = 60
		case strings.HasSuffix(n, ".txt"):
			sc = -10
		default:
			sc = 10
		}
		cs = append(cs, cand{it.Name, sc, sz})
	}
	if len(cs) == 0 {
		return "", "", fmt.Errorf("filing 无 htm 文档")
	}
	sort.SliceStable(cs, func(a, b int) bool {
		if cs[a].score != cs[b].score {
			return cs[a].score > cs[b].score
		}
		return cs[a].size > cs[b].size
	})
	var sb strings.Builder
	first := ""
	for i, c := range cs {
		if i >= 3 || sb.Len() >= maxChars {
			break
		}
		if c.score < 60 && sb.Len() > 3000 {
			break
		}
		d, err := rrSecGet(ctx, base+c.name)
		if err != nil {
			continue
		}
		txt := rrStrip(string(d))
		if len(txt) < 300 {
			continue
		}
		if first == "" {
			first = base + c.name
		}
		sb.WriteString("\n=== " + c.name + " ===\n")
		sb.WriteString(txt)
	}
	out := sb.String()
	if r := []rune(out); len(r) > maxChars {
		out = string(r[:maxChars]) + "\n…（截断）"
	}
	if strings.TrimSpace(out) == "" {
		return "", "", fmt.Errorf("filing 文档为空")
	}
	return out, first, nil
}

func rrFetchPressRelease(ctx context.Context, db *sql.DB, sym, acc string, params map[string]interface{}, maxChars int) (string, string, error) {
	if strings.HasPrefix(acc, "manual-") {
		return "", "", fmt.Errorf("manual accession 无 SEC 文档")
	}
	cik, err := rrCIK(ctx, db, sym)
	if err != nil {
		return "", "", err
	}
	txt, url, err := rrExhibitText(ctx, cik, acc, maxChars)
	if err == nil && len([]rune(txt)) >= 1500 {
		return txt, url, nil
	}
	// 外国发行人 IR 页兜底：params_json.ir_fallback_urls = {"SYM": "https://..."}
	if m, ok := params["ir_fallback_urls"].(map[string]interface{}); ok {
		if u := strOr(m[sym]); u != "" {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
			req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; SFPResearch/1.0)")
			if resp, e := rrHTTP.Do(req); e == nil {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
				resp.Body.Close()
				if resp.StatusCode == 200 {
					ir := rrStrip(string(b))
					if r := []rune(ir); len(r) > maxChars {
						ir = string(r[:maxChars])
					}
					return strings.TrimSpace(txt + "\n=== IR 页 " + u + " ===\n" + ir), u, nil
				}
			}
		}
	}
	if err != nil {
		return "", "", err
	}
	return txt, url, nil
}

func rrInt(v interface{}, def int) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	}
	return def
}

func rrTrunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
