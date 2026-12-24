package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type Repo struct {
	DB   *sql.DB
	mock repoStore
}

type repoStore interface {
	ListConfiguredUserIDs(ctx context.Context) ([]int, error)
	DistinctWatchlistUsers(ctx context.Context) ([]int, error)
	LoadCreds(ctx context.Context, userID int, credentialKey, jwtSecret, appEnv string) (tradeexec.Creds, error)
	LoadSettings(ctx context.Context, userID int) tradeexec.UserSettings
	BoundProfile(ctx context.Context, userID int, override string) string
	EnabledWatchlist(ctx context.Context, userID int) ([]Target, error)
	HeatUniverse(ctx context.Context) ([]Target, error)
	TodayStats(ctx context.Context, userID int, fxOpt ...tradeexec.FxRates) (int, float64, error)
	TodayBought(ctx context.Context, userID int) (map[string]struct{}, error)
	InsertDecision(ctx context.Context, d DecisionRow) error
	InsertRiskEvent(ctx context.Context, userID int, level, title, content, symbol, review, handled string) error
	HasPendingRisk(ctx context.Context, userID int, symbol string) (bool, error)
	InsertRunLog(ctx context.Context, row RunLog) error
	InsertReadmodel(ctx context.Context, kind string, payload interface{}) error
	ListQueuedItems(ctx context.Context) ([]DailyItem, error)
	ClaimDailyItem(ctx context.Context, itemID int64) (bool, error)
	UpdateDailyItem(ctx context.Context, it DailyItem) error
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}

type sqlQuerier interface {
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
}

