package store

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/longbridge"
)

var hotSymbols = []struct {
	Symbol string
	Market string
}{
	{"AAPL", "US"},
	{"NVDA", "US"},
	{"MSFT", "US"},
	{"TSLA", "US"},
	{"0700", "HK"},
	{"9988", "HK"},
}

var contentTTL = map[string]time.Duration{
	"announcement": 240 * time.Minute,
	"news":         60 * time.Minute,
	"topic":        30 * time.Minute,
}

var htmlTagReContent = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>|<[^>]+>`)
var spaceRe = regexp.MustCompile(`\s+`)

const (
	minSummaryFetch = 80
	minBodyLen      = 80
	bodyMaxLen      = 12000
)

func (s *Service) listContentRefreshTargets(ctx context.Context) []struct {
	Symbol string
	Market string
} {
	const maxTargets = 40
	out := make([]struct {
		Symbol string
		Market string
	}, 0, maxTargets)
	seen := map[string]bool{}
	add := func(sym, mkt string) {
		sym = strings.ToUpper(strings.TrimSpace(sym))
		mkt = strings.ToUpper(strings.TrimSpace(mkt))
		if sym == "" || strings.HasPrefix(sym, "^") {
			return
		}
		if mkt == "" {
			mkt = "US"
		}
		k := sym + "|" + mkt
		if seen[k] || len(out) >= maxTargets {
			return
		}
		seen[k] = true
		out = append(out, struct {
			Symbol string
			Market string
		}{Symbol: sym, Market: mkt})
	}
	if s != nil && s.db != nil {
		rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT symbol, IFNULL(market,'US') FROM market_watchlist WHERE enabled='1' LIMIT 40`)
		if err == nil {
			for rows.Next() {
				var sym, mkt string
				if rows.Scan(&sym, &mkt) == nil {
					add(sym, mkt)
				}
			}
			_ = rows.Close()
		}
	}
	for _, hot := range hotSymbols {
		add(hot.Symbol, hot.Market)
	}
	return out
}

func longbridgeNewsHash(source, id string) string {
	sum := md5.Sum([]byte(source + ":" + id))
	return hex.EncodeToString(sum[:])
}

