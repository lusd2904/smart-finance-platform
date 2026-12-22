package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"unicode"
)

func diffP5MissingTable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "1146") || strings.Contains(message, "table doesn't exist") || strings.Contains(message, "table does not exist")
}

func diffP5LoadFilingDiffEvidence(ctx context.Context, db *sql.DB, market, symbol, asOf string) []EvidenceItem {
	if db == nil {
		return nil
	}
	var change, risk sql.NullFloat64
	query := "SELECT text_change_score,risk_tone_delta FROM research_filing_diff WHERE market=? AND symbol=?"
	args := []interface{}{market, symbol}
	if strings.TrimSpace(asOf) != "" {
		query += " AND filed_date IS NOT NULL AND filed_date<=?"
		args = append(args, asOf)
	}
	query += " ORDER BY filed_date DESC,period_end DESC LIMIT 1"
	err := db.QueryRowContext(ctx, query, args...).Scan(&change, &risk)
	if err != nil || (!change.Valid && !risk.Valid) {
		return nil
	}
	parts := []string{}
	if change.Valid {
		parts = append(parts, fmt.Sprintf("文本变化度=%.2f", change.Float64))
	}
	if risk.Valid {
		parts = append(parts, fmt.Sprintf("风险语调变化=%.4f", risk.Float64))
	}
	return []EvidenceItem{{Source: "Lazy Prices 财报文本变化", Summary: strings.Join(parts, "，")}}
}

func diffP5Tokens(text string) []string {
	var tokens []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			tokens = append(tokens, strings.ToLower(word.String()))
			word.Reset()
		}
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			word.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func diffP5Vector(tokens []string) map[string]float64 {
	v := make(map[string]float64)
	for _, token := range tokens {
		v[token]++
	}
	return v
}

func diffP5Cosine(a, b string) float64 {
	// Character trigrams retain useful signal for Chinese filings, while token
	// counts make repeated English/legal terms contribute to the bag-of-words.
	vector := func(text string) map[string]float64 {
		v := diffP5Vector(diffP5Tokens(text))
		runes := []rune(strings.ToLower(text))
		for i := 0; i+3 <= len(runes); i++ {
			gram := string(runes[i : i+3])
			if strings.TrimSpace(gram) == gram {
				v["#"+gram]++
			}
		}
		return v
	}
	av, bv := vector(a), vector(b)
	if len(av) == 0 || len(bv) == 0 {
		if len(av) == len(bv) {
			return 1
		}
		return 0
	}
	var dot, aa, bb float64
	for key, value := range av {
		dot += value * bv[key]
		aa += value * value
	}
	for _, value := range bv {
		bb += value * value
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return math.Max(0, math.Min(1, dot/math.Sqrt(aa*bb)))
}

var diffP5RiskTerms = []string{"风险", "诉讼", "减值", "不确定", "违约", "下降", "亏损", "risk", "litigation", "impairment", "decline", "loss"}

func diffP5RiskDensity(text string) float64 {
	lower := strings.ToLower(text)
	count := 0
	for _, term := range diffP5RiskTerms {
		count += strings.Count(lower, term)
	}
	denom := len([]rune(text))
	if denom == 0 {
		return 0
	}
	return float64(count) / float64(denom)
}

func diffP5Metrics(prevText, currText string) (float64, float64, float64) {
	cosine := diffP5Cosine(prevText, currText)
	return cosine, (1 - cosine) * 100, (diffP5RiskDensity(currText) - diffP5RiskDensity(prevText)) * 1000
}

// ComputeAndSaveFilingDiff records deterministic filing text similarity; a missing optional table is ignored.
func ComputeAndSaveFilingDiff(ctx context.Context, db *sql.DB, market, symbol, periodEnd, prevPeriodEnd, formType, filedDate, prevText, currText string) (map[string]interface{}, error) {
	cosine, change, riskDelta := diffP5Metrics(prevText, currText)
	result := map[string]interface{}{"cosine_similarity": cosine, "text_change_score": change, "risk_tone_delta": riskDelta}
	if db == nil {
		result["skipped"] = true
		return result, nil
	}
	_, err := db.ExecContext(ctx, `INSERT INTO research_filing_diff (market,symbol,period_end,prev_period_end,form_type,filed_date,cosine_similarity,text_change_score,risk_tone_delta) VALUES (?,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE prev_period_end=VALUES(prev_period_end),form_type=VALUES(form_type),filed_date=VALUES(filed_date),cosine_similarity=VALUES(cosine_similarity),text_change_score=VALUES(text_change_score),risk_tone_delta=VALUES(risk_tone_delta)`, market, symbol, periodEnd, nullStr(prevPeriodEnd), nullStr(formType), nullStr(filedDate), cosine, change, riskDelta)
	if err != nil {
		if diffP5MissingTable(err) {
			result["skipped"] = true
			result["reason"] = fmt.Sprint(err)
			return result, nil
		}
		return nil, err
	}
	return result, nil
}
