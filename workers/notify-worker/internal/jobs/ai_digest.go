package jobs

// symbol_ai_digest (2026-10-30): 收盘后按市场批量预计算详情页「AI 研判」。
//   - sys_job → sfp:job:queue:llm 的 symbol_ai_digest 只做「排任务」（秒级返回，不占 llm 队列）。
//   - 真正调用模型的是本进程内的 digest lane（DB 任务表驱动，并发受限，可续跑），
//     与 llm 队列的 sentiment_collect / research_reanalyze 互不阻塞。
// 选股规则（每市场每交易日）：
//   1. 财报/重大公告（research_earnings_calendar 近 2 天 released/analyzed）→ 优先级 1，research 重分析未完成时等待它；
//   2. 当日涨跌幅绝对值 > 3% / 趋势反转 / RSI 进出超买超卖 / 突破支撑或阻力 → 优先级 2；
//   3. 其余轮转：距上次自动研判 ≥ 5 个交易日（或从未研判）的，按最久未研判优先，每日配额 ceil(N/5) → 优先级 3。
//   失败最多重试 2 次（attempts ≤ 3），仍失败标 failed，下一轮再选。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	mktscore "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

var (
	errDigestNoKlines           = errors.New("no klines")
	errDigestInsufficientKlines = errors.New("klines insufficient")
)

const digestTaskDDL = `CREATE TABLE IF NOT EXISTS symbol_ai_digest_task (
  id BIGINT AUTO_INCREMENT PRIMARY KEY,
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  session_date VARCHAR(10) NOT NULL,
  priority TINYINT NOT NULL DEFAULT 3,
  reason VARCHAR(255) NULL,
  status VARCHAR(16) NOT NULL DEFAULT 'pending',
  attempts INT NOT NULL DEFAULT 0,
  last_error VARCHAR(500) NULL,
  analysis_id BIGINT NULL,
  model VARCHAR(100) NULL,
  duration_ms INT NULL,
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  started_at DATETIME NULL,
  finished_at DATETIME NULL,
  UNIQUE KEY uk_sadt (market, symbol, session_date),
  KEY ix_sadt_status (status, priority, id)
) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`

const digestStateDDL = `CREATE TABLE IF NOT EXISTS symbol_ai_digest_state (
  market VARCHAR(10) NOT NULL,
  symbol VARCHAR(32) NOT NULL,
  last_session VARCHAR(10) NULL,
  last_analysis_id BIGINT NULL,
  last_time DATETIME NULL,
  PRIMARY KEY (market, symbol)
) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci`

