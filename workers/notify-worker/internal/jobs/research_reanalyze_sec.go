package jobs

// research_reanalyze SEC EDGAR filing resolution and press-release extraction.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

// ---------- SEC 新闻稿 ----------

var rrPublicIRHTTP = httpx.NewSafePublicHTTPClient(25 * time.Second)
var rrP4CIKCache = struct {
	sync.RWMutex
	values map[string]string
}{values: map[string]string{}}

func rrSecGet(ctx context.Context, url string) ([]byte, error) {
	if err := ctxutil.Sleep(ctx, 150*time.Millisecond); err != nil {
		return nil, err
	}
	var lastErr error
	for i := 0; i < 3; i++ {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if rerr != nil {
			return nil, rerr
		}
		req.Header.Set("User-Agent", rrSecUA())
		resp, err := rrHTTP.Do(req)
		if err != nil {
			lastErr = err
			if serr := ctxutil.Sleep(ctx, 2*time.Second); serr != nil {
				return nil, serr
			}
			continue
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			if serr := ctxutil.Sleep(ctx, 2*time.Second); serr != nil {
				return nil, serr
			}
			continue
		}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("sec http %d", resp.StatusCode)
			wait := 3 * time.Second
			if ra, perr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); perr == nil && ra > 0 && ra <= 30 {
				wait = time.Duration(ra) * time.Second
			}
			if serr := ctxutil.Sleep(ctx, wait); serr != nil {
				return nil, serr
			}
			continue
		}
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("sec http %d %s", resp.StatusCode, url)
		}
		return b, nil
	}
	return nil, lastErr
}

func rrCIK(ctx context.Context, db *sql.DB, sym string) (string, error) {
	key := strings.ToUpper(strings.TrimSpace(sym))
	rrP4CIKCache.RLock()
	cached := rrP4CIKCache.values[key]
	rrP4CIKCache.RUnlock()
	if cached != "" {
		return cached, nil
	}
	var cik sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT cik FROM research_earnings_calendar WHERE symbol=? AND cik IS NOT NULL AND cik<>'' LIMIT 1`, sym).Scan(&cik)
	if cik.String != "" {
		rrP4CIKCache.Lock()
		rrP4CIKCache.values[key] = cik.String
		rrP4CIKCache.Unlock()
		return cik.String, nil
	}
	b, err := rrSecGet(ctx, "https://www.sec.gov/files/company_tickers.json")
	if err != nil {
		return "", err
	}
	var raw map[string]struct {
		CIK    int64  `json:"cik_str"`
		Ticker string `json:"ticker"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return "", err
	}
	want := strings.ReplaceAll(strings.ToUpper(sym), ".", "-")
	for _, v := range raw {
		if strings.ToUpper(v.Ticker) == want {
			result := fmt.Sprintf("%010d", v.CIK)
			rrP4CIKCache.Lock()
			rrP4CIKCache.values[key] = result
			rrP4CIKCache.Unlock()
			return result, nil
		}
	}
	return "", fmt.Errorf("SEC 无 %s 的 CIK", sym)
}

type rrHit struct{ Acc, Form, Accepted string }

func (s *Service) resolveLatestRelease(ctx context.Context, sym string) (rrHit, string) {
	hit, err := rrLatestRelease(ctx, s.db, sym)
	if err != nil {
		return rrHit{}, err.Error()
	}
	return hit, ""
}

