package heatsnap

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"time"
)

type IndexFact struct {
	Name      string   `json:"name"`
	Symbol    string   `json:"symbol"`
	Last      float64  `json:"last"`
	ChangePct *float64 `json:"changePct"`
	MA20      *float64 `json:"ma20,omitempty"`
	MA60      *float64 `json:"ma60,omitempty"`
	VsMA20    *float64 `json:"vsMa20Pct,omitempty"`
	VsMA60    *float64 `json:"vsMa60Pct,omitempty"`
	High60    *float64 `json:"high60,omitempty"`
	Low60     *float64 `json:"low60,omitempty"`
	Pos60     *float64 `json:"pos60Pct,omitempty"` // 0=60日最低 100=60日最高
	Chg5      *float64 `json:"chg5d,omitempty"`
	Chg20     *float64 `json:"chg20d,omitempty"`
}

type Breadth struct {
	Total        int       `json:"total"`
	Advance      int       `json:"advance"`
	Decline      int       `json:"decline"`
	Flat         int       `json:"flat"`
	AdvanceRatio float64   `json:"advanceRatioPct"`
	LimitUp      int       `json:"limitUp"`
	LimitDown    int       `json:"limitDown"`
	LimitLabel   [2]string `json:"limitLabel"`
	BigUp        int       `json:"up5Count"`
	BigDown      int       `json:"down5Count"`
	MedianChange float64   `json:"medianChangePct"`
	MeanChange   float64   `json:"meanChangePct"`
	ProfitEffect float64   `json:"profitEffectPct"` // 成交额加权上涨占比
}

type TurnoverFact struct {
	Total      float64  `json:"total"`
	Avg5       *float64 `json:"avg5,omitempty"`
	Avg5Source string   `json:"avg5Source,omitempty"`
	RatioAvg5  *float64 `json:"vsAvg5Pct,omitempty"`     // 当前累计/5日均 -1
	Pace       *float64 `json:"paceVsAvg5Pct,omitempty"` // 按交易进度折算后 -1
	PrevTotal  *float64 `json:"prevDayTotal,omitempty"`
	Currency   string   `json:"currency"`
}

type IndustryFact struct {
	Name             string  `json:"name"`
	Count            int     `json:"count"`
	AvgChange        float64 `json:"avgChangePct"`
	WeightedChange   float64 `json:"turnoverWeightedChangePct"`
	UpRatio          float64 `json:"upRatioPct"`
	TurnoverShare    float64 `json:"turnoverSharePct"`
	LimitUp          int     `json:"limitUp"`
	TopName          string  `json:"topStock"`
	TopChange        float64 `json:"topStockChangePct"`
	PrevRank         *int    `json:"prevRank,omitempty"`
	RPS5             float64 `json:"rps5"`
	RPS20            float64 `json:"rps20"`
	RPS60            float64 `json:"rps60"`
	MomAccel         float64 `json:"momAccel"`
	BreadthDiffusion float64 `json:"breadthDiffusion"`
	HHI              float64 `json:"hhiConc"`
	MainlineScore    float64 `json:"mainlineScore"`
}

type Mover struct {
	Symbol      string   `json:"symbol"`
	Name        string   `json:"name"`
	Industry    string   `json:"industry,omitempty"`
	ChangePct   float64  `json:"changePct"`
	Turnover    float64  `json:"turnover"`
	VolumeRatio *float64 `json:"volumeRatio,omitempty"`
	UpDays      int      `json:"upDays,omitempty"`
	From52      *float64 `json:"from52wHighPct,omitempty"`
}

type HeatFact struct {
	Score       float64            `json:"score"`
	Components  map[string]float64 `json:"components"`
	Weights     map[string]float64 `json:"weights"`
	ZScore      *float64           `json:"heatZscore,omitempty"`
	Pctile      *float64           `json:"heatPctile,omitempty"`
	Regime      string             `json:"heatRegime,omitempty"`
	Divergences []string           `json:"divergences,omitempty"`
	PrevDate    string             `json:"prevDate,omitempty"`
	PrevScore   *float64           `json:"prevScore,omitempty"`
	Delta       *float64           `json:"delta,omitempty"`
	CompDelta   map[string]float64 `json:"componentDelta,omitempty"`
}

