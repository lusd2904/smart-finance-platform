package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

// EvidenceItem represents one numbered verifiable source fact fed into multi-agent debate.
type EvidenceItem struct {
	ID      string `json:"id"` // e.g. src1, src2
	Source  string `json:"source"`
	Summary string `json:"summary"`
}

// DebateRoleOutput captures one analyst perspective in the multi-role debate.
type DebateRoleOutput struct {
	Role         string   `json:"role"` // bull | bear | risk
	Stance       string   `json:"stance"`
	Thesis       string   `json:"thesis"`
	KeyPoints    []string `json:"keyPoints"`
	CitedSources []string `json:"citedSources"`
	Confidence   int      `json:"confidence"`
}

// DebateResult stores Bull/Bear/Risk multi-agent arguments, final synthesis, and hallucination audit.
type DebateResult struct {
	Symbol                string           `json:"symbol"`
	Market                string           `json:"market"`
	Bull                  DebateRoleOutput `json:"bull"`
	Bear                  DebateRoleOutput `json:"bear"`
	Risk                  DebateRoleOutput `json:"risk"`
	Verdict               string           `json:"verdict"`
	JudgeSummary          string           `json:"judgeSummary"`
	Confidence            int              `json:"confidence"`
	CitationValid         bool             `json:"citationValid"`
	NumberCheckPassed     bool             `json:"numberCheckPassed"`
	HallucinationWarnings []string         `json:"hallucinationWarnings,omitempty"`
	EvidenceCount         int              `json:"evidenceCount"`
	ModelName             string           `json:"modelName,omitempty"`
}

var (
	citeTagRe   = regexp.MustCompile(`(?i)\[src(\d+)\]`)
	claimNumRe  = regexp.MustCompile(`(?:\d{1,3}(?:,\d{3})+|\d+(?:\.\d+)?)`)
	srcRefStrip = regexp.MustCompile(`(?i)\[src\d+\]`)
)

func extractCorpusNumbers(s string) []float64 {
	cleaned := srcRefStrip.ReplaceAllString(strings.ReplaceAll(s, ",", ""), " ")
	matches := claimNumRe.FindAllString(cleaned, -1)
	out := make([]float64, 0, len(matches))
	for _, m := range matches {
		v, err := strconv.ParseFloat(m, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		out = append(out, math.Abs(v))
	}
	return out
}

func isTrivialNonMetricNum(raw string, val float64) bool {
	// Calendar years (1990..2035), small list ordinals/day counts (<= 10) unless decimal
	if !strings.Contains(raw, ".") {
		if val >= 1990 && val <= 2035 {
			return true
		}
		if val <= 10 {
			return true
		}
	}
	return false
}

func numberMatchesCorpus(target float64, corpus []float64) bool {
	for _, cv := range corpus {
		if math.Abs(target-cv) <= 0.05 {
			return true
		}
		denom := math.Max(math.Abs(cv), math.Abs(target))
		if denom > 0 && math.Abs(target-cv)/denom <= 0.05 {
			return true
		}
	}
	return false
}

// ValidateDebateCitationsAndNumbers enforces [src#] source tags and verifies claimed quantitative metrics
// against the provided EvidenceItem pool to fail-closed against numeric hallucinations.
func ValidateDebateCitationsAndNumbers(evidences []EvidenceItem, text string, cited []string) (citationValid bool, numberValid bool, warnings []string) {
	if len(evidences) == 0 {
		return false, true, []string{"无可用证据池"}
	}
	validIDs := make(map[string]bool, len(evidences))
	corpus := make([]float64, 0, len(evidences)*4)
	for i, ev := range evidences {
		id := strings.ToLower(strings.TrimSpace(ev.ID))
		if id == "" {
			id = fmt.Sprintf("src%d", i+1)
		}
		validIDs[id] = true
		corpus = append(corpus, extractCorpusNumbers(ev.Summary+" "+ev.Source)...)
	}

	foundTags := citeTagRe.FindAllStringSubmatch(text, -1)
	seenRef := map[string]bool{}
	citationOK := true
	for _, m := range foundTags {
		tag := "src" + m[1]
		seenRef[tag] = true
		if !validIDs[tag] {
			citationOK = false
			warnings = append(warnings, fmt.Sprintf("引用编号不存在: [%s]", tag))
		}
	}
	for _, c := range cited {
		norm := strings.ToLower(strings.Trim(strings.TrimSpace(c), "[]"))
		if norm == "" {
			continue
		}
		seenRef[norm] = true
		if !validIDs[norm] {
			citationOK = false
			warnings = append(warnings, fmt.Sprintf("declared cited source 不存在: %s", c))
		}
	}
	if len(seenRef) == 0 {
		citationOK = false
		warnings = append(warnings, "论证未附带任何 [src#] 来源引用")
	}

	numberOK := true
	cleanedText := srcRefStrip.ReplaceAllString(strings.ReplaceAll(text, ",", ""), " ")
	for _, raw := range claimNumRe.FindAllString(cleanedText, -1) {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			continue
		}
		av := math.Abs(v)
		if isTrivialNonMetricNum(raw, av) {
			continue
		}
		if !numberMatchesCorpus(av, corpus) {
			numberOK = false
			warnings = append(warnings, fmt.Sprintf("未经证据核实的数值声明: %s", raw))
		}
	}
	return citationOK, numberOK, warnings
}

