package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/factorqc"
)

type researchRatingRow struct {
	TotalScore        float64
	Valuation         float64
	Growth            float64
	Quality           float64
	Upside            float64
	MarketCapB        float64
	PiotroskiFScore   float64
	Accruals          float64
	HasQualityMetrics bool
}

type datedResearchRating struct {
	EffDate string
	Rating  researchRatingRow
}

type sectorHeatRow struct {
	ChangePct float64
	HeatScore float64
}

type sentSnapshotRow struct {
	AsOf          string
	Score         float64
	TSZScore      float64
	CSRank        float64
	Divergence    float64
	ABSAScore     float64
	Propagated    float64
	ABSASurprise  float64
	ABSANovelty   float64
	HighRiskCount int
	SentMom       float64
	Disagreement  float64
}

type heatAnomalyRow struct {
	Score         float64
	TurnoverZ     float64
	ChangePct     float64
	AnomalyType   string
	CLV           float64
	ChipZ         float64
	NewsResonance float64
}

type filingDiffRow struct {
	TextChangeScore float64
	RiskToneDelta   float64
}

func loadRecentScore(ctx context.Context, db *sql.DB, table, valueColumn, market string, symbols []string) map[string]float64 {
	out := map[string]float64{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	args := []any{strings.ToUpper(strings.TrimSpace(market))}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	queries := []string{
		"SELECT symbol, IFNULL(" + valueColumn + ",0) FROM " + table + " WHERE market=? AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 5 DAY) AND symbol IN (" + inPlaceholders(len(symbols)) + ") ORDER BY trade_date DESC",
		"SELECT symbol, IFNULL(" + valueColumn + ",0) FROM " + table + " WHERE trade_date >= DATE_SUB(CURDATE(), INTERVAL 5 DAY) AND symbol IN (" + inPlaceholders(len(symbols)) + ") ORDER BY trade_date DESC",
	}
	for i, query := range queries {
		queryArgs := args
		if i == 1 {
			queryArgs = args[1:]
		}
		rows, err := db.QueryContext(ctx, query, queryArgs...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var sym string
			var value float64
			if rows.Scan(&sym, &value) == nil {
				if _, exists := out[sym]; !exists {
					out[sym] = value
				}
			}
		}
		_ = rows.Close()
		return out
	}
	return out
}

func loadQualityMetrics(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]researchRatingRow {
	out := map[string]researchRatingRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	args := []any{strings.ToUpper(strings.TrimSpace(market))}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	queries := []struct {
		query string
		args  []any
	}{
		{"SELECT symbol, raw_json FROM research_company_financials WHERE market=? AND symbol IN (" + inPlaceholders(len(symbols)) + ") ORDER BY period_end DESC", args},
	}
	legacyArgs := append([]any(nil), args[1:]...)
	queries = append(queries, struct {
		query string
		args  []any
	}{"SELECT symbol, raw_json FROM research_company_financials WHERE symbol IN (" + inPlaceholders(len(symbols)) + ") ORDER BY period_end DESC", legacyArgs})
	for _, item := range queries {
		rows, err := db.QueryContext(ctx, item.query, item.args...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var sym string
			var raw sql.NullString
			if rows.Scan(&sym, &raw) != nil || !raw.Valid {
				continue
			}
			var payload struct {
				Quality struct {
					PiotroskiFScore float64 `json:"piotroskiFScore"`
					Accruals        float64 `json:"accruals"`
				} `json:"quality"`
			}
			if json.Unmarshal([]byte(raw.String), &payload) == nil {
				if _, exists := out[sym]; !exists {
					out[sym] = researchRatingRow{PiotroskiFScore: payload.Quality.PiotroskiFScore, Accruals: payload.Quality.Accruals, HasQualityMetrics: true}
				}
			}
		}
		_ = rows.Close()
		return out
	}
	return out
}

func loadFilingDiffs(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]filingDiffRow {
	out := map[string]filingDiffRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	args := []any{strings.ToUpper(strings.TrimSpace(market))}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	queries := []struct {
		query string
		args  []any
	}{
		{"SELECT symbol, IFNULL(text_change_score,0), IFNULL(risk_tone_delta,0) FROM research_filing_diff WHERE market=? AND symbol IN (" + inPlaceholders(len(symbols)) + ") ORDER BY filed_date DESC, period_end DESC", args},
	}
	queries = append(queries, struct {
		query string
		args  []any
	}{"SELECT symbol, IFNULL(text_change_score,0), IFNULL(risk_tone_delta,0) FROM research_filing_diff WHERE symbol IN (" + inPlaceholders(len(symbols)) + ") ORDER BY filed_date DESC, period_end DESC", args[1:]})
	for _, item := range queries {
		rows, err := db.QueryContext(ctx, item.query, item.args...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var sym string
			var row filingDiffRow
			if rows.Scan(&sym, &row.TextChangeScore, &row.RiskToneDelta) == nil {
				if _, ok := out[sym]; !ok {
					out[sym] = row
				}
			}
		}
		_ = rows.Close()
		return out
	}
	return out
}

func inPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func loadSymbolIndustries(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]string {
	out := map[string]string{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	args := make([]any, 0, len(symbols)+1)
	args = append(args, strings.ToUpper(strings.TrimSpace(market)))
	for _, s := range symbols {
		args = append(args, s)
	}
	rows, err := db.QueryContext(ctx, `
SELECT symbol, IFNULL(industry, '')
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

type snapshotMetaMaps struct {
	Industries   map[string]string
	MarketCaps   map[string]float64
	HeatScores   map[string]float64
	SectorAvgChg map[string]float64
	SectorAvgHt  map[string]float64
}

func loadSnapshotMeta(ctx context.Context, db *sql.DB, market string, symbols []string) snapshotMetaMaps {
	res := snapshotMetaMaps{
		Industries:   map[string]string{},
		MarketCaps:   map[string]float64{},
		HeatScores:   map[string]float64{},
		SectorAvgChg: map[string]float64{},
		SectorAvgHt:  map[string]float64{},
	}
	if db == nil {
		return res
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	var latestDate sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT MAX(trade_date) FROM market_heat_snapshot WHERE market = ?`, mkt).Scan(&latestDate); err != nil || !latestDate.Valid || latestDate.String == "" {
		return res
	}
	symSet := make(map[string]bool, len(symbols))
	for _, s := range symbols {
		symSet[s] = true
	}
	rows, err := db.QueryContext(ctx, `
SELECT symbol, IFNULL(industry,''), IFNULL(market_cap, 0), IFNULL(heat_score, 0), IFNULL(change_pct, 0)
FROM market_heat_snapshot
WHERE market = ? AND trade_date = ?`, mkt, latestDate.String)
	if err != nil {
		return res
	}
	defer rows.Close()

	type secAcc struct {
		chgSum  float64
		heatSum float64
		cnt     int
	}
	secs := map[string]*secAcc{}
	for rows.Next() {
		var sym, ind string
		var mcap, heat, chg float64
		if rows.Scan(&sym, &ind, &mcap, &heat, &chg) != nil {
			continue
		}
		ind = strings.TrimSpace(ind)
		if ind != "" {
			acc := secs[ind]
			if acc == nil {
				acc = &secAcc{}
				secs[ind] = acc
			}
			acc.chgSum += chg
			acc.heatSum += heat
			acc.cnt++
		}
		if len(symSet) == 0 || symSet[sym] {
			if ind != "" {
				res.Industries[sym] = ind
			}
			if mcap > 0 {
				res.MarketCaps[sym] = mcap
			}
			res.HeatScores[sym] = heat
		}
	}
	for ind, acc := range secs {
		if acc.cnt > 0 {
			res.SectorAvgChg[ind] = acc.chgSum / float64(acc.cnt)
			res.SectorAvgHt[ind] = acc.heatSum / float64(acc.cnt)
		}
	}
	return res
}

func loadResearchFundamentals(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]researchRatingRow {
	out := map[string]researchRatingRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	market = strings.ToUpper(strings.TrimSpace(market))
	args := []any{market}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	query := "SELECT symbol, total_score, IFNULL(score_valuation,0), IFNULL(score_growth,0), IFNULL(score_financial,0), IFNULL(score_moat,0), IFNULL(target_upside,0), IFNULL(market_cap_b,0) FROM research_company_rating WHERE market = ? AND symbol IN (" + inPlaceholders(len(symbols)) + ") AND total_score IS NOT NULL ORDER BY id DESC"
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil && market == "US" && isMissingMarketColumn(err) {
		rows, err = db.QueryContext(ctx, strings.Replace(query, "market = ? AND ", "", 1), args[1:]...)
	}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var total, val, growth, financial, moat, upside, cap float64
		if rows.Scan(&sym, &total, &val, &growth, &financial, &moat, &upside, &cap) != nil {
			continue
		}
		if _, exists := out[sym]; !exists {
			out[sym] = researchRatingFromScores(total, val, growth, financial, moat, upside, cap)
		}
	}
	return out
}

func researchRatingFromScores(total, valuation, growth, financial, moat, upside, marketCapB float64) researchRatingRow {
	var quality float64
	if financial > 0 && moat > 0 {
		quality = (financial + moat) / 2.0
	} else if financial > 0 {
		quality = financial
	} else {
		quality = moat
	}
	return researchRatingRow{TotalScore: total, Valuation: normalizeResearchSubscore(valuation), Growth: normalizeResearchSubscore(growth), Quality: normalizeResearchSubscore(quality), Upside: upside, MarketCapB: marketCapB}
}

// loadResearchFundamentalHistory keeps versioned ratings market-scoped. The
// legacy current-rating table has no market key, so it is only safe for US.
func loadResearchFundamentalHistory(ctx context.Context, db *sql.DB, market string, symbols []string) map[string][]datedResearchRating {
	out := map[string][]datedResearchRating{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	args := make([]any, 0, len(symbols)+1)
	args = append(args, mkt)
	for _, sym := range symbols {
		args = append(args, sym)
	}
	versionQuery := `
SELECT symbol, DATE_FORMAT(create_time, '%Y-%m-%d'), total_score,
       IFNULL(score_valuation, 0), IFNULL(score_growth, 0),
       IFNULL(score_financial, 0), IFNULL(score_moat, 0)
FROM research_company_rating_version
WHERE market = ? AND symbol IN (` + inPlaceholders(len(symbols)) + `)
  AND total_score IS NOT NULL
ORDER BY create_time ASC, id ASC`
	rows, err := db.QueryContext(ctx, versionQuery, args...)
	if err != nil && strings.EqualFold(mkt, "US") && isMissingMarketColumn(err) {
		legacyArgs := make([]any, 0, len(symbols))
		for _, sym := range symbols {
			legacyArgs = append(legacyArgs, sym)
		}
		rows, err = db.QueryContext(ctx, `
SELECT symbol, DATE_FORMAT(create_time, '%Y-%m-%d'), total_score,
       IFNULL(score_valuation, 0), IFNULL(score_growth, 0),
       IFNULL(score_financial, 0), IFNULL(score_moat, 0)
FROM research_company_rating_version
WHERE symbol IN (`+inPlaceholders(len(symbols))+`) AND total_score IS NOT NULL
ORDER BY create_time ASC, id ASC`, legacyArgs...)
	}
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var sym string
			var effDate sql.NullString
			var total, valuation, growth, financial, moat float64
			if rows.Scan(&sym, &effDate, &total, &valuation, &growth, &financial, &moat) != nil || !effDate.Valid || strings.TrimSpace(effDate.String) == "" {
				continue
			}
			out[sym] = append(out[sym], datedResearchRating{
				EffDate: effDate.String,
				Rating:  researchRatingFromScores(total, valuation, growth, financial, moat, 0, 0),
			})
		}
	}

	if !strings.EqualFold(mkt, "US") {
		return out
	}
	versionSymbols := make(map[string]bool, len(out))
	for sym := range out {
		versionSymbols[sym] = true
	}
	legacyArgs := make([]any, 0, len(symbols))
	for _, sym := range symbols {
		legacyArgs = append(legacyArgs, sym)
	}
	legacyRows, legacyErr := db.QueryContext(ctx, `
SELECT symbol, COALESCE(DATE_FORMAT(analyzed_at, '%Y-%m-%d'), DATE_FORMAT(create_time, '%Y-%m-%d')),
       total_score, IFNULL(score_valuation, 0), IFNULL(score_growth, 0),
       IFNULL(score_financial, 0), IFNULL(score_moat, 0), IFNULL(target_upside, 0), IFNULL(market_cap_b, 0)
FROM research_company_rating
WHERE symbol IN (`+inPlaceholders(len(symbols))+`) AND total_score IS NOT NULL
ORDER BY symbol ASC, COALESCE(analyzed_at, create_time) ASC, id ASC`, legacyArgs...)
	if legacyErr == nil {
		defer legacyRows.Close()
		for legacyRows.Next() {
			var sym string
			var effDate sql.NullString
			var total, valuation, growth, financial, moat, upside, marketCapB float64
			if legacyRows.Scan(&sym, &effDate, &total, &valuation, &growth, &financial, &moat, &upside, &marketCapB) != nil || !effDate.Valid || strings.TrimSpace(effDate.String) == "" {
				continue
			}
			if !versionSymbols[sym] {
				out[sym] = append(out[sym], datedResearchRating{
					EffDate: effDate.String,
					Rating:  researchRatingFromScores(total, valuation, growth, financial, moat, upside, marketCapB),
				})
			}
		}
	}
	return out
}

