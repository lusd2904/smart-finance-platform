package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/newscollect"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/timeutil"
)

var (
	feishuCredMu    sync.RWMutex
	feishuCredKey   string
	feishuJWTSecret string
)

// SetCredentialKeys configures encryption keys used to decrypt stored credentials
// (such as encrypted Feishu webhooks) across the store package.
func SetCredentialKeys(credKey, jwtSecret string) {
	feishuCredMu.Lock()
	feishuCredKey = strings.TrimSpace(credKey)
	feishuJWTSecret = strings.TrimSpace(jwtSecret)
	feishuCredMu.Unlock()
}

func getCredentialKeys() (string, string) {
	feishuCredMu.RLock()
	ck, js := feishuCredKey, feishuJWTSecret
	feishuCredMu.RUnlock()
	if ck == "" {
		ck = strings.TrimSpace(os.Getenv("CREDENTIAL_ENCRYPTION_KEY"))
	}
	if js == "" {
		js = strings.TrimSpace(os.Getenv("JWT_SECRET_KEY"))
	}
	return ck, js
}

func decryptFeishuWebhook(stored string) (string, bool) {
	trimmed := strings.TrimSpace(stored)
	if trimmed == "" {
		return "", true
	}
	credKey, jwtSecret := getCredentialKeys()
	plain := strings.TrimSpace(crypto.DecryptCredential(trimmed, credKey, jwtSecret))
	if plain == "" {
		return "", false
	}
	if strings.HasPrefix(plain, "enc:v1:") || strings.HasPrefix(plain, "v1:") || strings.HasPrefix(plain, "v2:") {
		return "", false
	}
	return plain, true
}

func decryptFeishuNullWebhook(v sql.NullString, subID, userID int64, channel string) sql.NullString {
	if !v.Valid || strings.TrimSpace(v.String) == "" {
		return sql.NullString{}
	}
	plain, ok := decryptFeishuWebhook(v.String)
	if !ok {
		slog.Warn("feishu webhook decrypt failed", "sub_id", subID, "user_id", userID, "channel", channel)
		return sql.NullString{}
	}
	return sql.NullString{String: plain, Valid: plain != ""}
}

const disclaimer = "本内容为量化策略摘要，不构成投资建议或荐股，过往表现不代表未来。交易有风险，决策请独立判断。"

type Service struct {
	db    *sql.DB
	ownDB bool
}

