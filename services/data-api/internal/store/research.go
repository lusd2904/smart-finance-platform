package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 美股研究（标普500 / 纳指100非标普）只读查询。数据由 scripts/research_import.py 导入。

var researchNumericCols = map[string]bool{
	"total_score": true, "score_valuation": true, "score_growth": true, "score_financial": true,
	"score_return": true, "score_moat": true, "score_catalyst": true, "price": true, "market_cap_b": true,
	"off_52w_high": true, "chg_1y": true, "chg_5y": true, "fwd_pe": true, "ttm_pe": true, "ev_ebitda": true,
	"rev_growth": true, "eps_growth": true, "op_margin": true, "fcf_yield": true, "net_debt_ebitda": true,
	"div_yield_pct": true, "shareholder_yield": true, "target_price": true, "target_upside": true, "avg_score": true, "prev_score": true,
	"revenue": true, "revenue_yoy": true, "net_income": true, "net_income_yoy": true, "operating_income": true,
	"gross_margin": true, "operating_margin": true, "operating_cash_flow": true, "free_cash_flow": true,
	"total_assets": true, "total_liabilities": true, "total_equity": true,
	"eps_actual": true, "eps_estimate": true, "eps_surprise_pct": true,
}

var researchIntCols = map[string]bool{
	"batch_id": true, "rank_no": true, "has_kline": true, "company_count": true, "cnt": true, "id": true, "prev_rank": true, "prev_batch_id": true, "fiscal_year": true,
}

// 列表排序白名单：前端 key -> 列
var researchSortCols = map[string]string{
	"rankNo": "rank_no", "totalScore": "total_score", "fwdPe": "fwd_pe", "marketCapB": "market_cap_b",
	"targetUpside": "target_upside", "chg1y": "chg_1y", "revGrowth": "rev_growth", "epsGrowth": "eps_growth",
	"fcfYield": "fcf_yield", "offHigh": "off_52w_high", "divYieldPct": "div_yield_pct", "symbol": "symbol",
	"nextEarnings": "next_earnings",
}

const researchListCols = `r.batch_id, r.index_code, IFNULL(r.market,'US') AS market, r.symbol, r.rank_no, r.name_en, r.name_cn, r.sector, r.sector_raw,
 r.sub_industry, r.rating, r.total_score, r.score_valuation, r.score_growth, r.score_financial, r.score_return,
 r.score_moat, r.score_catalyst, r.conclusion, r.price, r.market_cap_b, r.off_52w_high, r.chg_1y, r.chg_5y,
 r.fwd_pe, r.ttm_pe, r.hist_pe, r.ev_ebitda, r.rev_growth, r.eps_growth, r.op_margin, r.fcf_yield,
 r.net_debt_ebitda, r.div_yield_pct, r.shareholder_yield, r.target_price, r.target_upside, r.analyst_rating,
 r.next_earnings, r.account_rule, r.has_kline`

func snakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

