package store

// split_adjust (2026-10-30): 美股拆股/合股每日自动检测 + 前复权。
// 流程：① 回补行修正（历史补拉/最近10日重拉把已复权行覆盖回 sina 原始价 → 按已确认事件重新复权）
//       ② 候选发现（StockAnalysis 近期拆股列表 + 库内最近交易日价格断崖 + 登记表 pending 事件 + payload.symbols）
//       ③ Yahoo 拆股事件确认 + 库内未复权校验 + 复权后与 Yahoo 全段收盘对比（≥97% 在 ±7% 内且优于复权前）
//          比例非整数（疑似分拆 spin-off）还需 StockAnalysis 第二来源一致
//       ④ 确认后：逐标的备份(market_split_adj_backup, 保留30天) → 前复权(价/比例, 量×比例, source 加 |qfq) → 登记 applied
//       ⑤ 受影响标的：投递强制详情快照；新确认事件的标的 AI 研判任务置 pending（拆股复权重算）
// 不确定的一律只登记 pending/skipped，不改数据。所有动作写 market_split_adj_log。
// market_price_history_daily.source 含 '|' 表示该行已复权（|qfq/|adj10/|fixyh），不得重复复权。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const splitEventDDL = `CREATE TABLE IF NOT EXISTS market_split_event (
  market VARCHAR(10) NOT NULL, symbol VARCHAR(32) NOT NULL, ex_date VARCHAR(10) NOT NULL,
  ratio DOUBLE NOT NULL, label VARCHAR(32) NULL, status VARCHAR(16) NOT NULL DEFAULT 'pending',
  source VARCHAR(64) NULL, note VARCHAR(500) NULL, rows_adj INT NULL,
  detected_at DATETIME NULL, applied_at DATETIME NULL, updated_at DATETIME NULL,
  PRIMARY KEY (market, symbol, ex_date), KEY ix_mse_status (status, market)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`

const splitLogDDL = `CREATE TABLE IF NOT EXISTS market_split_adj_log (
  id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY, run_id BIGINT NULL, market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL, ex_date VARCHAR(10) NULL, action VARCHAR(32) NOT NULL, rows_n INT NULL,
  note VARCHAR(500) NULL, created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, KEY ix_msal_sym (symbol), KEY ix_msal_run (run_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`

const splitBakDDL = `CREATE TABLE IF NOT EXISTS market_split_adj_backup (
  run_id BIGINT NOT NULL, row_id BIGINT NOT NULL, symbol VARCHAR(32) NOT NULL, trade_date VARCHAR(10) NOT NULL,
  open_price FLOAT NULL, high_price FLOAT NULL, low_price FLOAT NULL, close_price FLOAT NULL, volume FLOAT NULL,
  source VARCHAR(32) NULL, backed_up_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (run_id, row_id), KEY ix_msab_sym (symbol), KEY ix_msab_time (backed_up_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`

type splitEv struct {
	Ex    string
	Ratio float64 // numerator/denominator: 拆股 >1，合股 <1；复权前价 / ratio
	Label string
}

type splitBar struct {
	Date                string
	Open, Close, Volume float64
	Tagged              bool
}

var splitHTTP = &http.Client{Timeout: 25 * time.Second}

const splitUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"

// SplitAdjust is the daily split-detection + forward-adjust job (market queue, slow lane).
func (s *Service) SplitAdjust(ctx context.Context, payload map[string]any) (map[string]any, error) {
	market := "US"
	dry := false
	if v, ok := payload["dryRun"].(bool); ok {
		dry = v
	}
	maxYahoo := 80
	if v, ok := payload["maxYahoo"].(float64); ok && v > 0 {
		maxYahoo = int(v)
	}
	cliffDays := 12
	if v, ok := payload["cliffDays"].(float64); ok && v > 0 {
		cliffDays = int(v)
	}
	for _, ddl := range []string{splitEventDDL, splitLogDDL, splitBakDDL, detailRunDDL} {
		if _, err := s.db.ExecContext(ctx, ddl); err != nil {
			return nil, fmt.Errorf("ddl: %w", err)
		}
	}
	started := time.Now()
	today := time.Now().In(nyLoc()).Format("2006-01-02")
	var runID int64
	if !dry {
		if res, err := s.db.ExecContext(ctx, `INSERT INTO market_symbol_detail_run(job_type,market,session_date,status,total,done,skipped,failed,started_at) VALUES('split_adjust',?,?,'running',0,0,0,0,NOW())`, market, today); err == nil {
			runID, _ = res.LastInsertId()
		}
	}
	logf := func(sym, ex, action string, n int, note string) {
		if dry {
			return
		}
		_, _ = s.db.ExecContext(ctx, `INSERT INTO market_split_adj_log(run_id,market,symbol,ex_date,action,rows_n,note) VALUES(?,?,?,?,?,?,?)`,
			runID, market, sym, nullStr(ex), action, n, truncateNote(note))
	}
	out := map[string]any{"market": market, "dryRun": dry}
	affected := map[string]bool{}
	newly := map[string]bool{}

	// ---- ① 回补行修正 ----
	applied, err := s.loadSplitEvents(ctx, market, "applied")
	if err != nil {
		return nil, err
	}
	refixRows := 0
	for sym, evs := range applied {
		if ctx.Err() != nil {
			break
		}
		n, err := s.refixUntagged(ctx, runID, market, sym, evs, dry)
		if err != nil {
			logf(sym, "", "refix_error", 0, err.Error())
			continue
		}
		if n > 0 {
			refixRows += n
			affected[sym] = true
			logf(sym, "", "refix_backfill", n, "回补/重拉的未复权行按已确认事件重新前复权")
		}
	}
	out["refixRows"] = refixRows
	out["refixSymbols"] = len(affected)

	// ---- ② 候选 ----
	known := map[string]string{}       // sym|ex -> status
	cliffCooldown := map[string]bool{} // rejected within 15 days
	if rows, err := s.db.QueryContext(ctx, `SELECT symbol,ex_date,status,updated_at FROM market_split_event WHERE market=?`, market); err == nil {
		cutoff := time.Now().Add(-15 * 24 * time.Hour)
		for rows.Next() {
			var a, b, c string
			var upd sql.NullTime
			if rows.Scan(&a, &b, &c, &upd) == nil {
				known[a+"|"+b] = c
				if c == "rejected" && upd.Valid && upd.Time.After(cutoff) {
					cliffCooldown[a] = true
				}
			}
		}
		rows.Close()
	}
	cand := map[string][]string{}
	add := func(sym, why string) { cand[sym] = append(cand[sym], why) }
	saList, saErr := fetchSARecentSplits(ctx)
	if saErr != nil {
		logf("-", "", "sa_list_error", 0, saErr.Error())
	}
	cut45 := time.Now().AddDate(0, 0, -45).Format("2006-01-02")
	for _, e := range saList {
		if e.Ex >= cut45 && known[e.Sym+"|"+e.Ex] == "" {
			add(e.Sym, "sa_list")
		}
	}
	cliffs, err := s.splitCliffScan(ctx, market, cliffDays)
	if err != nil {
		logf("-", "", "cliff_scan_error", 0, err.Error())
	}
	for sym, c := range cliffs {
		if known[sym+"|"+c] == "" && !cliffCooldown[sym] {
			add(sym, "cliff")
		}
	}
	if rows, err := s.db.QueryContext(ctx, `SELECT symbol FROM market_split_event WHERE market=? AND status='pending' AND ex_date>=?`, market,
		time.Now().AddDate(0, 0, -60).Format("2006-01-02")); err == nil {
		for rows.Next() {
			var a string
			if rows.Scan(&a) == nil {
				add(a, "pending")
			}
		}
		rows.Close()
	}
	for _, x := range listFromAny(payload["symbols"]) {
		add(strings.ToUpper(x), "manual")
	}
	syms := make([]string, 0, len(cand))
	for k := range cand {
		syms = append(syms, k)
	}
	liquidity := s.loadRecentLiquidity(ctx, market)
	sortSplitCandidates(syms, cand, liquidity)
	out["candidates"] = len(syms)
	if len(syms) > maxYahoo {
		logf("-", "", "candidates_capped", len(syms), fmt.Sprintf("候选 %d 超过上限 %d，余下下次运行", len(syms), maxYahoo))
		syms = syms[:maxYahoo]
	}

	// ---- ③④ 确认 + 复权 ----
	confirmed, pending, rejected := 0, 0, 0
	var details []string
	for i, sym := range syms {
		if ctx.Err() != nil {
			break
		}
		if i > 0 {
			time.Sleep(700 * time.Millisecond) // Yahoo 限速
		}
		ycl, yev, err := fetchYahooDaily(ctx, sym)
		if err != nil {
			logf(sym, "", "yahoo_error", 0, strings.Join(cand[sym], ",")+": "+err.Error())
			continue
		}
		bars, err := s.loadSplitBars(ctx, market, sym)
		if err != nil || len(bars) < 5 {
			continue
		}
		mn, mx := bars[0].Date, bars[len(bars)-1].Date
		found := false
		for _, e := range yev {
			if e.Ex <= mn || e.Ex > mx {
				continue
			}
			st := known[sym+"|"+e.Ex]
			if st == "applied" || st == "rejected" || st == "skipped" {
				continue
			}
			found = true
			if !cleanRatio(e.Ratio) && e.Ratio > 0.8 && e.Ratio < 1.25 {
				note := "非整数小比例(分拆/股票股利)，按规则不复权"
				if !dry {
					s.upsertSplitEvent(ctx, market, sym, e, "skipped", "yahoo", note, 0)
				}
				logf(sym, e.Ex, "skipped", 0, note)
				continue
			}
			ok, note := checkSplit(bars, ycl, e)
			if ok && !cleanRatio(e.Ratio) {
				saOK := false
				for _, x := range saList {
					if x.Sym == sym && math.Abs(x.Ex2Days(e.Ex)) <= 3 && math.Abs(math.Log(x.Ratio/e.Ratio)) < 0.03 {
						saOK = true
					}
				}
				if !saOK {
					if r, d, err := fetchSALastSplit(ctx, sym); err == nil && math.Abs(math.Log(r/e.Ratio)) < 0.03 && absDays(d, e.Ex) <= 3 {
						saOK = true
					}
				}
				if !saOK {
					ok = false
					note = "比例非整数且 StockAnalysis 无一致拆股记录（疑似分拆/特别分红），不改；" + note
				}
			}
			if !ok {
				// 库内已与 Yahoo 复权价一致 → skipped（无需改库）；其余继续 pending 等待下次
				st, act := "pending", "pending"
				if strings.Contains(note, "无需复权") {
					st, act = "skipped", "skipped_noop"
				} else {
					pending++
				}
				if !dry {
					s.upsertSplitEvent(ctx, market, sym, e, st, "yahoo", note, 0)
				}
				logf(sym, e.Ex, act, 0, note)
				details = append(details, sym+" "+e.Ex+" "+e.Label+" "+act+": "+note)
				continue
			}
			n := 0
			if !dry {
				n, err = s.applySplit(ctx, runID, market, sym, e)
				if err != nil {
					logf(sym, e.Ex, "apply_error", 0, err.Error())
					continue
				}
				s.upsertSplitEvent(ctx, market, sym, e, "applied", "yahoo+db", note, n)
				known[sym+"|"+e.Ex] = "applied"
			}
			confirmed++
			affected[sym] = true
			newly[sym] = true
			logf(sym, e.Ex, "applied", n, note)
			details = append(details, fmt.Sprintf("%s %s %s applied rows=%d", sym, e.Ex, e.Label, n))
			// 后续事件的校验需要最新数据
			bars, _ = s.loadSplitBars(ctx, market, sym)
		}
		if !found {
			for _, w := range cand[sym] {
				if w == "cliff" {
					ex := cliffs[sym]
					if !dry && ex != "" {
						s.upsertSplitEvent(ctx, market, sym, splitEv{Ex: ex, Ratio: 1, Label: "cliff_no_yahoo"}, "rejected", "cliff_no_yahoo", "库内价格断崖但 Yahoo 无拆股事件(15日冷却)", 0)
						known[sym+"|"+ex] = "rejected"
						cliffCooldown[sym] = true
					}
					rejected++
					logf(sym, ex, "cliff_no_yahoo", 0, "库内价格断崖但 Yahoo 无拆股事件，已标记 rejected(15日冷却)")
					break
				}
			}
		}
	}
	out["confirmed"], out["pending"], out["rejected"] = confirmed, pending, rejected
	if len(details) > 0 {
		out["details"] = details
	}

	// Best-effort sync of market_adj_factor for all affected symbols (non-fatal).
	if !dry && len(affected) > 0 {
		adjSynced := 0
		for sym := range affected {
			if ctx.Err() != nil {
				break
			}
			if nAdj, adjErr := s.syncAdjFactorBestEffort(ctx, market, sym); adjErr != nil {
				slog.Warn("market_adj_factor sync failed (best-effort)", "market", market, "symbol", sym, "err", adjErr)
				logf(sym, "", "adj_factor_warn", 0, adjErr.Error())
			} else if nAdj > 0 {
				adjSynced += nAdj
			}
		}
		out["adjFactorRows"] = adjSynced
	}

	// ---- ⑤ 快照 + AI ----
	if !dry && len(affected) > 0 && s.rdb != nil {
		list := make([]string, 0, len(affected))
		for k := range affected {
			list = append(list, k)
		}
		sort.Strings(list)
		job := map[string]any{"type": "symbol_detail_snapshot", "payload": map[string]any{"market": market, "force": true, "symbols": list},
			"jobId": fmt.Sprintf("splitadj%d", time.Now().UnixNano()), "queue": "market",
			"enqueuedAt": time.Now().Format("2006-01-02 15:04:05"), "retries": 0}
		if raw, err := json.Marshal(job); err == nil {
			if err := s.rdb.LPush(ctx, "sfp:job:queue:market", raw).Err(); err == nil {
				out["snapshotEnqueued"] = len(list)
			}
		}
	}
	if !dry && len(newly) > 0 {
		var sess string
		_ = s.db.QueryRowContext(ctx, `SELECT MAX(calc_session) FROM market_symbol_detail_snapshot WHERE market=?`, market).Scan(&sess)
		if sess != "" {
			n := 0
			for sym := range newly {
				r, err := s.db.ExecContext(ctx, `INSERT INTO symbol_ai_digest_task(market,symbol,session_date,priority,reason,status) VALUES(?,?,?,2,'拆股复权重算','pending')
ON DUPLICATE KEY UPDATE status=IF(status='running',status,'pending'), priority=LEAST(priority,2), reason='拆股复权重算', attempts=0, last_error=NULL`, market, sym, sess)
				if err == nil {
					if a, _ := r.RowsAffected(); a > 0 {
						n++
					}
				}
			}
			out["aiPending"] = n
		}
	}
	if !dry {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM market_split_adj_backup WHERE backed_up_at < NOW() - INTERVAL 30 DAY LIMIT 50000`)
	}
	// 流动股断崖健康度：LAG 窗口替代相关子查询（只统计，不改库）
	if !dry {
		var cliffN int
		errH := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (
  SELECT symbol FROM (
    SELECT p.symbol, p.close_price,
      LAG(p.close_price) OVER (PARTITION BY p.symbol ORDER BY p.trade_date) prev
    FROM market_price_history_daily p
    INNER JOIN (
      SELECT symbol FROM (
        SELECT symbol, ROW_NUMBER() OVER (ORDER BY SUM(IFNULL(turnover,0)) DESC) rn
        FROM market_price_history_daily
        WHERE market=? AND trade_date>=DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 45 DAY),'%Y-%m-%d')
          AND symbol NOT LIKE '^%' AND IFNULL(close_price,0)>=2
        GROUP BY symbol
      ) t WHERE rn<=150
    ) top ON top.symbol=p.symbol
    WHERE p.market=? AND p.trade_date>=DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 120 DAY),'%Y-%m-%d')
  ) x
  WHERE prev>0 AND close_price>0 AND ABS(close_price/prev-1)>0.40
) z`, market, market).Scan(&cliffN)
		if errH != nil {
			logf("-", "", "health_liquid_cliff40_err", 0, errH.Error())
			out["liquidCliff40"] = -1
		} else {
			out["liquidCliff40"] = cliffN
			logf("-", "", "health_liquid_cliff40", cliffN, "top150 近120日仍>40%跳变次数（含真行情暴跌）")
		}
	}
	out["elapsedSec"] = int(time.Since(started).Seconds())
	if runID > 0 {
		status := "done"
		if ctx.Err() != nil {
			status = "interrupted"
		}
		note, _ := json.Marshal(out)
		_, _ = s.db.ExecContext(ctx, `UPDATE market_symbol_detail_run SET status=?,total=?,done=?,skipped=?,failed=0,note=?,finished_at=NOW() WHERE id=?`,
			status, len(syms), confirmed, pending, truncateNote(string(note)), runID)
	}
	return out, nil
}

func nyLoc() *time.Location {
	if l, err := time.LoadLocation("America/New_York"); err == nil {
		return l
	}
	return time.FixedZone("ET", -5*3600)
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func listFromAny(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case string:
		for _, s := range strings.Split(x, ",") {
			if strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	return out
}

func absDays(a, b string) float64 {
	ta, e1 := time.Parse("2006-01-02", a)
	tb, e2 := time.Parse("2006-01-02", b)
	if e1 != nil || e2 != nil {
		return 999
	}
	return math.Abs(ta.Sub(tb).Hours() / 24)
}

// cleanRatio: 整数拆/合（N:1 / 1:N）或小整数比（3:2、5:4 …）视为正常拆股比例。
func cleanRatio(r float64) bool {
	if r <= 0 {
		return false
	}
	isInt := func(v float64) bool { return math.Abs(v-math.Round(v)) < 1e-6 }
	for d := 1.0; d <= 20; d++ {
		if n := r * d; isInt(n) && n >= 1 && (d == 1 && n <= 1000 || n <= 20) {
			return true
		}
		if n := d / r; isInt(n) && n >= 1 && (d == 1 && n <= 1000 || n <= 20) {
			return true
		}
	}
	return false
}

func (s *Service) loadSplitEvents(ctx context.Context, market, status string) (map[string][]splitEv, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT symbol,ex_date,ratio,IFNULL(label,'') FROM market_split_event WHERE market=? AND status=? ORDER BY symbol,ex_date`, market, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]splitEv{}
	for rows.Next() {
		var sym string
		var e splitEv
		if rows.Scan(&sym, &e.Ex, &e.Ratio, &e.Label) == nil && e.Ratio > 0 {
			out[sym] = append(out[sym], e)
		}
	}
	return out, rows.Err()
}

