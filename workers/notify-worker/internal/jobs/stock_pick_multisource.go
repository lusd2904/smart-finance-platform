package jobs

import (
	"context"
	"database/sql"
	"strings"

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

func (s *Service) loadPickResearchRatings(ctx context.Context, symbols []string) map[string]pickResearchRow {
	out := map[string]pickResearchRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	args := make([]any, 0, len(symbols))
	for _, sym := range symbols {
		args = append(args, sym)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, total_score, IFNULL(score_valuation,0), IFNULL(score_growth,0),
       IFNULL(score_financial,0), IFNULL(score_moat,0), IFNULL(target_upside,0), IFNULL(market_cap_b,0)
FROM research_company_rating
WHERE symbol IN (`+inPlaceholders(len(symbols))+`) AND total_score IS NOT NULL
ORDER BY id DESC`, args...)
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
	return out
}

func (s *Service) loadPickExtendedSentiment(ctx context.Context, mkt string, symbols []string, tradeDate string) map[string]pickExtSentRow {
	out := map[string]pickExtSentRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	var args []any
	where := "market = ?"
	args = append(args, mkt)
	if tradeDate != "" {
		if strings.EqualFold(mkt, "US") {
			where += " AND as_of <= ?"
		} else {
			where += " AND as_of < ?"
		}
		args = append(args, tradeDate)
	}
	args = append(args, make([]any, 0, len(symbols))...)
	for _, sym := range symbols {
		args = append(args, sym)
	}
	ph := inPlaceholders(len(symbols))
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, IFNULL(score,0), IFNULL(ts_zscore,0), IFNULL(cs_rank,0),
       IFNULL(divergence,0), IFNULL(absa_score,0), IFNULL(propagated_score,0)
FROM algo_symbol_sentiment
WHERE `+where+` AND symbol IN (`+ph+`)
ORDER BY as_of DESC`, args...)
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

func (s *Service) loadPickHeatAnomalies(ctx context.Context, mkt string, symbols []string) map[string]pickHeatAnomRow {
	out := map[string]pickHeatAnomRow{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out
	}
	args := make([]any, 0, len(symbols)+1)
	args = append(args, mkt)
	for _, sym := range symbols {
		args = append(args, sym)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, IFNULL(score,0), IFNULL(turnover_z,0)
FROM algo_heat_anomaly
WHERE market = ? AND symbol IN (`+inPlaceholders(len(symbols))+`)
ORDER BY trade_date DESC`, args...)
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
