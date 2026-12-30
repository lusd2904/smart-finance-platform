// Package heatsnap builds the full-market heat snapshot (market_heat_snapshot)
// plus a per-market computed summary and Chinese analysis
// (market_heat_snapshot_meta). Job type: market_heat_snapshot.
// Added 2026-10-29 (UX heat rework). Self-contained: only new tables are written.
package heatsnap

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

const (
	// D4-15: 终版快照要求至少覆盖 85% 活跃股票池，不足时不置 is_final=1。
	finalMinCoverageRatio = 0.85
	pruneHeatBatchSize    = 5000
	pruneHeatMaxBatches   = 20
)

var bjLoc = mustLoc("Asia/Shanghai")

func mustLoc(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone(name, 8*3600)
	}
	return l
}

type session struct{ start, end string }

type marketConf struct {
	Label      string
	Currency   string
	Loc        *time.Location
	Sessions   []session
	VolUnit    float64 // DB/vendor volume unit multiplier to shares
	Indices    []indexConf
	LiquidMin  float64 // turnover floor for mover lists
	LimitLabel [2]string
}

type indexConf struct{ Symbol, Code, Name string }

var markets = map[string]marketConf{
	"CN": {Label: "A股", Currency: "CNY", Loc: bjLoc, Sessions: []session{{"09:30", "11:30"}, {"13:00", "15:00"}}, VolUnit: 100,
		Indices:   []indexConf{{"000001.SH", "sh000001", "上证指数"}, {"399001", "sz399001", "深证成指"}, {"399006", "sz399006", "创业板指"}},
		LiquidMin: 1e8, LimitLabel: [2]string{"涨停", "跌停"}},
	"HK": {Label: "港股", Currency: "HKD", Loc: mustLoc("Asia/Hong_Kong"), Sessions: []session{{"09:30", "12:00"}, {"13:00", "16:00"}}, VolUnit: 1,
		Indices:   []indexConf{{"HSI", "hkHSI", "恒生指数"}, {"HSCEI", "hkHSCEI", "国企指数"}, {"HSTECH", "hkHSTECH", "恒生科技指数"}},
		LiquidMin: 5e7, LimitLabel: [2]string{"涨超10%", "跌超10%"}},
	"US": {Label: "美股", Currency: "USD", Loc: mustLoc("America/New_York"), Sessions: []session{{"09:30", "16:00"}}, VolUnit: 1,
		Indices:   []indexConf{{"^GSPC", "usINX", "标普500"}, {"^IXIC", "usIXIC", "纳斯达克综合"}, {"^DJI", "usDJI", "道琼斯工业"}},
		LiquidMin: 5e7, LimitLabel: [2]string{"涨超10%", "跌超10%"}},
}

// sessionProgress is the traded fraction of the regular session (0..1).
func sessionProgress(mc marketConf, now time.Time, tradeDate string) float64 {
	local := now.In(mc.Loc)
	if local.Format("2006-01-02") != tradeDate {
		return 1
	}
	total, done := 0.0, 0.0
	for _, s := range mc.Sessions {
		st, _ := time.ParseInLocation("2006-01-02 15:04", tradeDate+" "+s.start, mc.Loc)
		en, _ := time.ParseInLocation("2006-01-02 15:04", tradeDate+" "+s.end, mc.Loc)
		total += en.Sub(st).Minutes()
		switch {
		case local.After(en):
			done += en.Sub(st).Minutes()
		case local.After(st):
			done += local.Sub(st).Minutes()
		}
	}
	if total == 0 {
		return 1
	}
	return done / total
}

type Row struct {
	Symbol, Name, Industry                                  string
	Last, Prev, ChangePct, Turnover, Volume, High, Low      float64
	TurnoverRate, VolumeRatio, Amplitude, MarketCap, PE, PB *float64
	Chg5, Chg20, From52                                     *float64
	UpDays                                                  int
	Heat                                                    float64
	Limit                                                   int
}

type Options struct {
	Final        bool
	Force        bool // force stats refresh
	SkipAnalysis bool
}

