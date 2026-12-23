package jobs

import (
	"bytes"
	"compress/zlib"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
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
	b, _, err := fetchBoundedURLWithType(ctx, method, targetURL, body, contentType)
	return b, err
}

func fetchBoundedURLWithType(ctx context.Context, method, targetURL string, body []byte, contentType string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; SFPResearch/1.0)")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := hkcnHTTPClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, resp.Header.Get("Content-Type"), fmt.Errorf("http %d from %s", resp.StatusCode, targetURL)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return b, resp.Header.Get("Content-Type"), err
}

var (
	hkcnRevRe         = regexp.MustCompile(`(?i)(?:营业(?:总)?收入|revenue|turnover)[^\d\n-]{0,20}([\d,]+(?:\.\d+)?)\s*(万元|万|千元|千|亿|百万|million|billion)?`)
	hkcnNiRe          = regexp.MustCompile(`(?i)(?:归母净利润|净利润|net profit|profit attributable|net income)[^\d\n-]{0,20}(-?[\d,]+(?:\.\d+)?)\s*(万元|万|千元|千|亿|百万|million|billion)?`)
	hkcnYoyRe         = regexp.MustCompile(`(?i)(?:营业收入|营收|revenue|turnover)[^。；;\n]{0,60}?(?:同比(?:增长|变动)?|yoy)[^\d\n-]{0,12}(-?\d+(?:\.\d+)?)\s*%`)
	hkcnEpsRe         = regexp.MustCompile(`(?i)(?:基本每股收益|每股盈利|basic eps|diluted eps)[^\d\n-]{0,16}(-?\d+(?:\.\d+)?)`)
	hkcnPeriodDateRe  = regexp.MustCompile(`截至\s*(20\d{2})年(\d{1,2})月(\d{1,2})日`)
	hkcnChineseDateRe = regexp.MustCompile(`截至\s*([零〇一二兩三四五六七八九十]+)年([零〇一二兩三四五六七八九十]+)月([零〇一二兩三四五六七八九十]+)日`)
	hkcnPDFTextRe     = regexp.MustCompile(`(?s)\(([^()]*(?:\\.[^()]*)*)\)\s*Tj|\[(.*?)\]\s*TJ`)
)

func parseScaledAmount(numStr, unit string) *float64 {
	v, err := strconv.ParseFloat(strings.ReplaceAll(numStr, ",", ""), 64)
	if err != nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "万", "万元":
		v *= 1e4
	case "千", "千元":
		v *= 1e3
	case "亿":
		v *= 1e8
	case "百万", "million":
		v *= 1e6
	case "billion":
		v *= 1e9
	}
	return optF64(v)
}

func xbrlP4IsPDF(contentType string, b []byte) bool {
	return strings.Contains(strings.ToLower(contentType), "application/pdf") || bytes.HasPrefix(bytes.TrimSpace(b), []byte("%PDF-"))
}

func xbrlP4PDFText(ctx context.Context, b []byte) (string, bool) {
	if !bytes.HasPrefix(bytes.TrimSpace(b), []byte("%PDF-")) {
		return "", false
	}
	if _, err := exec.LookPath("pdftotext"); err == nil {
		cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, "pdftotext", "-layout", "-", "-")
		cmd.Stdin = bytes.NewReader(b)
		if out, e := cmd.Output(); e == nil && xbrlP4ReadableText(string(out)) {
			return string(out), true
		}
	}
	var out strings.Builder
	for pos := 0; pos < len(b); {
		i := bytes.Index(b[pos:], []byte("stream"))
		if i < 0 {
			break
		}
		start := pos + i + 6
		if start < len(b) && b[start] == '\r' {
			start++
		}
		if start < len(b) && b[start] == '\n' {
			start++
		}
		j := bytes.Index(b[start:], []byte("endstream"))
		if j < 0 {
			break
		}
		stream := b[start : start+j]
		pos = start + j + 9
		if z, e := zlib.NewReader(bytes.NewReader(stream)); e == nil {
			decoded, re := io.ReadAll(io.LimitReader(z, 8<<20))
			z.Close()
			if re == nil {
				stream = decoded
			} else {
				continue
			}
		}
		for _, m := range hkcnPDFTextRe.FindAllStringSubmatch(string(stream), -1) {
			s := m[1]
			if s == "" {
				s = m[2]
			}
			s = strings.ReplaceAll(s, `\(`, "(")
			s = strings.ReplaceAll(s, `\)`, ")")
			s = strings.ReplaceAll(s, `\n`, " ")
			s = strings.ReplaceAll(s, `\r`, " ")
			out.WriteString(s)
			out.WriteByte(' ')
		}
	}
	txt := out.String()
	return txt, xbrlP4ReadableText(txt)
}