type Summary struct {
	Market          string         `json:"market"`
	Label           string         `json:"label"`
	TradeDate       string         `json:"tradeDate"`
	SnapTime        string         `json:"snapTime"`
	Final           bool           `json:"final"`
	SessionProgress float64        `json:"sessionProgressPct"`
	Indices         []IndexFact    `json:"indices"`
	Breadth         Breadth        `json:"breadth"`
	Turnover        TurnoverFact   `json:"turnover"`
	Leaders         []IndustryFact `json:"industryLeaders"`
	Laggards        []IndustryFact `json:"industryLaggards"`
	Mainline        []IndustryFact `json:"industryMainline"`
	IndustryCovered float64        `json:"industryCoveragePct"`
	Top10Share      float64        `json:"top10TurnoverSharePct"`
	Top50Share      float64        `json:"top50TurnoverSharePct"`
	PrevTop50Share  *float64       `json:"prevTop50TurnoverSharePct,omitempty"`
	Gainers         []Mover        `json:"topGainers"`
	Losers          []Mover        `json:"topLosers"`
	VolumeSpikes    []Mover        `json:"volumeSpikes"`
	TurnoverLeaders []Mover        `json:"turnoverLeaders"`
	StreakLeaders   []Mover        `json:"streakLeaders"`
	New52wHigh      int            `json:"near52wHighCount"`
	New52wHighList  []Mover        `json:"near52wHighSample"`
	Heat            HeatFact       `json:"heat"`
	Watch           []string       `json:"watchFacts"`
	HistoryAsOf     string         `json:"historyAsOf,omitempty"`
}

func r2(v float64) float64            { return math.Round(v*100) / 100 }
func p2(v float64) *float64           { x := r2(v); return &x }
func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func mover(r *Row) Mover {
	return Mover{Symbol: r.Symbol, Name: r.Name, Industry: r.Industry, ChangePct: r2(r.ChangePct), Turnover: math.Round(r.Turnover),
		VolumeRatio: r.VolumeRatio, UpDays: r.UpDays, From52: roundPtr(r.From52)}
}

func roundPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	return p2(*p)
}

func prevSummary(ctx context.Context, db *sql.DB, market, tradeDate string) (*Summary, string) {
	var js sql.NullString
	var d string
	_ = db.QueryRowContext(ctx, `SELECT trade_date, summary_json FROM market_heat_snapshot_meta WHERE market=? AND trade_date<? ORDER BY trade_date DESC LIMIT 1`, market, tradeDate).Scan(&d, &js)
	if !js.Valid {
		return nil, ""
	}
	var s Summary
	if json.Unmarshal([]byte(js.String), &s) != nil {
		return nil, ""
	}
	return &s, d
}

