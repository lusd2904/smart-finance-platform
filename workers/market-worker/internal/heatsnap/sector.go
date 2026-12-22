package heatsnap

import (
	"context"
	"database/sql"
	"sort"
	"strings"
)

type sectorDaily struct {
	name                                                             string
	stockCount, upCount, limitUp                                     int
	capWeighted, turnWeighted, median, turnover, share, breadth, hhi float64
	mainNetInflow                                                    float64
	consecInflowDays                                                 int
	rps5, rps20, rps60, accel, mainline                              float64
}

type sectorAgg struct {
	rows                                      []*Row
	turnover, capTotal, capChange, turnChange float64
	mainNetInflow                             float64
}

type sectorHistory struct {
	changes          []float64
	previousShare    float64
	hasPreviousShare bool
}

func buildSectorDailies(rows []*Row) []sectorDaily {
	groups := map[string]*sectorAgg{}
	marketTurnover := 0.0
	for _, row := range rows {
		if row.Turnover > 0 {
			marketTurnover += row.Turnover
		}
		if strings.TrimSpace(row.Industry) == "" || (row.Volume <= 0 && row.Turnover <= 0) {
			continue
		}
		group := groups[row.Industry]
		if group == nil {
			group = &sectorAgg{}
			groups[row.Industry] = group
		}
		group.rows = append(group.rows, row)
		group.turnover += row.Turnover
		group.turnChange += row.ChangePct * row.Turnover
		group.mainNetInflow += row.Turnover * clamp(row.ChangePct/5.0, -1, 1) * 0.25
		if row.MarketCap != nil && *row.MarketCap > 0 {
			group.capTotal += *row.MarketCap
			group.capChange += row.ChangePct * *row.MarketCap
		}
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]sectorDaily, 0, len(names))
	for _, name := range names {
		g := groups[name]
		if len(g.rows) < 2 {
			continue
		}
		d := sectorDaily{name: name, stockCount: len(g.rows), turnover: g.turnover, mainNetInflow: g.mainNetInflow}
		changes := make([]float64, 0, len(g.rows))
		sumSq := 0.0
		for _, row := range g.rows {
			changes = append(changes, row.ChangePct)
			if row.ChangePct > 0 {
				d.upCount++
			}
			if row.Limit == 1 {
				d.limitUp++
			}
			if g.turnover > 0 {
				share := row.Turnover / g.turnover
				sumSq += share * share
			}
		}
		sort.Float64s(changes)
		mid := len(changes) / 2
		d.median = changes[mid]
		if len(changes)%2 == 0 {
			d.median = (changes[mid-1] + changes[mid]) / 2
		}
		if g.capTotal > 0 {
			d.capWeighted = g.capChange / g.capTotal
		}
		if g.turnover > 0 {
			d.turnWeighted = g.turnChange / g.turnover
			d.hhi = sumSq
		}
		d.breadth = float64(d.upCount) / float64(d.stockCount)
		if marketTurnover > 0 {
			d.share = g.turnover / marketTurnover
		}
		out = append(out, d)
	}
	return out
}

func percentileRanks(values []float64) []float64 {
	out := make([]float64, len(values))
	if len(values) < 2 {
		if len(values) == 1 {
			out[0] = 50
		}
		return out
	}
	for i, v := range values {
		less, equal := 0, 0
		for _, x := range values {
			if x < v {
				less++
			} else if x == v {
				equal++
			}
		}
		out[i] = (float64(less) + float64(equal-1)/2) / float64(len(values)-1) * 100
	}
	return out
}

func sectorRPS(changes []float64, window int) float64 {
	if len(changes) == 0 {
		return 50
	}
	if len(changes) > window {
		changes = changes[:window]
	}
	value := 1.0
	for _, change := range changes {
		value *= 1 + change/100
	}
	return (value - 1) * 100
}