func isMissingMarketColumn(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown column") && strings.Contains(msg, "market")
}

func loadMarketCapHistory(ctx context.Context, db *sql.DB, market string, dates, symbols []string) [][]float64 {
	out := nanMatrix(len(dates), len(symbols))
	if db == nil || len(dates) == 0 || len(symbols) == 0 {
		return out
	}
	args := []any{strings.ToUpper(strings.TrimSpace(market)), dates[0], dates[len(dates)-1]}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	query := `SELECT trade_date, symbol, IFNULL(market_cap, 0) FROM market_heat_snapshot
WHERE market = ? AND trade_date >= ? AND trade_date <= ? AND symbol IN (` + inPlaceholders(len(symbols)) + `)
ORDER BY trade_date ASC, symbol ASC`
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	dateSet, symbolIndex := map[string]bool{}, map[string]int{}
	for _, d := range dates {
		dateSet[d] = true
	}
	for j, sym := range symbols {
		symbolIndex[sym] = j
	}
	events := map[string]map[int]float64{}
	for rows.Next() {
		var dt, sym string
		var cap float64
		if rows.Scan(&dt, &sym, &cap) == nil && dateSet[dt] {
			if j, ok := symbolIndex[sym]; ok {
				if events[dt] == nil {
					events[dt] = map[int]float64{}
				}
				events[dt][j] = cap
			}
		}
	}
	latest := make([]float64, len(symbols))
	for i, dt := range dates {
		for j, cap := range events[dt] {
			latest[j] = cap
		}
		for j, cap := range latest {
			if cap > 0 {
				out[i][j] = cap
			}
		}
	}
	return out
}

