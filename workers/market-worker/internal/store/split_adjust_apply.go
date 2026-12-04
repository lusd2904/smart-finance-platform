package store

// Split adjustment computation, backup/refix transactions, and price consistency checks.

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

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

func (s *Service) upsertSplitEvent(ctx context.Context, market, sym string, e splitEv, status, src, note string, n int) error {
	return upsertSplitEventExec(ctx, s.db, market, sym, e, status, src, note, n)
}

func upsertSplitEventExec(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, market, sym string, e splitEv, status, src, note string, n int) error {
	_, err := exec.ExecContext(ctx, `INSERT INTO market_split_event(market,symbol,ex_date,ratio,label,status,source,note,rows_adj,detected_at,applied_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,NOW(),IF(?='applied',NOW(),NULL),NOW())
ON DUPLICATE KEY UPDATE status=IF(status IN ('applied','rejected','skipped'),status,VALUES(status)), ratio=IF(status='applied',ratio,VALUES(ratio)),
 label=VALUES(label), source=VALUES(source), note=VALUES(note), rows_adj=IF(VALUES(status)='applied',VALUES(rows_adj),rows_adj),
 applied_at=IF(VALUES(status)='applied' AND applied_at IS NULL,NOW(),applied_at), updated_at=NOW()`,
		market, sym, e.Ex, e.Ratio, e.Label, status, src, truncateNote(note), n, status)
	return err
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
		where := `market=? AND symbol=? AND trade_date<? AND trade_date>=? AND (source IS NULL OR source NOT LIKE '%|%')`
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
	evErr := evRows.Err()
	evRows.Close()
	if evErr != nil {
		return 0, evErr
	}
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
	dErr := dRows.Err()
	dRows.Close()
	if dErr != nil {
		return 0, dErr
	}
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
	n, err := adjustRowsTx(ctx, tx, runID, where, args, f)
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

func adjustRowsTx(ctx context.Context, tx *sql.Tx, runID int64, where string, args []any, f float64) (int, error) {
	if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("bad factor %v", f)
	}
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
	return int(n), nil
}

// applySplitAndRecord atomically verifies event status FOR UPDATE, adjusts pre-ex-date rows, and records applied status in one tx.
func (s *Service) applySplitAndRecord(ctx context.Context, runID int64, market, sym string, e splitEv, src, note string) (int, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	var curStatus string
	err = tx.QueryRowContext(ctx, `SELECT status FROM market_split_event WHERE market=? AND symbol=? AND ex_date=? FOR UPDATE`, market, sym, e.Ex).Scan(&curStatus)
	if err == nil && (curStatus == "applied" || curStatus == "rejected" || curStatus == "skipped") {
		return 0, true, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return 0, false, err
	}
	n, err := adjustRowsTx(ctx, tx, runID, `market=? AND symbol=? AND trade_date<?`, []any{market, sym, e.Ex}, e.Ratio)
	if err != nil {
		return 0, false, err
	}
	if err := upsertSplitEventExec(ctx, tx, market, sym, e, "applied", src, note, n); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return n, false, nil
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
