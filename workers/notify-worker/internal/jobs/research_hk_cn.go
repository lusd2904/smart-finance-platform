package jobs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	hkexSearchBaseURL  = "https://www1.hkexnews.hk"
	cninfoAPIBaseURL   = "http://www.cninfo.com.cn"
	cninfoStaticDomain = "https://static.cninfo.com.cn"
	hkcnHTTPClient     = rrPublicIRHTTP
)

// MarketResearchFiling contains extracted & security-wrapped filing metadata for HK/CN/US issuers.
type MarketResearchFiling struct {
	Symbol      string
	Market      string
	AccessionNo string
	Form        string
	FiledAt     string
	FilingURL   string
	BodyText    string
	Periods     []XBRLFinancialPeriod
	Evidences   []EvidenceItem
}

func normalizeResearchMarket(sym, explicitMkt string) string {
	m := strings.ToUpper(strings.TrimSpace(explicitMkt))
	if m == "HK" || m == "CN" || m == "US" {
		return m
	}
	u := strings.ToUpper(strings.TrimSpace(sym))
	switch {
	case strings.HasSuffix(u, ".HK"):
		return "HK"
	case strings.HasSuffix(u, ".SH") || strings.HasSuffix(u, ".SZ") || strings.HasSuffix(u, ".BJ"):
		return "CN"
	default:
		return "US"
	}
}

func hkNumericCode(sym string) string {
	u := strings.ToUpper(strings.TrimSpace(sym))
	u = strings.TrimSuffix(u, ".HK")
	u = strings.TrimLeft(u, "0")
	if u == "" {
		u = "0"
	}
	return fmt.Sprintf("%05s", u)
}

func cnNumericCode(sym string) string {
	u := strings.ToUpper(strings.TrimSpace(sym))
	for _, suf := range []string{".SH", ".SZ", ".BJ"} {
		u = strings.TrimSuffix(u, suf)
	}
	return u
}

func fetchBoundedURL(ctx context.Context, method, targetURL string, body []byte, contentType string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; SFPResearch/1.0)")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := hkcnHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("http %d from %s", resp.StatusCode, targetURL)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
}

var (
	hkcnRevRe  = regexp.MustCompile(`(?i)(?:营业(?:总)?收入|revenue|turnover)[^\d\n-]{0,20}([\d,]+(?:\.\d+)?)\s*(亿|百万|million|billion)?`)
	hkcnNiRe   = regexp.MustCompile(`(?i)(?:归母净利润|净利润|net profit|profit attributable|net income)[^\d\n-]{0,20}(-?[\d,]+(?:\.\d+)?)\s*(亿|百万|million|billion)?`)
	hkcnYoyRe  = regexp.MustCompile(`(?i)(?:同比(?:增长|变动)|yoy)[^\d\n-]{0,12}(-?\d+(?:\.\d+)?)\s*%`)
	hkcnEpsRe  = regexp.MustCompile(`(?i)(?:基本每股收益|每股盈利|basic eps|diluted eps)[^\d\n-]{0,16}(-?\d+(?:\.\d+)?)`)
	hkcnDateRe = regexp.MustCompile(`(20\d{2}-\d{2}-\d{2})`)
)

func parseScaledAmount(numStr, unit string) *float64 {
	v, err := strconv.ParseFloat(strings.ReplaceAll(numStr, ",", ""), 64)
	if err != nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "亿":
		v *= 1e8
	case "百万", "million":
		v *= 1e6
	case "billion":
		v *= 1e9
	}
	return optF64(v)
}