func xbrlP4ReadableText(s string) bool {
	if len(strings.TrimSpace(s)) < 8 {
		return false
	}
	readable := 0
	total := 0
	for _, r := range s {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			continue
		}
		total++
		if r >= 0x20 && r <= 0x7e || r >= 0x4e00 && r <= 0x9fff || r == '\n' || r == '\r' || r == '\t' {
			readable++
		}
	}
	return total > 0 && float64(readable)/float64(total) >= 0.7
}

func xbrlP4ChineseNumber(s string) (int, bool) {
	digits := map[rune]int{'零': 0, '〇': 0, '一': 1, '二': 2, '兩': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	if strings.ContainsRune(s, '十') {
		parts := strings.SplitN(s, "十", 2)
		tens := 1
		if parts[0] != "" {
			d, ok := digits[[]rune(parts[0])[0]]
			if !ok {
				return 0, false
			}
			tens = d
		}
		ones := 0
		if len(parts) == 2 && parts[1] != "" {
			d, ok := digits[[]rune(parts[1])[0]]
			if !ok {
				return 0, false
			}
			ones = d
		}
		return tens*10 + ones, true
	}
	n := 0
	for _, r := range s {
		d, ok := digits[r]
		if !ok {
			return 0, false
		}
		n = n*10 + d
	}
	return n, len(s) > 0
}

func xbrlP4PeriodEnd(text, title, filed string) string {
	if m := hkcnPeriodDateRe.FindStringSubmatch(text); len(m) == 4 {
		return fmt.Sprintf("%s-%02s-%02s", m[1], m[2], m[3])
	}
	if m := hkcnPeriodDateRe.FindStringSubmatch(title); len(m) == 4 {
		return fmt.Sprintf("%s-%02s-%02s", m[1], m[2], m[3])
	}
	for _, source := range []string{text, title} {
		if m := hkcnChineseDateRe.FindStringSubmatch(source); len(m) == 4 {
			y, yok := xbrlP4ChineseNumber(m[1])
			mon, mok := xbrlP4ChineseNumber(m[2])
			day, dok := xbrlP4ChineseNumber(m[3])
			if yok && mok && dok && mon >= 1 && mon <= 12 && day >= 1 && day <= 31 {
				return fmt.Sprintf("%04d-%02d-%02d", y, mon, day)
			}
		}
	}
	titleYear := 0
	if idx := strings.Index(title, "年"); idx >= 4 {
		titleYear, _ = strconv.Atoi(title[idx-4 : idx])
	}
	year := titleYear
	if year == 0 && len(filed) >= 4 {
		year, _ = strconv.Atoi(filed[:4])
	}
	if year == 0 {
		return ""
	}
	all := text + " " + title
	if strings.Contains(all, "半年度") || strings.Contains(all, "中期") || strings.Contains(strings.ToLower(all), "interim") {
		return fmt.Sprintf("%04d-06-30", year)
	}
	if strings.Contains(all, "第二季度") || strings.Contains(all, "二季度") || strings.Contains(all, "Q2") {
		return fmt.Sprintf("%04d-06-30", year)
	}
	if strings.Contains(all, "第一季度") || strings.Contains(all, "一季度") {
		return fmt.Sprintf("%04d-03-31", year)
	}
	if strings.Contains(all, "第三季度") || strings.Contains(all, "三季度") {
		return fmt.Sprintf("%04d-09-30", year)
	}
	if strings.Contains(all, "第四季度") || strings.Contains(all, "四季度") || strings.Contains(all, "Q4") {
		return fmt.Sprintf("%04d-12-31", year)
	}
	if strings.Contains(all, "年度") || strings.Contains(strings.ToLower(all), "annual") {
		// 严格保留标题中的报告年份（如 2026 年 3 月披露的《2025年年度报告》对应 2025-12-31）；
		// 仅在标题无年份时按披露月份推断上一年年度报告。
		if titleYear == 0 && len(filed) >= 7 {
			if fm, ferr := strconv.Atoi(filed[5:7]); ferr == nil && fm <= 5 {
				year--
			}
		}
		return fmt.Sprintf("%04d-12-31", year)
	}
	return ""
}

func extractFinancialSnapshotFromText(sym, mkt, filedDate, form, filingURL, plainText string) []XBRLFinancialPeriod {
	var p XBRLFinancialPeriod
	p.Symbol = strings.ToUpper(strings.TrimSpace(sym))
	p.Market = mkt
	p.FiledDate = filedDate
	p.PeriodEnd = xbrlP4PeriodEnd(plainText, form, filedDate)
	if p.PeriodEnd == "" {
		return nil
	}
	p.PeriodType = "quarterly"
	p.FiscalPeriod = "Q"
	lowerForm := strings.ToLower(form)
	if strings.Contains(lowerForm, "年度") || strings.Contains(lowerForm, "annual") {
		p.PeriodType = "annual"
		p.FiscalPeriod = "FY"
	} else if strings.Contains(lowerForm, "半") || strings.Contains(lowerForm, "中") || strings.Contains(lowerForm, "interim") {
		p.PeriodType = "quarterly"
		p.FiscalPeriod = "H1"
	} else if strings.Contains(lowerForm, "三個月") || strings.Contains(lowerForm, "三个月") || strings.Contains(lowerForm, "季度") || strings.Contains(lowerForm, "quarter") {
		p.PeriodType = "quarterly"
		if strings.Contains(lowerForm, "第一") || strings.Contains(lowerForm, "一季度") {
			p.FiscalPeriod = "Q1"
		} else if strings.Contains(lowerForm, "第二") || strings.Contains(lowerForm, "二季度") {
			p.FiscalPeriod = "Q2"
		} else if strings.Contains(lowerForm, "第三") || strings.Contains(lowerForm, "三季度") {
			p.FiscalPeriod = "Q3"
		} else if strings.Contains(lowerForm, "第四") || strings.Contains(lowerForm, "四季度") {
			p.FiscalPeriod = "Q4"
		}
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

const minHKCNFilingBodyRunes = 30

func isSufficientFilingBody(body, title string) bool {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || strings.EqualFold(trimmed, strings.TrimSpace(title)) {
		return false
	}
	return len([]rune(trimmed)) >= minHKCNFilingBodyRunes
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
	if len(items) == 0 {
		fallbackURL := strings.Replace(searchURL, "stockId=-1", "stockId="+url.QueryEscape(code), 1)
		if fallback, ferr := fetchBoundedURL(ctx, http.MethodGet, fallbackURL, nil, ""); ferr == nil {
			_ = json.Unmarshal(fallback, &payload)
			_ = json.Unmarshal([]byte(payload.Result), &items)
		}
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
			if docBytes, ct, derr := fetchBoundedURLWithType(ctx, http.MethodGet, docURL, nil, ""); derr == nil {
				if xbrlP4IsPDF(ct, docBytes) {
					if text, ok := xbrlP4PDFText(ctx, docBytes); ok {
						docText = rrStrip(text)
					}
				} else {
					docText = rrStrip(string(docBytes))
				}
			}
		}
		if !isSufficientFilingBody(docText, it.Title) {
			// Fail-closed: never fall back to using the announcement title as the full financial filing.
			continue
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
			SecCode      string `json:"secCode"`
			AdjunctURL   string `json:"adjunctUrl"`
			AnnounceTime int64  `json:"announcementTime"`
		} `json:"announcements"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("parse CNINFO response: %w", err)
	}
	for _, it := range payload.Announcements {
		if secCode := strings.TrimSpace(it.SecCode); secCode != "" && secCode != code {
			continue
		}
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
			if docBytes, ct, derr := fetchBoundedURLWithType(ctx, http.MethodGet, docURL, nil, ""); derr == nil {
				if xbrlP4IsPDF(ct, docBytes) {
					if text, ok := xbrlP4PDFText(ctx, docBytes); ok {
						docText = rrStrip(text)
					}
				} else {
					docText = rrStrip(string(docBytes))
				}
			}
		}
		if !isSufficientFilingBody(docText, title) {
			// Fail-closed: never substitute a short title when the filing body failed to parse.
			continue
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
