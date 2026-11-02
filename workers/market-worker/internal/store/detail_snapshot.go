package store

// symbol_detail_snapshot (2026-10-30): 收盘后为每个标的预计算详情页「行情摘要 + 技术指标」，
// 写入 market_symbol_detail_snapshot；v5 data-api 只读。由 sys_job → sfp:job:queue:market → slow lane 驱动。
// 可续跑：每个标的按 calc_session 判断是否已算过本交易日，失败/重启后重入队即从未完成处继续。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const detailSnapDDL = `CREATE TABLE IF NOT EXISTS market_symbol_detail_snapshot (
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  trade_date VARCHAR(10) NOT NULL,
  prev_trade_date VARCHAR(10) NULL,
  open_price DOUBLE NULL, high_price DOUBLE NULL, low_price DOUBLE NULL, close_price DOUBLE NULL,
  prev_close DOUBLE NULL, volume DOUBLE NULL, turnover DOUBLE NULL,
  change_amt DOUBLE NULL, change_pct DOUBLE NULL,
  ma5 DOUBLE NULL, ma10 DOUBLE NULL, ma20 DOUBLE NULL, ma60 DOUBLE NULL, ma120 DOUBLE NULL, ma250 DOUBLE NULL,
  macd_dif DOUBLE NULL, macd_dea DOUBLE NULL, macd_hist DOUBLE NULL,
  rsi14 DOUBLE NULL, atr14 DOUBLE NULL, momentum_pct DOUBLE NULL, momentum_score DOUBLE NULL,
  trend VARCHAR(16) NULL, trend_label VARCHAR(16) NULL, prev_trend VARCHAR(16) NULL,
  support_price DOUBLE NULL, resistance_price DOUBLE NULL,
  high_52w DOUBLE NULL, low_52w DOUBLE NULL, bars INT NULL,
  split_adjusted TEXT NULL,
  signals_json TEXT NULL,
  calc_session VARCHAR(10) NULL,
  updated_at DATETIME NULL,
  PRIMARY KEY (market, symbol),
  KEY ix_msds_market_session (market, calc_session)
) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`

const detailRunDDL = `CREATE TABLE IF NOT EXISTS market_symbol_detail_run (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  job_type VARCHAR(32) NOT NULL,
  market VARCHAR(10) NOT NULL,
  session_date VARCHAR(10) NOT NULL,
  status VARCHAR(16) NOT NULL,
  total INT NULL, done INT NULL, skipped INT NULL, failed INT NULL,
  note TEXT NULL,
  started_at DATETIME NULL, finished_at DATETIME NULL,
  KEY ix_msdr (job_type, market, session_date)
) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`

type dBar struct {
	D                string
	O, H, L, C, V, T float64
}

// DetailSnapshot computes indicator snapshots for every symbol of a market.
func (s *Service) DetailSnapshot(ctx context.Context, market string, force bool, symbols []string, chainAI bool) (map[string]any, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	if market == "" {
		market = "US"
	}
	for _, ddl := range []string{detailSnapDDL, detailRunDDL} {
		if _, err := s.db.ExecContext(ctx, ddl); err != nil {
			return nil, fmt.Errorf("ddl: %w", err)
		}
	}
	// latest trade date with real coverage for this market (holiday / weekend => unchanged => skip)
	var session string
	err := s.db.QueryRowContext(ctx, `SELECT trade_date FROM market_price_history_daily