func (s *Service) ensureDigestTables(ctx context.Context) error {
	for _, ddl := range []string{digestTaskDDL, digestStateDDL} {
		if _, err := s.db.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	return nil
}

// isDerivativeTicker skips US warrants / units / rights (e.g. ABCDW, ABCDU, ABCDR, ABC.WS).
func isDerivativeTicker(market, sym string) bool {
	if market != "US" {
		return false
	}
	u := strings.ToUpper(sym)
	if strings.Contains(u, ".WS") || strings.Contains(u, "-W") || strings.HasSuffix(u, ".U") || strings.HasSuffix(u, ".R") {
		return true
	}
	if len(u) >= 5 && (strings.HasSuffix(u, "W") || strings.HasSuffix(u, "U") || strings.HasSuffix(u, "R")) {
		return true
	}
	return false
}

// RunAIDigestPlan plans digest tasks for one market's latest indicator session (idempotent).
func (s *Service) RunAIDigestPlan(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	market := strings.ToUpper(strings.TrimSpace(stringFrom(payload["market"])))
	if market == "" {
		market = "US"
	}
	if err := s.ensureDigestTables(ctx); err != nil {
		return nil, err
	}
	// 只认「指标全量跑完(done)」的交易日，避免对算到一半的快照排任务
	var session sql.NullString
	qerr := s.db.QueryRowContext(ctx, `SELECT MAX(session_date) FROM market_symbol_detail_run WHERE job_type='symbol_detail_snapshot' AND market=? AND status='done'`, market).Scan(&session)
	if qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
		return nil, qerr
	}
	if !session.Valid {
		return map[string]interface{}{"market": market, "planned": 0, "message": "no finished indicator run yet"}, nil
	}
	sess := session.String
	// 排程完成标记（market_symbol_detail_run job_type=ai_digest_plan）；排到一半被重启会重新排（INSERT IGNORE 幂等）
	var already int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM market_symbol_detail_run WHERE job_type='ai_digest_plan' AND market=? AND session_date=? AND status='done'`, market, sess).Scan(&already)
	force := boolFrom(payload["replan"], false)
	if already > 0 && !force {
		st := s.digestStats(ctx, market, sess)
		st["message"] = "already planned"
		return st, nil
	}
	// eligible universe: traded on the session, enough history
	rows, err := s.db.QueryContext(ctx, `SELECT d.symbol, IFNULL(d.change_pct,0), IFNULL(d.signals_json,'{}'), IFNULL(st.last_session,'')
FROM market_symbol_detail_snapshot d LEFT JOIN symbol_ai_digest_state st ON st.market=d.market AND st.symbol=d.symbol
WHERE d.market=? AND d.calc_session=? AND d.trade_date=? AND d.bars>=60 AND d.close_price>0 AND IFNULL(d.volume,0)>0`, market, sess, sess)
	if err != nil {
		return nil, err
	}
	type cand struct {
		sym, last string
		pri       int
		reason    string
		score     float64
	}
	var trig, rot []cand
	total := 0
	for rows.Next() {
		var sym, sig, last string
		var chg float64
		if rows.Scan(&sym, &chg, &sig, &last) != nil || isDerivativeTicker(market, sym) {
			continue
		}
		total++
		var m map[string]interface{}
		_ = json.Unmarshal([]byte(sig), &m)
		var why []string
		if math.Abs(chg) > 3 {
			why = append(why, fmt.Sprintf("move %.1f%%", chg))
		}
		for _, k := range []string{"trendChange", "rsiZoneChange", "breakSupport", "breakResistance"} {
			if v, ok := m[k]; ok && v != nil && v != false {
				why = append(why, fmt.Sprintf("%s=%v", k, v))
			}
		}
		if len(why) > 0 && last != sess {
			sc := math.Abs(chg)
			if math.Abs(chg) > 3 {
				sc += 3 * float64(len(why)-1)
			} else {
				sc += 3 * float64(len(why))
			}
			trig = append(trig, cand{sym, last, 2, strings.Join(why, ";"), sc})
			continue
		}
		if last == "" || last <= tradingDaysBack(sess, 5) {
			rot = append(rot, cand{sym, last, 3, "rotation", 0})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	// earnings / major filing (US research calendar)
	earn := map[string]bool{}
	if er, err := s.db.QueryContext(ctx, `SELECT DISTINCT symbol FROM research_earnings_calendar WHERE status IN ('released','analyzed') AND filed_at>=DATE_SUB(UTC_TIMESTAMP(), INTERVAL 2 DAY)`); err == nil {
		for er.Next() {
			var sym string
			if er.Scan(&sym) == nil {
				earn[strings.ToUpper(sym)] = true
			}
		}
		er.Close()
	}
	quota := int(math.Ceil(float64(total) / 5.0))
	// 每日总量上限（触发 + 轮换），超出的触发标的按强度排序截断，截掉的仍可走轮换
	dayCap := digestDayCap(market)
	trigCap := dayCap - quota
	if trigCap < 0 {
		trigCap = 0
	}
	triggeredAll := len(trig)
	sort.Slice(trig, func(i, j int) bool { return trig[i].score > trig[j].score })
	if len(trig) > trigCap {
		for _, c := range trig[trigCap:] {
			if c.last == "" || c.last <= tradingDaysBack(sess, 5) {
				rot = append(rot, cand{c.sym, c.last, 3, "rotation", 0})
			}
		}
		trig = trig[:trigCap]
	}
	// oldest first (never-analysed "" sorts first)
	sort.Slice(rot, func(i, j int) bool {
		if rot[i].last != rot[j].last {
			return rot[i].last < rot[j].last
		}
		return rot[i].sym < rot[j].sym
	})
	if len(rot) > quota {
		rot = rot[:quota]
	}
	type taskIns struct {
		sym, reason string
		pri         int
	}
	var batch []taskIns
	ins := func(c cand) {
		pri, reason := c.pri, c.reason
		if market == "US" && earn[strings.ToUpper(c.sym)] {
			pri, reason = 1, "earnings;"+reason
		}
		batch = append(batch, taskIns{c.sym, truncateStr(reason, 250), pri})
	}
	seen := map[string]bool{}
	for _, c := range trig {
		seen[c.sym] = true
		ins(c)
	}
	if market == "US" {
		for sym := range earn {
			if !seen[sym] {
				seen[sym] = true
				ins(cand{sym: sym, pri: 1, reason: "filing"})
			}
		}
	}
	for _, c := range rot {
		if !seen[c.sym] {
			ins(c)
		}
	}
	planned := 0
	for i := 0; i < len(batch); i += 300 {
		end := i + 300
		if end > len(batch) {
			end = len(batch)
		}
		ph := make([]string, 0, end-i)
		args := make([]interface{}, 0, (end-i)*5)
		for _, b := range batch[i:end] {
			ph = append(ph, "(?,?,?,?,?)")
			args = append(args, market, b.sym, sess, b.pri, b.reason)
		}
		r, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO symbol_ai_digest_task(market,symbol,session_date,priority,reason) VALUES `+strings.Join(ph, ","), args...)
		if err != nil {
			return nil, err
		}
		n, _ := r.RowsAffected()
		planned += int(n)
	}
	_, _ = s.db.ExecContext(ctx, `INSERT INTO market_symbol_detail_run(job_type,market,session_date,status,total,done,skipped,failed,note,started_at,finished_at) VALUES('ai_digest_plan',?,?,'done',?,?,0,0,?,NOW(),NOW())`,
		market, sess, total, planned, fmt.Sprintf("triggered=%d/%d rotationQuota=%d cap=%d", len(trig), triggeredAll, quota, dayCap))
	st := s.digestStats(ctx, market, sess)
	st["eligible"], st["triggered"], st["rotationQuota"], st["planned"] = total, len(trig), quota, planned
	digestWake()
	return st, nil
}