func loadSectorHeatHistory(ctx context.Context, db *sql.DB, market string, dates []string) map[string]map[string]sectorHeatRow {
	out := map[string]map[string]sectorHeatRow{}
	if db == nil || len(dates) == 0 {
		return out
	}
	rows, err := db.QueryContext(ctx, `
SELECT trade_date, IFNULL(industry, ''), AVG(IFNULL(change_pct, 0)), AVG(IFNULL(heat_score, 0))
FROM market_heat_snapshot
WHERE market = ? AND trade_date >= ? AND trade_date <= ?
GROUP BY trade_date, industry`, strings.ToUpper(strings.TrimSpace(market)), dates[0], dates[len(dates)-1])
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var date, industry string
		var value sectorHeatRow
		if rows.Scan(&date, &industry, &value.ChangePct, &value.HeatScore) != nil {
			continue
		}
		if out[date] == nil {
			out[date] = map[string]sectorHeatRow{}
		}
		out[date][strings.TrimSpace(industry)] = value
	}
	return out
}

// Sentiment schemas are upgraded independently; retain available channels on old databases.
func loadSentimentInputs(ctx context.Context, db *sql.DB, market string, symbols []string, history bool) map[string][]sentSnapshotRow {
	out := map[string][]sentSnapshotRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	args := []any{strings.ToUpper(strings.TrimSpace(market))}
	for _, sym := range symbols {
		args = append(args, sym)
	}
	window, order := "7", "DESC"
	if history {
		window, order = "300", "ASC"
	}
	fields := []string{
		"IFNULL(score,0), IFNULL(ts_zscore,0), IFNULL(cs_rank,0), IFNULL(divergence,0), IFNULL(absa_score,0), IFNULL(propagated_score,0), IFNULL(absa_surprise,0), IFNULL(absa_novelty,0), IFNULL(high_risk_count,0), IFNULL(sent_mom,0), IFNULL(disagreement,0)",
		"IFNULL(score,0), IFNULL(ts_zscore,0), IFNULL(cs_rank,0), IFNULL(divergence,0), IFNULL(absa_score,0), IFNULL(propagated_score,0), IFNULL(absa_surprise,0), IFNULL(absa_novelty,0), IFNULL(high_risk_count,0)",
		"IFNULL(score,0), IFNULL(ts_zscore,0), IFNULL(cs_rank,0), IFNULL(divergence,0), IFNULL(absa_score,0), IFNULL(propagated_score,0)",
		"IFNULL(score,0)",
	}
	for level, columns := range fields {
		rows, err := db.QueryContext(ctx, "SELECT symbol, DATE_FORMAT(as_of,'%Y-%m-%d'), "+columns+" FROM algo_symbol_sentiment WHERE market = ? AND as_of >= DATE_SUB(CURDATE(), INTERVAL "+window+" DAY) AND as_of <= NOW() AND symbol IN ("+inPlaceholders(len(symbols))+") ORDER BY as_of "+order, args...)
		if err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "unknown column") {
				return out
			}
			continue
		}
		loaded := 0
		for rows.Next() {
			var sym string
			var r sentSnapshotRow
			dest := []any{&sym, &r.AsOf, &r.Score}
			if level == 0 {
				dest = append(dest, &r.TSZScore, &r.CSRank, &r.Divergence, &r.ABSAScore, &r.Propagated, &r.ABSASurprise, &r.ABSANovelty, &r.HighRiskCount, &r.SentMom, &r.Disagreement)
			} else if level < 3 {
				dest = append(dest, &r.TSZScore, &r.CSRank, &r.Divergence, &r.ABSAScore, &r.Propagated)
			}
			if level == 1 {
				dest = append(dest, &r.ABSASurprise, &r.ABSANovelty, &r.HighRiskCount)
			}
			if rows.Scan(dest...) == nil {
				out[sym] = append(out[sym], r)
				loaded++
			}
		}
		rows.Close()
		if loaded > 0 || level == len(fields)-1 {
			return out
		}
	}
	return out
}