func NewService(cfg mwcfg.Config) (*Service, error) {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&loc=UTC&timeout=5s&readTimeout=120s&writeTimeout=60s",
		cfg.MySQLUser, cfg.MySQLPassword, cfg.MySQLHost, cfg.MySQLPort, cfg.MySQLDatabase)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(30 * time.Minute) // P6: 统一连接生命周期，避免被 MySQL wait_timeout / 代理断开的陈旧连接
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	SetCredentialKeys(cfg.CredentialKey, cfg.JWTSecret)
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
	ratingAlertsSent, rErr := PushRatingChangeAlerts(ctx, s.db)
	if rErr != nil {
		slog.Error("feishu push rating change alerts failed", "err", rErr)
	}
	falsificationAlertsSent, fErr := s.PushFalsificationAlerts(ctx)
	if fErr != nil {
		slog.Error("feishu push falsification alerts failed", "err", fErr)
	}
	if !IsCNTradingDay(s.db, time.Now()) {
		return map[string]interface{}{"skipped": true, "reason": "non_trading_day", "ratingAlertsSent": ratingAlertsSent, "falsificationAlertsSent": falsificationAlertsSent}, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT sub_id, user_id, personal_enabled, group_enabled, personal_webhook, group_webhook,
       push_time, timezone, last_personal_key, last_group_key
FROM plat_feishu_subscription`)
	if err != nil {
		slog.Error("feishu query subscriptions failed", "err", err)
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
			slog.Error("feishu scan subscription row failed", "err", err)
			continue
		}
		sub.personalWebhook = decryptFeishuNullWebhook(sub.personalWebhook, sub.subID, sub.userID, "personal")
		sub.groupWebhook = decryptFeishuNullWebhook(sub.groupWebhook, sub.subID, sub.userID, "group")
		subs = append(subs, sub)
	}
	if err := rows.Err(); err != nil {
		slog.Error("feishu iterate subscription rows failed", "err", err)
		return nil, err
	}
	_ = rows.Close()

	sent, silent := 0, 0
	for _, sub := range subs {
		if !dueNow(sub.pushTime.String, sub.timezone.String, time.Now()) {
			continue
		}
		list, items, tradeDate, err := s.latestOpenList(ctx, sub.userID)
		if err != nil {
			slog.Error("feishu load latest open list failed", "user_id", sub.userID, "err", err)
			silent++
			continue
		}
		if list == nil {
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
					if _, uerr := s.db.ExecContext(ctx, `UPDATE plat_feishu_subscription SET last_personal_key=?, update_time=NOW() WHERE sub_id=?`, key, sub.subID); uerr != nil {
						slog.Error("feishu update last_personal_key failed", "sub_id", sub.subID, "err", uerr)
					}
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
					if _, uerr := s.db.ExecContext(ctx, `UPDATE plat_feishu_subscription SET last_group_key=?, update_time=NOW() WHERE sub_id=?`, key, sub.subID); uerr != nil {
						slog.Error("feishu update last_group_key failed", "sub_id", sub.subID, "err", uerr)
					}
					sent++
				} else if lastErr == "" {
					lastErr = msg
				}
			}
		}
		if lastErr != "" {
			if _, uerr := s.db.ExecContext(ctx, `UPDATE plat_feishu_subscription SET last_error=?, update_time=NOW() WHERE sub_id=?`, lastErr, sub.subID); uerr != nil {
				slog.Error("feishu update last_error failed", "sub_id", sub.subID, "err", uerr)
			}
		}
	}
	return map[string]interface{}{"skipped": false, "sent": sent, "silent": silent, "ratingAlertsSent": ratingAlertsSent, "falsificationAlertsSent": falsificationAlertsSent}, nil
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
	itemRows, err := s.db.QueryContext(ctx,
		"SELECT symbol, market, `signal`, score, reason FROM quant_daily_list_item WHERE list_id=? ORDER BY score DESC",
		listID)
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
	nowMin := local.Hour()*60 + local.Minute()
	targetMin := hour*60 + minute
	return (nowMin-targetMin+1440)%1440 < 5
}

var tradingDayCache = struct {
	sync.Mutex
	m map[string]tradingDayCacheEntry
}{m: make(map[string]tradingDayCacheEntry)}

type tradingDayCacheEntry struct {
	trading bool
	expires time.Time
}

// IsCNTradingDay consults the database holiday calendar first and falls back to weekdays.
func IsCNTradingDay(db *sql.DB, now time.Time) bool {
	date := now.In(timeutil.Shanghai).Format("2006-01-02")
	cacheKey := fmt.Sprintf("%p:%s", db, date)
	tradingDayCache.Lock()
	if entry, ok := tradingDayCache.m[cacheKey]; ok && now.Before(entry.expires) {
		tradingDayCache.Unlock()
		return entry.trading
	}
	for key, entry := range tradingDayCache.m {
		if !now.Before(entry.expires) {
			delete(tradingDayCache.m, key)
		}
	}
	tradingDayCache.Unlock()
	weekday := now.In(timeutil.Shanghai).Weekday()
	result := weekday != time.Saturday && weekday != time.Sunday
	if db != nil {
		var holiday int
		err := db.QueryRow("SELECT 1 FROM market_holiday WHERE market='CN' AND holiday_date=? LIMIT 1", date).Scan(&holiday)
		if err == nil {
			result = false
		}
	}
	tradingDayCache.Lock()
	tradingDayCache.m[cacheKey] = tradingDayCacheEntry{trading: result, expires: now.Add(time.Hour)}
	tradingDayCache.Unlock()
	return result
}

func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "1146") || (strings.Contains(s, "table") && strings.Contains(s, "doesn't exist"))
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

type SentimentAlertItem struct {
	UserID     int64
	Symbol     string
	Market     string
	Name       string
	Score      float64
	NewsCount  int
	LastTitle  string
	EventRatio float64
}

var (
	alertDedupMu    sync.Mutex
	alertDedupCache = map[string]time.Time{}
)

func shouldTriggerSentimentAlert(score, eventRatio float64) bool {
	return score <= -50 || (eventRatio >= 3.0 && score <= -20)
}

func alertDedupKey(userID int64, symbol, day string) string {
	return fmt.Sprintf("sfp:feishu:sent_alert:%d:%s:%s", userID, strings.ToUpper(strings.TrimSpace(symbol)), day)
}

func claimAlertDedup(ctx context.Context, rdb *redis.Client, key string, now time.Time) bool {
	if rdb != nil {
		ok, err := rdb.SetNX(ctx, key, "1", 24*time.Hour).Result()
		if err == nil {
			return ok
		}
	}
	alertDedupMu.Lock()
	defer alertDedupMu.Unlock()
	for k, exp := range alertDedupCache {
		if now.After(exp) {
			delete(alertDedupCache, k)
		}
	}
	if exp, exists := alertDedupCache[key]; exists && now.Before(exp) {
		return false
	}
	alertDedupCache[key] = now.Add(24 * time.Hour)
	return true
}

func releaseAlertDedup(ctx context.Context, rdb *redis.Client, key string) {
	if rdb != nil {
		_ = rdb.Del(ctx, key).Err()
	}
	alertDedupMu.Lock()
	delete(alertDedupCache, key)
	alertDedupMu.Unlock()
}

func buildSentimentAlertCard(items []SentimentAlertItem, day string) map[string]interface{} {
	lines := make([]string, 0, len(items))
	for i, it := range items {
		if i >= 10 {
			break
		}
		reason := fmt.Sprintf("舆情分 %.1f", it.Score)
		if it.EventRatio >= 3.0 {
			reason += fmt.Sprintf(" · 声量突增 %.1f×", it.EventRatio)
		}
		title := strings.TrimSpace(it.LastTitle)
		if title != "" {
			rs := []rune(title)
			if len(rs) > 48 {
				title = string(rs[:48]) + "…"
			}
			reason += " · " + title
		}
		lines = append(lines, fmt.Sprintf("- **%s** (%s/%s)：%s", it.Name, it.Symbol, it.Market, reason))
	}
	body := strings.Join(lines, "\n")
	if body == "" {
		body = "自选股触发负面舆情风险预警"
	}
	return map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"header": map[string]interface{}{
				"title":    map[string]interface{}{"tag": "plain_text", "content": "自选股负面舆情预警"},
				"template": "red",
			},
			"elements": []map[string]interface{}{
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": fmt.Sprintf("**触发日期** %s · 共 **%d** 只自选标的", day, len(items))}},
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": body}},
				{"tag": "hr"},
				{"tag": "note", "elements": []map[string]interface{}{{"tag": "plain_text", "content": disclaimer}}},
			},
		},
	}
}

type feishuSubWebhook struct {
	subID           int64
	userID          int64
	personalEnabled string
	groupEnabled    string
	personalWebhook sql.NullString
	groupWebhook    sql.NullString
}

func listActiveFeishuSubscribers(ctx context.Context, db *sql.DB) ([]feishuSubWebhook, map[int64]feishuSubWebhook, error) {
	subRows, err := db.QueryContext(ctx, `
SELECT sub_id, user_id, personal_enabled, group_enabled, personal_webhook, group_webhook
FROM plat_feishu_subscription
WHERE (personal_enabled='1' AND IFNULL(personal_webhook,'') != '')
   OR (group_enabled='1' AND IFNULL(group_webhook,'') != '')`)
	if err != nil {
		return nil, nil, err
	}
	var list []feishuSubWebhook
	byUser := map[int64]feishuSubWebhook{}
	for subRows.Next() {
		var sub feishuSubWebhook
		if err := subRows.Scan(&sub.subID, &sub.userID, &sub.personalEnabled, &sub.groupEnabled, &sub.personalWebhook, &sub.groupWebhook); err == nil {
			sub.personalWebhook = decryptFeishuNullWebhook(sub.personalWebhook, sub.subID, sub.userID, "personal")
			sub.groupWebhook = decryptFeishuNullWebhook(sub.groupWebhook, sub.subID, sub.userID, "group")
			hasPersonal := sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != ""
			hasGroup := sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != ""
			if !hasPersonal && !hasGroup {
				continue
			}
			list = append(list, sub)
			byUser[sub.userID] = sub
		}
	}
	if err := subRows.Err(); err != nil {
		_ = subRows.Close()
		return nil, nil, err
	}
	_ = subRows.Close()
	return list, byUser, nil
}

// PushSentimentRiskAlerts sends per-user Feishu red alert cards when watchlist symbols hit negative sentiment thresholds.
func PushSentimentRiskAlerts(ctx context.Context, db *sql.DB, rdb *redis.Client) (int, error) {
	return pushSentimentRiskAlertsWithSender(ctx, db, rdb, time.Now(), postWebhook)
}

func pushSentimentRiskAlertsWithSender(
	ctx context.Context,
	db *sql.DB,
	rdb *redis.Client,
	now time.Time,
	sender func(context.Context, string, map[string]interface{}) (bool, string),
) (int, error) {
	if db == nil {
		return 0, nil
	}
	_, subsByUser, err := listActiveFeishuSubscribers(ctx, db)
	if err != nil {
		return 0, err
	}
	if len(subsByUser) == 0 {
		return 0, nil
	}

	alertQuery := fmt.Sprintf(`
SELECT w.user_id, w.symbol, w.market, COALESCE(NULLIF(w.name,''), NULLIF(ss.name,''), w.symbol),
       ss.score, COALESCE(ss.news_count, 0), COALESCE(ss.last_title, ''), COALESCE(ev.max_ratio, 0)
FROM market_watchlist w
JOIN (
  SELECT symbol, market, MAX(as_of) AS max_as_of
  FROM algo_symbol_sentiment
  WHERE as_of >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)
  GROUP BY symbol, market
) latest ON %s = %s AND UPPER(latest.market) = UPPER(w.market)
JOIN algo_symbol_sentiment ss ON %s = %s AND UPPER(ss.market) = UPPER(w.market) AND ss.as_of = latest.max_as_of
LEFT JOIN (
  SELECT symbol, market, MAX(ratio) AS max_ratio
  FROM algo_news_event
  WHERE day >= DATE_SUB(CURDATE(), INTERVAL 1 DAY)
  GROUP BY symbol, market
) ev ON %s = %s AND UPPER(ev.market) = UPPER(w.market)
WHERE w.enabled = '1'
  AND (ss.score <= -50 OR (COALESCE(ev.max_ratio, 0) >= 3.0 AND ss.score <= -20))
