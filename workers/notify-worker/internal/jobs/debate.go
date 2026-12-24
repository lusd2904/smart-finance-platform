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
	Role                  string                         `json:"role"` // bull | bear | risk
	Stance                string                         `json:"stance"`
	Thesis                string                         `json:"thesis"`
	KeyPoints             []string                       `json:"keyPoints"`
	CitedSources          []string                       `json:"citedSources"`
	Confidence            int                            `json:"confidence"`
	FalsificationTriggers []debateP4FalsificationTrigger `json:"falsificationTriggers,omitempty"`
}

type debateP4FalsificationTrigger struct {
	Metric    string  `json:"metric"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	Horizon   string  `json:"horizon"`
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
	citeTagRe            = regexp.MustCompile(`(?i)\[src(\d+)\]`)
	claimNumRe           = regexp.MustCompile(`[+-]?(?:\d{1,3}(?:,\d{3})+|\d+(?:\.\d+)?)(?:\s*%)?`)
	srcRefStrip          = regexp.MustCompile(`(?i)\[src\d+\]`)
	debateP4MetricNameRe = regexp.MustCompile(`(?i)(?:MA\s*20|MA\s*60|RSI\s*14|ATR\s*14|EMA\s*20|KDJ|52\s*周|10-K|10-Q|20-F|6-K|Q\s*[1-4]|H\s*[12])\b`)
	debateISODateRe      = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2})?(?:Z|[+-]\d{2}:?\d{2})?)?\b`)
	debateTickerCodeRe   = regexp.MustCompile(`(?i)\b\d{4,6}\.(?:HK|SH|SZ|BJ)\b`)
	multiSpaceRe         = regexp.MustCompile(`[ \t]{2,}`)
)

// stripSourceCitations removes internal prompt citation tags such as [src1][src2]
// after validation has completed, keeping user-facing text clean.
func stripSourceCitations(s string) string {
	if s == "" {
		return ""
	}
	cleaned := srcRefStrip.ReplaceAllString(s, "")
	cleaned = multiSpaceRe.ReplaceAllString(cleaned, " ")
	cleaned = strings.NewReplacer(" ，", "，", " 。", "。", " ；", "；", " 、", "、", " ,", ",", " .", ".").Replace(cleaned)
	return strings.TrimSpace(cleaned)
}

func sanitizeDebateRoleForDisplay(role DebateRoleOutput) DebateRoleOutput {
	role.Thesis = stripSourceCitations(role.Thesis)
	if len(role.KeyPoints) > 0 {
		pts := make([]string, len(role.KeyPoints))
		for i, p := range role.KeyPoints {
			pts[i] = stripSourceCitations(p)
		}
		role.KeyPoints = pts
	}
	return role
}

func sanitizeDebateResultForDisplay(res DebateResult) DebateResult {
	res.Bull = sanitizeDebateRoleForDisplay(res.Bull)
	res.Bear = sanitizeDebateRoleForDisplay(res.Bear)
	res.Risk = sanitizeDebateRoleForDisplay(res.Risk)
	res.JudgeSummary = stripSourceCitations(res.JudgeSummary)
	res.Verdict = stripSourceCitations(res.Verdict)
	return res
}

func stripDebateNonMetricTokens(s string) string {
	blank := func(match string) string { return strings.Repeat(" ", len(match)) }
	cleaned := debateISODateRe.ReplaceAllStringFunc(s, blank)
	cleaned = debateTickerCodeRe.ReplaceAllStringFunc(cleaned, blank)
	cleaned = debateP4MetricNameRe.ReplaceAllStringFunc(cleaned, blank)
	return cleaned
}

func extractCorpusNumbers(s string) []float64 {
	cleaned := stripDebateNonMetricTokens(s)
	cleaned = srcRefStrip.ReplaceAllString(cleaned, " ")
	matches := claimNumRe.FindAllString(cleaned, -1)
	out := make([]float64, 0, len(matches))
	for _, m := range matches {
		v, err := debateP4ParseNumber(m)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		out = append(out, v)
	}
	return out
}

func debateP4ParseNumber(raw string) (float64, error) {
	clean := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, ",", ""), "%", ""))
	return strconv.ParseFloat(clean, 64)
}

func debateP4OpposedStances(bull, bear string) bool {
	b, r := strings.ToLower(bull), strings.ToLower(bear)
	return (strings.Contains(b, "多") || strings.Contains(b, "买")) && (strings.Contains(r, "空") || strings.Contains(r, "回避")) ||
		(strings.Contains(r, "多") || strings.Contains(r, "买")) && (strings.Contains(b, "空") || strings.Contains(b, "回避"))
}

