package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/longbridge"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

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
	if refresh {
		refreshErr = d.refreshSymbolContent(ctx, symbol, market, contentType)
	} else {
		items, _ := d.listCachedContent(ctx, symbol, contentType, limit)
		if len(items) == 0 {
			refreshErr = d.refreshSymbolContent(ctx, symbol, market, contentType)
		}
	}
	if refreshErr != nil {
		// 上游（长桥）失败时降级：返回缓存（含已过期）或空列表 + 提示，不再 500
		log.Printf("symbol content %s %s %s: upstream failed: %v", symbol, market, contentType, refreshErr)
		items, _ := d.listCachedContentAny(ctx, symbol, contentType, limit)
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
	items, err := d.listCachedContent(ctx, symbol, contentType, limit)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"symbol": symbol, "market": market, "contentType": contentType,
		"items": items, "count": len(items), "source": "longbridge",
	}, nil
}

func (d *DB) listCachedContent(ctx context.Context, symbol, contentType string, limit int) ([]map[string]interface{}, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT title, summary, source_link, published_at, source_item_id
FROM symbol_content_cache
WHERE symbol = ? AND content_type = ? AND (expires_at IS NULL OR expires_at > NOW())
ORDER BY published_at DESC LIMIT ?`, symbol, contentType, limit)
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

func (d *DB) listCachedContentAny(ctx context.Context, symbol, contentType string, limit int) ([]map[string]interface{}, error) {
	rows, err := d.sql.QueryContext(ctx, `
SELECT title, summary, source_link, published_at, source_item_id
FROM symbol_content_cache
WHERE symbol = ? AND content_type = ?
ORDER BY published_at DESC LIMIT ?`, symbol, contentType, limit)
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
	httpClient := &http.Client{Timeout: 15 * time.Second}
	now := time.Now()
	for _, item := range bundle[contentType] {
		summary := stripHTML(item.Description)
		link := strings.TrimSpace(item.URL)
		if link != "" && len(summary) < 80 {
			if fetched := fetchPageText(httpClient, link); len(fetched) > len(summary) {
				summary = fetched
			}
		}
		if len(summary) > 12000 {
			summary = summary[:12000]
		}
		payload, _ := json.Marshal(item.Raw)
		if len(payload) > 60000 {
			payload = payload[:60000]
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

// loadLongbridgeCredCandidates 返回可用长桥凭据，最近更新的优先；环境变量凭据兜底。
func (d *DB) loadLongbridgeCredCandidates(ctx context.Context) ([]lbCredCandidate, error) {
	out := []lbCredCandidate{}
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
			decoded := tradeexec.DecodeLongbridgeCreds(0, appKey.String, secret.String, token.String, region.String, credKey, jwtSecret, appEnv)
			c := longbridge.Creds{AppKey: decoded.AppKey, AppSecret: decoded.AppSecret, AccessToken: decoded.AccessToken, Region: decoded.Region}
			if !c.Configured() {
				continue
			}
			out = append(out, lbCredCandidate{label: fmt.Sprintf("user_id=%d", uid.Int64), creds: c, exp: jwtExpiry(c.AccessToken)})
		}
		rows.Close()
	}
	if env := longbridge.LoadCredsFromEnv(); env.Configured() {
		out = append(out, lbCredCandidate{label: "env", creds: env, exp: jwtExpiry(env.AccessToken)})
	}
	return out, err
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

func fetchPageText(client *http.Client, rawURL string) string {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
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
	if len(text) < 80 {
		return ""
	}
	if len(text) > 12000 {
		text = text[:12000]
	}
	return text
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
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
