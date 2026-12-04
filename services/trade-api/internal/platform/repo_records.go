package platform

// Risk rules/events, strategy profiles, AI batches, auto-trade decisions, and Feishu subscriptions.

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (r *Repo) ListRiskRules(ctx context.Context) ([]RiskRule, error) {
	return r.ListRiskRulesForUser(ctx, 0, true)
}

func (r *Repo) ListRiskRulesForUser(ctx context.Context, userID int, isAdmin bool) ([]RiskRule, error) {
	q := `
SELECT rule_id, IFNULL(user_id,0), rule_name, rule_type, IFNULL(symbol,''), threshold, enabled, IFNULL(remark,''), create_time
FROM plat_risk_rule`
	var args []interface{}
	if !isAdmin {
		q += ` WHERE user_id = 0 OR user_id = ?`
		args = append(args, userID)
	}
	q += ` ORDER BY rule_id DESC`
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RiskRule
	for rows.Next() {
		var rr RiskRule
		var ct sql.NullTime
		if err := rows.Scan(&rr.ID, &rr.UserID, &rr.Name, &rr.Type, &rr.Symbol, &rr.Threshold, &rr.Enabled, &rr.Remark, &ct); err != nil {
			return nil, err
		}
		rr.CreateTime = formatTime(ct)
		out = append(out, rr)
	}
	return out, rows.Err()
}