func loadLatestSentimentInputs(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]sentSnapshotRow {
	out := map[string]sentSnapshotRow{}
	for sym, rows := range loadSentimentInputs(ctx, db, market, symbols, false) {
		if len(rows) > 0 {
			out[sym] = rows[0]
		}
	}
	return out
}

func loadSentimentSeriesForQC(ctx context.Context, db *sql.DB, market string, symbols []string) map[string][]sentSnapshotRow {
	return loadSentimentInputs(ctx, db, market, symbols, true)
}

func normalizeResearchSubscore(value float64) float64 {
	return math.Max(0, math.Min(100, value*100/30))
}

func crossSectionRegime(inputs []quantfactor.CrossSectionInput) quantfactor.RegimeState {
	var advanced, total float64
	for _, row := range inputs {
		total++
		if row.Components.Momentum > 0 {
			advanced++
		}
	}
	breadth := 0.0
	if total > 0 {
		breadth = advanced / total
	}
	return quantfactor.DetectRegime(quantfactor.RegimeInput{BreadthRatio: breadth, HasBreadth: total > 0})
}

func loadHeatAnomalyLatest(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]heatAnomalyRow {
	out := map[string]heatAnomalyRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	args := make([]any, 0, len(symbols)+1)
	args = append(args, mkt)
	for _, s := range symbols {
		args = append(args, s)
	}
	columns := []string{
		"IFNULL(score,0), IFNULL(turnover_z,0), IFNULL(change_pct,0), IFNULL(anomaly_type,''), IFNULL(clv,0), IFNULL(chip_z,0), IFNULL(news_resonance,0)",
		"IFNULL(score,0), IFNULL(turnover_z,0), IFNULL(change_pct,0)",
	}
	var rows *sql.Rows
	var err error
	for _, cols := range columns {
		rows, err = db.QueryContext(ctx, `
SELECT symbol, `+cols+`
FROM algo_heat_anomaly
WHERE market = ? AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 5 DAY) AND trade_date <= CURDATE() AND symbol IN (`+inPlaceholders(len(symbols))+`)
ORDER BY trade_date DESC`, args...)
		if err == nil {
			break
		}
	}
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var r heatAnomalyRow
		dest := []any{&sym, &r.Score, &r.TurnoverZ, &r.ChangePct}
		rowColumns, _ := rows.Columns()
		if len(rowColumns) == 8 {
			dest = append(dest, &r.AnomalyType, &r.CLV, &r.ChipZ, &r.NewsResonance)
		}
		if rows.Scan(dest...) == nil {
			if _, ok := out[sym]; !ok {
				out[sym] = r
			}
		}
	}
	return out
}

