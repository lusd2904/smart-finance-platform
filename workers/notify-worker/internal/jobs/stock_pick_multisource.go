package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

type pickHighRiskEvent struct{ EventType, Summary string }

func pickSymbolKey(mkt, symbol string) string {
	norm := symnorm.Normalize(symbol, mkt)
	if norm != "" {
		return norm
	}
	return strings.ToUpper(strings.TrimSpace(symbol))
}

func isPickUnknownColumn(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1054 || err != nil && strings.Contains(strings.ToLower(err.Error()), "unknown column")
}

// loadUpcomingEarningsRiskSymbols returns symbols with scheduled earnings in the
// inclusive asOf..asOf+2d window. Missing legacy tables/columns degrade to empty.
func (s *Service) loadUpcomingEarningsRiskSymbols(ctx context.Context, mkt string, symbols []string, asOf string) map[string]string {
	out := map[string]string{}
	if s == nil || s.db == nil || len(symbols) == 0 || !strings.EqualFold(strings.TrimSpace(mkt), "US") {
		return out
	}
	d, err := time.Parse(pickAsOfLayout, strings.TrimSpace(asOf))
	if err != nil {
		return out
	}
	vals := make([]string, 0, len(symbols)*3)
	seen := map[string]bool{}
	for _, sym := range symbols {
		raw := strings.TrimSpace(sym)
		if raw == "" {
			continue
		}
		variants := []string{raw, strings.ToUpper(raw)}
		if strings.EqualFold(mkt, "HK") {
			base := strings.TrimSuffix(strings.ToUpper(raw), ".HK")
			variants = append(variants, strings.TrimLeft(base, "0"), strings.TrimLeft(base, "0")+".HK")
		}
		for _, v := range variants {
			if v != "" && !seen[v] {
				seen[v] = true
				vals = append(vals, v)
			}
		}
	}
	if len(vals) == 0 {
		return out
	}
	query := "SELECT symbol, DATE_FORMAT(expected_date,'%Y-%m-%d') FROM research_earnings_calendar WHERE status = 'scheduled' AND expected_date >= ? AND expected_date <= ? AND UPPER(symbol) IN (" + inPlaceholders(len(vals)) + ")"
	args := make([]any, 0, 2+len(vals))
	args = append(args, d.Format(pickAsOfLayout), d.AddDate(0, 0, 2).Format(pickAsOfLayout))
	for _, v := range vals {
		args = append(args, v)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		if isMissingPickTableErr(err) || isPickUnknownColumn(err) {
			return out
		}
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym, expected string
		if rows.Scan(&sym, &expected) != nil {
			return map[string]string{}
		}
		if strings.TrimSpace(sym) == "" || strings.TrimSpace(expected) == "" {
			continue
		}
		out[strings.ToUpper(strings.TrimSpace(sym))] = expected
		out[pickSymbolKey(mkt, sym)] = expected
	}
	if rows.Err() != nil {
		return map[string]string{}
	}
	return out
}

// Backfills use the requested decision-date bounds; live runs use database UTC time.
func pickEventDecisionWindow(mkt, asOf string) (string, []any, error) {
	d, backfill, err := pickBackfillAsOf(mkt, asOf)
	if err != nil {
		return "", nil, err
	}
	if backfill {
		return "event_time <= ? AND event_time >= ?", []any{d.Add(24*time.Hour - time.Second), d.AddDate(0, 0, -1)}, nil
	}
	return "event_time <= UTC_TIMESTAMP() AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)", nil, nil
}

func (s *Service) loadHighRiskEventBlocks(ctx context.Context, mkt string, symbols []string, asOf string) map[string]pickHighRiskEvent {
	blocks, _ := s.loadHighRiskEventBlocksWithErr(ctx, mkt, symbols, asOf)
	return blocks
}