// tradingDaysBack returns the date n weekdays before session (holidays ignored => slightly conservative).
func tradingDaysBack(session string, n int) string {
	t, err := time.Parse("2006-01-02", session)
	if err != nil {
		return session
	}
	for n > 0 {
		t = t.AddDate(0, 0, -1)
		if t.Weekday() != time.Saturday && t.Weekday() != time.Sunday {
			n--
		}
	}
	return t.Format("2006-01-02")
}

func truncateStr(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s *Service) digestStats(ctx context.Context, market, sess string) map[string]interface{} {
	out := map[string]interface{}{"market": market, "session": sess}
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM symbol_ai_digest_task WHERE market=? AND session_date=? GROUP BY status`, market, sess)
	if err == nil {
		for rows.Next() {
			var st string
			var n int
			if rows.Scan(&st, &n) == nil {
				out[st] = n
			}
		}
		rows.Close()
	}
	return out
}

// ---------------- lane ----------------

var digestWakeCh = make(chan struct{}, 1)

func digestWake() {
	select {
	case digestWakeCh <- struct{}{}:
	default:
	}
}

func digestConcurrency() int {
	if v := strings.TrimSpace(os.Getenv("SFP_AI_DIGEST_CONCURRENCY")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return 4
}

// StartDigestLane runs the bounded-concurrency digest workers until ctx is done.
func (s *Service) StartDigestLane(ctx context.Context, logger *slog.Logger) {
	n := digestConcurrency()
	if n == 0 {
		logger.Info("ai digest lane disabled (SFP_AI_DIGEST_CONCURRENCY=0)")
		return
	}
	if err := s.ensureDigestTables(ctx); err != nil {
		logger.Warn("ai digest ddl failed", "err", err)
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE symbol_ai_digest_task SET status='pending' WHERE status='running' AND started_at < NOW() - INTERVAL 15 MINUTE`)
	// tasks older than 36h are superseded by the next round
	_, _ = s.db.ExecContext(ctx, `UPDATE symbol_ai_digest_task SET status='expired' WHERE status='pending' AND created_at < DATE_SUB(NOW(), INTERVAL 36 HOUR)`)
	logger.Info("ai digest lane started", "concurrency", n)
	var mu sync.Mutex
	var mood moodPayload
	var moodAt time.Time
	getMood := func() moodPayload {
		mu.Lock()
		fresh := time.Since(moodAt) <= 10*time.Minute
		cached := mood
		mu.Unlock()
		if fresh {
			return cached
		}
		if m, err := s.loadMood(ctx); err == nil {
			mu.Lock()
			mood, moodAt = m, time.Now()
			mu.Unlock()
			return m
		}
		mu.Lock()
		cached = mood
		mu.Unlock()
		return cached
	}
	// 自动排程：指标跑完且到了该市场的 AI 开始时间（北京时间 A股16:00 / 港股17:10 / 美股次日06:00）就排当天任务。
	// sys_job 的 symbol_ai_digest 只是兜底（llm 队列积压时也不依赖它）。
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(2 * time.Minute)
		defer t.Stop()
		for {
			s.digestAutoPlan(ctx, logger)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for ctx.Err() == nil {
				id, ok := s.claimDigestTask(ctx)
				if !ok {
					t := time.NewTimer(30 * time.Second)
					select {
					case <-ctx.Done():
						t.Stop()
						return
					case <-digestWakeCh:
						t.Stop()
					case <-t.C:
					}
					continue
				}
				s.runDigestTask(ctx, logger, id, getMood())
			}
		}(i)
	}
	wg.Wait()
}

