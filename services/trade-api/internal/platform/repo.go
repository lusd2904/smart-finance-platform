package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/timeutil"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type Repo struct {
	DB                    *sql.DB
	AllowMissingHaltTable bool
}

type Notification struct {
	ID         int
	Title      string
	Content    string
	Level      string
	Category   string
	Read       bool
	CreateTime string
}

type BacktestRun struct {
	ID          int
	Symbol      string
	Market      string
	Days        int
	Strategy    string
	Trades      int
	ReturnPct   float64
	FinalEquity float64
	MaxDrawdown float64
	WinRate     float64
	EquityCurve string
	Message     string
	RunType     string
	SymbolsJSON string
	MetricsJSON string
	CreateTime  string
}

type RiskRule struct {
	ID         int
	UserID     int
	Name       string
	Type       string
	Symbol     string
	Threshold  float64
	Enabled    string
	Remark     string
	CreateTime string
}

type RiskEvent struct {
	ID           int
	RuleID       sql.NullInt64
	Level        string
	Title        string
	Content      string
	Symbol       string
	Handled      string
	ReviewStatus string
	HandleRemark sql.NullString
	HandledBy    sql.NullString
	HandleTime   sql.NullTime
	CreateTime   time.Time
}

type StrategyProfile struct {
	Code       string
	Name       string
	ConfigJSON string
	UpdateTime sql.NullTime
}

type AiBatchRun struct {
	ID           int
	UserID       int
	CycleID      string
	SymbolsCount int
	SuccessCount int
	Status       string
	Summary      string
	CreateTime   string
}

type AiBatchItem struct {
	ID         int
	Symbol     string
	Market     string
	Decision   sql.NullString
	Confidence sql.NullInt64
	Summary    sql.NullString
	Status     string
	CreateTime string
}

type AiTradeRunLog struct {
	RunID                 int
	CycleID               string
	UserID                int
	Source                string
	StrategyProfile       string
	TargetCount           int
	EvaluatedCount        int
	OpportunityCount      int
	SubmittedOrdersCount  int
	Status                string
	GuardrailSnapshot     string
	CandidatesSnapshot    string
	OpportunitiesSnapshot string
	SkippedReasons        string
	Message               string
	StartedAt             sql.NullTime
	FinishedAt            sql.NullTime
}

type AutoDecision struct {
	DecisionID int
	CycleID    string
	Symbol     string
	Market     string
	Side       string
	Quantity   int
	Price      sql.NullFloat64
	Confidence sql.NullInt64
	Status     string
	Reason     sql.NullString
	Source     string
	OrderID    sql.NullString
	Error      sql.NullString
	CreateTime string
}

type FeishuSub struct {
	SubID           int
	UserID          int
	PersonalEnabled string
	GroupEnabled    string
	PersonalWebhook sql.NullString
	GroupWebhook    sql.NullString
	PushTime        string
	Timezone        string
	LastPersonalKey sql.NullString
	LastGroupKey    sql.NullString
	LastError       sql.NullString
}

type Target struct {
	Symbol string
	Market string
	Name   string
}

type CoverageInstrument struct {
	Symbol   string
	Name     string
	Market   string
	Category string
}

type StrategySignal struct {
	UserID int
	Symbol string
	Score  float64
	Signal string
}

func (r *Repo) ListNotifications(ctx context.Context, userID, limit int) ([]Notification, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT notice_id, title, content, level, category, is_read, create_time
FROM plat_notification WHERE user_id = ? ORDER BY create_time DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		var read string
		var ct sql.NullTime
		if err := rows.Scan(&n.ID, &n.Title, &n.Content, &n.Level, &n.Category, &read, &ct); err != nil {
			return nil, err
		}
		n.Read = read == "1"
		n.CreateTime = formatTime(ct)
		out = append(out, n)
	}
	return out, rows.Err()
}