func buildSummary(ctx context.Context, db *sql.DB, market string, mc marketConf, tradeDate string, snap time.Time, progress float64, final bool,
	rows []*Row, quotes map[string]Quote, stats map[string]symStats) *Summary {
	s := &Summary{Market: market, Label: mc.Label, TradeDate: tradeDate, SnapTime: snap.Format("2006-01-02 15:04:05"), Final: final,
		SessionProgress: r2(progress * 100)}
	prev, prevDate := prevSummary(ctx, db, market, tradeDate)

	// indices
	for _, ix := range mc.Indices {
		q, ok := quotes[ix.Code]
		if !ok || q.Last <= 0 {
			continue
		}
		f := IndexFact{Name: ix.Name, Symbol: ix.Symbol, Last: r2(q.Last), ChangePct: roundPtr(q.ChangePct)}
		h := indexHistory(ctx, db, market, ix.Symbol, tradeDate, 60)
		closes := []float64{}
		for _, b := range h {
			closes = append(closes, b.Close)
		}
		closes = append(closes, q.Last)
		n := len(closes)
		if n >= 20 {
			m := mean(closes[n-20:])
			f.MA20, f.VsMA20 = p2(m), p2((q.Last/m-1)*100)
		}
		if n >= 60 {
			m := mean(closes[n-60:])
			f.MA60, f.VsMA60 = p2(m), p2((q.Last/m-1)*100)
		}
		if n >= 10 {
			hi, lo := closes[0], closes[0]
			for _, c := range closes {
				hi, lo = math.Max(hi, c), math.Min(lo, c)
			}
			f.High60, f.Low60 = p2(hi), p2(lo)
			if hi > lo {
				f.Pos60 = p2((q.Last - lo) / (hi - lo) * 100)
			}
		}
		if n > 5 {
			f.Chg5 = p2((q.Last/closes[n-6] - 1) * 100)
		}
		if n > 20 {
			f.Chg20 = p2((q.Last/closes[n-21] - 1) * 100)
		}
		s.Indices = append(s.Indices, f)
	}

	// breadth & turnover
	b := Breadth{LimitLabel: mc.LimitLabel}
	changes := []float64{}
	total, upT := 0.0, 0.0
	for _, r := range rows {
		if r.Volume <= 0 && r.Turnover <= 0 {
			continue // 停牌/无成交
		}
		b.Total++
		changes = append(changes, r.ChangePct)
		switch {
		case r.ChangePct > 0:
			b.Advance++
			upT += r.Turnover
		case r.ChangePct < 0:
			b.Decline++
		default:
			b.Flat++
		}
		switch r.Limit {
		case 1:
			b.LimitUp++
		case -1:
			b.LimitDown++
		}
		if r.ChangePct >= 5 {
			b.BigUp++
		}
		if r.ChangePct <= -5 {
			b.BigDown++
		}
		total += r.Turnover
	}
	if b.Total > 0 {
		b.AdvanceRatio = r2(float64(b.Advance) / float64(b.Total) * 100)
		sort.Float64s(changes)
		b.MedianChange = r2(changes[len(changes)/2])
		b.MeanChange = r2(mean(changes))
	}
	if total > 0 {
		b.ProfitEffect = r2(upT / total * 100)
	}
	s.Breadth = b

	tf := TurnoverFact{Total: math.Round(total), Currency: mc.Currency}
	// PrevDayTotal: always query the immediately preceding trading day (< tradeDate)
	// with turnover_total > 0, regardless of is_final, so a demoted previous day
	// does not cause prevDayTotal to skip back 2 trading days.
	var prevDayDate string
	var prevDayVal float64
	hasPrevDayMeta := db.QueryRowContext(ctx,
		`SELECT trade_date, turnover_total FROM market_heat_snapshot_meta WHERE market=? AND trade_date<? AND turnover_total>0 ORDER BY trade_date DESC LIMIT 1`,
		market, tradeDate).Scan(&prevDayDate, &prevDayVal) == nil && prevDayVal > 0

	// avg5: prefer our own previous final snapshots, else DB daily estimate
	prevTotals := []float64{}
	rs, err := db.QueryContext(ctx, `SELECT turnover_total FROM market_heat_snapshot_meta WHERE market=? AND trade_date<? AND is_final=1 AND turnover_total>0 ORDER BY trade_date DESC LIMIT 5`, market, tradeDate)
	if err == nil {
		for rs.Next() {
			var v float64
			if rs.Scan(&v) == nil {
				prevTotals = append(prevTotals, v)
			}
		}
		_ = rs.Close()
	}
	if len(prevTotals) >= 3 {
		a := mean(prevTotals)
		tf.Avg5, tf.Avg5Source = &a, "snapshot"
		if hasPrevDayMeta {
			v := prevDayVal
			tf.PrevTotal = &v
		} else {
			tf.PrevTotal = &prevTotals[0]
		}
	} else if a, last, lastDate, ok := dbTurnoverAvg5(stats, rows, tradeDate, mc.VolUnit); ok {
		tf.Avg5, tf.Avg5Source = &a, "daily_kline_estimate"
		if hasPrevDayMeta && prevDayDate >= lastDate {
			v := prevDayVal
			tf.PrevTotal = &v
		} else {
			tf.PrevTotal = &last
		}
	} else if hasPrevDayMeta {
		v := prevDayVal
		tf.PrevTotal = &v
	}
	if tf.Avg5 != nil && *tf.Avg5 > 0 {
		tf.RatioAvg5 = p2((total / *tf.Avg5 - 1) * 100)
		if progress >= 0.05 {
			vp := intradayVolumeProgress(progress)
			tf.Pace = p2((total/(*tf.Avg5*vp) - 1) * 100)
		}
	}
	s.Turnover = tf

	// industries
	type agg struct {
		n, up, lim   int
		sum, wsum, t float64
		top          *Row
	}
	ag := map[string]*agg{}
	covered := 0
	for _, r := range rows {
		if r.Industry == "" || (r.Volume <= 0 && r.Turnover <= 0) {
			continue
		}
		covered++
		a := ag[r.Industry]
		if a == nil {
			a = &agg{}
			ag[r.Industry] = a
		}
		a.n++
		a.sum += r.ChangePct
		a.wsum += r.ChangePct * r.Turnover
		a.t += r.Turnover
		if r.ChangePct > 0 {
			a.up++
		}
		if r.Limit == 1 {
			a.lim++
		}
		if r.Turnover >= mc.LiquidMin/5 && (a.top == nil || r.ChangePct > a.top.ChangePct) {
			a.top = r
		}
	}
	if b.Total > 0 {
		s.IndustryCovered = r2(float64(covered) / float64(b.Total) * 100)
	}
	inds := []IndustryFact{}
	for name, a := range ag {
		if a.n < 5 {
			continue
		}
		f := IndustryFact{Name: name, Count: a.n, AvgChange: r2(a.sum / float64(a.n)), UpRatio: r2(float64(a.up) / float64(a.n) * 100), LimitUp: a.lim}
		if a.t > 0 {
			f.WeightedChange = r2(a.wsum / a.t)
		}
		if total > 0 {
			f.TurnoverShare = r2(a.t / total * 100)
		}
		if a.top != nil {
			f.TopName, f.TopChange = a.top.Name, r2(a.top.ChangePct)
		}
		inds = append(inds, f)
	}
	prevRank := map[string]int{}
	if prev != nil {
		for i, x := range prev.Leaders {
			prevRank[x.Name] = i + 1
		}
	}
	sort.Slice(inds, func(i, j int) bool { return inds[i].WeightedChange > inds[j].WeightedChange })
	for i := 0; i < len(inds) && i < 5; i++ {
		f := inds[i]
		if pr, ok := prevRank[f.Name]; ok {
			f.PrevRank = &pr
		}
		s.Leaders = append(s.Leaders, f)
	}
	for i := len(inds) - 1; i >= 0 && len(s.Laggards) < 5; i-- {
		s.Laggards = append(s.Laggards, inds[i])
	}
	byT := append([]IndustryFact(nil), inds...)
	sort.Slice(byT, func(i, j int) bool { return byT[i].TurnoverShare > byT[j].TurnoverShare })
	for i := 0; i < len(byT) && i < 5; i++ {
		s.Mainline = append(s.Mainline, byT[i])
	}

	// concentration & movers
	sorted := append([]*Row(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Turnover > sorted[j].Turnover })
	if total > 0 {
		t10, t50 := 0.0, 0.0
		for i, r := range sorted {
			if i < 10 {
				t10 += r.Turnover
			}
			if i < 50 {
				t50 += r.Turnover
			}
		}
		s.Top10Share, s.Top50Share = r2(t10/total*100), r2(t50/total*100)
	}
	if prev != nil && prev.Top50Share > 0 {
		v := prev.Top50Share
		s.PrevTop50Share = &v
	}
	for i := 0; i < len(sorted) && len(s.TurnoverLeaders) < 8; i++ {
		if isMicroPennyNoise(market, sorted[i]) {
			continue
		}
		s.TurnoverLeaders = append(s.TurnoverLeaders, mover(sorted[i]))
	}
	liquid := []*Row{}
	for _, r := range rows {
		if r.Turnover >= mc.LiquidMin && !isMicroPennyNoise(market, r) {
			liquid = append(liquid, r)
		}
	}
	sort.Slice(liquid, func(i, j int) bool { return liquid[i].ChangePct > liquid[j].ChangePct })
	for i := 0; i < len(liquid) && i < 8; i++ {
		s.Gainers = append(s.Gainers, mover(liquid[i]))
	}
	for i := len(liquid) - 1; i >= 0 && len(s.Losers) < 8; i-- {
		s.Losers = append(s.Losers, mover(liquid[i]))
	}
	spikes := []*Row{}
	for _, r := range liquid {
		if r.VolumeRatio != nil && *r.VolumeRatio >= 2.5 {
			spikes = append(spikes, r)
		}
	}
	sort.Slice(spikes, func(i, j int) bool { return *spikes[i].VolumeRatio > *spikes[j].VolumeRatio })
	for i := 0; i < len(spikes) && i < 8; i++ {
		s.VolumeSpikes = append(s.VolumeSpikes, mover(spikes[i]))
	}
	streak := []*Row{}
	near := []*Row{}
	for _, r := range liquid {
		if r.UpDays >= 3 {
			streak = append(streak, r)
		}
		if r.From52 != nil && *r.From52 >= -1 {
			near = append(near, r)
		}
	}
	sort.Slice(streak, func(i, j int) bool {
		if streak[i].UpDays != streak[j].UpDays {
			return streak[i].UpDays > streak[j].UpDays
		}
		return streak[i].Turnover > streak[j].Turnover
	})
	for i := 0; i < len(streak) && i < 6; i++ {
		s.StreakLeaders = append(s.StreakLeaders, mover(streak[i]))
	}
	s.New52wHigh = len(near)
	sort.Slice(near, func(i, j int) bool { return near[i].Turnover > near[j].Turnover })
	for i := 0; i < len(near) && i < 6; i++ {
		s.New52wHighList = append(s.New52wHighList, mover(near[i]))
	}

	// Five-dimensional heat score
	comp := map[string]float64{}
	comp["breadth"] = r2(b.AdvanceRatio)
	act := 50.0
	if tf.Avg5 != nil && *tf.Avg5 > 0 {
		act = activityScore(total, *tf.Avg5, progress, final)
	}
	comp["activity"] = r2(act)
	mom := 50.0
	if len(s.Indices) > 0 && s.Indices[0].ChangePct != nil {
		vol := barReturnStd(indexHistory(ctx, db, market, s.Indices[0].Symbol, tradeDate, 21))
		if vol < 0.1 {
			vol = 0.1
		}
		mom = clamp(50+*s.Indices[0].ChangePct/vol*12, 0, 100)
	}
	comp["momentum"] = r2(mom)
	str := 50.0
	if b.Total > 0 {
		breadthStrength := clamp(50+float64(b.Advance-b.Decline)/float64(b.Total)*50, 0, 100)
		str = clamp((b.ProfitEffect+breadthStrength)/2, 0, 100)
	}
	comp["strength"] = r2(str)
	structure := computeStructureScore(s.Indices, inds, b)
	comp["structure"] = r2(structure)
	weights := map[string]float64{"breadth": 0.25, "activity": 0.20, "momentum": 0.20, "strength": 0.20, "structure": 0.15}
	score := calcHeatScore(comp, weights)
	s.Heat = HeatFact{Score: r2(score), Components: comp, Weights: weights}
	applyHeatHistory(ctx, db, market, tradeDate, s)
	if len(s.Indices) > 0 {
		s.Heat.Divergences = detectDivergences(s.Indices[0], b, tf, final)
	}
	if prev != nil {
		ps := prev.Heat.Score
		d := r2(score - ps)
		s.Heat.PrevDate, s.Heat.PrevScore, s.Heat.Delta = prevDate, &ps, &d
		s.Heat.CompDelta = map[string]float64{}
		for k, v := range comp {
			s.Heat.CompDelta[k] = r2(v - prev.Heat.Components[k])
		}
	}
	s.Watch = watchFacts(s)
	return s
}