func (s *Service) claimDigestTask(ctx context.Context) (int64, bool) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id FROM symbol_ai_digest_task t
WHERE t.status='pending' AND t.attempts<3
  AND NOT EXISTS (SELECT 1 FROM research_reanalysis_task r WHERE r.symbol=t.symbol AND t.market='US' AND r.status IN ('pending','running'))
ORDER BY t.priority, t.id LIMIT 5`)
	if err != nil {
		return 0, false
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rErr := rows.Err()
	rows.Close()
	if rErr != nil {
		return 0, false
	}
	for _, id := range ids {
		r, err := s.db.ExecContext(ctx, `UPDATE symbol_ai_digest_task SET status='running', attempts=attempts+1, started_at=NOW() WHERE id=? AND status='pending'`, id)
		if err != nil {
			continue
		}
		if n, _ := r.RowsAffected(); n == 1 {
			return id, true
		}
	}
	return 0, false
}

func (s *Service) runDigestTask(ctx context.Context, logger *slog.Logger, id int64, mood moodPayload) {
	var market, symbol, sess, reason string
	var attempts int
	if err := s.db.QueryRowContext(ctx, `SELECT market,symbol,session_date,IFNULL(reason,''),attempts FROM symbol_ai_digest_task WHERE id=?`, id).
		Scan(&market, &symbol, &sess, &reason, &attempts); err != nil {
		return
	}
	start := time.Now()
	tctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	flat, analysisID, model, err := s.digestOne(tctx, market, symbol, sess, reason, mood)
	cancel()
	dur := int(time.Since(start).Milliseconds())
	finCtx, finCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer finCancel()
	if err != nil {
		if errors.Is(err, errDigestNoKlines) || errors.Is(err, errDigestInsufficientKlines) {
			_, _ = s.db.ExecContext(finCtx, `UPDATE symbol_ai_digest_task SET status='skipped', last_error=?, duration_ms=?, model=?, finished_at=NOW() WHERE id=?`,
				truncateStr(err.Error(), 480), dur, model, id)
			logger.Info("ai digest task skipped", "id", id, "symbol", symbol, "market", market, "attempt", attempts, "reason", err.Error())
			return
		}
		next := "pending"
		if attempts >= 3 || jobspec.IsPermanent(err) {
			next = "failed"
		}
		_, _ = s.db.ExecContext(finCtx, `UPDATE symbol_ai_digest_task SET status=?, last_error=?, duration_ms=?, model=?, finished_at=NOW() WHERE id=?`,
			next, truncateStr(err.Error(), 480), dur, model, id)
		logger.Warn("ai digest task failed", "id", id, "symbol", symbol, "market", market, "attempt", attempts, "err", truncateStr(err.Error(), 200))
		return
	}
	_ = flat
	_, _ = s.db.ExecContext(finCtx, `UPDATE symbol_ai_digest_task SET status='done', last_error=NULL, analysis_id=?, model=?, duration_ms=?, finished_at=NOW() WHERE id=?`, analysisID, model, dur, id)
	_, _ = s.db.ExecContext(finCtx, `INSERT INTO symbol_ai_digest_state(market,symbol,last_session,last_analysis_id,last_time) VALUES(?,?,?,?,NOW())
