package newscollect

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	secUserAgent = "SmartFinancePlatform/1.0 (contact@sfp.luapi.top)"
	filingLimit  = 30
)

func effectiveSECUserAgent() string {
	if custom := strings.TrimSpace(os.Getenv("SEC_USER_AGENT")); custom != "" {
		return custom
	}
	return secUserAgent
}

// latin1UTF8Reader translates ISO-8859-1 / Latin-1 single-byte streams into UTF-8
// so encoding/xml can decode SEC EDGAR Atom feeds declaring encoding="ISO-8859-1".
type latin1UTF8Reader struct {
	r   io.Reader
	buf []byte
}

func (l *latin1UTF8Reader) Read(p []byte) (int, error) {
	if len(l.buf) > 0 {
		n := copy(p, l.buf)
		l.buf = l.buf[n:]
		return n, nil
	}
	raw := make([]byte, max(1, len(p)/2))
	n, err := l.r.Read(raw)
	if n > 0 {
		out := make([]byte, 0, n*2)
		for _, b := range raw[:n] {
			out = utf8.AppendRune(out, rune(b))
		}
		copied := copy(p, out)
		if copied < len(out) {
			l.buf = append(l.buf[:0], out[copied:]...)
		}
		return copied, err
	}
	return 0, err
}

func secXMLCharsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "iso-8859-1", "iso8859-1", "latin1", "latin-1", "windows-1252", "cp1252":
		return &latin1UTF8Reader{r: input}, nil
	case "us-ascii", "ascii", "utf-8", "utf8", "":
		return input, nil
	default:
		return &latin1UTF8Reader{r: input}, nil
	}
}

func newSECXMLDecoder(body []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.CharsetReader = secXMLCharsetReader
	dec.Strict = false
	return dec
}

var (
	secCIKMu     sync.Mutex
	secCIKCache  map[string]string
	secCIKExpiry time.Time
	secCIKLoader = loadCIKTickersHTTP
)

var coreCIKTickers = map[string]string{
	"0001045810": "NVDA",
	"0000320193": "AAPL",
	"0000789019": "MSFT",
	"0001652044": "GOOGL",
	"0001018724": "AMZN",
	"0001326801": "META",
	"0001318605": "TSLA",
}

var cikRE = regexp.MustCompile(`\((\d{10})\)`)
var itemRE = regexp.MustCompile(`(?i)\bitem\s+([1-8]\.\d{2})\b`)
var form4TransactionRE = regexp.MustCompile(`(?is)<transactioncode>\s*([A-Z])\s*</transactioncode>`)
var secHrefRE = regexp.MustCompile(`(?i)href=["']([^"']+)["']`)
var secClassificationRE = regexp.MustCompile(`\[(?:Form4:[^\]]+|8-K[^\]]+)\]`)
var transactionTextRE = regexp.MustCompile(`(?i)(?:transactioncode|transaction code|\bcode)\s*[:=]?\s*[<\w/]*\s*([PSMFA])\b`)
var secFiledDateRE = regexp.MustCompile(`(?i)\bfiled\s*:\s*(\d{4}-\d{2}-\d{2})\b`)

