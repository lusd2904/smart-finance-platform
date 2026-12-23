package jobs

// Self-learning loop, phase 1: learner "pick_weights" (factor weights + scoring rule per market).
// candidate generation -> walk-forward backtest net of costs -> guarded promotion ->
// versioned activation (algo_model_versions.active, one-flag rollback) -> live monitoring/auto-demotion.

import (
	"context"
	cryptorand "crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand"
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
	multi              map[string]map[string]factor.MultiSourceInputs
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
	d := &lrnData{bars: map[string][]factor.Bar{}, idx: map[string]map[string]int{}, sent: map[string]map[string]float64{}, fundamental: map[string]map[string]float64{}, multi: map[string]map[string]factor.MultiSourceInputs{}, flow: map[string]map[string]float64{}, universe: map[string]map[string]bool{}}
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
		in        factor.MultiSourceInputs
	}
	loadRatings := func(query string, args ...interface{}) []rec {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var out []rec
		for rows.Next() {
			var r rec
			var total, valuation, growth, quality, upside sql.NullFloat64
			if rows.Scan(&r.sym, &r.date, &total, &valuation, &growth, &quality, &upside) != nil || !total.Valid {
				continue
			}
			r.in = factor.MultiSourceInputs{HasFundamental: true, RatingScore: lrnP4ScaleTotal(total.Float64)}
			if valuation.Valid {
				r.in.ValuationScore = lrnP4ScaleSubscore(valuation.Float64)
			}
			if growth.Valid {
				r.in.GrowthScore = lrnP4ScaleSubscore(growth.Float64)
			}
			if quality.Valid {
				r.in.QualityScore = lrnP4ScaleSubscore(quality.Float64)
			}
			if upside.Valid {
				r.in.TargetUpside = lrnP4ScaleUpside(upside.Float64)
			}
			out = append(out, r)
		}
		if rows.Err() != nil {
			return nil
		}
		return out
	}
	versions := loadRatings(`SELECT symbol, DATE_FORMAT(create_time,'%Y-%m-%d'), total_score, score_valuation, score_growth, score_financial, target_price / NULLIF(price,0) - 1 FROM research_company_rating_version WHERE market=? AND total_score IS NOT NULL AND create_time >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY create_time, id`, mkt)
	if len(versions) == 0 && strings.EqualFold(mkt, "US") {
		versions = loadRatings(`SELECT symbol, DATE_FORMAT(create_time,'%Y-%m-%d'), total_score, score_valuation, score_growth, score_financial, target_price / NULLIF(price,0) - 1 FROM research_company_rating_version WHERE total_score IS NOT NULL AND create_time >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY create_time, id`)
	}
	current := loadRatings(`SELECT symbol, DATE_FORMAT(GREATEST(create_time, IFNULL(analyzed_at, create_time)),'%Y-%m-%d'), total_score, score_valuation, score_growth, score_financial, target_upside FROM research_company_rating WHERE market=? AND total_score IS NOT NULL AND GREATEST(create_time, IFNULL(analyzed_at, create_time)) >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY GREATEST(create_time, IFNULL(analyzed_at, create_time)), id`, mkt)
	if len(current) == 0 && strings.EqualFold(mkt, "US") {
		current = loadRatings(`SELECT symbol, DATE_FORMAT(GREATEST(create_time, IFNULL(analyzed_at, create_time)),'%Y-%m-%d'), total_score, score_valuation, score_growth, score_financial, target_upside FROM research_company_rating WHERE total_score IS NOT NULL AND GREATEST(create_time, IFNULL(analyzed_at, create_time)) >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) ORDER BY GREATEST(create_time, IFNULL(analyzed_at, create_time)), id`)
	}
	// Version snapshots are authoritative; current mutable rows only fill dates before their first saved snapshot.
	for _, dt := range d.dates {
		d.fundamental[dt] = map[string]float64{}
		d.multi[dt] = map[string]factor.MultiSourceInputs{}
		latest := map[string]rec{}
		for _, r := range current {
			if r.date <= dt {
				if prev, ok := latest[r.sym]; !ok || r.date >= prev.date {
					latest[r.sym] = r
				}
			}
		}
		for _, r := range versions {
			if r.date <= dt {
				if prev, ok := latest[r.sym]; !ok || r.date >= prev.date {
					latest[r.sym] = r
				}
			}
		}
		for sym, r := range latest {
			d.fundamental[dt][sym] = r.in.RatingScore
			d.multi[dt][sym] = r.in
		}
	}
	type flowRec struct {
		sym, date string
		score     float64
	}
	var flows []flowRec
	flowRows, err := s.db.QueryContext(ctx, `SELECT symbol, trade_date, score FROM algo_heat_anomaly WHERE market=? AND trade_date >= DATE_SUB(CURDATE(), INTERVAL 330 DAY) AND trade_date <= CURDATE() ORDER BY trade_date, symbol`, mkt)
	if err == nil {
		for flowRows.Next() {
			var r flowRec
			if flowRows.Scan(&r.sym, &r.date, &r.score) == nil {
				flows = append(flows, r)
			}
		}
		flowRows.Close()
	}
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