func debateP4RoleContext(label string, role DebateRoleOutput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n【%s】立场：%s；论点：%s\n", label, role.Stance, role.Thesis)
	for _, point := range role.KeyPoints {
		fmt.Fprintf(&b, "- %s\n", point)
	}
	if len(role.FalsificationTriggers) > 0 {
		encoded, _ := json.Marshal(role.FalsificationTriggers)
		fmt.Fprintf(&b, "反证触发器：%s\n", encoded)
	}
	return b.String()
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
	// Keep byte offsets aligned with the citation-bearing text so numeric claims
	// can be checked against only the evidence cited in their sentence.
	citationText := stripDebateNonMetricTokens(text)
	cleanedText := srcRefStrip.ReplaceAllStringFunc(citationText, func(match string) string { return strings.Repeat(" ", len(match)) })
	for _, match := range claimNumRe.FindAllStringIndex(cleanedText, -1) {
		raw := cleanedText[match[0]:match[1]]
		v, err := debateP4ParseNumber(raw)
		if err != nil {
			continue
		}
		if isTrivialNonMetricNum(raw, math.Abs(v)) {
			continue
		}
		localCorpus := corpus
		prefix := citationText[:match[0]]
		lastBoundary := strings.LastIndexAny(prefix, ".!?。！？\n")
		segment := citationText[lastBoundary+1:]
		refs := citeTagRe.FindAllStringSubmatch(segment, -1)
		if len(refs) > 0 {
			localCorpus = nil
			for _, ref := range refs {
				id := "src" + ref[1]
				for i, ev := range evidences {
					evID := strings.ToLower(strings.TrimSpace(ev.ID))
					if evID == "" {
						evID = fmt.Sprintf("src%d", i+1)
					}
					if evID == id {
						localCorpus = append(localCorpus, extractCorpusNumbers(ev.Summary+" "+ev.Source)...)
						break
					}
				}
			}
		}
		if !debateP4NumberMatches(v, strings.HasSuffix(strings.TrimSpace(raw), "%"), localCorpus) {
			numberOK = false
			warnings = append(warnings, fmt.Sprintf("未经证据核实的数值声明: %s", raw))
		}
	}
	return citationOK, numberOK, warnings
}

func debateP4NumberMatches(value float64, percent bool, corpus []float64) bool {
	for _, cv := range corpus {
		if (value < 0) != (cv < 0) && value != 0 && cv != 0 {
			continue
		}
		if numberMatchesCorpus(value, []float64{cv}) {
			return true
		}
		// 仅对带 % 后缀的百分比声明允许 *100 / /100 换算（如证据为 0.125 而声明为 12.5%，或反之）。
		if percent {
			if numberMatchesCorpus(value/100, []float64{cv}) || numberMatchesCorpus(value, []float64{cv * 100}) {
				return true
			}
		}
	}
	return false
}

func formatEvidencePromptBlock(evidences []EvidenceItem) string {
	wrapped, _ := formatEvidencePromptBlockWithGuard(evidences)
	return wrapped
}

