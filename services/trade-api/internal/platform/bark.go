package platform

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	sharedcrypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/timeutil"
)

const (
	DefaultBarkServerURL = "https://api.day.app"
	DefaultBarkMarkets   = "CN,HK,US"
	barkDefaultLogLimit  = 30
	barkMaxLogLimit      = 100
)

var (
	barkSoundRE     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	barkMarketOrder = []string{"CN", "HK", "US"}
	barkMarketSet   = map[string]bool{"CN": true, "HK": true, "US": true}
)

type BarkSub struct {
	SubID             int
	UserID            int
	Enabled           string
	ServerURL         string
	DeviceKey         sql.NullString
	Markets           string
	EnablePremarket   string
	EnableCloseReview string
	EnableRiskAlert   string
	EnableOpsAlert    string
	QuietUSClose      string
	Sound             string
	LastError         sql.NullString
	UpdateTime        sql.NullTime
}

type BarkConfigView struct {
	SubID             int    `json:"subId,omitempty"`
	UserID            int    `json:"userId,omitempty"`
	Enabled           bool   `json:"enabled"`
	ServerURL         string `json:"serverUrl"`
	DeviceKey         string `json:"deviceKey"`
	HasDeviceKey      bool   `json:"hasDeviceKey"`
	Markets           string `json:"markets"`
	EnablePremarket   bool   `json:"enablePremarket"`
	EnableCloseReview bool   `json:"enableCloseReview"`
	EnableRiskAlert   bool   `json:"enableRiskAlert"`
	EnableOpsAlert    bool   `json:"enableOpsAlert"`
	QuietUSClose      bool   `json:"quietUsClose"`
	Sound             string `json:"sound"`
	LastError         string `json:"lastError,omitempty"`
	UpdateTime        string `json:"updateTime,omitempty"`
}

type BarkTestResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	LogID   int64  `json:"logId,omitempty"`
}

type BarkPushLog struct {
	ID         int64
	UserID     int
	Market     string
	Slot       string
	TradeDate  string
	DedupKey   string
	Title      string
	Subtitle   string
	Body       string
	Level      string
	Status     string
	ErrorMsg   string
	CreateTime string
}

type BarkPushLogView struct {
	ID         int64  `json:"id"`
	Market     string `json:"market"`
	Slot       string `json:"slot"`
	TradeDate  string `json:"tradeDate"`
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle"`
	Body       string `json:"body"`
	Level      string `json:"level"`
	Status     string `json:"status"`
	ErrorMsg   string `json:"errorMsg,omitempty"`
	CreateTime string `json:"createTime"`
}

type BarkPushLogPage struct {
	Items []BarkPushLogView `json:"items"`
	Total int               `json:"total"`
	Page  int               `json:"page"`
	Limit int               `json:"limit"`
}

type barkPushPayload struct {
	DeviceKey string `json:"device_key"`
	Title     string `json:"title"`
	Subtitle  string `json:"subtitle"`
	Body      string `json:"body"`
	Group     string `json:"group"`
	Level     string `json:"level"`
	URL       string `json:"url,omitempty"`
	Sound     string `json:"sound"`
	IsArchive int    `json:"isArchive"`
}

