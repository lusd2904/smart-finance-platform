package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

// 智能选股：按「市场 + 版本(盘中 slot / 收盘)」预计算并存库，页面只读库。
// payload: market=CN|HK|US（空=三市场各跑一次，手动按钮用）
//          session=intraday|close, slot=本地时间 HH:MM（盘中版本号）
//          localTime=HH:MM（可选，美股双 UTC cron 的夏令时门禁）
//          tradeDate=YYYY-MM-DD（可选，补跑指定交易日，跳过门禁）
//          useAi=true|false, aiConcurrency=N（默认 2）

var marketTZName = map[string]string{"CN": "Asia/Shanghai", "HK": "Asia/Hong_Kong", "US": "America/New_York"}

const (
	pickSnapshotTop     = 50
	pickAIConcurrency   = 2
	pickNewsConcurrency = 4
	pickIntradayMaxLag  = 30 * time.Minute
	pickLocalTimeWindow = 25 * time.Minute
)

type pickSpec struct {
	Market      string
	Session     string // intraday | close
	Slot        string // intraday: HH:MM (market local); close: ""
	TradeDate   string
	Trigger     string
	ScoringMode string
	UseAI       bool
	AIConc      int
}

type heatMeta struct {
	TradeDate string
	SnapTime  string
	Final     bool
	HeatScore *float64
	Summary   map[string]interface{}
}

func recallChannelsFor(symbol string, groups ...[]market.Candidate) []string {
	names := []string{"heat", "featured", "ml", "fundamental", "absaCatalyst"}
	out := []string{}
	for i, g := range groups {
		for _, c := range g {
			if c.Symbol == symbol {
				out = append(out, names[i])
				break
			}
		}
	}
	return out
}

type pickP4RecallMeta struct {
	Score    float64
	Channels []string
}

// pickP4WeightedRRF fuses independently ranked recall channels and reserves
// minimum slots for the four primary channels before filling by fused score.
func pickP4WeightedRRF(groups map[string][]market.Candidate, cap int) ([]market.Candidate, map[string]pickP4RecallMeta) {
	if cap <= 0 {
		cap = 140
	}
	weights := map[string]float64{"heat": 1, "ml": 1.3, "fundamental": 1.2, "catalyst": 1.2, "featured": .8}
	quotas := map[string]int{"heat": 35, "ml": 20, "fundamental": 15, "catalyst": 15}
	byKey := map[string]market.Candidate{}
	meta := map[string]pickP4RecallMeta{}
	for _, channel := range []string{"heat", "featured", "ml", "fundamental", "catalyst"} {
		for rank, cand := range groups[channel] {
			key := pickSymbolKey(cand.Market, cand.Symbol)
			if key == "" {
				continue
			}
			byKey[key] = cand
			m := meta[key]
			m.Score += weights[channel] / float64(60+rank+1)
			m.Channels = appendUniqueTag(m.Channels, channel)
			meta[key] = m
		}
	}
	selected := make([]market.Candidate, 0, cap)
	used := map[string]bool{}
	appendChannel := func(channel string, n int) {
		for _, cand := range groups[channel] {
			key := pickSymbolKey(cand.Market, cand.Symbol)
			if key == "" || used[key] {
				continue
			}
			used[key] = true
			selected = append(selected, cand)
			if n--; n <= 0 || len(selected) >= cap {
				return
			}
		}
	}
	for _, channel := range []string{"heat", "ml", "fundamental", "catalyst"} {
		appendChannel(channel, quotas[channel])
	}
	remaining := make([]market.Candidate, 0, len(byKey))
	for key, cand := range byKey {
		if !used[key] {
			remaining = append(remaining, cand)
		}
	}
	sort.SliceStable(remaining, func(i, j int) bool {
		return meta[pickSymbolKey(remaining[i].Market, remaining[i].Symbol)].Score > meta[pickSymbolKey(remaining[j].Market, remaining[j].Symbol)].Score
	})
	for _, cand := range remaining {
		if len(selected) >= cap {
			break
		}
		selected = append(selected, cand)
	}
	// Preserve the heat-channel floor even when another recall channel
	// consumed overlapping symbols during quota allocation.
	if len(selected) < quotas["heat"] {
		for _, cand := range groups["heat"] {
			if len(selected) >= quotas["heat"] || len(selected) >= cap {
				break
			}
			key := pickSymbolKey(cand.Market, cand.Symbol)
			if key == "" {
				continue
			}
			if !used[key] {
				used[key] = true
			}
			selected = append(selected, cand)
		}
	}
	return selected, meta
}

func appendUniqueTag(tags []string, tag string) []string {
	for _, existing := range tags {
		if existing == tag {
			return tags
		}
	}
	return append(tags, tag)
}

func capTargetWeight(metrics map[string]interface{}, cap float64) {
	current := floatFrom(metrics["maxTargetWeightCap"])
	if current <= 0 || current > cap {
		metrics["maxTargetWeightCap"] = cap
	}
}

func pickP4ATRLevels(price, atr, distanceLow20, distanceHigh20 float64, regime factor.RegimeState) map[string]interface{} {
	if price <= 0 || atr <= 0 {
		return map[string]interface{}{}
	}
	stopMult, tpMult := 1.5, 2.0
	switch regime.Regime {
	case factor.RegimeBear:
		stopMult, tpMult = 1, 1.5
	case factor.RegimeLowVolTrend:
		stopMult, tpMult = 1.8, 2.5
	}
	stop := price - atr*stopMult
	if distanceLow20 < 0 {
		low := price * (1 + distanceLow20/100)
		if low > stop {
			stop = low
		}
	}
	if stop <= 0 || stop >= price {
		stop = price - atr*stopMult
	}
	tp1 := price + atr*tpMult
	if distanceHigh20 > 0 {
		high := price * (1 + distanceHigh20/100)
		if high < tp1 && high > price {
			tp1 = high
		}
	}
	tp2 := price + atr*tpMult*1.6
	rr := 0.0
	if price > stop {
		rr = (tp2 - price) / (price - stop)
	}
	return map[string]interface{}{"atrStopLoss": stop, "atrTakeProfit1": tp1, "atrTakeProfit2": tp2, "rr20": rr}
}

func pickP4SectorOverlay(industry string, sectorChange, marketChange, breadth, heatMomentum float64, regime factor.RegimeState) float64 {
	if strings.TrimSpace(industry) == "" {
		return 0
	}
	strength := (sectorChange-marketChange)*0.45 + (breadth-0.5)*5 + heatMomentum*0.15
	if regime.Regime == factor.RegimeBear {
		strength *= 0.5
	}
	return math.Max(-3.5, math.Min(3.5, strength))
}

func pickP4Attribution(score factor.Score) map[string]interface{} {
	type part struct {
		name  string
		value float64
	}
	parts := []part{{"trend", score.Trend}, {"priceAction", score.PriceAction}, {"momentum", score.Momentum}, {"breakout", score.Breakout}, {"volumeFlow", score.VolumeFlow}, {"reversion", score.Reversion}, {"volatility", score.Volatility}, {"liquidity", score.Liquidity}}
	if score.Fundamental != nil {
		parts = append(parts, part{"fundamental", *score.Fundamental})
	}
	if score.Sentiment != nil {
		parts = append(parts, part{"sentiment", *score.Sentiment})
	}
	if score.SectorFlow != nil {
		parts = append(parts, part{"sectorFlow", *score.SectorFlow})
	}
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].value > parts[j].value })
	positive, negative := []map[string]interface{}{}, []map[string]interface{}{}
	for _, p := range parts {
		if p.value > 0 && len(positive) < 3 {
			positive = append(positive, map[string]interface{}{"factor": p.name, "contribution": p.value})
		}
	}
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].value < parts[j].value })
	for _, p := range parts {
		if p.value < 0 && len(negative) < 2 {
			negative = append(negative, map[string]interface{}{"factor": p.name, "contribution": p.value})
		}
	}
	return map[string]interface{}{"positive": positive, "negative": negative}
}

func pickP4DecideAfterBlend(score factor.Score, finalPickScore float64) factor.Decision {
	score.Total = finalPickScore
	return factor.DecideSignal(score, "balanced", nil)
}

func applyPickRiskCaps(scored []map[string]interface{}, earnings map[string]string, mkt string) int {
	count := 0
	liquidityThreshold := map[string]float64{"US": 8_000_000, "HK": 15_000_000, "CN": 60_000_000}[mkt]
	for _, row := range scored {
		metrics, _ := row["metrics"].(map[string]interface{})
		if metrics == nil {
			metrics = map[string]interface{}{}
		}
		symbol := stringFrom(row["symbol"])
		date, hasEarnings := earnings[strings.ToUpper(symbol)]
		if !hasEarnings {
			date, hasEarnings = earnings[pickSymbolKey(mkt, symbol)]
		}
		if hasEarnings {
			row["upcomingEarningsRisk"] = true
			metrics["upcomingEarningsDate"] = date
			capTargetWeight(metrics, 0.12)
			tags, _ := row["tags"].([]string)
			tags = appendUniqueTag(tags, "财报临近控仓")
			row["tags"] = tags
			row["indicatorReview"] = strings.Join(tags, "、")
			note := "未来2日内临近财报披露，已自动收紧单票仓位上限"
			warning := strings.TrimSpace(stringFrom(row["riskWarning"]))
			if warning == "" || warning == "无" {
				row["riskWarning"] = note
			} else if !strings.Contains(warning, note) {
				row["riskWarning"] = warning + "；" + note
			}
			count++
		}
		liquidity := floatFrom(metrics["liquidityAvg20"])
		if liquidityThreshold > 0 && liquidity > 0 && liquidity < liquidityThreshold {
			capTargetWeight(metrics, 0.10)
			if floatFrom(metrics["maxTargetWeightCap"]) == 0.10 {
				metrics["liquidityCapped"] = true
			}
		}
		row["metrics"] = metrics
	}
	return count
}