func barReturnStd(bars []bar) float64 {
	returns := make([]float64, 0, 20)
	for i := 1; i < len(bars); i++ {
		a, b := bars[i-1], bars[i]
		if a.Close <= 0 {
			continue
		}
		returns = append(returns, (b.Close/a.Close-1)*100)
	}
	if len(returns) > 20 {
		returns = returns[len(returns)-20:]
	}
	if len(returns) < 2 {
		return 1
	}
	m := mean(returns)
	v := 0.0
	for _, x := range returns {
		v += (x - m) * (x - m)
	}
	return math.Sqrt(v / float64(len(returns)-1))
}

// activityScore maps turnover pace against 5-day average onto [0, 100].
// During intraday sessions (!final), avg5 is scaled by intradayVolumeProgress(progress)
// so early-session snapshots are evaluated on volume pace rather than raw cumulative share.
func activityScore(total, avg5, progress float64, final bool) float64 {
	if avg5 <= 0 {
		return 50.0
	}
	denom := avg5
	if !final {
		denom *= intradayVolumeProgress(progress)
	}
	if denom <= 0 {
		return 50.0
	}
	ratio := math.Max(0.01, total/denom)
	return r2(100 / (1 + math.Exp(-1.5*math.Log(ratio))))
}

// detectDivergences identifies market-level breadth/volume divergences while
// keeping top divergence (index up, breadth weak) and bottom divergence
// (index down, breadth resilient) strictly mutually exclusive.
func detectDivergences(idx IndexFact, b Breadth, tf TurnoverFact, final bool) []string {
	if idx.ChangePct == nil {
		return nil
	}
	var out []string
	chg := *idx.ChangePct
	if chg > 0.8 && b.ProfitEffect < 40 && b.Decline > b.Advance {
		out = append(out, "赚指数不赚钱顶背离")
	} else if chg < -0.8 && b.ProfitEffect > 55 && b.Advance > b.Decline && b.BigUp >= b.BigDown {
		out = append(out, "恐慌衰竭底背离")
	}
	volDelta := tf.RatioAvg5
	if !final && tf.Pace != nil {
		volDelta = tf.Pace
	}
	if idx.Chg20 != nil && *idx.Chg20 > 0 && idx.Pos60 != nil && *idx.Pos60 >= 90 && volDelta != nil && *volDelta < -10 {
		out = append(out, "缩量新高")
	}
	return out
}