func (r *Repo) MarkNotificationsRead(ctx context.Context, userID int, noticeID *int) (int, error) {
	if noticeID != nil {
		res, err := r.DB.ExecContext(ctx, `
UPDATE plat_notification SET is_read = '1'
WHERE notice_id = ? AND user_id = ?`, *noticeID, userID)
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		return int(n), nil
	}
	res, err := r.DB.ExecContext(ctx, `
UPDATE plat_notification SET is_read = '1'
WHERE user_id = ? AND is_read = '0'`, userID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (r *Repo) AddNotification(ctx context.Context, userID int, title, content, level, category string) error {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_notification (user_id, title, content, level, category, is_read, create_time)
VALUES (?, ?, ?, ?, ?, '0', UTC_TIMESTAMP())`, userID, title, content, level, category)
	return err
}

func (r *Repo) AddBacktestRun(ctx context.Context, userID int, item map[string]interface{}) (int64, error) {
	runType := strings.TrimSpace(fmt.Sprint(item["run_type"]))
	if item["run_type"] == nil || runType == "" {
		runType = "single"
	}
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_backtest_run
(user_id, symbol, market, days, strategy, trades, return_pct, final_equity, max_drawdown, win_rate, equity_curve_json, message, run_type, symbols_json, metrics_json, create_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP())`,
		userID, item["symbol"], item["market"], item["days"], item["strategy"],
		item["trades"], item["return_pct"], item["final_equity"], item["max_drawdown"],
		item["win_rate"], item["equity_curve_json"], item["message"],
		runType, nullStrMapVal(item["symbols_json"]), nullStrMapVal(item["metrics_json"]))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func nullStrMapVal(v interface{}) interface{} {
	if v == nil {
		return nil
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "" || s == "<nil>" {
		return nil
	}
	return s
}

func (r *Repo) ListBacktests(ctx context.Context, userID, limit int) ([]BacktestRun, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT run_id, symbol, market, days, strategy, trades, return_pct, final_equity, max_drawdown, win_rate, message,
       IFNULL(run_type,'single'), IFNULL(symbols_json,''), create_time
FROM plat_backtest_run WHERE user_id = ? ORDER BY create_time DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BacktestRun
	for rows.Next() {
		var b BacktestRun
		var ct sql.NullTime
		if err := rows.Scan(&b.ID, &b.Symbol, &b.Market, &b.Days, &b.Strategy, &b.Trades,
			&b.ReturnPct, &b.FinalEquity, &b.MaxDrawdown, &b.WinRate, &b.Message,
			&b.RunType, &b.SymbolsJSON, &ct); err != nil {
			return nil, err
		}
		b.CreateTime = formatTime(ct)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *Repo) GetBacktest(ctx context.Context, userID, runID int) (*BacktestRun, error) {
	var b BacktestRun
	var ct sql.NullTime
	err := r.DB.QueryRowContext(ctx, `
SELECT run_id, symbol, market, days, strategy, trades, return_pct, final_equity, max_drawdown, win_rate,
       equity_curve_json, message, IFNULL(run_type,'single'), IFNULL(symbols_json,''), IFNULL(metrics_json,''), create_time
FROM plat_backtest_run WHERE run_id = ? AND user_id = ?`, runID, userID).Scan(
		&b.ID, &b.Symbol, &b.Market, &b.Days, &b.Strategy, &b.Trades,
		&b.ReturnPct, &b.FinalEquity, &b.MaxDrawdown, &b.WinRate,
		&b.EquityCurve, &b.Message, &b.RunType, &b.SymbolsJSON, &b.MetricsJSON, &ct)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.CreateTime = formatTime(ct)
	return &b, nil
}

func (r *Repo) LatestDailyDatesMap(ctx context.Context) (map[string]string, error) {
	if r == nil || r.DB == nil {
		return nil, nil
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT UPPER(IFNULL(market,'US')), symbol, MAX(trade_date)
FROM market_price_history_daily
GROUP BY UPPER(IFNULL(market,'US')), symbol`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var mkt, sym string
		var raw sql.NullString
		if err := rows.Scan(&mkt, &sym, &raw); err != nil {
			return nil, err
		}
		d := strings.TrimSpace(raw.String)
		if len(d) >= 10 {
			d = d[:10]
		}
		if d == "" {
			continue
		}
		mkt = strings.ToUpper(strings.TrimSpace(mkt))
		symU := strings.ToUpper(strings.TrimSpace(sym))
		out[mkt+"|"+symU] = d
		code, parsedMkt := tradeexec.ParseSymbolMarket(symU, mkt)
		if code != "" {
			out[parsedMkt+"|"+strings.ToUpper(code)] = d
		}
	}
	return out, rows.Err()
}

func (r *Repo) ListCoverageInstruments(ctx context.Context) ([]CoverageInstrument, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT symbol, IFNULL(name,''), market, IFNULL(category,'')
FROM market_instrument WHERE enabled = '1' AND category != 'listed'
ORDER BY market, symbol`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CoverageInstrument
	for rows.Next() {
		var c CoverageInstrument
		if err := rows.Scan(&c.Symbol, &c.Name, &c.Market, &c.Category); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *Repo) EnabledWatchlist(ctx context.Context, userID int) ([]Target, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT symbol, IFNULL(market,'US'), IFNULL(name,'')
FROM market_watchlist WHERE enabled = '1' AND user_id = ?
ORDER BY sort_order, create_time DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Target
	for rows.Next() {
		var t Target
		if err := rows.Scan(&t.Symbol, &t.Market, &t.Name); err != nil {
			return nil, err
		}
		t.Market = strings.ToUpper(t.Market)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *Repo) HeatUniverse(ctx context.Context) ([]Target, error) {
	var out []Target
	seen := map[string]struct{}{}
	for _, market := range []string{"US", "HK"} {
		var tradeDate string
		err := r.DB.QueryRowContext(ctx, `
SELECT trade_date FROM market_heat_daily WHERE market = ? ORDER BY trade_date DESC LIMIT 1`, market).Scan(&tradeDate)
		if err != nil {
			continue
		}
		rows, err := r.DB.QueryContext(ctx, `
SELECT symbol FROM market_top50_snapshot WHERE market = ? AND trade_date = ? ORDER BY rank_no`, market, tradeDate)
		if err != nil {
			continue
		}
		for rows.Next() {
			var symbol string
			if err := rows.Scan(&symbol); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if !tradeexec.IsAutoTradeMarket(market, symbol) {
				continue
			}
			code, mkt := tradeexec.ParseSymbolMarket(symbol, market)
			key := strings.ToUpper(code) + "|" + mkt
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, Target{Symbol: code, Market: mkt})
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func isMySQLMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1146 {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "error 1146") || strings.Contains(msg, "doesn't exist") || strings.Contains(msg, "no such table")
}

func truncateRunesPlatform(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if rs := []rune(s); len(rs) > max {
		return string(rs[:max])
	}
	return s
}

// ReadHaltStateFromDB reads authoritative halt state from MySQL trade_halt_state.
// In production mode (allowMissingTable=false), every DB error—including missing table
// 1146—propagates so callers Fail-Closed with Halted=true. Only sql.ErrNoRows returns
// found=false, err=nil.
func ReadHaltStateFromDB(ctx context.Context, db *sql.DB, haltKey string) (sharedhalt.State, bool, error) {
	return ReadHaltStateFromDBWithOptions(ctx, db, haltKey, false)
}

// ReadHaltStateFromDBWithOptions reads trade_halt_state with an explicit compatibility
// toggle for legacy-schema tests (allowMissingTable). Production callers MUST pass false.
func ReadHaltStateFromDBWithOptions(ctx context.Context, db *sql.DB, haltKey string, allowMissingTable bool) (sharedhalt.State, bool, error) {
	if db == nil {
		return sharedhalt.State{Halted: true, Reason: "停机状态数据库未初始化(Fail-Closed)"}, false, errors.New("halt db is nil")
	}
	haltKey = strings.TrimSpace(haltKey)
	if haltKey == "" {
		return sharedhalt.State{Halted: true, Reason: "停机键为空(Fail-Closed)"}, false, errors.New("empty halt_key")
	}
	var haltedInt int
	var reason, byUser string
	var updatedAt sql.NullTime
	err := db.QueryRowContext(ctx, `
SELECT halted, IFNULL(reason, ''), IFNULL(by_user, ''), updated_at
FROM trade_halt_state
WHERE halt_key = ?
LIMIT 1`, haltKey).Scan(&haltedInt, &reason, &byUser, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return sharedhalt.State{}, false, nil
	}
	if err != nil {
		if allowMissingTable && isMySQLMissingTableErr(err) {
			return sharedhalt.State{}, false, nil
		}
		return sharedhalt.State{Halted: true, Reason: "停机状态数据库校验异常(Fail-Closed): " + err.Error()}, false, err
	}
	at := ""
	if updatedAt.Valid {
		at = updatedAt.Time.UTC().Format(time.RFC3339)
	}
	return sharedhalt.State{
		Halted: haltedInt != 0,
		Reason: strings.TrimSpace(reason),
		By:     strings.TrimSpace(byUser),
		At:     at,
	}, true, nil
}

// WriteHaltStateToDB durably upserts the authoritative halt state into trade_halt_state
// using UTC_TIMESTAMP(). Any DB error is returned immediately (Fail-Closed).
func WriteHaltStateToDB(ctx context.Context, db *sql.DB, haltKey string, st sharedhalt.State) error {
	if db == nil {
		return errors.New("halt db is nil")
	}
	haltKey = strings.TrimSpace(haltKey)
	if haltKey == "" {
		return errors.New("empty halt_key")
	}
	haltedInt := 0
	if st.Halted {
		haltedInt = 1
	}
	reason := truncateRunesPlatform(strings.TrimSpace(st.Reason), 255)
	byUser := truncateRunesPlatform(strings.TrimSpace(st.By), 64)
	_, err := db.ExecContext(ctx, `
INSERT INTO trade_halt_state (halt_key, halted, reason, by_user, updated_at)
VALUES (?, ?, ?, ?, UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE
  halted = VALUES(halted),
  reason = VALUES(reason),
  by_user = VALUES(by_user),
  updated_at = UTC_TIMESTAMP()`,
		haltKey, haltedInt, reason, byUser)
	return err
}

func (r *Repo) ReadHaltState(ctx context.Context, haltKey string) (sharedhalt.State, bool, error) {
	if r == nil {
		return sharedhalt.State{Halted: true, Reason: "停机状态仓储未初始化(Fail-Closed)"}, false, errors.New("halt repo is nil")
	}
	return ReadHaltStateFromDBWithOptions(ctx, r.DB, haltKey, r.AllowMissingHaltTable)
}

func (r *Repo) WriteHaltState(ctx context.Context, haltKey string, st sharedhalt.State) error {
	if r == nil {
		return errors.New("halt repo is nil")
	}
	return WriteHaltStateToDB(ctx, r.DB, haltKey, st)
}

// LoadTodayLocalBuyRecordsWithDB loads same-day active/pending/unknown/submitted order
// records from trade_order_intent, plat_auto_trade_decision, and quant_daily_list_item
// for unified exposure merging via tradeexec.MergeTodayBuyExposure.
func LoadTodayLocalBuyRecordsWithDB(ctx context.Context, db *sql.DB, userID int) ([]tradeexec.LocalBuyRecord, error) {
	if db == nil {
		return nil, errors.New("exposure db is nil")
	}
	if userID <= 0 {
		return nil, errors.New("invalid user ID")
	}
	minStart, usStart, hkStart, cnStart := tradeexec.TodayDecisionWindowUTCArgs()
	var out []tradeexec.LocalBuyRecord

	// 1. Manual order intents (trade_order_intent)
	iRows, err := db.QueryContext(ctx, `
SELECT IFNULL(broker_order_id,''), IFNULL(client_order_id,''), symbol, IFNULL(market,'US'), side, status, IFNULL(quantity,0), IFNULL(price,0)
FROM trade_order_intent
WHERE user_id = ? AND create_time >= ?
  AND status IN ('pending','submitting','submitted','filled','unknown','confirmed')
  AND (
    (UPPER(IFNULL(market,'US')) = 'US' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) = 'HK' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) NOT IN ('US','HK') AND create_time >= ?)
  )`, userID, minStart, usStart, hkStart, cnStart)
	if err != nil {
		if !isMySQLMissingTableErr(err) {
			return nil, err
		}
	} else {
		for iRows.Next() {
			var oid, cid, sym, mkt, side, status string
			var qty, px float64
			if scanErr := iRows.Scan(&oid, &cid, &sym, &mkt, &side, &status, &qty, &px); scanErr != nil {
				_ = iRows.Close()
				return nil, scanErr
			}
			out = append(out, tradeexec.LocalBuyRecord{
				Source:        "manual_intent",
				OrderID:       strings.TrimSpace(oid),
				ClientOrderID: strings.TrimSpace(cid),
				Symbol:        strings.TrimSpace(sym),
				Market:        strings.ToUpper(strings.TrimSpace(mkt)),
				Side:          strings.TrimSpace(side),
				Status:        strings.TrimSpace(status),
				Quantity:      qty,
				Price:         px,
			})
		}
		if rErr := iRows.Err(); rErr != nil {
			_ = iRows.Close()
			return nil, rErr
		}
		_ = iRows.Close()
	}

	// 2. Auto-trade decisions (plat_auto_trade_decision)
	dRows, err := db.QueryContext(ctx, `
SELECT IFNULL(order_id,''), IFNULL(error,''), symbol, IFNULL(market,'US'), side, status, IFNULL(quantity,0), COALESCE(price, 0)
FROM plat_auto_trade_decision
WHERE user_id = ? AND create_time >= ?
  AND status IN ('pending','submitting','submitted','filled','unknown')
  AND (
    (UPPER(IFNULL(market,'US')) = 'US' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) = 'HK' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) NOT IN ('US','HK') AND create_time >= ?)
  )`, userID, minStart, usStart, hkStart, cnStart)
	if err != nil {
		if !isMySQLMissingTableErr(err) {
			return nil, err
		}
	} else {
		for dRows.Next() {
			var oid, errTxt, sym, mkt, side, status string
			var qty, px float64
			if scanErr := dRows.Scan(&oid, &errTxt, &sym, &mkt, &side, &status, &qty, &px); scanErr != nil {
				_ = dRows.Close()
				return nil, scanErr
			}
			out = append(out, tradeexec.LocalBuyRecord{
				Source:        "decision",
				OrderID:       strings.TrimSpace(oid),
				ClientOrderID: extractCIDFromError(errTxt),
				Symbol:        strings.TrimSpace(sym),
				Market:        strings.ToUpper(strings.TrimSpace(mkt)),
				Side:          strings.TrimSpace(side),
				Status:        strings.TrimSpace(status),
				Quantity:      qty,
				Price:         px,
			})
		}
		if rErr := dRows.Err(); rErr != nil {
			_ = dRows.Close()
			return nil, rErr
		}
		_ = dRows.Close()
	}

	// 3. Daily list items (quant_daily_list_item)
	lRows, err := db.QueryContext(ctx, `
SELECT IFNULL(order_id,''), symbol, IFNULL(market,'US'), IFNULL(side,'BUY'), status, IFNULL(quantity,0), COALESCE(price, 0)
FROM quant_daily_list_item
WHERE user_id = ? AND COALESCE(update_time, create_time) >= ?
  AND status IN ('pending','submitting','submitted','filled','unknown')
  AND (
    (UPPER(IFNULL(market,'US')) = 'US' AND COALESCE(update_time, create_time) >= ?)
    OR (UPPER(IFNULL(market,'')) = 'HK' AND COALESCE(update_time, create_time) >= ?)
    OR (UPPER(IFNULL(market,'')) NOT IN ('US','HK') AND COALESCE(update_time, create_time) >= ?)
  )`, userID, minStart, usStart, hkStart, cnStart)
	if err != nil {
		if !isMySQLMissingTableErr(err) {
			return nil, err
		}
	} else {
		for lRows.Next() {
			var oid, sym, mkt, side, status string
			var qty, px float64
			if scanErr := lRows.Scan(&oid, &sym, &mkt, &side, &status, &qty, &px); scanErr != nil {
				_ = lRows.Close()
				return nil, scanErr
			}
			out = append(out, tradeexec.LocalBuyRecord{
				Source:   "daily_list",
				OrderID:  strings.TrimSpace(oid),
				Symbol:   strings.TrimSpace(sym),
				Market:   strings.ToUpper(strings.TrimSpace(mkt)),
				Side:     strings.TrimSpace(side),
				Status:   strings.TrimSpace(status),
				Quantity: qty,
				Price:    px,
			})
		}
		if rErr := lRows.Err(); rErr != nil {
			_ = lRows.Close()
			return nil, rErr
		}
		_ = lRows.Close()
	}

	return out, nil
}

func (r *Repo) LoadTodayLocalBuyRecords(ctx context.Context, userID int) ([]tradeexec.LocalBuyRecord, error) {
	if r == nil {
		return nil, errors.New("exposure repo is nil")
	}
	return LoadTodayLocalBuyRecordsWithDB(ctx, r.DB, userID)
}

func (r *Repo) TodayStats(ctx context.Context, userID int) (int, float64, error) {
	minStart, usStart, hkStart, cnStart := tradeexec.TodayDecisionWindowUTCArgs()
	rows, err := r.DB.QueryContext(ctx, `
SELECT market, side, quantity, COALESCE(price, 0)
FROM plat_auto_trade_decision
WHERE user_id = ? AND create_time >= ?
  AND UPPER(side) = 'BUY' AND status IN ('submitted','filled','pending','unknown')
  AND (
    (UPPER(IFNULL(market,'US')) = 'US' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) = 'HK' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) NOT IN ('US','HK') AND create_time >= ?)
  )`, userID, minStart, usStart, hkStart, cnStart)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	fx := tradeexec.NewFxRates()
	count := 0
	buyNotionalUSD := 0.0
	for rows.Next() {
		var mkt, side string
		var qty, price float64
		if err := rows.Scan(&mkt, &side, &qty, &price); err != nil {
			return 0, 0, err
		}
		count++
		if tradeexec.IsBuySide(side) && qty > 0 && price > 0 {
			buyNotionalUSD += fx.OrderNotionalUSD(qty, price, mkt)
		}
	}
	return count, buyNotionalUSD, rows.Err()
}

func (r *Repo) TodayBought(ctx context.Context, userID int) (map[string]struct{}, error) {
	// FIX 2026-11-23 (T3/T6): 按交易所当地时间自然日对应的 UTC 起点（US 美东 / HK 香港 / CN 上海），
	// 并把结果未知（unknown）与 pending 买单计入去重，阻止跨日重仓。
	minStart, usStart, hkStart, cnStart := tradeexec.TodayDecisionWindowUTCArgs()
	rows, err := r.DB.QueryContext(ctx, `
SELECT symbol FROM plat_auto_trade_decision
WHERE user_id = ? AND create_time >= ?
  AND UPPER(side) = 'BUY' AND status IN ('submitted','filled','pending','unknown')
  AND (
    (UPPER(IFNULL(market,'US')) = 'US' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) = 'HK' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) NOT IN ('US','HK') AND create_time >= ?)
  )`, userID, minStart, usStart, hkStart, cnStart)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		code, _ := tradeexec.ParseSymbolMarket(raw, "US")
		if code != "" {
			out[code] = struct{}{}
		}
	}
	return out, rows.Err()
}

// InsertPendingDecision 下单前先写 status=pending 的意图行，崩溃时留痕供后续对账（T4）。
func (r *Repo) InsertPendingDecision(ctx context.Context, userID int, cycleID, symbol, market, side string, qty int, price float64, confidence int, reason, source, errText string) (int64, error) {
	if r == nil || r.DB == nil {
		return 0, nil
	}
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_auto_trade_decision
(cycle_id, user_id, symbol, market, side, quantity, price, confidence, status, reason, source, order_id, error, create_time)
VALUES (?,?,?,?,?,?,?,?,'pending',?,?,NULL,?,UTC_TIMESTAMP())`,
		cycleID, userID, symbol, market, side, qty, nullFloat(price), nullInt(confidence),
		nullStr(reason), source, nullStr(errText))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, nil
}

// FinalizeDecision 更新已写入的 pending 决策；若未预写入（decisionID <= 0）则退化为 InsertDecision。
func (r *Repo) FinalizeDecision(ctx context.Context, decisionID int64, userID int, cycleID, symbol, market, side string, qty int, price float64, confidence int, status, reason, source, orderID, errText string) error {
	if decisionID <= 0 {
		return r.InsertDecision(ctx, userID, cycleID, symbol, market, side, qty, price, confidence, status, reason, source, orderID, errText)
	}
	_, err := r.DB.ExecContext(ctx, `
UPDATE plat_auto_trade_decision
SET status=?, quantity=?, price=?, order_id=?, error=?
WHERE decision_id=? AND user_id=?`,
		status, qty, nullFloat(price), nullStr(orderID), nullStr(errText), decisionID, userID)
	return err
}

func (r *Repo) InsertDecision(ctx context.Context, userID int, cycleID, symbol, market, side string, qty int, price float64, confidence int, status, reason, source, orderID, errText string) error {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_auto_trade_decision
(cycle_id, user_id, symbol, market, side, quantity, price, confidence, status, reason, source, order_id, error, create_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP())`,
		cycleID, userID, symbol, market, side, qty, nullFloat(price), nullInt(confidence),
		status, nullStr(reason), source, nullStr(orderID), nullStr(errText))
	return err
}

func (r *Repo) InsertRunLog(ctx context.Context, userID int, row map[string]interface{}) error {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_ai_trade_run_log
(cycle_id, user_id, source, strategy_profile, target_count, evaluated_count, opportunity_count,
 submitted_orders_count, status, guardrail_snapshot, candidates_snapshot, opportunities_snapshot,
 skipped_reasons, message, started_at, finished_at, create_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP())`,
		row["cycle_id"], userID, row["source"], row["strategy_profile"], row["target_count"],
		row["evaluated_count"], row["opportunity_count"], row["submitted_orders_count"], row["status"],
		row["guardrail_snapshot"], row["candidates_snapshot"], row["opportunities_snapshot"],
		row["skipped_reasons"], row["message"], row["started_at"], row["finished_at"])
	return err
}

func (r *Repo) LoadSettings(ctx context.Context, userID int) (tradeexec.UserSettings, error) {
	var appKey, token, enabled sql.NullString
	var ratio, pct sql.NullFloat64
	s := tradeexec.UserSettings{
		UserID:               userID,
		DailyBuyRatio:        tradeexec.ClampDailyBuyRatio(tradeexec.DailyBuyPositionRatio),
		MaxSymbolPositionPct: tradeexec.DefaultMaxSymbolPositionPct,
	}
	if r == nil || r.DB == nil {
		return s, fmt.Errorf("settings db is nil")
	}
	err := r.DB.QueryRowContext(ctx, `
SELECT app_key, access_token, auto_trade_enabled, daily_buy_ratio, max_symbol_position_pct
FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(&appKey, &token, &enabled, &ratio, &pct)
	if err == sql.ErrNoRows {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.HasKeys = strings.TrimSpace(appKey.String) != "" && strings.TrimSpace(token.String) != ""
	s.AutoTradeEnabled = s.HasKeys && strings.TrimSpace(enabled.String) == "1"
	if ratio.Valid {
		s.DailyBuyRatio = tradeexec.ClampDailyBuyRatio(ratio.Float64)
	}
	if pct.Valid {
		s.MaxSymbolPositionPct = tradeexec.ClampMaxSymbolPositionPct(pct.Float64)
	}
	return s, nil
}

func (r *Repo) LoadCreds(ctx context.Context, userID int, credentialKey, jwtSecret, appEnv string) (tradeexec.Creds, error) {
	var appKey, secret, token, region sql.NullString
	err := r.DB.QueryRowContext(ctx, `
SELECT app_key, app_secret, access_token, region
FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(&appKey, &secret, &token, &region)
	if err == sql.ErrNoRows {
		return tradeexec.Creds{UserID: userID, Source: "none"}, nil
	}
	if err != nil {
		return tradeexec.Creds{}, err
	}
	return tradeexec.DecodeLongbridgeCreds(userID, appKey.String, secret.String, token.String, region.String, credentialKey, jwtSecret, appEnv), nil
}

func (r *Repo) BoundProfile(ctx context.Context, userID int, override string) string {
	raw := strings.ToLower(strings.TrimSpace(override))
	if raw == "conservative" || raw == "balanced" || raw == "aggressive" {
		return raw
	}
	return r.GetBoundProfile(ctx, userID)
}

func (r *Repo) ListRecentStrategySignals(ctx context.Context, userID, limit int) ([]StrategySignal, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT user_id, symbol, score, `+"`signal`"+` FROM quant_strategy_signal
WHERE user_id = ? ORDER BY create_time DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StrategySignal
	for rows.Next() {
		var s StrategySignal
		if err := rows.Scan(&s.UserID, &s.Symbol, &s.Score, &s.Signal); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *Repo) EnsureSeedProfiles(ctx context.Context) error {
	seeds := map[string]map[string]interface{}{
		"conservative": {"name": "保守", "buyThreshold": 70, "sellThreshold": 42},
		"balanced":     {"name": "均衡", "buyThreshold": 62, "sellThreshold": 38},
		"aggressive":   {"name": "进取", "buyThreshold": 56, "sellThreshold": 34},
	}
	for code, cfg := range seeds {
		var id sql.NullInt64
		_ = r.DB.QueryRowContext(ctx, `SELECT profile_id FROM plat_strategy_profile WHERE profile_code = ?`, code).Scan(&id)
		if id.Valid {
			continue
		}
		raw, _ := json.Marshal(cfg)
		if err := r.UpsertGlobalStrategyProfile(ctx, code, fmt.Sprint(cfg["name"]), string(raw)); err != nil {
			return err
		}
	}
	var count int
	_ = r.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM plat_risk_rule`).Scan(&count)
	if count == 0 {
		seeds := []struct {
			name, typ, remark string
			thr               float64
		}{
			{"单票仓位上限", "position", "单标的仓位不超过总资产20%", 20},
			{"单日亏损熔断", "loss", "当日浮亏超过5%触发熔断提示", 5},
			{"集中度限制", "concentration", "行业/主题集中度警戒线", 40},
		}
		for _, s := range seeds {
			if _, err := r.AddRiskRule(ctx, 0, s.name, s.typ, "", s.thr, "1", s.remark); err != nil {
				return err
			}
		}
	}
	return nil
}

func formatTime(t sql.NullTime) string {
	if !t.Valid {
		return ""
	}
	return timeutil.FormatBeijing(t.Time)
}

func nullStr(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func nullFloat(v float64) interface{} {
	if v == 0 {
		return nil
	}
	return v
}

func nullInt(v int) interface{} {
	if v == 0 {
		return nil
	}
	return v
}

func nullIntPtr(v *int) interface{} {
	if v == nil {
		return nil
	}
	return *v
}

type SymbolSentimentInfo struct {
	HasScore   bool
	Score      float64
	NewsCount  int
	LastTitle  string
	HasEvent   bool
	EventRatio float64
	EventCount int
	EventTitle string
}

func (r *Repo) LookupInstrumentName(ctx context.Context, symbol, market string) string {
	if r == nil || r.DB == nil {
		return ""
	}
	code, mkt := tradeexec.ParseSymbolMarket(symbol, strings.ToUpper(strings.TrimSpace(market)))
	mkt = strings.ToUpper(strings.TrimSpace(mkt))
	symU := strings.ToUpper(strings.TrimSpace(symbol))
	codeU := strings.ToUpper(strings.TrimSpace(code))
	mktU := strings.ToUpper(strings.TrimSpace(mkt))
	var name sql.NullString
	_ = r.DB.QueryRowContext(ctx, `
SELECT IFNULL(name, '') FROM market_instrument
WHERE (UPPER(symbol) = ? OR UPPER(SUBSTRING_INDEX(symbol, '.', 1)) = ?)
  AND UPPER(market) = ?
LIMIT 1`, symU, codeU, mktU).Scan(&name)
	return strings.TrimSpace(name.String)
}

func uniqueUpperCodes(targets []Target) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(targets)*2)
	add := func(s string) {
		s = strings.ToUpper(strings.TrimSpace(s))
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, t := range targets {
		code, mkt := tradeexec.ParseSymbolMarket(t.Symbol, t.Market)
		add(code)
		add(t.Symbol)
		if code != "" && mkt != "" {
			add(tradeexec.ToLongbridgeSymbol(code, mkt))
		}
	}
	return out
}

// LoadSymbolIndustries resolves each symbol's industry/sector in priority order:
// market_symbol_industry -> latest market_heat_snapshot -> research_company_rating.
func (r *Repo) LoadSymbolIndustries(ctx context.Context, targets []Target) map[string]string {
	out := map[string]string{}
	if r == nil || r.DB == nil || len(targets) == 0 {
		return out
	}
	syms := uniqueUpperCodes(targets)
	if len(syms) == 0 {
		return out
	}
	ph := strings.Repeat("?,", len(syms))
	ph = ph[:len(ph)-1]
	args := make([]interface{}, 0, len(syms)*2)
	for _, s := range syms {
		args = append(args, s)
	}
	for _, s := range syms {
		args = append(args, s)
	}

	assign := func(sym, mkt, ind string) {
		ind = strings.TrimSpace(ind)
		if ind == "" {
			return
		}
		code, parsedMkt := tradeexec.ParseSymbolMarket(sym, mkt)
		codeU := strings.ToUpper(strings.TrimSpace(code))
		mktU := strings.ToUpper(strings.TrimSpace(parsedMkt))
		if codeU == "" {
			codeU = strings.ToUpper(strings.TrimSpace(sym))
		}
		key := codeU + "|" + mktU
		if _, exists := out[key]; !exists {
			out[key] = ind
		}
	}

	// 1. market_symbol_industry
	if rows, err := r.DB.QueryContext(ctx, `
SELECT UPPER(symbol), UPPER(IFNULL(market,'')),
       COALESCE(NULLIF(TRIM(industry),''), NULLIF(TRIM(sub_industry),''))
FROM market_symbol_industry
WHERE (UPPER(symbol) IN (`+ph+`) OR UPPER(SUBSTRING_INDEX(symbol,'.',1)) IN (`+ph+`))
  AND COALESCE(NULLIF(TRIM(industry),''), NULLIF(TRIM(sub_industry),'')) IS NOT NULL`, args...); err == nil {
		for rows.Next() {
			var sym, mkt string
			var ind sql.NullString
			if rows.Scan(&sym, &mkt, &ind) == nil {
				assign(sym, mkt, ind.String)
			}
		}
		_ = rows.Close()
	}

	// 2. latest market_heat_snapshot per market
	if rows, err := r.DB.QueryContext(ctx, `
SELECT UPPER(s.symbol), UPPER(IFNULL(s.market,'')), TRIM(s.industry)
FROM market_heat_snapshot s
JOIN (SELECT market, MAX(snap_time) AS snap_time FROM market_heat_snapshot GROUP BY market) m
  ON s.market = m.market AND s.snap_time = m.snap_time
WHERE (UPPER(s.symbol) IN (`+ph+`) OR UPPER(SUBSTRING_INDEX(s.symbol,'.',1)) IN (`+ph+`))
  AND TRIM(IFNULL(s.industry,'')) <> ''`, args...); err == nil {
		for rows.Next() {
			var sym, mkt, ind string
			if rows.Scan(&sym, &mkt, &ind) == nil {
				assign(sym, mkt, ind)
			}
		}
		_ = rows.Close()
	}

	// 3. US fallback from research_company_rating
	if rows, err := r.DB.QueryContext(ctx, `
SELECT UPPER(symbol),
       COALESCE(NULLIF(TRIM(sector),''), NULLIF(TRIM(sub_industry),''))
FROM research_company_rating
WHERE UPPER(symbol) IN (`+ph+`)
  AND COALESCE(NULLIF(TRIM(sector),''), NULLIF(TRIM(sub_industry),'')) IS NOT NULL`, args[:len(syms)]...); err == nil {
		for rows.Next() {
			var sym string
			var ind sql.NullString
			if rows.Scan(&sym, &ind) == nil {
				assign(sym, "US", ind.String)
			}
		}
		_ = rows.Close()
	}
	return out
}

// LoadSymbolSentimentSignals loads 3-day algo_symbol_sentiment and 2-day algo_news_event for held positions.
func (r *Repo) LoadSymbolSentimentSignals(ctx context.Context, targets []Target) map[string]SymbolSentimentInfo {
	out, _ := r.LoadSymbolSentimentSignalsWithErr(ctx, targets)
	return out
}

// LoadSymbolSentimentSignalsWithErr reports database failures while tolerating optional tables
// that have not been created in older deployments.
func (r *Repo) LoadSymbolSentimentSignalsWithErr(ctx context.Context, targets []Target) (map[string]SymbolSentimentInfo, error) {
	out := map[string]SymbolSentimentInfo{}
	if r == nil || r.DB == nil || len(targets) == 0 {
		return out, nil
	}
	syms := uniqueUpperCodes(targets)
	if len(syms) == 0 {
		return out, nil
	}
	ph := strings.Repeat("?,", len(syms))
	ph = ph[:len(ph)-1]
	args := make([]interface{}, 0, len(syms)*2)
	for _, s := range syms {
		args = append(args, s)
	}
	for _, s := range syms {
		args = append(args, s)
	}

	rows, err := r.DB.QueryContext(ctx, `
SELECT UPPER(symbol), UPPER(IFNULL(market,'')), score, IFNULL(news_count,0), IFNULL(last_title,'')
FROM algo_symbol_sentiment
WHERE as_of >= DATE_SUB(DATE(UTC_TIMESTAMP()), INTERVAL 3 DAY)
  AND (UPPER(symbol) IN (`+ph+`) OR UPPER(SUBSTRING_INDEX(symbol,'.',1)) IN (`+ph+`))
ORDER BY as_of DESC`, args...)
	if err != nil && !isMissingOptionalSentimentTable(err) {
		return nil, err
	}
	if err == nil {
		for rows.Next() {
			var sym, mkt, title string
			var score float64
			var cnt int
			if scanErr := rows.Scan(&sym, &mkt, &score, &cnt, &title); scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			code, parsedMkt := tradeexec.ParseSymbolMarket(sym, mkt)
			key := strings.ToUpper(code) + "|" + strings.ToUpper(parsedMkt)
			cur := out[key]
			if !cur.HasScore {
				cur.HasScore = true
				cur.Score = score
				cur.NewsCount = cnt
				cur.LastTitle = strings.TrimSpace(title)
				out[key] = cur
			}
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			_ = rows.Close()
			return nil, rowsErr
		}
		_ = rows.Close()
	}

	rows, err = r.DB.QueryContext(ctx, `
SELECT UPPER(symbol), UPPER(IFNULL(market,'')), ratio, IFNULL(news_count,0), IFNULL(sample_title,'')
FROM algo_news_event
WHERE day >= DATE_SUB(DATE(UTC_TIMESTAMP()), INTERVAL 2 DAY)
  AND (UPPER(symbol) IN (`+ph+`) OR UPPER(SUBSTRING_INDEX(symbol,'.',1)) IN (`+ph+`))
ORDER BY day DESC, ratio DESC`, args...)
	if err != nil && !isMissingOptionalSentimentTable(err) {
		return nil, err
	}
	if err == nil {
		for rows.Next() {
			var sym, mkt, title string
			var ratio float64
			var cnt int
			if scanErr := rows.Scan(&sym, &mkt, &ratio, &cnt, &title); scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			code, parsedMkt := tradeexec.ParseSymbolMarket(sym, mkt)
			key := strings.ToUpper(code) + "|" + strings.ToUpper(parsedMkt)
			cur := out[key]
			if !cur.HasEvent {
				cur.HasEvent = true
				cur.EventRatio = ratio
				cur.EventCount = cnt
				cur.EventTitle = strings.TrimSpace(title)
				out[key] = cur
			}
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			_ = rows.Close()
			return nil, rowsErr
		}
		_ = rows.Close()
	}
	return out, nil
}

func isMissingOptionalSentimentTable(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "1146") || strings.Contains(msg, "doesn't exist") || strings.Contains(msg, "no such table")
}

func (r *Repo) CheckSentimentGuard(ctx context.Context, userID int, symbol, market string) (bool, string) {
	if r == nil {
		return true, "舆情熔断校验异常(仓储未初始化，Fail-Closed)，已阻断买入"
	}
	return CheckSentimentGuardWithDB(ctx, r.DB, userID, symbol, market)
}

// CheckSentimentGuardWithDB blocks BUY orders when an enabled sentiment_guard rule exists
// and either a 24h high-risk event or negative 72h algo_symbol_sentiment score <= -threshold
// is found. Only sql.ErrNoRows (missing sentiment rows for cold/unmentioned symbols) allows
// trading; any non-ErrNoRows DB failure fails closed and blocks BUY orders (D1-09).
func CheckSentimentGuardWithDB(ctx context.Context, db *sql.DB, userID int, symbol, market string) (bool, string) {
	if strings.TrimSpace(symbol) == "" {
		return false, ""
	}
	if db == nil {
		return true, "舆情熔断校验异常(数据库未初始化，Fail-Closed)，已阻断买入"
	}
	code, mkt := tradeexec.ParseSymbolMarket(symbol, market)
	symU := strings.ToUpper(strings.TrimSpace(symbol))
	codeU := strings.ToUpper(strings.TrimSpace(code))
	lbU := strings.ToUpper(strings.TrimSpace(tradeexec.ToLongbridgeSymbol(code, mkt)))
	if codeU == "" {
		codeU = symU
	}
	if lbU == "" {
		lbU = symU
	}

	rows, err := db.QueryContext(ctx, `
SELECT rule_name, IFNULL(symbol,''), threshold
FROM plat_risk_rule
WHERE LOWER(TRIM(rule_type)) IN ('sentiment', 'sentiment_guard', 'negative_sentiment')
  AND enabled = '1' AND threshold > 0
  AND (user_id = 0 OR user_id = ?)`, userID)
	if err != nil {
		return true, "舆情熔断规则查询异常(Fail-Closed)，已阻断买入"
	}
	defer rows.Close()

	minThr := 0.0
	minName := ""
	for rows.Next() {
		var rName, rSym string
		var thr float64
		if scanErr := rows.Scan(&rName, &rSym, &thr); scanErr != nil {
			return true, "舆情熔断规则读取异常(Fail-Closed)，已阻断买入"
		}
		if thr <= 0 {
			continue
		}
		rSymU := strings.ToUpper(strings.TrimSpace(rSym))
		if rSymU != "" && rSymU != symU && rSymU != codeU && rSymU != lbU {
			continue
		}
		if minThr == 0 || thr < minThr {
			minThr = thr
			minName = strings.TrimSpace(rName)
			if minName == "" {
				minName = "舆情熔断"
			}
		}
	}
	if rErr := rows.Err(); rErr != nil {
		return true, "舆情熔断规则遍历异常(Fail-Closed)，已阻断买入"
	}
	_ = rows.Close()
	if minThr <= 0 {
		return false, ""
	}

	hrCands := sentimentGuardCandidates(symbol, mkt)
	hrPH := strings.TrimSuffix(strings.Repeat("?,", len(hrCands)), ",")
	hrArgs := make([]interface{}, 0, len(hrCands)+2)
	hrArgs = append(hrArgs, mkt, mkt)
	for _, c := range hrCands {
		hrArgs = append(hrArgs, c)
	}

	var evType, evSummary string
	var evSent, evSurp float64
	highQ := `SELECT IFNULL(event_type,''), IFNULL(summary,''), IFNULL(sentiment,0), IFNULL(surprise,0) FROM sentiment_entity_impact WHERE high_risk=1 AND COALESCE(revoked,0)=0 AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR) AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?)) AND UPPER(symbol) IN (` + hrPH + `) ORDER BY event_time DESC, ABS(surprise) DESC LIMIT 1`
	hErr := db.QueryRowContext(ctx, highQ, hrArgs...).Scan(&evType, &evSummary, &evSent, &evSurp)
	if isUnknownSentimentColumn(hErr) {
		msg := strings.ToLower(hErr.Error())
		if strings.Contains(msg, "revoked") {
			highQ = strings.Replace(highQ, " AND COALESCE(revoked,0)=0", "", 1)
		}
		if strings.Contains(msg, "market") {
			highQ = strings.Replace(highQ, " AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?))", "", 1)
			hrArgs = hrArgs[2:]
		}
		hErr = db.QueryRowContext(ctx, highQ, hrArgs...).Scan(&evType, &evSummary, &evSent, &evSurp)
		if isUnknownSentimentColumn(hErr) {
			highQ = `SELECT IFNULL(event_type,''), IFNULL(summary,''), IFNULL(sentiment,0), IFNULL(surprise,0) FROM sentiment_entity_impact WHERE high_risk=1 AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR) AND UPPER(symbol) IN (` + hrPH + `) ORDER BY event_time DESC LIMIT 1`
			hErr = db.QueryRowContext(ctx, highQ, hrArgs[len(hrArgs)-len(hrCands):]...).Scan(&evType, &evSummary, &evSent, &evSurp)
		}
	}
	if hErr == nil {
		sumRunes := []rune(strings.TrimSpace(evSummary))
		if len(sumRunes) > 60 {
			evSummary = string(sumRunes[:60]) + "…"
		} else {
			evSummary = string(sumRunes)
		}
		if evSummary == "" {
			evSummary = "突发高危负面事件"
		}
		return true, fmt.Sprintf("[高危事件直通熔断(%s)] 近24h突发 %s（情感 %.2f / 预期差 %+.2f）：%s", minName, evType, evSent, evSurp, evSummary)
	}
	if !errors.Is(hErr, sql.ErrNoRows) {
		return true, fmt.Sprintf("舆情熔断高危事件校验异常(%s，Fail-Closed)，已阻断买入", minName)
	}

	var score float64
	var cnt int
	var lastTitle string
	marketArgs := []interface{}{mkt, mkt, symU, codeU, lbU}
	q := `SELECT score, IFNULL(news_count,0), IFNULL(last_title,'') FROM algo_symbol_sentiment WHERE as_of >= DATE_SUB(DATE(UTC_TIMESTAMP()), INTERVAL 3 DAY) AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?)) AND (UPPER(symbol) = ? OR UPPER(symbol) = ? OR UPPER(symbol) = ?) ORDER BY as_of DESC LIMIT 1`
	qerr := db.QueryRowContext(ctx, q, marketArgs...).Scan(&score, &cnt, &lastTitle)
	if isUnknownSentimentColumn(qerr) {
		q = strings.Replace(q, "AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?)) ", "", 1)
		qerr = db.QueryRowContext(ctx, q, symU, codeU, lbU).Scan(&score, &cnt, &lastTitle)
	}
	if qerr != nil {
		if errors.Is(qerr, sql.ErrNoRows) {
			return false, ""
		}
		return true, fmt.Sprintf("舆情熔断情绪分校验异常(%s，Fail-Closed)，已阻断买入", minName)
	}
	if score <= -minThr {
		titleRunes := []rune(strings.TrimSpace(lastTitle))
		if len(titleRunes) > 60 {
			lastTitle = string(titleRunes[:60]) + "…"
		} else {
			lastTitle = string(titleRunes)
		}
		return true, fmt.Sprintf("触发负面舆情熔断(%s)：近72h舆情分 %.1f <= -%.1f（%d条，最新：%s）", minName, score, minThr, cnt, lastTitle)
	}
	return false, ""
}

func sentimentGuardCandidates(symbol, market string) []string {
	code, _ := tradeexec.ParseSymbolMarket(symbol, market)
	base := []string{strings.ToUpper(strings.TrimSpace(symbol)), strings.ToUpper(strings.TrimSpace(code)), strings.ToUpper(strings.TrimSpace(tradeexec.ToLongbridgeSymbol(code, market)))}
	seen := map[string]bool{}
	out := []string{}
	add := func(v string) {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, v := range base {
		add(v)
	}
	if market == "HK" {
		v := strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(code)), ".HK")
		for i := 0; i < len(v); i++ {
			if v[i] < '0' || v[i] > '9' {
				return out
			}
		}
		n := strings.TrimLeft(v, "0")
		if n == "" {
			n = "0"
		}
		h4 := n
		for len(h4) < 4 {
			h4 = "0" + h4
		}
		h5 := n
		for len(h5) < 5 {
			h5 = "0" + h5
		}
		for _, x := range []string{n, h4, h5, h4 + ".HK", h5 + ".HK"} {
			add(x)
		}
	}
	return out
}

func isUnknownSentimentColumn(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown column") || strings.Contains(msg, "1054")
}