func (s *Service) RefreshSymbolContent(ctx context.Context) (map[string]interface{}, error) {
	creds := longbridge.Creds{
		AppKey:      s.cfg.LongbridgeAppKey,
		AppSecret:   s.cfg.LongbridgeAppSecret,
		AccessToken: s.cfg.LongbridgeAccessToken,
		Region:      s.cfg.LongbridgeRegion,
		HTTPURL:     s.cfg.LongbridgeHTTPURL,
	}
	if !creds.Configured() {
		return map[string]interface{}{"skipped": true, "reason": "unconfigured", "total": 0}, nil
	}
	cli := longbridge.NewClient(creds)
	httpClient := httpx.NewSafePublicHTTPClient(15 * time.Second)
	targets := s.listContentRefreshTargets(ctx)
	total := 0
	for _, tgt := range targets {
		n, err := s.refreshOneSymbol(ctx, cli, httpClient, tgt.Symbol, tgt.Market)
		if err != nil {
			continue
		}
		total += n
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM symbol_content_cache WHERE expires_at IS NOT NULL AND expires_at < ?`, time.Now().UTC().Add(-72*time.Hour))
	return map[string]interface{}{"total": total, "targets": len(targets)}, nil
}

func (s *Service) refreshOneSymbol(ctx context.Context, cli *longbridge.Client, httpClient *http.Client, symbol, market string) (int, error) {
	lb := longbridge.ToSymbol(symbol, market)
	bundle, err := cli.FetchSymbolContent(ctx, lb, []string{"announcement", "news", "topic"})
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	saved := 0
	for ctype, items := range bundle {
		ttl := contentTTL[ctype]
		if ttl == 0 {
			ttl = time.Hour
		}
		expires := now.Add(ttl)
		for _, item := range items {
			summary := stripHTML(item.Description)
			link := strings.TrimSpace(item.URL)
			if link != "" && utf8.RuneCountInString(summary) < minSummaryFetch {
				if fetched := fetchPageText(ctx, httpClient, link); utf8.RuneCountInString(fetched) > utf8.RuneCountInString(summary) {
					summary = fetched
				}
			}
			summary = truncateRunesContent(summary, bodyMaxLen)
			payload, merr := json.Marshal(item.Raw)
			if merr != nil || len(payload) == 0 {
				payload = []byte("{}")
			} else if len(payload) > 60000 {
				payload, _ = json.Marshal(map[string]any{
					"_truncated": true,
					"id":         truncateRunesContent(item.ID, 128),
					"title":      truncateRunesContent(item.Title, 255),
					"preview":    truncateRunesContent(string(payload), 8000),
				})
			}
			title := truncateRunesContent(item.Title, 255)
			id := truncateRunesContent(item.ID, 128)
			link = truncateRunesContent(link, 1000)
			if _, err := s.db.ExecContext(ctx, `
INSERT INTO symbol_content_cache (
  symbol, market, content_type, source_name, source_item_id, title, summary,
  source_link, published_at, fetched_at, expires_at, payload_json
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
ON DUPLICATE KEY UPDATE
  title=VALUES(title), summary=VALUES(summary), source_link=VALUES(source_link),
  published_at=VALUES(published_at), fetched_at=VALUES(fetched_at),
  expires_at=VALUES(expires_at), payload_json=VALUES(payload_json)`,
				symbol, market, ctype, "longbridge", id, title, summary,
				nullString(link), nullTime(item.PublishedAt), now, expires, string(payload),
			); err != nil {
				return saved, fmt.Errorf("upsert content %s: %w", symbol, err)
			}
			if (ctype == "news" || ctype == "announcement") && strings.TrimSpace(title) != "" {
				newsTitle := title
				if !strings.Contains(newsTitle, symbol) {
					newsTitle = fmt.Sprintf("[%s] %s", symbol, title)
				}
				newsTitle = truncateRunesContent(newsTitle, 500)
				newsContent := truncateRunesContent(summary, 4000)
				if newsContent == "" {
					newsContent = newsTitle
				}
				pubAt := now
				if item.PublishedAt != nil && !item.PublishedAt.IsZero() {
					pubAt = item.PublishedAt.UTC()
				}
				key := id
				if key == "" {
					key = symbol + ":" + title
				}
				if _, nerr := s.db.ExecContext(ctx, `
INSERT IGNORE INTO sentiment_news (source, title, content, url, pub_time, uniq_hash, analyzed, create_time)
VALUES ('longbridge', ?, ?, ?, ?, ?, '0', ?)`,
					newsTitle, newsContent, nullString(link), pubAt, longbridgeNewsHash("longbridge", key), now,
				); nerr != nil && !strings.Contains(nerr.Error(), "1146") {
					slog.Warn("mirror longbridge content to sentiment_news failed", "symbol", symbol, "err", nerr)
				}
			}
			saved++
		}
	}
	return saved, nil
}

func fetchPageText(ctx context.Context, client *http.Client, rawURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return ""
	}
	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ctype, "html") && !strings.Contains(ctype, "text") && !strings.Contains(ctype, "json") {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ""
	}
	text := stripHTML(string(body))
	text = strings.TrimSpace(spaceRe.ReplaceAllString(text, " "))
	if utf8.RuneCountInString(text) < minBodyLen {
		return ""
	}
	return truncateRunesContent(text, bodyMaxLen)
}

func truncateRunesContent(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func stripHTML(text string) string {
	return strings.TrimSpace(htmlTagReContent.ReplaceAllString(text, " "))
}

func nullString(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func nullTime(v *time.Time) any {
	if v == nil {
		return nil
	}
	return *v
}