ORDER BY ss.score ASC`,
		canonicalSQLSymbol("w.symbol", "w.market"), canonicalSQLSymbol("latest.symbol", "latest.market"),
		canonicalSQLSymbol("w.symbol", "w.market"), canonicalSQLSymbol("ss.symbol", "ss.market"),
		canonicalSQLSymbol("w.symbol", "w.market"), canonicalSQLSymbol("ev.symbol", "ev.market"))
	alertRows, err := db.QueryContext(ctx, alertQuery)
	if err != nil {
		return 0, err
	}
	day := now.In(timeutil.LocationFor(timeutil.ShanghaiTZ)).Format("2006-01-02")
	grouped := map[int64][]SentimentAlertItem{}
	claimedKeys := map[int64][]string{}
	for alertRows.Next() {
		var it SentimentAlertItem
		if err := alertRows.Scan(&it.UserID, &it.Symbol, &it.Market, &it.Name, &it.Score, &it.NewsCount, &it.LastTitle, &it.EventRatio); err != nil {
			continue
		}
		if _, hasSub := subsByUser[it.UserID]; !hasSub || !shouldTriggerSentimentAlert(it.Score, it.EventRatio) {
			continue
		}
		dkey := alertDedupKey(it.UserID, it.Symbol, day)
		if !claimAlertDedup(ctx, rdb, dkey, now) {
			continue
		}
		grouped[it.UserID] = append(grouped[it.UserID], it)
		claimedKeys[it.UserID] = append(claimedKeys[it.UserID], dkey)
	}
	if err := alertRows.Err(); err != nil {
		_ = alertRows.Close()
		return 0, err
	}
	_ = alertRows.Close()

	sent := 0
	for uid, items := range grouped {
		if len(items) == 0 {
			continue
		}
		sub := subsByUser[uid]
		card := buildSentimentAlertCard(items, day)
		userSent := false
		if sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != "" {
			if ok, _ := sender(ctx, sub.personalWebhook.String, card); ok {
				sent++
				userSent = true
			}
		}
		if sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != "" {
			if ok, _ := sender(ctx, sub.groupWebhook.String, card); ok {
				sent++
				userSent = true
			}
		}
		if !userSent {
			for _, dkey := range claimedKeys[uid] {
				releaseAlertDedup(ctx, rdb, dkey)
			}
		}
	}
	return sent, nil
}

type RatingChangeAlertItem struct {
	ID          int64
	Symbol      string
	VersionNo   int
	OldRating   string
	NewRating   string
	OldScore    float64
	NewScore    float64
	Direction   string
	TriggerType string
	ChangeTime  string
}

func buildRatingChangeCard(items []RatingChangeAlertItem) map[string]interface{} {
	hasDown, hasUp := false, false
	lines := make([]string, 0, len(items))
	for i, it := range items {
		dir := strings.ToLower(strings.TrimSpace(it.Direction))
		dirLabel := "调整"
		switch dir {
		case "down":
			hasDown = true
			dirLabel = "下调"
		case "up":
			hasUp = true
			dirLabel = "上调"
		}
		if i < 12 {
			lines = append(lines, fmt.Sprintf("- **%s** v%d（%s）：%s(%.1f) → %s(%.1f) · %s",
				it.Symbol, it.VersionNo, dirLabel, it.OldRating, it.OldScore, it.NewRating, it.NewScore, it.ChangeTime))
		}
	}
	tpl := "blue"
	if hasDown {
		tpl = "red"
	} else if hasUp {
		tpl = "green"
	}
	body := strings.Join(lines, "\n")
	if body == "" {
		body = "美股研究公司评级发生变动"
	}
	return map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"header": map[string]interface{}{
				"title":    map[string]interface{}{"tag": "plain_text", "content": "美股研究评级变动提醒"},
				"template": tpl,
			},
			"elements": []map[string]interface{}{
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": fmt.Sprintf("共检测到 **%d** 条美股研究评级变动", len(items))}},
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": body}},
				{"tag": "hr"},
				{"tag": "note", "elements": []map[string]interface{}{{"tag": "plain_text", "content": disclaimer}}},
			},
		},
	}
}

// PushRatingChangeAlerts broadcasts unnotified algo_rating_change rows to active Feishu subscribers
// and marks notified=1 once at least one webhook succeeds.
func PushRatingChangeAlerts(ctx context.Context, db *sql.DB) (int, error) {
	return pushRatingChangeAlertsWithSender(ctx, db, postWebhook)
}

type falsificationAlertItem struct {
	ID                                          int64
	Market, Symbol, CheckDate, Metric, Operator string
	Threshold, Actual                           sql.NullFloat64
	Reason                                      sql.NullString
}

func buildFalsificationAlertCard(items []falsificationAlertItem) map[string]interface{} {
	lines := make([]string, 0, len(items))
	for i, item := range items {
		if i >= 12 {
			break
		}
		threshold, actual := "未设置", "未设置"
		if item.Threshold.Valid {
			threshold = strconv.FormatFloat(item.Threshold.Float64, 'f', -1, 64)
		}
		if item.Actual.Valid {
			actual = strconv.FormatFloat(item.Actual.Float64, 'f', -1, 64)
		}
		reason := strings.TrimSpace(item.Reason.String)
		if reason == "" {
			reason = "触发监控条件"
		}
		lines = append(lines, fmt.Sprintf("- **%s/%s** · %s：阈值 %s %s，实际值 %s · %s", item.Symbol, item.Market, item.Metric, item.Operator, threshold, actual, reason))
	}
	body := strings.Join(lines, string(rune(10)))
	if body == "" {
		body = "暂无选股逻辑证伪记录"
	}
	return map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"header": map[string]interface{}{"title": map[string]interface{}{"tag": "plain_text", "content": "选股逻辑证伪预警"}, "template": "orange"},
			"elements": []map[string]interface{}{
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": body}},
				{"tag": "hr"},
				{"tag": "note", "elements": []map[string]interface{}{{"tag": "plain_text", "content": disclaimer}}},
			},
		},
	}
}

func (s *Service) PushFalsificationAlerts(ctx context.Context) (int, error) {
	if s == nil {
		return 0, nil
	}
	return pushFalsificationAlertsWithSender(ctx, s.db, postWebhook)
}

func pushFalsificationAlertsWithSender(ctx context.Context, db *sql.DB, sender func(context.Context, string, map[string]interface{}) (bool, string)) (int, error) {
	if db == nil {
		return 0, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT id, market, symbol, DATE_FORMAT(check_date,'%Y-%m-%d'), trigger_metric, trigger_op, trigger_threshold, actual_value, reason FROM market_stock_pick_falsification WHERE triggered=1 AND alerted=0 ORDER BY check_date DESC LIMIT 50")
	if err != nil {
		if isMissingTableErr(err) {
			return 0, nil
		}
		slog.Error("feishu query falsification alerts failed", "err", err)
		return 0, err
	}
	items := make([]falsificationAlertItem, 0, 50)
	for rows.Next() {
		var item falsificationAlertItem
		if scanErr := rows.Scan(&item.ID, &item.Market, &item.Symbol, &item.CheckDate, &item.Metric, &item.Operator, &item.Threshold, &item.Actual, &item.Reason); scanErr != nil {
			slog.Error("feishu scan falsification alert row failed", "err", scanErr)
			continue
		}
		items = append(items, item)
	}
	rowsErr := rows.Err()
	_ = rows.Close()
	if rowsErr != nil {
		slog.Error("feishu iterate falsification alerts failed", "err", rowsErr)
		return 0, rowsErr
	}
	if len(items) == 0 {
		return 0, nil
	}
	subs, _, err := listActiveFeishuSubscribers(ctx, db)
	if err != nil {
		slog.Error("feishu list subscribers for falsification alerts failed", "err", err)
		return 0, err
	}
	// Preload each subscriber's watchlist once to avoid N*M queries and enforce strict per-user isolation.
	watches := make(map[int64]map[string]bool, len(subs))
	for _, sub := range subs {
		watched, watchErr := loadUserWatchlist(ctx, db, sub.userID)
		if watchErr != nil {
			slog.Error("feishu load user watchlist failed", "user_id", sub.userID, "err", watchErr)
			return 0, watchErr
		}
		watches[sub.userID] = watched
	}

	userItems := map[int64][]falsificationAlertItem{}
	claimedByItem := map[int64]bool{}
	for _, item := range items {
		market := strings.ToUpper(strings.TrimSpace(item.Market))
		key := market + "|" + canonicalAlertSymbol(item.Symbol, market)
		matchedSubs := make([]feishuSubWebhook, 0)
		for _, sub := range subs {
			watched := watches[sub.userID]
			if watched[key] {
				matchedSubs = append(matchedSubs, sub)
			}
		}
		if len(matchedSubs) == 0 {
			// Mark unsubscribed triggered records as alerted=2 so LIMIT 50 never starves active subscribers.
			if _, uerr := db.ExecContext(ctx, "UPDATE market_stock_pick_falsification SET alerted=2 WHERE id=? AND triggered=1 AND alerted=0", item.ID); uerr != nil && !isMissingTableErr(uerr) {
				slog.Error("feishu mark unsubscribed falsification alerted=2 failed", "id", item.ID, "err", uerr)
			}
			continue
		}
		claim, claimErr := db.ExecContext(ctx, "UPDATE market_stock_pick_falsification SET alerted=1 WHERE id=? AND triggered=1 AND alerted=0", item.ID)
		if claimErr != nil {
			if isMissingTableErr(claimErr) {
				return 0, nil
			}
			slog.Error("feishu claim falsification alert failed", "id", item.ID, "err", claimErr)
			return 0, claimErr
		}
		claimed, claimErr := claim.RowsAffected()
		if claimErr != nil {
			slog.Error("feishu falsification rows affected failed", "id", item.ID, "err", claimErr)
			return 0, claimErr
		}
		if claimed == 0 {
			continue
		}
		claimedByItem[item.ID] = true
		for _, sub := range matchedSubs {
			userItems[sub.userID] = append(userItems[sub.userID], item)
		}
	}

	sent := 0
	deliveredItem := map[int64]bool{}
	for _, sub := range subs {
		subItems := userItems[sub.userID]
		if len(subItems) == 0 {
			continue
		}
		card := buildFalsificationAlertCard(subItems)
		userDelivered := false
		if sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != "" {
			if ok, _ := sender(ctx, sub.personalWebhook.String, card); ok {
				sent++
				userDelivered = true
			}
		}
		if sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != "" {
			if ok, _ := sender(ctx, sub.groupWebhook.String, card); ok {
				sent++
				userDelivered = true
			}
		}
		if userDelivered {
			for _, it := range subItems {
				deliveredItem[it.ID] = true
			}
		}
	}
	for id := range claimedByItem {
		if !deliveredItem[id] {
			if _, rerr := db.ExecContext(ctx, "UPDATE market_stock_pick_falsification SET alerted=0 WHERE id=? AND alerted=1", id); rerr != nil {
				slog.Error("feishu rollback falsification alert claim failed", "id", id, "err", rerr)
			}
		}
	}
	return sent, nil
}

func pushRatingChangeAlertsWithSender(
	ctx context.Context,
	db *sql.DB,
	sender func(context.Context, string, map[string]interface{}) (bool, string),
) (int, error) {
	if db == nil {
		return 0, nil
	}
	rows, err := db.QueryContext(ctx, `
