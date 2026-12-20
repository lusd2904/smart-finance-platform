package jobs

// Self-learning loop, phase 1: learner "pick_weights" (factor weights + scoring rule per market).
// candidate generation -> walk-forward backtest net of costs -> guarded promotion ->
// versioned activation (algo_model_versions.active, one-flag rollback) -> live monitoring/auto-demotion.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func tryUnmarshalJSON(raw []byte, dst interface{}) bool {
	return len(raw) > 0 && json.Unmarshal(raw, dst) == nil
}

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

// lrnCost retains the historical one-way baseline for compatibility with stored
// learner diagnostics; new evaluations use learnerTradeCost and DollarVol20.
var lrnCost = map[string]float64{"US": 0.0007, "HK": 0.0012, "CN": 0.00075}
var lrnFactors = []string{"trend", "priceAction", "momentum", "breakout", "volumeFlow", "reversion", "volatility", "liquidity"}
var lrnPresets = map[string]map[string]float64{
	"balanced":  {"trend": 0.26, "priceAction": 0.12, "momentum": 0.16, "breakout": 0.14, "volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.09, "liquidity": 0.05},
	"pullbackA": {"trend": 0.26, "priceAction": 0.12, "momentum": 0.09, "breakout": 0.14, "volumeFlow": 0.11, "reversion": 0.14, "volatility": 0.09, "liquidity": 0.05},
	"pullbackB": {"trend": 0.26, "priceAction": 0.12, "momentum": 0.07, "breakout": 0.11, "volumeFlow": 0.10, "reversion": 0.20, "volatility": 0.09, "liquidity": 0.05},
	"lowvolC":   {"trend": 0.26, "priceAction": 0.12, "momentum": 0.09, "breakout": 0.14, "volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.18, "liquidity": 0.03},
	"lowvolD":   {"trend": 0.26, "priceAction": 0.12, "momentum": 0.07, "breakout": 0.11, "volumeFlow": 0.11, "reversion": 0.07, "volatility": 0.22, "liquidity": 0.04},
}

type lrnCand struct {
	Name         string             `json:"name"`
	Weights      map[string]float64 `json:"weights"`
	Rule         string             `json:"scoringRule"`
	Target       string             `json:"target,omitempty"`
	All          lrnStat            `json:"all"`
	H1           lrnStat            `json:"h1"`
	H2           lrnStat            `json:"h2"`
	Folds        []lrnFoldStat      `json:"folds,omitempty"`
	CVPassFolds  int                `json:"cvPassFolds,omitempty"`
	CVTotalFolds int                `json:"cvTotalFolds,omitempty"`
	TStat        float64            `json:"tStat,omitempty"`
	DSR          float64            `json:"dsr,omitempty"`
	PValue       float64            `json:"pValue,omitempty"`
	FDRQValue    float64            `json:"fdrQValue,omitempty"`
	NTrials      int                `json:"nTrials,omitempty"`
	Pass         bool               `json:"pass"`
	Why          string             `json:"why,omitempty"`
	series       map[string]float64
}
type lrnStat struct {
	Days int     `json:"days"`
	Ex   float64 `json:"exNetPct"` // %/day
	IR   float64 `json:"ir"`
	Hit  float64 `json:"hitPct"`
	TO   float64 `json:"turnoverPct"`
}

type lrnData struct {
	dates              []string
	bars               map[string][]factor.Bar
	idx                map[string]map[string]int
	sent               map[string]map[string]float64 // date -> symbol -> -100..100
	fundamental        map[string]map[string]float64 // PIT research total_score
	flow               map[string]map[string]float64 // PIT anomaly score
	universe           map[string]map[string]bool    // PIT snapshot membership, date -> symbol
	pitSnapshotCovered bool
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
	failedMkts := 0
	var firstErr error
	for _, m := range mkts {
		unlock, locked, lerr := s.acquireMarketLock(ctx, "sfp_learner_"+m, 10)
		if lerr != nil {
			slog.Error("learner lock failed", "market", m, "mode", mode, "err", lerr)
			out[m] = map[string]interface{}{"error": lerr.Error()}
			if firstErr == nil {
				firstErr = lerr
			}
			failedMkts++
			continue
		}
		if !locked {
			out[m] = map[string]interface{}{"skipped": true, "reason": "learner_locked"}
			continue
		}
		var res map[string]interface{}
		var err error
		if mode == "monitor" {
			res, err = s.learnerMonitor(ctx, m, dry)
		} else {
			res, err = s.learnerTune(ctx, m, dry)
		}
		unlock()
		if err != nil {
			slog.Error("learner failed", "market", m, "mode", mode, "err", err)
			res = map[string]interface{}{"error": err.Error()}
			if firstErr == nil {
				firstErr = err
			}
			failedMkts++
		}
		out[m] = res
	}
	if len(mkts) > 0 && failedMkts == len(mkts) {
		return out, firstErr
	}
	return out, nil
}

func (s *Service) acquireMarketLock(ctx context.Context, name string, waitSec int) (func(), bool, error) {
	if s == nil || s.db == nil {
		return func() {}, true, nil
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK(?, ?)`, name, waitSec).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, false, err
	}
	if !got.Valid || got.Int64 != 1 {
		_ = conn.Close()
		return nil, false, nil
	}
	return func() {
		relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = conn.ExecContext(relCtx, `SELECT RELEASE_LOCK(?)`, name)
		cancel()
		_ = conn.Close()
	}, true, nil
}

func (s *Service) lrnLoad(ctx context.Context, mkt string) (*lrnData, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT p.symbol, DATE_FORMAT(p.trade_date,'%Y-%m-%d'), p.open_price, p.high_price, p.low_price, p.close_price, p.volume, COALESCE(p.turnover, 0)
FROM market_price_history_daily p
WHERE p.market=? AND p.trade_date >= DATE_SUB(CURDATE(), INTERVAL 330 DAY)
AND p.symbol NOT LIKE '^%'
ORDER BY p.symbol, p.trade_date`, mkt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	d := &lrnData{bars: map[string][]factor.Bar{}, idx: map[string]map[string]int{}, sent: map[string]map[string]float64{}, fundamental: map[string]map[string]float64{}, flow: map[string]map[string]float64{}, universe: map[string]map[string]bool{}}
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
	if err := rows.Err(); err != nil {
		return nil, err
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
	// Optional PIT membership snapshot. Use the most recent snapshot no later than dt.
	if ur, uerr := s.db.QueryContext(ctx, `SELECT DATE_FORMAT(as_of_date,'%Y-%m-%d'), symbol, symbol_name, active FROM quant_universe_snapshot WHERE market=? AND as_of_date >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) AND as_of_date <= CURDATE() ORDER BY as_of_date, symbol`, mkt); uerr == nil {
		type snap struct {
			date, sym, name string
			active          int
		}
		var snaps []snap
		for ur.Next() {
			var x snap
			if ur.Scan(&x.date, &x.sym, &x.name, &x.active) == nil {
				snaps = append(snaps, x)
			}
		}
		_ = ur.Err()
		_ = ur.Close()
		if len(snaps) > 0 {
			d.pitSnapshotCovered = true
			pos := 0
			members := map[string]bool{}
			last := ""
			for _, dt := range d.dates {
				for pos < len(snaps) && snaps[pos].date <= dt {
					if snaps[pos].date != last {
						members = map[string]bool{}
						last = snaps[pos].date
					}
					name := strings.ToUpper(strings.TrimSpace(snaps[pos].name))
					isST := strings.HasPrefix(name, "ST") || strings.HasPrefix(name, "*ST") || strings.HasPrefix(name, "S*ST")
					if snaps[pos].active == 1 && (!strings.EqualFold(mkt, "CN") || !isST) {
						members[snaps[pos].sym] = true
					} else {
						delete(members, snaps[pos].sym)
					}
					pos++
				}
				if last != "" {
					d.universe[dt] = map[string]bool{}
					for sym := range members {
						d.universe[dt][sym] = true
					}
				}
			}
		}
	}
	// symbol sentiment history (as-of, no look-ahead: CN/HK strictly as_of < decision date)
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
		strictLT := !strings.EqualFold(mkt, "US")
		left := 0
		for _, dt := range d.dates {
			lo := shiftDate(dt, -2)
			for left < len(all) && all[left].d < lo {
				left++
			}
			for j := left; j < len(all); j++ {
				xd := all[j].d
				if (!strictLT && xd > dt) || (strictLT && xd >= dt) {
					break
				}
				if d.sent[dt] == nil {
					d.sent[dt] = map[string]float64{}
				}
				d.sent[dt][all[j].s] = all[j].v
			}
		}
	}
	s.loadLrnMultiSource(ctx, mkt, d)
	return d, nil
}

func (s *Service) loadLrnMultiSource(ctx context.Context, mkt string, d *lrnData) {
	if d == nil {
		return
	}
	type rec struct {
		sym, date string
		score     float64
	}
	load := func(query string, args ...interface{}) []rec {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil
		}
		defer rows.Close()
		out := []rec{}
		for rows.Next() {
			var r rec
			var v sql.NullFloat64
			if rows.Scan(&r.sym, &r.date, &v) == nil && v.Valid {
				r.score = v.Float64
				out = append(out, r)
			}
		}
		if rows.Err() != nil {
			return nil
		}
		return out
	}
	versions := load(`SELECT symbol, DATE_FORMAT(create_time,'%Y-%m-%d'), total_score FROM research_company_rating_version WHERE market=? AND total_score IS NOT NULL AND create_time >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY create_time, symbol`, mkt)
	if len(versions) == 0 && strings.EqualFold(mkt, "US") {
		versions = load(`SELECT symbol, DATE_FORMAT(create_time,'%Y-%m-%d'), total_score FROM research_company_rating_version WHERE total_score IS NOT NULL AND create_time >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY create_time, symbol`)
	}
	current := load(`SELECT symbol, DATE_FORMAT(create_time,'%Y-%m-%d'), total_score FROM research_company_rating WHERE market=? AND total_score IS NOT NULL AND create_time >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY create_time, symbol`, mkt)
	if len(current) == 0 && strings.EqualFold(mkt, "US") {
		current = load(`SELECT symbol, DATE_FORMAT(create_time,'%Y-%m-%d'), total_score FROM research_company_rating WHERE total_score IS NOT NULL AND create_time >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY create_time, symbol`)
	}
	versions = append(versions, current...)
	sort.SliceStable(versions, func(i, j int) bool { return versions[i].date < versions[j].date })
	for _, dt := range d.dates {
		d.fundamental[dt] = map[string]float64{}
		for _, r := range versions {
			if r.date > dt {
				break
			}
			d.fundamental[dt][r.sym] = r.score
		}
	}
	flows := load(`SELECT symbol, trade_date, score FROM algo_heat_anomaly WHERE market=? AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) AND trade_date <= CURDATE() ORDER BY trade_date, symbol`, mkt)
	for _, dt := range d.dates {
		d.flow[dt] = map[string]float64{}
		for _, r := range flows {
			if r.date > dt {
				break
			}
			d.flow[dt][r.sym] = r.score
		}
	}
}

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
	for iter := 0; iter < 6; iter++ {
		if md := maxDiff(norm, act); md <= lrnStepCap+1e-9 {
			break
		}
		scaled := make(map[string]float64, len(lrnFactors))
		for _, f := range lrnFactors {
			delta := norm[f] - act[f]
			if math.Abs(delta) > lrnStepCap*0.95 {
				delta = math.Copysign(lrnStepCap*0.95, delta)
			}
			scaled[f] = math.Max(0.02, act[f]+delta)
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
	if multiSourceCoverageDays(d, cache) >= lrnMinRule {
		for _, spec := range []struct {
			name             string
			fund, sent, flow float64
		}{
			{"multiBalanced", .08, .08, .08}, {"multiFundTilt", .08, .04, .04}, {"multiSentTilt", .04, .08, .04}, {"multiFlowTilt", .04, .04, .08},
		} {
			w := make(map[string]float64, 11)
			techShare := 1 - spec.fund - spec.sent - spec.flow
			for _, f := range lrnFactors {
				w[f] = aw[f] * techShare
			}
			w["fundamental"], w["sentiment"], w["sectorFlow"] = spec.fund, spec.sent, spec.flow
			add("preset:"+spec.name, spec.name, w, act.ScoringRule)
		}
	}
	for _, f := range lrnFactors {
		for _, dlt := range []float64{0.04, -0.04} {
			t := copyWeights(aw)
			t[f] += dlt
			add(fmt.Sprintf("perturb:%s%+.2f", f, dlt), "", stepToward(aw, t), act.ScoringRule)
		}
	}
	alt := "item2"
	if act.ScoringRule == "item2" {
		alt = "legacy"
	}
	add("rule:"+alt, "", copyWeights(aw), alt)
	for _, c := range cands {
		lrnEvalCached(d, cache, mkt, c, nil)
	}
	base := cands[0]
	base.Pass = true
	best := evaluateCandidates(d, cache, mkt, base, cands[1:])
	decision, reason := "keep", "无候选同时通过全窗口/+0.02%/日、Purged+Embargo CV 折、IR 不降、t>=1.50、DSR>=0.50 与 BH-FDR<=0.10"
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
		reason = fmt.Sprintf("%s 全窗口 %.3f%% vs %.3f%%，CV %d/%d折通过，IR %.2f vs %.2f，t=%.2f，DSR=%.2f，FDR=%.3f",
			best.Name, best.All.Ex, base.All.Ex, best.CVPassFolds, best.CVTotalFolds, best.All.IR, base.All.IR, best.TStat, best.DSR, best.FDRQValue)
		if cRule := best.Rule; cRule != base.Rule {
			reason = fmt.Sprintf("%s（情绪覆盖子集 %d 天）全窗口 %.3f%%，CV %d/%d折，IR %.2f，t=%.2f，DSR=%.2f，FDR=%.3f",
				best.Name, best.All.Days, best.All.Ex, best.CVPassFolds, best.CVTotalFolds, best.All.IR, best.TStat, best.DSR, best.FDRQValue)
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
	return map[string]interface{}{"decision": decision, "reason": reason, "candidates": len(cands), "active": base.All, "pitSnapshotCovered": d.pitSnapshotCovered}, nil
}

func multiSourceCoverageDays(d *lrnData, cache *lrnCache) int {
	n := 0
	for _, day := range cache.days {
		fund, sent, flow := 0, 0, 0
		for _, row := range day.Rows {
			if _, ok := d.fundamental[day.Date][row.Sym]; ok {
				fund++
			}
			if _, ok := d.sent[day.Date][row.Sym]; ok {
				sent++
			}
			if _, ok := d.flow[day.Date][row.Sym]; ok {
				flow++
			}
		}
		if fund >= 20 && sent >= 20 && flow >= 20 {
			n++
		}
	}
	return n
}

// evaluateCandidates gates each candidate against base via Purged+Embargo Walk-Forward CV,
// paired Newey-West t-stat, Deflated Sharpe Ratio (DSR), and Benjamini-Hochberg FDR.
func evaluateCandidates(d *lrnData, cache *lrnCache, mkt string, base *lrnCand, others []*lrnCand) *lrnCand {
	nTrials := len(others)
	if nTrials < 1 {
		nTrials = 1
	}
	refs := make([]*lrnCand, len(others))
	minDaysArr := make([]int, len(others))
	pIndices := make([]int, 0, len(others))
	rawPs := make([]float64, 0, len(others))

	for idx, c := range others {
		c.NTrials = nTrials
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
		refs[idx] = ref
		minDaysArr[idx] = minDays

		c.TStat = pairedNeweyWestTStat(c.series, ref.series, lrnHoldDays-1)
		c.PValue = oneSidedPValueFromT(c.TStat)
		dates := sharedSortedDates(c.series, ref.series)
		diffs := make([]float64, 0, len(dates))
		for _, dt := range dates {
			diffs = append(diffs, c.series[dt]-ref.series[dt])
		}
		c.DSR = deflatedSharpeRatio(diffs, nTrials)
		folds, passFolds, _ := evalPurgedWalkForward(c.series, ref.series, lrnMargin, lrnCVFolds, lrnPurgeDays, lrnEmbargoDays)
		c.Folds = folds
		c.CVPassFolds = passFolds
		c.CVTotalFolds = len(folds)

		pIndices = append(pIndices, idx)
		rawPs = append(rawPs, c.PValue)
	}

	if len(rawPs) > 0 {
		qVals := benjaminiHochbergFDR(rawPs)
		for k, idx := range pIndices {
			others[idx].FDRQValue = qVals[k]
		}
	}

	var best *lrnCand
	bestDelta := math.Inf(-1)
	for idx, c := range others {
		ref := refs[idx]
		if ref == nil {
			continue
		}
		minDays := minDaysArr[idx]
		reqFolds := 0
		lastFoldPass := false
		if len(c.Folds) > 0 {
			reqFolds = int(math.Ceil(float64(len(c.Folds)) * 0.75))
			lastFoldPass = c.Folds[len(c.Folds)-1].Pass
		}
		delta := c.All.Ex - ref.All.Ex
		switch {
		case c.All.Days < minDays:
			c.Why = fmt.Sprintf("样本 %d 天 < %d", c.All.Days, minDays)
		case len(c.Folds) < 2:
			c.Why = "Purged+Embargo CV 有效折数不足"
		case c.All.Ex < ref.All.Ex+lrnMargin*100:
			c.Why = "全窗口未超 +0.02%/日"
		case c.CVPassFolds < reqFolds || !lastFoldPass:
			c.Why = fmt.Sprintf("Purged+Embargo CV 未稳定跑赢 (%d/%d折, 末折=%v)", c.CVPassFolds, c.CVTotalFolds, lastFoldPass)
		case c.All.IR < ref.All.IR:
			c.Why = "IR 变差"
		case c.TStat < lrnMinTStat:
			c.Why = fmt.Sprintf("统计检验不显著 t=%.2f < %.2f", c.TStat, lrnMinTStat)
		case c.DSR < lrnMinDSR:
			c.Why = fmt.Sprintf("DSR多重检验不通过 %.2f < %.2f (N=%d)", c.DSR, lrnMinDSR, c.NTrials)
		case c.FDRQValue > lrnMaxFDR:
			c.Why = fmt.Sprintf("BH-FDR多重校正未通过 q=%.3f > %.2f", c.FDRQValue, lrnMaxFDR)
		default:
			c.Pass = true
			if best == nil || delta > bestDelta || (delta == bestDelta && c.TStat > best.TStat) {
				best = c
				bestDelta = delta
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
	bm, _ := json.Marshal(map[string]interface{}{
		"all": c.All, "h1": c.H1, "h2": c.H2,
		"folds": c.Folds, "cvPass": c.CVPassFolds, "cvTotal": c.CVTotalFolds,
		"dsr": c.DSR, "fdrQ": c.FDRQValue, "tStat": c.TStat,
		"at": time.Now().Format(time.RFC3339),
	})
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
	if !prevID.Valid || !activated.Valid || len(prevParams) == 0 {
		logRun("ok", "无有效上一版本，无需监控回退", nil, 0)
		return map[string]interface{}{"decision": "ok", "reason": "no valid previous version"}, nil
	}
	var a, p PickModel
	if err := json.Unmarshal(params, &a); err != nil {
		return nil, fmt.Errorf("decode active params: %w", err)
	}
	if !tryUnmarshalJSON(prevParams, &p) {
		logRun("ok", "上一版本参数损坏，跳过自动回退", nil, 0)
		return map[string]interface{}{"decision": "ok", "reason": "invalid previous params"}, nil
	}
	a.Weights = factor.NormalizeWeights(a.Weights)
	p.Weights = factor.NormalizeWeights(p.Weights)
	if len(p.Weights) == 0 {
		logRun("ok", "上一版本权重为空，跳过自动回退", nil, 0)
		return map[string]interface{}{"decision": "ok", "reason": "empty previous weights"}, nil
	}
	if a.ScoringRule != "legacy" {
		a.ScoringRule = "item2"
	}
	if p.ScoringRule != "legacy" {
		p.ScoringRule = "item2"
	}
	var pb struct {
		All lrnStat `json:"all"`
	}
	if !tryUnmarshalJSON(prevBM, &pb) || pb.All.Days <= 0 {
		logRun("ok", "上一版本回测基准缺失或无效，跳过自动降级", nil, 0)
		return map[string]interface{}{"decision": "ok", "reason": "invalid previous bt_metrics"}, nil
	}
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
		r1, e1 := tx.ExecContext(ctx, `UPDATE algo_model_versions SET active=0, demoted_at=NOW() WHERE id=? AND active=1`, id.Int64)
		r2, e2 := tx.ExecContext(ctx, `UPDATE algo_model_versions SET active=1, activated_at=NOW() WHERE id=?`, prevID.Int64)
		if e1 != nil || e2 != nil {
			_ = tx.Rollback()
			return nil, fmt.Errorf("demote failed: %w", errors.Join(e1, e2))
		}
		n1, _ := r1.RowsAffected()
		n2, _ := r2.RowsAffected()
		if n1 != 1 || n2 != 1 {
			_ = tx.Rollback()
			return nil, fmt.Errorf("demote affected unexpected rows: active=%d prev=%d", n1, n2)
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