ON DUPLICATE KEY UPDATE last_session=VALUES(last_session), last_analysis_id=VALUES(last_analysis_id), last_time=VALUES(last_time)`, market, symbol, sess, analysisID)
}

// digestModels: deepseek flash on sub2api (tailnet) first, then the normal market fallback order.
func (s *Service) digestModels(ctx context.Context) ([]aiModelRow, error) {
	all, err := s.listAllModels(ctx)
	if err != nil {
		return nil, err
	}
	var flash, rest []aiModelRow
	for _, m := range all {
		code := strings.ToLower(m.ModelCode)
		if strings.Contains(code, "flash") && !strings.Contains(code, "vision") {
			flash = append(flash, m)
		} else {
			rest = append(rest, m)
		}
	}
	return append(flash, orderMarketModels(rest)...), nil
}

func (s *Service) digestExtra(ctx context.Context, market, symbol string) map[string]interface{} {
	extra := map[string]interface{}{}
	if events := s.loadDigestEventClusters(ctx, market, symbol, 3); len(events) > 0 {
		extra["eventClusters"] = events
	}
	var trend, label, sig sql.NullString
	var ma20, ma60, rsi, atr, sup, res, h52, l52, dif, dea, hist, mom sql.NullFloat64
	if err := s.db.QueryRowContext(ctx, `SELECT trend,trend_label,signals_json,ma20,ma60,rsi14,atr14,support_price,resistance_price,high_52w,low_52w,macd_dif,macd_dea,macd_hist,momentum_pct