// scanResearchMaps 通用扫描：[]byte->string，数值列->float/int，时间->字符串，键名转 camelCase。
func scanResearchMaps(rows *sql.Rows) ([]map[string]interface{}, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]interface{}{}
	for rows.Next() {
		vals := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := make(map[string]interface{}, len(cols))
		for i, c := range cols {
			v := vals[i]
			switch t := v.(type) {
			case []byte:
				s := string(t)
				if researchNumericCols[c] {
					if f, e := strconv.ParseFloat(s, 64); e == nil {
						v = f
					} else {
						v = nil
					}
				} else if researchIntCols[c] {
					if n, e := strconv.ParseInt(s, 10, 64); e == nil {
						v = n
					} else {
						v = s
					}
				} else {
					v = s
				}
			case time.Time:
				if c == "as_of_date" || c == "next_earnings" {
					v = t.Format("2006-01-02")
				} else {
					v = t.Format("2006-01-02 15:04:05")
				}
			}
			m[snakeToCamel(c)] = v
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (d *DB) researchQuery(ctx context.Context, query string, args ...interface{}) ([]map[string]interface{}, error) {
	rows, err := d.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanResearchMaps(rows)
}

// ResolveResearchBatch 指定 batchId 优先；否则取该指数最新批次（默认 SP500）。
func (d *DB) ResolveResearchBatch(ctx context.Context, batchID int64, index string) (int64, error) {
	if batchID > 0 {
		return batchID, nil
	}
	if index == "" {
		index = "SP500"
	}
	var id int64
	err := d.sql.QueryRowContext(ctx,
		`SELECT batch_id FROM research_batch WHERE index_code=? ORDER BY as_of_date DESC, batch_id DESC LIMIT 1`,
		strings.ToUpper(index)).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

func (d *DB) ResearchBatches(ctx context.Context, index string) ([]map[string]interface{}, error) {
	where, args := "1=1", []interface{}{}
	if index != "" {
		where, args = "index_code=?", append(args, strings.ToUpper(index))
	}
	return d.researchQuery(ctx, fmt.Sprintf(`SELECT batch_id, batch_code, index_code, index_name, as_of_date,
 company_count, source_files, remark, create_time, update_time FROM research_batch WHERE %s
 ORDER BY as_of_date DESC, batch_id DESC`, where), args...)
}

func (d *DB) ResearchBatchInfo(ctx context.Context, batchID int64, withOverview bool) (map[string]interface{}, error) {
	extra := ""
	if withOverview {
		extra = ", overview_md"
	}
	items, err := d.researchQuery(ctx, `SELECT batch_id, batch_code, index_code, index_name, as_of_date, company_count,
 source_files, remark, update_time`+extra+` FROM research_batch WHERE batch_id=?`, batchID)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return items[0], nil
}

type ResearchQuery struct {
	BatchID      int64
	MinScore     float64
	MinUpside    float64
	HasMinUpside bool
	EarningsFrom string
	EarningsTo   string
	Symbols      string
	Member       string // 指数成分过滤：SP500 / NDX100 / DJI30，逗号分隔=任一
	Sector       string
	Rating       string
	Keyword      string
	SortBy       string
	Order        string
	PageNum      int
	PageSize     int
}

func (d *DB) ResearchList(ctx context.Context, q ResearchQuery) (Page, error) {
	if q.PageSize > maxPageSize {
		q.PageSize = maxPageSize
	}
	if q.PageSize < 1 {
		q.PageSize = 20
	}
	if q.PageNum < 1 {
		q.PageNum = 1
	}
	where := []string{"r.batch_id=?"}
	args := []interface{}{q.BatchID}
	if q.Sector != "" {
		where = append(where, "r.sector=?")
		args = append(args, q.Sector)
	}
	if q.Rating != "" {
		ratings := strings.Split(q.Rating, ",")
		ph := make([]string, 0, len(ratings))
		for _, rt := range ratings {
			if rt = strings.TrimSpace(rt); rt != "" {
				ph = append(ph, "?")
				args = append(args, rt)
			}
		}
		if len(ph) > 0 {
			where = append(where, "r.rating IN ("+strings.Join(ph, ",")+")")
		}
	}
	if kw := strings.TrimSpace(q.Keyword); kw != "" {
		where = append(where, "(r.symbol LIKE ? OR r.name_en LIKE ? OR r.name_cn LIKE ? OR r.sub_industry LIKE ?)")
		args = append(args, strings.ToUpper(kw)+"%", likeArg(kw), likeArg(kw), likeArg(kw))
	}
	if q.MinScore > 0 {
		where = append(where, "r.total_score >= ?")
		args = append(args, q.MinScore)
	}
	if q.HasMinUpside {
		where = append(where, "r.target_upside >= ?")
		args = append(args, q.MinUpside)
	}
	if isDate(q.EarningsFrom) {
		where = append(where, "r.next_earnings >= ?")
		args = append(args, q.EarningsFrom)
	}
	if isDate(q.EarningsTo) {
		where = append(where, "r.next_earnings <= ?")
		args = append(args, q.EarningsTo)
	}
	if syms := splitSymbols(q.Symbols); len(syms) > 0 {
		ph := make([]string, len(syms))
		for i, sy := range syms {
			ph[i] = "?"
			args = append(args, sy)
		}
		where = append(where, "r.symbol IN ("+strings.Join(ph, ",")+")")
	}
	if codes := splitSymbols(q.Member); len(codes) > 0 {
		ph := make([]string, len(codes))
		for i, c := range codes {
			ph[i] = "?"
			args = append(args, c)
		}
		where = append(where, "EXISTS(SELECT 1 FROM research_index_member im WHERE im.symbol=r.symbol AND im.index_code IN ("+strings.Join(ph, ",")+"))")
	}
	w := strings.Join(where, " AND ")
	total, err := countQuery(ctx, d.sql, "SELECT COUNT(*) FROM research_company_rating r WHERE "+w, args...)
	if err != nil {
		return Page{}, err
	}
	col, ok := researchSortCols[q.SortBy]
	if !ok {
		col = "rank_no"
	}
	dir := "ASC"
	if strings.EqualFold(q.Order, "desc") || strings.EqualFold(q.Order, "descending") {
		dir = "DESC"
	}
	prevID := d.previousResearchBatch(ctx, q.BatchID)
	query := fmt.Sprintf(`SELECT %s,
 pv.rating AS prev_rating, pv.total_score AS prev_score, pv.rank_no AS prev_rank,
 ad.name_cn AS analyst_rating_cn
 FROM research_company_rating r LEFT JOIN research_company_rating pv ON pv.batch_id=? AND pv.symbol=r.symbol
 LEFT JOIN research_analyst_rating_dict ad ON ad.code=r.analyst_rating
 WHERE %s ORDER BY (r.%s IS NULL), r.%s %s, r.rank_no ASC LIMIT ? OFFSET ?`,
		researchListCols, w, col, col, dir)
	qargs := append([]interface{}{prevID}, args...)
	rows, err := d.researchQuery(ctx, query, append(qargs, q.PageSize, (q.PageNum-1)*q.PageSize)...)
	if err != nil {
		return Page{}, err
	}
	if len(rows) > 0 {
		pageSymbols := make([]string, 0, len(rows))
		seenSyms := make(map[string]bool, len(rows))
		for _, m := range rows {
			sym := strings.ToUpper(strings.TrimSpace(fmt.Sprint(m["symbol"])))
			if sym != "" && sym != "<NIL>" && !seenSyms[sym] {
				seenSyms[sym] = true
				pageSymbols = append(pageSymbols, sym)
			}
		}
		featuredSet := d.loadResearchFeaturedSet(ctx, q.BatchID, pageSymbols)
		memberMap := d.loadResearchIndexMembers(ctx, pageSymbols)
		for _, m := range rows {
			sym := strings.ToUpper(strings.TrimSpace(fmt.Sprint(m["symbol"])))
			m["hasFeatured"] = featuredSet[sym]
			if members, ok := memberMap[sym]; ok {
				m["indexMembers"] = members
			} else {
				m["indexMembers"] = nil
			}
		}
	}
	p := paginate(q.PageNum, q.PageSize, total)
	p.Rows = rows
	return p, nil
}

func (d *DB) loadResearchFeaturedSet(ctx context.Context, batchID int64, symbols []string) map[string]bool {
	out := map[string]bool{}
	if d == nil || d.sql == nil || len(symbols) == 0 {
		return out
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(symbols)), ",")
	args := make([]interface{}, 0, len(symbols)+1)
	args = append(args, batchID)
	for _, sym := range symbols {
		args = append(args, sym)
	}
	rows, err := d.sql.QueryContext(ctx,
		`SELECT DISTINCT symbol FROM research_company_report WHERE batch_id=? AND report_type='featured' AND symbol IN (`+ph+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		if rows.Scan(&sym) == nil {
			out[strings.ToUpper(strings.TrimSpace(sym))] = true
		}
	}
	return out
}

func (d *DB) loadResearchIndexMembers(ctx context.Context, symbols []string) map[string]string {
	out := map[string]string{}
	if d == nil || d.sql == nil || len(symbols) == 0 {
		return out
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(symbols)), ",")
	args := make([]interface{}, len(symbols))
	for i, sym := range symbols {
		args[i] = sym
	}
	rows, err := d.sql.QueryContext(ctx,
		`SELECT symbol, GROUP_CONCAT(index_code ORDER BY index_code) FROM research_index_member WHERE symbol IN (`+ph+`) GROUP BY symbol`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var members sql.NullString
		if rows.Scan(&sym, &members) == nil && members.Valid {
			out[strings.ToUpper(strings.TrimSpace(sym))] = members.String
		}
	}
	return out
}

// ResearchSectors 行业×评级统计 + 评级总分布（单次扫描聚合，消除 3 次全表 GROUP BY）。
func (d *DB) ResearchSectors(ctx context.Context, batchID int64) (map[string]interface{}, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT IFNULL(sector,''), IFNULL(rating,''), COUNT(*) AS cnt,
       COALESCE(SUM(total_score), 0) AS score_sum,
       COUNT(total_score) AS score_cnt
FROM research_company_rating
WHERE batch_id=?
GROUP BY sector, rating`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type agg struct {
		cnt      int64
		scoreSum float64
		scoreCnt int64
		ratings  map[string]interface{}
	}
	sectorAgg := map[string]*agg{}
	ratingAgg := map[string]*agg{}
	total := int64(0)

	for rows.Next() {
		var sector, rating string
		var cnt, scoreCnt int64
		var scoreSum float64
		if scanErr := rows.Scan(&sector, &rating, &cnt, &scoreSum, &scoreCnt); scanErr != nil {
			return nil, scanErr
		}
		total += cnt
		sa := sectorAgg[sector]
		if sa == nil {
			sa = &agg{ratings: map[string]interface{}{}}
			sectorAgg[sector] = sa
		}
		sa.cnt += cnt
		sa.scoreSum += scoreSum
		sa.scoreCnt += scoreCnt
		sa.ratings[rating] = cnt

		ra := ratingAgg[rating]
		if ra == nil {
			ra = &agg{}
			ratingAgg[rating] = ra
		}
		ra.cnt += cnt
		ra.scoreSum += scoreSum
		ra.scoreCnt += scoreCnt
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	avgScoreVal := func(a *agg) interface{} {
		if a == nil || a.scoreCnt <= 0 {
			return nil
		}
		return math.Round((a.scoreSum/float64(a.scoreCnt))*100) / 100
	}

	sectorsRaw := make([]map[string]interface{}, 0, len(sectorAgg))
	for sec, a := range sectorAgg {
		sectorsRaw = append(sectorsRaw, map[string]interface{}{
			"sector":   sec,
			"cnt":      a.cnt,
			"avgScore": avgScoreVal(a),
			"ratings":  a.ratings,
		})
	}
	sort.Slice(sectorsRaw, func(i, j int) bool {
		ci, _ := sectorsRaw[i]["cnt"].(int64)
		cj, _ := sectorsRaw[j]["cnt"].(int64)
		if ci != cj {
			return ci > cj
		}
		return fmt.Sprint(sectorsRaw[i]["sector"]) < fmt.Sprint(sectorsRaw[j]["sector"])
	})

	ratingOrder := []string{"建议买入", "逢低关注", "持有观望", "不建议买入"}
	orderRank := map[string]int{}
	for idx, r := range ratingOrder {
		orderRank[r] = idx + 1
	}
	ratings := make([]map[string]interface{}, 0, len(ratingAgg))
	for rt, a := range ratingAgg {
		ratings = append(ratings, map[string]interface{}{
			"rating":   rt,
			"cnt":      a.cnt,
			"avgScore": avgScoreVal(a),
		})
	}
	sort.Slice(ratings, func(i, j int) bool {
		ri := orderRank[fmt.Sprint(ratings[i]["rating"])]
		rj := orderRank[fmt.Sprint(ratings[j]["rating"])]
		if ri != rj {
			return ri < rj
		}
		return fmt.Sprint(ratings[i]["rating"]) < fmt.Sprint(ratings[j]["rating"])
	})

	return map[string]interface{}{
		"ratingOrder": ratingOrder,
		"sectors":     sectorsRaw,
		"ratings":     ratings,
		"total":       total,
	}, nil
}

// ResearchDetail 单家公司：评级行 + 报告（精选优先）+ 该代码所有批次历史。
func (d *DB) ResearchDetail(ctx context.Context, batchID int64, symbol string) (map[string]interface{}, error) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	prevID := d.previousResearchBatch(ctx, batchID)
	rows, err := d.researchQuery(ctx, "SELECT "+researchListCols+`, r.action_plan, pv.rating AS prev_rating, pv.total_score AS prev_score, pv.rank_no AS prev_rank
 FROM research_company_rating r LEFT JOIN research_company_rating pv ON pv.batch_id=? AND pv.symbol=r.symbol
 WHERE r.batch_id=? AND r.symbol=?`, prevID, batchID, symbol)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	reports, err := d.researchQuery(ctx, `SELECT report_type, title, source_doc, content_md, update_time
 FROM research_company_report WHERE batch_id=? AND symbol=?
 ORDER BY FIELD(report_type,'featured','ndx','sector'), id`, batchID, symbol)
	if err != nil {
		return nil, err
	}
	history, err := d.researchQuery(ctx, `SELECT b.batch_id, b.batch_code, b.index_code, b.as_of_date, r.rank_no, r.rating, r.total_score
 FROM research_company_rating r JOIN research_batch b ON b.batch_id=r.batch_id
 WHERE r.symbol=? ORDER BY b.as_of_date DESC, b.batch_id DESC`, symbol)
	if err != nil {
		return nil, err
	}
	batch, err := d.ResearchBatchInfo(ctx, batchID, false)
	if err != nil {
		return nil, err
	}
	mkt := strings.ToUpper(strings.TrimSpace(fmt.Sprint(rows[0]["market"])))
	if mkt == "" || mkt == "<nil>" {
		mkt = "US"
	}
	fins, _ := d.ResearchFinancials(ctx, symbol, mkt, 8)
	if len(fins) == 0 && mkt != "" {
		fins, _ = d.ResearchFinancials(ctx, symbol, "", 8)
	}
	debate := d.LatestResearchDebate(ctx, symbol)
	out := map[string]interface{}{
		"company": rows[0], "reports": reports, "history": history, "batch": batch,
		"financials": fins,
	}
	if debate != nil {
		out["debate"] = debate
	}
	return out, nil
}

// ResearchFinancials returns up to limit quarterly/annual structured financial rows for symbol/market.
func (d *DB) ResearchFinancials(ctx context.Context, symbol, market string, limit int) ([]map[string]interface{}, error) {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if sym == "" || d == nil || d.sql == nil {
		return []map[string]interface{}{}, nil
	}
	if limit <= 0 {
		limit = 8
	} else if limit > 20 {
		limit = 20
	}
	where := "symbol=?"
	args := []interface{}{sym}
	if mkt := strings.ToUpper(strings.TrimSpace(market)); mkt != "" {
		where += " AND market=?"
		args = append(args, mkt)
	}
	args = append(args, limit)
	base := `SELECT symbol, market, DATE_FORMAT(period_end,'%Y-%m-%d') AS period_end,
 period_type, fiscal_year, fiscal_period, revenue, revenue_yoy, net_income, net_income_yoy,
 operating_income, gross_margin, operating_margin, operating_cash_flow, free_cash_flow,
 total_assets, total_liabilities, total_equity, eps_actual, eps_estimate, eps_surprise_pct,
 source, filing_url`
	query := base + `, DATE_FORMAT(filed_date,'%Y-%m-%d') AS filed_date, raw_json
 FROM research_company_financials
 WHERE ` + where + ` ORDER BY period_end DESC, FIELD(period_type,'quarterly','annual') LIMIT ?`
	rows, err := loadResearchFinancialRows(func(q string, a ...interface{}) ([]map[string]interface{}, error) {
		return d.researchQuery(ctx, q, a...)
	}, query, base, where, args...)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		attachResearchFinancialQuality(row)
	}
	return rows, nil
}

func attachResearchFinancialQuality(row map[string]interface{}) {
	rawValue := row["rawJson"]
	if rawValue == nil {
		rawValue = row["raw_json"]
	}
	raw := ""
	switch v := rawValue.(type) {
	case string:
		raw = v
	case []byte:
		raw = string(v)
	}
	decoded := map[string]interface{}{}
	valid := strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &decoded) == nil
	row["rawJsonValid"] = valid
	row["rawJsonBytes"] = len(raw)
	if valid {
		quality, _ := decoded["quality"].(map[string]interface{})
		if quality == nil {
			quality = decoded
		}
		if score, ok := quality["piotroskiFScore"]; ok {
			row["piotroskiFScore"] = score
			row["fScore"] = score
		} else if score, ok := quality["fScore"]; ok {
			row["piotroskiFScore"] = score
			row["fScore"] = score
		}
		for _, key := range []string{"accruals", "ocfToNi"} {
			if value, ok := quality[key]; ok {
				row[key] = value
			}
		}
	}
	delete(row, "rawJson")
	delete(row, "raw_json")
}

func loadResearchFinancialRows(query func(string, ...interface{}) ([]map[string]interface{}, error), primary, base, where string, args ...interface{}) ([]map[string]interface{}, error) {
	rows, err := query(primary, args...)
	if err != nil && isUnknownFinancialColumn(err) {
		rows, err = query(base+`, NULL AS filed_date, raw_json FROM research_company_financials WHERE `+where+` ORDER BY period_end DESC, FIELD(period_type,'quarterly','annual') LIMIT ?`, args...)
	}
	if err != nil && isUnknownFinancialColumn(err) {
		rows, err = query(base+`, NULL AS filed_date, NULL AS raw_json FROM research_company_financials WHERE `+where+` ORDER BY period_end DESC, FIELD(period_type,'quarterly','annual') LIMIT ?`, args...)
	}
	return rows, err
}

func isUnknownFinancialColumn(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown column") || strings.Contains(msg, "no such column")
}

// LatestResearchDebate returns the latest decoded Bull/Bear/Risk debate JSON for symbol, or nil.
func (d *DB) LatestResearchDebate(ctx context.Context, symbol string) map[string]interface{} {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if sym == "" || d == nil || d.sql == nil {
		return nil
	}
	var raw sql.NullString
	err := d.sql.QueryRowContext(ctx, `SELECT debate_json FROM research_company_rating_version
 WHERE symbol=? AND debate_json IS NOT NULL AND debate_json<>''
 ORDER BY version_no DESC, id DESC LIMIT 1`, sym).Scan(&raw)
	if err != nil || !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	var obj map[string]interface{}
	if json.Unmarshal([]byte(raw.String), &obj) != nil {
		return nil
	}
	return obj
}

// previousResearchBatch 同一指数上一批次（无则 0），用于"较上批"变化列。
func (d *DB) previousResearchBatch(ctx context.Context, batchID int64) int64 {
	var id int64
	err := d.sql.QueryRowContext(ctx, `SELECT p.batch_id FROM research_batch p JOIN research_batch c ON c.batch_id=?
 WHERE p.index_code=c.index_code AND (p.as_of_date < c.as_of_date OR (p.as_of_date = c.as_of_date AND p.batch_id < c.batch_id))
 ORDER BY p.as_of_date DESC, p.batch_id DESC LIMIT 1`, batchID).Scan(&id)
	if err != nil {
		return 0
	}
	return id
}

func isDate(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func splitSymbols(raw string) []string {
	out := []string{}
	for _, p := range strings.Split(raw, ",") {
		p = strings.ToUpper(strings.TrimSpace(p))
		if p != "" && len(p) <= 12 {
			out = append(out, p)
		}
		if len(out) >= 200 {
			break
		}
	}
	return out
}
