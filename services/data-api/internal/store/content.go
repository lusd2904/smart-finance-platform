package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/longbridge"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/sf"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

var (
	contentHTTPClient      = httpx.NewSafePublicHTTPClient(15 * time.Second)
	contentPageFetchBudget = 3 * time.Second
	contentRefreshCooldown = 30 * time.Second

	contentRefreshMu sync.Mutex
	contentRefreshAt = map[string]time.Time{}
	contentRefreshSF sf.Group[struct{}]
)

func allowContentRefresh(key string, now time.Time) bool {
	contentRefreshMu.Lock()
	defer contentRefreshMu.Unlock()
	if len(contentRefreshAt) > 1000 {
		for k, ts := range contentRefreshAt {
			if now.Sub(ts) >= contentRefreshCooldown {
				delete(contentRefreshAt, k)
			}
		}
	}
	if last, ok := contentRefreshAt[key]; ok && now.Sub(last) < contentRefreshCooldown {
		return false
	}
	contentRefreshAt[key] = now
	return true
}

var contentTTL = map[string]time.Duration{
	"announcement": 240 * time.Minute,
	"news":         60 * time.Minute,
	"topic":        30 * time.Minute,
}

var htmlTagRe = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>|<[^>]+>`)
var spaceRe = regexp.MustCompile(`\s+`)

func normalizeContentType(raw string) string {
	key := strings.ToLower(strings.TrimSpace(raw))
	switch key {
	case "announcement", "announcements", "filings":
		return "announcement"
	case "topic", "topics":
		return "topic"
	default:
		return "news"
	}
}

func (d *DB) GetSymbolContent(ctx context.Context, symbol, market, contentType string, limit int, refresh bool) (map[string]interface{}, error) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	market = strings.ToUpper(strings.TrimSpace(market))
	contentType = normalizeContentType(contentType)
	limit = clamp(limit, 1, 50)
	var refreshErr error
	refreshKey := symbol + "|" + market + "|" + contentType
	if refresh {
		if !allowContentRefresh(refreshKey, time.Now()) {
			items, _ := d.listCachedContentAny(ctx, symbol, market, contentType, limit)
			if items == nil {
				items = []map[string]interface{}{}
			}
			return map[string]interface{}{
				"symbol": symbol, "market": market, "contentType": contentType,
				"items": items, "count": len(items), "source": "longbridge",
				"rateLimited": true, "message": "资讯刷新过于频繁，已返回缓存数据",
			}, nil
		}
		_, refreshErr, _ = contentRefreshSF.Do(refreshKey, func() (struct{}, error) {
			return struct{}{}, d.refreshSymbolContent(ctx, symbol, market, contentType)
		})
	} else {
		items, _ := d.listCachedContent(ctx, symbol, market, contentType, limit)
		if len(items) == 0 {
			_, refreshErr, _ = contentRefreshSF.Do(refreshKey, func() (struct{}, error) {
				return struct{}{}, d.refreshSymbolContent(ctx, symbol, market, contentType)
			})
		}
	}
	if refreshErr != nil {
		// 上游（长桥）失败时降级：返回缓存（含已过期）或空列表 + 提示，不再 500
		log.Printf("symbol content %s %s %s: upstream failed: %v", symbol, market, contentType, refreshErr)
		items, _ := d.listCachedContentAny(ctx, symbol, market, contentType, limit)
		if items == nil {
			items = []map[string]interface{}{}
		}
		msg := "长桥资讯暂不可用：" + refreshErr.Error()
		if strings.Contains(refreshErr.Error(), "401") || strings.Contains(strings.ToLower(refreshErr.Error()), "token") {
			msg = "长桥 access_token 已失效，请在「长桥配置」更新令牌后重试"
		}
		src := "longbridge"
		if len(items) == 0 {
			if fb, fbSrc := d.contentFallback(ctx, symbol, market, contentType, limit); len(fb) > 0 {
				items, src = fb, fbSrc
				msg += "；当前显示本地替代来源（" + fbSrc + "）"
			}
		}
		return map[string]interface{}{
			"symbol": symbol, "market": market, "contentType": contentType,
			"items": items, "count": len(items), "source": src,
			"stale": true, "message": msg,
		}, nil
	}
	items, err := d.listCachedContent(ctx, symbol, market, contentType, limit)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"symbol": symbol, "market": market, "contentType": contentType,
		"items": items, "count": len(items), "source": "longbridge",
	}, nil
}

func (d *DB) listCachedContent(ctx context.Context, symbol, market, contentType string, limit int) ([]map[string]interface{}, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT title, summary, source_link, published_at, source_item_id
FROM symbol_content_cache
WHERE symbol = ? AND market = ? AND content_type = ? AND (expires_at IS NULL OR expires_at > NOW())
ORDER BY published_at DESC LIMIT ?`, symbol, market, contentType, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var title, summary, link, itemID sql.NullString
		var published sql.NullTime
		if err := rows.Scan(&title, &summary, &link, &published, &itemID); err != nil {
			return nil, err
		}
		items = append(items, map[string]interface{}{
			"id": nullStr(itemID), "title": nullStr(title), "summary": nullStr(summary),
			"content": nullStr(summary), "sourceLink": nullStr(link),
			"publishedAt": fmtTime(published),
		})
	}
	return items, rows.Err()
}