func lrnP4ScaleTotal(v float64) float64 {
	if v <= 30 {
		return v * 100 / 30
	}
	return v
}
func lrnP4ScaleSubscore(v float64) float64 {
	if v <= 5 {
		return v * 20
	}
	return v
}
func lrnP4ScaleUpside(v float64) float64 {
	if math.Abs(v) <= 3 {
		return v * 100
	}
	return v
}

// stepToward moves active weights toward target, each factor capped at ±lrnStepCap, normalized via factor.NormalizeWeights.
func stepToward(active, target map[string]float64) map[string]float64 {
	if hasMultiWeights(active) || hasMultiWeights(target) {
		act := factor.NormalizeAllWeights(active)
		tgt := factor.NormalizeAllWeights(target)
		o := make(map[string]float64, len(factor.AllFactorKeys))
		for _, key := range factor.AllFactorKeys {
			delta := math.Max(-lrnStepCap, math.Min(lrnStepCap, tgt[key]-act[key]))
			o[key] = math.Max(0.001, act[key]+delta)
		}
		return lrnP4CapWeights(act, factor.NormalizeAllWeights(o))
	}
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
	keys := lrnFactors
	if hasMultiWeights(a) || hasMultiWeights(b) {
		keys = factor.AllFactorKeys
	}
	for _, f := range keys {
		m = math.Max(m, math.Abs(a[f]-b[f]))
	}
	return m
}

func lrnCryptoSeed() int64 {
	var b [8]byte
	if _, err := cryptorand.Read(b[:]); err == nil {
		seed := int64(binary.LittleEndian.Uint64(b[:]) & 0x7fffffffffffffff)
		if seed != 0 {
			return seed
		}
	}
	seed := time.Now().UnixNano() & 0x7fffffffffffffff
	if seed == 0 {
		return 1
	}
	return seed
}

func lrnResolvePromotedScoringMode(actMode string, weights map[string]float64) string {
	if hasMultiWeights(weights) {
		return factor.ModeCSNeutralV1
	}
	switch strings.TrimSpace(actMode) {
	case "", factor.ModeLegacy, factor.ModeCSNeutralV1:
		return factor.ModeCSNeutralV1
	default:
		return strings.TrimSpace(actMode)
	}
}