FROM market_symbol_detail_snapshot WHERE market=? AND symbol=?`, market, symbol).
		Scan(&trend, &label, &sig, &ma20, &ma60, &rsi, &atr, &sup, &res, &h52, &l52, &dif, &dea, &hist, &mom); err == nil {
		f := func(v sql.NullFloat64) interface{} {
			if v.Valid {
				return math.Round(v.Float64*100) / 100
			}
			return nil
		}
		extra["detail"] = map[string]interface{}{"trend": label.String, "ma20": f(ma20), "ma60": f(ma60), "rsi14": f(rsi), "atr14": f(atr),
			"support": f(sup), "resistance": f(res), "high52w": f(h52), "low52w": f(l52), "macdDif": f(dif), "macdDea": f(dea), "macdHist": f(hist),
			"momentum20dPct": f(mom), "signals": sig.String}
	}
	if market == "US" {
		var rating, concl sql.NullString
		var score, tp sql.NullFloat64
		var ne sql.NullTime
		if err := s.db.QueryRowContext(ctx, `SELECT rating,total_score,conclusion,target_price,next_earnings FROM research_company_rating WHERE market=? AND symbol=? ORDER BY batch_id DESC, version_no DESC LIMIT 1`, market, symbol).
			Scan(&rating, &score, &concl, &tp, &ne); err == nil {
			r := map[string]interface{}{"rating": rating.String, "totalScore": score.Float64, "conclusion": truncateStr(concl.String, 400)}
			if tp.Valid {
				r["targetPrice"] = tp.Float64
			}
			if ne.Valid {
				r["nextEarnings"] = ne.Time.Format("2006-01-02")
			}
			extra["researchV4"] = r
		}
	}
	return extra
}

func (s *Service) loadDigestEventClusters(ctx context.Context, market, symbol string, limit int) []map[string]interface{} {
	if s == nil || s.db == nil || limit <= 0 {
		return []map[string]interface{}{}
	}
	queries := []string{
		`SELECT ei.event_type, ei.role, ei.surprise, ei.high_risk, c.source_count, COALESCE(NULLIF(TRIM(c.multi_source_summary),''), NULLIF(TRIM(ei.summary),''), '') AS summary_text FROM sentiment_entity_impact ei LEFT JOIN sentiment_event_cluster c ON c.cluster_id=ei.cluster_id WHERE ei.market=? AND ei.symbol=? AND ei.event_time>=DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR) AND COALESCE(ei.revoked,0)=0 ORDER BY ei.high_risk DESC, ABS(ei.surprise) DESC, c.source_count DESC, ei.event_time DESC LIMIT ?`,
		`SELECT ei.event_type, ei.role, ei.surprise, ei.high_risk, c.source_count, COALESCE(NULLIF(TRIM(ei.summary),''), '') AS summary_text FROM sentiment_entity_impact ei LEFT JOIN sentiment_event_cluster c ON c.cluster_id=ei.cluster_id WHERE ei.market=? AND ei.symbol=? AND ei.event_time>=DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR) AND COALESCE(ei.revoked,0)=0 ORDER BY ei.high_risk DESC, ABS(ei.surprise) DESC, c.source_count DESC, ei.event_time DESC LIMIT ?`,
		`SELECT ei.event_type, ei.role, ei.surprise, ei.high_risk, 0 AS source_count, COALESCE(NULLIF(TRIM(ei.summary),''), '') AS summary_text FROM sentiment_entity_impact ei WHERE ei.market=? AND ei.symbol=? AND ei.event_time>=DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR) AND COALESCE(ei.revoked,0)=0 ORDER BY ei.high_risk DESC, ABS(ei.surprise) DESC, ei.event_time DESC LIMIT ?`,
		`SELECT ei.event_type, ei.role, ei.surprise, ei.high_risk, 0 AS source_count, COALESCE(NULLIF(TRIM(ei.summary),''), '') AS summary_text FROM sentiment_entity_impact ei WHERE ei.market=? AND ei.symbol=? AND ei.event_time>=DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR) ORDER BY ei.high_risk DESC, ABS(ei.surprise) DESC, ei.event_time DESC LIMIT ?`,
	}
	for _, query := range queries {
		rows, err := s.db.QueryContext(ctx, query, market, symbol, limit)
		if err != nil {
			if isMissingTableError(err) {
				if strings.Contains(query, "LEFT JOIN sentiment_event_cluster") {
					continue
				}
				return []map[string]interface{}{}
			}
			if isSchemaFallbackError(err) {
				continue
			}
			return []map[string]interface{}{}
		}
		out := []map[string]interface{}{}
		for rows.Next() {
			var eventType, role, summary sql.NullString
			var surprise sql.NullFloat64
			var highRisk, sourceCount sql.NullInt64
			if rows.Scan(&eventType, &role, &surprise, &highRisk, &sourceCount, &summary) != nil {
				continue
			}
			out = append(out, map[string]interface{}{
				"eventType": eventType.String, "role": role.String, "surprise": surprise.Float64,
				"highRisk": highRisk.Int64 != 0, "sourceCount": sourceCount.Int64, "summary": summary.String,
			})
		}
		rows.Close()
		return out
	}
	return []map[string]interface{}{}
}

func (s *Service) digestOne(ctx context.Context, market, symbol, sess, reason string, mood moodPayload) (map[string]interface{}, int64, string, error) {
	name := s.resolveInstrumentName(symbol, market)
	bars, err := s.loadSymbolKlines(ctx, market, symbol)
	if err != nil {
		return nil, 0, "", err
	}
	if len(bars) == 0 {
		return nil, 0, "", errDigestNoKlines
	}
	row := s.scoreSymbolRow(ctx, symbol, name, market, bars, mood)
	if row == nil {
		return nil, 0, "", errDigestInsufficientKlines
	}
	extra := s.digestExtra(ctx, market, symbol)
	row["extraContext"] = extra
	symbolNews := s.loadSymbolNewsBundle(ctx, market, symbol, name, "")
	row["symbolNews"] = symbolNews
	row["newsReview"] = formatSymbolNewsReview(symbolNews)
	models, err := s.digestModels(ctx)
	if err != nil {
		return nil, 0, "", fmt.Errorf("load ai models: %w", err)
	}
	if len(models) == 0 {
		return nil, 0, "", jobspec.Permanent(errors.New("no ai model configured"))
	}
	contextData := s.buildAnalyzerContext(mood)
	modelName, aiErr := "", ""
	ok := false
	for i, model := range models {
		if i >= 2 { // flash + one fallback at most
			break
		}
		temp := model.Temperature
		if temp <= 0 {
			temp = 0.2
		}
		res := s.llm.AnalyzeStockPick(ctx, model.BaseURL, model.APIKey, model.ModelCode, row, contextData, temp)
		modelName = model.ModelCode
		if res.OK {
			mktscore.ApplyAIResult(row, res.Result)
			applyAISentimentConsistencyGuard(row, symbolNews)
			ok = true
			break
		}
		aiErr = res.Error
		if !llmGatewayFailover(res.Code) && res.Code != 0 {
			break
		}
	}
	if !ok {
		return nil, 0, modelName, fmt.Errorf("ai: %s", aiErr)
	}
	s.applyHighRiskEventVeto(row, s.loadSymbolABSAEvents(ctx, market, symbol, 24))
	raw := dumpJSON(map[string]interface{}{
		"recommendation": row["recommendation"], "stance": row["stance"], "confidence": row["confidence"],
		"summary": row["summary"], "indicatorReview": row["indicatorReview"], "newsReview": row["newsReview"],
		"sentimentReview": row["sentimentReview"], "operationAdvice": row["operationAdvice"],
		"riskWarning": row["riskWarning"], "pickScore": row["pickScore"],
		"factorScore": row["factorScore"], "signal": row["signal"], "source": row["source"],
		"symbolSentimentScore": symbolNews["score"],
		"auto":                 true, "digestReason": reason, "sessionDate": sess, "researchV4": extra["researchV4"],
	}, 60000)
	r, err := s.db.ExecContext(ctx, `INSERT INTO symbol_ai_analysis (symbol, market, price, final_decision, final_confidence, summary_text, indicators_json, raw_json, model_name, analysis_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, symbol, market, row["price"], row["recommendation"], row["confidence"], stringFrom(row["summary"]),
		dumpJSON(row["metrics"], 60000), raw, modelName, nowBeijing())
	if err != nil {
		return nil, 0, modelName, err
	}
	aid, _ := r.LastInsertId()
	return row, aid, modelName, nil
}