func (s *Service) loadHighRiskEventBlocksWithErr(ctx context.Context, mkt string, symbols []string, asOf string) (map[string]pickHighRiskEvent, error) {
	out := map[string]pickHighRiskEvent{}
	if len(symbols) == 0 {
		return out, nil
	}
	unavailable := func(cause error) (map[string]pickHighRiskEvent, error) {
		for _, sym := range symbols {
			out[pickSymbolKey(mkt, sym)] = pickHighRiskEvent{"risk_check_unavailable", "高危事件校验不可用，暂不入选"}
		}
		return out, cause
	}
	if s == nil || s.db == nil {
		return unavailable(errors.New("high risk check db unavailable"))
	}
	window, args, err := pickEventDecisionWindow(mkt, asOf)
	if err != nil {
		return unavailable(err)
	}
	base := "SELECT symbol, IFNULL(event_type,''), IFNULL(summary,'') FROM sentiment_entity_impact WHERE market = ? AND high_risk = 1 AND " + window
	args = append([]any{mkt}, args...)
	rows, err := s.db.QueryContext(ctx, base+" AND COALESCE(revoked, 0) = 0 ORDER BY event_time DESC", args...)
	if isPickUnknownColumn(err) {
		rows, err = s.db.QueryContext(ctx, base+" ORDER BY event_time DESC", args...)
	}
	if err != nil {
		if isMissingPickTableErr(err) {
			return out, fmt.Errorf("sentiment_entity_impact table missing: %w", err)
		}
		slog.Error("stock pick high-risk event check failed", "market", mkt, "err", err)
		return unavailable(err)
	}
	defer rows.Close()
	keys := map[string]bool{}
	for _, sym := range symbols {
		keys[pickSymbolKey(mkt, sym)] = true
	}
	for rows.Next() {
		var sym string
		var ev pickHighRiskEvent
		if scanErr := rows.Scan(&sym, &ev.EventType, &ev.Summary); scanErr != nil {
			slog.Error("stock pick high-risk event scan failed", "market", mkt, "err", scanErr)
			return unavailable(scanErr)
		}
		key := pickSymbolKey(mkt, sym)
		if keys[key] {
			if _, exists := out[key]; !exists {
				out[key] = ev
			}
		}
	}
	if rerr := rows.Err(); rerr != nil {
		slog.Error("stock pick high-risk event iterate failed", "market", mkt, "err", rerr)
		return unavailable(rerr)
	}
	return out, nil
}

