package jobs

// Learner walk-forward feature caching, evaluation, and paired Newey-West statistics.

import (
	"math"
	"sort"
	"strings"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

func shiftDate(d string, n int) string {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return d
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

type lrnRowPrecomp struct {
	Sym         string
	Comp        factor.FamilyScore
	Multi       factor.MultiSourceInputs
	Ret5        float64 // T+1 Open -> T+5 Close holding return
	DollarVol20 float64 // trailing 20d avg dollar volume as of decision date
}

type lrnDayPrecomp struct {
	Idx  int
	Date string
	Rows []lrnRowPrecomp
}

type lrnCache struct {
	days []lrnDayPrecomp
}

func barDollarVol(b factor.Bar) float64 {
	if b.Turnover > 0 {
		return b.Turnover
	}
	if b.Close > 0 && b.Volume > 0 {
		return b.Close * b.Volume
	}
	return 0
}

func trailingDollarVol(b []factor.Bar, idx, window int) float64 {
	start := idx + 1 - window
	if start < 0 {
		start = 0
	}
	cnt := idx - start + 1
	if cnt <= 0 {
		return 0
	}
	sum := 0.0
	for k := start; k <= idx; k++ {
		sum += barDollarVol(b[k])
	}
	return sum / float64(cnt)
}

func holdingReturn5d(b []factor.Bar, i int) (float64, bool) {
	return holdingReturn5dForMarket(b, i, "")
}

func holdingReturn5dForMarket(b []factor.Bar, i int, mkt string) (float64, bool) {
	if i+lrnHoldDays >= len(b) {
		return 0, false
	}
	t1 := b[i+1]
	// Skip suspended T+1 bar (zero volume + frozen H/L) and CN one-line limit-up T+1 bar.
	if t1.Volume <= 0 && t1.High > 0 && math.Abs(t1.High-t1.Low) < 1e-6 {
		return 0, false
	}
	prevClose := b[i].Close
	if mkt == "CN" && prevClose > 0 && t1.Open > 0 &&
		math.Abs(t1.Open-t1.High) < 1e-6 && math.Abs(t1.High-t1.Low) < 1e-6 &&
		t1.Open >= prevClose*1.095 {
		return 0, false
	}
	entry := t1.Open
	if entry <= 0 {
		entry = t1.Close
	}
	exitIdx := i + lrnHoldDays
	// A scheduled exit that is suspended or locked at CN limit-down cannot be
	// filled at that close. Defer by at most three trading bars.
	filled := false
	var exit float64
	for j := exitIdx; j < len(b) && j <= exitIdx+3; j++ {
		bar := b[j]
		if bar.Close <= 0 || (bar.Volume <= 0 && bar.High > 0 && math.Abs(bar.High-bar.Low) < 1e-6) {
			continue
		}
		prev := b[j-1].Close
		if mkt == "CN" && prev > 0 && math.Abs(bar.High-bar.Low) < 1e-6 && math.Abs(bar.Close-bar.Low) < 1e-6 && bar.Close <= prev*0.905 {
			continue
		}
		exit = bar.Close
		filled = true
		break
	}
	if entry <= 0 || !filled || exit <= 0 {
		return 0, false
	}
	r := exit/entry - 1
	if math.IsNaN(r) || math.IsInf(r, 0) || r > 1.5 || r < -0.7 {
		return 0, false
	}
	return r, true
}

func hasMultiWeights(w map[string]float64) bool {
	return w["fundamental"]+w["sentiment"]+w["sectorFlow"] > 1e-9
}

func lrnP4NormalizeWeights(w map[string]float64) map[string]float64 {
	if hasMultiWeights(w) {
		return factor.NormalizeAllWeights(w)
	}
	return factor.NormalizeWeights(w)
}

// learnerTradeCost returns a one-way fee, spread/slippage and low-liquidity
// impact estimate. The high-liquidity baseline matches ml_ranker BT costs.
func learnerTradeCost(mkt string, dv20 float64) float64 {
	base := map[string]float64{"US": 0.0007, "HK": 0.0012, "CN": 0.00075}[strings.ToUpper(mkt)]
	if base == 0 {
		base = 0.0007
	}
	if dv20 <= 0 {
		return base + 0.01
	}
	impact := 0.00015 * math.Sqrt(1e8/math.Max(dv20, 1e5))
	return base + math.Min(0.01, impact)
}

// buildLrnCache precomputes per-day trailing-20d top-80 pool, T+1 Open -> T+5 Close returns,
// and weight-independent factor family components once per (sym, dt).
func buildLrnCache(d *lrnData, mkt string, win int, from string) *lrnCache {
	cache := &lrnCache{}
	n := len(d.dates)
	end := n - lrnHoldDays
	if end <= 0 {
		return cache
	}
	start := end - win
	if start < 0 {
		start = 0
	}
	type poolEntry struct {
		sym  string
		bars []factor.Bar
		idx  int
		dv20 float64
	}
	for t := start; t < end; t++ {
		dt := d.dates[t]
		if from != "" && dt < from {
			continue
		}
		var pool []poolEntry
		for sym, b := range d.bars {
			if market.IsIndexSymbol(sym, "") {
				continue
			}
			if _, snapshotForDate := d.universe[dt]; snapshotForDate && !d.universe[dt][sym] {
				continue
			}
			i, ok := d.idx[sym][dt]
			if !ok || i < 60 {
				continue
			}
			dv20 := trailingDollarVol(b, i, 20)
			pool = append(pool, poolEntry{sym: sym, bars: b, idx: i, dv20: dv20})
		}
		sort.Slice(pool, func(a, b int) bool {
			if pool[a].dv20 != pool[b].dv20 {
				return pool[a].dv20 > pool[b].dv20
			}
			return pool[a].sym < pool[b].sym
		})
		if len(pool) > lrnPoolCap {
			pool = pool[:lrnPoolCap]
		}
		var rows []lrnRowPrecomp
		for _, pe := range pool {
			r5, ok := holdingReturn5dForMarket(pe.bars, pe.idx, mkt)
			if !ok {
				continue
			}
			m := factor.ComputeCoreMetrics(pe.bars[:pe.idx+1])
			if !m.OK {
				continue
			}
			comp := factor.ExtractFamilyComponents(m, "balanced", mkt)
			multi := factor.MultiSourceInputs{}
			if v, ok := d.fundamental[dt][pe.sym]; ok {
				multi.HasFundamental = true
				multi.RatingScore = v
			}
			if bySym := d.multi[dt]; bySym != nil {
				if loaded, ok := bySym[pe.sym]; ok {
					multi = loaded
				}
			}
			if v, ok := d.sent[dt][pe.sym]; ok {
				multi.HasSentiment = true
				multi.SentimentScore = v
			}
			if v, ok := d.flow[dt][pe.sym]; ok {
				multi.HasSectorFlow = true
				multi.AnomalyScore = v
			}
			rows = append(rows, lrnRowPrecomp{Sym: pe.sym, Comp: comp, Multi: multi, Ret5: r5, DollarVol20: pe.dv20})
		}
		if len(rows) < 30 {
			continue
		}
		cache.days = append(cache.days, lrnDayPrecomp{Idx: t, Date: dt, Rows: rows})
	}
	return cache
}

func lrnEvalCached(d *lrnData, cache *lrnCache, mkt string, c *lrnCand, allowed map[string]bool) {
	c.series = map[string]float64{}
	var ex, hits, tos []float64
	type cohortRec struct {
		idx int
		m   map[string]bool
	}
	var cohorts []cohortRec
	hasOrigIdx := false
	for _, day := range cache.days {
		if day.Idx > 0 {
			hasOrigIdx = true
			break
		}
	}
	for dayPos, day := range cache.days {
		if allowed != nil && !allowed[day.Date] {
			continue
		}
		origIdx := dayPos
		if hasOrigIdx {
			origIdx = day.Idx
		}
		type sc struct {
			s        string
			buy      bool
			v, r, dv float64
		}
		all := make([]sc, 0, len(day.Rows))
		mean := 0.0
		csInputs := make([]factor.CrossSectionInput, 0, len(day.Rows))
		allw := lrnP4NormalizeWeights(c.Weights)
		techWeights := factor.NormalizeWeights(c.Weights)
		if hasMultiWeights(c.Weights) {
			techWeights = factor.NormalizeWeights(allw)
		}
		sentDay := d.sent[day.Date]
		for _, row := range day.Rows {
			score := factor.CombineFamilies(row.Comp, techWeights)
			dec := factor.DecideSignal(score, "balanced", nil)
			v := score.Total
			if hasMultiWeights(c.Weights) {
				csInputs = append(csInputs, factor.CrossSectionInput{Symbol: row.Sym, Market: mkt, Components: row.Comp, Multi: row.Multi})
			}
			if c.Rule == "item2" && !hasMultiWeights(c.Weights) {
				sent100 := resolveSymbolSentiment100(sentDay, row.Sym)
				v = 0.75*v + 0.25*sent100
			}
			all = append(all, sc{s: row.Sym, buy: dec.Signal == "BUY", v: v, r: row.Ret5, dv: row.DollarVol20})
			mean += row.Ret5
		}
		if len(all) < 30 {
			continue
		}
		if hasMultiWeights(c.Weights) && len(csInputs) >= 8 {
			cs := factor.ScoreCrossSection(csInputs, allw, factor.CrossSectionOptions{Mode: factor.ModeCSNeutralV1})
			bySymbol := make(map[string]float64, len(cs))
			for _, out := range cs {
				bySymbol[out.Symbol] = out.Score.Total
			}
			for i := range all {
				if v, ok := bySymbol[all[i].s]; ok {
					all[i].v = v
				}
			}
		}
		mean /= float64(len(all))
		// Match live stock_pick / SelectTopPicks ordering: BUY priority then pickScore desc
		sort.Slice(all, func(a, b int) bool {
			if all[a].buy != all[b].buy {
				return all[a].buy
			}
			if all[a].v != all[b].v {
				return all[a].v > all[b].v
			}
			return all[a].s < all[b].s
		})
		cur := map[string]bool{}
		pr, h := 0.0, 0.0
		for _, x := range all[:lrnTopN] {
			cur[x.s] = true
			pr += x.r / lrnTopN
			if x.r > mean {
				h++
			}
		}
		to := 1.0
		if len(cohorts) > 0 {
			prev := cohorts[0].m
			foundRef := false
			for j := len(cohorts) - 1; j >= 0; j-- {
				if cohorts[j].idx <= origIdx-lrnHoldDays {
					prev = cohorts[j].m
					foundRef = true
					break
				}
			}
			if !foundRef {
				prev = cohorts[len(cohorts)-1].m
			}
			k := 0
			for s2 := range cur {
				if prev[s2] {
					k++
				}
			}
			to = 1 - float64(k)/lrnTopN
		}
		cohorts = append(cohorts, cohortRec{idx: origIdx, m: cur})
		// Daily-equivalent excess return & turnover for 5-day overlapping cohorts
		cost := 0.0
		for _, x := range all[:lrnTopN] {
			cost += learnerTradeCost(mkt, x.dv) / float64(lrnTopN)
		}
		e := (pr - mean - 2*cost*to) / float64(lrnHoldDays)
		ex = append(ex, e)
		hits = append(hits, h/lrnTopN)
		tos = append(tos, to/float64(lrnHoldDays))
		c.series[day.Date] = e
	}
	k := len(ex)
	c.All = lrnStats(ex, hits, tos)
	c.H1 = lrnStats(ex[:k/2], hits[:k/2], tos[:k/2])
	c.H2 = lrnStats(ex[k/2:], hits[k/2:], tos[k/2:])
}

// pairedNeweyWestTStat computes the paired HAC t-statistic (Bartlett kernel up to `lag`)
// of daily excess return differences (cand - ref) across shared decision dates.
func pairedNeweyWestTStat(candSeries, refSeries map[string]float64, lag int) float64 {
	var dates []string
	for dt := range candSeries {
		if _, ok := refSeries[dt]; ok {
			dates = append(dates, dt)
		}
	}
	n := len(dates)
	if n < 2 {
		return 0
	}
	sort.Strings(dates)
	diffs := make([]float64, n)
	mean := 0.0
	for i, dt := range dates {
		diffs[i] = candSeries[dt] - refSeries[dt]
		mean += diffs[i]
	}
	mean /= float64(n)
	gamma0 := 0.0
	for _, x := range diffs {
		u := x - mean
		gamma0 += u * u
	}
	gamma0 /= float64(n)
	omega := gamma0
	for k := 1; k <= lag && k < n; k++ {
		w := 1.0 - float64(k)/float64(lag+1)
		gk := 0.0
		for i := k; i < n; i++ {
			gk += (diffs[i] - mean) * (diffs[i-k] - mean)
		}
		gk /= float64(n)
		omega += 2.0 * w * gk
	}
	if omega <= 0 {
		omega = gamma0
	}
	se := math.Sqrt(math.Max(omega, 0) / float64(n))
	if se <= 1e-12 {
		if mean > 1e-12 {
			return 99.0
		}
		if mean < -1e-12 {
			return -99.0
		}
		return 0
	}
	return r4(mean / se)
}

func lrnStats(ex, hits, tos []float64) lrnStat {
	n := len(ex)
	if n == 0 {
		return lrnStat{}
	}
	m, rawSD := lrnMeanSD(ex)
	hm, _ := lrnMeanSD(hits)
	tm, _ := lrnMeanSD(tos)
	ir := 0.0
	if rawSD > 1e-12 {
		gamma0 := rawSD * rawSD
		omega := gamma0
		lag := lrnHoldDays - 1
		for k := 1; k <= lag && k < n; k++ {
			w := 1.0 - float64(k)/float64(lag+1)
			gk := 0.0
			for i := k; i < n; i++ {
				gk += (ex[i] - m) * (ex[i-k] - m)
			}
			gk /= float64(n)
			omega += 2.0 * w * gk
		}
		if omega < gamma0*0.25 {
			omega = gamma0 * 0.25
		}
		hacSD := math.Sqrt(omega)
		if hacSD > 1e-12 {
			ir = r4(m / hacSD * math.Sqrt(252))
		}
	}
	return lrnStat{Days: n, Ex: r4(m * 100), IR: ir, Hit: r4(hm * 100), TO: r4(tm * 100)}
}
func lrnMeanSD(x []float64) (float64, float64) {
	if len(x) == 0 {
		return 0, 0
	}
	m := 0.0
	for _, v := range x {
		m += v
	}
	m /= float64(len(x))
	s := 0.0
	for _, v := range x {
		s += (v - m) * (v - m)
	}
	return m, math.Sqrt(s / float64(len(x)))
}
func r4(v float64) float64 { return math.Round(v*10000) / 10000 }