WHERE trade_date>=? AND market=? GROUP BY trade_date HAVING COUNT(*)>=? ORDER BY trade_date DESC LIMIT 1`,
		time.Now().AddDate(0, 0, -15).Format("2006-01-02"), market, minCoverage(market)).Scan(&session)
	if err != nil {
		return nil, fmt.Errorf("session: %w", err)
	}
	if len(symbols) == 0 {
		rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT symbol FROM market_price_history_daily WHERE trade_date>=? AND market=?`,
			sessionMinus(session, 20), market)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sym string
			if rows.Scan(&sym) == nil && sym != "" {
				symbols = append(symbols, sym)
			}
		}
		rows.Close()
	}
	sort.Strings(symbols)
	todo := symbols
	skipped := 0
	if !force {
		done := map[string]bool{}
		rows, err := s.db.QueryContext(ctx, `SELECT symbol FROM market_symbol_detail_snapshot WHERE market=? AND calc_session=? AND trade_date=?`, market, session, session)
		if err == nil {
			for rows.Next() {
				var sym string
				if rows.Scan(&sym) == nil {
					done[sym] = true
				}
			}
			rows.Close()
		}
		todo = todo[:0:0]
		for _, sym := range symbols {
			if done[sym] {
				skipped++
				continue
			}
			todo = append(todo, sym)
		}
	}
	started := time.Now()
	res, _ := s.db.ExecContext(ctx, `INSERT INTO market_symbol_detail_run(job_type,market,session_date,status,total,done,skipped,failed,started_at) VALUES('symbol_detail_snapshot',?,?,'running',?,0,?,0,NOW())`,
		market, session, len(symbols), skipped)
	var runID int64
	if res != nil {
		runID, _ = res.LastInsertId()
	}
	done, failed := 0, 0
	lastErr := ""
	from := sessionMinus(session, 420)
	const batch = 150
	for i := 0; i < len(todo); i += batch {
		if ctx.Err() != nil {
			break
		}
		end := i + batch
		if end > len(todo) {
			end = len(todo)
		}
		chunk := todo[i:end]
		bars, err := s.loadDetailBars(ctx, market, chunk, from, session)
		if err != nil {
			failed += len(chunk)
			lastErr = "load: " + err.Error()
			continue
		}
		var rowsOut []detailRow
		for _, sym := range chunk {
			b := bars[sym]
			if len(b) < 2 {
				continue
			}
			rowsOut = append(rowsOut, computeDetail(market, sym, b, session))
		}
		if err := s.upsertDetail(ctx, rowsOut); err != nil {
			// 批量失败时逐行重试，单个坏数据不拖累整批
			for _, r := range rowsOut {
				if e2 := s.upsertDetail(ctx, []detailRow{r}); e2 != nil {
					failed++
					lastErr = r.Symbol + ": " + e2.Error()
				} else {
					done++
				}
			}
		} else {
			done += len(rowsOut)
		}
		if runID > 0 {
			_, _ = s.db.ExecContext(ctx, `UPDATE market_symbol_detail_run SET done=?,failed=? WHERE id=?`, done, failed, runID)
		}
	}
	status := "done"
	if lastErr != "" && runID > 0 {
		_, _ = s.db.ExecContext(ctx, `UPDATE market_symbol_detail_run SET note=? WHERE id=?`, truncateNote(lastErr), runID)
	}
	if ctx.Err() != nil {
		status = "interrupted"
	}
	if runID > 0 {
		_, _ = s.db.ExecContext(ctx, `UPDATE market_symbol_detail_run SET status=?,done=?,failed=?,finished_at=NOW() WHERE id=?`, status, done, failed, runID)
	}
	out := map[string]any{"market": market, "session": session, "total": len(symbols), "computed": done,
		"skipped": skipped, "failed": failed, "elapsedSec": int(time.Since(started).Seconds())}
	// 指标算完 → 直接把该市场的 AI 研判排程任务投到 llm 队列（排程本身幂等，秒级）
	if chainAI && status == "done" && s.rdb != nil {
		job := map[string]any{"type": "symbol_ai_digest", "payload": map[string]any{"market": market, "trigger": "chain"},
			"jobId": strings.ReplaceAll(fmt.Sprintf("%d%s", time.Now().UnixNano(), market), "-", ""), "queue": "llm",
			"enqueuedAt": time.Now().Format("2006-01-02 15:04:05"), "retries": 0}
		if raw, err := json.Marshal(job); err == nil {
			if err := s.rdb.LPush(ctx, "sfp:job:queue:llm", raw).Err(); err == nil {
				out["aiDigestEnqueued"] = true
			}
		}
	}
	return out, nil
}

func minCoverage(market string) int {
	switch market {
	case "CN":
		return 4000
	case "HK":
		return 2000
	}
	return 4000
}

func sessionMinus(session string, days int) string {
	t, err := time.Parse("2006-01-02", session)
	if err != nil {
		return session
	}
	return t.AddDate(0, 0, -days).Format("2006-01-02")
}