func (s *Service) upsertSplitEvent(ctx context.Context, market, sym string, e splitEv, status, src, note string, n int) {
	_, _ = s.db.ExecContext(ctx, `INSERT INTO market_split_event(market,symbol,ex_date,ratio,label,status,source,note,rows_adj,detected_at,applied_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,NOW(),IF(?='applied',NOW(),NULL),NOW())
ON DUPLICATE KEY UPDATE status=IF(status IN ('applied','rejected','skipped'),status,VALUES(status)), ratio=IF(status='applied',ratio,VALUES(ratio)),
 label=VALUES(label), source=VALUES(source), note=VALUES(note), rows_adj=IF(VALUES(status)='applied',VALUES(rows_adj),rows_adj),
 applied_at=IF(VALUES(status)='applied' AND applied_at IS NULL,NOW(),applied_at), updated_at=NOW()`,
		market, sym, e.Ex, e.Ratio, e.Label, status, src, truncateNote(note), n, status)
}

type splitSegment struct {
	Lo     string
	Hi     string
	Factor float64
}

func buildSplitSegments(evs []splitEv) []splitSegment {
	sorted := append([]splitEv(nil), evs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Ex < sorted[j].Ex })
	segs := make([]splitSegment, 0, len(sorted))
	lo := ""
	for k := range sorted {
		f := 1.0
		for _, e := range sorted[k:] {
			f *= e.Ratio
		}
		hi := sorted[k].Ex
		segs = append(segs, splitSegment{Lo: lo, Hi: hi, Factor: f})
		lo = hi
	}
	return segs
}

