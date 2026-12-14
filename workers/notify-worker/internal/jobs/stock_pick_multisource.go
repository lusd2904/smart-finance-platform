package jobs

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

type pickResearchRow struct {
	TotalScore float64
	Valuation  float64
	Growth     float64
	Quality    float64
	Upside     float64
	MarketCapB float64
}

type pickExtSentRow struct {
	Score      float64
	TSZScore   float64
	CSRank     float64
	Divergence float64
	ABSAScore  float64
	Propagated float64
}

type pickHeatAnomRow struct {
	Score     float64
	TurnoverZ float64
}

func inPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

const (
	pickAsOfLayout              = "2006-01-02"
	pickHeatAnomalyLookbackDays = 5
	pickExtSentLookbackDays     = 3
)

// pickAsOfWindow 是补跑/回测按 asOf 截断多源因子时的日期窗口（point-in-time，防未来数据泄漏）。
// 零值表示不加日期条件（asOf 为空的调用方保持原有「取最新」语义）。
// Lower 为闭区间下界；Upper 与 UpperOp（"<=" 或 "<"）组成上界。
// 边界均为 YYYY-MM-DD 字符串：DATE 列与 VARCHAR(10) 的 ISO 日期列按字典序比较即日期序，
// DATETIME 列由 MySQL 将常量转为当日 00:00:00；列上不包函数，索引可用。
type pickAsOfWindow struct {
	Lower   string
	Upper   string
	UpperOp string
}

func (w pickAsOfWindow) empty() bool { return w.Lower == "" && w.Upper == "" }

// sqlClause 返回以 " AND " 开头的条件片段及其参数；col 必须是调用方给定的常量列名。
func (w pickAsOfWindow) sqlClause(col string) (string, []any) {
	var b strings.Builder
	var args []any
	if w.Lower != "" {
		b.WriteString(" AND " + col + " >= ?")
		args = append(args, w.Lower)
	}
	if w.Upper != "" {
		op := w.UpperOp
		if op != "<" {
			op = "<="
		}
		b.WriteString(" AND " + col + " " + op + " ?")
		args = append(args, w.Upper)
	}
	return b.String(), args
}

// parsePickAsOf 解析 asOf；空串返回 ok=false 且无错误，非法格式返回错误（调用方按缺失处理，fail-closed）。
func parsePickAsOf(asOf string) (time.Time, bool, error) {
	asOf = strings.TrimSpace(asOf)
	if asOf == "" {
		return time.Time{}, false, nil
	}
	d, err := time.Parse(pickAsOfLayout, asOf)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("invalid asOf %q: %w", asOf, err)
	}
	return d, true, nil
}

// pickResearchWindow：research_company_rating 无业务日期列，以 create_time（DATETIME）作为入库时点，
// 只取 asOf 当天结束前写入的记录，即 create_time < asOf+1 天。仅补跑使用（见 isPickBackfill）。
func pickResearchWindow(asOf string) (pickAsOfWindow, error) {
	d, ok, err := parsePickAsOf(asOf)
	if err != nil || !ok {
		return pickAsOfWindow{}, err
	}
	return pickAsOfWindow{Upper: d.AddDate(0, 0, 1).Format(pickAsOfLayout), UpperOp: "<"}, nil
}

// pickMarketToday 返回该市场当前本地日期（YYYY-MM-DD）；包级变量便于测试替换时钟。
var pickMarketToday = func(mkt string) string { return marketNow(mkt).Format(pickAsOfLayout) }

// isPickBackfill 判定是否补跑：asOf 早于 today（该市场当前本地日期）才算补跑。
// asOf 为空、等于或晚于 today 均按实时运行处理；任一日期无法解析返回 false（非法 asOf 由调用方另行 fail-closed）。
func isPickBackfill(asOf, today string) bool {
	a, ok, err := parsePickAsOf(asOf)
	if err != nil || !ok {
		return false
	}
	t, ok, err := parsePickAsOf(today)
	if err != nil || !ok {
		return false
	}
	return a.Before(t)
}

// pickBackfillAsOf 解析 asOf 并按该市场当前本地日期判定是否补跑，返回 (asOf 日期, 是否补跑, 错误)。
// asOf 为空或非补跑返回 backfill=false（调用方保持实时语义）；非法 asOf 返回错误，调用方 fail-closed。
func pickBackfillAsOf(mkt, asOf string) (time.Time, bool, error) {
	d, ok, err := parsePickAsOf(asOf)
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	if !isPickBackfill(asOf, pickMarketToday(mkt)) {
		return time.Time{}, false, nil
	}
	return d, true, nil
}