func formatEvidencePromptBlockWithGuard(evidences []EvidenceItem) (string, string) {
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
	return wrapUntrustedSECFiling(sb.String())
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
		Stance                string                         `json:"stance"`
		Thesis                string                         `json:"thesis"`
		KeyPoints             []string                       `json:"keyPoints"`
		CitedSources          []string                       `json:"citedSources"`
		Confidence            int                            `json:"confidence"`
		FalsificationTriggers []debateP4FalsificationTrigger `json:"falsificationTriggers"`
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
	out.FalsificationTriggers = parsed.FalsificationTriggers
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
	evBlock, evGuard := formatEvidencePromptBlockWithGuard(evidences)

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

	const debateRoleTimeout = 18 * time.Second
	askRole := func(roleName, rolePrompt, priorContext, defStance string) (DebateRoleOutput, bool) {
		sys := "你是机构投研团队成员。严格基于给定 [srcN] 证据输出纯 JSON（不含 markdown 代码块）：{\"stance\":\"看多/谨慎/中性/回避\",\"thesis\":\"100字内核心论点(须包含[src1]等引用)\",\"keyPoints\":[\"要点1 [src1]\"],\"citedSources\":[\"src1\"],\"confidence\":70,\"falsificationTriggers\":[{\"metric\":\"price_vs_ma20\",\"op\":\"<=\",\"threshold\":0,\"horizon\":\"24h\"}]}。falsificationTriggers 为可选字段，元素必须包含 metric、op、threshold、horizon。禁止编造证据中不存在的数值！" + evGuard
		user := fmt.Sprintf("标的：%s（%s）\n角色要求：%s\n\n%s\n%s", symbol, market, rolePrompt, evBlock, priorContext)
		roleCtx, roleCancel := context.WithTimeout(ctx, debateRoleTimeout)
		defer roleCancel()
		raw, err := client.ChatCompletion(roleCtx, model.BaseURL, model.APIKey, model.ModelCode, sys, nil, user, temp)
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
	bearCtx := debateP4RoleContext("多头观点供你反驳质疑", res.Bull)
	var bearOK bool
	res.Bear, bearOK = askRole("bear", "作为【空头质疑研究员】，逐条反驳多头盲区，聚焦估值泡沫、业绩风险与负面事件。", bearCtx, "谨慎")
	if bearOK {
		roleOK++
	}
	riskCtx := debateP4RoleContext("多头", res.Bull) + debateP4RoleContext("空头", res.Bear)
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

	penalty := 1.0
	if !citOK {
		penalty = 0.75
	}
	if !numOK {
		penalty = 0.55
	}
	divergence := math.Abs(float64(res.Bull.Confidence-res.Bear.Confidence)) / 200
	if debateP4OpposedStances(res.Bull.Stance, res.Bear.Stance) {
		divergence = float64(min(res.Bull.Confidence, res.Bear.Confidence)) / 100
	}
	res.Confidence = max(0, min(100, int(math.Round(float64(res.Risk.Confidence)*(1-0.35*divergence)*penalty))))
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
			evidences = append(evidences, diffP5LoadFilingDiffEvidence(ctx, s.db, mkt, sym, asOf)...)
			if v, ok := m["mlEnsembleScore"]; ok && boolFrom(m["mlUsed"], false) {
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
			for _, model := range models {
				if ctx.Err() != nil {
					break
				}
				debateCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				attempt, ok := runBullBearRiskDebateWithStatus(debateCtx, s.llm, model, sym, mkt, evidences)
				cancel()
				result = attempt
				if ok {
					break
				}
			}
			displayResult := sanitizeDebateResultForDisplay(result)
			m["debate"] = displayResult
			triggers := append([]debateP4FalsificationTrigger(nil), result.Bull.FalsificationTriggers...)
			triggers = append(triggers, result.Bear.FalsificationTriggers...)
			triggers = append(triggers, result.Risk.FalsificationTriggers...)
			if len(triggers) > 0 {
				m["falsificationTriggers"] = triggers
			}
			row["debateVerdict"] = displayResult.Verdict
			m["debateVerdict"] = displayResult.Verdict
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
	columns := []string{"filed_date", "period_end", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "eps_surprise_pct", "raw_json"}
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
	actualColumns, colErr := rows.Columns()
	if colErr != nil {
		return nil
	}
	values := make([]sql.NullString, len(actualColumns))
	ptrs := make([]interface{}, len(actualColumns))
	for i := range values {
		ptrs[i] = &values[i]
	}
	if rows.Scan(ptrs...) != nil {
		return nil
	}
	fields := make(map[string]string, len(actualColumns))
	for i, column := range actualColumns {
		fields[column] = values[i].String
	}
	parts := make([]string, 0, len(fields))
	for _, column := range []string{"period_end", "revenue_yoy", "net_income_yoy", "gross_margin", "operating_margin", "eps_surprise_pct"} {
		if value := strings.TrimSpace(fields[column]); value != "" {
			parts = append(parts, column+"="+value)
		}
	}
	if raw := strings.TrimSpace(fields["raw_json"]); raw != "" {
		var root map[string]interface{}
		if json.Unmarshal([]byte(raw), &root) == nil {
			if quality, ok := root["quality"].(map[string]interface{}); ok {
				for _, key := range []string{"piotroskiFScore", "accruals", "ocfToNi"} {
					if value, exists := quality[key]; exists {
						parts = append(parts, key+"="+fmt.Sprint(value))
					}
				}
			}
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
	highRisk := !result.NumberCheckPassed || len(result.HallucinationWarnings) > 0 || strings.Contains(result.Risk.Stance, "回避") || strings.Contains(result.Risk.Stance, "高危")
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