// rrLatestRelease 手动触发：最近 120 天的 8-K(2.02) / 6-K / 20-F / 40-F（6-K 取正文像财报的那一份）。
func rrLatestRelease(ctx context.Context, db *sql.DB, sym string) (rrHit, error) {
	cik, err := rrCIK(ctx, db, sym)
	if err != nil {
		return rrHit{}, err
	}
	b, err := rrSecGet(ctx, "https://data.sec.gov/submissions/CIK"+cik+".json")
	if err != nil {
		return rrHit{}, err
	}
	var sub struct {
		Filings struct {
			Recent struct {
				Acc   []string `json:"accessionNumber"`
				Date  []string `json:"filingDate"`
				Acpt  []string `json:"acceptanceDateTime"`
				Form  []string `json:"form"`
				Items []string `json:"items"`
				Doc   []string `json:"primaryDocument"`
			} `json:"recent"`
		} `json:"filings"`
	}
	if err := json.Unmarshal(b, &sub); err != nil {
		return rrHit{}, err
	}
	r := sub.Filings.Recent
	since := time.Now().AddDate(0, 0, -120).Format("2006-01-02")
	for i := range r.Acc {
		if i >= len(r.Date) || r.Date[i] < since {
			break
		}
		if i >= len(r.Form) {
			break
		}
		acptRaw := ""
		if i < len(r.Acpt) {
			acptRaw = r.Acpt[i]
		}
		acpt := strings.Replace(strings.TrimSuffix(acptRaw, ".000Z"), "T", " ", 1)
		switch r.Form[i] {
		case "8-K":
			if i < len(r.Items) && strings.Contains(r.Items[i], "2.02") {
				return rrHit{r.Acc[i], r.Form[i], acpt}, nil
			}
		case "6-K":
			if i < len(r.Doc) && r.Doc[i] != "" {
				doc, err := rrSecGet(ctx, rrDocURL(cik, r.Acc[i], r.Doc[i]))
				if err == nil && rrEarnRe.MatchString(rrStrip(string(doc))) {
					return rrHit{r.Acc[i], r.Form[i], acpt}, nil
				}
			}
			// 6-K 正文通常在 EX-99；看索引里的展品
			if txt, _, err := rrExhibitText(ctx, cik, r.Acc[i], 20000); err == nil && rrEarnRe.MatchString(txt) {
				return rrHit{r.Acc[i], r.Form[i], acpt}, nil
			}
		case "20-F", "40-F":
			return rrHit{r.Acc[i], r.Form[i], acpt}, nil
		case "10-Q", "10-K":
			return rrHit{r.Acc[i], r.Form[i], acpt}, nil
		}
	}
	return rrHit{}, fmt.Errorf("%s 近 120 天无财报发布信号", sym)
}

var rrEarnRe = regexp.MustCompile(`(?i)(quarter|q[1-4]|half[- ]year|full[- ]year|annual)[^.]{0,120}(results|net sales|revenue|earnings)|(results|earnings)[^.]{0,80}(quarter|q[1-4]|fiscal)`)

func rrDocURL(cik, acc, doc string) string {
	return fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%s/%s/%s", strings.TrimLeft(cik, "0"), strings.ReplaceAll(acc, "-", ""), doc)
}