func lrnP4ExploreWeights(cache *lrnCache, prior map[string]float64, seed int64) []map[string]float64 {
	keys := []string{"trend", "priceAction", "momentum", "breakout", "volumeFlow", "reversion", "volatility", "liquidity", "fundamental", "sentiment", "sectorFlow"}
	sort.Strings(keys)
	if len(cache.days) == 0 {
		return nil
	}
	decay := math.Exp(math.Log(0.5) / 40.0)
	means, stdErrs, weights := map[string]float64{}, map[string]float64{}, map[string]float64{}
	for _, key := range keys {
		w := 0.0
		dailyICs := make([]float64, 0, len(cache.days))
		for i := 0; i < len(cache.days); i++ {
			day := cache.days[i]
			xs, ys := make([]float64, 0, len(day.Rows)), make([]float64, 0, len(day.Rows))
			for _, row := range day.Rows {
				var x float64
				covered := true
				switch key {
				case "trend":
					x = row.Comp.Trend
				case "priceAction":
					x = row.Comp.PriceAction
				case "momentum":
					x = row.Comp.Momentum
				case "breakout":
					x = row.Comp.Breakout
				case "volumeFlow":
					x = row.Comp.VolumeFlow
				case "reversion":
					x = row.Comp.Reversion
				case "volatility":
					x = row.Comp.Volatility
				case "liquidity":
					x = row.Comp.Liquidity
				case "fundamental":
					x, covered = row.Multi.RatingScore, row.Multi.HasFundamental
				case "sentiment":
					x, covered = row.Multi.SentimentScore, row.Multi.HasSentiment
				case "sectorFlow":
					x, covered = row.Multi.AnomalyScore, row.Multi.HasSectorFlow
				}
				if covered {
					xs = append(xs, x)
					ys = append(ys, row.Ret5)
				}
			}
			ic := lrnP4Correlation(xs, ys)
			if len(xs) >= 8 {
				dailyICs = append(dailyICs, ic)
			}
			w = w*decay + ic*(1-decay)
		}
		means[key] = math.Max(0, w*math.Sqrt(252))
		se := 0.20
		if len(dailyICs) >= 2 {
			_, sd := lrnMeanSD(dailyICs)
			se = (sd * math.Sqrt(252)) / math.Sqrt(float64(len(dailyICs)))
			if se < 0.05 {
				se = 0.05
			} else if se > 0.35 {
				se = 0.35
			}
		}
		stdErrs[key] = se
	}
	priorNorm := lrnP4NormalizeWeights(prior)
	for _, lambda := range []float64{0.5} {
		var total float64
		for _, key := range keys {
			weights[key] = (1-lambda)*means[key] + lambda*priorNorm[key]
			total += weights[key]
		}
		if total > 0 {
			for key := range weights {
				weights[key] /= total
			}
		}
	}
	if seed == 0 {
		return []map[string]float64{lrnP4CapWeights(priorNorm, weights)}
	}
	rng := rand.New(rand.NewSource(seed))
	out := make([]map[string]float64, 0, 3)
	for arm := 0; arm < 3; arm++ {
		armKeys := append([]string(nil), keys...)
		draw := make(map[string]float64, len(keys))
		for _, key := range armKeys {
			draw[key] = math.Max(0, means[key]+rng.NormFloat64()*stdErrs[key])
		}
		sort.Slice(armKeys, func(i, j int) bool {
			if draw[armKeys[i]] == draw[armKeys[j]] {
				return armKeys[i] < armKeys[j]
			}
			return draw[armKeys[i]] > draw[armKeys[j]]
		})
		a, b := armKeys[(arm*2)%len(armKeys)], armKeys[(arm*2+1)%len(armKeys)]
		target := copyWeights(priorNorm)
		target[a] += 0.04
		target[b] += 0.04
		out = append(out, lrnP4CapWeights(priorNorm, factor.NormalizeAllWeights(target)))
	}
	return out
}

func lrnP4Correlation(x, y []float64) float64 {
	if len(x) < 8 || len(x) != len(y) {
		return 0
	}
	x, y = lrnP4Ranks(x), lrnP4Ranks(y)
	mx, my := 0.0, 0.0
	for i := range x {
		mx += x[i]
		my += y[i]
	}
	mx /= float64(len(x))
	my /= float64(len(y))
	cov, vx, vy := 0.0, 0.0, 0.0
	for i := range x {
		dx, dy := x[i]-mx, y[i]-my
		cov += dx * dy
		vx += dx * dx
		vy += dy * dy
	}
	if vx <= 1e-12 || vy <= 1e-12 {
		return 0
	}
	return cov / math.Sqrt(vx*vy)
}

func lrnP4Ranks(values []float64) []float64 {
	indices := make([]int, len(values))
	for i := range indices {
		indices[i] = i
	}
	sort.Slice(indices, func(i, j int) bool { return values[indices[i]] < values[indices[j]] })
	ranks := make([]float64, len(values))
	for start := 0; start < len(indices); {
		end := start + 1
		for end < len(indices) && values[indices[end]] == values[indices[start]] {
			end++
		}
		rank := (float64(start+1) + float64(end)) / 2
		for pos := start; pos < end; pos++ {
			ranks[indices[pos]] = rank
		}
		start = end
	}
	return ranks
}