func marketNow(mkt string) time.Time {
	loc, err := time.LoadLocation(marketTZName[mkt])
	if err != nil {
		return nowBeijing()
	}
	return time.Now().In(loc)
}

// pickRefTime 定时任务的参考时刻：入队时间（scheduler 触发时刻），排队超过 6 小时或缺失则用当前时间。
func pickRefTime(payload map[string]interface{}, mkt string) time.Time {
	now := marketNow(mkt)
	raw := strings.TrimSpace(stringFrom(payload["_enqueuedAt"]))
	if raw == "" {
		return now
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, time.UTC) // scheduler 与 worker 容器均为 UTC
	if err != nil {
		return now
	}
	if d := time.Since(t); d < -5*time.Minute || d > 6*time.Hour {
		return now
	}
	return t.In(now.Location())
}

func (s *Service) RunStockPick(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	trigger := stringFrom(payload["trigger"])
	if trigger == "" {
		trigger = "schedule"
	}
	useAI := boolFrom(payload["useAi"], true)
	scoringModeOverride := strings.TrimSpace(stringFrom(payload["scoringMode"]))
	conc := int(intFrom(payload["aiConcurrency"]))
	if conc <= 0 || conc > 4 {
		conc = pickAIConcurrency
	}
	mkt := strings.ToUpper(strings.TrimSpace(stringFrom(payload["market"])))
	if mkt == "" || mkt == "ALL" {
		// 手动/旧版调用：三市场各跑一版（开盘中=盘中当前时刻，否则=最近交易日收盘版）
		runs := []interface{}{}
		var firstErr error
		for _, m := range marketsAll {
			spec, err := s.autoPickSpec(ctx, m, trigger, useAI, conc)
			if err != nil {
				runs = append(runs, map[string]interface{}{"market": m, "skipped": true, "reason": err.Error()})
				continue
			}
			spec.ScoringMode = scoringModeOverride
			res, err := s.runStockPickMarket(ctx, spec)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				runs = append(runs, map[string]interface{}{"market": m, "error": err.Error()})
				continue
			}
			runs = append(runs, res)
		}
		return map[string]interface{}{"runs": runs}, firstErr
	}
	if _, ok := marketTZName[mkt]; !ok {
		return nil, jobspec.Permanent(fmt.Errorf("unsupported market %q", mkt))
	}
	session := strings.ToLower(stringFrom(payload["session"]))
	if session != "intraday" {
		session = "close"
	}
	spec := pickSpec{Market: mkt, Session: session, Trigger: trigger, ScoringMode: scoringModeOverride, UseAI: useAI, AIConc: conc,
		TradeDate: strings.TrimSpace(stringFrom(payload["tradeDate"]))}
	if session == "intraday" {
		spec.Slot = strings.TrimSpace(stringFrom(payload["slot"]))
		if spec.Slot == "" {
			spec.Slot = pickRefTime(payload, mkt).Format("15:04")
		}
	}
	if spec.TradeDate == "" {
		// 定时触发门禁：时区时段（夏令时）+ 当日是否交易（节假日）
		ref := pickRefTime(payload, mkt)
		if lt := strings.TrimSpace(stringFrom(payload["localTime"])); lt != "" && !nearLocalTime(ref, lt) {
			return skipPick(spec, fmt.Sprintf("触发时本地时间 %s 不在 %s 附近（夏令时另一档 cron，跳过）", ref.Format("15:04"), lt)), nil
		}
		today := ref.Format("2006-01-02")
		meta, err := s.latestHeatMeta(ctx, mkt, "")
		if err != nil {
			return nil, err
		}
		if meta == nil || meta.TradeDate != today {
			return skipPick(spec, "今日无当日行情快照，按休市处理"), nil
		}
		if session == "intraday" {
			if st, err := time.ParseInLocation("2006-01-02 15:04:05", meta.SnapTime, beijingLoc()); err == nil && time.Since(st) > pickIntradayMaxLag {
				return skipPick(spec, "盘中快照超过30分钟未更新，跳过"), nil
			}
		}
		spec.TradeDate = today
	}
	return s.runStockPickMarket(ctx, spec)
}

func beijingLoc() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

func nearLocalTime(now time.Time, hhmm string) bool {
	t, err := time.ParseInLocation("15:04", hhmm, now.Location())
	if err != nil {
		return true
	}
	target := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
	d := now.Sub(target)
	if d < 0 {
		d = -d
	}
	return d <= pickLocalTimeWindow
}

func skipPick(spec pickSpec, reason string) map[string]interface{} {
	slog.Info("stock pick skipped", "market", spec.Market, "session", spec.Session, "slot", spec.Slot, "reason", reason)
	return map[string]interface{}{"market": spec.Market, "session": spec.Session, "slot": spec.Slot, "skipped": true, "reason": reason}
}

func (s *Service) autoPickSpec(ctx context.Context, mkt, trigger string, useAI bool, conc int) (pickSpec, error) {
	meta, err := s.latestHeatMeta(ctx, mkt, "")
	if err != nil {
		return pickSpec{}, err
	}
	if meta == nil {
		return pickSpec{}, fmt.Errorf("无行情快照")
	}
	now := marketNow(mkt)
	spec := pickSpec{Market: mkt, Trigger: trigger, UseAI: useAI, AIConc: conc, TradeDate: meta.TradeDate, Session: "close"}
	if meta.TradeDate == now.Format("2006-01-02") && market.IsInSession(mkt, time.Now()) {
		spec.Session = "intraday"
		spec.Slot = now.Format("15:04")
	}
	return spec, nil
}

func (s *Service) latestHeatMeta(ctx context.Context, mkt, tradeDate string) (*heatMeta, error) {
	q := `SELECT trade_date, DATE_FORMAT(snap_time,'%Y-%m-%d %H:%i:%s'), is_final, heat_score, summary_json
FROM market_heat_snapshot_meta WHERE market = ?`
	args := []interface{}{mkt}
	if tradeDate != "" {
		q += ` AND trade_date = ?`
		args = append(args, tradeDate)
	}
	q += ` ORDER BY trade_date DESC LIMIT 1`
	var td, snap, summary sql.NullString
	var final sql.NullInt64
	var heat sql.NullFloat64
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&td, &snap, &final, &heat, &summary)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m := &heatMeta{TradeDate: td.String, SnapTime: snap.String, Final: final.Int64 == 1, Summary: map[string]interface{}{}}
	if heat.Valid {
		v := heat.Float64
		m.HeatScore = &v
	}
	_ = json.Unmarshal([]byte(summary.String), &m.Summary)
	return m, nil
}

type snapRow struct {
	Symbol, Name, Industry                  string
	Last, Prev, Volume, Chg, Cap, HeatScore float64
}