func (r *Repo) ListConfiguredUserIDs(ctx context.Context) ([]int, error) {
	if r != nil && r.mock != nil {
		return r.mock.ListConfiguredUserIDs(ctx)
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT user_id FROM quant_longbridge_config
WHERE app_key IS NOT NULL AND app_key <> ''
  AND access_token IS NOT NULL AND access_token <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *Repo) DistinctWatchlistUsers(ctx context.Context) ([]int, error) {
	if r != nil && r.mock != nil {
		return r.mock.DistinctWatchlistUsers(ctx)
	}
	rows, err := r.DB.QueryContext(ctx, `SELECT DISTINCT user_id FROM market_watchlist WHERE enabled = '1'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id > 0 {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func (r *Repo) LoadCreds(ctx context.Context, userID int, credentialKey, jwtSecret, appEnv string) (tradeexec.Creds, error) {
	if r != nil && r.mock != nil {
		return r.mock.LoadCreds(ctx, userID, credentialKey, jwtSecret, appEnv)
	}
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
	return tradeexec.Creds{
		UserID:      userID,
		AppKey:      strings.TrimSpace(appKey.String),
		AppSecret:   tradeexec.DecryptOrRaw(secret.String, credentialKey, jwtSecret, appEnv),
		AccessToken: tradeexec.DecryptOrRaw(token.String, credentialKey, jwtSecret, appEnv),
		Region:      strings.TrimSpace(region.String),
		Source:      "db",
	}, nil
}

func (r *Repo) LoadSettings(ctx context.Context, userID int) tradeexec.UserSettings {
	if r != nil && r.mock != nil {
		return r.mock.LoadSettings(ctx, userID)
	}
	s := tradeexec.UserSettings{
		UserID:               userID,
		DailyBuyRatio:        tradeexec.ClampDailyBuyRatio(tradeexec.DailyBuyPositionRatio),
		MaxSymbolPositionPct: tradeexec.DefaultMaxSymbolPositionPct,
	}
	if r == nil || r.DB == nil {
		return s
	}
	var appKey, token, enabled sql.NullString
	var ratio, pct sql.NullFloat64
	err := r.DB.QueryRowContext(ctx, `
SELECT app_key, access_token, auto_trade_enabled, daily_buy_ratio, max_symbol_position_pct
FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(&appKey, &token, &enabled, &ratio, &pct)
	if err != nil {
		return s
	}
	s.HasKeys = strings.TrimSpace(appKey.String) != "" && strings.TrimSpace(token.String) != ""
	s.AutoTradeEnabled = s.HasKeys && strings.TrimSpace(enabled.String) == "1"
	if ratio.Valid {
		s.DailyBuyRatio = tradeexec.ClampDailyBuyRatio(ratio.Float64)
	}
	if pct.Valid {
		s.MaxSymbolPositionPct = tradeexec.ClampMaxSymbolPositionPct(pct.Float64)
	}
	return s
}

func (r *Repo) BoundProfile(ctx context.Context, userID int, override string) string {
	if r != nil && r.mock != nil {
		return r.mock.BoundProfile(ctx, userID, override)
	}
	raw := strings.ToLower(strings.TrimSpace(override))
	if raw == "conservative" || raw == "balanced" || raw == "aggressive" {
		return raw
	}
	if r == nil || r.DB == nil {
		return "balanced"
	}
	var code sql.NullString
	_ = r.DB.QueryRowContext(ctx, `SELECT profile_code FROM plat_user_strategy_bind WHERE user_id = ?`, userID).Scan(&code)
	out := strings.ToLower(strings.TrimSpace(code.String))
	if out == "conservative" || out == "balanced" || out == "aggressive" {
		return out
	}
	return "balanced"
}

func (r *Repo) EnabledWatchlist(ctx context.Context, userID int) ([]Target, error) {
	if r != nil && r.mock != nil {
		return r.mock.EnabledWatchlist(ctx, userID)
	}
	if r == nil || r.DB == nil {
		return nil, nil
	}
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
	if r != nil && r.mock != nil {
		return r.mock.HeatUniverse(ctx)
	}
	if r == nil || r.DB == nil {
		return nil, nil
	}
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
		_ = rows.Close()
	}
	return out, nil
}

// TodayStats counts today's executed/submitted BUY orders and normalizes notionals into USD.
func (r *Repo) TodayStats(ctx context.Context, userID int, fxOpt ...tradeexec.FxRates) (int, float64, error) {
	if r != nil && r.mock != nil {
		return r.mock.TodayStats(ctx, userID, fxOpt...)
	}
	if r == nil || r.DB == nil {
		return 0, 0, nil
	}
	return todayStatsWithQuerier(ctx, r.DB, userID, fxOpt...)
}

func todayStatsWithQuerier(ctx context.Context, q sqlQuerier, userID int, fxOpt ...tradeexec.FxRates) (int, float64, error) {
	fx := tradeexec.NewFxRates()
	if len(fxOpt) > 0 && fxOpt[0].USDHKD > 0 && fxOpt[0].USDCNY > 0 {
		fx = fxOpt[0]
	}
	minStart, usStart, hkStart, cnStart := tradeexec.TodayDecisionWindowUTCArgs()
	rows, err := q.QueryContext(ctx, `
SELECT IFNULL(market,'US'), IFNULL(symbol,''), IFNULL(quantity,0), IFNULL(price,0)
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
	count := 0
	notionalUSD := 0.0
	for rows.Next() {
		var mkt, sym string
		var qty, price float64
		if err := rows.Scan(&mkt, &sym, &qty, &price); err != nil {
			return 0, 0, err
		}
		count++
		if strings.TrimSpace(mkt) == "" {
			_, mkt = tradeexec.ParseSymbolMarket(sym, "US")
		}
		notionalUSD += fx.OrderNotionalUSD(qty, price, mkt)
	}
	return count, math.Round(notionalUSD*100) / 100, rows.Err()
}

type localBuyRecordsHook interface {
	TodayLocalBuyRecords(ctx context.Context, userID int) ([]tradeexec.LocalBuyRecord, error)
}

type haltDBHook interface {
	HaltDBReader() sharedhalt.DBReadFunc
}

func (r *Repo) localBuyHook() localBuyRecordsHook {
	if r != nil && r.mock != nil {
		if h, ok := r.mock.(localBuyRecordsHook); ok {
			return h
		}
	}
	return nil
}

func (r *Repo) hasLocalBuyRecordsSource() bool {
	return r != nil && (r.DB != nil || r.localBuyHook() != nil)
}

func (r *Repo) haltDBReader() sharedhalt.DBReadFunc {
	if r == nil {
		return nil
	}
	if r.mock != nil {
		if h, ok := r.mock.(haltDBHook); ok {
			return h.HaltDBReader()
		}
		return nil
	}
	return NewDBHaltReader(r.DB)
}

// TodayLocalBuyRecords loads same-day active/executed BUY records across
// plat_auto_trade_decision, quant_daily_list_item, and trade_order_intent
// so MergeTodayBuyExposure can deduplicate against broker TodayOrders.
func (r *Repo) TodayLocalBuyRecords(ctx context.Context, userID int) ([]tradeexec.LocalBuyRecord, error) {
	if h := r.localBuyHook(); h != nil {
		return h.TodayLocalBuyRecords(ctx, userID)
	}
	if r == nil || r.DB == nil {
		return nil, nil
	}
	minStart, usStart, hkStart, cnStart := tradeexec.TodayDecisionWindowUTCArgs()
	var out []tradeexec.LocalBuyRecord

	// 1. Auto-trade & stop-loss decisions
	decRows, err := r.DB.QueryContext(ctx, `
SELECT IFNULL(order_id,''), IFNULL(error,''), IFNULL(symbol,''), IFNULL(market,'US'),
       IFNULL(side,'BUY'), IFNULL(status,''), IFNULL(quantity,0), IFNULL(price,0)
FROM plat_auto_trade_decision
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
	for decRows.Next() {
		var oid, errText, sym, mkt, side, status string
		var qty, price float64
		if err := decRows.Scan(&oid, &errText, &sym, &mkt, &side, &status, &qty, &price); err != nil {
			_ = decRows.Close()
			return nil, err
		}
		out = append(out, tradeexec.LocalBuyRecord{
			Source:        "decision",
			OrderID:       strings.TrimSpace(oid),
			ClientOrderID: extractCIDFromText(errText),
			Symbol:        sym,
			Market:        mkt,
			Side:          side,
			Status:        status,
			Quantity:      qty,
			Price:         price,
		})
	}
	if err := decRows.Err(); err != nil {
		_ = decRows.Close()
		return nil, err
	}
	_ = decRows.Close()

	// 2. Daily-list open orders
	dlRows, err := r.DB.QueryContext(ctx, `
SELECT IFNULL(order_id,''), IFNULL(error,''), IFNULL(symbol,''), IFNULL(market,'US'),
       IFNULL(side,'BUY'), IFNULL(status,''), IFNULL(quantity,0), IFNULL(price,0)
FROM quant_daily_list_item
WHERE user_id = ? AND COALESCE(update_time, create_time) >= ?
  AND UPPER(IFNULL(side,'BUY')) = 'BUY' AND status IN ('submitting','submitted','filled','unknown')
  AND (
    (UPPER(IFNULL(market,'US')) = 'US' AND COALESCE(update_time, create_time) >= ?)
    OR (UPPER(IFNULL(market,'')) = 'HK' AND COALESCE(update_time, create_time) >= ?)
    OR (UPPER(IFNULL(market,'')) NOT IN ('US','HK') AND COALESCE(update_time, create_time) >= ?)
  )`, userID, minStart, usStart, hkStart, cnStart)
	if err != nil {
		return nil, err
	}
	for dlRows.Next() {
		var oid, errText, sym, mkt, side, status string
		var qty, price float64
		if err := dlRows.Scan(&oid, &errText, &sym, &mkt, &side, &status, &qty, &price); err != nil {
			_ = dlRows.Close()
			return nil, err
		}
		out = append(out, tradeexec.LocalBuyRecord{
			Source:        "daily_list",
			OrderID:       strings.TrimSpace(oid),
			ClientOrderID: extractCIDFromText(errText),
			Symbol:        sym,
			Market:        mkt,
			Side:          side,
			Status:        status,
			Quantity:      qty,
			Price:         price,
		})
	}
	if err := dlRows.Err(); err != nil {
		_ = dlRows.Close()
		return nil, err
	}
	_ = dlRows.Close()

	// 3. Manual trade order intents
	intRows, err := r.DB.QueryContext(ctx, `
SELECT IFNULL(broker_order_id,''), IFNULL(client_order_id,''), IFNULL(symbol,''), IFNULL(market,'US'),
       IFNULL(side,'BUY'), IFNULL(status,''), IFNULL(quantity,0), IFNULL(price,0)
FROM trade_order_intent
WHERE user_id = ? AND create_time >= ?
  AND UPPER(side) = 'BUY' AND status IN ('pending','submitted','confirmed','filled','unknown')
  AND (
    (UPPER(IFNULL(market,'US')) = 'US' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) = 'HK' AND create_time >= ?)
    OR (UPPER(IFNULL(market,'')) NOT IN ('US','HK') AND create_time >= ?)
  )`, userID, minStart, usStart, hkStart, cnStart)
	if err != nil {
		return nil, err
	}
	for intRows.Next() {
		var oid, cid, sym, mkt, side, status string
		var qty, price float64
		if err := intRows.Scan(&oid, &cid, &sym, &mkt, &side, &status, &qty, &price); err != nil {
			_ = intRows.Close()
			return nil, err
		}
		out = append(out, tradeexec.LocalBuyRecord{
			Source:        "manual_intent",
			OrderID:       strings.TrimSpace(oid),
			ClientOrderID: strings.TrimSpace(cid),
			Symbol:        sym,
			Market:        mkt,
			Side:          side,
			Status:        status,
			Quantity:      qty,
			Price:         price,
		})
	}
	if err := intRows.Err(); err != nil {
		_ = intRows.Close()
		return nil, err
	}
	_ = intRows.Close()

	return out, nil
}

func (r *Repo) TodayBought(ctx context.Context, userID int) (map[string]struct{}, error) {
	if r != nil && r.mock != nil {
		return r.mock.TodayBought(ctx, userID)
	}
	if r == nil || r.DB == nil {
		return map[string]struct{}{}, nil
	}
	minStart, usStart, hkStart, cnStart := tradeexec.TodayDecisionWindowUTCArgs()
	rows, err := r.DB.QueryContext(ctx, `
SELECT symbol, IFNULL(market,'US') FROM plat_auto_trade_decision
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
		var raw, mkt string
		if err := rows.Scan(&raw, &mkt); err != nil {
			return nil, err
		}
		if canonical := tradeexec.CanonicalMarketSymbol(raw, mkt); canonical != "" {
			out[canonical] = struct{}{}
		}
	}
	return out, rows.Err()
}

func (r *Repo) InsertDecision(ctx context.Context, d DecisionRow) error {
	if r != nil && r.mock != nil {
		return r.mock.InsertDecision(ctx, d)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_auto_trade_decision
(cycle_id, user_id, symbol, market, side, quantity, price, confidence, status, reason, source, order_id, error, create_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP())`,
		d.CycleID, d.UserID, d.Symbol, d.Market, d.Side, d.Quantity, nullFloat(d.Price),
		nullInt(d.Confidence), d.Status, nullStr(d.Reason), d.Source, nullStr(d.OrderID), nullStr(d.Error))
	return err
}

// InsertPendingDecision 在下单前先写入 status=pending 的决策（T4），返回 decision_id。
// pending / unknown 会被 TodayStats、TodayBought 计入（宁可少买），写入失败时调用方必须放弃下单。
// mock / 无 DB 模式返回 0，此时 FinalizeDecision 退化为 InsertDecision。
func (r *Repo) InsertPendingDecision(ctx context.Context, d DecisionRow) (int64, error) {
	if r != nil && r.mock != nil {
		if hook, ok := r.mock.(interface {
			InsertPendingDecision(context.Context, DecisionRow) (int64, error)
		}); ok {
			return hook.InsertPendingDecision(ctx, d)
		}
		return 0, nil
	}
	if r == nil || r.DB == nil {
		return 0, nil
	}
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_auto_trade_decision
(cycle_id, user_id, symbol, market, side, quantity, price, confidence, status, reason, source, order_id, error, create_time)
VALUES (?,?,?,?,?,?,?,?,'pending',?,?,?,?,UTC_TIMESTAMP())`,
		d.CycleID, d.UserID, d.Symbol, d.Market, d.Side, d.Quantity, nullFloat(d.Price),
		nullInt(d.Confidence), nullStr(d.Reason), d.Source, nullStr(d.OrderID), nullStr(d.Error))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinalizeDecision 用下单结果更新 InsertPendingDecision 写入的决策（T3/T4）。
func (r *Repo) FinalizeDecision(ctx context.Context, decisionID int64, d DecisionRow) error {
	if decisionID <= 0 {
		return r.InsertDecision(ctx, d)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
UPDATE plat_auto_trade_decision
SET status=?, quantity=?, price=?, order_id=?, error=?
WHERE decision_id=? AND user_id=?`,
		d.Status, d.Quantity, nullFloat(d.Price), nullStr(d.OrderID), nullStr(d.Error), decisionID, d.UserID)
	return err
}

func (r *Repo) InsertRiskEvent(ctx context.Context, userID int, level, title, content, symbol, review, handled string) error {
	if r != nil && r.mock != nil {
		return r.mock.InsertRiskEvent(ctx, userID, level, title, content, symbol, review, handled)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_risk_event
(user_id, event_level, title, content, symbol, handled, review_status, create_time)
VALUES (?,?,?,?,?,?,?,UTC_TIMESTAMP())`, userID, level, title, content, symbol, handled, review)
	return err
}

func (r *Repo) HasPendingRisk(ctx context.Context, userID int, symbol string) (bool, error) {
	if r != nil && r.mock != nil {
		return r.mock.HasPendingRisk(ctx, userID, symbol)
	}
	if r == nil || r.DB == nil {
		return false, nil
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT symbol, review_status FROM plat_risk_event
WHERE user_id = ? ORDER BY create_time DESC LIMIT 80`, userID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var sym, status string
		if err := rows.Scan(&sym, &status); err != nil {
			return false, err
		}
		if sym == symbol && (status == "pending_review" || status == "need_review" || status == "overdue") {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (r *Repo) InsertRunLog(ctx context.Context, row RunLog) error {
	if r != nil && r.mock != nil {
		return r.mock.InsertRunLog(ctx, row)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_ai_trade_run_log
(cycle_id, user_id, source, strategy_profile, target_count, evaluated_count, opportunity_count,
 submitted_orders_count, status, guardrail_snapshot, candidates_snapshot, opportunities_snapshot,
 skipped_reasons, message, started_at, finished_at, create_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP())`,
		row.CycleID, row.UserID, row.Source, row.Profile, row.TargetCount, row.EvaluatedCount,
		row.OpportunityCount, row.Submitted, row.Status, row.GuardrailJSON, row.CandidatesJSON,
		row.OpportunitiesJSON, row.SkippedJSON, row.Message, row.Started.UTC(), row.Finished.UTC())
	return err
}

func (r *Repo) InsertReadmodel(ctx context.Context, kind string, payload interface{}) error {
	if r != nil && r.mock != nil {
		return r.mock.InsertReadmodel(ctx, kind, payload)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = r.DB.ExecContext(ctx, `
INSERT INTO quant_readmodel_snapshot (snapshot_type, payload_json, create_time)
VALUES (?, ?, UTC_TIMESTAMP())`, kind, string(raw))
	return err
}

func (r *Repo) ListQueuedItems(ctx context.Context) ([]DailyItem, error) {
	if r != nil && r.mock != nil {
		return r.mock.ListQueuedItems(ctx)
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT item_id, list_id, user_id, trade_date, symbol, IFNULL(market,'US'), IFNULL(status,''),
       IFNULL(side,'BUY'), IFNULL(quantity,0), IFNULL(price,0), IFNULL(order_id,''), IFNULL(error,'')
FROM quant_daily_list_item WHERE status = 'queued'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyItem
	for rows.Next() {
		var it DailyItem
		var tradeDate time.Time
		if err := rows.Scan(&it.ItemID, &it.ListID, &it.UserID, &tradeDate, &it.Symbol, &it.Market, &it.Status,
			&it.Side, &it.Quantity, &it.Price, &it.OrderID, &it.Error); err != nil {
			return nil, err
		}
		it.TradeDate = tradeDate.Format("2006-01-02")
		it.Market = strings.ToUpper(it.Market)
		out = append(out, it)
	}
	return out, rows.Err()
}

// ClaimDailyItem atomically transitions a daily list item from listed/queued to
// submitting so concurrent workers or retries cannot place duplicate orders.
func (r *Repo) ClaimDailyItem(ctx context.Context, itemID int64) (bool, error) {
	if r != nil && r.mock != nil {
		return r.mock.ClaimDailyItem(ctx, itemID)
	}
	if r == nil || r.DB == nil {
		return true, nil
	}
	return claimDailyItemExec(ctx, r.DB, itemID)
}

func claimDailyItemExec(ctx context.Context, exec sqlExecer, itemID int64) (bool, error) {
	res, err := exec.ExecContext(ctx, `
UPDATE quant_daily_list_item
SET status='submitting', update_time=UTC_TIMESTAMP()
WHERE item_id=? AND status IN ('listed','queued')`, itemID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func (r *Repo) UpdateDailyItem(ctx context.Context, it DailyItem) error {
	if r != nil && r.mock != nil {
		return r.mock.UpdateDailyItem(ctx, it)
	}
	if r == nil || r.DB == nil {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
UPDATE quant_daily_list_item
SET status=?, quantity=?, order_id=?, error=?, update_time=UTC_TIMESTAMP()
WHERE item_id=?`, it.Status, it.Quantity, nullStr(it.OrderID), nullStr(it.Error), it.ItemID)
	return err
}

func (r *Repo) UpsertDailyList(ctx context.Context, userID int, scanDate, tradeDate, profile, status, message string, itemCount int) (int64, error) {
	var listID sql.NullInt64
	_ = r.DB.QueryRowContext(ctx, `
SELECT list_id FROM quant_daily_list WHERE user_id = ? AND trade_date = ?`, userID, tradeDate).Scan(&listID)
	if listID.Valid {
		_, err := r.DB.ExecContext(ctx, `
UPDATE quant_daily_list SET scan_date=?, profile=?, status=?, item_count=?, message=?, update_time=UTC_TIMESTAMP()
WHERE list_id=?`, scanDate, profile, status, itemCount, message, listID.Int64)
		return listID.Int64, err
	}
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO quant_daily_list (user_id, scan_date, trade_date, profile, status, item_count, message, create_time, update_time)
VALUES (?,?,?,?,?,?,?,UTC_TIMESTAMP(),UTC_TIMESTAMP())`, userID, scanDate, tradeDate, profile, status, itemCount, message)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (r *Repo) ReplaceDailyItems(ctx context.Context, listID int64, items []DailyItem) error {
	if _, err := r.DB.ExecContext(ctx, `DELETE FROM quant_daily_list_item WHERE list_id = ?`, listID); err != nil {
		return err
	}
	for _, it := range items {
		if _, err := r.DB.ExecContext(ctx,
			"INSERT INTO quant_daily_list_item (list_id, user_id, trade_date, symbol, market, name, `signal`, score, confidence, reason, selected, auto_trade, status, side, quantity, price, create_time, update_time) VALUES (?,?,?,?,?,?,?,?,?,?, '0','0',?,?,?,?,UTC_TIMESTAMP(),UTC_TIMESTAMP())",
			listID, it.UserID, it.TradeDate, it.Symbol, it.Market, nullStr(it.Name), it.Signal,
			it.Score, it.Confidence, truncate(it.Reason, 500), it.Status, it.Side, it.Quantity, it.Price); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repo) LatestKlineClose(ctx context.Context, query func(ctx context.Context, market string, symbols []string) (map[string]float64, error), market, symbol string) (float64, error) {
	if query == nil {
		return 0, fmt.Errorf("no kline reader")
	}
	m, err := query(ctx, market, []string{symbol})
	if err != nil {
		return 0, err
	}
	return m[symbol], nil
}

type Target struct {
	Symbol string
	Market string
	Name   string
}

type DecisionRow struct {
	CycleID    string
	UserID     int
	Symbol     string
	Market     string
	Side       string
	Quantity   int
	Price      float64
	Confidence int
	Status     string
	Reason     string
	Source     string
	OrderID    string
	Error      string
}

type RunLog struct {
	CycleID           string
	UserID            int
	Source            string
	Profile           string
	TargetCount       int
	EvaluatedCount    int
	OpportunityCount  int
	Submitted         int
	Status            string
	GuardrailJSON     string
	CandidatesJSON    string
	OpportunitiesJSON string
	SkippedJSON       string
	Message           string
	Started           time.Time
	Finished          time.Time
}

type DailyItem struct {
	ItemID     int64
	ListID     int64
	UserID     int
	TradeDate  string
	Symbol     string
	Market     string
	Name       string
	Signal     string
	Score      float64
	Confidence int
	Reason     string
	Status     string
	Side       string
	Quantity   int
	Price      float64
	OrderID    string
	Error      string
}

func nullStr(s string) interface{} {
	if s == "" {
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

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

func mustJSON(v interface{}) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func riskSymbolCandidates(symbol, market string) []string {
	symU := strings.ToUpper(strings.TrimSpace(symbol))
	if symU == "" {
		return nil
	}
	code, mkt := tradeexec.ParseSymbolMarket(symbol, strings.ToUpper(strings.TrimSpace(market)))
	mkt = strings.ToUpper(strings.TrimSpace(mkt))
	codeU := strings.ToUpper(strings.TrimSpace(code))
	lbU := strings.ToUpper(strings.TrimSpace(tradeexec.ToLongbridgeSymbol(code, mkt)))
	seen := map[string]struct{}{}
	out := make([]string, 0, 8)
	add := func(s string) {
		s = strings.ToUpper(strings.TrimSpace(s))
		if s == "" {
			return
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	add(symU)
	add(codeU)
	add(lbU)
	bare := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(codeU, ".HK"), ".US"), ".SH"), ".SZ")
	add(bare)
	if mkt == "HK" && bare != "" {
		allDigits := true
		for i := 0; i < len(bare); i++ {
			if bare[i] < '0' || bare[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			trimmed := strings.TrimLeft(bare, "0")
			if trimmed == "" {
				trimmed = "0"
			}
			hk4 := trimmed
			for len(hk4) < 4 {
				hk4 = "0" + hk4
			}
			hk5 := trimmed
			for len(hk5) < 5 {
				hk5 = "0" + hk5
			}
			add(trimmed)
			add(hk4)
			add(hk4 + ".HK")
			add(hk5)
			add(hk5 + ".HK")
		}
	}
	return out
}

func containsFoldCandidate(cands []string, target string) bool {
	target = strings.ToUpper(strings.TrimSpace(target))
	for _, c := range cands {
		if c == target {
			return true
		}
	}
	return false
}

// CheckSentimentGuard checks enabled negative sentiment guard rules in plat_risk_rule
// against 72h algo_symbol_sentiment scores. Missing sentiment rows never block orders.
func (r *Repo) CheckSentimentGuard(ctx context.Context, userID int, symbol, market string) (bool, string) {
	if r != nil && r.mock != nil {
		if sg, ok := r.mock.(interface {
			CheckSentimentGuard(context.Context, int, string, string) (bool, string)
		}); ok {
			return sg.CheckSentimentGuard(ctx, userID, symbol, market)
		}
		return false, ""
	}
	if r == nil || r.DB == nil || strings.TrimSpace(symbol) == "" {
		return false, ""
	}
	cands := riskSymbolCandidates(symbol, market)
	if len(cands) == 0 {
		return false, ""
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT rule_name, IFNULL(symbol,''), threshold
FROM plat_risk_rule
WHERE LOWER(TRIM(rule_type)) IN ('sentiment', 'sentiment_guard', 'negative_sentiment')
  AND enabled = '1' AND threshold > 0
  AND (user_id = 0 OR user_id = ?)`, userID)
	if err != nil {
		return true, "舆情风控规则查询异常(Fail-Closed)，已阻断买入"
	}
	minThr := 0.0
	minName := ""
	for rows.Next() {
		var rName, rSym string
		var thr float64
		if rows.Scan(&rName, &rSym, &thr) != nil || thr <= 0 {
			continue
		}
		rSymU := strings.ToUpper(strings.TrimSpace(rSym))
		if rSymU != "" && !containsFoldCandidate(cands, rSymU) {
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
	rErr := rows.Err()
	_ = rows.Close()
	if rErr != nil {
		return true, "舆情风控规则读取异常(Fail-Closed)，已阻断买入"
	}
	if minThr <= 0 {
		return false, ""
	}

	placeholders := strings.Repeat("?,", len(cands))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]interface{}, len(cands))
	for i, c := range cands {
		args[i] = c
	}

	var evType, evSummary string
	var evSent, evSurp float64
	_, mkt := tradeexec.ParseSymbolMarket(symbol, strings.ToUpper(strings.TrimSpace(market)))
	mkt = strings.ToUpper(strings.TrimSpace(mkt))
	highRiskQ := `
SELECT IFNULL(event_type,''), IFNULL(summary,''), IFNULL(sentiment,0), IFNULL(surprise,0)
FROM sentiment_entity_impact
WHERE high_risk = 1 AND COALESCE(revoked, 0) = 0
  AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)
  AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?))
  AND UPPER(symbol) IN (` + placeholders + `)
ORDER BY event_time DESC, ABS(surprise) DESC LIMIT 1`
	highArgs := append([]interface{}{mkt, mkt}, args...)
	hErr := r.DB.QueryRowContext(ctx, highRiskQ, highArgs...).Scan(&evType, &evSummary, &evSent, &evSurp)
	if isUnknownSentimentColumn(hErr) {
		msg := strings.ToLower(hErr.Error())
		if strings.Contains(msg, "revoked") {
			highRiskQ = strings.Replace(highRiskQ, " AND COALESCE(revoked, 0) = 0", "", 1)
		}
		if strings.Contains(msg, "market") {
			highRiskQ = strings.Replace(highRiskQ, "  AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?))\n", "", 1)
			highArgs = args
		}
		hErr = r.DB.QueryRowContext(ctx, highRiskQ, highArgs...).Scan(&evType, &evSummary, &evSent, &evSurp)
		if isUnknownSentimentColumn(hErr) {
			highRiskQ = `SELECT IFNULL(event_type,''), IFNULL(summary,''), IFNULL(sentiment,0), IFNULL(surprise,0) FROM sentiment_entity_impact WHERE high_risk=1 AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR) AND UPPER(symbol) IN (` + placeholders + `) ORDER BY event_time DESC LIMIT 1`
			hErr = r.DB.QueryRowContext(ctx, highRiskQ, args...).Scan(&evType, &evSummary, &evSent, &evSurp)
		}
	}
	if hErr == nil {
		evSummary = truncate(strings.TrimSpace(evSummary), 60)
		if evSummary == "" {
			evSummary = "突发高危负面事件"
		}
		return true, fmt.Sprintf("[高危事件直通熔断(%s)] 近24h突发 %s（情感 %.2f / 预期差 %+.2f）：%s", minName, evType, evSent, evSurp, evSummary)
	}
	if !errors.Is(hErr, sql.ErrNoRows) {
		return true, "高危舆情事件查询异常(Fail-Closed)，已阻断买入"
	}

	var score float64
	var cnt int
	var lastTitle string
	q := `SELECT score, IFNULL(news_count,0), IFNULL(last_title,'') FROM algo_symbol_sentiment WHERE as_of >= DATE_SUB(CURDATE(), INTERVAL 3 DAY) AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?)) AND UPPER(symbol) IN (` + placeholders + `) ORDER BY as_of DESC LIMIT 1`
	qerr := r.DB.QueryRowContext(ctx, q, append([]interface{}{mkt, mkt}, args...)...).Scan(&score, &cnt, &lastTitle)
	if isUnknownSentimentColumn(qerr) {
		q = strings.Replace(q, "AND (? = '' OR UPPER(IFNULL(market,'')) IN ('', ?)) ", "", 1)
		qerr = r.DB.QueryRowContext(ctx, q, args...).Scan(&score, &cnt, &lastTitle)
	}
	if qerr != nil {
		if errors.Is(qerr, sql.ErrNoRows) {
			return false, ""
		}
		return true, "个股舆情评分查询异常(Fail-Closed)，已阻断买入"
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

// EffectiveStopLossPct resolves dynamic stop_loss threshold from plat_risk_rule
// (precedence: user+symbol > user+global > system+symbol > system+global), falling back to StopLossPct (-8%).
func (r *Repo) EffectiveStopLossPct(ctx context.Context, userID int, symbol, market string) float64 {
	if r != nil && r.mock != nil {
		if sl, ok := r.mock.(interface {
			EffectiveStopLossPct(context.Context, int, string, string) float64
		}); ok {
			return sl.EffectiveStopLossPct(ctx, userID, symbol, market)
		}
		return StopLossPct
	}
	if r == nil || r.DB == nil {
		return StopLossPct
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT IFNULL(user_id, 0), IFNULL(symbol,''), threshold
FROM plat_risk_rule
WHERE LOWER(TRIM(rule_type)) IN ('stop_loss', 'stoploss')
  AND enabled = '1' AND threshold > 0
  AND (user_id = 0 OR user_id = ?)`, userID)
	if err != nil {
		return StopLossPct
	}
	cands := riskSymbolCandidates(symbol, market)
	bestRank := 0
	bestThr := 0.0
	for rows.Next() {
		var uid int
		var rSym string
		var thr float64
		if rows.Scan(&uid, &rSym, &thr) != nil || thr <= 0 {
			continue
		}
		rSymU := strings.ToUpper(strings.TrimSpace(rSym))
		if rSymU != "" && !containsFoldCandidate(cands, rSymU) {
			continue
		}
		rank := 1
		switch {
		case uid > 0 && rSymU != "":
			rank = 4
		case uid > 0 && rSymU == "":
			rank = 3
		case uid == 0 && rSymU != "":
			rank = 2
		}
		if rank > bestRank || (rank == bestRank && (bestThr == 0 || thr < bestThr)) {
			bestRank = rank
			bestThr = thr
		}
	}
	rErr := rows.Err()
	_ = rows.Close()
	if rErr != nil || bestRank == 0 || bestThr <= 0 {
		return StopLossPct
	}
	if bestThr < 1.0 {
		bestThr = 1.0
	} else if bestThr > 50.0 {
		bestThr = 50.0
	}
	return -bestThr
}

func isUnknownSentimentColumn(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unknown column") || strings.Contains(msg, "1054")
}