func (s *Service) loadDetailBars(ctx context.Context, market string, syms []string, from, to string) (map[string][]dBar, error) {
	args := make([]any, 0, len(syms)+3)
	ph := make([]string, len(syms))
	for i, sym := range syms {
		ph[i] = "?"
		args = append(args, sym)
	}
	args = append(args, from, to, market)
	q := `SELECT symbol,trade_date,open_price,high_price,low_price,close_price,volume,turnover FROM market_price_history_daily
WHERE symbol IN (` + strings.Join(ph, ",") + `) AND trade_date>=? AND trade_date<=? AND market=? ORDER BY symbol,trade_date`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]dBar{}
	for rows.Next() {
		var sym, d string
		var o, h, l, c, v, t sql.NullFloat64
		if err := rows.Scan(&sym, &d, &o, &h, &l, &c, &v, &t); err != nil {
			return nil, err
		}
		if !c.Valid || c.Float64 <= 0 {
			continue
		}
		b := dBar{D: d, O: o.Float64, H: h.Float64, L: l.Float64, C: c.Float64, V: v.Float64, T: t.Float64}
		if b.O <= 0 {
			b.O = b.C
		}
		if b.H <= 0 {
			b.H = math.Max(b.O, b.C)
		}
		if b.L <= 0 {
			b.L = math.Min(b.O, b.C)
		}
		out[sym] = append(out[sym], b)
	}
	return out, rows.Err()
}

var splitRatios = []float64{2, 3, 4, 5, 6, 8, 10, 12, 15, 20, 25, 30, 40, 50, 100}

// splitAdjust: 读时复权（不改库）。prev_close/open 与 prev_close/close 同时贴近拆/合股比例时，
// 把之前的 K 按比例换算。返回说明串。
func splitAdjust(b []dBar) string {
	var notes []string
	for i := len(b) - 1; i >= 1; i-- {
		pc, o, c := b[i-1].C, b[i].O, b[i].C
		if pc <= 0 || o <= 0 || c <= 0 {
			continue
		}
		f := matchSplit(pc/o, pc/c)
		if f == 0 {
			continue
		}
		for j := 0; j < i; j++ {
			b[j].O /= f
			b[j].H /= f
			b[j].L /= f
			b[j].C /= f
			b[j].V *= f
		}
		notes = append(notes, fmt.Sprintf("%s:%g", b[i].D, roundN(f, 4)))
	}
	return strings.Join(notes, ",")
}

func matchSplit(ro, rc float64) float64 {
	for _, n := range splitRatios {
		if math.Abs(ro-n)/n < 0.04 && math.Abs(rc-n)/n < 0.15 {
			return n
		}
		inv := 1 / n
		if math.Abs(ro-inv)/inv < 0.04 && math.Abs(rc-inv)/inv < 0.15 {
			return inv
		}
	}
	return 0
}

type detailRow struct {
	Market, Symbol, TradeDate, PrevDate     string
	O, H, L, C, PrevClose, V, T             float64
	ChangeAmt, ChangePct                    float64
	MA                                      [6]*float64
	DIF, DEA, Hist, RSI, ATR, Mom, MomScore *float64
	Trend, TrendLabel, PrevTrend            string
	Support, Resistance, High52, Low52      *float64
	Bars                                    int
	Split, Signals, Session                 string
}

func fp(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	r := roundN(v, 4)
	return &r
}

func roundN(v float64, n int) float64 {
	p := math.Pow(10, float64(n))
	return math.Round(v*p) / p
}

func smaAt(c []float64, n, at int) float64 {
	if at+1 < n {
		return math.NaN()
	}
	s := 0.0
	for i := at - n + 1; i <= at; i++ {
		s += c[i]
	}
	return s / float64(n)
}

func emaSeries(v []float64, n int) []float64 {
	out := make([]float64, len(v))
	k := 2.0 / float64(n+1)
	for i := range v {
		if i == 0 {
			out[i] = v[0]
		} else {
			out[i] = v[i]*k + out[i-1]*(1-k)
		}
	}
	return out
}

func wilderRSI(c []float64, n int) []float64 {
	out := make([]float64, len(c))
	for i := range out {
		out[i] = math.NaN()
	}
	if len(c) <= n {
		return out
	}
	var g, l float64
	for i := 1; i <= n; i++ {
		d := c[i] - c[i-1]
		if d > 0 {
			g += d
		} else {
			l -= d
		}
	}
	g /= float64(n)
	l /= float64(n)
	rs := func() float64 {
		if l == 0 {
			if g == 0 {
				return 50
			}
			return 100
		}
		return 100 - 100/(1+g/l)
	}
	out[n] = rs()
	for i := n + 1; i < len(c); i++ {
		d := c[i] - c[i-1]
		gg, ll := 0.0, 0.0
		if d > 0 {
			gg = d
		} else {
			ll = -d
		}
		g = (g*float64(n-1) + gg) / float64(n)
		l = (l*float64(n-1) + ll) / float64(n)
		out[i] = rs()
	}
	return out
}