func loadHeatAnomalySeries(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]map[string]heatAnomalyRow {
	out := map[string]map[string]heatAnomalyRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	args := make([]any, 0, len(symbols)+1)
	args = append(args, mkt)
	for _, s := range symbols {
		args = append(args, s)
	}
	rows, err := db.QueryContext(ctx, `
SELECT symbol, trade_date, IFNULL(score, 0), IFNULL(turnover_z, 0), IFNULL(change_pct, 0)
FROM algo_heat_anomaly
WHERE market = ? AND trade_date >= DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 300 DAY), '%Y-%m-%d')
  AND symbol IN (`+inPlaceholders(len(symbols))+`)`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym, td string
		var r heatAnomalyRow
		if rows.Scan(&sym, &td, &r.Score, &r.TurnoverZ, &r.ChangePct) == nil {
			if out[sym] == nil {
				out[sym] = map[string]heatAnomalyRow{}
			}
			out[sym][td] = r
		}
	}
	return out
}

func nanMatrix(rows, cols int) [][]float64 {
	out := make([][]float64, rows)
	for i := range out {
		row := make([]float64, cols)
		for j := range row {
			row[j] = math.NaN()
		}
		out[i] = row
	}
	return out
}

func sentimentIsFresh(asOf, tradeDate string) bool {
	last, err := time.Parse("2006-01-02", asOf)
	if err != nil {
		return false
	}
	current, err := time.Parse("2006-01-02", tradeDate)
	if err != nil || current.Before(last) {
		return false
	}
	return current.Sub(last) <= 7*24*time.Hour
}