func formatEvidencePromptBlock(evidences []EvidenceItem) string {
	var sb strings.Builder
	sb.WriteString("【可用只读事实证据池（必须使用 [srcN] 引用且严禁编造证据外的数字）】\n")
	for i, ev := range evidences {
		id := strings.TrimSpace(ev.ID)
		if id == "" {
			id = fmt.Sprintf("src%d", i+1)
		}
		sb.WriteString(fmt.Sprintf("[%s] (%s): %s\n",
			id,
			strings.TrimSpace(ev.Source),
			llm.TruncateRunes(strings.TrimSpace(ev.Summary), 320),
		))
	}
	wrapped, _ := wrapUntrustedSECFiling(sb.String())
	return wrapped
}

func parseRoleOutputJSON(raw, defaultRole, defaultStance string) DebateRoleOutput {
	out := DebateRoleOutput{
		Role:       defaultRole,
		Stance:     defaultStance,
		Confidence: 60,
	}
	cleaned := llm.StripThinkTags(raw)
	// Strip markdown fence if any
	if idx := strings.Index(cleaned, "{"); idx >= 0 {
		if end := strings.LastIndex(cleaned, "}"); end > idx {
			cleaned = cleaned[idx : end+1]
		}
	}
	var parsed struct {
		Stance       string   `json:"stance"`
		Thesis       string   `json:"thesis"`
		KeyPoints    []string `json:"keyPoints"`
		CitedSources []string `json:"citedSources"`
		Confidence   int      `json:"confidence"`
	}
	if err := json.Unmarshal([]byte(llm.RepairJSON(cleaned)), &parsed); err != nil {
		out.Thesis = llm.TruncateRunes(strings.TrimSpace(raw), 240)
		return out
	}
	if strings.TrimSpace(parsed.Stance) != "" {
		out.Stance = strings.TrimSpace(parsed.Stance)
	}
	out.Thesis = strings.TrimSpace(parsed.Thesis)
	out.KeyPoints = parsed.KeyPoints
	out.CitedSources = parsed.CitedSources
	if parsed.Confidence > 0 && parsed.Confidence <= 100 {
		out.Confidence = parsed.Confidence
	}
	return out
}

// RunBullBearRiskDebate conducts structured Bull/Bear/Risk debate over numbered evidences
// and enforces fail-closed citation & numeric grounding validation.
func RunBullBearRiskDebate(
	ctx context.Context,
	client *llm.Client,
	model aiModelRow,
	symbol, market string,
	evidences []EvidenceItem,
) DebateResult {
	res, _ := runBullBearRiskDebateWithStatus(ctx, client, model, symbol, market, evidences)
	return res
}