// ValidateBarkServerURL validates and normalizes a Bark server base URL:
// empty defaults to https://api.day.app; must be https:// with no userinfo,
// query, or fragment; rejects localhost, internal/metadata hosts, and
// private/loopback/link-local/CGNAT IPs.
func ValidateBarkServerURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultBarkServerURL, nil
	}
	if len(trimmed) > 255 {
		return "", httpx.NewPublicError("Bark 服务地址长度不能超过 255 个字符")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", httpx.NewPublicError("Bark 服务地址不能包含空白字符")
	}
	if strings.Contains(trimmed, "?") || strings.Contains(trimmed, "#") {
		return "", httpx.NewPublicError("Bark 服务地址不允许包含查询参数或片段标识")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", httpx.NewPublicError("Bark 服务地址格式不正确")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", httpx.NewPublicError("Bark 服务地址仅支持 https:// 协议")
	}
	if u.User != nil {
		return "", httpx.NewPublicError("Bark 服务地址不允许包含用户信息")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", httpx.NewPublicError("Bark 服务地址不允许包含查询参数或片段标识")
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "" {
		return "", httpx.NewPublicError("Bark 服务地址缺少有效域名")
	}
	if host == "localhost" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		host == "metadata.google.internal" ||
		host == "metadata.goog" {
		return "", httpx.NewPublicError("Bark 服务地址不允许指向本机或内网域名")
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedIP(ip) {
		return "", httpx.NewPublicError("Bark 服务地址不允许指向私网、回环或元数据 IP")
	}
	if strings.Contains(u.Path, "..") {
		return "", httpx.NewPublicError("Bark 服务地址路径不合法")
	}
	cleanPath := strings.TrimRight(u.Path, "/")
	cleaned := "https://" + strings.ToLower(u.Host) + cleanPath
	if len(cleaned) > 255 {
		return "", httpx.NewPublicError("Bark 服务地址长度不能超过 255 个字符")
	}
	if _, verr := httpx.ValidatePublicURL(cleaned); verr != nil {
		return "", httpx.NewPublicError("Bark 服务地址不合法或指向受限网络地址")
	}
	return cleaned, nil
}

// NormalizeBarkMarkets validates and normalizes a subset of CN,HK,US in canonical order.
func NormalizeBarkMarkets(raw interface{}) (string, error) {
	if raw == nil {
		return DefaultBarkMarkets, nil
	}
	var tokens []string
	switch v := raw.(type) {
	case string:
		for _, p := range strings.Split(v, ",") {
			if t := strings.ToUpper(strings.TrimSpace(p)); t != "" {
				tokens = append(tokens, t)
			}
		}
	case []string:
		for _, p := range v {
			if t := strings.ToUpper(strings.TrimSpace(p)); t != "" {
				tokens = append(tokens, t)
			}
		}
	case []interface{}:
		for _, item := range v {
			if t := strings.ToUpper(strings.TrimSpace(str(item))); t != "" {
				tokens = append(tokens, t)
			}
		}
	default:
		return "", httpx.NewPublicError("订阅市场格式无效，仅支持 CN,HK,US 子集")
	}
	if len(tokens) == 0 {
		return DefaultBarkMarkets, nil
	}
	picked := map[string]bool{}
	for _, tok := range tokens {
		if !barkMarketSet[tok] {
			return "", httpx.NewPublicError("订阅市场仅支持 CN、HK、US")
		}
		picked[tok] = true
	}
	ordered := make([]string, 0, len(picked))
	for _, m := range barkMarketOrder {
		if picked[m] {
			ordered = append(ordered, m)
		}
	}
	return strings.Join(ordered, ","), nil
}

// ValidateBarkSound validates optional Bark notification sound name.
func ValidateBarkSound(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !barkSoundRE.MatchString(s) {
		return "", httpx.NewPublicError("提示音名称仅支持字母、数字、点、下划线和短横线（最长 64 字符）")
	}
	return s, nil
}

// MaskBarkDeviceKey masks a plaintext device key as "****<last4>" (or "****" if <= 4 runes).
func MaskBarkDeviceKey(plain string) string {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return ""
	}
	rs := []rune(trimmed)
	if len(rs) <= 4 {
		return "****"
	}
	return "****" + string(rs[len(rs)-4:])
}

func validateBarkDeviceKeyPlain(plain string) error {
	if len(plain) > 256 {
		return httpx.NewPublicError("Bark Device Key 长度不能超过 256 个字符")
	}
	if strings.ContainsAny(plain, " \t\r\n/?#&") {
		return httpx.NewPublicError("Bark Device Key 包含非法字符，请仅填写设备 Key 本身")
	}
	for _, r := range plain {
		if r < 0x20 || r == 0x7f {
			return httpx.NewPublicError("Bark Device Key 包含非法控制字符")
		}
	}
	return nil
}

func sanitizeBarkError(raw, deviceKey string) string {
	msg := strings.TrimSpace(raw)
	if dk := strings.TrimSpace(deviceKey); dk != "" {
		msg = strings.ReplaceAll(msg, dk, "[REDACTED]")
	}
	return truncateRunesPlatform(msg, 480)
}

func newDefaultBarkHTTPClient() *http.Client {
	c := httpx.NewSafePublicHTTPClient(10 * time.Second)
	// Disable redirects so POST /push never leaks device_key to a redirect target.
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return c
}

func (s *Service) barkClient() *http.Client {
	if s != nil && s.BarkHTTPClient != nil {
		return s.BarkHTTPClient
	}
	return newDefaultBarkHTTPClient()
}

func boolFlagWithFallback(body map[string]interface{}, key string, fallback string) string {
	if body == nil {
		return fallback
	}
	v, ok := body[key]
	if !ok || v == nil {
		return fallback
	}
	return flag(v)
}

