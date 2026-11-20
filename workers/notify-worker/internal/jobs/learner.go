package jobs

// Self-learning loop, phase 1: learner "pick_weights" (factor weights + scoring rule per market).
// candidate generation -> walk-forward backtest net of costs -> guarded promotion ->
// versioned activation (algo_model_versions.active, one-flag rollback) -> live monitoring/auto-demotion.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

const (
	lrnWindow             = 120    // trading days evaluated
	lrnMinDays            = 80     // min sample (days) for a decision
	lrnMinRule            = 40     // min sentiment-covered days for a scoring-rule switch
	lrnMargin             = 0.0002 // 0.02%/day net
	lrnMinTStat           = 1.5    // min Newey-West paired t-stat for promotion
	lrnDemoteCooldownDays = 28     // anti-ping-pong cooldown days after demotion
	lrnStepCap            = 0.08   // max per-factor change per week
	lrnTopN               = 10
	lrnPoolCap            = 80     // per-day trailing 20d dollar-volume pool cap (zero look-ahead)
	lrnHoldDays           = 5      // T+1 Open -> T+5 Close holding period
	lrnDemoteGap          = 0.0005 // "clearly below": 0.05%/day
	lrnMonitorWin         = 20
)

var lrnCost = map[string]float64{"US": .0010, "HK": .0010, "CN": .0015}
var lrnFactors = []string{"trend", "priceAction", "momentum", "breakout", "volumeFlow", "reversion", "volatility", "liquidity"}
var lrnPresets = map[string]map[string]float64{
	"balanced":  {"trend": 0.26, "priceAction": 0.12, "momentum": 0.16, "breakout": 0.14, "volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.09, "liquidity": 0.05},
	"pullbackA": {"trend": 0.26, "priceAction": 0.12, "momentum": 0.09, "breakout": 0.14, "volumeFlow": 0.11, "reversion": 0.14, "volatility": 0.09, "liquidity": 0.05},
	"pullbackB": {"trend": 0.26, "priceAction": 0.12, "momentum": 0.07, "breakout": 0.11, "volumeFlow": 0.10, "reversion": 0.20, "volatility": 0.09, "liquidity": 0.05},
	"lowvolC":   {"trend": 0.26, "priceAction": 0.12, "momentum": 0.09, "breakout": 0.14, "volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.18, "liquidity": 0.03},
	"lowvolD":   {"trend": 0.26, "priceAction": 0.12, "momentum": 0.07, "breakout": 0.11, "volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.22, "liquidity": 0.04},
}

type lrnCand struct {
	Name    string             `json:"name"`
	Weights map[string]float64 `json:"weights"`
	Rule    string             `json:"scoringRule"`
	Target  string             `json:"target,omitempty"`
	All     lrnStat            `json:"all"`
	H1      lrnStat            `json:"h1"`
	H2      lrnStat            `json:"h2"`
	TStat   float64            `json:"tStat,omitempty"`
	Pass    bool               `json:"pass"`
	Why     string             `json:"why,omitempty"`
	series  map[string]float64
}
type lrnStat struct {
	Days int     `json:"days"`
	Ex   float64 `json:"exNetPct"` // %/day
	IR   float64 `json:"ir"`
	Hit  float64 `json:"hitPct"`
	TO   float64 `json:"turnoverPct"`
}

type lrnData struct {
	dates []string
	bars  map[string][]factor.Bar
	idx   map[string]map[string]int
	sent  map[string]map[string]float64 // date -> symbol -> -100..100
}

func (s *Service) RunLearner(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	learner := stringFrom(payload["learner"])
	if learner == "" {
		learner = "pick_weights"
	}
	if learner != "pick_weights" {
		return nil, fmt.Errorf("unknown learner %q", learner)
	}
	mode := stringFrom(payload["mode"])
	if mode == "" {
		mode = "tune"
	}
	dry := boolFrom(payload["dryRun"], false)
	mkts := []string{"US", "HK", "CN"}
	if m := strings.ToUpper(stringFrom(payload["market"])); m != "" {
		mkts = []string{m}
	}
	out := map[string]interface{}{"learner": learner, "mode": mode, "dryRun": dry}
	for _, m := range mkts {
		var res map[string]interface{}
		var err error
		if mode == "monitor" {
			res, err = s.learnerMonitor(ctx, m, dry)
		} else {
			res, err = s.learnerTune(ctx, m, dry)
		}
		if err != nil {
			slog.Error("learner failed", "market", m, "mode", mode, "err", err)
			res = map[string]interface{}{"error": err.Error()}
		}
		out[m] = res
	}
	return out, nil
}

func (s *Service) lrnLoad(ctx context.Context, mkt string) (*lrnData, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT p.symbol, DATE_FORMAT(p.trade_date,'%Y-%m-%d'), p.open_price, p.high_price, p.low_price, p.close_price, p.volume, COALESCE(p.turnover, 0)
FROM market_price_history_daily p
JOIN (SELECT symbol FROM (
      SELECT symbol, AVG(IF(turnover>0, turnover, close_price*volume)) t
      FROM market_price_history_daily
      WHERE market=? AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) AND symbol NOT LIKE '^%'
      GROUP BY symbol ORDER BY t DESC LIMIT 240
) a) u ON u.symbol=p.symbol
WHERE p.market=? AND p.trade_date >= DATE_SUB(CURDATE(), INTERVAL 330 DAY)
ORDER BY p.symbol, p.trade_date`, mkt, mkt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d := &lrnData{bars: map[string][]factor.Bar{}, idx: map[string]map[string]int{}, sent: map[string]map[string]float64{}}
	ds := map[string]bool{}
	for rows.Next() {
		var sym, dt string
		var o, h, l, c, v, to sql.NullFloat64
		if err := rows.Scan(&sym, &dt, &o, &h, &l, &c, &v, &to); err != nil {
			return nil, err
		}
		if !c.Valid || c.Float64 <= 0 {
			continue
		}
		d.bars[sym] = append(d.bars[sym], factor.Bar{
			Date: dt, Open: o.Float64, High: h.Float64, Low: l.Float64, Close: c.Float64, Volume: v.Float64, Turnover: to.Float64,
		})
		ds[dt] = true
	}
	for dt := range ds {
		d.dates = append(d.dates, dt)
	}
	sort.Strings(d.dates)
	for s2, b := range d.bars {
		d.idx[s2] = map[string]int{}
		for i, x := range b {
			d.idx[s2][x.Date] = i
		}
	}
	// symbol sentiment history (as-of, no look-ahead: as_of <= decision date)
	srows, err := s.db.QueryContext(ctx, `SELECT symbol, DATE_FORMAT(as_of,'%Y-%m-%d'), score FROM algo_symbol_sentiment
WHERE market=? AND as_of >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY as_of`, mkt)
	if err == nil {
		type sr struct {
			s, d string
			v    float64
		}
		var all []sr
		for srows.Next() {
			var x sr
			var v sql.NullFloat64
			if srows.Scan(&x.s, &x.d, &v) == nil && v.Valid {
				x.v = v.Float64
				all = append(all, x)
			}
		}
		srows.Close()
		for _, dt := range d.dates {
			lo := shiftDate(dt, -2)
			for _, x := range all {
				if x.d >= lo && x.d <= dt {
					if d.sent[dt] == nil {
						d.sent[dt] = map[string]float64{}
					}
					d.sent[dt][x.s] = x.v
				}
			}
		}
	}
	return d, nil
}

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
	Ret5        float64 // T+1 Open -> T+5 Close holding return
	DollarVol20 float64 // trailing 20d avg dollar volume as of decision date
}

type lrnDayPrecomp struct {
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
	if i+lrnHoldDays >= len(b) {
		return 0, false
	}
	entry := b[i+1].Open
	if entry <= 0 {
		entry = b[i+1].Close
	}
	exit := b[i+lrnHoldDays].Close
	if entry <= 0 || exit <= 0 {
		return 0, false
	}
	r := exit/entry - 1
	if math.IsNaN(r) || math.IsInf(r, 0) || r > 1.5 || r < -0.7 {
		return 0, false
	}
	return r, true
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
			r5, ok := holdingReturn5d(pe.bars, pe.idx)
			if !ok {
				continue
			}
			m := factor.ComputeCoreMetrics(pe.bars[:pe.idx+1])
			if !m.OK {
				continue
			}
			comp := factor.ExtractFamilyComponents(m, "balanced", mkt)
			rows = append(rows, lrnRowPrecomp{
				Sym: pe.sym, Comp: comp, Ret5: r5, DollarVol20: pe.dv20,
			})
		}
		if len(rows) < 30 {
			continue
		}
		cache.days = append(cache.days, lrnDayPrecomp{Date: dt, Rows: rows})
	}
	return cache
}

// lrnEval walks forward over the last `win` decision dates using cached family components.
func lrnEval(d *lrnData, mkt string, c *lrnCand, win int, from string) {
	cache := buildLrnCache(d, mkt, win, from)
	lrnEvalCached(d, cache, mkt, c, nil)
}

func lrnEvalCached(d *lrnData, cache *lrnCache, mkt string, c *lrnCand, allowed map[string]bool) {
	c.series = map[string]float64{}
	var ex, hits, tos []float64
	var cohorts []map[string]bool
	for _, day := range cache.days {
		if allowed != nil && !allowed[day.Date] {
			continue
		}
		type sc struct {
			s    string
			buy  bool
			v, r float64
		}
		all := make([]sc, 0, len(day.Rows))
		mean := 0.0
		sentDay := d.sent[day.Date]
		for _, row := range day.Rows {
			score := factor.CombineFamilies(row.Comp, c.Weights)
			dec := factor.DecideSignal(score, "balanced", nil)
			v := score.Total
			if c.Rule == "item2" {
				sent100 := resolveSymbolSentiment100(sentDay, row.Sym)
				v = 0.75*v + 0.25*sent100
			}
			all = append(all, sc{s: row.Sym, buy: dec.Signal == "BUY", v: v, r: row.Ret5})
			mean += row.Ret5
		}
		if len(all) < 30 {
			continue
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
			refIdx := len(cohorts) - lrnHoldDays
			if refIdx < 0 {
				refIdx = len(cohorts) - 1
			}
			prev := cohorts[refIdx]
			k := 0
			for s2 := range cur {
				if prev[s2] {
					k++
				}
			}
			to = 1 - float64(k)/lrnTopN
		}
		cohorts = append(cohorts, cur)
		// Daily-equivalent excess return & turnover for 5-day overlapping cohorts
		e := (pr - mean - 2*lrnCost[mkt]*to) / float64(lrnHoldDays)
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
	if len(ex) == 0 {
		return lrnStat{}
	}
	m, sd := lrnMeanSD(ex)
	hm, _ := lrnMeanSD(hits)
	tm, _ := lrnMeanSD(tos)
	return lrnStat{Days: len(ex), Ex: r4(m * 100), IR: r4(m / sd * math.Sqrt(252)), Hit: r4(hm * 100), TO: r4(tm * 100)}
}
func lrnMeanSD(x []float64) (float64, float64) {
	if len(x) == 0 {
		return 0, 1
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
	return m, math.Sqrt(s/float64(len(x))) + 1e-12
}
func r4(v float64) float64 { return math.Round(v*10000) / 10000 }

// stepToward moves active weights toward target, each factor capped at ±lrnStepCap, normalized via factor.NormalizeWeights.
func stepToward(active, target map[string]float64) map[string]float64 {
	act := factor.NormalizeWeights(active)
	if act == nil {
		act = factor.NormalizeWeights(lrnPresets["balanced"])
	}
	tgt := factor.NormalizeWeights(target)
	if tgt == nil {
		tgt = act
	}
	o := make(map[string]float64, len(lrnFactors))
	for _, f := range lrnFactors {
		a, t := act[f], tgt[f]
		d := math.Max(-lrnStepCap, math.Min(lrnStepCap, t-a))
		o[f] = math.Max(0.02, a+d)
	}
	norm := factor.NormalizeWeights(o)
	if md := maxDiff(norm, act); md > lrnStepCap {
		alpha := lrnStepCap / md
		scaled := make(map[string]float64, len(lrnFactors))
		for _, f := range lrnFactors {
			scaled[f] = math.Max(0.02, act[f]+alpha*(norm[f]-act[f]))
		}
		norm = factor.NormalizeWeights(scaled)
	}
	return norm
}

func maxDiff(a, b map[string]float64) float64 {
	m := 0.0
	for _, f := range lrnFactors {
		m = math.Max(m, math.Abs(a[f]-b[f]))
	}
	return m
}

func marketLoc(mkt string) *time.Location {
	tz := marketTZName[strings.ToUpper(strings.TrimSpace(mkt))]
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return beijingLoc()
	}
	return loc
}

func activationTradeDate(activatedAt time.Time, mkt string) string {
	return activatedAt.In(marketLoc(mkt)).Format("2006-01-02")
}

func inDemoteCooldown(demotedAt, now time.Time) bool {
	if demotedAt.IsZero() {
		return false
	}
	return now.Sub(demotedAt) < lrnDemoteCooldownDays*24*time.Hour
}

func (s *Service) latestDemotion(ctx context.Context, mkt string) (time.Time, time.Time, bool) {
	var demoted, dbNow sql.NullTime
	err := s.db.QueryRowContext(ctx, `
SELECT MAX(demoted_at), NOW() FROM algo_model_versions
WHERE learner='pick_weights' AND market=? AND demoted_at IS NOT NULL`, mkt).Scan(&demoted, &dbNow)
	if err != nil || !demoted.Valid || !dbNow.Valid {
		return time.Time{}, time.Time{}, false
	}
	return demoted.Time, dbNow.Time, true
}

func (s *Service) learnerTune(ctx context.Context, mkt string, dry bool) (map[string]interface{}, error) {
	act := s.activePickModelFresh(ctx, mkt)
	aw := factor.NormalizeWeights(act.Weights)
	if aw == nil {
		aw = factor.NormalizeWeights(lrnPresets["balanced"])
	}
	d, err := s.lrnLoad(ctx, mkt)
	if err != nil {
		return nil, err
	}
	cache := buildLrnCache(d, mkt, lrnWindow, "")
	cands := []*lrnCand{{Name: "active", Weights: copyWeights(aw), Rule: act.ScoringRule}}
	seen := map[string]bool{}
	add := func(name, target string, w map[string]float64, rule string) {
		if maxDiff(w, aw) > lrnStepCap+1e-9 {
			return
		}
		key := fmt.Sprint(w, rule)
		if seen[key] || (maxDiff(w, aw) < 1e-6 && rule == act.ScoringRule) {
			return
		}
		seen[key] = true
		cands = append(cands, &lrnCand{Name: name, Target: target, Weights: w, Rule: rule})
	}
	names := []string{"balanced", "pullbackA", "pullbackB", "lowvolC", "lowvolD"}
	for _, n := range names {
		add("preset:"+n, n, stepToward(aw, lrnPresets[n]), act.ScoringRule)
	}
	for _, f := range []string{"momentum", "reversion", "volatility", "breakout", "trend"} {
		for _, dlt := range []float64{0.04, -0.04} {
			t := copyWeights(aw)
			t[f] += dlt
			add(fmt.Sprintf("perturb:%s%+.2f", f, dlt), "", stepToward(aw, t), act.ScoringRule)
		}
	}
	if mkt == "US" { // scoring-rule candidate (item2 vs legacy)
		alt := "item2"
		if act.ScoringRule == "item2" {
			alt = "legacy"
		}
		add("rule:"+alt, "", copyWeights(aw), alt)
	}
	for _, c := range cands {
		lrnEvalCached(d, cache, mkt, c, nil)
	}
	base := cands[0]
	base.Pass = true
	best := evaluateCandidates(d, cache, mkt, base, cands[1:])
	decision, reason := "keep", "无候选同时通过全窗口/前后半段 +0.02%/日、IR 不降与 tStat >= 1.50"
	var chosen sql.NullInt64
	if best != nil {
		if demAt, dbNow, hasDem := s.latestDemotion(ctx, mkt); hasDem && inDemoteCooldown(demAt, dbNow) {
			remDays := int(math.Ceil((lrnDemoteCooldownDays*24*time.Hour - dbNow.Sub(demAt)).Hours() / 24))
			reason = fmt.Sprintf("降级冷却期（%d 天）内暂不晋级（剩余约 %d 天；最佳候选 %s）", lrnDemoteCooldownDays, remDays, best.Name)
			best = nil
		}
	}
	if best != nil {
		decision = "switch"
		reason = fmt.Sprintf("%s 全窗口 %.3f%% vs %.3f%%，前半 %.3f vs %.3f，后半 %.3f vs %.3f，IR %.2f vs %.2f，t=%.2f",
			best.Name, best.All.Ex, base.All.Ex, best.H1.Ex, base.H1.Ex, best.H2.Ex, base.H2.Ex, best.All.IR, base.All.IR, best.TStat)
		if cRule := best.Rule; cRule != base.Rule {
			reason = fmt.Sprintf("%s（情绪覆盖子集 %d 天）全窗口 %.3f%%，IR %.2f，t=%.2f",
				best.Name, best.All.Days, best.All.Ex, best.All.IR, best.TStat)
		}
		if dry {
			decision = "would_switch"
		} else {
			id, err := s.lrnPromote(ctx, mkt, act, best, reason)
			if err != nil {
				return nil, err
			}
			chosen = sql.NullInt64{Int64: id, Valid: true}
		}
	} else if !dry && act.Source == "table" {
		bm, _ := json.Marshal(map[string]interface{}{"all": base.All, "h1": base.H1, "h2": base.H2, "at": time.Now().Format(time.RFC3339)})
		_, _ = s.db.ExecContext(ctx, `UPDATE algo_model_versions SET bt_metrics=? WHERE id=?`, string(bm), act.ID)
	}
	cj, _ := json.Marshal(cands)
	_, err = s.db.ExecContext(ctx, `INSERT INTO algo_learner_runs(learner,market,mode,dry_run,active_id,decision,chosen_id,reason,window_days,candidates)
VALUES('pick_weights',?,'tune',?,?,?,?,?,?,?)`, mkt, dry, nullID(act.ID), decision, chosen, reason, base.All.Days, string(cj))
	if err != nil {
		return nil, err
	}
	slog.Info("learner tune", "market", mkt, "dry", dry, "decision", decision, "candidates", len(cands), "activeEx", base.All.Ex, "reason", reason)
	return map[string]interface{}{"decision": decision, "reason": reason, "candidates": len(cands), "active": base.All}, nil
}

// evaluateCandidates gates each candidate against base (recomputing both on sentiment-covered days
// when c.Rule != base.Rule) and returns the highest-excess passing candidate.
func evaluateCandidates(d *lrnData, cache *lrnCache, mkt string, base *lrnCand, others []*lrnCand) *lrnCand {
	var best *lrnCand
	for _, c := range others {
		ref := base
		minDays := lrnMinDays
		if c.Rule != base.Rule {
			covered := map[string]bool{}
			for _, day := range cache.days {
				if len(d.sent[day.Date]) >= 20 {
					covered[day.Date] = true
				}
			}
			if len(covered) < lrnMinRule {
				c.Why = fmt.Sprintf("情绪覆盖天数 %d < %d", len(covered), lrnMinRule)
				continue
			}
			// Recompute BOTH candidate and base strictly on the exact same sentiment-covered days subset
			baseCov := &lrnCand{Name: base.Name, Weights: copyWeights(base.Weights), Rule: base.Rule}
			lrnEvalCached(d, cache, mkt, baseCov, covered)
			lrnEvalCached(d, cache, mkt, c, covered)
			ref = baseCov
			minDays = lrnMinRule
		}
		c.TStat = pairedNeweyWestTStat(c.series, ref.series, lrnHoldDays-1)
		switch {
		case c.All.Days < minDays:
			c.Why = fmt.Sprintf("样本 %d 天 < %d", c.All.Days, minDays)
		case c.All.Ex < ref.All.Ex+lrnMargin*100:
			c.Why = "全窗口未超 +0.02%/日"
		case c.H1.Ex < ref.H1.Ex+lrnMargin*100:
			c.Why = "前半段未超 +0.02%/日"
		case c.H2.Ex < ref.H2.Ex+lrnMargin*100:
			c.Why = "后半段未超 +0.02%/日"
		case c.All.IR < ref.All.IR:
			c.Why = "IR 变差"
		case c.TStat < lrnMinTStat:
			c.Why = fmt.Sprintf("统计检验不显著 t=%.2f < %.2f", c.TStat, lrnMinTStat)
		default:
			c.Pass = true
			if best == nil || c.All.Ex > best.All.Ex || (c.All.Ex == best.All.Ex && c.TStat > best.TStat) {
				best = c
			}
		}
	}
	return best
}

func nullID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id > 0} }

func (s *Service) activePickModelFresh(ctx context.Context, mkt string) PickModel {
	m, err := s.loadActiveModel(ctx, "pick_weights", mkt)
	if err != nil {
		return fallbackPickModel(mkt)
	}
	return m
}

func (s *Service) lrnPromote(ctx context.Context, mkt string, act PickModel, c *lrnCand, reason string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var ver int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0)+1 FROM algo_model_versions WHERE learner='pick_weights' AND market=? FOR UPDATE`, mkt).Scan(&ver); err != nil {
		return 0, err
	}
	pj, _ := json.Marshal(map[string]interface{}{"preset": c.Name, "weights": c.Weights, "scoringRule": c.Rule})
	bm, _ := json.Marshal(map[string]interface{}{"all": c.All, "h1": c.H1, "h2": c.H2, "at": time.Now().Format(time.RFC3339)})
	if _, err := tx.ExecContext(ctx, `UPDATE algo_model_versions SET active=0 WHERE learner='pick_weights' AND market=? AND active=1`, mkt); err != nil {
		return 0, err
	}
	r, err := tx.ExecContext(ctx, `INSERT INTO algo_model_versions(learner,market,version,params,active,prev_id,reason,bt_metrics,activated_at)
VALUES('pick_weights',?,?,?,1,?,?,?,NOW())`, mkt, ver, string(pj), nullID(act.ID), "auto-tune: "+reason, string(bm))
	if err != nil {
		return 0, err
	}
	id, _ := r.LastInsertId()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	pickModelMu.Lock()
	delete(pickModelCache, mkt)
	pickModelMu.Unlock()
	return id, nil
}

// learnerMonitor: after >=20 trading days live, replay active vs previous on post-activation days (true out-of-sample);
// demote to previous when active is clearly below previous version's backtest expectation and below previous's live replay.
func (s *Service) learnerMonitor(ctx context.Context, mkt string, dry bool) (map[string]interface{}, error) {
	var id, prevID sql.NullInt64
	var params, prevParams, prevBM []byte
	var activated sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT a.id, a.prev_id, a.params, a.activated_at, p.params, p.bt_metrics
FROM algo_model_versions a LEFT JOIN algo_model_versions p ON p.id=a.prev_id
WHERE a.learner='pick_weights' AND a.market=? AND a.active=1 ORDER BY a.id DESC LIMIT 1`, mkt).Scan(&id, &prevID, &params, &activated, &prevParams, &prevBM)
	if err != nil {
		return nil, err
	}
	logRun := func(decision, reason string, cands []*lrnCand, days int) {
		cj, _ := json.Marshal(cands)
		_, _ = s.db.ExecContext(ctx, `INSERT INTO algo_learner_runs(learner,market,mode,dry_run,active_id,decision,chosen_id,reason,window_days,candidates)
VALUES('pick_weights',?,'monitor',?,?,?,?,?,?,?)`, mkt, dry, id, decision, prevID, reason, days, string(cj))
		slog.Info("learner monitor", "market", mkt, "decision", decision, "reason", reason)
	}
	if !prevID.Valid || !activated.Valid {
		logRun("ok", "无上一版本（种子版本），无需监控回退", nil, 0)
		return map[string]interface{}{"decision": "ok", "reason": "no previous version"}, nil
	}
	var a, p PickModel
	_ = json.Unmarshal(params, &a)
	_ = json.Unmarshal(prevParams, &p)
	d, err := s.lrnLoad(ctx, mkt)
	if err != nil {
		return nil, err
	}
	from := activationTradeDate(activated.Time, mkt)
	cache := buildLrnCache(d, mkt, lrnWindow, from)
	ca := &lrnCand{Name: "active", Weights: a.Weights, Rule: a.ScoringRule}
	cp := &lrnCand{Name: "previous", Weights: p.Weights, Rule: p.ScoringRule}
	lrnEvalCached(d, cache, mkt, ca, nil)
	lrnEvalCached(d, cache, mkt, cp, nil)
	if ca.All.Days < lrnMonitorWin {
		logRun("ok", fmt.Sprintf("上线后仅 %d 个交易日 < %d，继续观察", ca.All.Days, lrnMonitorWin), []*lrnCand{ca, cp}, ca.All.Days)
		return map[string]interface{}{"decision": "ok", "days": ca.All.Days}, nil
	}
	// rolling last 20 days
	var keys []string
	for k := range ca.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	keys = keys[len(keys)-lrnMonitorWin:]
	am, pm := 0.0, 0.0
	for _, k := range keys {
		am += ca.series[k] / lrnMonitorWin
		pm += cp.series[k] / lrnMonitorWin
	}
	var pb struct {
		All lrnStat `json:"all"`
	}
	_ = json.Unmarshal(prevBM, &pb)
	expect := pb.All.Ex / 100
	reason := fmt.Sprintf("近20日 现版本 %.3f%%/日，上一版本回放 %.3f%%/日，上一版本回测期望 %.3f%%/日", am*100, pm*100, expect*100)
	if am < expect-lrnDemoteGap && am < pm {
		if dry {
			logRun("would_demote", reason, []*lrnCand{ca, cp}, len(keys))
			return map[string]interface{}{"decision": "would_demote", "reason": reason}, nil
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		_, e1 := tx.ExecContext(ctx, `UPDATE algo_model_versions SET active=0, demoted_at=NOW() WHERE id=?`, id.Int64)
		_, e2 := tx.ExecContext(ctx, `UPDATE algo_model_versions SET active=1, activated_at=NOW() WHERE id=?`, prevID.Int64)
		if e1 != nil || e2 != nil {
			tx.Rollback()
			return nil, fmt.Errorf("demote failed: %v %v", e1, e2)
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		pickModelMu.Lock()
		delete(pickModelCache, mkt)
		pickModelMu.Unlock()
		logRun("demote", reason, []*lrnCand{ca, cp}, len(keys))
		return map[string]interface{}{"decision": "demote", "reason": reason}, nil
	}
	logRun("ok", reason, []*lrnCand{ca, cp}, len(keys))
	return map[string]interface{}{"decision": "ok", "reason": reason}, nil
}