// pickHeatAnomalyWindow：trade_date ∈ [asOf-5天, asOf]。
func pickHeatAnomalyWindow(asOf string) (pickAsOfWindow, error) {
	d, ok, err := parsePickAsOf(asOf)
	if err != nil || !ok {
		return pickAsOfWindow{}, err
	}
	return pickAsOfWindow{
		Lower:   d.AddDate(0, 0, -pickHeatAnomalyLookbackDays).Format(pickAsOfLayout),
		Upper:   d.Format(pickAsOfLayout),
		UpperOp: "<=",
	}, nil
}

// pickExtSentimentWindow：as_of >= asOf-3天；上界 US 用 as_of <= asOf，其它市场用 as_of < asOf。
func pickExtSentimentWindow(mkt, asOf string) (pickAsOfWindow, error) {
	d, ok, err := parsePickAsOf(asOf)
	if err != nil || !ok {
		return pickAsOfWindow{}, err
	}
	op := "<"
	if strings.EqualFold(strings.TrimSpace(mkt), "US") {
		op = "<="
	}
	return pickAsOfWindow{
		Lower:   d.AddDate(0, 0, -pickExtSentLookbackDays).Format(pickAsOfLayout),
		Upper:   d.Format(pickAsOfLayout),
		UpperOp: op,
	}, nil
}

func pickMarketSymbolArgs(mkt string, symbols []string) []any {
	args := make([]any, 0, len(symbols)+3)
	args = append(args, mkt)
	for _, sym := range symbols {
		args = append(args, sym)
	}
	return args
}

func resolvePickMultiWeights(ctx context.Context, db *sql.DB, mkt string, pm PickModel, mode string) (map[string]float64, []string) {
	if strings.EqualFold(mode, factor.ModeLegacy) {
		return copyWeights(pm.Weights), nil
	}
	base := factor.DefaultMultiSourceWeights(mkt)
	if len(pm.Weights) > 0 {
		merged := make(map[string]float64, len(base))
		for k, v := range base {
			merged[k] = v
		}
		normTech := factor.NormalizeWeights(pm.Weights)
		const techShare = 0.68
		for k, v := range normTech {
			merged[k] = v * techShare
		}
		base = factor.NormalizeAllWeights(merged)
	}
	return factor.LoadEffectiveWeightsWithQC(ctx, db, mkt, base)
}