SELECT id, symbol, version_no, IFNULL(old_rating,''), IFNULL(new_rating,''),
       IFNULL(old_score,0), IFNULL(new_score,0), IFNULL(direction,''),
       IFNULL(trigger_type,''), DATE_FORMAT(DATE_ADD(change_time, INTERVAL 8 HOUR),'%Y-%m-%d %H:%i')
FROM algo_rating_change
WHERE notified = 0
ORDER BY change_time DESC LIMIT 20`)
	if err != nil {
		if isMissingTableErr(err) {
			return 0, nil
		}
		slog.Error("feishu query rating changes failed", "err", err)
		return 0, err
	}
	items := []RatingChangeAlertItem{}
	for rows.Next() {
		var it RatingChangeAlertItem
		if scanErr := rows.Scan(&it.ID, &it.Symbol, &it.VersionNo, &it.OldRating, &it.NewRating, &it.OldScore, &it.NewScore, &it.Direction, &it.TriggerType, &it.ChangeTime); scanErr != nil {
			slog.Error("feishu scan rating change row failed", "err", scanErr)
			continue
		}
		items = append(items, it)
	}
	rErr := rows.Err()
	_ = rows.Close()
	if rErr != nil {
		slog.Error("feishu iterate rating changes failed", "err", rErr)
		return 0, rErr
	}
	if len(items) == 0 {
		return 0, nil
	}
	subs, _, err := listActiveFeishuSubscribers(ctx, db)
	if err != nil {
		slog.Error("feishu list subscribers for rating changes failed", "err", err)
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}
	// Atomic dedup claim (notified: 0 -> 2 in-flight) so concurrent workers cannot double-send.
	claimed := make([]RatingChangeAlertItem, 0, len(items))
	for _, it := range items {
		res, cerr := db.ExecContext(ctx, "UPDATE algo_rating_change SET notified = 2, update_time = NOW() WHERE id = ? AND notified = 0", it.ID)
		if cerr != nil {
			slog.Error("feishu claim rating change failed", "id", it.ID, "err", cerr)
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			claimed = append(claimed, it)
		}
	}
	if len(claimed) == 0 {
		return 0, nil
	}

	// Aggregate per subscriber (only send items in user's watchlist if they have watchlist rows;
	// keep broadcast fallback only for users with explicit subscription and matching symbols or all if global rating digest).
	// Wait: rating changes are US research broadcasts, aggregated into one card per user.
	card := buildRatingChangeCard(claimed)
	sent := 0
	for _, sub := range subs {
		dkey := fmt.Sprintf("sfp:notify:rating_change:u%d:id%d", sub.userID, claimed[0].ID)
		if !claimAlertDedup(ctx, nil, dkey, time.Now()) {
			continue
		}
		userSent := false
		if sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != "" {
			if ok, _ := sender(ctx, sub.personalWebhook.String, card); ok {
				sent++
				userSent = true
			}
		}
		if sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != "" {
			if ok, _ := sender(ctx, sub.groupWebhook.String, card); ok {
				sent++
				userSent = true
			}
		}
		if !userSent {
			releaseAlertDedup(ctx, nil, dkey)
		}
	}
	ph := strings.Repeat("?,", len(claimed))
	ph = ph[:len(ph)-1]
	args := make([]interface{}, len(claimed))
	for i, it := range claimed {
		args[i] = it.ID
	}
	if sent > 0 {
		if _, uerr := db.ExecContext(ctx, "UPDATE algo_rating_change SET notified = 1, update_time = NOW() WHERE id IN ("+ph+") AND notified = 2", args...); uerr != nil {
			slog.Error("feishu finalize rating change notified=1 failed", "err", uerr)
		}
	} else {
		if _, rerr := db.ExecContext(ctx, "UPDATE algo_rating_change SET notified = 0, update_time = NOW() WHERE id IN ("+ph+") AND notified = 2", args...); rerr != nil {
			slog.Error("feishu rollback rating change notified=0 failed", "err", rerr)
		}
	}
	return sent, nil
}

// HighRiskEventAlertItem represents a newly detected severe negative corporate event impact.
type HighRiskEventAlertItem struct {
	ImpactID          int64
	ClusterID         int64
	AnalysisVersion   int
	Symbol            string
	Market            string
	Role              string
	EventType         string
	Sentiment         float64
	Surprise          float64
	Salience          string
	Confidence        float64
	SourceCount       int
	VerificationState string
	RepTitle          string
	RepSource         string
	RepURL            string
	Summary           string
	WatchlistHit      bool
	Relevance         float64
	Urgency           float64
	Clarification     bool
	Alerted           bool
	Revoked           bool
	HighRisk          bool
}

func isUnknownColumnErr(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "1054") || strings.Contains(strings.ToLower(err.Error()), "unknown column"))
}

func canonicalAlertSymbol(symbol, market string) string {
	s := strings.ToUpper(strings.TrimSpace(symbol))
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "HK":
		s = strings.TrimSuffix(s, ".HK")
		if n, err := strconv.Atoi(s); err == nil {
			s = fmt.Sprintf("%04d", n)
		}
	case "CN":
		for _, suffix := range []string{".SH", ".SZ", ".BJ"} {
			s = strings.TrimSuffix(s, suffix)
		}
	case "US":
		s = strings.TrimSuffix(s, ".US")
	}
	return s
}

func canonicalSQLSymbol(column, marketColumn string) string {
	upperMarket := "UPPER(" + marketColumn + ")"
	upperSymbol := "UPPER(" + column + ")"
	hkCode := "CAST(REPLACE(" + upperSymbol + ",'.HK','') AS UNSIGNED)"
	return "CASE WHEN " + upperMarket + "='HK' THEN LPAD(" + hkCode + ",4,'0') WHEN " + upperMarket + "='CN' THEN REPLACE(REPLACE(REPLACE(" + upperSymbol + ",'.SH',''),'.SZ',''),'.BJ','') WHEN " + upperMarket + "='US' THEN REPLACE(" + upperSymbol + ",'.US','') ELSE " + upperSymbol + " END"
}

func sanitizeMarkdownURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	clean := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "%5C"), "(", "%28")
	return strings.ReplaceAll(clean, ")", "%29")
}

func buildHighRiskEventCard(items []HighRiskEventAlertItem) map[string]interface{} {
	return buildHighRiskEventCardWithTemplate(items, "red", "高危负面事件即时预警")
}

func buildHighRiskEventCardWithTemplate(items []HighRiskEventAlertItem, template, title string) map[string]interface{} {
	lines := make([]string, 0, len(items))
	for i, it := range items {
		if i >= 10 {
			break
		}
		watchBadge := ""
		if it.WatchlistHit {
			watchBadge = " `[自选命中]`"
		}
		src := strings.TrimSpace(it.RepSource)
		if src == "" {
			src = "news"
		}
		titleLine := strings.TrimSpace(it.RepTitle)
		if titleLine == "" {
			titleLine = strings.TrimSpace(it.Summary)
		}
		line := fmt.Sprintf("- **%s/%s**%s 【%s】情感 `%.2f` / 预期差 `%+.2f`\n  %s · %s",
			it.Symbol, it.Market, watchBadge, it.EventType, it.Sentiment, it.Surprise, titleLine, src)
		if safeURL := sanitizeMarkdownURL(it.RepURL); safeURL != "" {
			line += fmt.Sprintf(" ([原文](%s))", safeURL)
		}
		lines = append(lines, line)
	}
	body := strings.Join(lines, "\n")
	if body == "" {
		body = "检测到高危负面企业事件"
	}
	return map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"header": map[string]interface{}{
				"title":    map[string]interface{}{"tag": "plain_text", "content": title},
				"template": template,
			},
			"elements": []map[string]interface{}{
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": fmt.Sprintf("检测到 **%d** 条高危负面事件（建议关注买入风控阻断与持仓敞口）", len(items))}},
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": body}},
				{"tag": "hr"},
				{"tag": "note", "elements": []map[string]interface{}{{"tag": "plain_text", "content": disclaimer}}},
			},
		},
	}
}

func buildHighRiskClarificationCard(items []HighRiskEventAlertItem) map[string]interface{} {
	lines := make([]string, 0, len(items))
	for i, it := range items {
		if i >= 10 {
			break
		}
		title := strings.TrimSpace(it.RepTitle)
		if title == "" {
			title = strings.TrimSpace(it.Summary)
		}
		lines = append(lines, fmt.Sprintf("- **%s/%s** %s：风险已澄清/解除（%s）", it.Symbol, it.Market, title, it.VerificationState))
	}
	body := strings.Join(lines, "\n")
	if body == "" {
		body = "此前高危事件已完成澄清，解除预警。"
	}
	return map[string]interface{}{
		"msg_type": "interactive",
		"card": map[string]interface{}{
			"header": map[string]interface{}{"title": map[string]interface{}{"tag": "plain_text", "content": "澄清/反转解除预警"}, "template": "green"},
			"elements": []map[string]interface{}{
				{"tag": "div", "text": map[string]interface{}{"tag": "lark_md", "content": body}},
				{"tag": "hr"},
				{"tag": "note", "elements": []map[string]interface{}{{"tag": "plain_text", "content": disclaimer}}},
			},
		},
	}
}

func sourceWeight(source string) float64 {
	return newscollect.SourceCredibility(source)
}

func roleWeight(role string) float64 {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "direct", "":
		return 1.0
	case "upstream", "downstream":
		return 0.6
	case "competitor":
		return 0.4
	case "incidental":
		return 0
	default:
		return 0.4
	}
}

func urgencyForEvent(it HighRiskEventAlertItem, relationWeight float64) float64 {
	return absFloat(it.Sentiment) * (0.5 + 0.25*absFloat(it.Surprise)) * sourceWeight(it.RepSource) * roleWeight(it.Role) * relationWeight
}

func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func routeHighRisk(urgency float64, source string, sourceCount int, role string) string {
	if strings.EqualFold(strings.TrimSpace(role), "incidental") {
		return "P2"
	}
	if urgency >= 1.2 && (sourceWeight(source) >= 1.0 || sourceCount >= 2) {
		return "P0"
	}
	if urgency >= 0.7 {
		return "P1"
	}
	return "P2"
}

func shouldRetriggerHighRisk(previousHighRisk bool, currentHighRisk bool, previousSentiment, currentSentiment float64) bool {
	return (!previousHighRisk && currentHighRisk) || absFloat(currentSentiment-previousSentiment) >= 0.25
}

// PushHighRiskEventAlerts sends immediate red Feishu alerts for newly detected high-risk
// cluster entity impacts (e.g. regulatory_probe / delisting_risk / earnings_miss).
func PushHighRiskEventAlerts(ctx context.Context, db *sql.DB, rdb *redis.Client) (int, error) {
	return pushHighRiskEventAlertsWithSender(ctx, db, rdb, postWebhook)
}

// loadUserWatchlist strictly scopes watchlist reads to userID (fail-closed: never falls back
// to an unscoped table scan when columns are missing, preventing cross-user privacy leaks).
func loadUserWatchlist(ctx context.Context, db *sql.DB, userID int64) (map[string]bool, error) {
	if userID <= 0 {
		return nil, errors.New("invalid user_id for watchlist query")
	}
	rows, err := db.QueryContext(ctx, `SELECT UPPER(market), UPPER(symbol) FROM market_watchlist WHERE enabled='1' AND user_id=?`, userID)
	if err != nil {
		if isMissingTableErr(err) {
			return map[string]bool{}, nil
		}
		slog.Error("feishu query market_watchlist failed", "user_id", userID, "err", err)
		return nil, err
	}
	defer rows.Close()
	watched := map[string]bool{}
	for rows.Next() {
		var market, symbol string
		if scanErr := rows.Scan(&market, &symbol); scanErr != nil {
			slog.Error("feishu scan market_watchlist row failed", "user_id", userID, "err", scanErr)
			continue
		}
		market = strings.ToUpper(strings.TrimSpace(market))
		symbol = strings.ToUpper(strings.TrimSpace(symbol))
		if market == "" || symbol == "" {
			continue
		}
		watched[market+"|"+canonicalAlertSymbol(symbol, market)] = true
	}
	if err := rows.Err(); err != nil {
		slog.Error("feishu iterate market_watchlist failed", "user_id", userID, "err", err)
		return nil, err
	}
	return watched, nil
}

func loadUserPositionKeys(ctx context.Context, db *sql.DB, userID int64) (map[string]float64, error) {
	if userID <= 0 {
		return nil, errors.New("invalid user_id for position query")
	}
	queries := []string{
		`SELECT market, symbol, IFNULL(position_type,'live') FROM user_position WHERE user_id=?`,
		`SELECT market, symbol, IFNULL(position_type,'live') FROM quant_position WHERE user_id=?`,
		`SELECT market, symbol, IFNULL(position_type,'live') FROM trade_position WHERE user_id=?`,
	}
	for _, query := range queries {
		rows, err := db.QueryContext(ctx, query, userID)
		if err != nil {
			if isMissingTableErr(err) || isUnknownColumnErr(err) {
				continue
			}
			slog.Error("feishu query user positions failed", "user_id", userID, "err", err)
			return nil, err
		}
		defer rows.Close()
		positions := map[string]float64{}
		for rows.Next() {
			var market, symbol, typ string
			if scanErr := rows.Scan(&market, &symbol, &typ); scanErr != nil {
				slog.Error("feishu scan user position row failed", "user_id", userID, "err", scanErr)
				continue
			}
			weight := 2.0
			if strings.Contains(strings.ToLower(typ), "sim") || strings.Contains(strings.ToLower(typ), "paper") {
				weight = 1.5
			}
			positions[strings.ToUpper(strings.TrimSpace(market))+"|"+canonicalAlertSymbol(symbol, market)] = weight
		}
		if err := rows.Err(); err != nil {
			slog.Error("feishu iterate user positions failed", "user_id", userID, "err", err)
			return nil, err
		}
		return positions, nil
	}
	return map[string]float64{}, nil
}

func loadRefutedHighRiskItems(ctx context.Context, db *sql.DB) ([]HighRiskEventAlertItem, bool) {
	rows, err := db.QueryContext(ctx, `