func wilderATR(b []dBar, n int) []float64 {
	out := make([]float64, len(b))
	for i := range out {
		out[i] = math.NaN()
	}
	if len(b) <= n {
		return out
	}
	tr := func(i int) float64 {
		pc := b[i-1].C
		return math.Max(b[i].H-b[i].L, math.Max(math.Abs(b[i].H-pc), math.Abs(b[i].L-pc)))
	}
	s := 0.0
	for i := 1; i <= n; i++ {
		s += tr(i)
	}
	a := s / float64(n)
	out[n] = a
	for i := n + 1; i < len(b); i++ {
		a = (a*float64(n-1) + tr(i)) / float64(n)
		out[i] = a
	}
	return out
}

func trendAt(c []float64, at int) (string, string) {
	ma20 := smaAt(c, 20, at)
	ma60 := smaAt(c, 60, at)
	ma20p := smaAt(c, 20, at-5)
	if math.IsNaN(ma20) || math.IsNaN(ma20p) {
		return "", "--"
	}
	price := c[at]
	if math.IsNaN(ma60) {
		ma60 = ma20
	}
	switch {
	case price > ma20 && ma20 >= ma60 && ma20 > ma20p:
		return "UP", "上升"
	case price < ma20 && ma20 <= ma60 && ma20 < ma20p:
		return "DOWN", "下降"
	}
	return "SIDEWAYS", "震荡"
}

func rsiZone(r float64) string {
	switch {
	case math.IsNaN(r):
		return ""
	case r >= 70:
		return "overbought"
	case r <= 30:
		return "oversold"
	}
	return "neutral"
}

func minLow(b []dBar, from, to int) float64 {
	m := math.Inf(1)
	for i := from; i <= to; i++ {
		if i >= 0 && b[i].L > 0 && b[i].L < m {
			m = b[i].L
		}
	}
	return m
}

func maxHigh(b []dBar, from, to int) float64 {
	m := math.Inf(-1)
	for i := from; i <= to; i++ {
		if i >= 0 && b[i].H > m {
			m = b[i].H
		}
	}
	return m
}

func computeDetail(market, sym string, b []dBar, session string) detailRow {
	split := splitAdjust(b)
	n := len(b)
	last, prev := b[n-1], b[n-2]
	c := make([]float64, n)
	for i := range b {
		c[i] = b[i].C
	}
	r := detailRow{Market: market, Symbol: sym, TradeDate: last.D, PrevDate: prev.D,
		O: last.O, H: last.H, L: last.L, C: last.C, PrevClose: prev.C, V: last.V, T: last.T,
		Bars: n, Split: clipNote(split, 250), Session: session}
	r.ChangeAmt = roundN(last.C-prev.C, 4)
	if prev.C > 0 {
		r.ChangePct = roundN((last.C/prev.C-1)*100, 4)
	}
	for k, p := range []int{5, 10, 20, 60, 120, 250} {
		r.MA[k] = fp(smaAt(c, p, n-1))
	}
	e12, e26 := emaSeries(c, 12), emaSeries(c, 26)
	dif := make([]float64, n)
	for i := range c {
		dif[i] = e12[i] - e26[i]
	}
	dea := emaSeries(dif, 9)
	if n >= 35 {
		r.DIF, r.DEA, r.Hist = fp(dif[n-1]), fp(dea[n-1]), fp(2*(dif[n-1]-dea[n-1]))
	}
	rsi := wilderRSI(c, 14)
	r.RSI = fp(rsi[n-1])
	atr := wilderATR(b, 14)
	r.ATR = fp(atr[n-1])
	if n > 20 && c[n-21] > 0 {
		m := (c[n-1]/c[n-21] - 1) * 100
		r.Mom = fp(m)
		r.MomScore = fp(math.Round(math.Max(0, math.Min(100, 50+m*2.5))))
	}
	r.Trend, r.TrendLabel = trendAt(c, n-1)
	if n >= 2 {
		r.PrevTrend, _ = trendAt(c, n-2)
	}
	sup := minLow(b, n-20, n-1)
	res := maxHigh(b, n-20, n-1)
	r.Support, r.Resistance = fp(sup), fp(res)
	start52 := n - 250
	r.High52, r.Low52 = fp(maxHigh(b, start52, n-1)), fp(minLow(b, start52, n-1))
	// signals for AI re-run selection
	sig := map[string]any{}
	prevSup := minLow(b, n-21, n-2)
	prevRes := maxHigh(b, n-21, n-2)
	if !math.IsInf(prevSup, 0) && last.C < prevSup {
		sig["breakSupport"] = true
	}
	if !math.IsInf(prevRes, 0) && last.C > prevRes {
		sig["breakResistance"] = true
	}
	if r.PrevTrend != "" && r.Trend != "" && r.PrevTrend != r.Trend {
		sig["trendChange"] = r.PrevTrend + "->" + r.Trend
	}
	if n >= 2 {
		z1, z0 := rsiZone(rsi[n-1]), rsiZone(rsi[n-2])
		if z1 != "" && z0 != "" && z1 != z0 {
			sig["rsiZoneChange"] = z0 + "->" + z1
		}
	}
	if math.Abs(r.ChangePct) > 3 {
		sig["bigMove"] = r.ChangePct
	}
	if split != "" {
		sig["splitAdjusted"] = split
	}
	js, _ := json.Marshal(sig)
	r.Signals = string(js)
	return r
}