// refixUntagged: 对 trade_date < 某已确认 ex_date 且 source 不含 '|' 的行（被补拉/重拉覆盖回原始价）按分段因子重新前复权。
func (s *Service) refixUntagged(ctx context.Context, runID int64, market, sym string, evs []splitEv, dry bool) (int, error) {
	total := 0
	for _, seg := range buildSplitSegments(evs) {
		where := `market=? AND symbol=? AND trade_date<? AND trade_date>=? AND source NOT LIKE '%|%'`
		args := []any{market, sym, seg.Hi, seg.Lo}
		// 先 COUNT：无未标记行则跳过事务（避免 1689 标的空 BeginTx 拖死慢车道）
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM market_price_history_daily WHERE `+where, args...).Scan(&n); err != nil {
			return total, err
		}
		if n == 0 {
			continue
		}
		if dry {
			total += n
		} else {
			n2, err := s.adjustRows(ctx, runID, where, args, seg.Factor)
			if err != nil {
				return total, err
			}
			total += n2
		}
	}
	return total, nil
}

func sortSplitCandidates(syms []string, cand map[string][]string, liquidity map[string]float64) {
	hasWhy := func(sym, target string) bool {
		for _, w := range cand[sym] {
			if w == target {
				return true
			}
		}
		return false
	}
	sort.Slice(syms, func(i, j int) bool {
		mi, mj := hasWhy(syms[i], "manual"), hasWhy(syms[j], "manual")
		if mi != mj {
			return mi
		}
		li, lj := liquidity[syms[i]], liquidity[syms[j]]
		if li != lj {
			return li > lj
		}
		return syms[i] < syms[j]
	})
}

func (s *Service) loadRecentLiquidity(ctx context.Context, market string) map[string]float64 {
	out := map[string]float64{}
	if s.db == nil {
		return out
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol, SUM(IF(IFNULL(turnover,0)>0, turnover, IFNULL(close_price,0)*IFNULL(volume,0)))
FROM market_price_history_daily
WHERE market=? AND trade_date>=DATE_FORMAT(DATE_SUB(CURDATE(), INTERVAL 45 DAY),'%Y-%m-%d')
GROUP BY symbol`, market)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var liq sql.NullFloat64
		if rows.Scan(&sym, &liq) == nil && liq.Valid {
			out[sym] = liq.Float64
		}
	}
	return out
}

