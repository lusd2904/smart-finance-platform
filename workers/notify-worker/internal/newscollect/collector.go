package newscollect

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	httpTimeout   = 25 * time.Second
	maxBodyBytes  = 4 << 20
	eastmoneySize = 50
	sinaSize      = 50
	thsSize       = 40
	wscnSize      = 40
	jin10Size     = 40
	googleSize    = 30
)

var googleQueries = []string{
	"美股 OR 纳斯达克 OR 美联储",
	"A股 OR 上证 OR 港股",
	"原油 OR 黄金 OR 通胀",
}

// FilingSources are official exchange / regulatory filing feeds appended in collection jobs.
var FilingSources = []string{"sec_edgar", "hkex", "cninfo"}

// Supported public sources. x_monitor is ingest-only and never fetched here.
var Supported = map[string]bool{
	"eastmoney":    true,
	"sina":         true,
	"ths":          true,
	"cls":          true, // alias of ths
	"wallstreetcn": true,
	"google_news":  true,
	"jin10":        true,
	"sec_edgar":    true,
	"hkex":         true,
	"cninfo":       true,
}

type Client struct {
	HTTP          *http.Client
	Rewrite       func(canonical string) string
	fetchSourceFn func(context.Context, string) ([]Item, error)
	retryWait     func(context.Context, time.Duration) error
}

func NewClient() *Client {
	transport := &http.Transport{
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		IdleConnTimeout:       30 * time.Second,
	}
	if proxy := strings.TrimSpace(os.Getenv("NEWS_HTTP_PROXY")); proxy != "" {
		if proxyURL, err := url.Parse(proxy); err == nil && proxyURL.Scheme != "" && proxyURL.Host != "" {
			transport.Proxy = http.ProxyURL(proxyURL)
		}
	}
	return &Client{
		HTTP: &http.Client{
			Timeout:   httpTimeout,
			Transport: transport,
		},
	}
}

func (c *Client) http() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return NewClient().HTTP
}

func (c *Client) url(canonical string) string {
	if c != nil && c.Rewrite != nil {
		return c.Rewrite(canonical)
	}
	return canonical
}

func Collect(ctx context.Context, client *Client, sources []string) ([]Item, []SourceResult) {
	if client == nil {
		client = NewClient()
	}
	sources = SplitSources(strings.Join(sources, ","))
	type fetchSlot struct {
		index int
		name  string
	}
	type resultSlot struct {
		report SourceResult
		items  []Item
	}
	slots := make([]resultSlot, len(sources))
	queue := make([]fetchSlot, 0, len(sources))
	hasTHS := false
	for i, name := range sources {
		slots[i].report.Source = name
		switch {
		case name == "x_monitor":
			slots[i].report.Skipped = "ingest-only"
		case (name == "cls" || name == "ths") && hasTHS:
			slots[i].report.Skipped = "alias-of-ths"
		case !Supported[name]:
			slog.Warn("sentiment collect unknown source", "source", name)
			slots[i].report.Skipped = "unknown"
		default:
			if name == "ths" || name == "cls" {
				hasTHS = true
			}
			queue = append(queue, fetchSlot{index: i, name: name})
		}
	}
	semaphore := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, slot := range queue {
		semaphore <- struct{}{}
		wg.Add(1)
		go func(slot fetchSlot) {
			defer wg.Done()
			defer func() { <-semaphore }()
			items, err := client.fetchSource(ctx, slot.name)
			if err != nil {
				slog.Warn("sentiment collect source failed", "source", slot.name, "err", err)
				slots[slot.index].report.Error = err.Error()
				return
			}
			slots[slot.index].items = items
			slots[slot.index].report.Fetched = len(items)
		}(slot)
	}
	wg.Wait()
	all := make([]Item, 0, 128)
	reports := make([]SourceResult, 0, len(sources))
	for _, slot := range slots {
		reports = append(reports, slot.report)
		all = append(all, slot.items...)
	}
	return dedupItems(all), reports
}