func loadSectorHistory(ctx context.Context, db *sql.DB, market, before string) map[string]sectorHistory {
	out := map[string]sectorHistory{}
	rows, err := db.QueryContext(ctx, `SELECT sector_name,turn_weighted_chg,turnover_share FROM market_sector_daily WHERE market=? AND sector_type='industry' AND trade_date<? ORDER BY trade_date DESC LIMIT 20000`, market, before)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var chg, share sql.NullFloat64
		if rows.Scan(&name, &chg, &share) == nil {
			h := out[name]
			if chg.Valid {
				h.changes = append(h.changes, chg.Float64)
			}
			if !h.hasPreviousShare && share.Valid {
				h.previousShare = share.Float64
				h.hasPreviousShare = true
			}
			out[name] = h
		}
	}
	return out
}

func enrichSectorDailies(ctx context.Context, db *sql.DB, market, date string, rows []*Row) []sectorDaily {
	dailies := buildSectorDailies(rows)
	history := loadSectorHistory(ctx, db, market, date)
	r5, r20, r60, accel, shareDelta := make([]float64, len(dailies)), make([]float64, len(dailies)), make([]float64, len(dailies)), make([]float64, len(dailies)), make([]float64, len(dailies))
	for i := range dailies {
		old := history[dailies[i].name]
		dailies[i].consecInflowDays = sectorConsecutiveInflow(ctx, db, market, date, dailies[i].name, dailies[i].mainNetInflow)
		changes := append([]float64{dailies[i].turnWeighted}, old.changes...)
		r5[i] = sectorRPS(changes, 5)
		r20[i] = sectorRPS(changes, 20)
		r60[i] = sectorRPS(changes, 60)
		accel[i] = ema(changes, 3) - ema(changes, 10)
		shareDelta[i] = dailies[i].share
		if old.hasPreviousShare {
			shareDelta[i] -= old.previousShare
		}
	}
	p5, p20, p60, pa, pd := percentileRanks(r5), percentileRanks(r20), percentileRanks(r60), percentileRanks(accel), percentileRanks(shareDelta)
	for i := range dailies {
		dailies[i].rps5 = p5[i]
		dailies[i].rps20 = p20[i]
		dailies[i].rps60 = p60[i]
		dailies[i].accel = accel[i]
		dailies[i].mainline = sectorMainlineScore(p20[i], pa[i], dailies[i].breadth, pd[i], dailies[i].hhi)
	}
	return dailies
}

func sectorMainNetInflow(rows []*Row, name string) float64 {
	total := 0.0
	for _, row := range rows {
		if row.Industry == name && row.Turnover > 0 {
			total += row.Turnover * clamp(row.ChangePct/5.0, -1, 1) * 0.25
		}
	}
	return total
}

func sectorConsecutiveInflow(ctx context.Context, db *sql.DB, market, date, name string, inflow float64) int {
	var priorFlow sql.NullFloat64
	var priorDays sql.NullInt64
	err := db.QueryRowContext(ctx, `SELECT main_net_inflow,consec_inflow_days FROM market_sector_daily WHERE market=? AND sector_type='industry' AND sector_name=? AND trade_date<? ORDER BY trade_date DESC LIMIT 1`, market, name, date).Scan(&priorFlow, &priorDays)
	return nextSectorInflowStreak(inflow, priorFlow, priorDays, err == nil)
}

func nextSectorInflowStreak(inflow float64, priorFlow sql.NullFloat64, priorDays sql.NullInt64, hasPrior bool) int {
	if inflow <= 0 {
		return 0
	}
	if !hasPrior || !priorFlow.Valid || priorFlow.Float64 <= 0 || !priorDays.Valid {
		return 1
	}
	return int(priorDays.Int64) + 1
}

func sectorMainlineScore(rps20, accelRank, breadth, shareDeltaRank, hhi float64) float64 {
	penalty := 0.0
	if hhi > 0.35 && breadth < 0.5 {
		penalty = 15
	}
	return 0.35*rps20 + 0.25*accelRank + 0.20*100*breadth + 0.20*shareDeltaRank - penalty
}