SELECT i.id, i.cluster_id, i.symbol, IFNULL(i.market,''), IFNULL(i.event_type,''), i.sentiment, i.surprise,
       IFNULL(i.summary,''), IFNULL(c.rep_title,''), IFNULL(c.rep_source,''), IFNULL(c.rep_url,''),
       IFNULL(i.analysis_version,1), IFNULL(c.verification_state,''), IFNULL(i.alerted,0), IFNULL(i.revoked,0)
FROM sentiment_entity_impact i
JOIN sentiment_event_cluster c ON c.cluster_id=i.cluster_id
WHERE (c.verification_state='refuted' OR i.revoked=1)
  AND i.alerted=1
  AND i.event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL 72 HOUR)
ORDER BY i.event_time DESC LIMIT 15`)
	if err != nil {
		if !isUnknownColumnErr(err) && !isMissingTableErr(err) {
			slog.Error("feishu query refuted high-risk items failed", "err", err)
		}
		return nil, false
	}
	defer rows.Close()
	items := []HighRiskEventAlertItem{}
	for rows.Next() {
		var it HighRiskEventAlertItem
		var alertedInt, revokedInt int
		if scanErr := rows.Scan(&it.ImpactID, &it.ClusterID, &it.Symbol, &it.Market, &it.EventType, &it.Sentiment, &it.Surprise, &it.Summary, &it.RepTitle, &it.RepSource, &it.RepURL, &it.AnalysisVersion, &it.VerificationState, &alertedInt, &revokedInt); scanErr != nil {
			slog.Error("feishu scan refuted high-risk row failed", "err", scanErr)
			continue
		}
		it.Clarification = true
		it.Alerted = alertedInt != 0
		it.Revoked = revokedInt != 0
		it.VerificationState = strings.ToLower(strings.TrimSpace(it.VerificationState))
		if it.VerificationState == "" && it.Revoked {
			it.VerificationState = "revoked"
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		slog.Error("feishu iterate refuted high-risk rows failed", "err", err)
	}
	return items, true
}

func loadPreviousRisk(ctx context.Context, db *sql.DB, item HighRiskEventAlertItem) (bool, float64, bool) {
	if item.AnalysisVersion <= 1 {
		return false, 0, false
	}
	var high int
	var sentiment float64
	err := db.QueryRowContext(ctx, `