func (s *Service) loadPickIndustries(ctx context.Context, mkt string, symbols []string) map[string]string {
	out := map[string]string{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	args := make([]any, 0, len(symbols)+1)
	args = append(args, mkt)
	for _, sym := range symbols {
		args = append(args, sym)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, IFNULL(industry,'')
FROM market_symbol_industry
WHERE market = ? AND symbol IN (`+inPlaceholders(len(symbols))+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym, ind string
		if rows.Scan(&sym, &ind) == nil && strings.TrimSpace(ind) != "" {
			out[sym] = strings.TrimSpace(ind)
		}
	}
	return out
}

// loadPickResearchRatings 每个 symbol 取最新一条研究评级。
// research_company_rating 优先按 market 隔离；旧美股表缺少 market 列时仅允许 US 回退到 symbol 匹配；
// mkt 仅用于取该市场当前本地日期以判定补跑。
// 补跑（asOf 早于市场当前本地日期，见 isPickBackfill）时只取 asOf 当天结束前入库、且未在 asOf 之后被重分析
// （analyzed_at，UTC）的行，避免把事后改写的分数带入补跑/回测；实时运行不加日期条件，
// 否则美股晚间重分析（UTC 已是 asOf+1）会被误排除。
func (s *Service) loadPickResearchRatings(ctx context.Context, mkt string, symbols []string, asOf string) map[string]pickResearchRow {
	out := map[string]pickResearchRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	win, err := pickResearchWindow(asOf)
	if err != nil {
		return out
	}
	if !isPickBackfill(asOf, pickMarketToday(mkt)) {
		win = pickAsOfWindow{}
	}
	args := make([]any, 0, len(symbols)+2)
	for _, sym := range symbols {
		args = append(args, sym)
	}
	where := "market = ? AND symbol IN (" + inPlaceholders(len(symbols)) + ") AND total_score IS NOT NULL"
	args = append([]any{mkt}, args...)
	if !win.empty() {
		clause, wargs := win.sqlClause("create_time")
		where += clause + " AND (analyzed_at IS NULL OR analyzed_at < ?)"
		args = append(args, wargs...)
		args = append(args, win.Upper)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, total_score, IFNULL(score_valuation,0), IFNULL(score_growth,0),
       IFNULL(score_financial,0), IFNULL(score_moat,0), IFNULL(target_upside,0), IFNULL(market_cap_b,0)
FROM (
  SELECT symbol, total_score, score_valuation, score_growth, score_financial, score_moat, target_upside, market_cap_b,
         ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY create_time DESC, id DESC) AS rn
  FROM research_company_rating
  WHERE `+where+`
) t
WHERE t.rn = 1`, args...)
	if err != nil && strings.EqualFold(strings.TrimSpace(mkt), "US") && strings.Contains(strings.ToLower(err.Error()), "unknown column") {
		fallbackWhere := strings.TrimPrefix(where, "market = ? AND ")
		fallbackArgs := append([]any(nil), args[1:]...)
		rows, err = s.db.QueryContext(ctx, `
SELECT symbol, total_score, IFNULL(score_valuation,0), IFNULL(score_growth,0), IFNULL(score_financial,0), IFNULL(score_moat,0), IFNULL(target_upside,0), IFNULL(market_cap_b,0)
FROM (SELECT symbol,total_score,score_valuation,score_growth,score_financial,score_moat,target_upside,market_cap_b,ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY create_time DESC,id DESC) rn FROM research_company_rating WHERE `+fallbackWhere+`) t WHERE t.rn=1`, fallbackArgs...)
	}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var tot, val, gro, fin, moat, upside, mcapB float64
		if rows.Scan(&sym, &tot, &val, &gro, &fin, &moat, &upside, &mcapB) != nil {
			continue
		}
		if _, exists := out[sym]; exists {
			continue
		}
		qual := moat
		if fin > 0 && moat > 0 {
			qual = (fin + moat) / 2.0
		} else if fin > 0 {
			qual = fin
		}
		out[sym] = pickResearchRow{
			TotalScore: tot, Valuation: val, Growth: gro, Quality: qual, Upside: upside, MarketCapB: mcapB,
		}
	}
	_ = rows.Close()
	missing := make([]string, 0, len(symbols))
	for _, sym := range symbols {
		if _, ok := out[sym]; !ok {
			missing = append(missing, sym)
		}
	}
	if len(missing) > 0 {
		asOfDate := strings.TrimSpace(asOf)
		if asOfDate == "" {
			asOfDate = pickMarketToday(mkt)
			if _, e := time.Parse("2006-01-02", asOfDate); e != nil {
				asOfDate = nowBeijing().Format("2006-01-02")
			}
		}
		asOfDay, e := time.Parse("2006-01-02", asOfDate)
		if e != nil {
			return out
		}
		upper := asOfDay
		if strings.TrimSpace(asOf) != "" {
			upper = upper.AddDate(0, 0, -45)
		}
		lower := asOfDay.AddDate(0, 0, -400)
		fargs := []any{mkt, lower.Format("2006-01-02"), upper.Format("2006-01-02")}
		for _, sym := range missing {
			fargs = append(fargs, sym)
		}
		fr, fe := s.db.QueryContext(ctx, "SELECT symbol, IFNULL(revenue_yoy,0), IFNULL(net_income_yoy,0), IFNULL(gross_margin,0), IFNULL(operating_margin,0), IFNULL(free_cash_flow,0), IFNULL(total_equity,0), IFNULL(total_assets,0) FROM (SELECT symbol, revenue_yoy, net_income_yoy, gross_margin, operating_margin, free_cash_flow, total_equity, total_assets, ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY period_end DESC) AS rn FROM research_company_financials WHERE market=? AND period_end>=? AND period_end<=? AND (revenue_yoy IS NOT NULL OR net_income_yoy IS NOT NULL OR gross_margin IS NOT NULL OR operating_margin IS NOT NULL) AND symbol IN ("+inPlaceholders(len(missing))+")) t WHERE t.rn=1", fargs...)
		if fe == nil {
			defer fr.Close()
			for fr.Next() {
				var sym string
				var ry, ny, gm, om, fc, eq, assets float64
				if fr.Scan(&sym, &ry, &ny, &gm, &om, &fc, &eq, &assets) != nil {
					continue
				}
				if _, ok := out[sym]; ok {
					continue
				}
				growth := math.Max(0, math.Min(100, 50+ry*2))
				quality := 50.0 + gm*0.5 + om*0.5
				if assets > 0 {
					quality += math.Max(-10, math.Min(10, (eq/assets-0.5)*20))
				}
				if fc < 0 {
					quality -= 5
				}
				quality = math.Max(0, math.Min(100, quality))
				total := 0.4*growth + 0.6*quality
				if ny > 0 {
					total += 2
				}
				total = math.Max(0, math.Min(100, total))
				out[sym] = pickResearchRow{TotalScore: total, Growth: math.Max(0, math.Min(100, growth)), Quality: quality}
			}
		}
	}
	return out
}

// loadPickExtendedSentiment 每个 symbol 取窗口内最新一条扩展舆情；超出窗口按缺失处理。
func (s *Service) loadPickExtendedSentiment(ctx context.Context, mkt string, symbols []string, asOf string) map[string]pickExtSentRow {
	out := map[string]pickExtSentRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	win, err := pickExtSentimentWindow(mkt, asOf)
	if err != nil {
		return out
	}
	args := pickMarketSymbolArgs(mkt, symbols)
	clause, wargs := win.sqlClause("as_of")
	args = append(args, wargs...)
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, IFNULL(score,0), IFNULL(ts_zscore,0), IFNULL(cs_rank,0),
       IFNULL(divergence,0), IFNULL(absa_score,0), IFNULL(propagated_score,0)
FROM (
  SELECT symbol, score, ts_zscore, cs_rank, divergence, absa_score, propagated_score,
         ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY as_of DESC) AS rn
  FROM algo_symbol_sentiment
  WHERE market = ? AND symbol IN (`+inPlaceholders(len(symbols))+`)`+clause+`
) t
WHERE t.rn = 1`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var r pickExtSentRow
		if rows.Scan(&sym, &r.Score, &r.TSZScore, &r.CSRank, &r.Divergence, &r.ABSAScore, &r.Propagated) == nil {
			if _, exists := out[sym]; !exists {
				out[sym] = r
			}
		}
	}
	return out
}

// loadPickHeatAnomalies 每个 symbol 取窗口内最新一条热度异动；超出窗口按缺失处理。
func (s *Service) loadPickHeatAnomalies(ctx context.Context, mkt string, symbols []string, asOf string) map[string]pickHeatAnomRow {
	out := map[string]pickHeatAnomRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	win, err := pickHeatAnomalyWindow(asOf)
	if err != nil {
		return out
	}
	args := pickMarketSymbolArgs(mkt, symbols)
	clause, wargs := win.sqlClause("trade_date")
	args = append(args, wargs...)
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, IFNULL(score,0), IFNULL(turnover_z,0)
FROM (
  SELECT symbol, score, turnover_z,
         ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY trade_date DESC) AS rn
  FROM algo_heat_anomaly
  WHERE market = ? AND symbol IN (`+inPlaceholders(len(symbols))+`)`+clause+`
) t
WHERE t.rn = 1`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var r pickHeatAnomRow
		if rows.Scan(&sym, &r.Score, &r.TurnoverZ) == nil {
			if _, exists := out[sym]; !exists {
				out[sym] = r
			}
		}
	}
	return out
}

func computeSectorSnapAverages(snaps map[string]snapRow) (map[string]float64, map[string]float64) {
	type acc struct {
		chgSum, heatSum float64
		cnt             int
	}
	bySec := map[string]*acc{}
	for _, r := range snaps {
		if r.Industry == "" {
			continue
		}
		a := bySec[r.Industry]
		if a == nil {
			a = &acc{}
			bySec[r.Industry] = a
		}
		a.chgSum += r.Chg
		a.heatSum += r.HeatScore
		a.cnt++
	}
	avgChg := make(map[string]float64, len(bySec))
	avgHeat := make(map[string]float64, len(bySec))
	for ind, a := range bySec {
		if a.cnt > 0 {
			avgChg[ind] = a.chgSum / float64(a.cnt)
			avgHeat[ind] = a.heatSum / float64(a.cnt)
		}
	}
	return avgChg, avgHeat
}
