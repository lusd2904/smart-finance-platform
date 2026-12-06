package newscollect

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	secUserAgent = "SmartFinancePlatform/1.0 (research@smartfinance.local)"
	filingLimit  = 30
)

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
			url.QueryEscape(form) + "&company=&dateb=&owner=include&start=0&count=25&output=atom"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(canonical), nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", secUserAgent)
		req.Header.Set("Accept", "application/atom+xml,application/xml,text/xml")
		body, err := c.do(req)
		if err != nil {
			lastErr = err
			continue
		}
		out = append(out, parseSECEdgarAtom(body, form)...)
	}
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

func parseSECEdgarAtom(body []byte, formType string) []Item {
	var feed secAtomFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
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
		title := Truncate("[SEC "+label+"] "+ttl, titleMax)
		content := StripHTML(e.Summary)
		if content == "" {
			content = ttl
		}
		idKey := strings.TrimSpace(e.ID)
		if idKey == "" {
			idKey = label + ":" + ttl
		}
		out = append(out, Item{
			Source:   "sec_edgar",
			Title:    title,
			Content:  Truncate(content, contentMax),
			URL:      strings.TrimSpace(e.Link.Href),
			PubTime:  ParseTime(e.Updated),
			UniqHash: MakeHash("sec_edgar", idKey),
		})
	}
	return out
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
}

func (c *Client) fetchHKEX(ctx context.Context) ([]Item, error) {
	nowHK := time.Now().In(time.FixedZone("HKT", 8*3600))
	fromDate := nowHK.AddDate(0, 0, -1).Format("20060102")
	toDate := nowHK.Format("20060102")
	canonical := fmt.Sprintf(
		"https://www1.hkexnews.hk/search/titleSearchServlet.do?sortDir=0&sortByOptions=DateTime&category=0&market=SEHK&stockId=-1&documentType=-1&fromDate=%s&toDate=%s&title=&searchType=0&t1code=-2&t2Gcode=-2&t2code=-2&rowRange=%d&lang=ZH",
		fromDate, toDate, filingLimit,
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
			Content:  Truncate(prefix+rawTitle, contentMax),
			URL:      link,
			PubTime:  ParseTime(pubRaw),
			UniqHash: MakeHash("hkex", idKey),
		})
	}
	return out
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
	case strings.HasPrefix(code, "6") || strings.HasPrefix(code, "9"):
		return code + ".SH"
	case strings.HasPrefix(code, "4") || strings.HasPrefix(code, "8") || strings.HasPrefix(code, "92"):
		return code + ".BJ"
	default:
		return code + ".SZ"
	}
}

func (c *Client) fetchCNInfo(ctx context.Context) ([]Item, error) {
	canonical := "https://www.cninfo.com.cn/new/hisAnnouncement/query"
	nowCN := time.Now().In(time.FixedZone("CST", 8*3600))
	seDate := nowCN.AddDate(0, 0, -2).Format("2006-01-02") + "~" + nowCN.Format("2006-01-02")
	form := url.Values{}
	form.Set("pageNum", "1")
	form.Set("pageSize", "30")
	form.Set("column", "szse")
	form.Set("tabName", "fulltext")
	form.Set("category", "category_ndbg_szsh;category_bndbg_szsh;category_yjdbg_szsh;category_sdbg_szsh;category_yjygjxz_szsh;category_qyfpxzcs_szsh")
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
			AnnouncementID    any    `json:"announcementId"`
			SecCode           string `json:"secCode"`
			SecName           string `json:"secName"`
			AnnouncementTitle string `json:"announcementTitle"`
			AdjunctURL        string `json:"adjunctUrl"`
			AnnouncementTime  any    `json:"announcementTime"`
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
			Content:  Truncate(prefix+rawTitle, contentMax),
			URL:      link,
			PubTime:  ParseTime(a.AnnouncementTime),
			UniqHash: MakeHash("cninfo", idKey),
		})
	}
	return out
}