func lrnP4CapWeights(prior, target map[string]float64) map[string]float64 {
	prior = factor.NormalizeAllWeights(prior)
	target = factor.NormalizeAllWeights(target)
	step := maxDiff(prior, target)
	if step <= lrnStepCap || step == 0 {
		return target
	}
	alpha := lrnStepCap / step
	for key, value := range target {
		target[key] = prior[key] + alpha*(value-prior[key])
	}
	return factor.NormalizeAllWeights(target)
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
	aw := lrnP4NormalizeWeights(act.Weights)
	if aw == nil {
		aw = lrnP4NormalizeWeights(lrnPresets["balanced"])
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
	if multiSourceCoverageDays(d, cache) >= lrnMinRule {
		for idx, w := range lrnP4ExploreWeights(cache, aw, 0) {
			add(fmt.Sprintf("ewmaIC:%d", idx+1), "", w, act.ScoringRule)
		}
		for idx, w := range lrnP4ExploreWeights(cache, aw, lrnCryptoSeed()) {
			add(fmt.Sprintf("thompsonPair:%d", idx+1), "", w, act.ScoringRule)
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
	diffSeriesByIdx := make([][]float64, len(others))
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
		diffSeriesByIdx[idx] = diffs
		folds, passFolds, _ := evalPurgedWalkForward(c.series, ref.series, lrnMargin, lrnCVFolds, lrnPurgeDays, lrnEmbargoDays)
		c.Folds = folds
		c.CVPassFolds = passFolds
		c.CVTotalFolds = len(folds)

		pIndices = append(pIndices, idx)
		rawPs = append(rawPs, c.PValue)
	}
	trialSharpe := make([]float64, 0, len(others))
	for _, diffs := range diffSeriesByIdx {
		if len(diffs) == 0 {
			continue
		}
		_, sd := lrnMeanSD(diffs)
		if sd > 1e-12 {
			mu, _ := lrnMeanSD(diffs)
			trialSharpe = append(trialSharpe, mu/sd)
		} else {
			trialSharpe = append(trialSharpe, 0)
		}
	}
	trialVar := lrnP4Variance(trialSharpe)
	trialMean, _ := lrnMeanSD(trialSharpe)
	for idx, diffs := range diffSeriesByIdx {
		if diffs != nil {
			others[idx].DSR = lrnP4DeflatedSharpeRatioWithTrials(diffs, nTrials, trialMean, trialVar)
		}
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
	scoringMode := lrnResolvePromotedScoringMode(act.ScoringMode, c.Weights)
	pj, _ := json.Marshal(map[string]interface{}{"preset": c.Name, "weights": c.Weights, "scoringRule": c.Rule, "scoringMode": scoringMode})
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

// learnerMonitor compares active and previous replays on shared post-activation dates.
func (s *Service) learnerMonitor(ctx context.Context, mkt string, dry bool) (map[string]interface{}, error) {
	var id, prevID sql.NullInt64
	var params, prevParams []byte
	var activated sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT a.id, a.prev_id, a.params, a.activated_at, p.params
FROM algo_model_versions a LEFT JOIN algo_model_versions p ON p.id=a.prev_id
WHERE a.learner='pick_weights' AND a.market=? AND a.active=1 ORDER BY a.id DESC LIMIT 1`, mkt).Scan(&id, &prevID, &params, &activated, &prevParams)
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
	a.Weights = lrnP4NormalizeWeights(a.Weights)
	p.Weights = lrnP4NormalizeWeights(p.Weights)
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
	dates := sharedSortedDates(ca.series, cp.series)
	if len(dates) < lrnMonitorWin {
		logRun("ok", fmt.Sprintf("上线后仅 %d 个共同交易日 < %d，继续观察", len(dates), lrnMonitorWin), []*lrnCand{ca, cp}, len(dates))
		return map[string]interface{}{"decision": "ok", "days": len(dates)}, nil
	}
	dates = dates[len(dates)-lrnMonitorWin:]
	am, pm := 0.0, 0.0
	pairedActive, pairedPrevious := make(map[string]float64, lrnMonitorWin), make(map[string]float64, lrnMonitorWin)
	for _, dt := range dates {
		pairedActive[dt], pairedPrevious[dt] = ca.series[dt], cp.series[dt]
		am += ca.series[dt] / lrnMonitorWin
		pm += cp.series[dt] / lrnMonitorWin
	}
	meanDiff := 0.0
	for _, dt := range dates {
		meanDiff += pairedActive[dt] - pairedPrevious[dt]
	}
	meanDiff /= float64(len(dates))
	tStat := pairedNeweyWestTStat(pairedActive, pairedPrevious, lrnHoldDays-1)
	reason := fmt.Sprintf("近20日共同交易日 %d 天，现版本 %.3f%%/日，上一版本回放 %.3f%%/日，配对差 %.3f%%/日，HAC t=%.2f", len(dates), am*100, pm*100, meanDiff*100, tStat)
	if tStat < -1.0 && meanDiff < -lrnDemoteGap {
		if dry {
			logRun("would_demote", reason, []*lrnCand{ca, cp}, len(dates))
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
		logRun("demote", reason, []*lrnCand{ca, cp}, len(dates))
		return map[string]interface{}{"decision": "demote", "reason": reason}, nil
	}
	logRun("ok", reason, []*lrnCand{ca, cp}, len(dates))
	return map[string]interface{}{"decision": "ok", "reason": reason}, nil
}