SELECT high_risk, sentiment
FROM sentiment_entity_impact_history
WHERE cluster_id=? AND symbol=? AND market=? AND analysis_version < ?
ORDER BY analysis_version DESC, create_time DESC LIMIT 1`,
		item.ClusterID, item.Symbol, item.Market, item.AnalysisVersion).Scan(&high, &sentiment)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) && !isMissingTableErr(err) && !isUnknownColumnErr(err) {
			slog.Error("feishu query previous risk history failed", "cluster_id", item.ClusterID, "symbol", item.Symbol, "err", err)
		}
		return false, 0, false
	}
	return high != 0, sentiment, true
}

func pushHighRiskEventAlertsWithSender(
	ctx context.Context,
	db *sql.DB,
	rdb *redis.Client,
	sender func(context.Context, string, map[string]interface{}) (bool, string),
) (int, error) {
	if db == nil {
		return 0, nil
	}
	query := "SELECT i.id, i.cluster_id, i.symbol, IFNULL(i.market,''), IFNULL(i.event_type,''), i.sentiment, i.surprise, IFNULL(i.summary,''), IFNULL(c.rep_title,''), IFNULL(c.rep_source,''), IFNULL(c.rep_url,''), IFNULL(i.analysis_version,1) FROM sentiment_entity_impact i JOIN sentiment_event_cluster c ON c.cluster_id=i.cluster_id WHERE i.high_risk = 1 AND i.alerted = 0 AND i.revoked = 0 AND i.event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL 24 HOUR) ORDER BY i.event_time DESC, ABS(i.surprise) DESC LIMIT 15"
	rows, err := db.QueryContext(ctx, query)
	versioned := true
	if isUnknownColumnErr(err) {
		versioned = false
		rows, err = db.QueryContext(ctx, "SELECT i.id, i.cluster_id, i.symbol, IFNULL(i.market,''), IFNULL(i.event_type,''), i.sentiment, i.surprise, IFNULL(i.summary,''), IFNULL(c.rep_title,''), IFNULL(c.rep_source,''), IFNULL(c.rep_url,'') FROM sentiment_entity_impact i JOIN sentiment_event_cluster c ON c.cluster_id=i.cluster_id WHERE i.high_risk=1 AND i.alerted=0 AND i.event_time>=DATE_SUB(UTC_TIMESTAMP(),INTERVAL 24 HOUR) ORDER BY i.event_time DESC, ABS(i.surprise) DESC LIMIT 15")
	}
	if err != nil {
		if isMissingTableErr(err) {
			return 0, nil
		}
		slog.Error("feishu query high-risk impacts failed", "err", err)
		return 0, err
	}
	items := []HighRiskEventAlertItem{}
	for rows.Next() {
		var it HighRiskEventAlertItem
		if versioned {
			err = rows.Scan(&it.ImpactID, &it.ClusterID, &it.Symbol, &it.Market, &it.EventType, &it.Sentiment, &it.Surprise, &it.Summary, &it.RepTitle, &it.RepSource, &it.RepURL, &it.AnalysisVersion)
		} else {
			err = rows.Scan(&it.ImpactID, &it.ClusterID, &it.Symbol, &it.Market, &it.EventType, &it.Sentiment, &it.Surprise, &it.Summary, &it.RepTitle, &it.RepSource, &it.RepURL)
			it.AnalysisVersion = 1
		}
		if err != nil {
			slog.Error("feishu scan high-risk impact row failed", "err", err)
			continue
		}
		it.Role = "direct"
		it.Salience = "primary"
		it.HighRisk = true
		items = append(items, it)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		slog.Error("feishu iterate high-risk impact rows failed", "err", err)
		return 0, err
	}
	_ = rows.Close()
	for i := range items {
		var role, salience, verify string
		var confidence float64
		var sourceCount int
		metaErr := db.QueryRowContext(ctx, "SELECT IFNULL(i.role,'direct'), IFNULL(i.salience,'primary'), IFNULL(i.confidence,0), IFNULL(c.source_count,1), IFNULL(c.verification_state,'') FROM sentiment_entity_impact i JOIN sentiment_event_cluster c ON c.cluster_id=i.cluster_id WHERE i.id=?", items[i].ImpactID).Scan(&role, &salience, &confidence, &sourceCount, &verify)
		if metaErr == nil {
			items[i].Role = role
			items[i].Salience = strings.ToLower(strings.TrimSpace(salience))
			items[i].Confidence = confidence
			items[i].SourceCount = sourceCount
			items[i].VerificationState = strings.ToLower(strings.TrimSpace(verify))
		} else if !errors.Is(metaErr, sql.ErrNoRows) && !isUnknownColumnErr(metaErr) && !isMissingTableErr(metaErr) {
			slog.Error("feishu load high-risk impact meta failed", "impact_id", items[i].ImpactID, "err", metaErr)
		}
		if items[i].Role == "" {
			items[i].Role = "direct"
		}
		if items[i].Salience == "" {
			items[i].Salience = "primary"
		}
		if items[i].SourceCount == 0 {
			items[i].SourceCount = 1
		}
	}
	refuted, phase4 := loadRefutedHighRiskItems(ctx, db)
	if phase4 && len(refuted) > 0 {
		items = append(items, refuted...)
	}
	if len(items) == 0 {
		return 0, nil
	}
	subs, _, err := listActiveFeishuSubscribers(ctx, db)
	if err != nil {
		slog.Error("feishu list subscribers for high-risk alerts failed", "err", err)
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}
	type userPlan struct{ red, orange, green []HighRiskEventAlertItem }
	plans := map[int64]*userPlan{}
	watches := map[int64]map[string]bool{}
	positions := map[int64]map[string]float64{}
	for _, sub := range subs {
		w, e := loadUserWatchlist(ctx, db, sub.userID)
		if e != nil {
			// Fail-closed per user: never degrade to another user's watchlist.
			return 0, e
		}
		watches[sub.userID] = w
		pos, e := loadUserPositionKeys(ctx, db, sub.userID)
		if e != nil {
			slog.Error("feishu load user positions failed", "user_id", sub.userID, "err", e)
			pos = map[string]float64{}
		}
		positions[sub.userID] = pos
		plans[sub.userID] = &userPlan{}
	}
	// Pre-compute previous risk once per impact item (not per subscriber) to prevent redundant SQL queries.
	prevRiskBlocked := map[int64]bool{}
	for _, it := range items {
		if it.Clarification {
			continue
		}
		previousHigh, previousSentiment, found := loadPreviousRisk(ctx, db, it)
		if found && !shouldRetriggerHighRisk(previousHigh, it.HighRisk, previousSentiment, it.Sentiment) {
			prevRiskBlocked[it.ImpactID] = true
		}
	}
	for _, it := range items {
		if !it.Clarification && prevRiskBlocked[it.ImpactID] {
			continue
		}
		for _, sub := range subs {
			if it.Clarification {
				if it.Alerted && (it.VerificationState == "refuted" || it.Revoked) {
					plans[sub.userID].green = append(plans[sub.userID].green, it)
				}
				continue
			}
			key := strings.ToUpper(strings.TrimSpace(it.Market)) + "|" + canonicalAlertSymbol(it.Symbol, it.Market)
			rel := 0.25
			if v, ok := positions[sub.userID][key]; ok {
				rel = v
			} else if watches[sub.userID][key] {
				rel = 1.2
			}
			userItem := it
			userItem.WatchlistHit = rel >= 1.2
			userItem.Relevance = rel
			userItem.Urgency = urgencyForEvent(userItem, rel)
			route := routeHighRisk(userItem.Urgency, userItem.RepSource, userItem.SourceCount, userItem.Role)
			switch route {
			case "P0":
				plans[sub.userID].red = append(plans[sub.userID].red, userItem)
			case "P1":
				plans[sub.userID].orange = append(plans[sub.userID].orange, userItem)
			}
		}
	}

	sent := 0
	claimed := map[string]bool{}
	claim := func(uid int64, it HighRiskEventAlertItem) bool {
		prefix := "sfp:notify:hr_event"
		if it.Clarification {
			prefix = "sfp:notify:hr_clarify"
		}
		k := fmt.Sprintf("%s:%d:u%d:v%d", prefix, it.ImpactID, uid, max(1, it.AnalysisVersion))
		if !claimAlertDedup(ctx, rdb, k, time.Now()) {
			return false
		}
		claimed[k] = true
		return true
	}

	// Atomically claim non-clarification items in DB before sending so concurrent workers never duplicate.
	dbClaimed := map[int64]bool{}
	hasAnyToSend := false
	for _, sub := range subs {
		p := plans[sub.userID]
		if len(p.red) > 0 || len(p.orange) > 0 || len(p.green) > 0 {
			hasAnyToSend = true
			break
		}
	}
	if !hasAnyToSend {
		return 0, nil
	}
	for _, it := range items {
		if it.Clarification {
			continue
		}
		var res sql.Result
		var cerr error
		if versioned {
			res, cerr = db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET alerted=1, alert_version=? WHERE id=? AND analysis_version=? AND alerted=0 AND revoked=0", it.AnalysisVersion, it.ImpactID, it.AnalysisVersion)
			if isUnknownColumnErr(cerr) {
				versioned = false
				res, cerr = db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET alerted=1 WHERE id=? AND alerted=0", it.ImpactID)
			}
		} else {
			res, cerr = db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET alerted=1 WHERE id=? AND alerted=0", it.ImpactID)
		}
		if cerr != nil {
			slog.Error("feishu claim high-risk impact failed", "impact_id", it.ImpactID, "err", cerr)
			continue
		}
		if n, _ := res.RowsAffected(); n > 0 {
			dbClaimed[it.ImpactID] = true
		}
	}

	deliveredClarifications := map[int64]bool{}
	for _, sub := range subs {
		p := plans[sub.userID]
		send := func(card map[string]interface{}) bool {
			delivered := false
			if sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != "" {
				if ok, _ := sender(ctx, sub.personalWebhook.String, card); ok {
					sent++
					delivered = true
				}
			}
			if sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != "" {
				if ok, _ := sender(ctx, sub.groupWebhook.String, card); ok {
					sent++
					delivered = true
				}
			}
			return delivered
		}
		red := make([]HighRiskEventAlertItem, 0, len(p.red))
		for _, it := range p.red {
			if dbClaimed[it.ImpactID] && claim(sub.userID, it) {
				red = append(red, it)
			}
		}
		if len(red) > 0 {
			send(buildHighRiskEventCard(red))
		}
		orange := make([]HighRiskEventAlertItem, 0, len(p.orange))
		for _, it := range p.orange {
			if dbClaimed[it.ImpactID] && claim(sub.userID, it) {
				orange = append(orange, it)
			}
		}
		if len(orange) > 0 {
			send(buildHighRiskEventCardWithTemplate(orange, "orange", "高危事件聚合摘要"))
		}
		green := make([]HighRiskEventAlertItem, 0, len(p.green))
		for _, it := range p.green {
			if claim(sub.userID, it) {
				green = append(green, it)
			}
		}
		if len(green) > 0 {
			if send(buildHighRiskClarificationCard(green)) {
				for _, it := range green {
					deliveredClarifications[it.ImpactID] = true
				}
			}
		}
	}
	for id := range deliveredClarifications {
		if _, uerr := db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET alerted=3 WHERE id=? AND alerted=1", id); uerr != nil && !isUnknownColumnErr(uerr) {
			slog.Error("feishu mark clarification alerted=3 failed", "impact_id", id, "err", uerr)
		}
	}
	if sent == 0 {
		for k := range claimed {
			releaseAlertDedup(ctx, rdb, k)
		}
		for id := range dbClaimed {
			if _, rerr := db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET alerted=0 WHERE id=? AND alerted=1", id); rerr != nil {
				slog.Error("feishu rollback high-risk claim failed", "impact_id", id, "err", rerr)
			}
		}
	}
	return sent, nil
}
