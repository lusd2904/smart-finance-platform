package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/timeutil"
)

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
	ratingAlertsSent, _ := PushRatingChangeAlerts(ctx, s.db)
	if !timeutil.IsCNTradingDay(time.Now()) {
		return map[string]interface{}{"skipped": true, "reason": "non_trading_day", "ratingAlertsSent": ratingAlertsSent}, nil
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
	return map[string]interface{}{"skipped": false, "sent": sent, "silent": silent, "ratingAlertsSent": ratingAlertsSent}, nil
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

	alertRows, err := db.QueryContext(ctx, `
SELECT w.user_id, w.symbol, w.market, COALESCE(NULLIF(w.name,''), NULLIF(ss.name,''), w.symbol),
       ss.score, COALESCE(ss.news_count, 0), COALESCE(ss.last_title, ''), COALESCE(ev.max_ratio, 0)
FROM market_watchlist w
JOIN (
  SELECT symbol, market, MAX(as_of) AS max_as_of
  FROM algo_symbol_sentiment
  WHERE as_of >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)
  GROUP BY symbol, market
) latest ON latest.symbol = w.symbol AND latest.market = w.market
JOIN algo_symbol_sentiment ss ON ss.symbol = latest.symbol AND ss.market = latest.market AND ss.as_of = latest.max_as_of
LEFT JOIN (
  SELECT symbol, market, MAX(ratio) AS max_ratio
  FROM algo_news_event
  WHERE day >= DATE_SUB(CURDATE(), INTERVAL 1 DAY)
  GROUP BY symbol, market
) ev ON ev.symbol = w.symbol AND ev.market = w.market
WHERE w.enabled = '1'
  AND (ss.score <= -50 OR (COALESCE(ev.max_ratio, 0) >= 3.0 AND ss.score <= -20))
ORDER BY ss.score ASC`)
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
		return 0, err
	}
	items := []RatingChangeAlertItem{}
	for rows.Next() {
		var it RatingChangeAlertItem
		if rows.Scan(&it.ID, &it.Symbol, &it.VersionNo, &it.OldRating, &it.NewRating, &it.OldScore, &it.NewScore, &it.Direction, &it.TriggerType, &it.ChangeTime) == nil {
			items = append(items, it)
		}
	}
	rErr := rows.Err()
	_ = rows.Close()
	if rErr != nil {
		return 0, rErr
	}
	if len(items) == 0 {
		return 0, nil
	}
	subs, _, err := listActiveFeishuSubscribers(ctx, db)
	if err != nil {
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}
	card := buildRatingChangeCard(items)
	sent := 0
	for _, sub := range subs {
		if sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != "" {
			if ok, _ := sender(ctx, sub.personalWebhook.String, card); ok {
				sent++
			}
		}
		if sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != "" {
			if ok, _ := sender(ctx, sub.groupWebhook.String, card); ok {
				sent++
			}
		}
	}
	if sent > 0 {
		ph := strings.Repeat("?,", len(items))
		ph = ph[:len(ph)-1]
		args := make([]interface{}, len(items))
		for i, it := range items {
			args[i] = it.ID
		}
		_, _ = db.ExecContext(ctx, "UPDATE algo_rating_change SET notified = 1, update_time = NOW() WHERE id IN ("+ph+")", args...)
	}
	return sent, nil
}