var (
	rrScriptRe = regexp.MustCompile(`(?is)<(script|style|head)[^>]*>.*?</(script|style|head)>`)
	rrBrRe     = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/tr|/li|/h[1-6]|/table)[^>]*>`)
	rrTdRe     = regexp.MustCompile(`(?i)<\s*/t[dh][^>]*>`)
	rrTagRe    = regexp.MustCompile(`(?s)<[^>]*>`)
	rrSpRe     = regexp.MustCompile(`[ \t\x{00a0}]+`)
	rrNlRe     = regexp.MustCompile(`\n\s*\n+`)
	rrPipeRe   = regexp.MustCompile(`(\|\s*){2,}`)
)

func rrStrip(h string) string {
	h = rrScriptRe.ReplaceAllString(h, " ")
	h = rrBrRe.ReplaceAllString(h, "\n")
	h = rrTdRe.ReplaceAllString(h, " | ")
	h = rrTagRe.ReplaceAllString(h, " ")
	h = html.UnescapeString(h)
	h = rrSpRe.ReplaceAllString(h, " ")
	lines := strings.Split(h, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		l = rrPipeRe.ReplaceAllString(l, "| ")
		l = strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "|"))
		if l != "" {
			out = append(out, l)
		}
	}
	return rrNlRe.ReplaceAllString(strings.Join(out, "\n"), "\n")
}

// rrExhibitText 取 filing 索引中的 EX-99.x（优先 99.1），无则取主文档。
func rrExhibitText(ctx context.Context, cik, acc string, maxChars int) (string, string, error) {
	base := fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%s/%s/", strings.TrimLeft(cik, "0"), strings.ReplaceAll(acc, "-", ""))
	b, err := rrSecGet(ctx, base+"index.json")
	if err != nil {
		return "", "", err
	}
	var idx struct {
		Directory struct {
			Item []struct {
				Name string `json:"name"`
				Size string `json:"size"`
			} `json:"item"`
		} `json:"directory"`
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		return "", "", err
	}
	type cand struct {
		name  string
		score int
		size  int
	}
	cs := []cand{}
	for _, it := range idx.Directory.Item {
		n := strings.ToLower(it.Name)
		if (!strings.HasSuffix(n, ".htm") && !strings.HasSuffix(n, ".html") && !strings.HasSuffix(n, ".txt")) || strings.Contains(n, "index") {
			continue
		}
		sz, _ := strconv.Atoi(it.Size)
		sc := 0
		compact := strings.NewReplacer("-", "", "_", "", ".", "").Replace(n)
		switch {
		case strings.Contains(compact, "ex991") || strings.Contains(compact, "exhibit991") || strings.Contains(compact, "ex9901"):
			sc = 100
		case strings.Contains(compact, "ex99") || strings.Contains(compact, "exhibit99"):
			sc = 80
		case strings.Contains(n, "press") || strings.Contains(n, "earn") || strings.Contains(n, "result"):
			sc = 60
		case strings.HasSuffix(n, ".txt"):
			sc = -10
		default:
			sc = 10
		}
		cs = append(cs, cand{it.Name, sc, sz})
	}
	if len(cs) == 0 {
		return "", "", fmt.Errorf("filing 无 htm 文档")
	}
	sort.SliceStable(cs, func(a, b int) bool {
		if cs[a].score != cs[b].score {
			return cs[a].score > cs[b].score
		}
		return cs[a].size > cs[b].size
	})
	var sb strings.Builder
	first := ""
	for i, c := range cs {
		if i >= 3 || sb.Len() >= maxChars {
			break
		}
		if c.score < 60 && sb.Len() > 3000 {
			break
		}
		d, err := rrSecGet(ctx, base+c.name)
		if err != nil {
			continue
		}
		txt := rrStrip(string(d))
		if len(txt) < 300 {
			continue
		}
		if first == "" {
			first = base + c.name
		}
		sb.WriteString("\n=== " + c.name + " ===\n")
		sb.WriteString(txt)
	}
	out := sb.String()
	if r := []rune(out); len(r) > maxChars {
		out = string(r[:maxChars]) + "\n…（截断）"
	}
	if strings.TrimSpace(out) == "" {
		return "", "", fmt.Errorf("filing 文档为空")
	}
	return out, first, nil
}

func rrFetchPressRelease(ctx context.Context, db *sql.DB, sym, acc string, params map[string]interface{}, maxChars int) (string, string, error) {
	if strings.HasPrefix(acc, "manual-") {
		return "", "", fmt.Errorf("manual accession 无 SEC 文档")
	}
	cik, err := rrCIK(ctx, db, sym)
	if err != nil {
		return "", "", err
	}
	txt, url, err := rrExhibitText(ctx, cik, acc, maxChars)
	if err == nil && len([]rune(txt)) >= 1500 {
		return txt, url, nil
	}
	// 外国发行人 IR 页兜底：params_json.ir_fallback_urls = {"SYM": "https://..."}
	if m, ok := params["ir_fallback_urls"].(map[string]interface{}); ok {
		if u := strings.TrimSpace(strOr(m[sym])); strings.HasPrefix(strings.ToLower(u), "https://") {
			if req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, u, nil); reqErr == nil {
				req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; SFPResearch/1.0)")
				if resp, e := rrPublicIRHTTP.Do(req); e == nil {
					b, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
					resp.Body.Close()
					if rerr == nil && resp.StatusCode == 200 {
						ir := rrStrip(string(b))
						if r := []rune(ir); len(r) > maxChars {
							ir = string(r[:maxChars])
						}
						return strings.TrimSpace(txt + "\n=== IR 页 " + u + " ===\n" + ir), u, nil
					}
				}
			}
		}
	}
	if err != nil {
		return "", "", err
	}
	return txt, url, nil
}

func rrInt(v interface{}, def int) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	}
	return def
}

func rrTrunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