func (s *Service) loadPickSnapshot(ctx context.Context, mkt, tradeDate string, symbols []string) (map[string]snapRow, []market.Candidate, error) {
	out := map[string]snapRow{}
	top := []market.Candidate{}
	minPrice := 1.0
	if mkt == "CN" {
		minPrice = 2
	}
	scan := func(rows *sql.Rows, collectTop bool) error {
		defer rows.Close()
		for rows.Next() {
			var sym, name, ind sql.NullString
			var last, prev, vol, chg, mcap, heat sql.NullFloat64
			if err := rows.Scan(&sym, &name, &ind, &last, &prev, &vol, &chg, &mcap, &heat); err != nil {
				return err
			}
			r := snapRow{Symbol: sym.String, Name: name.String, Industry: strings.TrimSpace(ind.String), Last: last.Float64, Prev: prev.Float64, Volume: vol.Float64, Chg: chg.Float64, Cap: mcap.Float64, HeatScore: heat.Float64}
			out[pickSymbolKey(mkt, r.Symbol)] = r
			if collectTop {
				if mkt == "CN" && strings.Contains(strings.ToUpper(r.Name), "ST") {
					continue
				}
				if len(top) < pickSnapshotTop {
					top = append(top, market.Candidate{Symbol: r.Symbol, Name: r.Name, Market: mkt, Category: "listed"})
				}
			}
		}
		return rows.Err()
	}
	// market_heat_snapshot 仅含 last/prev_close/volume/change_pct/market_cap/heat_score 等列（无 open/high/low 列）。
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, name, IFNULL(industry,''), last, prev_close, volume, change_pct, IFNULL(market_cap,0), IFNULL(heat_score,0) FROM market_heat_snapshot
WHERE market = ? AND trade_date = ? AND last >= ? AND turnover > 0
ORDER BY turnover DESC LIMIT 80`, mkt, tradeDate, minPrice)
	if err != nil {
		return nil, nil, err
	}
	if err := scan(rows, true); err != nil {
		return nil, nil, err
	}
	missing := []interface{}{}
	for _, sym := range symbols {
		if _, ok := out[sym]; !ok && !strings.HasPrefix(sym, "^") {
			missing = append(missing, sym)
		}
	}
	if len(missing) > 0 {
		args := append([]interface{}{mkt, tradeDate}, missing...)
		rows, err := s.db.QueryContext(ctx, `
SELECT symbol, name, IFNULL(industry,''), last, prev_close, volume, change_pct, IFNULL(market_cap,0), IFNULL(heat_score,0) FROM market_heat_snapshot
WHERE market = ? AND trade_date = ? AND symbol IN (?`+strings.Repeat(",?", len(missing)-1)+`)`, args...)
		if err != nil {
			return nil, nil, err
		}
		if err := scan(rows, false); err != nil {
			return nil, nil, err
		}
	}
	return out, top, nil
}

// pickMarketSentimentStaleReview 市场级舆情过期（含无数据）时每只股票 sentimentReview 的文案。
const pickMarketSentimentStaleReview = "市场舆情数据已过期"

// pickMarketSentiment 从 loadLatestSentiment 的结果取该市场原始舆情分与 sentimentReview 文案。
// 过期（含无数据；缺 stale 字段时 fail-closed 视为过期）：sentRaw=nil 按中性处理，review 改为过期提示；
// 不过期：与原逻辑一致，sentRaw 取 SentimentField[mkt]，review 取 summary。ageMin 缺失记 -1。
func pickMarketSentiment(sentiment map[string]interface{}, mkt string) (sentRaw *float64, review string, stale bool, ageMin int) {
	stale = boolFrom(sentiment["stale"], true)
	ageMin = -1
	if v, ok := sentiment["ageMin"].(int); ok {
		ageMin = v
	}
	if stale {
		return nil, pickMarketSentimentStaleReview, true, ageMin
	}
	if v, ok := sentiment[market.SentimentField[mkt]].(float64); ok {
		sentRaw = &v
	} else if v, ok := sentiment[market.SentimentField[mkt]].(int); ok {
		f := float64(v)
		sentRaw = &f
	}
	return sentRaw, stringFrom(sentiment["summary"]), false, ageMin
}

func (s *Service) runStockPickMarket(ctx context.Context, spec pickSpec) (_ map[string]interface{}, retErr error) {
	started := time.Now()
	mkt := spec.Market
	meta, err := s.latestHeatMeta(ctx, mkt, spec.TradeDate)
	if err != nil {
		return nil, err
	}
	sentiment, err := s.loadLatestSentiment(ctx, mkt, spec.TradeDate)
	if err != nil {
		return nil, err
	}
	indices := []map[string]interface{}{}
	var idxChg *float64
	progress := interface{}(nil)
	if meta != nil {
		if arr, ok := meta.Summary["indices"].([]interface{}); ok {
			for _, it := range arr {
				if m, ok := it.(map[string]interface{}); ok {
					item := map[string]interface{}{"market": mkt, "name": m["name"], "symbol": m["symbol"], "last": m["last"], "changePct": m["changePct"]}
					indices = append(indices, item)
					if v, ok := m["changePct"].(float64); ok && idxChg == nil {
						vv := v
						idxChg = &vv
					}
				}
			}
		}
		progress = meta.Summary["sessionProgressPct"]
	}
	heatScore := (*float64)(nil)
	if meta != nil {
		heatScore = meta.HeatScore
	}
	label := marketLabels[mkt]
	verLabel := "收盘"
	if spec.Session == "intraday" {
		verLabel = "盘中 " + spec.Slot
	}
	openMarkets := []string{}
	if spec.Session == "intraday" {
		openMarkets = []string{mkt}
	}
	mood := moodPayload{
		OpenMarkets: openMarkets,
		Sentiment:   sentiment,
		Heat:        map[string]map[string]interface{}{mkt: {"market": mkt, "tradeDate": spec.TradeDate, "heatScore": derefOrNil(heatScore)}},
		Indices:     indices,
		Hint:        fmt.Sprintf("%s %s %s 版", label, spec.TradeDate, verLabel),
		Sessions:    market.ListSessionStatus(time.Now()),
	}
	if heatScore != nil {
		mood.Heat[mkt]["heatScore"] = *heatScore
	}
	extra := map[string]interface{}{"market": mkt, "session": spec.Session, "slot": spec.Slot, "progressPct": progress}
	sentRaw, sentReview, sentStale, sentAgeMin := pickMarketSentiment(sentiment, mkt)
	extra["marketSentimentStale"] = sentStale
	extra["marketSentimentAgeMin"] = sentAgeMin
	if meta != nil {
		extra["snapTime"] = meta.SnapTime
		extra["snapFinal"] = meta.Final
	}
	pickID, err := s.upsertStockPickRun(ctx, spec, mood, extra, "running", "计算中", 0, 0, 0, 0, 0, nil)
	if err != nil {
		return nil, err
	}
	// 已写入 status=running：此后任何出错返回都把这条 run 回写为 failed，避免永远停在「计算中」。
	defer func() {
		if shouldMarkStockPickRunFailed(pickID, retErr) {
			s.markStockPickRunFailed(ctx, pickID, retErr)
		}
	}()

	// 候选：热度、重点池、ML、基本面和 ABSA 催化多通道召回。
	featured := featuredForMarket(mkt)
	featSyms := []string{}
	for _, c := range featured {
		featSyms = append(featSyms, c.Symbol)
	}
	snaps, top, err := s.loadPickSnapshot(ctx, mkt, spec.TradeDate, featSyms)
	if err != nil {
		return nil, err
	}
	if len(top) == 0 {
		top, err = s.listTop50(ctx, mkt, spec.TradeDate)
		if err != nil {
			return nil, err
		}
	}
	rollout := s.loadPickRolloutConfig(ctx, mkt, "stock_pick_ml")
	mlEvalMeta := s.loadPickMLEvalMeta(ctx, mkt, spec.TradeDate)
	var mlPool []market.Candidate
	if mlEvalMeta.GatePassed && rollout.Mode == "active" {
		mlPool = s.loadTopMLSymbols(ctx, mkt, spec.TradeDate, 30)
	}
	fundPool := s.loadFundamentalRecallSymbols(ctx, mkt, spec.TradeDate, 20)
	catalystPool := s.loadABSACatalystRecallSymbols(ctx, mkt, spec.TradeDate, 20)
	candidates, rrfMeta := pickP4WeightedRRF(map[string][]market.Candidate{"heat": top, "featured": featured, "ml": mlPool, "fundamental": fundPool, "catalyst": catalystPool}, 140)
	channelCounts := map[string]int{"heat": len(top), "featured": len(featured), "ml": len(mlPool), "fundamental": len(fundPool), "absaCatalyst": len(catalystPool)}
	extra["recallChannels"] = channelCounts
	mlPoolSet := map[string]bool{}
	for _, c := range mlPool {
		mlPoolSet[c.Symbol] = true
	}
	symbols := []string{}
	for _, c := range candidates {
		symbols = append(symbols, c.Symbol)
	}
	// Recall channels may add symbols absent from the initial snapshot query.
	// Refresh all selected names/prices before any intraday availability filter.
	if refreshed, _, refreshErr := s.loadPickSnapshot(ctx, mkt, spec.TradeDate, symbols); refreshErr == nil {
		for sym, row := range refreshed {
			snaps[sym] = row
		}
	}
	var degradedReasons []string
	highRiskBlocks, hrErr := s.loadHighRiskEventBlocksWithErr(ctx, mkt, symbols, spec.TradeDate)
	if hrErr != nil {
		degradedReasons = append(degradedReasons, "high_risk_table_unavailable")
	}
	klineMap, err := s.loadKlines(ctx, mkt, symbols)
	if err != nil {
		return nil, err
	}
	indexBars := []factor.Bar{}
	if benches := marketBenchmarks[mkt]; len(benches) > 0 {
		if indexMap, indexErr := s.loadKlines(ctx, mkt, []string{benches[0].Symbol}); indexErr == nil {
			indexBars = indexMap[pickSymbolKey(mkt, benches[0].Symbol)]
		}
	}
	mktSent100 := market.NormalizeSentiment(sentRaw)
	progressPct := floatFrom(progress)
	indexOpen := idxChg != nil
	exposure := market.ExposureScale(heatScore, idxChg, indexOpen)
	buyTh := market.BuyThresholdForExposure(exposure)
	symSent, err := s.loadSymbolSentiment(ctx, mkt, symbols, spec.TradeDate)
	if err != nil {
		if !isMissingPickTableErr(err) {
			return nil, fmt.Errorf("loadSymbolSentiment: %w", err)
		}
		slog.Warn("loadSymbolSentiment", "market", mkt, "err", err)
		symSent = map[string]float64{}
	}
	symEventRatio, err := s.loadSymbolNewsEventRatiosWithErr(ctx, mkt, symbols, spec.TradeDate)
	if err != nil {
		if !isMissingPickTableErr(err) {
			return nil, fmt.Errorf("loadSymbolNewsEventRatios: %w", err)
		}
		slog.Warn("loadSymbolNewsEventRatios", "market", mkt, "err", err)
		symEventRatio = map[string]float64{}
	}
	pm := s.activePickModel(ctx, mkt)

	scoringMode := strings.TrimSpace(spec.ScoringMode)
	if scoringMode == "" {
		scoringMode = pm.ScoringMode
	}
	if scoringMode == "" {
		scoringMode = factor.ModeCSNeutralV1
	}
	if strings.EqualFold(scoringMode, "legacy") {
		scoringMode = factor.ModeLegacy
	} else {
		scoringMode = factor.ModeCSNeutralV1
	}
	effWeights, prunedFactors := resolvePickMultiWeights(ctx, s.db, mkt, pm, scoringMode)
	regime := s.detectPickRegime(ctx, mkt, spec.TradeDate, snaps, heatScore)
	effWeights = factor.ApplyRegimeToWeights(effWeights, regime)
	if regime.ExposureMultiplier > 0 && regime.ExposureMultiplier < exposure {
		exposure = math.Round(regime.ExposureMultiplier*100) / 100
		buyTh = market.BuyThresholdForExposure(exposure)
	}
	macroEvents, macroScale := pickP5MacroDefense(ctx, s.db, mkt, spec.TradeDate)
	if macroScale < 1 {
		exposure = math.Round(exposure*macroScale*100) / 100
		buyTh = market.BuyThresholdForExposure(exposure)
	}

	indMap := s.loadPickIndustries(ctx, mkt, symbols)
	p5Signals := s.pickP5LoadSignals(ctx, mkt, symbols, spec.TradeDate)
	researchMap, rrErr := s.loadPickResearchRatingsWithErr(ctx, mkt, symbols, spec.TradeDate)
	if rrErr != nil {
		degradedReasons = append(degradedReasons, "research_ratings_load_error")
	}
	extSentMap, esErr := s.loadPickExtendedSentimentWithErr(ctx, mkt, symbols, spec.TradeDate)
	if esErr != nil {
		degradedReasons = append(degradedReasons, "extended_sentiment_load_error")
	}
	heatAnomMap, haErr := s.loadPickHeatAnomaliesWithErr(ctx, mkt, symbols, spec.TradeDate)
	if haErr != nil {
		degradedReasons = append(degradedReasons, "heat_anomaly_load_error")
	}
	secAvgChg, secAvgHeat := computeSectorSnapAverages(snaps)
	sectorOverlays := s.loadPickSectorOverlay(ctx, mkt, spec.TradeDate, snaps, regime)
	marketChange, up, total := 0.0, 0.0, 0.0
	for _, snap := range snaps {
		marketChange += snap.Chg
		total++
		if snap.Chg > 0 {
			up++
		}
	}
	if total > 0 {
		marketChange /= total
	}
	for industry, change := range secAvgChg {
		if _, ok := sectorOverlays[industry]; !ok {
			sectorOverlays[industry] = pickP4SectorOverlay(industry, change, marketChange, up/math.Max(1, total), secAvgHeat[industry]-50, regime)
		}
	}
	mlPredMap, mlEvalMeta, mlErr := s.pickP4LoadMLPredictionsWithMetaErr(ctx, mkt, spec.TradeDate, symbols, mlEvalMeta)
	if mlErr != nil {
		degradedReasons = append(degradedReasons, "ml_predictions_load_error")
	}
	extra["runDegraded"] = len(degradedReasons) > 0
	if len(degradedReasons) > 0 {
		extra["degradeReasons"] = degradedReasons
	}
	abState := s.loadPickAIABStateAsOf(ctx, mkt, spec.TradeDate)
	if mlEvalMeta.ModelVersion == "" {
		for _, pred := range mlPredMap {
			if pred.ModelVersion != "" {
				mlEvalMeta.ModelVersion = pred.ModelVersion
				break
			}
		}
	}
	extra["mlModelVersion"] = mlEvalMeta.ModelVersion

	extra["scoringRule"] = pm.ScoringRule
	extra["scoringMode"] = scoringMode
	extra["prunedFactors"] = prunedFactors
	extra["regime"] = string(regime.Regime)
	extra["regimeLabel"] = regime.Label
	extra["regimeExposureMultiplier"] = regime.ExposureMultiplier
	extra["regimeVol20"] = regime.Vol20
	extra["regimeReason"] = regime.Reason
	extra["macroDefense"] = map[string]interface{}{"active": macroScale < 1, "events": macroEvents, "scale": macroScale}
	extra["modelVersion"] = pm.Version
	extra["modelId"] = pm.ID
	extra["modelSource"] = pm.Source
	extra["exposureScale"] = exposure
	extra["buyThreshold"] = buyTh
	extra["symbolSentimentCovered"] = len(symSent)
	extra["mlGatePassed"] = mlEvalMeta.GatePassed
	extra["mlPsiStatus"] = mlEvalMeta.PSIStatus
	extra["mlGateReason"] = mlEvalMeta.GateReason
	extra["mlEvalAsOf"] = mlEvalMeta.AsOf
	extra["mlDegradeReason"] = mlEvalMeta.GateReason
	extra["mlRolloutMode"] = rollout.Mode
	extra["mlModelVersion"] = mlEvalMeta.ModelVersion
	extra["mlUniverseVersion"] = mlEvalMeta.UniverseVersion
	extra["mlCostModelVersion"] = mlEvalMeta.CostModelVersion
	extra["aiDegraded"] = abState.Degraded
	extra["aiDeltaAlpha"] = abState.DeltaAlpha
	if abState.Reason != "" {
		extra["aiDegradeReason"] = abState.Reason
	}

	type preparedCand struct {
		cand    market.Candidate
		snap    snapRow
		hasSnap bool
		ind     string
		metrics factor.Metrics
		comp    factor.FamilyScore
		csIn    factor.CrossSectionInput
	}
	prepared := []preparedCand{}
	scanned := 0
	for _, cand := range candidates {
		if market.IsIndexSymbol(cand.Symbol, cand.Category) {
			continue
		}
		key := pickSymbolKey(mkt, cand.Symbol)
		bars := trimBars(klineMap[key], spec.TradeDate)
		snap, hasSnap := snaps[key]
		if hasSnap && snap.Last > 0 {
			bars = withSnapshotBar(bars, spec.TradeDate, snap, progressPct)
		} else if spec.Session == "intraday" {
			continue // 盘中无当日报价（停牌等）不入选
		}
		scanned++
		m := factor.ComputeCoreMetrics(bars)
		if !m.OK {
			continue
		}
		if len(indexBars) > 0 {
			factor.AttachIdioMetrics(&m, bars, trimBars(indexBars, spec.TradeDate))
		}
		comp := factor.ExtractFamilyComponents(m, "balanced", mkt)
		ind := snap.Industry
		if ind == "" {
			ind = indMap[key]
		}
		var multi factor.MultiSourceInputs
		if rr, ok := researchMap[key]; ok {
			multi.HasFundamental = true
			multi.RatingScore = rr.TotalScore
			multi.ValuationScore = rr.Valuation
			multi.GrowthScore = rr.Growth
			multi.QualityScore = rr.Quality
			multi.TargetUpside = rr.Upside
			multi.MarketCapB = rr.MarketCapB
		}
		if es, ok := extSentMap[key]; ok {
			multi.HasSentiment = true
			multi.SentimentScore = es.Score
			multi.ABSAScore = es.ABSAScore
			multi.ABSASurprise = es.ABSASurprise
			multi.ABSANovelty = es.ABSANovelty
			multi.HighRiskCount = es.HighRiskCount
			if es.SentMom != 0 && multi.SentMom == 0 {
				multi.SentMom = es.SentMom
			}
			multi.TSZScore = es.TSZScore
			multi.CSRank = es.CSRank
			multi.Divergence = es.Divergence
			multi.PropagatedScore = es.Propagated
		} else if rawS, ok := symSent[key]; ok {
			multi.HasSentiment = true
			multi.SentimentScore = rawS
		}
		if sig, ok := p5Signals[key]; ok {
			multi.SentMom, multi.Disagreement = sig.SentMom, sig.Disagreement
			multi.AnomalyType, multi.CLV, multi.ChipZ, multi.NewsResonance = sig.AnomalyType, sig.CLV, sig.ChipZ, sig.NewsResonance
			multi.PiotroskiFScore, multi.Accruals, multi.HasQualityMetrics = sig.PiotroskiFScore, sig.Accruals, sig.HasQualityMetrics
			multi.MicroScore, multi.HasMicro = sig.MicroScore, sig.HasMicro
			multi.SmartMoneyScore, multi.HasSmartMoney = sig.SmartMoneyScore, sig.HasSmartMoney
			multi.FilingChangeScore, multi.RiskToneDelta, multi.HasFilingDiff = sig.FilingChangeScore, sig.RiskToneDelta, sig.HasFilingDiff
		}
		ar, hasAnom := heatAnomMap[pickSymbolKey(mkt, cand.Symbol)]
		if !hasAnom {
			ar, hasAnom = heatAnomMap[strings.ToUpper(cand.Symbol)]
		}
		if hasAnom || (hasSnap && snap.HeatScore > 0) || ind != "" {
			multi.HasSectorFlow = true
			multi.SectorChangePct = secAvgChg[ind]
			if ht := secAvgHeat[ind]; ht > 0 {
				multi.SectorHeatScore = ht
			} else if hasSnap {
				multi.SectorHeatScore = snap.HeatScore
			}
			multi.AnomalyScore = ar.Score
			multi.TurnoverZ = ar.TurnoverZ
		}
		mcap := snap.Cap
		if mcap <= 0 && multi.MarketCapB > 0 {
			mcap = multi.MarketCapB * 1e9
		}
		prepared = append(prepared, preparedCand{
			cand: cand, snap: snap, hasSnap: hasSnap, ind: ind, metrics: m, comp: comp,
			csIn: factor.CrossSectionInput{
				Symbol:     cand.Symbol,
				Market:     mkt,
				Industry:   ind,
				MarketCap:  mcap,
				Components: comp,
				Multi:      multi,
			},
		})
	}

	csInputs := make([]factor.CrossSectionInput, len(prepared))
	for i, p := range prepared {
		csInputs[i] = p.csIn
	}
	csOutputs := factor.ScoreCrossSection(csInputs, effWeights, factor.CrossSectionOptions{
		Mode: scoringMode,
	})

	multiCovered := 0
	mlCovered := 0
	neutralizedAny := false
	scored := []map[string]interface{}{}
	filteredOut := map[string]int{"lowLiquidity": 0, "missingLiquidity": 0, "limitUp": 0, "highRiskEvent": 0}
	mlShadowSummary := map[string]interface{}{"count": 0, "avgDelta": 0.0, "maxAbsDelta": 0.0}
	mlShadowDeltaSum, mlShadowCount := 0.0, 0
	for i, prep := range prepared {
		cand := prep.cand
		snap := prep.snap
		hasSnap := prep.hasSnap
		csOut := csOutputs[i]
		if csOut.MultiCovered > 0 {
			multiCovered++
		}
		if csOut.Score.Neutralized {
			neutralizedAny = true
		}

		factorTotal := csOut.Score.Total
		sent100 := resolveSymbolSentiment100(symSent, pickSymbolKey(mkt, cand.Symbol))
		pickScore := factorTotal
		if scoringMode == factor.ModeLegacy {
			pickScore = market.CombinePickScore(&factorTotal, &sent100, indexOpen)
		}
		// D3-05: 取消召回通道与 sectorOverlay 二次重复加分（多源截面评分已计入基本面/舆情/板块资金流），
		// 仅保留 rrfMeta 与 sectorOverlay 在 metrics 中作为可解释观测指标。
		recallMeta := rrfMeta[pickSymbolKey(mkt, cand.Symbol)]
		sectorOverlay := sectorOverlays[prep.ind]
		pickScore = math.Max(0, math.Min(100, pickScore))
		rulePickScore := pickScore
		mlPred, hasML := lookupPickMLPred(mlPredMap, mkt, cand.Symbol)
		mlUsed := false
		mlBlendWeight := 0.0
		if hasML && scoringMode != factor.ModeLegacy && rollout.Mode == "active" {
			if mlEvalMeta.GatePassed {
				mlCovered++
			}
			pickScore, mlBlendWeight, mlUsed = pickP5BlendScoreWithML(mkt, string(regime.Regime), rulePickScore, mlPred, mlEvalMeta.RankICMean, mlEvalMeta.GatePassed)
		}
		shadowPickScore := rulePickScore
		if hasML && scoringMode != factor.ModeLegacy && rollout.Mode == "shadow" && mlEvalMeta.GatePassed {
			shadowPickScore, _, _ = pickP5BlendScoreWithML(mkt, string(regime.Regime), rulePickScore, mlPred, mlEvalMeta.RankICMean, true)
		}
		reco, stance := "", ""
		if pm.ScoringRule == "legacy" && scoringMode == factor.ModeLegacy {
			pickScore = market.CombinePickScoreLegacy(&factorTotal, sentRaw, heatScore, idxChg, indexOpen)
			pickScore = math.Max(0, math.Min(100, pickScore))
			rulePickScore = pickScore
			sent100 = mktSent100
		}
		decision := pickP4DecideAfterBlend(csOut.Score, pickScore)
		ruleSignal := decision.Signal
		reco, stance = market.RecoFromSignalThreshold(decision.Signal, pickScore, buyTh)
		if pm.ScoringRule == "legacy" && scoringMode == factor.ModeLegacy {
			reco, stance = market.RecoFromSignal(decision.Signal, pickScore)
		}
		tags := csOut.Score.Tags
		if len(tags) > 6 {
			tags = tags[:6]
		}
		tags = append(append([]string{}, tags...), verLabel)
		var rawSentPtr *float64
		if rawV, ok := symSent[pickSymbolKey(mkt, cand.Symbol)]; ok {
			rv := rawV
			rawSentPtr = &rv
		}
		sentBlocked, sentBlockReason := isNegativeSentimentBlocked(rawSentPtr, symEventRatio[pickSymbolKey(mkt, cand.Symbol)])
		riskWarning := "无"
		if macroScale < 1 {
			riskWarning = "宏观高影响事件防御：组合仓位已缩减15%"
		}
		highRiskEvent, highRiskBlocked := highRiskBlocks[pickSymbolKey(mkt, cand.Symbol)]
		if highRiskBlocked {
			sentBlocked = true
			sentBlockReason = "高危事件：" + highRiskEvent.EventType + " " + highRiskEvent.Summary
			filteredOut["highRiskEvent"]++
		}
		if sentBlocked {
			decision.Signal = "SELL"
			reco, stance = "回避", "偏空"
			riskWarning = "负面舆情风控降级：" + sentBlockReason
			tags = append(tags, "负面舆情警示")
		}
		if macroScale < 1 && !strings.Contains(riskWarning, "宏观高影响事件防御") {
			riskWarning = "宏观高影响事件防御：组合仓位已缩减15%；" + riskWarning
		}
		ruleReco, ruleStance := reco, stance
		name := cand.Name
		if name == "" || name == cand.Symbol {
			if hasSnap && snap.Name != "" {
				name = snap.Name
			}
		}
		price := prep.metrics.Get("latestClose", 0)
		chg := prep.metrics.Get("dayChangePercent", 0)
		if hasSnap && snap.Last > 0 {
			price = snap.Last
			chg = snap.Chg
		}
		bars := trimBars(klineMap[pickSymbolKey(mkt, cand.Symbol)], spec.TradeDate)
		if len(bars) > 20 {
			bars = bars[len(bars)-20:]
		}
		turnoverSum, turnoverN := 0.0, 0
		for _, b := range bars {
			v := b.Turnover
			if v <= 0 && b.Close > 0 && b.Volume > 0 {
				v = b.Close * b.Volume
			}
			if v > 0 {
				turnoverSum += v
				turnoverN++
			}
		}
		liquidityAvg20 := 0.0
		if turnoverN > 0 {
			liquidityAvg20 = turnoverSum / float64(turnoverN)
		}
		liquidityThreshold := map[string]float64{"US": 2000000, "HK": 5000000, "CN": 30000000}[mkt]
		if reason := classifyLiquidity(liquidityAvg20, turnoverN, liquidityThreshold); reason != "" {
			filteredOut[reason]++
			continue
		}
		if mkt == "CN" && (chg >= 9.6 || (price > 0 && chg >= 9.5 && len(bars) > 0 && strings.HasPrefix(bars[len(bars)-1].Date, spec.TradeDate) && bars[len(bars)-1].High > 0 && bars[len(bars)-1].High == bars[len(bars)-1].Low)) {
			filteredOut["limitUp"]++
			continue
		}
		metricsObj := map[string]interface{}{
			"rsi14": prep.metrics.Get("rsi14", 0), "macdHist": prep.metrics.Get("macdHist", 0),
			"ma20": prep.metrics.Get("ma20", 0), "volumeRatio20": prep.metrics.Get("volumeRatio20", 0),
			"return20": prep.metrics.Get("return20", 0), "sentimentScore": sent100, "exposureScale": exposure, "liquidityAvg20": liquidityAvg20,
			"mlFromPool":  mlPoolSet[cand.Symbol],
			"scoringMode": csOut.Score.ScoringMode, "neutralized": csOut.Score.Neutralized,
			"legacyFactorScore": csOut.RawTotal, "rulePickScore": rulePickScore, "mlUsed": mlUsed, "mlBlendWeight": mlBlendWeight,
			"aiDegraded":    abState.Degraded,
			"recallChannel": recallChannelsFor(cand.Symbol, top, featured, mlPool, fundPool, catalystPool),
			"rrfScore":      recallMeta.Score, "recallChannels": len(recallMeta.Channels),
			"sectorOverlay": sectorOverlay,
		}
		metricsObj["ivol60"] = prep.metrics.Get("ivol60", 0)
		metricsObj["resMom60"] = prep.metrics.Get("resMom60", 0)
		if sig, ok := p5Signals[pickSymbolKey(mkt, cand.Symbol)]; ok {
			metricsObj["sentMom"], metricsObj["sentAcc"], metricsObj["disagreement"] = sig.SentMom, sig.SentAcc, sig.Disagreement
			metricsObj["anomalyType"], metricsObj["clv"], metricsObj["chipZ"], metricsObj["newsResonance"] = sig.AnomalyType, sig.CLV, sig.ChipZ, sig.NewsResonance
			if sig.HasQualityMetrics {
				metricsObj["piotroskiFScore"], metricsObj["accruals"] = sig.PiotroskiFScore, sig.Accruals
			} else {
				metricsObj["piotroskiFScore"] = nil
				metricsObj["accruals"] = nil
			}
			metricsObj["microScore"], metricsObj["openCloseDiv"], metricsObj["vwapDevPct"] = sig.MicroScore, sig.OpenCloseDiv, sig.VWAPDevPct
			metricsObj["smartMoneyScore"], metricsObj["insiderBuyCount30d"] = sig.SmartMoneyScore, sig.InsiderBuyCount30d
			metricsObj["filingChangeScore"], metricsObj["riskToneDelta"] = sig.FilingChangeScore, sig.RiskToneDelta
		}
		atrLevels := pickP4ATRLevels(price, prep.metrics.Get("atr14", 0), prep.metrics.Get("distanceLow20", 0), prep.metrics.Get("distanceHigh20", 0), regime)
		for key, value := range atrLevels {
			metricsObj[key] = value
		}
		if prep.metrics.Get("atr14", 0) > 0 && floatFrom(atrLevels["rr20"]) < 1.2 && prep.metrics.Get("rsi14", 0) > 72 {
			capTargetWeight(metricsObj, 0.10)
			metricsObj["rrRiskCapped"] = true
		}
		metricsObj["attribution"] = pickP4Attribution(csOut.Score)
		if highRiskBlocked {
			metricsObj["highRiskEventBlocked"] = true
			metricsObj["highRiskEventReason"] = sentBlockReason
		}
		if rollout.Mode == "shadow" && hasML && mlEvalMeta.GatePassed {
			delta := shadowPickScore - rulePickScore
			metricsObj["shadowMlPickScore"] = shadowPickScore
			metricsObj["shadowMlDelta"] = delta
			mlShadowDeltaSum += delta
			mlShadowCount++
			if math.Abs(delta) > floatFrom(mlShadowSummary["maxAbsDelta"]) {
				mlShadowSummary["maxAbsDelta"] = math.Abs(delta)
			}
		}
		if hasML {
			if mlPred.HasUncertainty {
				metricsObj["mlUncertainty"] = mlPred.PredUncertainty
			}
			if mlPred.HasCILow {
				metricsObj["mlCiLow"] = mlPred.PredCILow
			}
			if mlPred.HasCIHigh {
				metricsObj["mlCiHigh"] = mlPred.PredCIHigh
			}
			if mlPred.Has10d {
				metricsObj["mlEnsemble10d"] = mlPred.EnsembleScore10d
			}
			metricsObj["mlResonance"] = mlPred.Resonance
			metricsObj["mlEnsembleScore"] = mlPred.EnsembleScore
			if mlPred.HasRidge {
				metricsObj["mlRidgeScore"] = mlPred.RidgeScore
			}
			if mlPred.HasLGBM {
				metricsObj["mlLgbmScore"] = mlPred.LGBMScore
			}
			if mlPred.HasCalibratedProb {
				metricsObj["mlCalibratedProb"] = mlPred.CalibratedProb
			}
			if mlPred.HasPredExcess {
				metricsObj["mlPredExcess5d"] = mlPred.PredExcessPct
			}
			if mlPred.PSIStatus != "" {
				metricsObj["mlPsiStatus"] = mlPred.PSIStatus
			}
		}
		if csOut.Score.Fundamental != nil {
			metricsObj["fundamentalScore"] = *csOut.Score.Fundamental
		}
		if csOut.Score.Sentiment != nil {
			metricsObj["absaSentimentScore"] = *csOut.Score.Sentiment
		}
		if csOut.Score.SectorFlow != nil {
			metricsObj["sectorFlowScore"] = *csOut.Score.SectorFlow
		}
		if csOut.Score.CSZScore != nil {
			metricsObj["csZScore"] = *csOut.Score.CSZScore
		}
		if csOut.Score.CSPercentile != nil {
			metricsObj["csPercentile"] = *csOut.Score.CSPercentile
		}
		scored = append(scored, map[string]interface{}{
			"symbol": cand.Symbol, "name": name, "market": mkt, "industry": prep.ind,
			"price": price, "changePct": chg,
			"factorScore": factorTotal, "pickScore": pickScore, "signal": decision.Signal,
			"recommendation": reco, "stance": stance, "ruleRecommendation": ruleReco, "ruleStance": ruleStance, "ruleSignal": ruleSignal,
			"aiDegraded": abState.Degraded, "confidence": decision.Confidence,
			"reason": decision.Reason, "summary": decision.Reason,
			"indicatorReview": strings.Join(tags, "、"),
			"sentimentReview": sentReview,
			"operationAdvice": reco, "riskWarning": riskWarning, "tags": tags, "source": "rule",
			"sentimentScore": sent100, "exposureScale": exposure, "sentimentBlocked": sentBlocked,
			"metrics": metricsObj,
		})
	}
	extra["filteredOut"] = filteredOut
	extra["neutralized"] = neutralizedAny
	extra["multiSourceCoverage"] = multiCovered
	extra["mlCovered"] = mlCovered
	if mlShadowCount > 0 {
		mlShadowSummary["avgDelta"] = mlShadowDeltaSum / float64(mlShadowCount)
	}
	mlShadowSummary["count"] = mlShadowCount
	extra["mlShadowSummary"] = mlShadowSummary
	scoredSyms := make([]string, 0, len(scored))
	for _, row := range scored {
		scoredSyms = append(scoredSyms, stringFrom(row["symbol"]))
	}
	upcomingEarnings := s.loadUpcomingEarningsRiskSymbols(ctx, mkt, scoredSyms, spec.TradeDate)
	upcomingEarningsCount := applyPickRiskCaps(scored, upcomingEarnings, mkt)
	extra["upcomingEarningsCount"] = upcomingEarningsCount
	priorHoldings := s.loadPreviousPickHoldings(ctx, mkt, spec.TradeDate)
	picked, portfolioRes := selectPortfolioPicksWithPrior(scored, klineMap, spec.TradeDate, market.PicksPerMarket, exposure, regime, priorHoldings)
	retainedSymbols := []string{}
	for _, alloc := range portfolioRes.Allocations {
		if alloc.Retained {
			retainedSymbols = append(retainedSymbols, alloc.Symbol)
		}
	}
	extra["portfolio"] = map[string]interface{}{
		"grossExposure":    portfolioRes.GrossExposure,
		"avgPairwiseCorr":  portfolioRes.AvgPairwiseCorr,
		"maxIndustryShare": portfolioRes.MaxIndustryShare,
		"corrPenalized":    portfolioRes.CorrPenalizedCnt,
		"selectedCount":    len(picked),
		"turnoverRate":     portfolioRes.TurnoverRate, "retainedCount": portfolioRes.RetainedCount,
		"avgCvar95": portfolioRes.AvgCVaR95,
		"retained":  retainedSymbols,
	}
	loadPickedSymbolNews(ctx, picked, func(ctx context.Context, symbol, name string) map[string]interface{} {
		return s.loadSymbolNewsBundle(ctx, mkt, symbol, name, spec.TradeDate)
	})
	contextData := s.buildAnalyzerContext(mood)
	aiCount, aiCalls := 0, 0
	modelName, aiError := "", ""
	if spec.UseAI && len(picked) > 0 {
		aiCount, aiCalls, aiError = s.enrichWithAIConcurrentMode(ctx, picked, contextData, spec.AIConc, abState.Degraded, abState.Reason)
		for _, row := range picked {
			if sn, ok := row["symbolNews"].(map[string]interface{}); ok {
				applyAISentimentConsistencyGuard(row, sn)
			}
			if (stringFrom(row["source"]) == "ai" || abState.Degraded) && modelName == "" {
				modelName = stringFrom(row["modelName"])
			}
		}
	}
	effectiveBuyTh := buyTh
	if pm.ScoringRule == "legacy" && scoringMode == factor.ModeLegacy {
		effectiveBuyTh = market.BuyScoreThreshold
	}
	tierRegime := "neutral"
	if regime.Regime == factor.RegimeLowVolTrend {
		tierRegime = "bull"
	}
	if regime.Regime == factor.RegimeBear {
		tierRegime = "bear"
	}
	if regime.Regime == factor.RegimeHighVolChop {
		tierRegime = "high_vol"
	}
	if spec.UseAI && !abState.Degraded && len(picked) > 0 {
		s.enrichTopPicksWithDebateAt(ctx, mkt, spec.TradeDate, picked)
	}
	applyPickTieringWithRegime(picked, effectiveBuyTh, tierRegime)
	applyDegradedBuyGuard(picked, degradedReasons)
	rescalePickWeights(picked, exposure)
	portfolio := extra["portfolio"].(map[string]interface{})
	portfolio["grossExposure"] = pickP4GrossExposure(picked)
	extra["portfolio"] = portfolio
	if err := s.replaceStockPickItems(ctx, pickID, picked); err != nil {
		return nil, err
	}
	status := "empty"
	if len(picked) > 0 {
		if (spec.UseAI && aiCount < len(picked)) || len(degradedReasons) > 0 {
			status = "partial"
		} else {
			status = "ok"
		}
	}
	durMs := time.Since(started).Milliseconds()
	aiPart := fmt.Sprintf("AI 研判 %d/%d", aiCount, len(picked))
	if abState.Degraded {
		aiPart = fmt.Sprintf("AI 已降级为仅解释 %d/%d", aiCount, len(picked))
	}
	if modelName != "" {
		aiPart += fmt.Sprintf("（%s）", modelName)
	}
	if spec.UseAI && aiCount < len(picked) && aiError != "" {
		aiPart += "，部分失败：" + truncateRunes(aiError, 80)
	}
	message := fmt.Sprintf("%s %s：扫描 %d 只，入选 %d 只，%s；耗时 %.0f 秒，模型调用 %d 次。",
		label, verLabel, scanned, len(picked), aiPart, float64(durMs)/1000, aiCalls)
	extra["durationMs"] = durMs
	extra["aiCalls"] = aiCalls
	if _, err := s.upsertStockPickRun(ctx, spec, mood, extra, status, message, scanned, len(picked), aiCount, aiCalls, durMs, &modelName); err != nil {
		return nil, err
	}
	slog.Info("stock pick done", "market", mkt, "session", spec.Session, "slot", spec.Slot, "tradeDate", spec.TradeDate,
		"scanned", scanned, "picked", len(picked), "ai", aiCount, "aiCalls", aiCalls, "durationMs", durMs, "model", modelName)
	return map[string]interface{}{
		"pickId": pickID, "market": mkt, "session": spec.Session, "slot": spec.Slot, "tradeDate": spec.TradeDate,
		"status": status, "scanned": scanned, "picked": len(picked), "aiCount": aiCount, "aiCalls": aiCalls,
		"durationMs": durMs, "modelName": modelName, "message": message,
	}, nil
}

// classifyLiquidity 返回过滤计数的 key；阈值为 0 时不启用过滤。
func classifyLiquidity(avg float64, n int, threshold float64) string {
	if threshold <= 0 {
		return ""
	}
	if n <= 0 || avg <= 0 {
		return "missingLiquidity"
	}
	if avg < threshold {
		return "lowLiquidity"
	}
	return ""
}

// loadPickedSymbolNews 只并发写各自的结果槽位，等待完成后顺序回填 row。
func loadPickedSymbolNews(ctx context.Context, picked []map[string]interface{}, load func(context.Context, string, string) map[string]interface{}) {
	results := make([]map[string]interface{}, len(picked))
	for i := range results {
		results[i] = emptySymbolNewsBundle()
	}
	sem := make(chan struct{}, pickNewsConcurrency)
	var wg sync.WaitGroup
loadLoop:
	for i, row := range picked {
		if ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
			break loadLoop
		case sem <- struct{}{}:
		}
		symbol, name := stringFrom(row["symbol"]), stringFrom(row["name"])
		wg.Add(1)
		go func(i int, symbol, name string) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() == nil {
				results[i] = load(ctx, symbol, name)
			}
		}(i, symbol, name)
	}
	wg.Wait()
	for i, row := range picked {
		row["symbolNews"] = results[i]
	}
}

func derefOrNil(v *float64) interface{} {
	if v == nil {
		return nil
	}
	return *v
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// trimBars drops bars after tradeDate (补跑历史交易日时用).
func trimBars(bars []factor.Bar, tradeDate string) []factor.Bar {
	out := make([]factor.Bar, 0, len(bars))
	for _, b := range bars {
		if len(b.Date) >= 10 && b.Date[:10] > tradeDate {
			continue
		}
		out = append(out, b)
	}
	return out
}

// withSnapshotBar 用当日快照补/覆盖当日 K 线（盘中日 K 尚未落库）。
// 当当日日 K 尚未落库且 progressPct ∈ (0, 100) 时，对成交量做非线性 U 型外推以对齐全天均量口径。
func withSnapshotBar(bars []factor.Bar, tradeDate string, snap snapRow, progressPct float64) []factor.Bar {
	if n := len(bars); n > 0 && len(bars[n-1].Date) >= 10 && bars[n-1].Date[:10] == tradeDate {
		return bars // 日 K 已落库，以日 K 为准
	}
	open := snap.Prev
	if open <= 0 {
		open = snap.Last
	}
	vol := snap.Volume
	if vol > 0 && progressPct > 0 && progressPct < 100 {
		effProgress := math.Max(0.18, math.Pow(progressPct/100.0, 0.72))
		vol = vol / effProgress
	}
	b := factor.Bar{Date: tradeDate, Open: open, High: math.Max(open, snap.Last), Low: math.Min(open, snap.Last), Close: snap.Last, Volume: vol}
	return append(bars, b)
}

func (s *Service) enrichWithAIConcurrentMode(ctx context.Context, rows []map[string]interface{}, contextData map[string]interface{}, conc int, advisoryOnly bool, degradeReason string) (int, int, string) {
	models, err := s.listMarketModels(ctx)
	if err != nil || len(models) == 0 {
		return 0, 0, "未配置可用 AI 模型"
	}
	if conc <= 0 {
		conc = 1
	}
	var aiCount, calls int64
	var mu sync.Mutex
	lastErr := ""
	idx := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				row := rows[i]
				used := false
				for _, model := range models {
					temp := model.Temperature
					if temp <= 0 {
						temp = 0.2
					}
					atomic.AddInt64(&calls, 1)
					result := s.llm.AnalyzeStockPick(ctx, model.BaseURL, model.APIKey, model.ModelCode, row, contextData, temp)
					if result.OK {
						mu.Lock()
						priorRisk := strings.TrimSpace(stringFrom(row["riskWarning"]))
						if advisoryOnly {
							market.ApplyAIResultAdvisoryOnly(row, result.Result)
							row["aiDegraded"] = true
							note := degradeReason
							if note == "" {
								note = "AI 历史覆写增量Alpha持续为负，已自动降级为仅解释与风险提示模式"
							}
							rw := strings.TrimSpace(stringFrom(row["riskWarning"]))
							if rw == "" || rw == "无" {
								row["riskWarning"] = note
							} else if !strings.Contains(rw, "仅解释") {
								row["riskWarning"] = rw + "；" + note
							}
						} else {
							market.ApplyAIResult(row, result.Result)
						}
						if priorRisk != "" && priorRisk != "无" {
							aiRisk := strings.TrimSpace(stringFrom(row["riskWarning"]))
							if aiRisk == "" || aiRisk == "无" {
								row["riskWarning"] = priorRisk
							} else if !strings.Contains(aiRisk, priorRisk) {
								row["riskWarning"] = priorRisk + "；" + aiRisk
							}
						}
						row["modelName"] = model.ModelCode
						mu.Unlock()
						atomic.AddInt64(&aiCount, 1)
						used = true
						break
					}
					mu.Lock()
					lastErr = result.Error
					mu.Unlock()
					if !shouldFailoverLLM(result.Code) {
						break
					}
				}
				if !used {
					mu.Lock()
					if lastErr == "" {
						lastErr = "模型未返回有效 JSON"
					}
					mu.Unlock()
				}
			}
		}()
	}
	for i := range rows {
		idx <- i
	}
	close(idx)
	wg.Wait()
	return int(aiCount), int(calls), lastErr
}

func (s *Service) upsertStockPickRun(ctx context.Context, spec pickSpec, mood moodPayload, extra map[string]interface{}, status, message string, scanned, picked, aiCount, aiCalls int, durMs int64, modelName *string) (int64, error) {
	contextJSON := dumpJSON(map[string]interface{}{
		"mood": map[string]interface{}{
			"sessions": mood.Sessions, "openMarkets": mood.OpenMarkets,
			"indices": mood.Indices, "sentiment": mood.Sentiment, "hint": mood.Hint, "heat": mood.Heat,
		},
		"run": extra,
	}, 60000)
	openMarkets := strings.Join(mood.OpenMarkets, ",")
	now := nowBeijing()
	var dur interface{}
	if durMs > 0 {
		dur = durMs
	}
	// 单条 upsert，依赖唯一键 uk_msp_date_mkt_sess_slot (trade_date, market, session_type, slot)，
	// 见 sql/fix-20261210-stock-pick-run-unique.sql。pick_id = LAST_INSERT_ID(pick_id) 让已存在走
	// UPDATE 分支时 LastInsertId 仍返回原 pick_id。create_time 只在首次插入时写入。
	res, err := s.db.ExecContext(ctx, `
INSERT INTO market_stock_pick (
  trade_date, market, session_type, slot, status, trigger_source, scanned_count, picked_count, ai_count, ai_calls, duration_ms,
  model_name, open_markets, message, context_json, run_time, create_time, update_time
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON DUPLICATE KEY UPDATE
  pick_id = LAST_INSERT_ID(pick_id),
  status = VALUES(status), trigger_source = VALUES(trigger_source), scanned_count = VALUES(scanned_count),
  picked_count = VALUES(picked_count), ai_count = VALUES(ai_count), ai_calls = VALUES(ai_calls), duration_ms = VALUES(duration_ms),
  model_name = VALUES(model_name), open_markets = VALUES(open_markets), message = VALUES(message),
  context_json = VALUES(context_json), run_time = VALUES(run_time), update_time = VALUES(update_time)`,
		spec.TradeDate, spec.Market, spec.Session, spec.Slot, status, spec.Trigger, scanned, picked, aiCount, aiCalls, dur,
		modelName, openMarkets, message, contextJSON, now, now, now,
	)
	if err != nil {
		return 0, err
	}
	if id, _ := res.LastInsertId(); id > 0 {
		return id, nil
	}
	// 兜底：驱动未带回 id 时按业务键回查，避免后续以 pick_id=0 写条目。
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT pick_id FROM market_stock_pick
WHERE trade_date = ? AND market = ? AND session_type = ? AND slot = ? LIMIT 1`,
		spec.TradeDate, spec.Market, spec.Session, spec.Slot).Scan(&id); err != nil {
		return 0, fmt.Errorf("upsert market_stock_pick: resolve pick_id: %w", err)
	}
	return id, nil
}