type adjFactorRow struct {
	Market         string
	Symbol         string
	TradeDate      string
	SplitFactor    float64
	TotalAdjFactor float64
}

func computeAdjFactorRows(market, sym string, dates []string, evs []splitEv) []adjFactorRow {
	sorted := append([]splitEv(nil), evs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Ex < sorted[j].Ex })
	out := make([]adjFactorRow, 0, len(dates))
	for _, d := range dates {
		f := 1.0
		for _, e := range sorted {
			if e.Ratio > 0 && d < e.Ex {
				f /= e.Ratio
			}
		}
		out = append(out, adjFactorRow{
			Market:         market,
			Symbol:         sym,
			TradeDate:      d,
			SplitFactor:    f,
			TotalAdjFactor: f,
		})
	}
	return out
}

func (s *Service) syncAdjFactorBestEffort(ctx context.Context, market, sym string) (int, error) {
	if s.db == nil {
		return 0, nil
	}
	evRows, err := s.db.QueryContext(ctx, `SELECT ex_date,ratio,IFNULL(label,'') FROM market_split_event WHERE market=? AND symbol=? AND status='applied' ORDER BY ex_date`, market, sym)
	if err != nil {
		return 0, err
	}
	var evs []splitEv
	for evRows.Next() {
		var e splitEv
		if evRows.Scan(&e.Ex, &e.Ratio, &e.Label) == nil && e.Ratio > 0 {
			evs = append(evs, e)
		}
	}
	evRows.Close()
	if len(evs) == 0 {
		return 0, nil
	}
	dRows, err := s.db.QueryContext(ctx, `SELECT DISTINCT trade_date FROM market_price_history_daily WHERE market=? AND symbol=? ORDER BY trade_date`, market, sym)
	if err != nil {
		return 0, err
	}
	var dates []string
	for dRows.Next() {
		var d string
		if dRows.Scan(&d) == nil && d != "" {
			dates = append(dates, d)
		}
	}
	dRows.Close()
	if len(dates) == 0 {
		return 0, nil
	}
	adjRows := computeAdjFactorRows(market, sym, dates, evs)
	const chunk = 200
	written := 0
	for start := 0; start < len(adjRows); start += chunk {
		end := start + chunk
		if end > len(adjRows) {
			end = len(adjRows)
		}
		ph := make([]string, 0, end-start)
		args := make([]any, 0, (end-start)*6)
		for _, r := range adjRows[start:end] {
			ph = append(ph, "(?,?,?,?,?,?)")
			args = append(args, r.Market, r.Symbol, r.TradeDate, r.SplitFactor, r.TotalAdjFactor, "split_adjust")
		}
		sqlStr := `INSERT INTO market_adj_factor (market, symbol, trade_date, split_factor, total_adj_factor, source) VALUES ` +
			strings.Join(ph, ",") +
			` ON DUPLICATE KEY UPDATE split_factor=VALUES(split_factor), total_adj_factor=VALUES(total_adj_factor), source=VALUES(source), update_time=NOW()`
		if _, err := s.db.ExecContext(ctx, sqlStr, args...); err != nil {
			return written, err
		}
		written += end - start
	}
	return written, nil
}