func (c *Client) fetchSource(ctx context.Context, name string) ([]Item, error) {
	if c.fetchSourceFn != nil {
		return c.fetchSourceFn(ctx, name)
	}
	switch name {
	case "eastmoney":
		return c.fetchEastmoney(ctx)
	case "sina":
		return c.fetchSina(ctx)
	case "ths", "cls":
		return c.fetchTHS(ctx)
	case "wallstreetcn":
		return c.fetchWallstreetCN(ctx)
	case "google_news":
		return c.fetchGoogleNews(ctx)
	case "jin10":
		return c.fetchJin10(ctx)
	case "sec_edgar":
		return c.fetchSECEdgar(ctx)
	case "hkex":
		return c.fetchHKEX(ctx)
	case "cninfo":
		return c.fetchCNInfo(ctx)
	default:
		return nil, fmt.Errorf("unknown source %s", name)
	}
}

func (c *Client) fetchEastmoney(ctx context.Context) ([]Item, error) {
	canonical := "https://np-listapi.eastmoney.com/comm/web/getFastNewsList?client=web&biz=web_724&fastColumn=102&sortEnd=&pageSize=" +
		strconv.Itoa(eastmoneySize) + "&req_trace=" + strconv.FormatInt(time.Now().UnixMilli(), 10)
	body, err := c.get(ctx, canonical, "https://kuaixun.eastmoney.com/")
	if err != nil {
		return nil, err
	}
	return parseEastmoney(body), nil
}

func (c *Client) fetchSina(ctx context.Context) ([]Item, error) {
	canonical := "https://zhibo.sina.com.cn/api/zhibo/feed?page=1&page_size=" +
		strconv.Itoa(sinaSize) + "&zhibo_id=152&tag_id=0&dire=f&dpc=1"
	body, err := c.get(ctx, canonical, "https://finance.sina.com.cn/7x24/")
	if err != nil {
		return nil, err
	}
	return parseSina(body), nil
}

func (c *Client) fetchTHS(ctx context.Context) ([]Item, error) {
	canonical := "https://news.10jqka.com.cn/tapp/news/push/stock/?page=1&tag=&track=website&pagesize=" +
		strconv.Itoa(thsSize)
	body, err := c.get(ctx, canonical, "https://news.10jqka.com.cn/")
	if err != nil {
		return nil, err
	}
	return parseTHS(body), nil
}

func (c *Client) fetchWallstreetCN(ctx context.Context) ([]Item, error) {
	canonical := "https://api-one-wscn.awtmt.com/apiv1/content/lives?channel=global-channel&limit=" +
		strconv.Itoa(wscnSize) + "&client=pc"
	body, err := c.get(ctx, canonical, "https://wallstreetcn.com/live/global")
	if err != nil {
		return nil, err
	}
	return parseWallstreetCN(body), nil
}

func (c *Client) fetchJin10(ctx context.Context) ([]Item, error) {
	canonical := "https://flash-api.jin10.com/get_flash_list?channel=-8200&vip=1&max_time="
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(canonical), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Referer", "https://www.jin10.com/")
	req.Header.Set("x-app-id", "bVBF4FyRTn5NJF5n")
	req.Header.Set("x-version", "1.0.0")
	body, err := c.do(req)
	if err != nil {
		return nil, err
	}
	items := parseJin10(body)
	if len(items) > jin10Size {
		items = items[:jin10Size]
	}
	return items, nil
}

func (c *Client) fetchGoogleNews(ctx context.Context) ([]Item, error) {
	perQuery := googleSize / len(googleQueries)
	if perQuery < 5 {
		perQuery = 5
	}
	out := make([]Item, 0, googleSize)
	var lastErr error
	for _, q := range googleQueries {
		canonical := "https://news.google.com/rss/search?q=" + url.QueryEscape(q) + "&hl=zh-CN&gl=CN&ceid=CN:zh-Hans"
		body, err := c.get(ctx, canonical, "")
		if err != nil {
			slog.Warn("sentiment collect google_news query failed", "q", q, "err", err)
			lastErr = err
			continue
		}
		out = append(out, parseGoogleNewsRSS(body, perQuery)...)
	}
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

func (c *Client) get(ctx context.Context, canonical, referer string) ([]byte, error) {
	return c.getWithUA(ctx, canonical, referer, UserAgent)
}

func (c *Client) getWithUA(ctx context.Context, canonical, referer, userAgent string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(canonical), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	return c.do(req)
}

func isRetryableNewsStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func newsRetryDelay(resp *http.Response, attempt int, base time.Duration) time.Duration {
	const maxDelay = 5 * time.Second
	if resp != nil {
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
				d := time.Duration(secs) * time.Second
				if d > maxDelay {
					return maxDelay
				}
				return d
			}
		}
	}
	d := base << attempt
	jitter := time.Duration(rand.Int63n(int64(base / 2)))
	if d+jitter > maxDelay {
		return maxDelay
	}
	return d + jitter
}