func extractFinancialSnapshotFromText(sym, mkt, periodEnd, form, filingURL, plainText string) []XBRLFinancialPeriod {
	var p XBRLFinancialPeriod
	p.Symbol = strings.ToUpper(strings.TrimSpace(sym))
	p.Market = mkt
	p.PeriodEnd = periodEnd
	if p.PeriodEnd == "" {
		if m := hkcnDateRe.FindStringSubmatch(plainText); len(m) > 1 {
			p.PeriodEnd = m[1]
		} else {
			p.PeriodEnd = time.Now().UTC().Format("2006-01-02")
		}
	}
	p.PeriodType = "quarterly"
	p.FiscalPeriod = "Q"
	lowerForm := strings.ToLower(form)
	if strings.Contains(lowerForm, "年") || strings.Contains(lowerForm, "annual") {
		p.PeriodType = "annual"
		p.FiscalPeriod = "FY"
	} else if strings.Contains(lowerForm, "半") || strings.Contains(lowerForm, "中") || strings.Contains(lowerForm, "interim") {
		p.PeriodType = "quarterly"
		p.FiscalPeriod = "H1"
	}
	if len(p.PeriodEnd) >= 4 {
		p.FiscalYear, _ = strconv.Atoi(p.PeriodEnd[:4])
	}
	if m := hkcnRevRe.FindStringSubmatch(plainText); len(m) >= 2 {
		u := ""
		if len(m) >= 3 {
			u = m[2]
		}
		p.Revenue = parseScaledAmount(m[1], u)
	}
	if m := hkcnNiRe.FindStringSubmatch(plainText); len(m) >= 2 {
		u := ""
		if len(m) >= 3 {
			u = m[2]
		}
		p.NetIncome = parseScaledAmount(m[1], u)
	}
	if m := hkcnYoyRe.FindStringSubmatch(plainText); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			p.RevenueYoY = optF64(v)
		}
	}
	if m := hkcnEpsRe.FindStringSubmatch(plainText); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			p.EPSActual = optF64(v)
		}
	}
	if p.Revenue == nil && p.NetIncome == nil && p.EPSActual == nil {
		return nil
	}
	if mkt == "HK" {
		p.Source = "hkex"
	} else {
		p.Source = "cninfo"
	}
	p.FilingURL = filingURL
	rawObj, _ := json.Marshal(p)
	p.RawJSON = string(rawObj)
	return []XBRLFinancialPeriod{p}
}

// FetchHKEXLatestFiling queries HKEXnews disclosure feed for latest earnings announcements.
func FetchHKEXLatestFiling(ctx context.Context, db *sql.DB, sym string, maxChars int) (*MarketResearchFiling, error) {
	code := hkNumericCode(sym)
	searchURL := fmt.Sprintf("%s/search/titleSearchServlet.do?sortDir=0&sortByOptions=DateTime&category=0&market=SEHK&searchType=0&t1code=40000&t2Gcode=-2&t2code=-2&stockId=-1&documentType=-1&fromDate=&toDate=&title=%s&searchTitle=true&rowRange=10&lang=ZH",
		strings.TrimRight(hkexSearchBaseURL, "/"), url.QueryEscape(code))
	raw, err := fetchBoundedURL(ctx, http.MethodGet, searchURL, nil, "")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse HKEX response: %w", err)
	}
	var items []struct {
		Title   string `json:"TITLE"`
		FileURL string `json:"FILE_LINK"`
		RelTime string `json:"DATE_TIME"`
	}
	_ = json.Unmarshal([]byte(payload.Result), &items)
	if len(items) == 0 {
		// Fallback: top-level array
		_ = json.Unmarshal(raw, &items)
	}
	for _, it := range items {
		tLower := strings.ToLower(it.Title)
		if !strings.Contains(it.Title, "業績") && !strings.Contains(it.Title, "业绩") &&
			!strings.Contains(it.Title, "報告") && !strings.Contains(it.Title, "报告") &&
			!strings.Contains(tLower, "results") && !strings.Contains(tLower, "annual") {
			continue
		}
		docURL := strings.TrimSpace(it.FileURL)
		if docURL != "" && !strings.HasPrefix(docURL, "http") {
			docURL = strings.TrimRight(hkexSearchBaseURL, "/") + "/" + strings.TrimLeft(docURL, "/")
		}
		var docText string
		if docURL != "" {
			if docBytes, derr := fetchBoundedURL(ctx, http.MethodGet, docURL, nil, ""); derr == nil {
				docText = rrStrip(string(docBytes))
			}
		}
		if strings.TrimSpace(docText) == "" {
			docText = it.Title
		}
		docText = rrTrunc(docText, maxChars)
		filedDate := time.Now().UTC().Format("2006-01-02")
		if len(it.RelTime) >= 10 {
			// Normalize DD/MM/YYYY or YYYY-MM-DD
			s := strings.TrimSpace(it.RelTime)
			if len(s) >= 10 && s[2] == '/' && s[5] == '/' {
				filedDate = s[6:10] + "-" + s[3:5] + "-" + s[:2]
			} else if len(s) >= 10 && s[4] == '-' {
				filedDate = s[:10]
			}
		}
		periods := extractFinancialSnapshotFromText(sym, "HK", filedDate, it.Title, docURL, docText)
		if db != nil && len(periods) > 0 {
			_ = UpsertCompanyFinancials(ctx, db, periods)
		}
		return &MarketResearchFiling{
			Symbol:      strings.ToUpper(strings.TrimSpace(sym)),
			Market:      "HK",
			AccessionNo: "hkex-" + code + "-" + filedDate,
			Form:        rrTrunc(it.Title, 32),
			FiledAt:     filedDate,
			FilingURL:   docURL,
			BodyText:    docText,
			Periods:     periods,
			Evidences:   buildFinancialEvidences(periods),
		}, nil
	}
	return nil, fmt.Errorf("%s 近期未检索到 HKEX 业绩公告", sym)
}