// adjustRows backs up then adjusts matching rows in one short transaction (per symbol segment, ≤ 数千行).
func (s *Service) adjustRows(ctx context.Context, runID int64, where string, args []any, f float64) (int, error) {
	if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("bad factor %v", f)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	bargs := append([]any{runID}, args...)
	if _, err := tx.ExecContext(ctx, `INSERT IGNORE INTO market_split_adj_backup(run_id,row_id,symbol,trade_date,open_price,high_price,low_price,close_price,volume,source)
SELECT ?,id,symbol,trade_date,open_price,high_price,low_price,close_price,volume,source FROM market_price_history_daily WHERE `+where, bargs...); err != nil {
		return 0, err
	}
	uargs := append([]any{f, f, f, f, f}, args...)
	res, err := tx.ExecContext(ctx, `UPDATE market_price_history_daily SET open_price=open_price/?, high_price=high_price/?, low_price=low_price/?, close_price=close_price/?,
 volume=volume*?, source=IF(source LIKE '%|%', source, LEFT(CONCAT(IFNULL(source,''),'|qfq'),32)) WHERE `+where, uargs...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), tx.Commit()
}

// applySplit: 新确认事件 → ex_date 之前全部行（已复权行与①修正后的未复权行均只差本事件）除以比例。
func (s *Service) applySplit(ctx context.Context, runID int64, market, sym string, e splitEv) (int, error) {
	return s.adjustRows(ctx, runID, `market=? AND symbol=? AND trade_date<?`, []any{market, sym, e.Ex}, e.Ratio)
}