func ema(values []float64, period int) float64 {
	if len(values) == 0 {
		return 0
	}
	alpha := 2 / float64(period+1)
	value := values[len(values)-1]
	for i := len(values) - 2; i >= 0; i-- {
		value = alpha*values[i] + (1-alpha)*value
	}
	return value
}

func persistSectorDailies(ctx context.Context, db *sql.DB, market, date string, dailies []sectorDaily, final bool) error {
	if !final || len(dailies) == 0 {
		return nil
	}
	for i := range dailies {
		d := &dailies[i]
		_, err := db.ExecContext(ctx, `INSERT INTO market_sector_daily(market,trade_date,sector_type,sector_name,stock_count,up_count,limit_up_count,cap_weighted_chg,turn_weighted_chg,median_chg,turnover,turnover_share,main_net_inflow,rps_5,rps_20,rps_60,mom_accel,breadth_diffusion,hhi_conc,consec_inflow_days,mainline_score) VALUES(?,?, 'industry',?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE stock_count=VALUES(stock_count),up_count=VALUES(up_count),limit_up_count=VALUES(limit_up_count),cap_weighted_chg=VALUES(cap_weighted_chg),turn_weighted_chg=VALUES(turn_weighted_chg),median_chg=VALUES(median_chg),turnover=VALUES(turnover),turnover_share=VALUES(turnover_share),main_net_inflow=VALUES(main_net_inflow),rps_5=VALUES(rps_5),rps_20=VALUES(rps_20),rps_60=VALUES(rps_60),mom_accel=VALUES(mom_accel),breadth_diffusion=VALUES(breadth_diffusion),hhi_conc=VALUES(hhi_conc),consec_inflow_days=VALUES(consec_inflow_days),mainline_score=VALUES(mainline_score),update_time=NOW()`, market, date, d.name, d.stockCount, d.upCount, d.limitUp, d.capWeighted, d.turnWeighted, d.median, d.turnover, d.share, d.mainNetInflow, d.rps5, d.rps20, d.rps60, d.accel, d.breadth, d.hhi, d.consecInflowDays, d.mainline)
		if err != nil {
			return err
		}
	}
	return nil
}

func attachSectorFacts(summary *Summary, dailies []sectorDaily) {
	byName := map[string]sectorDaily{}
	for _, d := range dailies {
		byName[d.name] = d
	}
	for i := range summary.Leaders {
		if d, ok := byName[summary.Leaders[i].Name]; ok {
			summary.Leaders[i].RPS5 = d.rps5
			summary.Leaders[i].RPS20 = d.rps20
			summary.Leaders[i].RPS60 = d.rps60
			summary.Leaders[i].MomAccel = d.accel
			summary.Leaders[i].HHI = d.hhi
			summary.Leaders[i].MainlineScore = d.mainline
			summary.Leaders[i].BreadthDiffusion = d.breadth
		}
	}
	summary.Mainline = make([]IndustryFact, 0, len(dailies))
	for _, d := range dailies {
		summary.Mainline = append(summary.Mainline, IndustryFact{Name: d.name, Count: d.stockCount, WeightedChange: r2(d.turnWeighted), AvgChange: r2(d.median), UpRatio: r2(d.breadth * 100), TurnoverShare: r2(d.share * 100), LimitUp: d.limitUp, RPS5: r2(d.rps5), RPS20: r2(d.rps20), RPS60: r2(d.rps60), MomAccel: r2(d.accel), HHI: r2(d.hhi), BreadthDiffusion: r2(d.breadth), MainlineScore: r2(d.mainline)})
	}
	sort.Slice(summary.Mainline, func(i, j int) bool {
		if summary.Mainline[i].MainlineScore != summary.Mainline[j].MainlineScore {
			return summary.Mainline[i].MainlineScore > summary.Mainline[j].MainlineScore
		}
		return summary.Mainline[i].Name < summary.Mainline[j].Name
	})
	if len(summary.Mainline) > 5 {
		summary.Mainline = summary.Mainline[:5]
	}
}