func (d *DB) listCachedContentAny(ctx context.Context, symbol, market, contentType string, limit int) ([]map[string]interface{}, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT title, summary, source_link, published_at, source_item_id
FROM symbol_content_cache
WHERE symbol = ? AND market = ? AND content_type = ?
ORDER BY published_at DESC LIMIT ?`, symbol, market, contentType, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]interface{}{}
	for rows.Next() {
		var title, summary, link, itemID sql.NullString
		var published sql.NullTime
		if err := rows.Scan(&title, &summary, &link, &published, &itemID); err != nil {
			return nil, err
		}
		items = append(items, map[string]interface{}{
			"id": nullStr(itemID), "title": nullStr(title), "summary": nullStr(summary),
			"content": nullStr(summary), "sourceLink": nullStr(link),
			"publishedAt": fmtTime(published),
		})
	}
	return items, rows.Err()
}

func (d *DB) refreshSymbolContent(ctx context.Context, symbol, market, contentType string) error {
	cands, err := d.loadLongbridgeCredCandidates(ctx)
	if err != nil || len(cands) == 0 {
		return fmt.Errorf("长桥凭据未配置")
	}
	var bundle map[string][]longbridge.Item
	var lastErr error
	for _, c := range cands {
		if c.exp != nil && c.exp.Before(time.Now()) {
			log.Printf("longbridge creds %s skipped: token expired at %s", c.label, c.exp.Format(time.RFC3339))
			lastErr = fmt.Errorf("longbridge token expired (%s)", c.label)
			continue
		}
		cli := longbridge.NewClient(c.creds)
		b, ferr := cli.FetchSymbolContent(ctx, longbridge.ToSymbol(symbol, market), []string{contentType})
		if ferr != nil {
			log.Printf("longbridge creds %s failed: %v", c.label, ferr)
			lastErr = ferr
			continue
		}
		bundle = b
		lastErr = nil
		break
	}
	if bundle == nil {
		if lastErr == nil {
			lastErr = fmt.Errorf("长桥凭据未配置")
		}
		return lastErr
	}
	now := time.Now()
	fetchBudgetCtx, fetchBudgetCancel := context.WithTimeout(ctx, contentPageFetchBudget)
	defer fetchBudgetCancel()
	for _, item := range bundle[contentType] {
		summary := stripHTML(item.Description)
		link := strings.TrimSpace(item.URL)
		if link != "" && len(summary) < 80 && fetchBudgetCtx.Err() == nil {
			if fetched := fetchPageText(fetchBudgetCtx, contentHTTPClient, link); len(fetched) > len(summary) {
				summary = fetched
			}
		}
		summary = truncate(summary, 12000)
		payload, _ := json.Marshal(item.Raw)
		if len(payload) > 60000 {
			payload = []byte(`{"truncated":true}`)
		}
		ttl := contentTTL[contentType]
		if ttl == 0 {
			ttl = time.Hour
		}
		_, err := d.sql.ExecContext(ctx, `
INSERT INTO symbol_content_cache (
  symbol, market, content_type, source_name, source_item_id, title, summary,
  source_link, published_at, fetched_at, expires_at, payload_json
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
ON DUPLICATE KEY UPDATE
  title=VALUES(title), summary=VALUES(summary), source_link=VALUES(source_link),
  published_at=VALUES(published_at), fetched_at=VALUES(fetched_at),
  expires_at=VALUES(expires_at), payload_json=VALUES(payload_json)`,
			symbol, market, contentType, "longbridge", truncate(item.ID, 128), truncate(item.Title, 255), summary,
			nullString(link), nullTimePtr(item.PublishedAt), now, now.Add(ttl), string(payload))
		if err != nil {
			return err
		}
	}
	return nil
}

type lbCredCandidate struct {
	label string
	creds longbridge.Creds
	exp   *time.Time
}

// loadLongbridgeCredCandidates 返回资讯抓取使用的长桥凭据。
// FIX 2026-11-22 (S5): 默认只使用平台级专用凭据（环境变量 LONGBRIDGE_*），不再解密并轮流使用全部用户的券商凭据；
// 如确需沿用旧行为（过渡期），显式设置 CONTENT_ALLOW_USER_CREDS=1。
func (d *DB) loadLongbridgeCredCandidates(ctx context.Context) ([]lbCredCandidate, error) {
	out := []lbCredCandidate{}
	if env := longbridge.LoadCredsFromEnv(); env.Configured() {
		out = append(out, lbCredCandidate{label: "env", creds: env, exp: jwtExpiry(env.AccessToken)})
	}
	if !contentAllowUserCreds() {
		return out, nil
	}
	rows, err := d.sql.QueryContext(ctx, `
SELECT user_id, app_key, app_secret, access_token, region FROM quant_longbridge_config
WHERE app_key IS NOT NULL AND app_key != '' AND access_token IS NOT NULL AND access_token != ''
ORDER BY update_time DESC, user_id ASC`)
	if err == nil {
		credKey, jwtSecret, appEnv := tradeexec.EncryptionKeysFromEnv()
		for rows.Next() {
			var uid sql.NullInt64
			var appKey, secret, token, region sql.NullString
			if rows.Scan(&uid, &appKey, &secret, &token, &region) != nil {
				continue
			}
			decoded := tradeexec.DecodeLongbridgeCreds(int(uid.Int64), appKey.String, secret.String, token.String, region.String, credKey, jwtSecret, appEnv)
			c := longbridge.Creds{AppKey: decoded.AppKey, AppSecret: decoded.AppSecret, AccessToken: decoded.AccessToken, Region: decoded.Region}
			if !c.Configured() {
				continue
			}
			out = append(out, lbCredCandidate{label: fmt.Sprintf("user_id=%d", uid.Int64), creds: c, exp: jwtExpiry(c.AccessToken)})
		}
		rows.Close()
	}
	return out, err
}

func contentAllowUserCreds() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("CONTENT_ALLOW_USER_CREDS")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// jwtExpiry 解析 JWT 的 exp（不校验签名），解析不了返回 nil。
func jwtExpiry(token string) *time.Time {
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Bearer "))
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp <= 0 {
		return nil
	}
	t := time.Unix(int64(claims.Exp), 0)
	return &t
}

func stripHTML(text string) string {
	return strings.TrimSpace(htmlTagRe.ReplaceAllString(text, " "))
}

func isPublicHostIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 100.64.0.0/10 (CGNAT) and 198.18.0.0/15 (benchmarking) and 169.254.0.0/16 (link-local/metadata)
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return false
		}
		if ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19) {
			return false
		}
	}
	return true
}

func validatePublicURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("disallowed url scheme")
	}
	if u.User != nil {
		return fmt.Errorf("userinfo disallowed in url")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return fmt.Errorf("disallowed internal host")
	}
	if ip := net.ParseIP(host); ip != nil && !isPublicHostIP(ip) {
		return fmt.Errorf("disallowed non-public ip")
	}
	return nil
}

func fetchPageText(ctx context.Context, client *http.Client, rawURL string) string {
	if ctx.Err() != nil {
		return ""
	}
	if err := validatePublicURL(rawURL); err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; sfp-data-api/1.0)")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ""
	}
	text := stripHTML(string(body))
	text = strings.TrimSpace(spaceRe.ReplaceAllString(text, " "))
	if utf8.RuneCountInString(text) < 80 {
		return ""
	}
	return truncate(text, 12000)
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

func nullTimePtr(t *time.Time) interface{} {
	if t == nil {
		return nil
	}
	return *t
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