// isMicroPennyNoise identifies US micro-cap penny stocks (< $1 or abnormal turnover spikes)
// that distort hot/gainer boards. Note: r.Last > 0 guards unit-test fixtures that omit Last.
func isMicroPennyNoise(market string, r *Row) bool {
	if market != "US" || r == nil {
		return false
	}
	if r.Last > 0 && r.Last < 1.0 {
		return true
	}
	if r.TurnoverRate != nil && !math.IsNaN(*r.TurnoverRate) && !math.IsInf(*r.TurnoverRate, 0) {
		tr := *r.TurnoverRate
		if r.Last > 0 && r.Last < 2.0 && tr > 200 {
			return true
		}
		if tr > 500 && (r.MarketCap == nil || *r.MarketCap < 5e7) {
			return true
		}
	}
	return false
}

// computeStructureScore blends continuous index trend strength (MA20 deviation + 60-day range position)
// with market-wide sector/breadth participation to avoid binary 0/100 jumps from 3-index threshold counts.
func computeStructureScore(indices []IndexFact, inds []IndustryFact, b Breadth) float64 {
	var idxSum float64
	var idxCnt int
	for _, ix := range indices {
		var parts, wSum float64
		if ix.VsMA20 != nil {
			maScore := clamp(50+*ix.VsMA20*8, 0, 100)
			parts += maScore * 0.6
			wSum += 0.6
		}
		if ix.Pos60 != nil {
			parts += clamp(*ix.Pos60, 0, 100) * 0.4
			wSum += 0.4
		}
		if wSum > 0 {
			idxSum += parts / wSum
			idxCnt++
		}
	}
	hasIdx := idxCnt > 0
	idxScore := 50.0
	if hasIdx {
		idxScore = idxSum / float64(idxCnt)
	}

	hasInner := false
	innerScore := 50.0
	if len(inds) > 0 {
		upInds := 0
		for _, ind := range inds {
			if ind.WeightedChange > 0 || (ind.WeightedChange == 0 && ind.AvgChange > 0) {
				upInds++
			}
		}
		indRatio := float64(upInds) / float64(len(inds)) * 100
		if b.Total > 0 {
			innerScore = 0.6*indRatio + 0.4*clamp(b.AdvanceRatio, 0, 100)
		} else {
			innerScore = indRatio
		}
		hasInner = true
	} else if b.Total > 0 {
		innerScore = clamp(b.AdvanceRatio, 0, 100)
		hasInner = true
	}

	switch {
	case hasIdx && hasInner:
		return r2(clamp(0.5*idxScore+0.5*innerScore, 0, 100))
	case hasIdx:
		return r2(clamp(idxScore, 0, 100))
	case hasInner:
		return r2(clamp(innerScore, 0, 100))
	default:
		return 50.0
	}
}