func (s *Service) loadSplitBars(ctx context.Context, market, sym string) ([]splitBar, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT trade_date,IFNULL(open_price,0),IFNULL(close_price,0),IFNULL(volume,0),IFNULL(source,'') FROM market_price_history_daily WHERE symbol=? AND market=? ORDER BY trade_date`, sym, market)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []splitBar
	for rows.Next() {
		var b splitBar
		var src string
		if rows.Scan(&b.Date, &b.Open, &b.Close, &b.Volume, &src) == nil && b.Close > 0 {
			b.Tagged = strings.Contains(src, "|")
			out = append(out, b)
		}
	}
	return out, rows.Err()
}

// checkSplit: 库内在 ex 日未复权（前收/当日开 ≈ ratio）且复权后与 Yahoo 拆股调整收盘更吻合。
func checkSplit(bars []splitBar, ycl map[string]float64, e splitEv) (bool, string) {
	idx := sort.Search(len(bars), func(i int) bool { return bars[i].Date >= e.Ex })
	if idx == 0 || idx >= len(bars) {
		return false, "ex_date 前后无库内数据"
	}
	pc, op, c0 := bars[idx-1].Close, bars[idx].Open, bars[idx].Close
	if op <= 0 {
		op = c0
	}
	if pc <= 0 || op <= 0 {
		return false, "ex 日无价格"
	}
	jump := pc / op
	best := math.Abs(math.Log(jump / e.Ratio))
	if c0 > 0 {
		best = math.Min(best, math.Abs(math.Log(pc/c0/e.Ratio)))
	}
	if best > math.Log(1.45) {
		if math.Abs(math.Log(jump)) < math.Log(1.3) {
			return false, fmt.Sprintf("库内在 ex 日已连续（前收/开=%.3f），数据源可能已复权", jump)
		}
		return false, fmt.Sprintf("库内跳变 %.3f 与比例 %.4f 不符", jump, e.Ratio)
	}
	// 局部尺度无关校验：ex 前 40 / 后 20 个交易日，库内价/Yahoo 价 以 ex 后中位数归一，±7% 内计为吻合。
	// （Yahoo 长历史对近期拆股可能只做了部分调整，故不做绝对价比对。）
	var qa, qb, pa, pb []float64
	for k := idx - 40; k < idx+20; k++ {
		if k < 0 || k >= len(bars) {
			continue
		}
		y, ok := ycl[bars[k].Date]
		if !ok || y <= 0 || bars[k].Close <= 0 {
			continue
		}
		a, b := bars[k].Close/y, bars[k].Close/y
		if k < idx {
			a = a / e.Ratio
		} else {
			pa, pb = append(pa, a), append(pb, b)
		}
		qa, qb = append(qa, a), append(qb, b)
	}
	n := len(qa)
	if n < 15 || len(pa) == 0 {
		return false, fmt.Sprintf("可对比天数不足(n=%d, ex后=%d)，待 Yahoo 数据", n, len(pa))
	}
	med := func(v []float64) float64 { c := append([]float64(nil), v...); sort.Float64s(c); return c[len(c)/2] }
	ma, mb := med(pa), med(pb)
	okA, okB := 0, 0
	for i := range qa {
		if math.Abs(qa[i]/ma-1) < 0.07 {
			okA++
		}
		if math.Abs(qb[i]/mb-1) < 0.07 {
			okB++
		}
	}
	ra, rb := float64(okA)/float64(n), float64(okB)/float64(n)
	note := fmt.Sprintf("jump=%.3f ratio=%.4f 局部吻合 %d→%d/%d", jump, e.Ratio, okB, okA, n)
	if okA <= okB || !(ra >= 0.97 || (ra >= 0.90 && rb <= 0.40)) {
		if rb >= 0.97 {
			return false, "库内与 Yahoo 走势已一致（无需复权）：" + note
		}
		return false, "复权后与 Yahoo 走势不吻合：" + note
	}
	if ra < 0.97 {
		note += " (宽松档)"
	}
	return true, note
}

// splitCliffScan: 最近 N 个交易日内前收/开 ≥1.8 倍或 ≤1/1.8 的断崖（候选，非证据）。
func (s *Service) splitCliffScan(ctx context.Context, market string, days int) (map[string]string, error) {
	var from string
	err := s.db.QueryRowContext(ctx, `SELECT MIN(trade_date) FROM (SELECT DISTINCT trade_date FROM market_price_history_daily WHERE market=? AND trade_date>=? ORDER BY trade_date DESC LIMIT ?) t`,
		market, time.Now().AddDate(0, 0, -days*2-7).Format("2006-01-02"), days+1).Scan(&from)
	if err != nil || from == "" {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol,trade_date,pc,op FROM (
 SELECT symbol,trade_date,IF(open_price>0,open_price,close_price) op, LAG(close_price) OVER (PARTITION BY symbol ORDER BY trade_date) pc
 FROM market_price_history_daily WHERE market=? AND trade_date>=?) t
 WHERE pc>0 AND op>0 AND (pc/op>=1.8 OR op/pc>=1.8)`, market, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var sym, d string
		var pc, op float64
		if rows.Scan(&sym, &d, &pc, &op) == nil {
			out[sym] = d
		}
	}
	return out, rows.Err()
}