func runBullBearRiskDebateWithStatus(ctx context.Context, client *llm.Client, model aiModelRow, symbol, market string, evidences []EvidenceItem) (DebateResult, bool) {
	res := DebateResult{
		Symbol:            symbol,
		Market:            market,
		Verdict:           "持有观望",
		Confidence:        55,
		CitationValid:     false,
		NumberCheckPassed: true,
		EvidenceCount:     len(evidences),
		ModelName:         model.ModelCode,
	}
	if len(evidences) == 0 {
		res.JudgeSummary = "证据不足，跳过多角色辩论"
		return res, false
	}
	for i := range evidences {
		if strings.TrimSpace(evidences[i].ID) == "" {
			evidences[i].ID = fmt.Sprintf("src%d", i+1)
		}
	}
	evBlock := formatEvidencePromptBlock(evidences)

	// Offline/test deterministic fallback when LLM client or model is unavailable
	if client == nil || strings.TrimSpace(model.BaseURL) == "" || strings.TrimSpace(model.ModelCode) == "" {
		first := evidences[0].ID
		res.Bull = DebateRoleOutput{
			Role: "bull", Stance: "看多",
			Thesis:       fmt.Sprintf("核心量化与基本面指标保持稳健 [%s]", first),
			KeyPoints:    []string{fmt.Sprintf("依据 [%s]: %s", first, llm.TruncateRunes(evidences[0].Summary, 100))},
			CitedSources: []string{first},
			Confidence:   65,
		}
		res.Bear = DebateRoleOutput{
			Role: "bear", Stance: "看空质疑",
			Thesis:       fmt.Sprintf("仍需防范估值回调与短期波动 [%s]", first),
			CitedSources: []string{first},
			Confidence:   60,
		}
		res.Risk = DebateRoleOutput{
			Role: "risk", Stance: "风控裁决",
			Thesis:       fmt.Sprintf("建议分仓控制回撤并跟踪下一期财报 [%s]", first),
			CitedSources: []string{first},
			Confidence:   65,
		}
		res.JudgeSummary = "规则兜底：多空观点聚焦仓位与回撤纪律"
		res.CitationValid = true
		return res, false
	}

	temp := model.Temperature
	if temp <= 0 || temp > 0.5 {
		temp = 0.25
	}

	askRole := func(roleName, rolePrompt, priorContext, defStance string) (DebateRoleOutput, bool) {
		sys := "你是机构投研团队成员。严格基于给定 [srcN] 证据输出纯 JSON（不含 markdown 代码块）：{\"stance\":\"看多/谨慎/中性/回避\",\"thesis\":\"100字内核心论点(须包含[src1]等引用)\",\"keyPoints\":[\"要点1 [src1]\"],\"citedSources\":[\"src1\"],\"confidence\":70}。禁止编造证据中不存在的数值！"
		user := fmt.Sprintf("标的：%s（%s）\n角色要求：%s\n\n%s\n%s", symbol, market, rolePrompt, evBlock, priorContext)
		raw, err := client.ChatCompletion(ctx, model.BaseURL, model.APIKey, model.ModelCode, sys, nil, user, temp)
		if err != nil {
			return DebateRoleOutput{Role: roleName, Stance: defStance, Thesis: llm.TruncateRunes(evidences[0].Summary, 120) + fmt.Sprintf(" [%s]", evidences[0].ID), CitedSources: []string{evidences[0].ID}, Confidence: 50}, false
		}
		return parseRoleOutputJSON(raw, roleName, defStance), true
	}

	var roleOK int
	var bullOK bool
	res.Bull, bullOK = askRole("bull", "作为【多头研究员】，挖掘基本面增速、量价动量与正向催化剂。", "", "看多")
	if bullOK {
		roleOK++
	}
	bearCtx := fmt.Sprintf("\n【多头观点供你反驳质疑】：%s\n", res.Bull.Thesis)
	var bearOK bool
	res.Bear, bearOK = askRole("bear", "作为【空头质疑研究员】，逐条反驳多头盲区，聚焦估值泡沫、业绩风险与负面事件。", bearCtx, "谨慎")
	if bearOK {
		roleOK++
	}
	riskCtx := fmt.Sprintf("\n【多头】%s\n【空头】%s\n", res.Bull.Thesis, res.Bear.Thesis)
	var riskOK bool
	res.Risk, riskOK = askRole("risk", "作为【首席风控与裁决官】，权衡多空论据并给出最终仓位纪律与结论（verdict）。", riskCtx, "中性")
	if riskOK {
		roleOK++
	}

	// Collect all arguments & run anti-hallucination validator
	var allText strings.Builder
	var allCited []string
	for _, r := range []DebateRoleOutput{res.Bull, res.Bear, res.Risk} {
		allText.WriteString(r.Thesis)
		allText.WriteByte(' ')
		for _, kp := range r.KeyPoints {
			allText.WriteString(kp)
			allText.WriteByte(' ')
		}
		allCited = append(allCited, r.CitedSources...)
	}
	citOK, numOK, warns := ValidateDebateCitationsAndNumbers(evidences, allText.String(), allCited)
	res.CitationValid = citOK
	res.NumberCheckPassed = numOK
	res.HallucinationWarnings = warns

	avgConf := (res.Bull.Confidence + res.Bear.Confidence + res.Risk.Confidence) / 3
	if !citOK || !numOK {
		// Fail-closed: penalize confidence when citations or numbers are ungrounded
		if avgConf > 45 {
			avgConf = 45
		}
	}
	res.Confidence = avgConf
	res.Verdict = res.Risk.Stance
	if res.Verdict == "" {
		res.Verdict = "持有观望"
	}
	res.JudgeSummary = res.Risk.Thesis
	return res, riskOK && roleOK >= 2
}