// HighRiskEventAlertItem represents a newly detected severe negative corporate event impact.
type HighRiskEventAlertItem struct {
	ImpactID        int64
	ClusterID       int64
	AnalysisVersion int
	Symbol          string
	Market          string
	EventType       string
	Sentiment       float64
	Surprise        float64
	RepTitle        string
	RepSource       string
	RepURL          string
	Summary         string
	WatchlistHit    bool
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

func buildHighRiskEventCard(items []HighRiskEventAlertItem) map[string]interface{} {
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
		if strings.TrimSpace(it.RepURL) != "" {
			line += fmt.Sprintf(" ([原文](%s))", it.RepURL)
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
				"title":    map[string]interface{}{"tag": "plain_text", "content": "高危负面事件即时预警"},
				"template": "red",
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

// PushHighRiskEventAlerts sends immediate red Feishu alerts for newly detected high-risk
// cluster entity impacts (e.g. regulatory_probe / delisting_risk / earnings_miss).
func PushHighRiskEventAlerts(ctx context.Context, db *sql.DB, rdb *redis.Client) (int, error) {
	return pushHighRiskEventAlertsWithSender(ctx, db, rdb, postWebhook)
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
	query := `
SELECT i.id, i.cluster_id, i.symbol, IFNULL(i.market,''), IFNULL(i.event_type,''),
       i.sentiment, i.surprise, IFNULL(i.summary,''),
       IFNULL(c.rep_title,''), IFNULL(c.rep_source,''), IFNULL(c.rep_url,''), IFNULL(i.analysis_version,1)
FROM sentiment_entity_impact i
JOIN sentiment_event_cluster c ON c.cluster_id = i.cluster_id
WHERE i.high_risk = 1
  AND i.alerted = 0
  AND i.revoked = 0
  AND i.event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)
ORDER BY i.event_time DESC, ABS(i.surprise) DESC
LIMIT 15`
	rows, err := db.QueryContext(ctx, query)
	versionColumns := true
	if isUnknownColumnErr(err) {
		versionColumns = false
		rows, err = db.QueryContext(ctx, `
SELECT i.id, i.cluster_id, i.symbol, IFNULL(i.market,''), IFNULL(i.event_type,''),
       i.sentiment, i.surprise, IFNULL(i.summary,''),
       IFNULL(c.rep_title,''), IFNULL(c.rep_source,''), IFNULL(c.rep_url,'')
FROM sentiment_entity_impact i
JOIN sentiment_event_cluster c ON c.cluster_id = i.cluster_id
WHERE i.high_risk = 1 AND i.alerted = 0
  AND i.event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)
ORDER BY i.event_time DESC, ABS(i.surprise) DESC LIMIT 15`)
	}
	if err != nil {
		if strings.Contains(err.Error(), "1146") {
			err = nil
		}
		return 0, err
	}
	items := []HighRiskEventAlertItem{}
	for rows.Next() {
		var it HighRiskEventAlertItem
		var scanErr error
		if versionColumns {
			scanErr = rows.Scan(
				&it.ImpactID, &it.ClusterID, &it.Symbol, &it.Market, &it.EventType,
				&it.Sentiment, &it.Surprise, &it.Summary,
				&it.RepTitle, &it.RepSource, &it.RepURL, &it.AnalysisVersion)
		} else {
			scanErr = rows.Scan(&it.ImpactID, &it.ClusterID, &it.Symbol, &it.Market, &it.EventType,
				&it.Sentiment, &it.Surprise, &it.Summary, &it.RepTitle, &it.RepSource, &it.RepURL)
			it.AnalysisVersion = 1
		}
		if scanErr == nil {
			items = append(items, it)
		}
	}
	rErr := rows.Err()
	_ = rows.Close()
	if rErr != nil {
		return 0, rErr
	}
	if len(items) == 0 {
		return 0, nil
	}

	subs, _, err := listActiveFeishuSubscribers(ctx, db)
	if err != nil {
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}

	watched := map[string]bool{}
	wRows, wErr := db.QueryContext(ctx, `SELECT DISTINCT UPPER(market), UPPER(symbol) FROM market_watchlist WHERE enabled='1'`)
	if wErr != nil && isUnknownColumnErr(wErr) {
		wRows, wErr = db.QueryContext(ctx, `SELECT DISTINCT '', UPPER(symbol) FROM market_watchlist WHERE enabled='1'`)
	}
	if wErr == nil {
		for wRows.Next() {
			var market, sym string
			if wRows.Scan(&market, &sym) == nil {
				market = strings.ToUpper(strings.TrimSpace(market))
				sym = strings.ToUpper(strings.TrimSpace(sym))
				watched[market+"|"+sym] = true
				watched[market+"|"+canonicalAlertSymbol(sym, market)] = true
			}
		}
		_ = wRows.Close()
	}
	for idx := range items {
		symU := strings.ToUpper(strings.TrimSpace(items[idx].Symbol))
		mkt := strings.ToUpper(strings.TrimSpace(items[idx].Market))
		canon := canonicalAlertSymbol(symU, mkt)
		items[idx].WatchlistHit = watched[mkt+"|"+symU] || watched[mkt+"|"+canon] || watched["|"+symU] || watched["|"+canon]
	}

	if rdb != nil {
		filtered := make([]HighRiskEventAlertItem, 0, len(items))
		now := time.Now()
		for _, it := range items {
			dkey := fmt.Sprintf("sfp:notify:hr_event:%d:v%d", it.ImpactID, max(1, it.AnalysisVersion))
			if claimAlertDedup(ctx, rdb, dkey, now) {
				filtered = append(filtered, it)
			}
		}
		items = filtered
		if len(items) == 0 {
			return 0, nil
		}
	}

	card := buildHighRiskEventCard(items)
	sent := 0
	for _, sub := range subs {
		if sub.personalEnabled == "1" && sub.personalWebhook.Valid && sub.personalWebhook.String != "" {
			if ok, _ := sender(ctx, sub.personalWebhook.String, card); ok {
				sent++
			}
		}
		if sub.groupEnabled == "1" && sub.groupWebhook.Valid && sub.groupWebhook.String != "" {
			if ok, _ := sender(ctx, sub.groupWebhook.String, card); ok {
				sent++
			}
		}
	}
	if sent > 0 {
		ph := strings.Repeat("?,", len(items))
		ph = ph[:len(ph)-1]
		args := make([]interface{}, len(items))
		for i, it := range items {
			args[i] = it.ImpactID
		}
		if versionColumns {
			for _, it := range items {
				if _, uerr := db.ExecContext(ctx, `UPDATE sentiment_entity_impact SET alerted=1, alert_version=? WHERE id=? AND analysis_version=? AND revoked=0`, it.AnalysisVersion, it.ImpactID, it.AnalysisVersion); isUnknownColumnErr(uerr) {
					_, _ = db.ExecContext(ctx, `UPDATE sentiment_entity_impact SET alerted=1 WHERE id=?`, it.ImpactID)
				}
			}
		} else {
			_, _ = db.ExecContext(ctx, "UPDATE sentiment_entity_impact SET alerted = 1 WHERE id IN ("+ph+")", args...)
		}
	} else if rdb != nil {
		for _, it := range items {
			releaseAlertDedup(ctx, rdb, fmt.Sprintf("sfp:notify:hr_event:%d:v%d", it.ImpactID, max(1, it.AnalysisVersion)))
		}
	}
	return sent, nil
}
