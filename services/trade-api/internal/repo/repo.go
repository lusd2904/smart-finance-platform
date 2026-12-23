package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/platform"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type Repo struct {
	DB            *sql.DB
	CredentialKey string
	JWTSecret     string
	AppEnv        string
}

// PositionExitState is the read-only ATR exit snapshot for one user's position.
type PositionExitState struct {
	Market            string    `json:"market"`
	Symbol            string    `json:"symbol"`
	EntryDate         string    `json:"entryDate"`
	EntryPrice        float64   `json:"entryPrice"`
	HighWaterMark     float64   `json:"highWaterMark"`
	TPStage           int       `json:"tpStage"`
	LastATR           float64   `json:"lastAtr"`
	TrailingStopPrice float64   `json:"trailingStopPrice"`
	UpdateTime        time.Time `json:"updateTime"`
}

// ListPositionExitStates returns only the authenticated user's exit-state rows.
func (r *Repo) ListPositionExitStates(ctx context.Context, userID int) ([]PositionExitState, error) {
	if userID <= 0 {
		return nil, fmt.Errorf("invalid user ID")
	}
	if r == nil || r.DB == nil {
		return nil, fmt.Errorf("position exit state db is nil")
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT market, symbol, entry_date, entry_price, high_water_mark, tp_stage, last_atr, trailing_stop_price, update_time
FROM quant_position_exit_state
WHERE user_id = ?
ORDER BY market, symbol`, userID)
	if err != nil {
		var mysqlErr *mysql.MySQLError
		if errors.As(err, &mysqlErr) && mysqlErr.Number == 1146 {
			return []PositionExitState{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	items := make([]PositionExitState, 0)
	for rows.Next() {
		var item PositionExitState
		if err := rows.Scan(&item.Market, &item.Symbol, &item.EntryDate, &item.EntryPrice, &item.HighWaterMark, &item.TPStage, &item.LastATR, &item.TrailingStopPrice, &item.UpdateTime); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (r *Repo) LoadCreds(ctx context.Context, userID int) (tradeexec.Creds, error) {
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
	return tradeexec.DecodeLongbridgeCreds(userID, appKey.String, secret.String, token.String, region.String, r.CredentialKey, r.JWTSecret, r.AppEnv), nil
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

func (r *Repo) SaveAutoSettings(ctx context.Context, userID int, enabled bool, dailyBuyRatio, maxSymbolPct float64) error {
	flag := "0"
	if enabled {
		flag = "1"
	}
	_, err := r.DB.ExecContext(ctx, `
UPDATE quant_longbridge_config
SET auto_trade_enabled = ?, daily_buy_ratio = ?, max_symbol_position_pct = ?, update_time = UTC_TIMESTAMP()
WHERE user_id = ?`, flag, tradeexec.ClampDailyBuyRatio(dailyBuyRatio), tradeexec.ClampMaxSymbolPositionPct(maxSymbolPct), userID)
	return err
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if rs := []rune(s); len(rs) > max {
		return string(rs[:max])
	}
	return s
}

// CreatePendingOrderIntent executes a strict INSERT without ON DUPLICATE KEY UPDATE so any conflicting
// client_order_id fails closed rather than overwriting an existing order intent.
func (r *Repo) CreatePendingOrderIntent(ctx context.Context, clientOrderID string, userID int, market, symbol, side, orderType string, qty, price float64, message string) error {
	if r == nil || r.DB == nil {
		return fmt.Errorf("intent db is nil")
	}
	cid := strings.TrimSpace(clientOrderID)
	if cid == "" {
		return fmt.Errorf("client_order_id 不能为空")
	}
	if len(cid) > 64 {
		return fmt.Errorf("client_order_id 长度不能超过 64")
	}
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO trade_order_intent (client_order_id, user_id, market, symbol, side, order_type, quantity, price, status, broker_order_id, message, create_time, update_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'pending', '', ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`,
		cid, userID, strings.ToUpper(market), strings.ToUpper(symbol), strings.ToUpper(side), strings.ToUpper(orderType),
		qty, price, truncateRunes(message, 500))
	return err
}