func (r *Repo) GetBarkSub(ctx context.Context, userID int) (*BarkSub, error) {
	if r == nil || r.DB == nil {
		return nil, errors.New("bark db is nil")
	}
	var b BarkSub
	err := r.DB.QueryRowContext(ctx, `
SELECT sub_id, user_id, enabled, server_url, device_key, markets,
       enable_premarket, enable_close_review, enable_risk_alert, enable_ops_alert,
       quiet_us_close, IFNULL(sound,''), last_error, update_time
FROM plat_bark_subscription
WHERE user_id = ?`, userID).Scan(
		&b.SubID, &b.UserID, &b.Enabled, &b.ServerURL, &b.DeviceKey, &b.Markets,
		&b.EnablePremarket, &b.EnableCloseReview, &b.EnableRiskAlert, &b.EnableOpsAlert,
		&b.QuietUSClose, &b.Sound, &b.LastError, &b.UpdateTime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (r *Repo) UpsertBarkSub(ctx context.Context, sub BarkSub) (*BarkSub, error) {
	if r == nil || r.DB == nil {
		return nil, errors.New("bark db is nil")
	}
	var dkArg interface{}
	if sub.DeviceKey.Valid && strings.TrimSpace(sub.DeviceKey.String) != "" {
		dkArg = sub.DeviceKey.String
	}
	_, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_bark_subscription
(user_id, enabled, server_url, device_key, markets,
 enable_premarket, enable_close_review, enable_risk_alert, enable_ops_alert,
 quiet_us_close, sound, create_time, update_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP(),UTC_TIMESTAMP())
ON DUPLICATE KEY UPDATE
  enabled = VALUES(enabled),
  server_url = VALUES(server_url),
  device_key = VALUES(device_key),
  markets = VALUES(markets),
  enable_premarket = VALUES(enable_premarket),
  enable_close_review = VALUES(enable_close_review),
  enable_risk_alert = VALUES(enable_risk_alert),
  enable_ops_alert = VALUES(enable_ops_alert),
  quiet_us_close = VALUES(quiet_us_close),
  sound = VALUES(sound),
  update_time = UTC_TIMESTAMP()`,
		sub.UserID, sub.Enabled, sub.ServerURL, dkArg, sub.Markets,
		sub.EnablePremarket, sub.EnableCloseReview, sub.EnableRiskAlert, sub.EnableOpsAlert,
		sub.QuietUSClose, sub.Sound)
	if err != nil {
		return nil, err
	}
	return r.GetBarkSub(ctx, sub.UserID)
}

func (r *Repo) UpdateBarkLastError(ctx context.Context, userID int, lastErr string) error {
	if r == nil || r.DB == nil {
		return errors.New("bark db is nil")
	}
	_, err := r.DB.ExecContext(ctx, `
UPDATE plat_bark_subscription
SET last_error = ?, update_time = UTC_TIMESTAMP()
WHERE user_id = ?`, nullStr(truncateRunesPlatform(lastErr, 500)), userID)
	return err
}

func (r *Repo) InsertBarkPushLog(ctx context.Context, entry BarkPushLog) (int64, error) {
	if r == nil || r.DB == nil {
		return 0, errors.New("bark db is nil")
	}
	res, err := r.DB.ExecContext(ctx, `
INSERT INTO plat_bark_push_log
(user_id, market, slot, trade_date, dedup_key, title, subtitle, body, level, status, error_msg, create_time)
VALUES (?,?,?,?,?,?,?,?,?,?,?,UTC_TIMESTAMP())`,
		entry.UserID,
		truncateRunesPlatform(entry.Market, 16),
		truncateRunesPlatform(entry.Slot, 32),
		truncateRunesPlatform(entry.TradeDate, 16),
		truncateRunesPlatform(entry.DedupKey, 128),
		truncateRunesPlatform(entry.Title, 255),
		truncateRunesPlatform(entry.Subtitle, 255),
		entry.Body,
		truncateRunesPlatform(entry.Level, 32),
		truncateRunesPlatform(entry.Status, 16),
		nullStr(truncateRunesPlatform(entry.ErrorMsg, 500)),
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (r *Repo) ListBarkPushLogs(ctx context.Context, userID, page, limit int, market, slot, status string) ([]BarkPushLog, int, error) {
	if r == nil || r.DB == nil {
		return nil, 0, errors.New("bark db is nil")
	}
	if userID <= 0 {
		return nil, 0, httpx.NewPublicError("无法识别当前用户")
	}
	if page <= 0 {
		page = 1
	}
	if limit <= 0 {
		limit = barkDefaultLogLimit
	} else if limit > barkMaxLogLimit {
		limit = barkMaxLogLimit
	}
	offset := (page - 1) * limit

	where := "WHERE user_id = ?"
	args := []interface{}{userID}
	if m := strings.ToUpper(strings.TrimSpace(market)); m != "" {
		where += " AND UPPER(market) = ?"
		args = append(args, m)
	}
	if sl := strings.ToLower(strings.TrimSpace(slot)); sl != "" {
		where += " AND LOWER(slot) = ?"
		args = append(args, sl)
	}
	if st := strings.ToLower(strings.TrimSpace(status)); st != "" {
		where += " AND LOWER(status) = ?"
		args = append(args, st)
	}

	var total int
	if err := r.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM plat_bark_push_log "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	qArgs := append(append([]interface{}{}, args...), limit, offset)
	rows, err := r.DB.QueryContext(ctx, `
SELECT id, user_id, IFNULL(market,''), IFNULL(slot,''), IFNULL(trade_date,''),
       IFNULL(title,''), IFNULL(subtitle,''), IFNULL(body,''),
       IFNULL(level,'active'), IFNULL(status,'sent'), IFNULL(error_msg,''), create_time
FROM plat_bark_push_log `+where+`
ORDER BY id DESC
LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]BarkPushLog, 0)
	for rows.Next() {
		var item BarkPushLog
		var ct sql.NullTime
		if err := rows.Scan(
			&item.ID, &item.UserID, &item.Market, &item.Slot, &item.TradeDate,
			&item.Title, &item.Subtitle, &item.Body,
			&item.Level, &item.Status, &item.ErrorMsg, &ct,
		); err != nil {
			return nil, 0, err
		}
		item.CreateTime = formatTime(ct)
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

func (s *Service) decryptBarkDeviceKey(stored string) string {
	trimmed := strings.TrimSpace(stored)
	if trimmed == "" {
		return ""
	}
	return strings.TrimSpace(sharedcrypto.DecryptCredential(trimmed, s.CredentialKey, s.JWTSecret))
}

func (s *Service) serializeBark(row *BarkSub) *BarkConfigView {
	if row == nil {
		return &BarkConfigView{
			Enabled:           false,
			ServerURL:         DefaultBarkServerURL,
			DeviceKey:         "",
			HasDeviceKey:      false,
			Markets:           DefaultBarkMarkets,
			EnablePremarket:   true,
			EnableCloseReview: true,
			EnableRiskAlert:   true,
			EnableOpsAlert:    false,
			QuietUSClose:      true,
			Sound:             "",
		}
	}
	plainDK := s.decryptBarkDeviceKey(nullStrVal(row.DeviceKey))
	masked := MaskBarkDeviceKey(plainDK)
	serverURL := strings.TrimSpace(row.ServerURL)
	if serverURL == "" {
		serverURL = DefaultBarkServerURL
	}
	markets := strings.TrimSpace(row.Markets)
	if markets == "" {
		markets = DefaultBarkMarkets
	}
	return &BarkConfigView{
		SubID:             row.SubID,
		UserID:            row.UserID,
		Enabled:           row.Enabled == "1",
		ServerURL:         serverURL,
		DeviceKey:         masked,
		HasDeviceKey:      plainDK != "",
		Markets:           markets,
		EnablePremarket:   row.EnablePremarket == "1",
		EnableCloseReview: row.EnableCloseReview == "1",
		EnableRiskAlert:   row.EnableRiskAlert == "1",
		EnableOpsAlert:    row.EnableOpsAlert == "1",
		QuietUSClose:      row.QuietUSClose == "1",
		Sound:             strings.TrimSpace(row.Sound),
		LastError:         nullStrVal(row.LastError),
		UpdateTime:        formatNullableTime(row.UpdateTime),
	}
}

func (s *Service) GetBarkConfig(ctx context.Context, userID int) (*BarkConfigView, error) {
	if userID <= 0 {
		return nil, httpx.NewPublicError("无法识别当前用户")
	}
	row, err := s.Repo.GetBarkSub(ctx, userID)
	if err != nil {
		return nil, err
	}
	return s.serializeBark(row), nil
}

func (s *Service) SaveBarkConfig(ctx context.Context, userID int, body map[string]interface{}) (*BarkConfigView, error) {
	if userID <= 0 {
		return nil, httpx.NewPublicError("无法识别当前用户")
	}
	existing, err := s.Repo.GetBarkSub(ctx, userID)
	if err != nil {
		return nil, err
	}

	rawServerURLVal, hasServerURL := body["serverUrl"]
	var serverURLInput string
	if hasServerURL {
		serverURLInput = str(rawServerURLVal)
	} else if existing != nil && strings.TrimSpace(existing.ServerURL) != "" {
		serverURLInput = existing.ServerURL
	}
	serverURL, err := ValidateBarkServerURL(serverURLInput)
	if err != nil {
		return nil, err
	}

	var markets string
	if rawMkt, hasMkt := body["markets"]; hasMkt && rawMkt != nil {
		markets, err = NormalizeBarkMarkets(rawMkt)
		if err != nil {
			return nil, err
		}
	} else if existing != nil && strings.TrimSpace(existing.Markets) != "" {
		markets, err = NormalizeBarkMarkets(existing.Markets)
		if err != nil {
			markets = DefaultBarkMarkets
		}
	} else {
		markets = DefaultBarkMarkets
	}

	var sound string
	if rawSound, hasSound := body["sound"]; hasSound {
		sound, err = ValidateBarkSound(str(rawSound))
		if err != nil {
			return nil, err
		}
	} else if existing != nil {
		sound = strings.TrimSpace(existing.Sound)
	}

	// Preserve existing ciphertext when PUT omits deviceKey, passes empty, or sends masked "****..." value.
	var storedDK sql.NullString
	if existing != nil {
		storedDK = existing.DeviceKey
	}
	rawDK := strings.TrimSpace(str(body["deviceKey"]))
	if rawDK != "" && !strings.HasPrefix(rawDK, "****") {
		if verr := validateBarkDeviceKeyPlain(rawDK); verr != nil {
			return nil, verr
		}
		enc, eerr := sharedcrypto.EncryptCredentialStrictForEnv(rawDK, s.CredentialKey, s.JWTSecret, s.AppEnv)
		if eerr != nil {
			return nil, fmt.Errorf("加密 Bark Device Key 失败: %w", eerr)
		}
		storedDK = sql.NullString{String: enc, Valid: true}
	}

	defEnabled := "0"
	defPremarket := "1"
	defCloseReview := "1"
	defRiskAlert := "1"
	defOpsAlert := "0"
	defQuietUS := "1"
	if existing != nil {
		defEnabled = existing.Enabled
		defPremarket = existing.EnablePremarket
		defCloseReview = existing.EnableCloseReview
		defRiskAlert = existing.EnableRiskAlert
		defOpsAlert = existing.EnableOpsAlert
		defQuietUS = existing.QuietUSClose
	}

	sub := BarkSub{
		UserID:            userID,
		Enabled:           boolFlagWithFallback(body, "enabled", defEnabled),
		ServerURL:         serverURL,
		DeviceKey:         storedDK,
		Markets:           markets,
		EnablePremarket:   boolFlagWithFallback(body, "enablePremarket", defPremarket),
		EnableCloseReview: boolFlagWithFallback(body, "enableCloseReview", defCloseReview),
		EnableRiskAlert:   boolFlagWithFallback(body, "enableRiskAlert", defRiskAlert),
		EnableOpsAlert:    boolFlagWithFallback(body, "enableOpsAlert", defOpsAlert),
		QuietUSClose:      boolFlagWithFallback(body, "quietUsClose", defQuietUS),
		Sound:             sound,
	}

	saved, err := s.Repo.UpsertBarkSub(ctx, sub)
	if err != nil {
		return nil, err
	}
	return s.serializeBark(saved), nil
}

func (s *Service) TestBark(ctx context.Context, userID int) (*BarkTestResult, error) {
	if userID <= 0 {
		return nil, httpx.NewPublicError("无法识别当前用户")
	}
	row, err := s.Repo.GetBarkSub(ctx, userID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, httpx.NewPublicError("请先保存 Bark 订阅配置")
	}
	deviceKey := s.decryptBarkDeviceKey(nullStrVal(row.DeviceKey))
	if deviceKey == "" {
		return nil, httpx.NewPublicError("请先配置有效的 Bark Device Key")
	}
	serverURL, err := ValidateBarkServerURL(row.ServerURL)
	if err != nil {
		return nil, err
	}

	title := "Smart Finance Platform · 测试推送"
	subtitle := "Bark 通道连通性验证"
	bodyText := "这是一条来自 Smart Finance Platform 的测试推送，说明你的 Bark 订阅配置已生效。"
	payload := barkPushPayload{
		DeviceKey: deviceKey,
		Title:     title,
		Subtitle:  subtitle,
		Body:      bodyText,
		Group:     "SFP-测试",
		Level:     "active",
		Sound:     strings.TrimSpace(row.Sound),
		IsArchive: 1,
	}

	ok, sendErr := s.postBarkPush(ctx, serverURL, payload)
	status := "sent"
	errMsg := ""
	if !ok {
		status = "failed"
		errMsg = sanitizeBarkError(sendErr, deviceKey)
	}
	logEntry := BarkPushLog{
		UserID:    userID,
		Market:    "TEST",
		Slot:      "test",
		TradeDate: timeutil.FormatDate(time.Now()),
		DedupKey:  fmt.Sprintf("test:%d:%s", userID, strings.ReplaceAll(uuid.NewString(), "-", "")),
		Title:     title,
		Subtitle:  subtitle,
		Body:      bodyText,
		Level:     "active",
		Status:    status,
		ErrorMsg:  errMsg,
	}
	logID, logErr := s.Repo.InsertBarkPushLog(ctx, logEntry)
	if logErr != nil {
		log.Printf("bark: insert test push log user=%d failed: %v", userID, logErr)
	}
	if err := s.Repo.UpdateBarkLastError(ctx, userID, errMsg); err != nil {
		log.Printf("bark: update last_error user=%d failed: %v", userID, err)
	}

	if !ok {
		return nil, httpx.NewPublicError(errMsg)
	}
	return &BarkTestResult{
		OK:      true,
		Message: "测试推送已发送",
		LogID:   logID,
	}, nil
}

func (s *Service) postBarkPush(ctx context.Context, serverURL string, payload barkPushPayload) (bool, string) {
	endpoint := strings.TrimRight(serverURL, "/") + "/push"
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, "构造 Bark 推送请求失败"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return false, "Bark 服务地址不合法"
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := s.barkClient().Do(req)
	if err != nil {
		return false, "推送失败：无法连接 Bark 服务"
	}
	defer resp.Body.Close()

	respBytes := readLimited(resp.Body, 64<<10)
	var data map[string]interface{}
	_ = json.Unmarshal(respBytes, &data)

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return false, fmt.Sprintf("推送失败：Bark 服务返回重定向(HTTP %d)", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		if m := strings.TrimSpace(str(data["message"])); m != "" {
			return false, sanitizeBarkError(fmt.Sprintf("Bark 返回错误(HTTP %d): %s", resp.StatusCode, m), payload.DeviceKey)
		}
		return false, fmt.Sprintf("Bark 返回错误(HTTP %d)", resp.StatusCode)
	}
	if code, ok := data["code"].(float64); ok && int(code) != 200 {
		m := strings.TrimSpace(str(data["message"]))
		if m == "" {
			m = fmt.Sprintf("code=%d", int(code))
		}
		return false, sanitizeBarkError("Bark 推送被拒绝: "+m, payload.DeviceKey)
	}
	return true, ""
}

func (s *Service) ListBarkLogs(ctx context.Context, userID, page, limit int, market, slot, status string) (*BarkPushLogPage, error) {
	if userID <= 0 {
		return nil, httpx.NewPublicError("无法识别当前用户")
	}
	if page <= 0 {
		page = 1
	}
	if limit <= 0 {
		limit = barkDefaultLogLimit
	} else if limit > barkMaxLogLimit {
		limit = barkMaxLogLimit
	}
	rows, total, err := s.Repo.ListBarkPushLogs(ctx, userID, page, limit, market, slot, status)
	if err != nil {
		return nil, err
	}
	items := make([]BarkPushLogView, 0, len(rows))
	for _, r := range rows {
		items = append(items, BarkPushLogView{
			ID:         r.ID,
			Market:     r.Market,
			Slot:       r.Slot,
			TradeDate:  r.TradeDate,
			Title:      r.Title,
			Subtitle:   r.Subtitle,
			Body:       r.Body,
			Level:      r.Level,
			Status:     r.Status,
			ErrorMsg:   r.ErrorMsg,
			CreateTime: r.CreateTime,
		})
	}
	return &BarkPushLogPage{
		Items: items,
		Total: total,
		Page:  page,
		Limit: limit,
	}, nil
}