func enrichQCPanel(ctx context.Context, db *sql.DB, market string, p *factorqc.Panel) {
	if db == nil || p == nil || len(p.Symbols) == 0 || len(p.Dates) == 0 {
		return
	}
	nD, nS := len(p.Dates), len(p.Symbols)
	inds := loadSymbolIndustries(ctx, db, market, p.Symbols)
	snap := loadSnapshotMeta(ctx, db, market, p.Symbols)
	fundamentalHistory := loadResearchFundamentalHistory(ctx, db, market, p.Symbols)
	sentSeries := loadSentimentSeriesForQC(ctx, db, market, p.Symbols)
	anomSeries := loadHeatAnomalySeries(ctx, db, market, p.Symbols)
	sectorHistory := loadSectorHeatHistory(ctx, db, market, p.Dates)

	p.Industry = make([]string, nS)
	p.MarketCaps = loadMarketCapHistory(ctx, db, market, p.Dates, p.Symbols)
	p.ActiveMask = LoadUniverseActiveMask(ctx, db, market, p.Dates, p.Symbols)
	fundM := nanMatrix(nD, nS)
	sentM := nanMatrix(nD, nS)
	flowM := nanMatrix(nD, nS)
	multiM := make([][]quantfactor.MultiSourceInputs, nD)
	for i := range multiM {
		multiM[i] = make([]quantfactor.MultiSourceInputs, nS)
	}
	for j, sym := range p.Symbols {
		ind := inds[sym]
		if ind == "" {
			ind = snap.Industries[sym]
		}
		p.Industry[j] = ind
	}
	type sectorChangeAccumulator struct {
		sum   float64
		count int
	}
	panelSectorChanges := make(map[string]map[string]sectorChangeAccumulator, nD)
	for _, dt := range p.Dates {
		for j, sym := range p.Symbols {
			ar, ok := anomSeries[sym][dt]
			ind := p.Industry[j]
			if !ok || ind == "" {
				continue
			}
			if panelSectorChanges[dt] == nil {
				panelSectorChanges[dt] = map[string]sectorChangeAccumulator{}
			}
			acc := panelSectorChanges[dt][ind]
			acc.sum += ar.ChangePct
			acc.count++
			panelSectorChanges[dt][ind] = acc
		}
	}
	for j, sym := range p.Symbols {
		ind := inds[sym]
		if ind == "" {
			ind = snap.Industries[sym]
		}
		p.Industry[j] = ind
		// Point-in-time causal fundamental & sentiment / flow alignment per date row.
		fHist := fundamentalHistory[sym]
		fCursor := 0
		var currentFundamental *researchRatingRow
		sHist := sentSeries[sym]
		sCursor := 0
		var lastSent *sentSnapshotRow
		aByDate := anomSeries[sym]

		for i, dt := range p.Dates {
			for fCursor < len(fHist) && fHist[fCursor].EffDate <= dt {
				cur := fHist[fCursor].Rating
				currentFundamental = &cur
				fCursor++
			}
			if currentFundamental != nil {
				multiM[i][j].HasFundamental = true
				multiM[i][j].RatingScore = currentFundamental.TotalScore
				multiM[i][j].ValuationScore = currentFundamental.Valuation
				multiM[i][j].GrowthScore = currentFundamental.Growth
				multiM[i][j].QualityScore = currentFundamental.Quality
				multiM[i][j].TargetUpside = currentFundamental.Upside
				fundVal, _, _ := quantfactor.ComputeMultiSourceFamilies(quantfactor.MultiSourceInputs{
					HasFundamental: true,
					RatingScore:    currentFundamental.TotalScore,
					ValuationScore: currentFundamental.Valuation,
					GrowthScore:    currentFundamental.Growth,
					QualityScore:   currentFundamental.Quality,
					TargetUpside:   currentFundamental.Upside,
				})
				if fundVal != nil {
					fundM[i][j] = *fundVal
				}
			}
			for sCursor < len(sHist) && sHist[sCursor].AsOf < dt {
				cur := sHist[sCursor]
				lastSent = &cur
				sCursor++
			}
			if lastSent != nil && sentimentIsFresh(lastSent.AsOf, dt) {
				multiM[i][j].HasSentiment = true
				multiM[i][j].SentimentScore = lastSent.Score
				multiM[i][j].ABSAScore = lastSent.ABSAScore
				multiM[i][j].TSZScore = lastSent.TSZScore
				multiM[i][j].CSRank = lastSent.CSRank
				multiM[i][j].Divergence = lastSent.Divergence
				multiM[i][j].PropagatedScore = lastSent.Propagated
				multiM[i][j].ABSASurprise = lastSent.ABSASurprise
				multiM[i][j].ABSANovelty = lastSent.ABSANovelty
				multiM[i][j].HighRiskCount = lastSent.HighRiskCount
				_, sv, _ := quantfactor.ComputeMultiSourceFamilies(quantfactor.MultiSourceInputs{
					HasSentiment:    true,
					SentimentScore:  lastSent.Score,
					ABSAScore:       lastSent.ABSAScore,
					TSZScore:        lastSent.TSZScore,
					CSRank:          lastSent.CSRank,
					Divergence:      lastSent.Divergence,
					PropagatedScore: lastSent.Propagated,
					ABSASurprise:    lastSent.ABSASurprise, ABSANovelty: lastSent.ABSANovelty, HighRiskCount: lastSent.HighRiskCount,
				})
				if sv != nil {
					sentM[i][j] = *sv
				}
			}
			if ar, ok := aByDate[dt]; ok {
				multiM[i][j].HasSectorFlow = true
				multiM[i][j].AnomalyScore = ar.Score
				multiM[i][j].TurnoverZ = ar.TurnoverZ
				secChg := ar.ChangePct
				secHeat := 50.0
				if ind != "" {
					if historical, okHistorical := sectorHistory[dt][ind]; okHistorical {
						secChg = historical.ChangePct
						secHeat = historical.HeatScore
					} else if fallback, okFallback := panelSectorChanges[dt][ind]; okFallback && fallback.count > 0 {
						secChg = fallback.sum / float64(fallback.count)
					}
				}
				_, _, fv := quantfactor.ComputeMultiSourceFamilies(quantfactor.MultiSourceInputs{
					HasSectorFlow:   true,
					SectorChangePct: secChg,
					SectorHeatScore: secHeat,
					AnomalyScore:    ar.Score,
					TurnoverZ:       ar.TurnoverZ,
				})
				if fv != nil {
					flowM[i][j] = *fv
				}
			}
		}
	}
	p.Fundamental = fundM
	p.Sentiment = sentM
	p.SectorFlow = flowM
	p.MultiSources = multiM
}