func (s *Service) enrichTopPicksWithDebate(ctx context.Context, mkt string, picked []map[string]interface{}) {
	s.enrichTopPicksWithDebateAt(ctx, mkt, "", picked)
}

func (s *Service) enrichTopPicksWithDebateAt(ctx context.Context, mkt, tradeDate string, picked []map[string]interface{}) {
	if s == nil || len(picked) == 0 {
		return
	}
	asOf := strings.TrimSpace(tradeDate)
	if asOf == "" {
		asOf = strings.TrimSpace(stringFrom(picked[0]["tradeDate"]))
	}
	if asOf == "" {
		asOf = pickMarketToday(mkt)
	}
	topN := 3
	if len(picked) < topN {
		topN = len(picked)
	}
	for _, row := range picked {
		preReco := stringFrom(row["recommendation"])
		row["preDebateRecommendation"] = preReco
		m, ok := row["metrics"].(map[string]interface{})
		if !ok || m == nil {
			m = map[string]interface{}{}
			row["metrics"] = m
		}
		m["preDebateRecommendation"] = preReco
	}
	debateAB := s.loadDebateABState(ctx, mkt, asOf)
	models, err := s.listMarketModels(ctx)
	if err != nil || len(models) == 0 {
		if debateAB.Degraded {
			for i := 0; i < topN; i++ {
				if m, ok := picked[i]["metrics"].(map[string]interface{}); ok && m != nil {
					m["debateDegraded"] = true
					m["debateDegradeReason"] = debateAB.Reason
					m["debateDowngraded"] = false
				}
				picked[i]["debateDowngraded"] = false
				picked[i]["debateDegraded"] = true
				picked[i]["debateDegradeReason"] = debateAB.Reason
			}
		}
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i := 0; i < topN; i++ {
		row := picked[i]
		sem <- struct{}{}
		wg.Add(1)
		go func(row map[string]interface{}) {
			defer wg.Done()
			defer func() { <-sem }()
			sym := stringFrom(row["symbol"])
			m, _ := row["metrics"].(map[string]interface{})
			if sym == "" || m == nil {
				return
			}
			evidences := []EvidenceItem{{ID: "src1", Source: "量化多因子", Summary: fmt.Sprintf("选股综合分 %.2f，20日涨幅 %s，RSI14=%.1f，舆情分=%.1f，目标权重=%.1f%%", floatFrom(row["pickScore"]), formatDebateReturn20(floatFrom(m["return20"])), floatFrom(m["rsi14"]), floatFrom(row["sentimentScore"]), floatFrom(m["targetWeight"])*100)}}
			for _, key := range []string{"fundamentalScore", "absaSentimentScore", "sectorFlowScore"} {
				if value, ok := m[key]; ok {
					evidences = append(evidences, EvidenceItem{ID: fmt.Sprintf("src%d", len(evidences)+1), Source: "量化因子分项", Summary: fmt.Sprintf("%s=%.2f", key, floatFrom(value))})
				}
			}
			evidences = append(evidences, s.loadDebateABSAEvidencesAt(ctx, mkt, sym, asOf)...)
			evidences = append(evidences, s.loadDebateFinancialEvidenceAt(ctx, mkt, sym, asOf)...)
			if v, ok := m["mlEnsembleScore"]; ok {
				evidences = append(evidences, EvidenceItem{ID: fmt.Sprintf("src%d", len(evidences)+1), Source: "ML排序模型", Summary: fmt.Sprintf("ML集成评分 %.2f，校准上涨概率 %.1f%%，预测5日超额 %.2f%%", floatFrom(v), floatFrom(m["mlCalibratedProb"])*100, floatFrom(m["mlPredExcess5d"]))})
			}
			if sn, ok := row["symbolNews"].(map[string]interface{}); ok {
				if arr, ok := sn["news"].([]map[string]interface{}); ok && len(arr) > 0 {
					var titles []string
					for j, nw := range arr {
						if j >= 3 {
							break
						}
						titles = append(titles, stringFrom(nw["title"]))
					}
					if len(titles) > 0 {
						evidences = append(evidences, EvidenceItem{ID: fmt.Sprintf("src%d", len(evidences)+1), Source: "近期新闻事件", Summary: strings.Join(titles, "；")})
					}
				}
			}
			renumberDebateEvidences(evidences)
			var result DebateResult
			debateCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			for _, model := range models {
				if debateCtx.Err() != nil {
					break
				}
				attempt, ok := runBullBearRiskDebateWithStatus(debateCtx, s.llm, model, sym, mkt, evidences)
				result = attempt
				if ok {
					break
				}
			}
			m["debate"] = result
			row["debateVerdict"] = result.Verdict
			m["debateVerdict"] = result.Verdict
			if debateAB.Degraded {
				m["debateDegraded"] = true
				m["debateDegradeReason"] = debateAB.Reason
				m["debateDowngraded"] = false
				row["debateDowngraded"] = false
				row["debateDegraded"] = true
				row["debateDegradeReason"] = debateAB.Reason
			} else {
				m["debateDowngraded"] = false
				applyDebateRecommendation(row, m, result)
				downgraded := boolFrom(m["debateDowngraded"], false)
				row["debateDowngraded"] = downgraded
				m["debateDowngraded"] = downgraded
			}
			row["metrics"] = m
		}(row)
	}
	wg.Wait()
}

type debateABState struct {
	Degraded bool
	Reason   string
}

func (s *Service) loadDebateABState(ctx context.Context, mkt, asOf string) debateABState {
	state := debateABState{}
	if s == nil || s.db == nil {
		return state
	}
	asOf = strings.TrimSpace(asOf)
	if asOf == "" {
		asOf = pickMarketToday(mkt)
	}
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var degraded sql.NullInt64
	var reason sql.NullString
	err := s.db.QueryRowContext(queryCtx, `SELECT IFNULL(debate_degraded,0), IFNULL(degrade_reason,'')
FROM algo_debate_ab_attribution WHERE market = ? AND horizon = 5 AND as_of <= ?
ORDER BY as_of DESC LIMIT 1`, mkt, asOf).Scan(&degraded, &reason)
	if err == nil {
		state.Degraded = degraded.Int64 == 1
		state.Reason = strings.TrimSpace(reason.String)
	}
	return state
}

func debateMissingSchema(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "1146") || strings.Contains(msg, "1054") || strings.Contains(msg, "doesn't exist") || strings.Contains(msg, "unknown column")
}

