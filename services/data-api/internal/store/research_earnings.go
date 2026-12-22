package store

import (
	"context"
	"strings"
)

// ResearchEarningsCalendar 财报日历（research_earnings_calendar），按预计日升序。
func (d *DB) ResearchEarningsCalendar(ctx context.Context, from, to, status, symbols string, limit int) ([]map[string]interface{}, error) {
	q := `SELECT c.id, c.symbol, c.fiscal_period, c.expected_date, c.time_of_day, c.eps_estimate, c.eps_actual, c.source,
 c.av_date, c.date_conflict, c.filer_type, c.form, c.accession_no, c.filed_at, c.release_url, c.status, c.update_time,
 r.name_cn AS name_cn
FROM research_earnings_calendar c
LEFT JOIN (SELECT r.symbol, r.name_cn FROM research_company_rating r
 JOIN (SELECT symbol, MAX(batch_id) AS batch_id FROM research_company_rating GROUP BY symbol) latest
 ON latest.symbol=r.symbol AND latest.batch_id=r.batch_id) r ON r.symbol=c.symbol
WHERE 1=1`
	args := []interface{}{}
	if isDate(from) {
		q += ` AND c.expected_date >= ?`
		args = append(args, from)
	}
	if isDate(to) {
		q += ` AND c.expected_date <= ?`
		args = append(args, to)
	}
	if st := strings.TrimSpace(status); st != "" {
		parts := strings.Split(st, ",")
		q += ` AND c.status IN (?` + strings.Repeat(",?", len(parts)-1) + `)`
		for _, p := range parts {
			args = append(args, strings.TrimSpace(p))
		}
	}
	if syms := splitSymbols(symbols); len(syms) > 0 {
		q += ` AND c.symbol IN (?` + strings.Repeat(",?", len(syms)-1) + `)`
		for _, s := range syms {
			args = append(args, s)
		}
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	q += ` ORDER BY c.expected_date, c.symbol LIMIT ` + itoa(limit)
	return d.researchQuery(ctx, q, args...)
}

// ResearchVersions 某代码的分析版本历史（新→旧）；withContent=true 时带正文 markdown。
func (d *DB) ResearchVersions(ctx context.Context, symbol string, withContent bool) ([]map[string]interface{}, error) {
	cols := `id, symbol, version_no, batch_id, rating_id, trigger_type, source_accession, source_url, task_id, rating, total_score,
 score_valuation, score_growth, score_moat, score_financial, score_return, score_catalyst, hard_flaw, account_rule,
 conclusion, action_plan, target_price, price, model, prompt_key, prompt_version, create_time`
	if withContent {
		cols += `, content_md`
	}
	return d.researchQuery(ctx, `SELECT `+cols+` FROM research_company_rating_version WHERE symbol=? ORDER BY version_no DESC`, strings.ToUpper(strings.TrimSpace(symbol)))
}

// ResearchReanalysisTasks 重分析任务记录（含 token / 成本 / 失败原因）。
func (d *DB) ResearchReanalysisTasks(ctx context.Context, status, symbol string, limit int) ([]map[string]interface{}, error) {
	q := `SELECT id, symbol, accession_no, form, filed_at, trigger_type, status, attempts, last_error, prompt_key, prompt_version,
 model, prompt_tokens, completion_tokens, cost_usd, duration_ms, input_chars, old_rating, new_rating, old_score, new_score,
 version_id, started_at, finished_at, create_time FROM research_reanalysis_task WHERE 1=1`
	args := []interface{}{}
	if st := strings.TrimSpace(status); st != "" {
		q += ` AND status=?`
		args = append(args, st)
	}
	if sym := strings.ToUpper(strings.TrimSpace(symbol)); sym != "" {
		q += ` AND symbol=?`
		args = append(args, sym)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q += ` ORDER BY id DESC LIMIT ` + itoa(limit)
	return d.researchQuery(ctx, q, args...)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	b := []byte{}
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
