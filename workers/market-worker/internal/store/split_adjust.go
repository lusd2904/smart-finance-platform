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
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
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
  open_price DOUBLE NULL, high_price DOUBLE NULL, low_price DOUBLE NULL, close_price DOUBLE NULL, volume DOUBLE NULL,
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

var splitHTTP = httpx.NewSafePublicHTTPClient(25 * time.Second)

const splitUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"

// SplitAdjust is the daily split-detection / forward-adjust job (market queue, slow lane).
// Supports payload.market = US (default, in-place split adjust + market_adj_factor),
// HK / CN (non-destructive market_adj_factor sync), or ALL.
func (s *Service) SplitAdjust(ctx context.Context, payload map[string]any) (map[string]any, error) {
	market := ""
	if payload != nil {
		if raw, ok := payload["market"]; ok && raw != nil {
			market = fmt.Sprint(raw)
		}
	}
	return s.runSplitAdjustForMarket(ctx, market, payload)
}

func (s *Service) splitAdjustUS(ctx context.Context, payload map[string]any) (map[string]any, error) {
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
	if !dry {
		lockConn, lerr := s.db.Conn(ctx)
		if lerr != nil {
			return nil, fmt.Errorf("split adjust lock conn: %w", lerr)
		}
		defer lockConn.Close()
		lockName := "sfp_split_adjust_" + market
		var got sql.NullInt64
		if err := lockConn.QueryRowContext(ctx, `SELECT GET_LOCK(?, 0)`, lockName).Scan(&got); err != nil || !got.Valid || got.Int64 != 1 {
			return map[string]any{"market": market, "skipped": "locked", "reason": "split_adjust_locked"}, nil
		}
		defer func() {
			relCtx, relCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = lockConn.ExecContext(relCtx, `SELECT RELEASE_LOCK(?)`, lockName)
			relCancel()
		}()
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
			if ctxutil.Sleep(ctx, 700*time.Millisecond) != nil { // Yahoo 限速
				break
			}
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
					if uerr := s.upsertSplitEvent(ctx, market, sym, e, st, "yahoo", note, 0); uerr != nil {
						logf(sym, e.Ex, "event_upsert_error", 0, uerr.Error())
					}
				}
				logf(sym, e.Ex, act, 0, note)
				details = append(details, sym+" "+e.Ex+" "+e.Label+" "+act+": "+note)
				continue
			}
			n := 0
			var alreadyHandled bool
			if !dry {
				n, alreadyHandled, err = s.applySplitAndRecord(ctx, runID, market, sym, e, "yahoo+db", note)
				if err != nil {
					logf(sym, e.Ex, "apply_error", 0, err.Error())
					continue
				}
				known[sym+"|"+e.Ex] = "applied"
				if alreadyHandled {
					logf(sym, e.Ex, "already_handled", 0, "事务内复核事件已处理，跳过重复复权")
					continue
				}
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
						if uerr := s.upsertSplitEvent(ctx, market, sym, splitEv{Ex: ex, Ratio: 1, Label: "cliff_no_yahoo"}, "rejected", "cliff_no_yahoo", "库内价格断崖但 Yahoo 无拆股事件(15日冷却)", 0); uerr != nil {
							logf(sym, ex, "event_upsert_error", 0, uerr.Error())
						} else {
							known[sym+"|"+ex] = "rejected"
							cliffCooldown[sym] = true
						}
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
		finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, _ = s.db.ExecContext(finCtx, `UPDATE market_symbol_detail_run SET status=?,total=?,done=?,skipped=?,failed=0,note=?,finished_at=NOW() WHERE id=?`,
			status, len(syms), confirmed, pending, truncateNote(string(note)), runID)
		finCancel()
	}
	return out, nil
}

func nyLoc() *time.Location {
	if l, err := time.LoadLocation("America/New_York"); err == nil {
		return l
	}
	return time.FixedZone("ET", -5*3600)
}