func debateUnknownColumn(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	marker := "unknown column"
	idx := strings.Index(msg, marker)
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(err.Error()[idx+len(marker):])
	if rest == "" {
		return ""
	}
	quote := rest[0]
	if quote != '\'' && quote != '`' {
		return ""
	}
	if end := strings.IndexByte(rest[1:], quote); end >= 0 {
		return strings.TrimSpace(rest[1 : end+1])
	}
	return ""
}

func (s *Service) loadDebateABSAEvidences(ctx context.Context, mkt, sym string) []EvidenceItem {
	return s.loadDebateABSAEvidencesAt(ctx, mkt, sym, "")
}

func (s *Service) loadDebateABSAEvidencesAt(ctx context.Context, mkt, sym, asOf string) []EvidenceItem {
	if s == nil || s.db == nil {
		return nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	asOf = strings.TrimSpace(asOf)
	backfill := asOf != "" && isPickBackfill(asOf, pickMarketToday(mkt))
	query := `SELECT event_type, role, sentiment, surprise, novelty, high_risk, IFNULL(summary,''), event_time
FROM sentiment_entity_impact WHERE market = ? AND symbol = ? AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR) AND COALESCE(revoked,0)=0
ORDER BY event_time DESC LIMIT 3`
	args := []interface{}{mkt, sym}
	if backfill {
		loc, err := time.LoadLocation(marketTZName[strings.ToUpper(strings.TrimSpace(mkt))])
		if err != nil {
			loc = time.UTC
		}
		day, err := time.ParseInLocation("2006-01-02", asOf, loc)
		if err != nil {
			return nil
		}
		endUTC := time.Date(day.Year(), day.Month(), day.Day(), 23, 59, 59, 0, loc).UTC()
		startUTC := endUTC.Add(-72 * time.Hour)
		query = `SELECT event_type, role, sentiment, surprise, novelty, high_risk, IFNULL(summary,''), event_time
FROM sentiment_entity_impact WHERE market = ? AND symbol = ? AND event_time >= ? AND event_time <= ? AND COALESCE(revoked,0)=0
ORDER BY event_time DESC LIMIT 3`
		args = []interface{}{mkt, sym, startUTC, endUTC}
	}
	rows, err := s.db.QueryContext(queryCtx, query, args...)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "1054") {
		query = strings.Replace(query, " AND COALESCE(revoked,0)=0", "", 1)
		rows, err = s.db.QueryContext(queryCtx, query, args...)
	}
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]EvidenceItem, 0, 3)
	for rows.Next() {
		var eventType, role, summary sql.NullString
		var sentiment, surprise, novelty sql.NullFloat64
		var highRisk sql.NullInt64
		var eventTime sql.NullTime
		if rows.Scan(&eventType, &role, &sentiment, &surprise, &novelty, &highRisk, &summary, &eventTime) != nil {
			return nil
		}
		parts := []string{fmt.Sprintf("事件类型=%s", eventType.String), fmt.Sprintf("角色=%s", role.String)}
		if sentiment.Valid {
			parts = append(parts, fmt.Sprintf("情绪=%.2f", sentiment.Float64))
		}
		if surprise.Valid {
			parts = append(parts, fmt.Sprintf("惊喜度=%.2f", surprise.Float64))
		}
		if novelty.Valid {
			parts = append(parts, fmt.Sprintf("新颖度=%.2f", novelty.Float64))
		}
		parts = append(parts, fmt.Sprintf("高危=%t", highRisk.Int64 == 1))
		if eventTime.Valid {
			parts = append(parts, "事件时间="+eventTime.Time.Format(time.RFC3339))
		}
		if strings.TrimSpace(summary.String) != "" {
			parts = append(parts, "摘要="+strings.TrimSpace(summary.String))
		}
		out = append(out, EvidenceItem{ID: fmt.Sprintf("src%d", len(out)+1), Source: "ABSA结构化事件", Summary: fmt.Sprintf("事件%d：%s", len(out)+1, strings.Join(parts, "，"))})
	}
	if rows.Err() != nil {
		return nil
	}
	return out
}