func (r *Repo) AddRiskRule(ctx context.Context, userID int, name, typ, symbol string, threshold float64, enabled, remark string) (int64, error) {
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_risk_rule (user_id, rule_name, rule_type, symbol, threshold, enabled, remark, create_time, update_time)
VALUES (?,?,?,?,?,?,?,UTC_TIMESTAMP(),UTC_TIMESTAMP())`, userID, name, typ, nullStr(symbol), threshold, enabled, nullStr(remark))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (r *Repo) UpdateRiskRule(ctx context.Context, id, userID int, isAdmin bool, name, typ, symbol string, threshold float64, enabled, remark string) error {
	if id <= 0 {
		return httpx.NewPublicError("规则ID无效")
	}
	var (
		res sql.Result
		err error
	)
	if isAdmin {
		res, err = r.DB.ExecContext(ctx, `
UPDATE plat_risk_rule SET rule_name=?, rule_type=?, symbol=?, threshold=?, enabled=?, remark=?, update_time=UTC_TIMESTAMP()
WHERE rule_id=?`, name, typ, nullStr(symbol), threshold, enabled, nullStr(remark), id)
	} else {
		res, err = r.DB.ExecContext(ctx, `
UPDATE plat_risk_rule SET rule_name=?, rule_type=?, symbol=?, threshold=?, enabled=?, remark=?, update_time=UTC_TIMESTAMP()
WHERE rule_id=? AND user_id=?`, name, typ, nullStr(symbol), threshold, enabled, nullStr(remark), id, userID)
	}
	if err != nil {
		return err
	}
	if !isAdmin {
		if n, _ := res.RowsAffected(); n == 0 {
			var owner int
			if qerr := r.DB.QueryRowContext(ctx, `SELECT IFNULL(user_id,0) FROM plat_risk_rule WHERE rule_id=?`, id).Scan(&owner); qerr == sql.ErrNoRows {
				return httpx.NewPublicError("风控规则不存在")
			} else if qerr == nil && owner != userID {
				return httpx.NewPublicError("无权限修改全局或他人风控规则")
			}
		}
	}
	return nil
}

func (r *Repo) DeleteRiskRule(ctx context.Context, id, userID int, isAdmin bool) error {
	if id <= 0 {
		return httpx.NewPublicError("规则ID无效")
	}
	var (
		res sql.Result
		err error
	)
	if isAdmin {
		res, err = r.DB.ExecContext(ctx, `DELETE FROM plat_risk_rule WHERE rule_id = ?`, id)
	} else {
		res, err = r.DB.ExecContext(ctx, `DELETE FROM plat_risk_rule WHERE rule_id = ? AND user_id = ?`, id, userID)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var owner int
		if qerr := r.DB.QueryRowContext(ctx, `SELECT IFNULL(user_id,0) FROM plat_risk_rule WHERE rule_id=?`, id).Scan(&owner); qerr == sql.ErrNoRows {
			return httpx.NewPublicError("风控规则不存在")
		} else if qerr == nil && !isAdmin && owner != userID {
			return httpx.NewPublicError("无权限删除全局或他人风控规则")
		}
	}
	return nil
}

func (r *Repo) ExpireOverdueRiskEvents(ctx context.Context, userID int, hours int) (int, error) {
	res, err := r.DB.ExecContext(ctx, `
UPDATE plat_risk_event SET review_status = 'overdue'
WHERE user_id = ? AND review_status IN ('pending_review','need_review')
  AND create_time <= DATE_SUB(UTC_TIMESTAMP(), INTERVAL ? HOUR)`, userID, hours)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (r *Repo) ListRiskEvents(ctx context.Context, userID, limit int, status string) ([]RiskEvent, error) {
	q := `
SELECT event_id, rule_id, event_level, title, content, IFNULL(symbol,''), handled, review_status,
       handle_remark, handled_by, handle_time, create_time
FROM plat_risk_event WHERE user_id = ?`
	args := []interface{}{userID}
	if status != "" {
		q += ` AND review_status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY create_time DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RiskEvent
	for rows.Next() {
		var e RiskEvent
		if err := rows.Scan(&e.ID, &e.RuleID, &e.Level, &e.Title, &e.Content, &e.Symbol,
			&e.Handled, &e.ReviewStatus, &e.HandleRemark, &e.HandledBy, &e.HandleTime, &e.CreateTime); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *Repo) GetRiskEvent(ctx context.Context, userID, eventID int) (*RiskEvent, error) {
	var e RiskEvent
	err := r.DB.QueryRowContext(ctx, `
SELECT event_id, rule_id, event_level, title, content, IFNULL(symbol,''), handled, review_status,
       handle_remark, handled_by, handle_time, create_time
FROM plat_risk_event WHERE event_id = ? AND user_id = ?`, eventID, userID).Scan(
		&e.ID, &e.RuleID, &e.Level, &e.Title, &e.Content, &e.Symbol,
		&e.Handled, &e.ReviewStatus, &e.HandleRemark, &e.HandledBy, &e.HandleTime, &e.CreateTime)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (r *Repo) AddRiskEvent(ctx context.Context, userID int, ruleID *int, level, title, content, symbol, review, handled string) error {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_risk_event (user_id, rule_id, event_level, title, content, symbol, handled, review_status, create_time)
VALUES (?,?,?,?,?,?,?,?,UTC_TIMESTAMP())`, userID, nullIntPtr(ruleID), level, title, content, nullStr(symbol), handled, review)
	return err
}

func (r *Repo) UpdateRiskEventStatus(ctx context.Context, userID, eventID int, expectedReviewStatus, handled, review, remark, operator string, handleTime time.Time) (bool, error) {
	res, err := r.DB.ExecContext(ctx, `
UPDATE plat_risk_event SET handled=?, review_status=?, handle_remark=?, handled_by=?, handle_time=?
WHERE event_id=? AND user_id=? AND COALESCE(review_status, '')=?`,
		handled, review, nullStr(remark), nullStr(operator), handleTime, eventID, userID, expectedReviewStatus)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *Repo) ListStrategyProfiles(ctx context.Context) ([]StrategyProfile, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT profile_code, profile_name, config_json, update_time FROM plat_strategy_profile ORDER BY profile_code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StrategyProfile
	for rows.Next() {
		var p StrategyProfile
		if err := rows.Scan(&p.Code, &p.Name, &p.ConfigJSON, &p.UpdateTime); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *Repo) GetUserStrategyProfile(ctx context.Context, userID int, code string) (*StrategyProfile, error) {
	var p StrategyProfile
	err := r.DB.QueryRowContext(ctx, `
SELECT profile_code, profile_name, config_json, update_time
FROM plat_strategy_profile_user WHERE user_id = ? AND profile_code = ?`, userID, code).Scan(
		&p.Code, &p.Name, &p.ConfigJSON, &p.UpdateTime)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (r *Repo) ListUserStrategyProfiles(ctx context.Context, userID int) ([]StrategyProfile, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT profile_code, profile_name, config_json, update_time
FROM plat_strategy_profile_user WHERE user_id = ? ORDER BY profile_code`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StrategyProfile
	for rows.Next() {
		var p StrategyProfile
		if err := rows.Scan(&p.Code, &p.Name, &p.ConfigJSON, &p.UpdateTime); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *Repo) UpsertUserStrategyProfile(ctx context.Context, userID int, code, name, configJSON string) error {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_strategy_profile_user (user_id, profile_code, profile_name, config_json, update_time)
VALUES (?,?,?,?,UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE profile_name=VALUES(profile_name), config_json=VALUES(config_json), update_time=UTC_TIMESTAMP()`,
		userID, code, name, configJSON)
	return err
}

func (r *Repo) UpsertGlobalStrategyProfile(ctx context.Context, code, name, configJSON string) error {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_strategy_profile (profile_code, profile_name, config_json, update_time)
VALUES (?,?,?,UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE profile_name=VALUES(profile_name), config_json=VALUES(config_json), update_time=UTC_TIMESTAMP()`,
		code, name, configJSON)
	return err
}

func (r *Repo) GetStrategyProfileConfig(ctx context.Context, userID int, code string) map[string]interface{} {
	if r == nil || r.DB == nil {
		return nil
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		code = "balanced"
	}
	if userID > 0 {
		if p, err := r.GetUserStrategyProfile(ctx, userID, code); err == nil && p != nil && strings.TrimSpace(p.ConfigJSON) != "" {
			var cfg map[string]interface{}
			if json.Unmarshal([]byte(p.ConfigJSON), &cfg) == nil && cfg != nil {
				return cfg
			}
		}
	}
	var raw string
	if err := r.DB.QueryRowContext(ctx, `SELECT config_json FROM plat_strategy_profile WHERE profile_code = ?`, code).Scan(&raw); err == nil && strings.TrimSpace(raw) != "" {
		var cfg map[string]interface{}
		if json.Unmarshal([]byte(raw), &cfg) == nil && cfg != nil {
			return cfg
		}
	}
	return nil
}

func (r *Repo) GetBoundProfile(ctx context.Context, userID int) string {
	var code sql.NullString
	_ = r.DB.QueryRowContext(ctx, `SELECT profile_code FROM plat_user_strategy_bind WHERE user_id = ?`, userID).Scan(&code)
	out := strings.ToLower(strings.TrimSpace(code.String))
	if out == "conservative" || out == "balanced" || out == "aggressive" {
		return out
	}
	return "balanced"
}

func (r *Repo) BindUserStrategy(ctx context.Context, userID int, code string) error {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_user_strategy_bind (user_id, profile_code, update_time)
VALUES (?,?,UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE profile_code=VALUES(profile_code), update_time=UTC_TIMESTAMP()`, userID, code)
	return err
}

func (r *Repo) AddAiBatchRun(ctx context.Context, userID int, cycleID string, symbolsCount int, summary string) (int64, error) {
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_ai_batch_run (user_id, cycle_id, symbols_count, success_count, status, summary, create_time)
VALUES (?, ?, ?, 0, '0', ?, UTC_TIMESTAMP())`, userID, cycleID, symbolsCount, summary)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (r *Repo) ListAiBatches(ctx context.Context, userID int, isAdmin bool, limit int) ([]AiBatchRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	q := `
SELECT batch_id, IFNULL(user_id,0), cycle_id, symbols_count, success_count, status, summary, create_time
FROM plat_ai_batch_run`
	var args []interface{}
	if !isAdmin {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	q += ` ORDER BY create_time DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AiBatchRun
	for rows.Next() {
		var b AiBatchRun
		var ct sql.NullTime
		if err := rows.Scan(&b.ID, &b.UserID, &b.CycleID, &b.SymbolsCount, &b.SuccessCount, &b.Status, &b.Summary, &ct); err != nil {
			return nil, err
		}
		b.CreateTime = formatTime(ct)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *Repo) ListAiBatchItems(ctx context.Context, batchID, userID int, isAdmin bool) ([]AiBatchItem, error) {
	if batchID <= 0 {
		return nil, httpx.NewPublicError("批次ID无效")
	}
	var owner int
	err := r.DB.QueryRowContext(ctx, `SELECT IFNULL(user_id,0) FROM plat_ai_batch_run WHERE batch_id = ?`, batchID).Scan(&owner)
	if err == sql.ErrNoRows {
		return nil, httpx.NewPublicError("研判批次不存在")
	}
	if err != nil {
		return nil, err
	}
	if !isAdmin && owner != userID {
		return nil, httpx.NewPublicError("无权限查看该研判批次")
	}
	rows, err := r.DB.QueryContext(ctx, `
SELECT item_id, symbol, market, decision, confidence, summary, status, create_time
FROM plat_ai_batch_item WHERE batch_id = ? ORDER BY item_id`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AiBatchItem
	for rows.Next() {
		var it AiBatchItem
		var ct sql.NullTime
		if err := rows.Scan(&it.ID, &it.Symbol, &it.Market, &it.Decision, &it.Confidence, &it.Summary, &it.Status, &ct); err != nil {
			return nil, err
		}
		it.CreateTime = formatTime(ct)
		out = append(out, it)
	}
	return out, rows.Err()
}

func (r *Repo) ListAiTradeRuns(ctx context.Context, userID, limit int) ([]AiTradeRunLog, error) {
	rows, err := r.DB.QueryContext(ctx, `
SELECT run_id, cycle_id, user_id, source, strategy_profile, target_count, evaluated_count,
       opportunity_count, submitted_orders_count, status, guardrail_snapshot, candidates_snapshot,
       opportunities_snapshot, skipped_reasons, message, started_at, finished_at
FROM plat_ai_trade_run_log WHERE user_id = ? ORDER BY run_id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AiTradeRunLog
	for rows.Next() {
		var l AiTradeRunLog
		if err := rows.Scan(&l.RunID, &l.CycleID, &l.UserID, &l.Source, &l.StrategyProfile,
			&l.TargetCount, &l.EvaluatedCount, &l.OpportunityCount, &l.SubmittedOrdersCount, &l.Status,
			&l.GuardrailSnapshot, &l.CandidatesSnapshot, &l.OpportunitiesSnapshot, &l.SkippedReasons,
			&l.Message, &l.StartedAt, &l.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// FIX 2026-11-22 (S2): 固定按 user_id 隔离，limit 限制在 1~200。
func (r *Repo) ListAutoDecisions(ctx context.Context, userID, limit int, cycleID string) ([]AutoDecision, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `
SELECT decision_id, cycle_id, symbol, market, side, quantity, price, confidence, status, reason, source, order_id, error, create_time
FROM plat_auto_trade_decision WHERE user_id = ?`
	args := []interface{}{userID}
	if cycleID != "" {
		q += ` AND cycle_id = ?`
		args = append(args, cycleID)
	}
	q += ` ORDER BY decision_id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AutoDecision
	for rows.Next() {
		var d AutoDecision
		var ct sql.NullTime
		if err := rows.Scan(&d.DecisionID, &d.CycleID, &d.Symbol, &d.Market, &d.Side, &d.Quantity,
			&d.Price, &d.Confidence, &d.Status, &d.Reason, &d.Source, &d.OrderID, &d.Error, &ct); err != nil {
			return nil, err
		}
		d.CreateTime = formatTime(ct)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *Repo) GetFeishuSub(ctx context.Context, userID int) (*FeishuSub, error) {
	var f FeishuSub
	err := r.DB.QueryRowContext(ctx, `
SELECT sub_id, user_id, personal_enabled, group_enabled, personal_webhook, group_webhook,
       push_time, timezone, last_personal_key, last_group_key, last_error
FROM plat_feishu_subscription WHERE user_id = ?`, userID).Scan(
		&f.SubID, &f.UserID, &f.PersonalEnabled, &f.GroupEnabled, &f.PersonalWebhook, &f.GroupWebhook,
		&f.PushTime, &f.Timezone, &f.LastPersonalKey, &f.LastGroupKey, &f.LastError)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (r *Repo) UpsertFeishuSub(ctx context.Context, userID int, personal, group, personalWH, groupWH, pushTime, tz string) (*FeishuSub, error) {
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_feishu_subscription
(user_id, personal_enabled, group_enabled, personal_webhook, group_webhook, push_time, timezone, create_time, update_time)
VALUES (?,?,?,?,?,?,?,UTC_TIMESTAMP(),UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE
  personal_enabled=VALUES(personal_enabled),
  group_enabled=VALUES(group_enabled),
  personal_webhook=VALUES(personal_webhook),
  group_webhook=VALUES(group_webhook),
  push_time=VALUES(push_time),
  timezone=VALUES(timezone),
  update_time=UTC_TIMESTAMP()`, userID, personal, group, nullStr(personalWH), nullStr(groupWH), pushTime, tz)
	if err != nil {
		return nil, err
	}
	return r.GetFeishuSub(ctx, userID)
}