func fetchYahooDaily(ctx context.Context, sym string) (map[string]float64, []splitEv, error) {
	p2 := time.Now().Add(24 * time.Hour).Unix()
	p1 := time.Now().AddDate(-3, 0, 0).Unix()
	u := fmt.Sprintf("https://query2.finance.yahoo.com/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d&events=split", strings.ReplaceAll(sym, ".", "-"), p1, p2)
	var body []byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		body, err = httpGet(ctx, u)
		if err == nil {
			break
		}
		time.Sleep(time.Duration(2+attempt*3) * time.Second)
	}
	if err != nil {
		return nil, nil, err
	}
	var j struct {
		Chart struct {
			Result []struct {
				Timestamp []int64 `json:"timestamp"`
				Events    struct {
					Splits map[string]struct {
						Date        int64   `json:"date"`
						Numerator   float64 `json:"numerator"`
						Denominator float64 `json:"denominator"`
						SplitRatio  string  `json:"splitRatio"`
					} `json:"splits"`
				} `json:"events"`
				Indicators struct {
					Quote []struct {
						Close []*float64 `json:"close"`
					} `json:"quote"`
				} `json:"indicators"`
			} `json:"result"`
		} `json:"chart"`
	}
	if err := json.Unmarshal(body, &j); err != nil {
		return nil, nil, err
	}
	if len(j.Chart.Result) == 0 {
		return nil, nil, fmt.Errorf("yahoo no result")
	}
	r := j.Chart.Result[0]
	ny := nyLoc()
	cl := map[string]float64{}
	if len(r.Indicators.Quote) > 0 {
		q := r.Indicators.Quote[0].Close
		for i, ts := range r.Timestamp {
			if i < len(q) && q[i] != nil {
				cl[time.Unix(ts, 0).In(ny).Format("2006-01-02")] = *q[i]
			}
		}
	}
	var evs []splitEv
	for _, v := range r.Events.Splits {
		if v.Numerator > 0 && v.Denominator > 0 {
			evs = append(evs, splitEv{Ex: time.Unix(v.Date, 0).In(ny).Format("2006-01-02"), Ratio: v.Numerator / v.Denominator, Label: v.SplitRatio})
		}
	}
	sort.Slice(evs, func(i, k int) bool { return evs[i].Ex < evs[k].Ex })
	return cl, evs, nil
}