func (s *Service) loadDebateFinancialEvidence(ctx context.Context, mkt, sym string) []EvidenceItem {
	return s.loadDebateFinancialEvidenceAt(ctx, mkt, sym, "")
}

func (s *Service) loadDebateFinancialEvidenceAt(ctx context.Context, mkt, sym, asOf string) []EvidenceItem {
	if s == nil || s.db == nil {
		return nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	columns := []string{"filed_date", "period_end", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "eps_surprise_pct"}
	asOf = strings.TrimSpace(asOf)
	backfill := false
	if asOf != "" {
		if _, err := time.Parse("2006-01-02", asOf); err == nil {
			backfill = isPickBackfill(asOf, pickMarketToday(mkt))
		}
	}
	var rows *sql.Rows
	var err error
	for attempts := 0; attempts < 8; attempts++ {
		order := "period_end DESC"
		if columns[0] == "filed_date" {
			order = "filed_date DESC, period_end DESC"
		}
		where := "market = ? AND symbol = ?"
		args := []interface{}{mkt, sym}
		if backfill {
			if columns[0] == "filed_date" {
				where += " AND ((filed_date IS NOT NULL AND filed_date <= ?) OR (filed_date IS NULL AND period_end <= DATE_SUB(?, INTERVAL 45 DAY)))"
				args = append(args, asOf, asOf)
			} else {
				where += " AND period_end <= DATE_SUB(?, INTERVAL 45 DAY)"
				args = append(args, asOf)
			}
		}
		query := `SELECT ` + strings.Join(columns, ", ") + ` FROM research_company_financials WHERE ` + where + ` ORDER BY ` + order + ` LIMIT 1`
		rows, err = s.db.QueryContext(queryCtx, query, args...)
		if err == nil {
			break
		}
		if !debateMissingSchema(err) {
			return nil
		}
		missing := debateUnknownColumn(err)
		removed := false
		for i, column := range columns {
			if column == missing && column != "period_end" && len(columns) > 1 {
				columns = append(columns[:i], columns[i+1:]...)
				removed = true
				break
			}
		}
		if !removed {
			return nil
		}
	}
	if err != nil || rows == nil {
		return nil
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	values := make([]sql.NullString, len(columns))
	ptrs := make([]interface{}, len(columns))
	for i := range values {
		ptrs[i] = &values[i]
	}
	if rows.Scan(ptrs...) != nil {
		return nil
	}
	fields := make(map[string]string, len(columns))
	for i, column := range columns {
		fields[column] = values[i].String
	}
	parts := make([]string, 0, len(fields))
	for _, column := range []string{"period_end", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "eps_surprise_pct"} {
		if value := strings.TrimSpace(fields[column]); value != "" {
			parts = append(parts, column+"="+value)
		}
	}
	if len(parts) == 0 {
		return nil
	}
	return []EvidenceItem{{ID: "src1", Source: "财报与XBRL指标", Summary: strings.Join(parts, "，")}}
}

func applyDebateRecommendation(row, metrics map[string]interface{}, result DebateResult) {
	v := strings.ToUpper(strings.TrimSpace(result.Verdict + " " + result.Risk.Stance))
	avoid := strings.Contains(v, "回避") || strings.Contains(v, "卖出") || strings.Contains(v, "AVOID") || strings.Contains(v, "SELL")
	highRisk := !result.NumberCheckPassed || len(result.HallucinationWarnings) > 0 || strings.Contains(result.Risk.Thesis, "高危") || strings.Contains(result.Risk.Thesis, "风险")
	rec := stringFrom(row["recommendation"])
	note := ""
	switch {
	case avoid && (rec == "买入" || rec == "关注"):
		row["recommendation"], row["stance"], row["operationAdvice"] = "观望", "中性", "观望"
		note = "多空辩论裁决偏空，已将建议降级为观望"
	case (strings.Contains(v, "不建议买入") || strings.Contains(v, "偏空") || strings.Contains(v, "看空")) && rec == "买入":
		row["recommendation"], row["stance"], row["operationAdvice"] = "关注", "偏多", "关注"
		note = "多空辩论提示偏空，已将买入建议降级为关注"
	case !result.CitationValid && highRisk && rec == "买入":
		row["recommendation"], row["stance"], row["operationAdvice"] = "关注", "偏多", "关注"
		note = "辩论证据校验未通过且存在高危风险，已降低建议等级"
	}
	if note == "" {
		return
	}
	warning := strings.TrimSpace(stringFrom(row["riskWarning"]))
	if warning == "" || warning == "无" {
		row["riskWarning"] = note
	} else {
		row["riskWarning"] = warning + "；" + note
	}
	metrics["debateDowngraded"] = true
	metrics["debateRiskNote"] = note
}

func renumberDebateEvidences(evidences []EvidenceItem) []EvidenceItem {
	for i := range evidences {
		evidences[i].ID = fmt.Sprintf("src%d", i+1)
	}
	return evidences
}

func formatDebateReturn20(returnPct float64) string { return fmt.Sprintf("%.2f%%", returnPct) }