// Run executes one snapshot for a market.
func Run(ctx context.Context, db *sql.DB, market string, opt Options) (map[string]any, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	mc, ok := markets[market]
	if !ok {
		return nil, fmt.Errorf("unsupported market %q", market)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var got sql.NullInt64
	_ = conn.QueryRowContext(ctx, `SELECT GET_LOCK(?, 0)`, "heatsnap_"+market).Scan(&got)
	if !got.Valid || got.Int64 != 1 {
		_ = conn.Close()
		return map[string]any{"market": market, "skipped": "locked"}, nil
	}
	var releaseOnce sync.Once
	releaseLock := func() {
		releaseOnce.Do(func() {
			relCtx, relCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = conn.ExecContext(relCtx, `SELECT RELEASE_LOCK(?)`, "heatsnap_"+market)
			relCancel()
			_ = conn.Close()
		})
	}
	defer releaseLock()

	started := time.Now()

	// 盘中任务：若该交易日已有收盘终版快照（收盘后/节假日），跳过，避免覆盖终版并节省请求。
	if !opt.Final && !opt.Force {
		idx := []string{}
		for _, ix := range mc.Indices {
			idx = append(idx, ix.Code)
		}
		iq := fetchQuotes(ctx, idx)
		for _, q := range iq {
			if q.TradeDate == "" {
				continue
			}
			var fin sql.NullInt64
			_ = db.QueryRowContext(ctx, `SELECT is_final FROM market_heat_snapshot_meta WHERE market=? AND trade_date=?`, market, q.TradeDate).Scan(&fin)
			if fin.Valid && fin.Int64 == 1 {
				return map[string]any{"market": market, "skipped": "final snapshot exists", "tradeDate": q.TradeDate}, nil
			}
			break
		}
	}

	// universe
	type inst struct{ Symbol, Name string }
	universe := []inst{}
	rs, err := db.QueryContext(ctx, `SELECT symbol, MAX(name) FROM market_instrument WHERE market=? AND enabled='1' AND (category IS NULL OR category NOT IN ('index','etf')) GROUP BY symbol`, market)
	if err != nil {
		return nil, err
	}
	for rs.Next() {
		var s string
		var n sql.NullString
		if rs.Scan(&s, &n) == nil {
			universe = append(universe, inst{s, n.String})
		}
	}
	rs.Close()
	codeToSym := map[string]inst{}
	codes := []string{}
	for _, u := range universe {
		c := tencentCode(market, u.Symbol)
		if c == "" {
			continue
		}
		if _, dup := codeToSym[c]; dup {
			continue
		}
		codeToSym[c] = u
		codes = append(codes, c)
	}
	symCodes := map[string]string{}
	for c, u := range codeToSym {
		symCodes[u.Symbol] = c
	}
	statsRefreshed, statsErr := refreshStats(ctx, db, market, opt.Force, symCodes)
	inds := loadIndustry(ctx, db, market)
	stats := loadStats(ctx, db, market)
	idxCodes := []string{}
	for _, ix := range mc.Indices {
		idxCodes = append(idxCodes, ix.Code)
	}
	quotes := fetchQuotes(ctx, append(codes, idxCodes...))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(quotes) < len(codes)/3 {
		return nil, fmt.Errorf("tencent quotes too few: %d/%d", len(quotes), len(codes))
	}
	if market == "CN" {
		stale := make([]string, 0)
		for code, inst := range codeToSym {
			q, ok := quotes[code]
			if !ok || q.PrevClose <= 0 {
				continue
			}
			st := stats[inst.Symbol]
			if len(st.Bars) == 0 {
				continue
			}
			last := st.Bars[len(st.Bars)-1].Close
			if last > 0 && math.Abs(q.PrevClose-last)/last > 0.01 {
				stale = append(stale, inst.Symbol)
			}
		}
		if len(stale) > 0 {
			for _, symbol := range stale {
				_, _ = db.ExecContext(ctx, `DELETE FROM market_heat_symbol_stats WHERE market=? AND symbol=?`, market, symbol)
			}
			if refreshed, err := refreshStats(ctx, db, market, true, symCodes); err != nil {
				if statsErr == nil {
					statsErr = err
				}
			} else {
				statsRefreshed = statsRefreshed || refreshed
				stats = loadStats(ctx, db, market)
			}
		}
	}

	// trade date = most common quote date among stocks
	dateCount := map[string]int{}
	for _, c := range codes {
		if q, ok := quotes[c]; ok && q.TradeDate != "" {
			dateCount[q.TradeDate]++
		}
	}
	tradeDate, best := "", 0
	for d, n := range dateCount {
		if n > best || (n == best && d > tradeDate) {
			tradeDate, best = d, n
		}
	}
	if tradeDate == "" {
		return nil, fmt.Errorf("no trade date in quotes")
	}
	now := time.Now()
	progress := sessionProgress(mc, now, tradeDate)
	if opt.Final && progress < 1 && !opt.Force {
		// never mark a still-running session final (holiday/DST/cron drift)
		opt.Final = false
	}
	validOnDate := 0
	for _, c := range codes {
		if q, ok := quotes[c]; ok && q.Last > 0 && q.TradeDate == tradeDate {
			validOnDate++
		}
	}
	if opt.Final && !hasFinalCoverage(validOnDate, len(codes)) {
		log.Printf("heatsnap %s: coverage %d/%d (%.1f%%) below %.0f%% final threshold; demoting is_final=0",
			market, validOnDate, len(codes), coveragePct(validOnDate, len(codes)), finalMinCoverageRatio*100)
		opt.Final = false
	}
	if opt.Final {
		progress = 1
	}

	rows := make([]*Row, 0, len(codes))
	for _, c := range codes {
		q, ok := quotes[c]
		if !ok || q.Last <= 0 || q.TradeDate != tradeDate {
			continue
		}
		u := codeToSym[c]
		r := &Row{Symbol: u.Symbol, Name: u.Name, Last: q.Last, Prev: q.PrevClose, Volume: q.Volume, High: q.High, Low: q.Low,
			TurnoverRate: q.TurnoverRate, VolumeRatio: q.VolumeRatio, Amplitude: q.Amplitude, MarketCap: q.MarketCap, PE: q.PE, PB: q.PB}
		if inf, ok := inds[u.Symbol]; ok {
			r.Industry = inf.Industry
			if market == "HK" && inf.NameCN != "" && !hasHan(r.Name) {
				r.Name = inf.NameCN
			}
		}
		if (r.Name == "" || (market != "US" && !hasHan(r.Name))) && q.Name != "" {
			r.Name = q.Name
		}
		if market == "CN" {
			r.Name = strings.NewReplacer(" ", "", "　", "").Replace(r.Name)
		}
		if q.ChangePct != nil {
			r.ChangePct = *q.ChangePct
		} else if q.PrevClose > 0 {
			r.ChangePct = (q.Last/q.PrevClose - 1) * 100
		}
		if q.Amount != nil {
			r.Turnover = *q.Amount
		} else if market == "US" {
			r.Turnover = q.Last * q.Volume
		}
		if market == "CN" {
			if q.LimitUp > 0 && q.Last >= q.LimitUp-0.005 {
				r.Limit = 1
			} else if q.LimitDown > 0 && q.Last <= q.LimitDown+0.005 && q.Volume > 0 {
				r.Limit = -1
			}
		} else if r.ChangePct >= 10 {
			r.Limit = 1
		} else if r.ChangePct <= -10 {
			r.Limit = -1
		}
		applyHistory(r, stats[u.Symbol], tradeDate, progress, market)
		rows = append(rows, r)
	}
	scoreRowsForMarket(market, rows)

	snapTime := now.In(bjLoc)
	if err := saveRows(ctx, db, market, tradeDate, snapTime, mc.Currency, rows); err != nil {
		return nil, err
	}

	summary := buildSummary(ctx, db, market, mc, tradeDate, snapTime, progress, opt.Final, rows, quotes, stats)
	sectorDailies := enrichSectorDailies(ctx, db, market, tradeDate, rows)
	attachSectorFacts(summary, sectorDailies)
	// Publish the numbers first (meta + treemap) so the page shows the new
	// snapshot time immediately; the LLM write-up (can take minutes when the
	// model endpoint is slow) is attached afterwards in a second write.
	if err := saveMeta(ctx, db, market, tradeDate, snapTime, opt.Final, summary, "", "", false); err != nil {
		return nil, err
	}
	if err := persistSectorDailies(ctx, db, market, tradeDate, sectorDailies, opt.Final); err != nil {
		if missingTable(err) {
			log.Printf("heatsnap %s: market_sector_daily table missing, skipping sector persist: %v", market, err)
		} else {
			return nil, fmt.Errorf("persist sector dailies: %w", err)
		}
	}
	tmSectors := 0
	if tm := buildTreemap(market, mc.Currency, tradeDate, snapTime, rows, inds); len(tm.Sectors) > 0 {
		if err := saveTreemap(ctx, db, tm); err == nil {
			tmSectors = len(tm.Sectors)
		}
	}
	rolled := 0
	if opt.Final && market == "CN" {
		// CN history comes from Tencent kline only for symbols without stats;
		// afterwards it is rolled forward from the final snapshot each day.
		var rerr error
		rolled, rerr = rollStats(ctx, db, market, tradeDate, rows, stats)
		if rerr != nil && statsErr == nil {
			statsErr = rerr
		}
	}
	if opt.Final {
		if _, perr := pruneOldHeatSnapshots(ctx, db, market, now.AddDate(0, 0, -45).Format("2006-01-02"), pruneHeatBatchSize, pruneHeatMaxBatches); perr != nil {
			log.Printf("heatsnap %s: prune old snapshots warning: %v", market, perr)
		}
	}

	// D4-15: 释放 MySQL GET_LOCK 与独占连接后再执行可能耗时数分钟的 LLM 复盘生成。
	prevAnalysisAt := previousAnalysisTime(ctx, db, market, tradeDate)
	releaseLock()

	source := ""
	if !opt.SkipAnalysis && (opt.Final || prevAnalysisAt.IsZero() || time.Since(prevAnalysisAt) >= 25*time.Minute) {
		var analysis string
		analysis, source = generateAnalysis(ctx, db, summary)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := saveAnalysisOnly(ctx, db, market, tradeDate, snapTime, analysis, source); err != nil {
			return nil, err
		}
	}
	res := map[string]any{
		"market": market, "tradeDate": tradeDate, "rows": len(rows), "universe": len(codes), "quotes": len(quotes),
		"statsRefreshed": statsRefreshed, "industries": len(inds), "analysis": source, "elapsedMs": time.Since(started).Milliseconds(),
		"final": opt.Final, "statsRolled": rolled, "treemapSectors": tmSectors,
	}
	if statsErr != nil {
		res["statsError"] = statsErr.Error()
	}
	return res, nil
}

func hasFinalCoverage(validRows, universe int) bool {
	if universe <= 0 {
		return false
	}
	return float64(validRows)/float64(universe) >= finalMinCoverageRatio
}

func coveragePct(validRows, universe int) float64 {
	if universe <= 0 {
		return 0
	}
	return float64(validRows) / float64(universe) * 100
}

func pruneOldHeatSnapshots(ctx context.Context, db *sql.DB, market, cutoffDate string, batchSize, maxBatches int) (int64, error) {
	if db == nil || batchSize <= 0 || maxBatches <= 0 {
		return 0, nil
	}
	var totalDeleted int64
	for i := 0; i < maxBatches; i++ {
		if ctx.Err() != nil {
			return totalDeleted, ctx.Err()
		}
		res, err := db.ExecContext(ctx, `DELETE FROM market_heat_snapshot WHERE market=? AND trade_date<? LIMIT ?`, market, cutoffDate, batchSize)
		if err != nil {
			return totalDeleted, err
		}
		affected, _ := res.RowsAffected()
		totalDeleted += affected
		if affected < int64(batchSize) {
			break
		}
	}
	return totalDeleted, nil
}

func saveAnalysisOnly(ctx context.Context, db *sql.DB, market, tradeDate string, snap time.Time, analysis, source string) error {
	st := snap.Format("2006-01-02 15:04:05")
	_, err := db.ExecContext(ctx, `UPDATE market_heat_snapshot_meta
SET analysis_text=?, analysis_source=?, analysis_time=?, update_time=NOW()
WHERE market=? AND trade_date=?`, analysis, source, st, market, tradeDate)
	return err
}

func hasHan(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}

func applyHistory(r *Row, st symStats, tradeDate string, progress float64, market string) {
	prev := make([]bar, 0, len(st.Bars))
	for _, b := range st.Bars {
		if b.Date < tradeDate {
			prev = append(prev, b)
		}
	}
	fresh := false
	if n := len(prev); n > 0 {
		if t1, e1 := time.Parse("2006-01-02", prev[n-1].Date); e1 == nil {
			if t2, e2 := time.Parse("2006-01-02", tradeDate); e2 == nil && t2.Sub(t1) <= 10*24*time.Hour {
				fresh = true
			}
		}
	}
	if fresh {
		n := len(prev)
		if n >= 5 && prev[n-5].Close > 0 {
			v := (r.Last/prev[n-5].Close - 1) * 100
			r.Chg5 = &v
		}
		if n >= 20 && prev[n-20].Close > 0 {
			v := (r.Last/prev[n-20].Close - 1) * 100
			r.Chg20 = &v
		}
		// streak: today's direction plus consecutive DB closes in same direction
		dir := 0
		if r.ChangePct > 0 {
			dir = 1
		} else if r.ChangePct < 0 {
			dir = -1
		}
		if dir != 0 {
			cnt := 1
			for i := n - 1; i >= 1; i-- {
				d := prev[i].Close - prev[i-1].Close
				if (dir > 0 && d > 0) || (dir < 0 && d < 0) {
					cnt++
				} else {
					break
				}
			}
			r.UpDays = cnt * dir
		}
		if r.VolumeRatio == nil && progress >= 0.05 && n >= 5 {
			avg := 0.0
			for _, b := range prev[n-5:] {
				avg += b.Volume
			}
			avg /= 5
			if avg > 0 && r.Volume > 0 {
				v := r.Volume / (avg * intradayVolumeProgress(progress))
				v = math.Round(v*100) / 100
				r.VolumeRatio = &v
			}
		}
	}
	hi := st.High52
	if r.High > hi {
		hi = r.High
	}
	if r.Last > hi {
		hi = r.Last
	}
	if hi > 0 {
		v := (r.Last/hi - 1) * 100
		r.From52 = &v
	}
}

// intradayVolumeProgress converts linear intraday progress (0..1, i.e. sessionProgressPct/100)
// to a concave U-shaped expectation with a 0.18 open floor so early-morning pace and volume
// ratios reflect opening volume concentration.
func intradayVolumeProgress(progress float64) float64 {
	if progress >= 1 {
		return 1
	}
	if progress <= 0 {
		return 0.18
	}
	return math.Max(0.18, math.Pow(progress, 0.72))
}

func pctRank(vals []float64) []float64 {
	m := len(vals)
	out := make([]float64, m)
	if m == 0 {
		return out
	}
	if m == 1 {
		out[0] = 0.5
		return out
	}
	idx := make([]int, m)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return vals[idx[a]] < vals[idx[b]] })
	denom := float64(m - 1)
	for i := 0; i < m; {
		j := i + 1
		for j < m && vals[idx[j]] == vals[idx[i]] {
			j++
		}
		avgRank := float64(i+j-1) / 2.0 / denom
		for k := i; k < j; k++ {
			out[idx[k]] = avgRank
		}
		i = j
	}
	return out
}

