package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/timeutil"
)

const disclaimer = "本内容为量化策略摘要，不构成投资建议或荐股，过往表现不代表未来。交易有风险，决策请独立判断。"

type Service struct {
	db    *sql.DB
	ownDB bool
}

func NewService(cfg mwcfg.Config) (*Service, error) {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&loc=Local&timeout=5s&readTimeout=120s&writeTimeout=60s",
		cfg.MySQLUser, cfg.MySQLPassword, cfg.MySQLHost, cfg.MySQLPort, cfg.MySQLDatabase)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetConnMaxLifetime(30 * time.Minute) // P6: 统一连接生命周期，避免被 MySQL wait_timeout / 代理断开的陈旧连接
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Service{db: db, ownDB: true}, nil
}

// NewServiceWithDB creates a store Service sharing an existing *sql.DB pool.
func NewServiceWithDB(db *sql.DB) *Service {
	return &Service{db: db, ownDB: false}
}

func (s *Service) Close() error {
	if s == nil || s.db == nil || !s.ownDB {
		return nil
	}
	return s.db.Close()
}

func (s *Service) RunFeishuPush(ctx context.Context) (map[string]interface{}, error) {
	if !timeutil.IsCNTradingDay(time.Now()) {
		return map[string]interface{}{"skipped": true, "reason": "non_trading_day"}, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT sub_id, user_id, personal_enabled, group_enabled, personal_webhook, group_webhook,
       push_time, timezone, last_personal_key, last_group_key
FROM plat_feishu_subscription`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type feishuSub struct {
		subID, userID                 int64
		personalEnabled, groupEnabled string
		personalWebhook, groupWebhook sql.NullString
		pushTime, timezone            sql.NullString
		lastPersonalKey, lastGroupKey sql.NullString
	}
	var subs []feishuSub
	for rows.Next() {
		var sub feishuSub
		if err := rows.Scan(&sub.subID, &sub.userID, &sub.personalEnabled, &sub.groupEnabled, &sub.personalWebhook, &sub.groupWebhook, &sub.pushTime, &sub.timezone, &sub.lastPersonalKey, &sub.lastGroupKey); err != nil {
			continue
		}
		subs = append(subs, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()

	sent, silent := 0, 0
	for _, sub := range subs {
		if !dueNow(sub.pushTime.String, sub.timezone.String, time.Now()) {
			continue
		}
		list, items, tradeDate, err := s.latestOpenList(ctx, sub.userID)
		if err != nil || list == nil {
			silent++
			continue
		}
		card := buildCard(list, items, tradeDate)
		var lastErr string
		dayKey := tradeDate
		if sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != "" {
			key := fmt.Sprintf("%d:personal:%s", sub.userID, dayKey)
			if sub.lastPersonalKey.String != key {
				ok, msg := postWebhook(ctx, sub.personalWebhook.String, card)
				if ok {
					_, _ = s.db.ExecContext(ctx, `UPDATE plat_feishu_subscription SET last_personal_key=?, update_time=NOW() WHERE sub_id=?`, key, sub.subID)
					sent++
				} else {
					lastErr = msg
				}
			}
		}
		if sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != "" {
			key := fmt.Sprintf("%d:group:%s", sub.userID, dayKey)
			if sub.lastGroupKey.String != key {
				ok, msg := postWebhook(ctx, sub.groupWebhook.String, card)
				if ok {
					_, _ = s.db.ExecContext(ctx, `UPDATE plat_feishu_subscription SET last_group_key=?, update_time=NOW() WHERE sub_id=?`, key, sub.subID)
					sent++
				} else if lastErr == "" {
					lastErr = msg
				}
			}
		}
		if lastErr != "" {
			_, _ = s.db.ExecContext(ctx, `UPDATE plat_feishu_subscription SET last_error=?, update_time=NOW() WHERE sub_id=?`, lastErr, sub.subID)
		}
	}
	return map[string]interface{}{"skipped": false, "sent": sent, "silent": silent}, nil
}

func (s *Service) latestOpenList(ctx context.Context, userID int64) (map[string]interface{}, []map[string]interface{}, string, error) {
	var listID int64
	var tradeDate time.Time
	var itemCount int
	var status string
	err := s.db.QueryRowContext(ctx, `
SELECT list_id, trade_date, item_count, status
FROM quant_daily_list
WHERE user_id=? AND status='open' AND item_count > 0
ORDER BY trade_date DESC LIMIT 1`, userID).Scan(&listID, &tradeDate, &itemCount, &status)
	if err == sql.ErrNoRows {
		return nil, nil, "", nil
	}
	if err != nil {
		return nil, nil, "", err
	}
	itemRows, err := s.db.QueryContext(ctx, `
SELECT symbol, market, signal, score, reason FROM quant_daily_list_item WHERE list_id=? ORDER BY score DESC`, listID)
	if err != nil {
		return nil, nil, "", err
	}
	defer itemRows.Close()
	items := []map[string]interface{}{}
	for itemRows.Next() {
		var symbol, market, signal, reason string
		var score sql.NullFloat64
		if err := itemRows.Scan(&symbol, &market, &signal, &score, &reason); err != nil {
			continue
		}
		items = append(items, map[string]interface{}{
			"symbol": symbol, "market": market, "signal": signal, "score": score.Float64, "reason": reason,
		})
	}
	if err := itemRows.Err(); err != nil {
		return nil, nil, "", err
	}
	list := map[string]interface{}{"tradeDate": tradeDate.Format("2006-01-02"), "itemCount": itemCount}
	return list, items, tradeDate.Format("2006-01-02"), nil
}

func buildCard(list map[string]interface{}, items []map[string]interface{}, tradeDate string) map[string]interface{} {
	lines := []string{}
	for i, item := range items {
		if i >= 12 {
			break
		}
		reason := fmt.Sprint(item["reason"])
		if rs := []rune(reason); len(rs) > 40 {
			reason = string(rs[:40])
		}
		lines = append(lines, fmt.Sprintf("%v %v  %v  评分%v  %s", item["symbol"], item["market"], item["signal"], item["score"], reason))
	}
	body := strings.Join(lines, "\n")
	if body == "" {
		body = "当日无可交易标的"
	}
	return map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"header": map[string]interface{}{"title": map[string]interface{}{"tag": "plain_text", "content": "次日策略摘要"}, "template": "blue"},
			"elements": []map[string]interface{}{
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": fmt.Sprintf("**交易日** %s  ·  %v 只", tradeDate, list["itemCount"])}},
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": body}},
				{"tag": "hr"},
				{"tag": "note", "elements": []map[string]interface{}{{"tag": "plain_text", "content": disclaimer}}},
			},
		},
	}
}

func dueNow(pushTime, timezone string, now time.Time) bool {
	local := now.In(timeutil.LocationFor(timezone))
	parts := strings.Split(pushTime, ":")
	hour, minute := 18, 30
	if len(parts) >= 2 {
		fmt.Sscan(parts[0], &hour)
		fmt.Sscan(parts[1], &minute)
	}
	return local.Hour() == hour && local.Minute() >= minute && local.Minute() < minute+5
}

// FIX 2026-11-22 (S4/R5c): 推送前再次做白名单校验（库中可能存有历史恶意地址），
// 使用带超时 / 禁重定向 / 拒绝内网的专用客户端，响应体限制 64KB 且不原样回显。
func postWebhook(ctx context.Context, webhook string, payload map[string]interface{}) (bool, string) {
	if err := ValidateFeishuWebhook(webhook); err != nil || strings.TrimSpace(webhook) == "" {
		return false, "webhook rejected: not a feishu/lark bot hook"
	}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(raw))
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := feishuHTTPClient.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	body := readLimited(resp.Body, 64<<10)
	if resp.StatusCode >= 400 {
		return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	var data map[string]interface{}
	_ = json.Unmarshal(body, &data)
	if code, ok := data["code"].(float64); ok && int(code) != 0 {
		return false, fmt.Sprint(data["msg"])
	}
	return true, "ok"
}
