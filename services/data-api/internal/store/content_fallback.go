package store

// 长桥资讯不可用时的本地降级来源（detail-agent 2026-10-30）：
//   announcement(US) → research_earnings_calendar 的 SEC EDGAR 申报记录
//   news             → sentiment_news 标题匹配标的名称/代码（近 30 天）
// 只读，不发起外部请求。

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func (d *DB) contentFallback(ctx context.Context, symbol, market, contentType string, limit int) ([]map[string]interface{}, string) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	market = strings.ToUpper(market)
	switch contentType {
	case "announcement":
		if market != "US" {
			return nil, ""
		}
		rows, err := d.sql.QueryContext(ctx, `
SELECT fiscal_period, form, accession_no, filed_at, release_url, cik, eps_actual, eps_estimate, status
FROM research_earnings_calendar
WHERE symbol = ? AND market = ? AND (accession_no IS NOT NULL OR release_url IS NOT NULL)
ORDER BY COALESCE(filed_at, expected_date) DESC LIMIT ?`, strings.ToUpper(symbol), market, limit)
		if err != nil {
			return nil, ""
		}
		defer rows.Close()
		out := []map[string]interface{}{}
		for rows.Next() {
			var fp, form, acc, url, cik, status sql.NullString
			var filed sql.NullTime
			var epsA, epsE sql.NullFloat64
			if rows.Scan(&fp, &form, &acc, &filed, &url, &cik, &epsA, &epsE, &status) != nil {
				continue
			}
			title := strings.TrimSpace(fmt.Sprintf("%s 申报 · %s", defaultStr(form.String, "SEC"), fp.String))
			sum := "财报/重大事项申报"
			if epsA.Valid {
				sum = fmt.Sprintf("EPS 实际 %.2f", epsA.Float64)
				if epsE.Valid {
					sum += fmt.Sprintf(" / 预期 %.2f", epsE.Float64)
				}
			}
			link := url.String
			if link == "" && cik.String != "" {
				link = "https://www.sec.gov/cgi-bin/browse-edgar?action=getcompany&CIK=" + cik.String + "&owner=include&count=40"
			}
			out = append(out, map[string]interface{}{
				"id": nullStr(acc), "title": title, "summary": sum, "content": sum,
				"sourceLink": link, "sourceName": "SEC EDGAR", "bind": "symbol",
				"publishedAt": fmtTime(filed),
			})
		}
		if err := rows.Err(); err != nil {
			return nil, ""
		}
		return out, "sec_edgar"
	case "news":
		keys := []string{}
		var name sql.NullString
		_ = d.sql.QueryRowContext(ctx, `SELECT name FROM market_instrument WHERE symbol = ? AND market = ? LIMIT 1`, NormalizeDetailSymbol(symbol, market), market).Scan(&name)
		n := strings.TrimSpace(name.String)
		if len([]rune(n)) >= 2 && !strings.EqualFold(n, symbol) {
			keys = append(keys, n)
			for _, suf := range []string{"控股", "集团", "股份", "有限公司", "-W", "-SW", "-S"} {
				if t := strings.TrimSuffix(n, suf); t != n && len([]rune(t)) >= 2 {
					keys = append(keys, t)
				}
			}
		}
		if market == "US" && len(symbol) >= 3 {
			keys = append(keys, "$"+strings.ToUpper(symbol), "("+strings.ToUpper(symbol)+")", strings.ToUpper(symbol)+" ")
		}
		if len(keys) == 0 {
			return nil, ""
		}
		conds := make([]string, len(keys))
		args := []interface{}{}
		for i, k := range keys {
			conds[i] = "title LIKE ?"
			args = append(args, "%"+k+"%")
		}
		args = append(args, limit)
		rows, err := d.sql.QueryContext(ctx, `
SELECT news_id, source, title, LEFT(content, 400), url, pub_time FROM sentiment_news
WHERE COALESCE(skip_analysis, 0) = 0 AND pub_time >= DATE_SUB(NOW(), INTERVAL 30 DAY) AND (`+strings.Join(conds, " OR ")+`)
ORDER BY pub_time DESC LIMIT ?`, args...)
		if err != nil {
			return nil, ""
		}
		defer rows.Close()
		out := []map[string]interface{}{}
		for rows.Next() {
			var id sql.NullInt64
			var src, title, content, url sql.NullString
			var pub sql.NullTime
			if rows.Scan(&id, &src, &title, &content, &url, &pub) != nil {
				continue
			}
			out = append(out, map[string]interface{}{
				"id": nullInt(id), "title": nullStr(title), "summary": nullStr(content), "content": nullStr(content),
				"sourceLink": nullStr(url), "sourceName": nullStr(src), "bind": "sentiment",
				"publishedAt": fmtTime(pub),
			})
		}
		if err := rows.Err(); err != nil {
			return nil, ""
		}
		return out, "sentiment_news"
	}
	return nil, ""
}