// scoreRows: 热度分 0-100 = 35% 成交额分位 + 20% 换手率分位(缩尾<=100%) + 20% |涨跌幅|分位 + 25% 量比分位.
// 缺失维度（如 TurnoverRate/VolumeRatio 为 nil）不以 0 参与排序，按其余可用维度权重重归一化，并采用平均秩消除同分字母序偏置。
func scoreRows(rows []*Row) {
	scoreRowsForMarket("", rows)
}

func scoreRowsForMarket(market string, rows []*Row) {
	n := len(rows)
	if n == 0 {
		return
	}
	type dimSpec struct {
		weight float64
		get    func(r *Row) (float64, bool)
	}
	dims := []dimSpec{
		{weight: 35, get: func(r *Row) (float64, bool) {
			if r.Turnover <= 0 {
				return 0, false
			}
			return r.Turnover, true
		}},
		{weight: 20, get: func(r *Row) (float64, bool) {
			if r.TurnoverRate == nil || math.IsNaN(*r.TurnoverRate) || math.IsInf(*r.TurnoverRate, 0) {
				return 0, false
			}
			// Winsorize extreme turnover outliers (e.g. micro-cap 9753% float glitches).
			tr := *r.TurnoverRate
			if tr > 100 {
				tr = 100
			}
			if tr < 0 {
				tr = 0
			}
			return tr, true
		}},
		{weight: 20, get: func(r *Row) (float64, bool) {
			return math.Abs(r.ChangePct), true
		}},
		{weight: 25, get: func(r *Row) (float64, bool) {
			if r.VolumeRatio == nil || math.IsNaN(*r.VolumeRatio) || math.IsInf(*r.VolumeRatio, 0) {
				return 0, false
			}
			return *r.VolumeRatio, true
		}},
	}
	wSum := make([]float64, n)
	wAvail := make([]float64, n)
	for _, d := range dims {
		var indices []int
		var vals []float64
		for i, r := range rows {
			if r.Turnover <= 0 {
				continue
			}
			if v, ok := d.get(r); ok {
				indices = append(indices, i)
				vals = append(vals, v)
			}
		}
		if len(indices) == 0 {
			continue
		}
		ranks := pctRank(vals)
		for k, idx := range indices {
			wSum[idx] += d.weight * ranks[k]
			wAvail[idx] += d.weight
		}
	}
	for i, r := range rows {
		if r.Turnover <= 0 || wAvail[i] <= 0 {
			r.Heat = 0
			continue
		}
		score := math.Round((wSum[i]/wAvail[i])*1000) / 10
		// Dampen US micro-cap penny stocks (< $1 or abnormal turnover spikes) so they cannot pollute top heat boards.
		if isMicroPennyNoise(market, r) {
			score = math.Min(math.Round(score*3.5)/10, 35.0)
		}
		r.Heat = score
	}
}