func waitNewsRetry(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) do(req *http.Request) ([]byte, error) {
	canRetry := req != nil && (((req.Method == http.MethodGet || req.Method == http.MethodHead) && req.Body == nil) || (req.Method == http.MethodPost && req.GetBody != nil))
	maxAttempts := 1
	if canRetry {
		maxAttempts = 3
	}
	waitFn := c.retryWait
	if waitFn == nil {
		waitFn = waitNewsRetry
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		attemptReq := req
		if attempt > 0 {
			attemptReq = req.Clone(req.Context())
			if req.GetBody != nil {
				attemptBody, err := req.GetBody()
				if err != nil {
					return nil, err
				}
				attemptReq.Body = attemptBody
			}
		}
		resp, err := c.http().Do(attemptReq)
		if err != nil {
			lastErr = err
			if attempt+1 < maxAttempts && req.Context().Err() == nil {
				if werr := waitFn(req.Context(), newsRetryDelay(nil, attempt, 250*time.Millisecond)); werr != nil {
					return nil, werr
				}
				continue
			}
			return nil, lastErr
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
		status := resp.StatusCode
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			if attempt+1 < maxAttempts && req.Context().Err() == nil {
				if werr := waitFn(req.Context(), newsRetryDelay(nil, attempt, 250*time.Millisecond)); werr != nil {
					return nil, werr
				}
				continue
			}
			return nil, lastErr
		}
		if status >= 300 {
			lastErr = fmt.Errorf("http %d", status)
			if isRetryableNewsStatus(status) && attempt+1 < maxAttempts && req.Context().Err() == nil {
				if werr := waitFn(req.Context(), newsRetryDelay(resp, attempt, 250*time.Millisecond)); werr != nil {
					return nil, werr
				}
				continue
			}
			return nil, lastErr
		}
		return body, nil
	}
	return nil, lastErr
}

func dedupItems(items []Item) []Item {
	fresh := FilterFresh(items, nil)
	out := make([]Item, 0, len(fresh))
	seenURLs := make(map[string]bool, len(fresh))
	for _, item := range fresh {
		if isGenericRootURL(item.URL) {
			item.URL = ""
			out = append(out, item)
			continue
		}
		canonical := canonicalNewsURL(item.URL)
		if canonical != "" && seenURLs[canonical] {
			continue
		}
		if canonical != "" {
			seenURLs[canonical] = true
		}
		out = append(out, item)
	}
	return out
}

func isGenericRootURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Host != "" && (u.Path == "" || u.Path == "/") && u.RawQuery == ""
}

func canonicalNewsURL(raw string) string {
	current := strings.TrimSpace(raw)
	for depth := 0; depth < 3 && current != ""; depth++ {
		u, err := url.Parse(current)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return current
		}
		query := u.Query()
		var wrapped string
		for _, key := range []string{"url", "target", "redirect", "redirect_url", "share_url", "link", "jump_url"} {
			values := query[key]
			if len(values) > 0 && (strings.HasPrefix(values[0], "http://") || strings.HasPrefix(values[0], "https://")) {
				wrapped = values[0]
				break
			}
		}
		if wrapped != "" {
			current = wrapped
			continue
		}
		for key := range query {
			lower := strings.ToLower(key)
			if strings.HasPrefix(lower, "utm_") || lower == "spm" || lower == "from" || lower == "ref" || lower == "hmsr" || lower == "fbclid" || lower == "gclid" {
				query.Del(key)
			}
		}
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.Fragment = ""
		u.RawQuery = query.Encode()
		u.ForceQuery = false
		u.Path = strings.TrimRight(u.Path, "/")
		if u.Path == "" {
			u.Path = "/"
		}
		return u.String()
	}
	return current
}
