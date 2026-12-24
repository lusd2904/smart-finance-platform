package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sharedcrypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type LongbridgeConfig struct {
	ID                   int64
	UserID               int64
	AppKey               string
	AppSecret            string
	AccessToken          string
	Region               string
	Paper                bool
	TokenExpiresAt       interface{}
	TokenExpired         bool
	AutoTradeEnabled     bool
	DailyBuyRatio        float64
	MaxSymbolPositionPct float64
	UpdateTime           interface{}
}

func (d *DB) LoadLongbridgeCreds(ctx context.Context, userID int64, credKey, jwtSecret, appEnv string) (tradeexec.Creds, error) {
	var appKey, secret, token, region sql.NullString
	err := d.sql.QueryRowContext(ctx, `
SELECT app_key, app_secret, access_token, region
FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(&appKey, &secret, &token, &region)
	if err == sql.ErrNoRows {
		return tradeexec.Creds{UserID: int(userID), Source: "none"}, nil
	}
	if err != nil {
		return tradeexec.Creds{}, err
	}
	creds := tradeexec.DecodeLongbridgeCreds(int(userID), appKey.String, secret.String, token.String, region.String, credKey, jwtSecret, appEnv)
	return creds, nil
}

func (d *DB) GetLongbridgeConfig(ctx context.Context, userID int64, credKey, jwtSecret, appEnv string) (LongbridgeConfig, error) {
	var id int64
	var appKey, secret, token, region, autoEnabled sql.NullString
	var ratio, pct sql.NullFloat64
	var updateTime sql.NullTime
	err := d.sql.QueryRowContext(ctx, `
SELECT id, app_key, app_secret, access_token, region, auto_trade_enabled, daily_buy_ratio, max_symbol_position_pct, update_time
FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(
		&id, &appKey, &secret, &token, &region, &autoEnabled, &ratio, &pct, &updateTime)
	if err == sql.ErrNoRows {
		return LongbridgeConfig{UserID: userID, Region: "cn", DailyBuyRatio: 0.20, MaxSymbolPositionPct: 0.10}, nil
	}
	if err != nil {
		return LongbridgeConfig{}, err
	}
	rawToken := tradeexec.NormalizeAccessToken(tradeexec.DecryptOrRaw(token.String, credKey, jwtSecret, appEnv))
	regionVal := defaultStr(sqlStr(region), "cn")
	paper := tradeexec.IsPaperAccount(tradeexec.Creds{Region: regionVal, AccessToken: rawToken})
	var tokenExpiresAt interface{}
	tokenExpired := false
	if exp, ok := parseLongbridgeTokenExpiry(rawToken); ok {
		tokenExpiresAt = exp.In(shanghaiLoc).Format("2006-01-02 15:04:05")
		tokenExpired = !exp.After(time.Now())
	}
	return LongbridgeConfig{
		ID:                   id,
		UserID:               userID,
		AppKey:               maskSecret(tradeexec.NormalizeAppKey(sqlStr(appKey))),
		AppSecret:            maskSecret(tradeexec.DecryptOrRaw(secret.String, credKey, jwtSecret, appEnv)),
		AccessToken:          maskSecret(rawToken),
		Region:               regionVal,
		Paper:                paper,
		TokenExpiresAt:       tokenExpiresAt,
		TokenExpired:         tokenExpired,
		AutoTradeEnabled:     sqlStr(autoEnabled) == "1",
		DailyBuyRatio:        nullFloatDefault(ratio, 0.20),
		MaxSymbolPositionPct: nullFloatDefault(pct, 0.10),
		UpdateTime:           fmtTime(updateTime),
	}, nil
}

func parseLongbridgeTokenExpiry(rawToken string) (time.Time, bool) {
	s := tradeexec.NormalizeAccessToken(rawToken)
	if strings.HasPrefix(s, "m_") {
		s = s[2:]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return time.Time{}, false
	}
	seg := parts[1]
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		if pad := len(seg) % 4; pad > 0 {
			seg += strings.Repeat("=", 4-pad)
		}
		b, err = base64.URLEncoding.DecodeString(seg)
		if err != nil {
			return time.Time{}, false
		}
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(b, &payload); err != nil || payload == nil {
		return time.Time{}, false
	}
	switch v := payload["exp"].(type) {
	case float64:
		if v <= 0 {
			return time.Time{}, false
		}
		return time.Unix(int64(v), 0).UTC(), true
	default:
		return time.Time{}, false
	}
}

func sqlStr(v sql.NullString) string {
	if v.Valid {
		return v.String
	}
	return ""
}

func (d *DB) SaveLongbridgeConfig(ctx context.Context, userID int64, cfg LongbridgeConfig, credKey, jwtSecret, appEnv string) error {
	appKey := tradeexec.NormalizeAppKey(strings.TrimSpace(cfg.AppKey))
	secret := strings.TrimSpace(cfg.AppSecret)
	token := strings.TrimSpace(cfg.AccessToken)
	needExisting := appKey == "" || isMasked(appKey) || secret == "" || isMasked(secret) || token == "" || isMasked(token)
	var existing rawSecrets
	if needExisting && d != nil && d.sql != nil {
		row, err := d.loadRawSecrets(ctx, userID)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		existing = row
	}
	if appKey == "" || isMasked(appKey) {
		appKey = existing.appKey
	}
	if secret == "" || isMasked(secret) {
		secret = existing.secret
	} else {
		enc, err := sharedcrypto.EncryptCredentialStrictForEnv(secret, credKey, jwtSecret, appEnv)
		if err != nil {
			return err
		}
		secret = enc
	}
	if token == "" || isMasked(token) {
		token = existing.token
	} else {
		token = tradeexec.NormalizeAccessToken(token)
		if err := tradeexec.RejectExpiredAccessToken(token); err != nil {
			return err
		}
		enc, err := sharedcrypto.EncryptCredentialStrictForEnv(token, credKey, jwtSecret, appEnv)
		if err != nil {
			return err
		}
		token = enc
	}
	region := strings.ToLower(defaultStr(cfg.Region, "cn"))
	dailyBuyRatio := tradeexec.ClampDailyBuyRatio(cfg.DailyBuyRatio)
	maxSymbolPct := tradeexec.ClampMaxSymbolPositionPct(cfg.MaxSymbolPositionPct)
	autoFlag := "0"
	if cfg.AutoTradeEnabled && strings.TrimSpace(appKey) != "" && strings.TrimSpace(token) != "" {
		autoFlag = "1"
	}
	_, err := d.sql.ExecContext(ctx, `
INSERT INTO quant_longbridge_config (user_id, app_key, app_secret, access_token, region, auto_trade_enabled, daily_buy_ratio, max_symbol_position_pct, update_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, NOW())
ON DUPLICATE KEY UPDATE app_key=VALUES(app_key), app_secret=VALUES(app_secret),
  access_token=VALUES(access_token), region=VALUES(region),
  auto_trade_enabled=VALUES(auto_trade_enabled), daily_buy_ratio=VALUES(daily_buy_ratio),
  max_symbol_position_pct=VALUES(max_symbol_position_pct), update_time=NOW()`,
		userID, appKey, secret, token, region, autoFlag, dailyBuyRatio, maxSymbolPct)
	return err
}

type rawSecrets struct {
	appKey string
	secret string
	token  string
}

func (d *DB) loadRawSecrets(ctx context.Context, userID int64) (rawSecrets, error) {
	var appKey, secret, token sql.NullString
	err := d.sql.QueryRowContext(ctx, `
SELECT app_key, app_secret, access_token FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(&appKey, &secret, &token)
	if err != nil {
		return rawSecrets{}, err
	}
	return rawSecrets{appKey: appKey.String, secret: secret.String, token: token.String}, nil
}

func (d *DB) LoadTradeSettings(ctx context.Context, userID int64) tradeexec.UserSettings {
	var appKey, token, enabled sql.NullString
	var ratio, pct sql.NullFloat64
	err := d.sql.QueryRowContext(ctx, `
SELECT app_key, access_token, auto_trade_enabled, daily_buy_ratio, max_symbol_position_pct
FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(&appKey, &token, &enabled, &ratio, &pct)
	s := tradeexec.UserSettings{
		UserID:               int(userID),
		DailyBuyRatio:        tradeexec.ClampDailyBuyRatio(tradeexec.DailyBuyPositionRatio),
		MaxSymbolPositionPct: tradeexec.DefaultMaxSymbolPositionPct,
	}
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

func (d *DB) AccountTradeReady(ctx context.Context, userID int64) (bool, string) {
	settings := d.LoadTradeSettings(ctx, userID)
	if settings.AutoTradeEnabled {
		return true, ""
	}
	var appKey, token sql.NullString
	err := d.sql.QueryRowContext(ctx, `
SELECT app_key, access_token FROM quant_longbridge_config WHERE user_id = ?`, userID).Scan(&appKey, &token)
	if err == sql.ErrNoRows || strings.TrimSpace(appKey.String) == "" || strings.TrimSpace(token.String) == "" {
		return false, "未配置长桥账户 Key，无法打开自动交易"
	}
	return false, "请先在「量化交易 / 策略配置」打开本账户自动交易"
}

func maskSecret(value string) string {
	return tradeexec.FormatSecretForLog(value)
}

func isMasked(value string) bool {
	return strings.HasPrefix(value, "****")
}

func nullFloatDefault(v sql.NullFloat64, def float64) float64 {
	if v.Valid {
		return v.Float64
	}
	return def
}

func defaultStr(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func (d *DB) ToConfigModel(cfg LongbridgeConfig) map[string]interface{} {
	return map[string]interface{}{
		"id": cfg.ID, "userId": cfg.UserID, "appKey": cfg.AppKey,
		"appSecret": cfg.AppSecret, "accessToken": cfg.AccessToken, "region": cfg.Region,
		"paper": cfg.Paper, "tokenExpiresAt": cfg.TokenExpiresAt, "tokenExpired": cfg.TokenExpired,
		"autoTradeEnabled": cfg.AutoTradeEnabled, "dailyBuyRatio": cfg.DailyBuyRatio,
		"maxSymbolPositionPct": cfg.MaxSymbolPositionPct, "updateTime": cfg.UpdateTime,
	}
}

func (d *DB) ListConfiguredLongbridgeUsers(ctx context.Context) ([]int64, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT user_id FROM quant_longbridge_config
WHERE app_key IS NOT NULL AND app_key != '' AND access_token IS NOT NULL AND access_token != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (d *DB) UpdateDailyListAuto(ctx context.Context, listID int64, enabled bool) error {
	flag := "0"
	if enabled {
		flag = "1"
	}
	_, err := d.sql.ExecContext(ctx, `UPDATE quant_daily_list SET auto_enabled = ?, update_time = NOW() WHERE list_id = ?`, flag, listID)
	return err
}

func (d *DB) SetDailyListItemAuto(ctx context.Context, listID int64, itemIDs []int64, enabled bool) error {
	flag := "0"
	if enabled {
		flag = "1"
	}
	if len(itemIDs) == 0 {
		_, err := d.sql.ExecContext(ctx, `UPDATE quant_daily_list_item SET auto_trade = ?, update_time = NOW() WHERE list_id = ?`, flag, listID)
		return err
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]interface{}, 0, len(itemIDs)+2)
	args = append(args, flag)
	for _, id := range itemIDs {
		args = append(args, id)
	}
	args = append(args, listID)
	_, err := d.sql.ExecContext(ctx, fmt.Sprintf(`
UPDATE quant_daily_list_item SET auto_trade = ?, update_time = NOW()
WHERE item_id IN (%s) AND list_id = ?`, placeholders), args...)
	return err
}

func (d *DB) AddQuantWatchlistSymbol(ctx context.Context, userID int64, symbol, market, note string) error {
	_, err := d.sql.ExecContext(ctx, `
INSERT INTO quant_watchlist (user_id, symbol, market, note, enabled, create_time, update_time)
VALUES (?, ?, ?, ?, '1', NOW(), NOW())
ON DUPLICATE KEY UPDATE enabled='1', note=VALUES(note), update_time=NOW()`,
		userID, strings.ToUpper(symbol), strings.ToUpper(market), note)
	return err
}

func (d *DB) GetDailyListItem(ctx context.Context, itemID, userID int64) (map[string]interface{}, error) {
	var listID int64
	var symbol, market, status, side, selected, autoTrade string
	var price sql.NullFloat64
	var orderID, errText sql.NullString
	var quantity sql.NullInt64
	err := d.sql.QueryRowContext(ctx, `
SELECT i.list_id, i.symbol, i.market, i.status, i.side, i.selected, i.auto_trade, i.price, i.order_id, i.error, i.quantity
FROM quant_daily_list_item i
JOIN quant_daily_list l ON l.list_id = i.list_id
WHERE i.item_id = ? AND l.user_id = ?`, itemID, userID).Scan(
		&listID, &symbol, &market, &status, &side, &selected, &autoTrade, &price, &orderID, &errText, &quantity)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"itemId": itemID, "listId": listID, "symbol": symbol, "market": market,
		"status": status, "side": side, "selected": selected, "autoTrade": autoTrade,
		"price": nullFloat(price), "orderId": nullStr(orderID), "error": nullStr(errText),
		"quantity": nullInt(quantity),
	}, nil
}

func (d *DB) ClaimDailyListItem(ctx context.Context, itemID, userID int64) (bool, error) {
	res, err := d.sql.ExecContext(ctx, `
UPDATE quant_daily_list_item i
JOIN quant_daily_list l ON l.list_id = i.list_id
SET i.status = 'submitting', i.selected = '1', i.update_time = NOW()
WHERE i.item_id = ? AND l.user_id = ? AND i.status IN ('listed', 'queued', 'rejected')`,
		itemID, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (d *DB) UpdateDailyListItem(ctx context.Context, itemID int64, status string, orderID, errText string, qty int) error {
	_, err := d.sql.ExecContext(ctx, `
UPDATE quant_daily_list_item SET status = ?, order_id = ?, error = ?, quantity = ?, selected = '1', update_time = NOW()
WHERE item_id = ?`, status, nullString(orderID), nullString(errText), qty, itemID)
	return err
}

func (d *DB) LatestOpenDailyListID(ctx context.Context, userID int64) (int64, string, error) {
	var listID int64
	var status string
	err := d.sql.QueryRowContext(ctx, `
SELECT list_id, status FROM quant_daily_list WHERE user_id = ? ORDER BY trade_date DESC, list_id DESC LIMIT 1`, userID).Scan(&listID, &status)
	if err == sql.ErrNoRows {
		return 0, "", fmt.Errorf("没有可交易的次日清单")
	}
	if status != "open" {
		return 0, "", fmt.Errorf("没有可交易的次日清单")
	}
	return listID, status, err
}

func nullString(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func haltDBKeys(redisKey string) (primary, alt string) {
	k := strings.TrimSpace(redisKey)
	if k == sharedhalt.GlobalKey {
		return "global", sharedhalt.GlobalKey
	}
	if strings.HasPrefix(k, sharedhalt.GlobalKey+":") {
		return strings.TrimPrefix(k, sharedhalt.GlobalKey+":"), k
	}
	return k, ""
}

// ReadHaltState reads durable global/per-user trading halt state from MySQL trade_halt_state.
// Any DB error other than sql.ErrNoRows is returned so ReadFailClosedWithDB fails closed.
func (d *DB) ReadHaltState(ctx context.Context, key string) (sharedhalt.State, bool, error) {
	if d == nil || d.sql == nil {
		return sharedhalt.State{}, false, errors.New("halt db is nil")
	}
	primary, alt := haltDBKeys(key)
	var (
		halted               int
		reason, byUser, atTS sql.NullString
		err                  error
	)
	if alt != "" && alt != primary {
		err = d.sql.QueryRowContext(ctx, `
SELECT halted, IFNULL(reason,''), IFNULL(by_user,''), IFNULL(DATE_FORMAT(updated_at,'%Y-%m-%d %H:%i:%s'),'')
FROM trade_halt_state
WHERE halt_key IN (?, ?)
ORDER BY halted DESC, updated_at DESC
LIMIT 1`, primary, alt).Scan(&halted, &reason, &byUser, &atTS)
	} else {
		err = d.sql.QueryRowContext(ctx, `
SELECT halted, IFNULL(reason,''), IFNULL(by_user,''), IFNULL(DATE_FORMAT(updated_at,'%Y-%m-%d %H:%i:%s'),'')
FROM trade_halt_state
WHERE halt_key = ?
LIMIT 1`, primary).Scan(&halted, &reason, &byUser, &atTS)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return sharedhalt.State{}, false, nil
	}
	if err != nil {
		return sharedhalt.State{}, false, err
	}
	return sharedhalt.State{
		Halted: halted != 0,
		Reason: strings.TrimSpace(reason.String),
		By:     strings.TrimSpace(byUser.String),
		At:     strings.TrimSpace(atTS.String),
	}, true, nil
}

func sentimentGuardAliases(symbol, market string) []string {
	code, mkt := tradeexec.ParseSymbolMarket(symbol, market)
	mkt = tradeexec.NormalizeMarket(mkt)
	seen := map[string]struct{}{}
	out := make([]string, 0, 8)
	add := func(v string) {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	for _, a := range symnorm.Aliases(symbol, mkt) {
		add(a)
	}
	add(symbol)
	add(code)
	add(tradeexec.ToLongbridgeSymbol(code, mkt))
	return out
}

// CheckSentimentGuard blocks BUY orders when an enabled sentiment_guard rule exists
// and either a 24h high-risk entity impact event or a negative 72h sentiment score triggers.
// Risk table/query errors fail closed (except exact MySQL 1146 missing optional tables).
func (d *DB) CheckSentimentGuard(ctx context.Context, userID int64, symbol, market string) (bool, string) {
	if d == nil || d.sql == nil || strings.TrimSpace(symbol) == "" {
		return false, ""
	}
	_, parsedMkt := tradeexec.ParseSymbolMarket(symbol, market)
	mkt := tradeexec.NormalizeMarket(parsedMkt)
	cands := sentimentGuardAliases(symbol, mkt)
	if len(cands) == 0 {
		return false, ""
	}
	candSet := make(map[string]struct{}, len(cands))
	for _, c := range cands {
		candSet[c] = struct{}{}
	}

	rows, err := d.sql.QueryContext(ctx, `
SELECT rule_name, IFNULL(symbol,''), threshold
FROM plat_risk_rule
WHERE LOWER(TRIM(rule_type)) IN ('sentiment', 'sentiment_guard', 'negative_sentiment')
  AND enabled = '1' AND threshold > 0
  AND (user_id = 0 OR user_id = ?)`, userID)
	if err != nil {
		if IsMySQLMissingTable(err) {
			return false, ""
		}
		return true, "舆情风控规则校验异常(Fail-Closed)"
	}
	defer rows.Close()

	minThr := 0.0
	minName := ""
	for rows.Next() {
		var rName, rSym string
		var thr float64
		if scanErr := rows.Scan(&rName, &rSym, &thr); scanErr != nil {
			return true, "舆情风控规则解析异常(Fail-Closed)"
		}
		if thr <= 0 {
			continue
		}
		rSymU := strings.ToUpper(strings.TrimSpace(rSym))
		if rSymU != "" {
			if _, ok := candSet[rSymU]; !ok {
				continue
			}
		}
		if minThr == 0 || thr < minThr {
			minThr = thr
			minName = strings.TrimSpace(rName)
			if minName == "" {
				minName = "舆情熔断"
			}
		}
	}
	if err := rows.Err(); err != nil {
		return true, "舆情风控规则读取异常(Fail-Closed)"
	}
	_ = rows.Close()
	if minThr <= 0 {
		return false, ""
	}

	ph := strings.TrimSuffix(strings.Repeat("?,", len(cands)), ",")
	symArgs := make([]interface{}, 0, len(cands))
	for _, c := range cands {
		symArgs = append(symArgs, c)
	}

	// 1. 24h high-risk event fast circuit
	var evType, evSummary string
	var evSent, evSurp float64
	highConds := []string{
		"high_risk = 1",
		"revoked = 0",
		"event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR)",
		"symbol IN (" + ph + ")",
	}
	highArgs := append([]interface{}{}, symArgs...)
	if mkt != "" {
		highConds = append(highConds, "market IN ('', ?)")
		highArgs = append(highArgs, mkt)
	}
	highQ := `SELECT IFNULL(event_type,''), IFNULL(summary,''), IFNULL(sentiment,0), IFNULL(surprise,0) FROM sentiment_entity_impact WHERE ` + strings.Join(highConds, " AND ") + ` ORDER BY event_time DESC, ABS(surprise) DESC LIMIT 1`
	hErr := d.sql.QueryRowContext(ctx, highQ, highArgs...).Scan(&evType, &evSummary, &evSent, &evSurp)
	if IsMySQLUnknownColumn(hErr) {
		legacyHighQ := `SELECT IFNULL(event_type,''), IFNULL(summary,''), IFNULL(sentiment,0), IFNULL(surprise,0) FROM sentiment_entity_impact WHERE high_risk = 1 AND event_time >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 24 HOUR) AND symbol IN (` + ph + `) ORDER BY event_time DESC LIMIT 1`
		hErr = d.sql.QueryRowContext(ctx, legacyHighQ, symArgs...).Scan(&evType, &evSummary, &evSent, &evSurp)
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
	if !errors.Is(hErr, sql.ErrNoRows) && !IsMySQLMissingTable(hErr) {
		return true, "高危舆情事件校验异常(Fail-Closed)"
	}

	// 2. 72h symbol sentiment score check
	var score float64
	var cnt int
	var lastTitle string
	sentConds := []string{
		"as_of >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)",
		"symbol IN (" + ph + ")",
	}
	sentArgs := append([]interface{}{}, symArgs...)
	if mkt != "" {
		sentConds = append(sentConds, "market IN ('', ?)")
		sentArgs = append(sentArgs, mkt)
	}
	sentQ := `SELECT score, IFNULL(news_count,0), IFNULL(last_title,'') FROM algo_symbol_sentiment WHERE ` + strings.Join(sentConds, " AND ") + ` ORDER BY as_of DESC LIMIT 1`
	qerr := d.sql.QueryRowContext(ctx, sentQ, sentArgs...).Scan(&score, &cnt, &lastTitle)
	if IsMySQLUnknownColumn(qerr) {
		legacySentQ := `SELECT score, IFNULL(news_count,0), IFNULL(last_title,'') FROM algo_symbol_sentiment WHERE as_of >= DATE_SUB(CURDATE(), INTERVAL 3 DAY) AND symbol IN (` + ph + `) ORDER BY as_of DESC LIMIT 1`
		qerr = d.sql.QueryRowContext(ctx, legacySentQ, symArgs...).Scan(&score, &cnt, &lastTitle)
	}
	if qerr == nil {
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
	if !errors.Is(qerr, sql.ErrNoRows) && !IsMySQLMissingTable(qerr) {
		return true, "负面舆情分校验异常(Fail-Closed)"
	}
	return false, ""
}

// LoadTodayLocalBuyRecords loads same-day local DB buy orders (daily list, manual intents,
// and auto-trade decisions) so daily exposure checks merge broker + local channels consistently.
func (d *DB) LoadTodayLocalBuyRecords(ctx context.Context, userID, excludeDailyListItemID int64) ([]tradeexec.LocalBuyRecord, error) {
	if d == nil || d.sql == nil || userID <= 0 {
		return nil, nil
	}
	minStart, _, _, _ := tradeexec.TodayDecisionWindowUTCArgs()
	records := make([]tradeexec.LocalBuyRecord, 0)

	// 1. quant_daily_list_item (excluding current item being submitted)
	if rows, err := d.sql.QueryContext(ctx, `
SELECT list_id, item_id, symbol, market, side, status, IFNULL(quantity,0), IFNULL(price,0), IFNULL(order_id,'')
FROM quant_daily_list_item
WHERE user_id = ? AND item_id <> ? AND update_time >= ? AND status IN ('submitting','submitted','filled','unknown')`,
		userID, excludeDailyListItemID, minStart); err != nil {
		if !IsMySQLMissingTable(err) {
			return nil, err
		}
	} else {
		for rows.Next() {
			var listID, itemID int64
			var sym, mkt, side, status, oid string
			var qty, price float64
			if scanErr := rows.Scan(&listID, &itemID, &sym, &mkt, &side, &status, &qty, &price, &oid); scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			records = append(records, tradeexec.LocalBuyRecord{
				Source:        "daily_list",
				OrderID:       oid,
				ClientOrderID: fmt.Sprintf("dl_%d_%d", listID, itemID),
				Symbol:        sym,
				Market:        mkt,
				Side:          side,
				Status:        status,
				Quantity:      qty,
				Price:         price,
			})
		}
		iterErr := rows.Err()
		rows.Close()
		if iterErr != nil {
			return nil, iterErr
		}
	}

	// 2. trade_order_intent (manual / reconciled intents)
	if rows, err := d.sql.QueryContext(ctx, `
SELECT client_order_id, IFNULL(broker_order_id,''), symbol, market, side, status, IFNULL(quantity,0), IFNULL(price,0)
FROM trade_order_intent
WHERE user_id = ? AND create_time >= ? AND status IN ('pending','submitting','submitted','confirmed','unknown')`,
		userID, minStart); err != nil {
		if !IsMySQLMissingTable(err) {
			return nil, err
		}
	} else {
		for rows.Next() {
			var cid, oid, sym, mkt, side, status string
			var qty, price float64
			if scanErr := rows.Scan(&cid, &oid, &sym, &mkt, &side, &status, &qty, &price); scanErr != nil {
				rows.Close()
				return nil, scanErr
			}
			records = append(records, tradeexec.LocalBuyRecord{
				Source:        "manual_intent",
				OrderID:       oid,
				ClientOrderID: cid,
				Symbol:        sym,
				Market:        mkt,
				Side:          side,
				Status:        status,
				Quantity:      qty,
				Price:         price,
			})
		}
		iterErr := rows.Err()
		rows.Close()
		if iterErr != nil {
			return nil, iterErr
		}
	}
	return records, nil
}