// UpdateOrderIntent updates only the caller's existing intent row with broker outcome details.
func (r *Repo) UpdateOrderIntent(ctx context.Context, clientOrderID string, userID int, status, brokerOrderID, message string) error {
	if r == nil || r.DB == nil {
		return fmt.Errorf("intent db is nil")
	}
	cid := strings.TrimSpace(clientOrderID)
	if cid == "" {
		return nil
	}
	_, err := r.DB.ExecContext(ctx, `
UPDATE trade_order_intent
SET status = ?,
    broker_order_id = COALESCE(NULLIF(?, ''), broker_order_id),
    message = ?,
    update_time = UTC_TIMESTAMP()
WHERE client_order_id = ? AND user_id = ?`,
		status, brokerOrderID, truncateRunes(message, 500), cid, userID)
	return err
}

func (r *Repo) RecordOrderIntent(ctx context.Context, clientOrderID string, userID int, market, symbol, side, orderType string, qty, price float64, status, brokerOrderID, message string) error {
	if r == nil || r.DB == nil || strings.TrimSpace(clientOrderID) == "" {
		return nil
	}
	// FIX 2026-11-22 (T2e): 唯一键迁移为 (user_id, client_order_id) 之前（见 sql/fix-20261122-trade-order-intent.sql），
	// ON DUPLICATE 时只允许同一用户更新自己的记录，防止跨用户覆盖；跨用户冲突返回错误。
	message = truncateRunes(message, 500)
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO trade_order_intent (client_order_id, user_id, market, symbol, side, order_type, quantity, price, status, broker_order_id, message, create_time, update_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE
  broker_order_id=IF(user_id=VALUES(user_id), COALESCE(NULLIF(VALUES(broker_order_id),''), broker_order_id), broker_order_id),
  message=IF(user_id=VALUES(user_id), VALUES(message), message),
  status=IF(user_id=VALUES(user_id), VALUES(status), status),
  update_time=IF(user_id=VALUES(user_id), UTC_TIMESTAMP(), update_time)`,
		clientOrderID, userID, strings.ToUpper(market), strings.ToUpper(symbol), strings.ToUpper(side), strings.ToUpper(orderType),
		qty, price, status, brokerOrderID, message)
	if err != nil {
		return err
	}
	if n, aerr := res.RowsAffected(); aerr == nil && n == 0 {
		// 0 行受影响：要么同值重复写入，要么命中他人的 client_order_id。回查确认归属。
		var owner int64
		if qerr := r.DB.QueryRowContext(ctx, `SELECT user_id FROM trade_order_intent WHERE client_order_id = ? AND user_id = ? LIMIT 1`, clientOrderID, userID).Scan(&owner); qerr != nil {
			return fmt.Errorf("client_order_id 冲突，请更换幂等键")
		}
	}
	return nil
}

func (r *Repo) ReadHaltState(ctx context.Context, haltKey string) (sharedhalt.State, bool, error) {
	if r == nil {
		return sharedhalt.State{Halted: true, Reason: "停机状态仓储未初始化(Fail-Closed)"}, false, errors.New("halt repo is nil")
	}
	return platform.ReadHaltStateFromDB(ctx, r.DB, haltKey)
}

func (r *Repo) WriteHaltState(ctx context.Context, haltKey string, st sharedhalt.State) error {
	if r == nil {
		return errors.New("halt repo is nil")
	}
	return platform.WriteHaltStateToDB(ctx, r.DB, haltKey, st)
}

func (r *Repo) LoadTodayLocalBuyRecords(ctx context.Context, userID int) ([]tradeexec.LocalBuyRecord, error) {
	if r == nil {
		return nil, errors.New("exposure repo is nil")
	}
	return platform.LoadTodayLocalBuyRecordsWithDB(ctx, r.DB, userID)
}

func (r *Repo) CheckSentimentGuard(ctx context.Context, userID int, symbol, market string) (bool, string) {
	if r == nil {
		return true, "舆情熔断校验异常(仓储未初始化，Fail-Closed)，已阻断买入"
	}
	return platform.CheckSentimentGuardWithDB(ctx, r.DB, userID, symbol, market)
}