func nf(p *float64) any {
	if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
		return nil
	}
	return math.Round(*p*10000) / 10000
}

func saveRows(ctx context.Context, db *sql.DB, market, tradeDate string, snap time.Time, ccy string, rows []*Row) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for i := 0; i < len(rows); i += 300 {
		j := i + 300
		if j > len(rows) {
			j = len(rows)
		}
		var sb strings.Builder
		args := []any{}
		sb.WriteString(`INSERT INTO market_heat_snapshot (market, trade_date, snap_time, symbol, name, industry, last, prev_close, change_pct, turnover, volume,
turnover_rate, volume_ratio, amplitude, market_cap, pe, pb, chg_5d, chg_20d, from_52w_high, up_days, heat_score, limit_flag, currency) VALUES `)
		for k, r := range rows[i:j] {
			if k > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")
			cp, tv := r.ChangePct, r.Turnover
			args = append(args, market, tradeDate, snap.Format("2006-01-02 15:04:05"), r.Symbol, r.Name, nullStr(r.Industry),
				r.Last, r.Prev, nf(&cp), nf(&tv), r.Volume, nf(r.TurnoverRate), nf(r.VolumeRatio), nf(r.Amplitude), nf(r.MarketCap),
				nf(r.PE), nf(r.PB), nf(r.Chg5), nf(r.Chg20), nf(r.From52), r.UpDays, r.Heat, r.Limit, ccy)
		}
		sb.WriteString(` ON DUPLICATE KEY UPDATE snap_time=VALUES(snap_time), name=VALUES(name), industry=VALUES(industry), last=VALUES(last), prev_close=VALUES(prev_close),
change_pct=VALUES(change_pct), turnover=VALUES(turnover), volume=VALUES(volume), turnover_rate=VALUES(turnover_rate), volume_ratio=VALUES(volume_ratio),
amplitude=VALUES(amplitude), market_cap=VALUES(market_cap), pe=VALUES(pe), pb=VALUES(pb), chg_5d=VALUES(chg_5d), chg_20d=VALUES(chg_20d),
from_52w_high=VALUES(from_52w_high), up_days=VALUES(up_days), heat_score=VALUES(heat_score), limit_flag=VALUES(limit_flag), currency=VALUES(currency)`)
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func previousAnalysisTime(ctx context.Context, db *sql.DB, market, tradeDate string) time.Time {
	var t sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT DATE_FORMAT(analysis_time,'%Y-%m-%d %H:%i:%s') FROM market_heat_snapshot_meta WHERE market=? AND trade_date=? AND analysis_text IS NOT NULL AND analysis_text<>''`, market, tradeDate).Scan(&t)
	if t.Valid {
		if v, err := time.ParseInLocation("2006-01-02 15:04:05", t.String, bjLoc); err == nil {
			return v
		}
	}
	return time.Time{}
}

func saveMeta(ctx context.Context, db *sql.DB, market, tradeDate string, snap time.Time, final bool, s *Summary, analysis, source string, regenerated bool) error {
	js, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("marshal heat summary: %w", err)
	}
	fin := 0
	if final {
		fin = 1
	}
	st := snap.Format("2006-01-02 15:04:05")
	if regenerated {
		_, err = db.ExecContext(ctx, `INSERT INTO market_heat_snapshot_meta (market, trade_date, snap_time, is_final, total, advance, decline, flat, limit_up, limit_down,
turnover_total, turnover_avg5, heat_score, summary_json, analysis_text, analysis_source, analysis_time, update_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,NOW())
ON DUPLICATE KEY UPDATE snap_time=VALUES(snap_time), is_final=GREATEST(is_final,VALUES(is_final)), total=VALUES(total), advance=VALUES(advance), decline=VALUES(decline),
flat=VALUES(flat), limit_up=VALUES(limit_up), limit_down=VALUES(limit_down), turnover_total=VALUES(turnover_total), turnover_avg5=VALUES(turnover_avg5),
heat_score=VALUES(heat_score), summary_json=VALUES(summary_json), analysis_text=VALUES(analysis_text), analysis_source=VALUES(analysis_source),
analysis_time=VALUES(analysis_time), update_time=NOW()`,
			market, tradeDate, st, fin, s.Breadth.Total, s.Breadth.Advance, s.Breadth.Decline, s.Breadth.Flat, s.Breadth.LimitUp, s.Breadth.LimitDown,
			s.Turnover.Total, nf(s.Turnover.Avg5), s.Heat.Score, string(js), analysis, source, st)
		if err == nil && final {
			_, _ = db.ExecContext(ctx, `UPDATE market_heat_daily SET heat_score=?,heat_summary=?,update_time=NOW() WHERE market=? AND trade_date=?`, s.Heat.Score, legacyHeatSummary(s.Heat), market, tradeDate)
		}
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO market_heat_snapshot_meta (market, trade_date, snap_time, is_final, total, advance, decline, flat, limit_up, limit_down,
turnover_total, turnover_avg5, heat_score, summary_json, update_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,NOW())
ON DUPLICATE KEY UPDATE snap_time=VALUES(snap_time), is_final=GREATEST(is_final,VALUES(is_final)), total=VALUES(total), advance=VALUES(advance), decline=VALUES(decline),
flat=VALUES(flat), limit_up=VALUES(limit_up), limit_down=VALUES(limit_down), turnover_total=VALUES(turnover_total), turnover_avg5=VALUES(turnover_avg5),
heat_score=VALUES(heat_score), summary_json=VALUES(summary_json), update_time=NOW()`,
		market, tradeDate, st, fin, s.Breadth.Total, s.Breadth.Advance, s.Breadth.Decline, s.Breadth.Flat, s.Breadth.LimitUp, s.Breadth.LimitDown,
		s.Turnover.Total, nf(s.Turnover.Avg5), s.Heat.Score, string(js))
	if err == nil && final {
		_, _ = db.ExecContext(ctx, `UPDATE market_heat_daily SET heat_score=?,heat_summary=?,update_time=NOW() WHERE market=? AND trade_date=?`, s.Heat.Score, legacyHeatSummary(s.Heat), market, tradeDate)
	}
	return err
}

func legacyHeatSummary(heat HeatFact) string {
	data, err := json.Marshal(struct {
		Score      float64            `json:"score"`
		Components map[string]float64 `json:"components"`
		Regime     string             `json:"regime,omitempty"`
		ZScore     *float64           `json:"zscore,omitempty"`
		Pctile     *float64           `json:"pctile,omitempty"`
	}{heat.Score, heat.Components, heat.Regime, heat.ZScore, heat.Pctile})
	if err != nil {
		return ""
	}
	return string(data)
}
