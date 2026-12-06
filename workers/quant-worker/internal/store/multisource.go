package store

import (
	"context"
	"database/sql"
	"math"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/factorqc"
)

type researchRatingRow struct {
	TotalScore float64
	Valuation  float64
	Growth     float64
	Quality    float64
	Upside     float64
	MarketCapB float64
}

type sentSnapshotRow struct {
	AsOf       string
	Score      float64
	TSZScore   float64
	CSRank     float64
	Divergence float64
	ABSAScore  float64
	Propagated float64
}

type heatAnomalyRow struct {
	Score     float64
	TurnoverZ float64
	ChangePct float64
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

func loadResearchFundamentals(ctx context.Context, db *sql.DB, symbols []string) map[string]researchRatingRow {
	out := map[string]researchRatingRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	args := make([]any, 0, len(symbols))
	for _, s := range symbols {
		args = append(args, s)
	}
	rows, err := db.QueryContext(ctx, `
SELECT symbol, total_score, IFNULL(score_valuation, 0), IFNULL(score_growth, 0),
       IFNULL(score_financial, 0), IFNULL(score_moat, 0), IFNULL(target_upside, 0), IFNULL(market_cap_b, 0)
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
		var qual float64
		if fin > 0 && moat > 0 {
			qual = (fin + moat) / 2.0
		} else if fin > 0 {
			qual = fin
		} else {
			qual = moat
		}
		out[sym] = researchRatingRow{
			TotalScore: tot,
			Valuation:  val,
			Growth:     gro,
			Quality:    qual,
			Upside:     upside,
			MarketCapB: mcapB,
		}
	}
	return out
}

func loadLatestSentimentInputs(ctx context.Context, db *sql.DB, market string, symbols []string) map[string]sentSnapshotRow {
	out := map[string]sentSnapshotRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	args := make([]any, 0, len(symbols)+1)
	args = append(args, mkt)
	for _, s := range symbols {
		args = append(args, s)
	}
	ph := inPlaceholders(len(symbols))
	rows, err := db.QueryContext(ctx, `
SELECT symbol, DATE_FORMAT(as_of,'%Y-%m-%d'), IFNULL(score, 0),
       IFNULL(ts_zscore, 0), IFNULL(cs_rank, 0), IFNULL(divergence, 0),
       IFNULL(absa_score, 0), IFNULL(propagated_score, 0)
FROM algo_symbol_sentiment
WHERE market = ? AND symbol IN (`+ph+`)
ORDER BY as_of DESC`, args...)
	if err != nil {
		// Pre-P4 schema fallback
		rows2, err2 := db.QueryContext(ctx, `
SELECT symbol, DATE_FORMAT(as_of,'%Y-%m-%d'), IFNULL(score, 0)
FROM algo_symbol_sentiment
WHERE market = ? AND symbol IN (`+ph+`)
ORDER BY as_of DESC`, args...)
		if err2 != nil {
			return out
		}
		defer rows2.Close()
		for rows2.Next() {
			var sym, dt string
			var sc float64
			if rows2.Scan(&sym, &dt, &sc) == nil {
				if _, ok := out[sym]; !ok {
					out[sym] = sentSnapshotRow{AsOf: dt, Score: sc}
				}
			}
		}
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym, dt string
		var r sentSnapshotRow
		if rows.Scan(&sym, &dt, &r.Score, &r.TSZScore, &r.CSRank, &r.Divergence, &r.ABSAScore, &r.Propagated) == nil {
			if _, ok := out[sym]; !ok {
				r.AsOf = dt
				out[sym] = r
			}
		}
	}
	return out
}

func loadSentimentSeriesForQC(ctx context.Context, db *sql.DB, market string, symbols []string) map[string][]sentSnapshotRow {
	out := map[string][]sentSnapshotRow{}
	if db == nil || len(symbols) == 0 {
		return out
	}
	args := make([]any, 0, len(symbols)+1)
	args = append(args, strings.ToUpper(strings.TrimSpace(market)))
	for _, s := range symbols {
		args = append(args, s)
	}
	rows, err := db.QueryContext(ctx, `
SELECT symbol, DATE_FORMAT(as_of,'%Y-%m-%d'), IFNULL(score, 0),
       IFNULL(ts_zscore, 0), IFNULL(cs_rank, 0), IFNULL(divergence, 0),
       IFNULL(absa_score, 0), IFNULL(propagated_score, 0)
FROM algo_symbol_sentiment
WHERE market = ? AND as_of >= DATE_SUB(CURDATE(), INTERVAL 300 DAY)
  AND symbol IN (`+inPlaceholders(len(symbols))+`)
ORDER BY as_of ASC`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var r sentSnapshotRow
		if rows.Scan(&sym, &r.AsOf, &r.Score, &r.TSZScore, &r.CSRank, &r.Divergence, &r.ABSAScore, &r.Propagated) == nil {
			out[sym] = append(out[sym], r)
		}
	}
	return out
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
	rows, err := db.QueryContext(ctx, `
SELECT symbol, IFNULL(score, 0), IFNULL(turnover_z, 0), IFNULL(change_pct, 0)
FROM algo_heat_anomaly
WHERE market = ? AND symbol IN (`+inPlaceholders(len(symbols))+`)
ORDER BY trade_date DESC`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var r heatAnomalyRow
		if rows.Scan(&sym, &r.Score, &r.TurnoverZ, &r.ChangePct) == nil {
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

func enrichQCPanel(ctx context.Context, db *sql.DB, market string, p *factorqc.Panel) {
	if db == nil || p == nil || len(p.Symbols) == 0 || len(p.Dates) == 0 {
		return
	}
	nD, nS := len(p.Dates), len(p.Symbols)
	inds := loadSymbolIndustries(ctx, db, market, p.Symbols)
	snap := loadSnapshotMeta(ctx, db, market, p.Symbols)
	research := loadResearchFundamentals(ctx, db, p.Symbols)
	sentSeries := loadSentimentSeriesForQC(ctx, db, market, p.Symbols)
	anomSeries := loadHeatAnomalySeries(ctx, db, market, p.Symbols)

	p.Industry = make([]string, nS)
	p.MarketCap = make([]float64, nS)
	fundM := nanMatrix(nD, nS)
	sentM := nanMatrix(nD, nS)
	flowM := nanMatrix(nD, nS)

	for j, sym := range p.Symbols {
		ind := inds[sym]
		if ind == "" {
			ind = snap.Industries[sym]
		}
		p.Industry[j] = ind
		mcap := snap.MarketCaps[sym]
		if mcap <= 0 {
			if rr, ok := research[sym]; ok && rr.MarketCapB > 0 {
				mcap = rr.MarketCapB * 1e9
			}
		}
		if mcap > 0 {
			p.MarketCap[j] = mcap
		} else {
			p.MarketCap[j] = math.NaN()
		}

		// Point-in-time causal fundamental & sentiment / flow alignment per date row.
		rr, hasRes := research[sym]
		var fundVal *float64
		if hasRes {
			fundVal, _, _ = quantfactor.ComputeMultiSourceFamilies(quantfactor.MultiSourceInputs{
				HasFundamental: true,
				RatingScore:    rr.TotalScore,
				ValuationScore: rr.Valuation,
				GrowthScore:    rr.Growth,
				QualityScore:   rr.Quality,
				TargetUpside:   rr.Upside,
			})
		}
		sHist := sentSeries[sym]
		sCursor := 0
		var lastSent *sentSnapshotRow
		aByDate := anomSeries[sym]

		for i, dt := range p.Dates {
			if fundVal != nil {
				fundM[i][j] = *fundVal
			}
			for sCursor < len(sHist) && sHist[sCursor].AsOf <= dt {
				cur := sHist[sCursor]
				lastSent = &cur
				sCursor++
			}
			if lastSent != nil {
				_, sv, _ := quantfactor.ComputeMultiSourceFamilies(quantfactor.MultiSourceInputs{
					HasSentiment:    true,
					SentimentScore:  lastSent.Score,
					ABSAScore:       lastSent.ABSAScore,
					TSZScore:        lastSent.TSZScore,
					CSRank:          lastSent.CSRank,
					Divergence:      lastSent.Divergence,
					PropagatedScore: lastSent.Propagated,
				})
				if sv != nil {
					sentM[i][j] = *sv
				}
			}
			if ar, ok := aByDate[dt]; ok {
				secChg := ar.ChangePct
				if ind != "" {
					if sc, okSec := snap.SectorAvgChg[ind]; okSec {
						secChg = sc
					}
				}
				_, _, fv := quantfactor.ComputeMultiSourceFamilies(quantfactor.MultiSourceInputs{
					HasSectorFlow:   true,
					SectorChangePct: secChg,
					SectorHeatScore: snap.SectorAvgHt[ind],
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
}