func (s *Service) upsertDetail(ctx context.Context, rows []detailRow) error {
	if len(rows) == 0 {
		return nil
	}
	const cols = 38
	ph := "(" + strings.TrimSuffix(strings.Repeat("?,", cols), ",") + ")"
	var parts []string
	var args []any
	for _, r := range rows {
		parts = append(parts, ph)
		args = append(args, r.Market, r.Symbol, r.TradeDate, r.PrevDate, r.O, r.H, r.L, r.C, r.PrevClose, r.V, r.T,
			r.ChangeAmt, r.ChangePct, r.MA[0], r.MA[1], r.MA[2], r.MA[3], r.MA[4], r.MA[5],
			r.DIF, r.DEA, r.Hist, r.RSI, r.ATR, r.Mom, r.MomScore, r.Trend, r.TrendLabel, r.PrevTrend,
			r.Support, r.Resistance, r.High52, r.Low52, r.Bars, r.Split, r.Signals, r.Session, time.Now().UTC().Format("2006-01-02 15:04:05"))
	}
	q := `INSERT INTO market_symbol_detail_snapshot (market,symbol,trade_date,prev_trade_date,open_price,high_price,low_price,close_price,prev_close,volume,turnover,
change_amt,change_pct,ma5,ma10,ma20,ma60,ma120,ma250,macd_dif,macd_dea,macd_hist,rsi14,atr14,momentum_pct,momentum_score,trend,trend_label,prev_trend,
support_price,resistance_price,high_52w,low_52w,bars,split_adjusted,signals_json,calc_session,updated_at) VALUES ` + strings.Join(parts, ",") + `
ON DUPLICATE KEY UPDATE trade_date=VALUES(trade_date),prev_trade_date=VALUES(prev_trade_date),open_price=VALUES(open_price),high_price=VALUES(high_price),
low_price=VALUES(low_price),close_price=VALUES(close_price),prev_close=VALUES(prev_close),volume=VALUES(volume),turnover=VALUES(turnover),change_amt=VALUES(change_amt),
change_pct=VALUES(change_pct),ma5=VALUES(ma5),ma10=VALUES(ma10),ma20=VALUES(ma20),ma60=VALUES(ma60),ma120=VALUES(ma120),ma250=VALUES(ma250),macd_dif=VALUES(macd_dif),
macd_dea=VALUES(macd_dea),macd_hist=VALUES(macd_hist),rsi14=VALUES(rsi14),atr14=VALUES(atr14),momentum_pct=VALUES(momentum_pct),momentum_score=VALUES(momentum_score),
trend=VALUES(trend),trend_label=VALUES(trend_label),prev_trend=VALUES(prev_trend),support_price=VALUES(support_price),resistance_price=VALUES(resistance_price),
high_52w=VALUES(high_52w),low_52w=VALUES(low_52w),bars=VALUES(bars),split_adjusted=VALUES(split_adjusted),signals_json=VALUES(signals_json),
calc_session=VALUES(calc_session),updated_at=VALUES(updated_at)`
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

func truncateNote(s string) string {
	if len(s) > 1000 {
		return s[:1000]
	}
	return s
}

func clipNote(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := strings.LastIndex(s[:n], ",")
	if cut <= 0 {
		cut = n
	}
	return s[:cut] + ",…"
}