func applyHeatHistory(ctx context.Context, db *sql.DB, market, tradeDate string, s *Summary) {
	rows, err := db.QueryContext(ctx, `SELECT heat_score FROM market_heat_snapshot_meta WHERE market=? AND trade_date<? AND is_final=1 AND heat_score>0 AND total>0 ORDER BY trade_date DESC LIMIT 119`, market, tradeDate)
	if err != nil {
		return
	}
	defer rows.Close()
	history := []float64{s.Heat.Score}
	for rows.Next() {
		var score float64
		if rows.Scan(&score) == nil {
			history = append(history, score)
		}
	}
	if len(history) < 20 {
		return
	}
	avg := mean(history)
	variance := 0.0
	below := 0
	for _, value := range history {
		variance += (value - avg) * (value - avg)
		if value <= s.Heat.Score {
			below++
		}
	}
	std := math.Sqrt(variance / float64(len(history)))
	if std > 0 {
		z := r2((s.Heat.Score - avg) / std)
		s.Heat.ZScore = &z
	}
	pct := r2(float64(below-1) / float64(len(history)-1) * 100)
	s.Heat.Pctile = &pct
	s.Heat.Regime = classifyHeatRegime(pct)
}

func calcHeatScore(components, weights map[string]float64) float64 {
	score := 0.0
	for name, weight := range weights {
		score += components[name] * weight
	}
	return r2(score)
}