func loadCIKTickersHTTP(ctx context.Context, c *Client) (map[string]string, error) {
	body, err := c.getWithUA(ctx, "https://www.sec.gov/files/company_tickers.json", "https://www.sec.gov/", effectiveSECUserAgent())
	if err != nil {
		return nil, err
	}
	var rows map[string]struct {
		CIK    any    `json:"cik_str"`
		Ticker string `json:"ticker"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		cik := strings.TrimLeft(asString(row.CIK), "0")
		if cik == "" {
			cik = "0"
		}
		for len(cik) < 10 {
			cik = "0" + cik
		}
		if t := strings.ToUpper(strings.TrimSpace(row.Ticker)); t != "" {
			out[cik] = t
		}
	}
	return out, nil
}

func (c *Client) secCIKTickers(ctx context.Context) map[string]string {
	secCIKMu.Lock()
	defer secCIKMu.Unlock()
	if time.Now().Before(secCIKExpiry) && len(secCIKCache) > 0 {
		return secCIKCache
	}
	m := make(map[string]string, len(coreCIKTickers))
	for k, v := range coreCIKTickers {
		m[k] = v
	}
	cacheTTL := 24 * time.Hour
	if secCIKLoader != nil {
		if loaded, err := secCIKLoader(ctx, c); err == nil {
			for k, v := range loaded {
				m[k] = v
			}
		} else {
			cacheTTL = 5 * time.Minute
		}
	}
	secCIKCache, secCIKExpiry = m, time.Now().Add(cacheTTL)
	return m
}

type secAtomFeed struct {
	Entries []struct {
		Title   string `xml:"title"`
		ID      string `xml:"id"`
		Updated string `xml:"updated"`
		Summary string `xml:"summary"`
		Link    struct {
			Href string `xml:"href,attr"`
		} `xml:"link"`
	} `xml:"entry"`
}

func (c *Client) fetchSECEdgar(ctx context.Context) ([]Item, error) {
	forms := []string{"8-K", "4"}
	out := make([]Item, 0, filingLimit)
	var lastErr error
	for _, form := range forms {
		canonical := "https://www.sec.gov/cgi-bin/browse-edgar?action=getcurrent&CIK=&type=" +
			url.QueryEscape(form) + "&company=&dateb=&owner=include&start=0&count=30&output=atom"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(canonical), nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", effectiveSECUserAgent())
		req.Header.Set("Accept", "application/atom+xml,application/xml,text/xml")
		body, err := c.do(req)
		if err != nil {
			lastErr = err
			continue
		}
		out = append(out, parseSECEdgarAtomWithMap(body, form, c.secCIKTickers(ctx))...)
	}
	out = enrichSECItems(ctx, c, out)
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

func parseSECEdgarAtom(body []byte, formType string) []Item {
	return parseSECEdgarAtomWithMap(body, formType, coreCIKTickers)
}

func parseSECEdgarAtomWithMap(body []byte, formType string, tickers map[string]string) []Item {
	var feed secAtomFeed
	if err := newSECXMLDecoder(body).Decode(&feed); err != nil {
		slog.Warn("sec_edgar atom xml decode failed", "form", formType, "err", err)
		return nil
	}
	label := formType
	if label == "4" {
		label = "Form 4"
	}
	out := make([]Item, 0, len(feed.Entries))
	for _, e := range feed.Entries {
		ttl := StripHTML(e.Title)
		if ttl == "" {
			continue
		}
		content := StripHTML(e.Summary)
		if content == "" {
			content = ttl
		}
		pubTime := ParseTime(e.Updated)
		if pubTime.IsZero() {
			if fm := secFiledDateRE.FindStringSubmatch(content); len(fm) == 2 {
				pubTime = ParseTime(fm[1])
			}
		}
		ticker := ""
		if m := cikRE.FindStringSubmatch(ttl); len(m) == 2 {
			ticker = strings.ToUpper(strings.TrimSpace(tickers[m[1]]))
		}
		prefix := "[SEC " + label
		if ticker != "" {
			prefix += " $" + ticker
		}
		prefix += "] "
		switch formType {
		case "8-K":
			content = classify8K(content) + " " + content
		case "4":
			content = classifyForm4(content) + " " + content
		}
		title := Truncate(prefix+ttl, titleMax)
		idKey := strings.TrimSpace(e.ID)
		if idKey == "" {
			idKey = label + ":" + ttl
		}
		out = append(out, Item{
			Source:   "sec_edgar",
			Title:    title,
			Content:  Truncate(content, contentMax),
			URL:      strings.TrimSpace(e.Link.Href),
			PubTime:  pubTime,
			UniqHash: MakeHash("sec_edgar", idKey),
		})
	}
	return out
}

func classify8K(s string) string {
	items := itemRE.FindAllStringSubmatch(s, -1)
	seen := map[string]bool{}
	labels := make([]string, 0, len(items))
	for _, m := range items {
		item := strings.ToUpper(m[1])
		if seen[item] {
			continue
		}
		seen[item] = true
		label := "8-K一般"
		switch item {
		case "4.02":
			label = "8-K高危:财报重述"
		case "1.05":
			label = "8-K高危:网络安全事件"
		case "2.06":
			label = "8-K高危:重大减值"
		case "2.02":
			label = "8-K核心:业绩发布"
		case "1.01":
			label = "8-K核心:重大协议"
		case "5.02":
			label = "8-K核心:高管变动"
		case "7.01", "8.01":
			label = "8-K重大披露"
		}
		labels = append(labels, fmt.Sprintf("[%s/Item %s]", label, item))
	}
	return strings.Join(labels, " ")
}

func classifyForm4(s string) string {
	l := strings.ToLower(s)
	if strings.Contains(l, "10b5-1") || strings.Contains(l, "10b5–1") {
		return "[Form4:10b5-1计划]"
	}
	if strings.Contains(l, "<transactioncode>p</transactioncode>") {
		return "[Form4:公开市场增持]"
	}
	if strings.Contains(l, "<transactioncode>s</transactioncode>") {
		return "[Form4:公开市场减持]"
	}
	if strings.Contains(l, "transaction code p") || transactionTextRE.MatchString(s) && strings.EqualFold(transactionTextRE.FindStringSubmatch(s)[1], "P") {
		return "[Form4:公开市场增持]"
	}
	if strings.Contains(l, "transaction code s") || transactionTextRE.MatchString(s) && strings.EqualFold(transactionTextRE.FindStringSubmatch(s)[1], "S") {
		return "[Form4:公开市场减持]"
	}
	if strings.Contains(l, "transaction code m") || strings.Contains(l, "transaction code f") || strings.Contains(l, "transaction code a") {
		return "[Form4:常规行权/授予]"
	}
	return "[Form4:低信号例行交易]"
}

func classifyForm4XML(body []byte) string {
	raw := strings.ToLower(string(body))
	classification := ""
	if strings.Contains(raw, "10b5-1") || strings.Contains(raw, "10b5–1") {
		classification = "[Form4:10b5-1计划]"
	} else if match := form4TransactionRE.FindSubmatch(body); len(match) == 2 {
		switch strings.ToUpper(string(match[1])) {
		case "P":
			classification = "[Form4:公开市场增持]"
		case "S":
			classification = "[Form4:公开市场减持]"
		case "M", "F", "A":
			classification = "[Form4:常规行权/授予]"
		}
	}
	if classification == "" {
		classification = classifyForm4(StripHTML(string(body)))
	}
	return classification + form4StructuredMarker(body)
}

func form4StructuredMarker(body []byte) string {
	decoder := newSECXMLDecoder(body)
	var owner, title, code, sharesRaw, priceRaw string
	stack := make([]string, 0, 16)
	for {
		tok, err := decoder.Token()
		if err != nil {
			break
		}
		switch value := tok.(type) {
		case xml.StartElement:
			stack = append(stack, strings.ToLower(value.Name.Local))
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			text := strings.TrimSpace(string(value))
			if text == "" || len(stack) == 0 {
				continue
			}
			last := stack[len(stack)-1]
			if last == "value" && len(stack) >= 2 {
				switch stack[len(stack)-2] {
				case "transactionshares":
					if sharesRaw == "" {
						sharesRaw = text
					}
				case "transactionpricepershare":
					if priceRaw == "" {
						priceRaw = text
					}
				}
			} else {
				switch last {
				case "rptownername":
					if owner == "" {
						owner = text
					}
				case "officertitle":
					if title == "" {
						title = text
					}
				case "transactioncode":
					if code == "" {
						code = strings.ToUpper(text)
					}
				}
			}
		}
	}
	if code == "" {
		return ""
	}
	parts := []string{code}
	shares, sharesErr := strconv.ParseFloat(strings.ReplaceAll(sharesRaw, ",", ""), 64)
	price, priceErr := strconv.ParseFloat(strings.ReplaceAll(priceRaw, ",", ""), 64)
	if sharesErr == nil && shares > 0 {
		parts = append(parts, fmt.Sprintf("shares=%s", strconv.FormatFloat(shares, 'f', -1, 64)))
		if priceErr == nil && price >= 0 {
			parts = append(parts, fmt.Sprintf("usd=%.2f", shares*price))
		}
	}
	insider := strings.TrimSpace(owner)
	if title != "" {
		if insider != "" {
			insider += " (" + strings.TrimSpace(title) + ")"
		} else {
			insider = strings.TrimSpace(title)
		}
	}
	if insider != "" {
		parts = append(parts, "insider="+strings.Join(strings.Fields(insider), "_"))
	}
	return " [Form4:" + strings.Join(parts, " ") + "]"
}

func enrichSECItems(ctx context.Context, c *Client, items []Item) []Item {
	count := 0
	for i := range items {
		if count >= 5 || items[i].Source != "sec_edgar" {
			continue
		}
		if strings.Contains(items[i].Title, "[SEC 8-K") {
			if !strings.Contains(items[i].Content, "Item 2.02") && !strings.Contains(items[i].Content, "Item 4.02") && !strings.Contains(items[i].Content, "Item 1.05") && !strings.Contains(items[i].Content, "Item 2.06") {
				continue
			}
		} else if !strings.Contains(items[i].Title, "[SEC Form 4") {
			continue
		}
		idxCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		ua := effectiveSECUserAgent()
		body, err := c.getWithUA(idxCtx, items[i].URL, "https://www.sec.gov/", ua)
		count++
		if err != nil || len(body) == 0 {
			cancel()
			continue
		}
		if strings.Contains(items[i].Title, "[SEC Form 4") {
			detail := secDetailURL(items[i].URL, body, true)
			if detail != items[i].URL {
				if detailBody, detailErr := c.getWithUA(idxCtx, detail, items[i].URL, ua); detailErr == nil && len(detailBody) > 0 {
					body = detailBody
					items[i].URL = detail
				}
			}
			content := secClassificationRE.ReplaceAllString(items[i].Content, "")
			items[i].Content = classifyForm4XML(body) + " " + strings.TrimSpace(content)
		} else {
			detail := secDetailURL(items[i].URL, body, false)
			if detail != items[i].URL {
				if detailBody, detailErr := c.getWithUA(idxCtx, detail, items[i].URL, ua); detailErr == nil && len(detailBody) > 0 {
					body = detailBody
					items[i].URL = detail
				}
			}
			text := StripHTML(string(body))
			if text != "" {
				content := secClassificationRE.ReplaceAllString(items[i].Content, "")
				items[i].Content = Truncate(classify8K(text)+" "+strings.TrimSpace(content)+" | 正文摘要: "+text, contentMax)
			}
		}
		cancel()
	}
	return items
}

func secDetailURL(indexURL string, body []byte, form4 bool) string {
	base, err := url.Parse(indexURL)
	if err != nil {
		return indexURL
	}
	for _, match := range secHrefRE.FindAllSubmatch(body, -1) {
		ref := strings.TrimSpace(string(match[1]))
		lower := strings.ToLower(ref)
		if form4 && !strings.HasSuffix(lower, ".xml") {
			continue
		}
		if !form4 && !strings.HasSuffix(lower, ".htm") && !strings.HasSuffix(lower, ".html") {
			continue
		}
		resolved, err := base.Parse(ref)
		if err == nil {
			return resolved.String()
		}
	}
	return indexURL
}

func normalizeHKCodeForTitle(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	code = strings.TrimSuffix(code, ".HK")
	if code == "" {
		return ""
	}
	if len(code) > 4 && strings.HasPrefix(code, "0") {
		trimmed := strings.TrimLeft(code, "0")
		for len(trimmed) < 4 {
			trimmed = "0" + trimmed
		}
		code = trimmed
	}
	return code + ".HK"
}

type hkexFilingRow struct {
	NewsID    any    `json:"NEWS_ID"`
	StockCode string `json:"STOCK_CODE"`
	StockName string `json:"STOCK_NAME"`
	Title     string `json:"TITLE"`
	FileLink  string `json:"FILE_LINK"`
	DateTime  string `json:"DATE_TIME"`
	LongText  string `json:"LONG_TEXT"`
	ShortText string `json:"SHORT_TEXT"`
}

func (c *Client) fetchHKEX(ctx context.Context) ([]Item, error) {
	nowHK := time.Now().In(time.FixedZone("HKT", 8*3600))
	fromDate := nowHK.AddDate(0, 0, -1).Format("20060102")
	toDate := nowHK.Format("20060102")
	canonical := fmt.Sprintf(
		"https://www1.hkexnews.hk/search/titleSearchServlet.do?sortDir=0&sortByOptions=DateTime&category=0&market=SEHK&stockId=-1&documentType=-1&fromDate=%s&toDate=%s&title=&searchType=0&t1code=-2&t2Gcode=-2&t2code=-2&rowRange=%d&lang=ZH",
		fromDate, toDate, filingLimit*2,
	)
	body, err := c.get(ctx, canonical, "https://www1.hkexnews.hk/search/titlesearch.xhtml?lang=zh")
	if err != nil {
		return nil, err
	}
	return parseHKEXFilings(body), nil
}

func parseHKEXFilings(body []byte) []Item {
	var outer struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(body, &outer); err != nil {
		return nil
	}
	var rows []hkexFilingRow
	if len(outer.Result) > 0 && outer.Result[0] == '"' {
		var nested string
		if err := json.Unmarshal(outer.Result, &nested); err != nil {
			return nil
		}
		if err := json.Unmarshal([]byte(nested), &rows); err != nil {
			return nil
		}
	} else if len(outer.Result) > 0 {
		if err := json.Unmarshal(outer.Result, &rows); err != nil {
			return nil
		}
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		rawTitle := StripHTML(r.Title)
		if rawTitle == "" {
			continue
		}
		code := normalizeHKCodeForTitle(r.StockCode)
		name := StripHTML(r.StockName)
		prefix := "[HKEX"
		if code != "" {
			prefix += " " + code
		}
		if name != "" {
			prefix += " " + name
		}
		prefix += "] "
		meta := classifyWeakHKEX(rawTitle)
		content := prefix + rawTitle
		if meta != "" {
			content = meta + " " + content
		}
		if extra := strings.TrimSpace(StripHTML(r.LongText + " " + r.ShortText)); extra != "" {
			content += " | 摘要: " + extra
		}
		link := strings.TrimSpace(r.FileLink)
		if strings.HasPrefix(link, "/") {
			link = "https://www1.hkexnews.hk" + link
		}
		idKey := asString(r.NewsID)
		if idKey == "" {
			idKey = code + ":" + rawTitle
		}
		pubRaw := strings.ReplaceAll(strings.TrimSpace(r.DateTime), "/", "-")
		out = append(out, Item{
			Source:   "hkex",
			Title:    Truncate(prefix+rawTitle, titleMax),
			Content:  Truncate(content, contentMax),
			URL:      link,
			PubTime:  ParseTime(pubRaw),
			UniqHash: MakeHash("hkex", idKey),
		})
	}
	return out
}

func classifyWeakHKEX(title string) string {
	l := strings.ToLower(strings.TrimSpace(title))
	for _, kw := range []string{"盈喜", "盈警", "盈利警告", "業績預告", "业绩预告", "业绩快报", "立案调查", "行政处罚", "停牌", "復牌", "复牌", "回购", "減持", "减持", "增持", "重大合同", "并购重组"} {
		if strings.Contains(l, strings.ToLower(kw)) {
			return "[HKEX事件:" + kw + "]"
		}
	}
	for _, kw := range []string{"海外监管公告", "海外監管公告", "自愿性公告", "自願性公告", "翌日披露报表", "翌日披露報表", "股票交易异常波动", "股票交易異常波動"} {
		if strings.Contains(l, strings.ToLower(kw)) {
			return "[HKEX弱标题:" + kw + "]"
		}
	}
	return ""
}

func formatCNCodeForTitle(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return ""
	}
	if strings.Contains(code, ".") {
		return code
	}
	switch {
	case strings.HasPrefix(code, "92"):
		return code + ".BJ"
	case strings.HasPrefix(code, "6") || strings.HasPrefix(code, "900"):
		return code + ".SH"
	case strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8"):
		return code + ".BJ"
	default:
		return code + ".SZ"
	}
}

func (c *Client) fetchCNInfo(ctx context.Context) ([]Item, error) {
	columns := []string{"sse", "szse", "bj"}
	type result struct {
		items []Item
		err   error
	}
	results := make(chan result, len(columns))
	for _, column := range columns {
		go func(column string) {
			items, err := c.fetchCNInfoColumn(ctx, column)
			results <- result{items: items, err: err}
		}(column)
	}
	out := make([]Item, 0, filingLimit*3)
	var lastErr error
	for range columns {
		r := <-results
		if r.err != nil {
			lastErr = r.err
			continue
		}
		out = append(out, r.items...)
	}
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

func (c *Client) fetchCNInfoColumn(ctx context.Context, column string) ([]Item, error) {
	canonical := "https://www.cninfo.com.cn/new/hisAnnouncement/query"
	nowCN := time.Now().In(time.FixedZone("CST", 8*3600))
	seDate := nowCN.AddDate(0, 0, -2).Format("2006-01-02") + "~" + nowCN.Format("2006-01-02")
	form := url.Values{}
	form.Set("pageNum", "1")
	form.Set("pageSize", "30")
	form.Set("column", column)
	form.Set("tabName", "fulltext")
	form.Set("category", "category_ndbg_szsh;category_bndbg_szsh;category_yjdbg_szsh;category_sdbg_szsh;category_yjygjxz_szsh;category_qyfpxzcs_szsh;category_lcdd_szsh;category_xzcf_szsh;category_tjfx_szsh;category_zhtz_szsh;category_zf_szsh;category_gqzy_szsh;category_hg_szsh;category_jz_szsh")
	form.Set("seDate", seDate)
	form.Set("isHLtitle", "false")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(canonical), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Referer", "https://www.cninfo.com.cn/new/commonUrl/pageOfSearch?url=disclosure/list/search")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	body, err := c.do(req)
	if err != nil {
		return nil, err
	}
	return parseCNInfoFilings(body), nil
}

func parseCNInfoFilings(body []byte) []Item {
	var payload struct {
		Announcements []struct {
			AnnouncementID       any    `json:"announcementId"`
			SecCode              string `json:"secCode"`
			SecName              string `json:"secName"`
			AnnouncementTitle    string `json:"announcementTitle"`
			AdjunctURL           string `json:"adjunctUrl"`
			AnnouncementTime     any    `json:"announcementTime"`
			AnnouncementTypeName string `json:"announcementTypeName"`
			AdjunctTypeName      string `json:"adjunctTypeName"`
			AnnouncementContent  string `json:"announcementContent"`
		} `json:"announcements"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	out := make([]Item, 0, len(payload.Announcements))
	for _, a := range payload.Announcements {
		rawTitle := StripHTML(a.AnnouncementTitle)
		if rawTitle == "" {
			continue
		}
		code := formatCNCodeForTitle(a.SecCode)
		name := StripHTML(a.SecName)
		prefix := "[巨潮"
		if code != "" {
			prefix += " " + code
		}
		if name != "" {
			prefix += " " + name
		}
		prefix += "] "
		content := prefix + rawTitle
		if tag := classifyCNInfo(rawTitle, a.AnnouncementTypeName); tag != "" {
			content = tag + " " + content
		}
		meta := strings.TrimSpace(StripHTML(a.AnnouncementTypeName + " " + a.AdjunctTypeName + " " + a.AnnouncementContent))
		if meta != "" && meta != rawTitle {
			content += " | 类型: " + Truncate(meta, 200)
		}
		link := strings.TrimLeft(strings.TrimSpace(a.AdjunctURL), "/")
		if link != "" && !strings.HasPrefix(link, "http") {
			link = "https://static.cninfo.com.cn/" + link
		}
		idKey := asString(a.AnnouncementID)
		if idKey == "" {
			idKey = code + ":" + rawTitle
		}
		out = append(out, Item{
			Source:   "cninfo",
			Title:    Truncate(prefix+rawTitle, titleMax),
			Content:  Truncate(content, contentMax),
			URL:      link,
			PubTime:  ParseTime(a.AnnouncementTime),
			UniqHash: MakeHash("cninfo", idKey),
		})
	}
	return out
}

func classifyCNInfo(title, typ string) string {
	titleLower := strings.ToLower(strings.TrimSpace(title))
	for _, kw := range []string{"海外监管公告", "自愿性公告", "翌日披露报表", "股票交易异常波动"} {
		if strings.Contains(titleLower, strings.ToLower(kw)) {
			return "[巨潮弱标题:" + kw + "]"
		}
	}
	l := strings.ToLower(strings.TrimSpace(title + " " + typ))
	for _, kw := range []string{"盈喜", "盈警", "盈利预告", "业绩预告", "业绩快报", "立案调查", "行政处罚", "停牌", "复牌", "回购", "减持", "增持", "重大合同", "并购重组"} {
		if strings.Contains(l, strings.ToLower(kw)) {
			return "[巨潮事件:" + kw + "]"
		}
	}
	return ""
}