func (s *Service) loadFundamentalRecallSymbols(ctx context.Context, mkt, tradeDate string, limit int) []market.Candidate {
	if s == nil || s.db == nil || limit <= 0 {
		return nil
	}
	if limit > 20 {
		limit = 20
	}
	cutoff := strings.TrimSpace(tradeDate)
	if cutoff == "" {
		cutoff = pickMarketToday(mkt)
	}
	if _, err := time.Parse(pickAsOfLayout, cutoff); err != nil {
		return nil
	}
	// Filter publication and ingestion times before ranking, then qualify the latest row.
	rating := "SELECT r.symbol, IFNULL(h.name,'') FROM (SELECT symbol,total_score,target_upside, ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY create_time DESC,id DESC) rn FROM research_company_rating WHERE market = ? AND create_time < DATE_ADD(?, INTERVAL 1 DAY) AND (analyzed_at IS NULL OR analyzed_at < DATE_ADD(?, INTERVAL 1 DAY))) r LEFT JOIN market_heat_snapshot h ON h.market = ? AND h.symbol=r.symbol AND h.trade_date=? WHERE r.rn=1 AND ((r.total_score <= 30 AND r.total_score >= 21) OR r.total_score >= 70 OR (ABS(r.target_upside) <= 3 AND r.target_upside >= 0.15) OR r.target_upside >= 15) AND UPPER(IFNULL(h.name,'')) NOT LIKE '%ST%' ORDER BY r.total_score DESC,r.symbol LIMIT ?"
	financial := "SELECT f.symbol, IFNULL(h.name,'') FROM (SELECT symbol,eps_surprise_pct,revenue_yoy,ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY period_end DESC,id DESC) rn FROM research_company_financials WHERE market = ? AND period_end<=? AND filed_date<=? AND create_time < DATE_ADD(?, INTERVAL 1 DAY) AND update_time < DATE_ADD(?, INTERVAL 1 DAY)) f LEFT JOIN market_heat_snapshot h ON h.market = ? AND h.symbol=f.symbol AND h.trade_date=? WHERE f.rn=1 AND (f.eps_surprise_pct>0 OR f.revenue_yoy>=20) AND UPPER(IFNULL(h.name,'')) NOT LIKE '%ST%' ORDER BY IFNULL(f.eps_surprise_pct,0)+IFNULL(f.revenue_yoy,0) DESC,f.symbol LIMIT ?"
	specs := []struct {
		query string
		args  []any
	}{{rating, []any{mkt, cutoff, cutoff, mkt, cutoff, limit}}, {financial, []any{mkt, cutoff, cutoff, cutoff, cutoff, mkt, cutoff, limit}}}
	pools := make([][]market.Candidate, len(specs))
	for i, spec := range specs {
		rows, err := s.db.QueryContext(ctx, spec.query, spec.args...)
		if err != nil {
			continue
		}
		valid := true
		for rows.Next() {
			var sym, name string
			if rows.Scan(&sym, &name) != nil {
				valid = false
				break
			}
			if strings.TrimSpace(sym) == "" || market.IsIndexSymbol(sym, "") || strings.Contains(strings.ToUpper(name), "ST") {
				continue
			}
			if name == "" {
				name = sym
			}
			pools[i] = append(pools[i], market.Candidate{Symbol: sym, Name: name, Market: mkt})
		}
		if rows.Err() != nil {
			valid = false
		}
		_ = rows.Close()
		if !valid {
			pools[i] = nil
		}
	}
	// Interleave rating and financial surprises so either source can contribute.
	out := []market.Candidate{}
	seen := map[string]bool{}
	for n := 0; n < limit && len(out) < limit; n++ {
		for _, pool := range pools {
			if n >= len(pool) {
				continue
			}
			c := pool[n]
			key := pickSymbolKey(mkt, c.Symbol)
			if !seen[key] {
				seen[key] = true
				out = append(out, c)
			}
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

func (s *Service) loadABSACatalystRecallSymbols(ctx context.Context, mkt, tradeDate string, limit int) []market.Candidate {
	if s == nil || s.db == nil || limit <= 0 {
		return nil
	}
	if limit > 20 {
		limit = 20
	}
	window, args, err := pickEventDecisionWindow(mkt, tradeDate)
	if err != nil {
		return nil
	}
	query := "SELECT symbol, IFNULL(event_type,''), IFNULL(summary,'') FROM sentiment_entity_impact WHERE market = ? AND COALESCE(revoked, 0) = 0 AND high_risk = 0 AND event_type IN ('earnings_beat','guidance_up','buyback','ma') AND sentiment >= 0.35 AND " + window + " ORDER BY sentiment DESC,event_time DESC LIMIT ?"
	args = append([]any{mkt}, args...)
	args = append(args, limit*3)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	pool := []market.Candidate{}
	symbols := []string{}
	seen := map[string]bool{}
	for rows.Next() {
		var sym, typ, summary string
		if rows.Scan(&sym, &typ, &summary) != nil {
			_ = rows.Close()
			return nil
		}
		key := pickSymbolKey(mkt, sym)
		if key == "" || seen[key] || market.IsIndexSymbol(sym, "") {
			continue
		}
		seen[key] = true
		symbols = append(symbols, sym)
		pool = append(pool, market.Candidate{Symbol: sym, Name: sym, Market: mkt})
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil
	}
	blocked := s.loadHighRiskEventBlocks(ctx, mkt, symbols, tradeDate)
	out := []market.Candidate{}
	for _, c := range pool {
		if _, ok := blocked[pickSymbolKey(mkt, c.Symbol)]; !ok {
			out = append(out, c)
		}
		if len(out) >= limit {
			break
		}
	}
	return out
}

type pickResearchRow struct {
	TotalScore float64
	Valuation  float64
	Growth     float64
	Quality    float64
	Upside     float64
	MarketCapB float64
}

func pickP4NormalizeResearchRow(total, valuation, growth, financial, moat, upside, marketCapB float64) pickResearchRow {
	if total <= 30 {
		total *= 100.0 / 30.0
	}
	if valuation <= 5 {
		valuation *= 20
	}
	if growth <= 5 {
		growth *= 20
	}
	if financial <= 5 {
		financial *= 20
	}
	if moat <= 5 {
		moat *= 20
	}
	quality := moat
	if financial > 0 && moat > 0 {
		quality = (financial + moat) / 2
	} else if financial > 0 {
		quality = financial
	}
	if math.Abs(upside) <= 3 {
		upside *= 100
	}
	return pickResearchRow{TotalScore: total, Valuation: valuation, Growth: growth, Quality: quality, Upside: upside, MarketCapB: marketCapB}
}

func pickP4HasMultiSourceWeights(weights map[string]float64) bool {
	for _, key := range []string{"fundamental", "sentiment", "sectorFlow", "fund", "rating", "sent", "news", "sector", "flow", "sector_flow", "sectorflow", "fundamental_score", "sentiment_score"} {
		if _, ok := weights[key]; ok {
			return true
		}
	}
	return false
}

type pickExtSentRow struct {
	Score         float64
	SentMom       float64
	TSZScore      float64
	CSRank        float64
	Divergence    float64
	ABSAScore     float64
	Propagated    float64
	ABSASurprise  float64
	ABSANovelty   float64
	HighRiskCount int
}

type pickHeatAnomRow struct {
	Score     float64
	TurnoverZ float64
}

type pickP5Signals struct {
	SentMom, SentAcc, Disagreement                                float64
	AnomalyType                                                   string
	CLV, ChipZ                                                    float64
	NewsResonance                                                 bool
	PiotroskiFScore, Accruals                                     float64
	HasQualityMetrics                                             bool
	MicroScore, SmartMoneyScore, FilingChangeScore, RiskToneDelta float64
	OpenCloseDiv, VWAPDevPct, InsiderBuyCount30d                  float64
	HasMicro, HasSmartMoney, HasFilingDiff                        bool
}

func (s *Service) pickP5LoadSignals(ctx context.Context, mkt string, symbols []string, tradeDate string) map[string]pickP5Signals {
	out := map[string]pickP5Signals{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	args := func() []any {
		a := []any{mkt}
		for _, sym := range symbols {
			a = append(a, sym)
		}
		return a
	}
	in := inPlaceholders(len(symbols))
	sentArgs := append(args(), tradeDate, tradeDate)
	rows, err := s.db.QueryContext(ctx, "SELECT symbol,IFNULL(sent_mom,0),IFNULL(sent_acc,0),IFNULL(disagreement,0) FROM (SELECT symbol,sent_mom,sent_acc,disagreement,ROW_NUMBER() OVER(PARTITION BY symbol ORDER BY as_of DESC) rn FROM algo_symbol_sentiment WHERE market=? AND symbol IN ("+in+") AND as_of<DATE_ADD(?,INTERVAL 1 DAY) AND as_of>=DATE_SUB(?,INTERVAL 3 DAY)) t WHERE rn=1", sentArgs...)
	if err == nil {
		for rows.Next() {
			var sym string
			var x pickP5Signals
			if rows.Scan(&sym, &x.SentMom, &x.SentAcc, &x.Disagreement) == nil {
				out[pickSymbolKey(mkt, sym)] = x
			}
		}
		rows.Close()
	}
	rows, err = s.db.QueryContext(ctx, "SELECT symbol,IFNULL(anomaly_type,''),IFNULL(clv,0),IFNULL(chip_z,0),IFNULL(news_resonance,0) FROM (SELECT symbol,anomaly_type,clv,chip_z,news_resonance,ROW_NUMBER() OVER(PARTITION BY symbol ORDER BY trade_date DESC) rn FROM algo_heat_anomaly WHERE market=? AND symbol IN ("+in+") AND trade_date<=?) t WHERE rn=1", append(args(), tradeDate)...)
	if err == nil {
		for rows.Next() {
			var sym string
			var x pickP5Signals
			var nr int
			if rows.Scan(&sym, &x.AnomalyType, &x.CLV, &x.ChipZ, &nr) == nil {
				x.NewsResonance = nr > 0
				k := pickSymbolKey(mkt, sym)
				v := out[k]
				v.AnomalyType = x.AnomalyType
				v.CLV = x.CLV
				v.ChipZ = x.ChipZ
				v.NewsResonance = x.NewsResonance
				out[k] = v
			}
		}
		rows.Close()
	}
	rows, err = s.db.QueryContext(ctx, "SELECT symbol,IFNULL(raw_json,'') FROM (SELECT symbol,raw_json,ROW_NUMBER() OVER(PARTITION BY symbol ORDER BY period_end DESC,id DESC) rn FROM research_company_financials WHERE market=? AND symbol IN ("+in+") AND period_end<=? AND filed_date<=?) t WHERE rn=1", append(args(), tradeDate, tradeDate)...)
	if err == nil {
		for rows.Next() {
			var sym, raw string
			if rows.Scan(&sym, &raw) == nil {
				var doc map[string]any
				if json.Unmarshal([]byte(raw), &doc) == nil {
					if q, ok := doc["quality"].(map[string]any); ok {
						k := pickSymbolKey(mkt, sym)
						v := out[k]
						v.PiotroskiFScore = floatFrom(q["piotroskiFScore"])
						v.Accruals = floatFrom(q["accruals"])
						v.HasQualityMetrics = true
						out[k] = v
					}
				}
			}
		}
		rows.Close()
	}
	rows, err = s.db.QueryContext(ctx, "SELECT symbol,IFNULL(micro_score,0),IFNULL(open_close_div,0),IFNULL(vwap_dev_pct,0) FROM (SELECT symbol,micro_score,open_close_div,vwap_dev_pct,ROW_NUMBER() OVER(PARTITION BY symbol ORDER BY trade_date DESC) rn FROM market_microstructure_daily WHERE market=? AND symbol IN ("+in+") AND trade_date<=? AND trade_date>=DATE_SUB(?,INTERVAL 5 DAY)) t WHERE rn=1", append(args(), tradeDate, tradeDate)...)
	if err == nil {
		for rows.Next() {
			var sym string
			var score, oc, vwap float64
			if rows.Scan(&sym, &score, &oc, &vwap) == nil {
				k := pickSymbolKey(mkt, sym)
				v := out[k]
				v.MicroScore = score
				v.OpenCloseDiv = oc
				v.VWAPDevPct = vwap
				v.HasMicro = true
				out[k] = v
			}
		}
		rows.Close()
	}
	rows, err = s.db.QueryContext(ctx, "SELECT symbol,IFNULL(smart_money_score,0),IFNULL(insider_buy_count_30d,0) FROM (SELECT symbol,smart_money_score,insider_buy_count_30d,ROW_NUMBER() OVER(PARTITION BY symbol ORDER BY trade_date DESC) rn FROM market_smart_money_daily WHERE market=? AND symbol IN ("+in+") AND trade_date<=? AND trade_date>=DATE_SUB(?,INTERVAL 5 DAY)) t WHERE rn=1", append(args(), tradeDate, tradeDate)...)
	if err == nil {
		for rows.Next() {
			var sym string
			var score, count float64
			if rows.Scan(&sym, &score, &count) == nil {
				k := pickSymbolKey(mkt, sym)
				v := out[k]
				v.SmartMoneyScore = score
				v.InsiderBuyCount30d = count
				v.HasSmartMoney = true
				out[k] = v
			}
		}
		rows.Close()
	}
	missingSmartMoney := make([]string, 0)
	for _, sym := range symbols {
		if !out[pickSymbolKey(mkt, sym)].HasSmartMoney {
			missingSmartMoney = append(missingSmartMoney, sym)
		}
	}
	if len(missingSmartMoney) > 0 {
		rows, err = s.db.QueryContext(ctx, "SELECT IFNULL(smart_money_score,0),IFNULL(insider_buy_count_30d,0) FROM market_smart_money_daily WHERE market=? AND symbol='MARKET' AND trade_date<=? AND trade_date>=DATE_SUB(?,INTERVAL 5 DAY) ORDER BY trade_date DESC LIMIT 1", mkt, tradeDate, tradeDate)
		if err == nil {
			var score, count float64
			if rows.Next() && rows.Scan(&score, &count) == nil {
				for _, sym := range missingSmartMoney {
					k := pickSymbolKey(mkt, sym)
					v := out[k]
					v.SmartMoneyScore, v.InsiderBuyCount30d, v.HasSmartMoney = score, count, true
					out[k] = v
				}
			}
			rows.Close()
		}
	}
	rows, err = s.db.QueryContext(ctx, "SELECT symbol,IFNULL(text_change_score,0),IFNULL(risk_tone_delta,0) FROM (SELECT symbol,text_change_score,risk_tone_delta,ROW_NUMBER() OVER(PARTITION BY symbol ORDER BY filed_date DESC) rn FROM research_filing_diff WHERE market=? AND symbol IN ("+in+") AND filed_date<=?) t WHERE rn=1", append(args(), tradeDate)...)
	if err == nil {
		for rows.Next() {
			var sym string
			var score, delta float64
			if rows.Scan(&sym, &score, &delta) == nil {
				k := pickSymbolKey(mkt, sym)
				v := out[k]
				v.FilingChangeScore = score
				v.RiskToneDelta = delta
				v.HasFilingDiff = true
				out[k] = v
			}
		}
		rows.Close()
	}
	return out
}

func pickP5MacroDefense(ctx context.Context, db *sql.DB, mkt, tradeDate string) ([]string, float64) {
	if db == nil {
		return nil, 1
	}
	if _, err := time.Parse(pickAsOfLayout, tradeDate); err != nil {
		return nil, 1
	}
	rows, err := db.QueryContext(ctx, "SELECT title FROM market_macro_event WHERE event_date>=DATE_SUB(?,INTERVAL 1 DAY) AND event_date<=DATE_ADD(?,INTERVAL 1 DAY) AND impact_level='high' AND (market=? OR market='ALL') ORDER BY event_date", tradeDate, tradeDate, mkt)
	if err != nil {
		return nil, 1
	}
	defer rows.Close()
	events := []string{}
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			events = append(events, name)
		}
	}
	if rows.Err() != nil {
		return nil, 1
	}
	if len(events) == 0 {
		return events, 1
	}
	return events, 0.85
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
		if pickP4HasMultiSourceWeights(pm.Weights) {
			return factor.LoadEffectiveWeightsWithQC(ctx, db, mkt, factor.NormalizeAllWeights(pm.Weights))
		}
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
			out[pickSymbolKey(mkt, sym)] = strings.TrimSpace(ind)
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
	out, _ := s.loadPickResearchRatingsWithErr(ctx, mkt, symbols, asOf)
	return out
}

func (s *Service) loadPickResearchRatingsWithErr(ctx context.Context, mkt string, symbols []string, asOf string) (map[string]pickResearchRow, error) {
	out := map[string]pickResearchRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out, nil
	}
	win, err := pickResearchWindow(asOf)
	if err != nil {
		return out, err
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
		if isMissingPickTableErr(err) {
			return out, nil
		}
		slog.Error("stock pick load research ratings failed", "market", mkt, "err", err)
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var tot, val, gro, fin, moat, upside, mcapB float64
		if rows.Scan(&sym, &tot, &val, &gro, &fin, &moat, &upside, &mcapB) != nil {
			continue
		}
		if _, exists := out[pickSymbolKey(mkt, sym)]; exists {
			continue
		}
		out[pickSymbolKey(mkt, sym)] = pickP4NormalizeResearchRow(tot, val, gro, fin, moat, upside, mcapB)
	}
	_ = rows.Close()
	missing := make([]string, 0, len(symbols))
	for _, sym := range symbols {
		if _, ok := out[pickSymbolKey(mkt, sym)]; !ok {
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
			return out, nil
		}
		upper := asOfDay
		if isPickBackfill(asOf, pickMarketToday(mkt)) {
			upper = asOfDay.AddDate(0, 0, -45)
		}
		lower := asOfDay.AddDate(0, 0, -400)
		fargs := []any{mkt, lower.Format("2006-01-02"), upper.Format("2006-01-02")}
		for _, sym := range missing {
			fargs = append(fargs, sym)
		}
		query := "SELECT symbol, IFNULL(revenue_yoy,0), IFNULL(net_income_yoy,0), IFNULL(gross_margin,0), IFNULL(operating_margin,0), IFNULL(free_cash_flow,0), IFNULL(total_equity,0), IFNULL(total_assets,0) FROM (SELECT symbol, revenue_yoy, net_income_yoy, gross_margin, operating_margin, free_cash_flow, total_equity, total_assets, ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY period_end DESC) AS rn FROM research_company_financials WHERE market=? AND period_end>=? AND period_end<=? AND (revenue_yoy IS NOT NULL OR net_income_yoy IS NOT NULL OR gross_margin IS NOT NULL OR operating_margin IS NOT NULL) AND symbol IN (" + inPlaceholders(len(missing)) + ")) t WHERE t.rn=1"
		fr, fe := s.db.QueryContext(ctx, query, fargs...)
		if isPickUnknownColumn(fe) {
			upper = asOfDay.AddDate(0, 0, -45)
			fallbackArgs := []any{mkt, lower.Format("2006-01-02"), upper.Format("2006-01-02")}
			for _, sym := range missing {
				fallbackArgs = append(fallbackArgs, sym)
			}
			fallbackQuery := "SELECT symbol,IFNULL(revenue_yoy,0),IFNULL(net_income_yoy,0),IFNULL(gross_margin,0),IFNULL(operating_margin,0),0,0,0 FROM (SELECT symbol,revenue_yoy,net_income_yoy,gross_margin,operating_margin,ROW_NUMBER() OVER(PARTITION BY symbol ORDER BY period_end DESC) AS rn FROM research_company_financials WHERE market=? AND period_end>=? AND period_end<=? AND (revenue_yoy IS NOT NULL OR net_income_yoy IS NOT NULL OR gross_margin IS NOT NULL OR operating_margin IS NOT NULL) AND symbol IN (" + inPlaceholders(len(missing)) + ")) t WHERE t.rn=1"
			fr, fe = s.db.QueryContext(ctx, fallbackQuery, fallbackArgs...)
		}
		if fe == nil {
			defer fr.Close()
			for fr.Next() {
				var sym string
				var ry, ny, gm, om, fc, eq, assets float64
				if fr.Scan(&sym, &ry, &ny, &gm, &om, &fc, &eq, &assets) != nil {
					continue
				}
				if _, ok := out[pickSymbolKey(mkt, sym)]; ok {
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
				out[pickSymbolKey(mkt, sym)] = pickResearchRow{TotalScore: total, Growth: math.Max(0, math.Min(100, growth)), Quality: quality}
			}
		} else if !isMissingPickTableErr(fe) {
			slog.Error("stock pick load financials fallback failed", "market", mkt, "err", fe)
			return out, fe
		}
	}
	return out, nil
}

// loadPickExtendedSentiment 每个 symbol 取窗口内最新一条扩展舆情；超出窗口按缺失处理。
func (s *Service) loadPickExtendedSentiment(ctx context.Context, mkt string, symbols []string, asOf string) map[string]pickExtSentRow {
	out, _ := s.loadPickExtendedSentimentWithErr(ctx, mkt, symbols, asOf)
	return out
}

func (s *Service) loadPickExtendedSentimentWithErr(ctx context.Context, mkt string, symbols []string, asOf string) (map[string]pickExtSentRow, error) {
	out := map[string]pickExtSentRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out, nil
	}
	win, err := pickExtSentimentWindow(mkt, asOf)
	if err != nil {
		return out, err
	}
	args := pickMarketSymbolArgs(mkt, symbols)
	clause, wargs := win.sqlClause("as_of")
	args = append(args, wargs...)
	query := `
SELECT symbol, IFNULL(score,0), IFNULL(sent_mom,0), IFNULL(ts_zscore,0), IFNULL(cs_rank,0),
       IFNULL(divergence,0), IFNULL(absa_score,0), IFNULL(propagated_score,0), IFNULL(absa_surprise,0), IFNULL(absa_novelty,0), IFNULL(high_risk_count,0)
FROM (
  SELECT symbol, score, sent_mom, ts_zscore, cs_rank, divergence, absa_score, propagated_score, absa_surprise, absa_novelty, high_risk_count,
         ROW_NUMBER() OVER (PARTITION BY symbol ORDER BY as_of DESC) AS rn
  FROM algo_symbol_sentiment
  WHERE market = ? AND symbol IN (` + inPlaceholders(len(symbols)) + `)` + clause + `
) t
WHERE t.rn = 1`
	rows, err := s.db.QueryContext(ctx, query, args...)
	legacySchema := false
	if err == nil {
		// Some older deployments expose the original seven-column shape
		// without returning an unknown-column error.
		if cols, colsErr := rows.Columns(); colsErr == nil {
			legacySchema = len(cols) == 7
		}
	}
	if isPickUnknownColumn(err) {
		legacySchema = true
		query = strings.ReplaceAll(query, "IFNULL(sent_mom,0), ", "")
		query = strings.ReplaceAll(query, "sent_mom, ", "")
		query = strings.ReplaceAll(query, ", IFNULL(absa_surprise,0), IFNULL(absa_novelty,0), IFNULL(high_risk_count,0)", "")
		query = strings.ReplaceAll(query, ", absa_surprise, absa_novelty, high_risk_count", "")
		rows, err = s.db.QueryContext(ctx, query, args...)
	}
	if err != nil {
		if isMissingPickTableErr(err) {
			return out, nil
		}
		slog.Error("stock pick load extended sentiment failed", "market", mkt, "err", err)
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var r pickExtSentRow
		var scanErr error
		if legacySchema {
			scanErr = rows.Scan(&sym, &r.Score, &r.TSZScore, &r.CSRank, &r.Divergence, &r.ABSAScore, &r.Propagated)
		} else {
			scanErr = rows.Scan(&sym, &r.Score, &r.SentMom, &r.TSZScore, &r.CSRank, &r.Divergence, &r.ABSAScore, &r.Propagated, &r.ABSASurprise, &r.ABSANovelty, &r.HighRiskCount)
		}
		if scanErr == nil {
			if _, exists := out[pickSymbolKey(mkt, sym)]; !exists {
				out[pickSymbolKey(mkt, sym)] = r
				out[sym] = r
			}
		}
	}
	return out, rows.Err()
}

// loadPickHeatAnomalies 每个 symbol 取窗口内最新一条热度异动；超出窗口按缺失处理。
func (s *Service) loadPickHeatAnomalies(ctx context.Context, mkt string, symbols []string, asOf string) map[string]pickHeatAnomRow {
	out, _ := s.loadPickHeatAnomaliesWithErr(ctx, mkt, symbols, asOf)
	return out
}

func (s *Service) loadPickHeatAnomaliesWithErr(ctx context.Context, mkt string, symbols []string, asOf string) (map[string]pickHeatAnomRow, error) {
	out := map[string]pickHeatAnomRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out, nil
	}
	win, err := pickHeatAnomalyWindow(asOf)
	if err != nil {
		return out, err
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
		if isMissingPickTableErr(err) {
			return out, nil
		}
		slog.Error("stock pick load heat anomalies failed", "market", mkt, "err", err)
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var r pickHeatAnomRow
		if rows.Scan(&sym, &r.Score, &r.TurnoverZ) == nil {
			if _, exists := out[pickSymbolKey(mkt, sym)]; !exists {
				out[pickSymbolKey(mkt, sym)] = r
			}
		}
	}
	return out, rows.Err()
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

func (s *Service) loadPickSectorOverlay(ctx context.Context, mkt, tradeDate string, snaps map[string]snapRow, regime factor.RegimeState) map[string]float64 {
	out := map[string]float64{}
	if s == nil || s.db == nil {
		return out
	}
	rows, err := s.db.QueryContext(ctx, `SELECT sector_name,IFNULL(turn_weighted_chg,0),IFNULL(breadth_diffusion,0),IFNULL(mom_accel,0) FROM market_sector_daily WHERE market=? AND trade_date=?`, mkt, tradeDate)
	if err != nil {
		return out
	} // old installations may not have the Phase 4 table.
	defer rows.Close()
	for rows.Next() {
		var name string
		var change, breadth, momentum float64
		if rows.Scan(&name, &change, &breadth, &momentum) == nil {
			out[strings.TrimSpace(name)] = pickP4SectorOverlay(name, change, 0, breadth, momentum, regime)
		}
	}
	return out
}