// stockPickRunFailedMsgRunes 失败回写 message 的错误信息截断长度（列为 VARCHAR(500)）。
const stockPickRunFailedMsgRunes = 200

// shouldMarkStockPickRunFailed：run 行已落库（pickID>0）且本次计算以错误结束时，需要回写 status=failed。
func shouldMarkStockPickRunFailed(pickID int64, err error) bool {
	return pickID > 0 && err != nil
}

func stockPickRunFailedMessage(err error) string {
	return truncateRunes(err.Error(), stockPickRunFailedMsgRunes)
}

// markStockPickRunFailed 把 run 标记为 failed；脱离调用方取消（ctx 可能已超时/取消），独立 5s 超时。
// 回写失败只告警，不覆盖原错误。
func (s *Service) markStockPickRunFailed(ctx context.Context, pickID int64, cause error) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(wctx, `UPDATE market_stock_pick SET status=?, message=?, update_time=? WHERE pick_id=?`,
		"failed", stockPickRunFailedMessage(cause), nowBeijing(), pickID); err != nil {
		slog.Warn("stock pick: mark run failed", "pickId", pickID, "cause", cause.Error(), "err", err)
	}
}

func (s *Service) replaceStockPickItems(ctx context.Context, pickID int64, picked []map[string]interface{}) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM market_stock_pick_item WHERE pick_id = ?", pickID); err != nil {
		return err
	}
	queryNew := "INSERT INTO market_stock_pick_item (pick_id,rank_no,symbol,name,market,price,change_pct,factor_score,pick_score,`signal`,recommendation,stance,confidence,summary,indicator_review,sentiment_review,operation_advice,risk_warning,tags_json,source,factor_json,create_time,rule_recommendation,rule_stance,ai_degraded,pre_debate_recommendation,debate_verdict,debate_downgraded) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"
	queryOld := "INSERT INTO market_stock_pick_item (pick_id,rank_no,symbol,name,market,price,change_pct,factor_score,pick_score,`signal`,recommendation,stance,confidence,summary,indicator_review,sentiment_review,operation_advice,risk_warning,tags_json,source,factor_json,create_time,rule_recommendation,rule_stance,ai_degraded) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)"
	for _, row := range picked {
		sanitizePickRowCitations(row)
		tagsJSON, _ := json.Marshal(row["tags"])
		factorJSON, _ := json.Marshal(row["metrics"])
		aiDegradedInt := 0
		if boolFrom(row["aiDegraded"], false) {
			aiDegradedInt = 1
		}
		metrics, _ := row["metrics"].(map[string]interface{})
		preReco := row["preDebateRecommendation"]
		if preReco == nil {
			preReco = metrics["preDebateRecommendation"]
		}
		verdict := row["debateVerdict"]
		if verdict == nil {
			verdict = metrics["debateVerdict"]
		}
		downgraded := row["debateDowngraded"]
		if downgraded == nil {
			downgraded = metrics["debateDowngraded"]
		}
		args := []interface{}{pickID, intFrom(row["rankNo"]), row["symbol"], row["name"], row["market"], row["price"], row["changePct"], row["factorScore"], row["pickScore"], row["signal"], row["recommendation"], row["stance"], row["confidence"], row["summary"], row["indicatorReview"], row["sentimentReview"], row["operationAdvice"], row["riskWarning"], string(tagsJSON), row["source"], string(factorJSON), nowBeijing(), row["ruleRecommendation"], row["ruleStance"], aiDegradedInt}
		var preRecoVal interface{}
		if s := llm.TruncateRunes(strings.TrimSpace(stringFrom(preReco)), 16); s != "" {
			preRecoVal = s
		}
		var verdictVal interface{}
		if s := llm.TruncateRunes(strings.TrimSpace(stringFrom(verdict)), 32); s != "" {
			verdictVal = s
		}
		_, err = tx.ExecContext(ctx, queryNew, append(args, preRecoVal, verdictVal, boolToTinyInt(boolFrom(downgraded, false)))...)
		if isMissingColumnErr(err) {
			_, err = tx.ExecContext(ctx, queryOld, args...)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func rescalePickWeights(rows []map[string]interface{}, exposure float64) {
	if exposure < 0 {
		exposure = 0
	}
	if exposure > 1 {
		exposure = 1
	}
	type weightedRow struct {
		row      map[string]interface{}
		metrics  map[string]interface{}
		weight   float64
		cap      float64
		industry string
		hasCap   bool
	}
	eligible := []weightedRow{}
	downgraded := false
	capViolated := false
	sum := 0.0
	for _, row := range rows {
		m, _ := row["metrics"].(map[string]interface{})
		if m == nil {
			continue
		}
		rec := stringFrom(row["recommendation"])
		if rec == "买入" || rec == "关注" {
			weight := floatFrom(m["targetWeight"])
			maxCap := floatFrom(m["maxTargetWeightCap"])
			hasCap := maxCap > 0
			if hasCap && weight > math.Min(0.25, maxCap)+1e-9 {
				capViolated = true
			}
			eligible = append(eligible, weightedRow{row: row, metrics: m, weight: weight, cap: maxCap, industry: strings.TrimSpace(stringFrom(row["industry"])), hasCap: hasCap})
			sum += weight
		} else if floatFrom(m["targetWeight"]) > 0 {
			m["targetWeight"] = 0.0
			row["metrics"] = m
			downgraded = true
		}
	}
	if (!downgraded && !capViolated) || len(eligible) == 0 || sum <= 0 {
		return
	}
	budget := exposure
	caps := make([]float64, len(eligible))
	for i, item := range eligible {
		switch {
		case item.hasCap:
			caps[i] = math.Min(0.25, item.cap)
		case item.industry != "" || len(eligible) >= 4:
			caps[i] = 0.25
		default:
			caps[i] = math.Min(1.0, budget)
		}
	}
	allocated := make([]float64, len(eligible))
	active := make([]bool, len(eligible))
	for i := range active {
		if eligible[i].weight > 0 && caps[i] > 0 {
			active[i] = true
		}
	}
	rem := budget
	for iter := 0; iter < len(eligible); iter++ {
		activeSum := 0.0
		for i, ok := range active {
			if ok {
				activeSum += eligible[i].weight
			}
		}
		if activeSum <= 0 || rem <= 1e-12 {
			break
		}
		capped := false
		for i, ok := range active {
			if !ok {
				continue
			}
			w := rem * eligible[i].weight / activeSum
			if w >= caps[i]-1e-12 {
				allocated[i] = caps[i]
				rem -= caps[i]
				active[i] = false
				capped = true
			}
		}
		if !capped {
			for i, ok := range active {
				if ok {
					allocated[i] = rem * eligible[i].weight / activeSum
				}
			}
			break
		}
	}
	byIndustry := map[string]float64{}
	for i, item := range eligible {
		if item.industry != "" {
			byIndustry[item.industry] += allocated[i]
		}
	}
	for i, item := range eligible {
		w := allocated[i]
		if item.industry != "" && byIndustry[item.industry] > 0.35 {
			w = w * 0.35 / byIndustry[item.industry]
		}
		if w > caps[i] {
			w = caps[i]
		}
		item.metrics["targetWeight"] = math.Round(w*10000) / 10000
		item.row["metrics"] = item.metrics
	}
}

func pickP4GrossExposure(rows []map[string]interface{}) float64 {
	total := 0.0
	for _, row := range rows {
		total += floatFrom(rowMetrics(row)["targetWeight"])
	}
	return math.Round(total*10000) / 10000
}

func sanitizePickRowCitations(row map[string]interface{}) {
	if row == nil {
		return
	}
	for _, key := range []string{"reason", "summary", "indicatorReview", "sentimentReview", "operationAdvice", "riskWarning", "debateVerdict"} {
		if s, ok := row[key].(string); ok && s != "" {
			row[key] = stripSourceCitations(s)
		}
	}
	if metrics, ok := row["metrics"].(map[string]interface{}); ok && metrics != nil {
		if d, ok := metrics["debate"].(DebateResult); ok {
			metrics["debate"] = sanitizeDebateResultForDisplay(d)
		}
		if s, ok := metrics["debateVerdict"].(string); ok && s != "" {
			metrics["debateVerdict"] = stripSourceCitations(s)
		}
		if s, ok := metrics["debateRiskNote"].(string); ok && s != "" {
			metrics["debateRiskNote"] = stripSourceCitations(s)
		}
	}
}