func httpGet(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", splitUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := splitHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return b, err
}

type saSplit struct {
	Ex, Sym string
	Ratio   float64
}

func (x saSplit) Ex2Days(d string) float64 { return absDays(x.Ex, d) }

var (
	reSATr   = regexp.MustCompile(`(?s)<tr[^>]*>(.*?)</tr>`)
	reSATd   = regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`)
	reTag    = regexp.MustCompile(`<[^>]+>`)
	reSAFor  = regexp.MustCompile(`([\d.]+)\s+for\s+([\d.]+)`)
	reSALast = regexp.MustCompile(`The last stock split was on ([A-Za-z]+ \d+, \d{4})\. It was an? [a-z ]*split with a ratio of (\d+(?:\.\d+)?):(\d+(?:\.\d+)?)`)
)

// fetchSARecentSplits parses https://stockanalysis.com/actions/splits/ (最近约 50 条)。
func fetchSARecentSplits(ctx context.Context) ([]saSplit, error) {
	b, err := httpGet(ctx, "https://stockanalysis.com/actions/splits/")
	if err != nil {
		return nil, err
	}
	var out []saSplit
	for _, tr := range reSATr.FindAllStringSubmatch(string(b), -1) {
		tds := reSATd.FindAllStringSubmatch(tr[1], -1)
		if len(tds) < 5 {
			continue
		}
		cell := func(i int) string { return strings.TrimSpace(reTag.ReplaceAllString(tds[i][1], "")) }
		t, err := time.Parse("Jan 2, 2006", cell(0))
		if err != nil {
			continue
		}
		m := reSAFor.FindStringSubmatch(cell(4))
		if m == nil {
			continue
		}
		a, _ := strconv.ParseFloat(m[1], 64)
		c, _ := strconv.ParseFloat(m[2], 64)
		if a <= 0 || c <= 0 {
			continue
		}
		out = append(out, saSplit{Ex: t.Format("2006-01-02"), Sym: strings.ToUpper(strings.ReplaceAll(cell(1), "$", "")), Ratio: a / c})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("sa list parse empty")
	}
	return out, nil
}

func fetchSALastSplit(ctx context.Context, sym string) (float64, string, error) {
	b, err := httpGet(ctx, "https://stockanalysis.com/stocks/"+strings.ToLower(strings.ReplaceAll(sym, ".", "-"))+"/statistics/")
	if err != nil {
		return 0, "", err
	}
	m := reSALast.FindStringSubmatch(string(b))
	if m == nil {
		return 0, "", fmt.Errorf("no split info")
	}
	t, err := time.Parse("January 2, 2006", m[1])
	if err != nil {
		return 0, "", err
	}
	a, _ := strconv.ParseFloat(m[2], 64)
	c, _ := strconv.ParseFloat(m[3], 64)
	if a <= 0 || c <= 0 {
		return 0, "", fmt.Errorf("bad ratio")
	}
	return a / c, t.Format("2006-01-02"), nil
}

var _ = sql.ErrNoRows