// FetchCNINFOLatestFiling queries CNINFO disclosure API for latest A-share periodic report.
func FetchCNINFOLatestFiling(ctx context.Context, db *sql.DB, sym string, maxChars int) (*MarketResearchFiling, error) {
	code := cnNumericCode(sym)
	apiURL := strings.TrimRight(cninfoAPIBaseURL, "/") + "/new/hisAnnouncement/query"
	formVals := url.Values{
		"stock":    {code},
		"tabName":  {"fulltext"},
		"pageSize": {"15"},
		"pageNum":  {"1"},
		"category": {"category_ndbg_szsh;category_bndbg_szsh;category_yjdbg_szsh;category_sjdbg_szsh"},
	}
	raw, err := fetchBoundedURL(ctx, http.MethodPost, apiURL, []byte(formVals.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Announcements []struct {
			Title        string `json:"announcementTitle"`
			AdjunctURL   string `json:"adjunctUrl"`
			AnnounceTime int64  `json:"announcementTime"`
		} `json:"announcements"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse CNINFO response: %w", err)
	}
	for _, it := range payload.Announcements {
		title := rrStrip(it.Title)
		if !strings.Contains(title, "报告") && !strings.Contains(title, "快报") && !strings.Contains(title, "业绩") {
			continue
		}
		docURL := strings.TrimSpace(it.AdjunctURL)
		if docURL != "" && !strings.HasPrefix(docURL, "http") {
			docURL = strings.TrimRight(cninfoStaticDomain, "/") + "/" + strings.TrimLeft(docURL, "/")
		}
		var docText string
		if docURL != "" {
			if docBytes, derr := fetchBoundedURL(ctx, http.MethodGet, docURL, nil, ""); derr == nil {
				docText = rrStrip(string(docBytes))
			}
		}
		if strings.TrimSpace(docText) == "" {
			docText = title
		}
		docText = rrTrunc(docText, maxChars)
		filedDate := time.Now().UTC().Format("2006-01-02")
		if it.AnnounceTime > 0 {
			filedDate = time.UnixMilli(it.AnnounceTime).UTC().Format("2006-01-02")
		}
		periods := extractFinancialSnapshotFromText(sym, "CN", filedDate, title, docURL, docText)
		if db != nil && len(periods) > 0 {
			_ = UpsertCompanyFinancials(ctx, db, periods)
		}
		return &MarketResearchFiling{
			Symbol:      strings.ToUpper(strings.TrimSpace(sym)),
			Market:      "CN",
			AccessionNo: "cninfo-" + code + "-" + filedDate,
			Form:        rrTrunc(title, 32),
			FiledAt:     filedDate,
			FilingURL:   docURL,
			BodyText:    docText,
			Periods:     periods,
			Evidences:   buildFinancialEvidences(periods),
		}, nil
	}
	return nil, fmt.Errorf("%s 近期未检索到巨潮定期财报", sym)
}