func classifyHeatRegime(percentile float64) string {
	switch {
	case percentile >= 90:
		return "过热"
	case percentile >= 75:
		return "活跃"
	case percentile <= 10:
		return "冰点"
	case percentile <= 25:
		return "偏冷"
	default:
		return "中性"
	}
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t / float64(len(v))
}

// dbTurnoverAvg5 estimates the market's daily turnover from close*volume of
// the last 5 well-covered DB dates before tradeDate, returning (avg5, prevDayTotal, prevDayDate, ok).
func dbTurnoverAvg5(stats map[string]symStats, rows []*Row, tradeDate string, unit float64) (float64, float64, string, bool) {
	sum, cnt := map[string]float64{}, map[string]int{}
	for _, r := range rows {
		st, ok := stats[r.Symbol]
		if !ok {
			continue
		}
		u := unit
		// vendor volume units differ per board (CN STAR 688/689 reports
		// shares, the rest lots); infer from today's turnover/(price*volume).
		if r.Turnover > 0 && r.Volume > 0 && r.Last > 0 {
			if k := r.Turnover / (r.Last * r.Volume); k < 10 {
				u = 1
			} else {
				u = 100
			}
		}
		for _, b := range st.Bars {
			if b.Date < tradeDate {
				sum[b.Date] += b.Close * b.Volume * u
				cnt[b.Date]++
			}
		}
	}
	maxc := 0
	for _, c := range cnt {
		if c > maxc {
			maxc = c
		}
	}
	dates := []string{}
	for d, c := range cnt {
		if float64(c) >= 0.8*float64(maxc) {
			dates = append(dates, d)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dates)))
	if len(dates) < 3 {
		return 0, 0, "", false
	}
	if len(dates) > 5 {
		dates = dates[:5]
	}
	t := 0.0
	for _, d := range dates {
		t += sum[d]
	}
	return t / float64(len(dates)), sum[dates[0]], dates[0], true
}