// digestPlanAfter: 北京时间下，某市场某交易日的 AI 研判最早开始时间。
func digestPlanAfter(market, sess string) time.Time {
	loc := time.FixedZone("CST", 8*3600)
	d, err := time.ParseInLocation("2006-01-02", sess, loc)
	if err != nil {
		return time.Now().Add(time.Hour)
	}
	switch market {
	case "CN":
		return d.Add(16 * time.Hour)
	case "HK":
		return d.Add(17*time.Hour + 10*time.Minute)
	default: // US 交易日 D 的收盘在北京时间 D+1 04:00(夏令时)/05:00(冬令时)
		return d.Add(24*time.Hour + 6*time.Hour)
	}
}

func (s *Service) digestAutoPlan(ctx context.Context, logger *slog.Logger) {
	_, _ = s.db.ExecContext(ctx, `UPDATE symbol_ai_digest_task SET status=CASE WHEN attempts>=3 THEN 'failed' ELSE 'pending' END, last_error='stale running task reclaimed', finished_at=NOW() WHERE status='running' AND (started_at IS NULL OR started_at < NOW() - INTERVAL 15 MINUTE)`)
	_, _ = s.db.ExecContext(ctx, `UPDATE symbol_ai_digest_task SET status='expired' WHERE status='pending' AND created_at < DATE_SUB(NOW(), INTERVAL 36 HOUR)`)
	for _, m := range []string{"CN", "HK", "US"} {
		var sess sql.NullString
		if s.db.QueryRowContext(ctx, `SELECT MAX(session_date) FROM market_symbol_detail_run WHERE job_type='symbol_detail_snapshot' AND market=? AND status='done'`, m).Scan(&sess) != nil || !sess.Valid {
			continue
		}
		if time.Now().Before(digestPlanAfter(m, sess.String)) {
			continue
		}
		// 太旧的交易日不补（例如停机多天后），只排最近 3 天内的
		if time.Since(digestPlanAfter(m, sess.String)) > 72*time.Hour {
			continue
		}
		var n int
		_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM market_symbol_detail_run WHERE job_type='ai_digest_plan' AND market=? AND session_date=? AND status='done'`, m, sess.String).Scan(&n)
		if n > 0 {
			continue
		}
		st, err := s.RunAIDigestPlan(ctx, map[string]interface{}{"market": m, "trigger": "auto"})
		if err != nil {
			logger.Warn("ai digest autoplan failed", "market", m, "err", err)
			continue
		}
		logger.Info("ai digest autoplan", "market", m, "session", sess.String, "stats", st)
	}
}

// digestDayCap: 每市场每交易日 AI 研判上限（env SFP_AI_DIGEST_CAP_CN/HK/US 可调）。
func digestDayCap(market string) int {
	def := map[string]int{"CN": 2000, "HK": 1200, "US": 2100}[market]
	if def == 0 {
		def = 1500
	}
	if v := strings.TrimSpace(os.Getenv("SFP_AI_DIGEST_CAP_" + market)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return def
}
