package store

// 美股研究：财报日历同步 + 财报发布检测（earnings_calendar_sync）。
// 数据源：Nasdaq 日历(主) / AlphaVantage demo(每周交叉校验) / SEC EDGAR(发布信号 8-K 2.02、6-K、20-F、40-F)。
// 检测到发布 -> research_reanalysis_task(pending) -> LPUSH research_reanalyze 到 llm 队列。

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

const (
	researchLLMQueue = "sfp:job:queue:llm"
	nasdaqUA         = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"
)

var earnHTTP = &http.Client{Timeout: 25 * time.Second}

func secUA() string {
	if v := strings.TrimSpace(os.Getenv("SEC_USER_AGENT")); v != "" {
		return v
	}
	return "SFP Research research@luapi.top"
}

type researchSym struct {
	Symbol    string
	CIK       string
	BatchAsOf time.Time
	// Cutoff：批次数据抓取截止时间(UTC)。之后提交到 SEC 的财报不在批次分析内，需要重分析。
	// research_batch.data_cutoff_at 为空时退回旧规则：as_of_date 次日 00:00 UTC。
	Cutoff time.Time
}

func earnGet(ctx context.Context, url string, hdr map[string]string) ([]byte, int, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, 0, err
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := earnHTTP.Do(req)
		if err != nil {
			lastErr = err
			_ = ctxutil.Sleep(ctx, time.Duration(attempt+1)*2*time.Second)
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 30<<20))
		resp.Body.Close()
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("http %d", resp.StatusCode)
			_ = ctxutil.Sleep(ctx, time.Duration(attempt+1)*3*time.Second)
			continue
		}
		return b, resp.StatusCode, nil
	}
	return nil, 0, lastErr
}

func secGet(ctx context.Context, url string) ([]byte, error) {
	_ = ctxutil.Sleep(ctx, 150*time.Millisecond) // SEC 限速 10 req/s
	b, code, err := earnGet(ctx, url, map[string]string{"User-Agent": secUA(), "Accept-Encoding": "identity"})
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("sec http %d %s", code, url)
	}
	return b, nil
}

// researchUniverse 最新批次(每个指数)的全部代码 + CIK。
func (s *Service) researchUniverse(ctx context.Context) ([]researchSym, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT v.symbol, v.as_of_date, b.data_cutoff_at FROM v_research_latest v LEFT JOIN research_batch b ON b.batch_id=v.batch_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []researchSym{}
	for rows.Next() {
		var r researchSym
		var cut sql.NullTime
		if err := rows.Scan(&r.Symbol, &r.BatchAsOf, &cut); err != nil {
			return nil, err
		}
		if cut.Valid {
			r.Cutoff = cut.Time.UTC()
		} else {
			r.Cutoff = time.Date(r.BatchAsOf.Year(), r.BatchAsOf.Month(), r.BatchAsOf.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	ciks, err := s.secTickerCIKs(ctx)
	if err == nil {
		for i := range out {
			k := strings.ReplaceAll(strings.ToUpper(out[i].Symbol), ".", "-")
			out[i].CIK = ciks[k]
		}
	}
	unique := make([]researchSym, 0, len(out))
	seen := make(map[string]bool, len(out))
	for _, item := range out {
		if !seen[strings.ToUpper(item.Symbol)] {
			seen[strings.ToUpper(item.Symbol)] = true
			unique = append(unique, item)
		}
	}
	return unique, nil
}

var cikCache = struct {
	sync.RWMutex
	at time.Time
	m  map[string]string
}{}

func (s *Service) secTickerCIKs(ctx context.Context) (map[string]string, error) {
	cikCache.RLock()
	if cikCache.m != nil && time.Since(cikCache.at) < 12*time.Hour {
		cached := cikCache.m
		cikCache.RUnlock()
		return cached, nil
	}
	cikCache.RUnlock()
	b, err := secGet(ctx, "https://www.sec.gov/files/company_tickers.json")
	if err != nil {
		return nil, err
	}
	var raw map[string]struct {
		CIK    int64  `json:"cik_str"`
		Ticker string `json:"ticker"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, v := range raw {
		t := strings.ToUpper(v.Ticker)
		if _, ok := m[t]; !ok {
			m[t] = fmt.Sprintf("%010d", v.CIK)
		}
	}
	cikCache.Lock()
	cikCache.m, cikCache.at = m, time.Now()
	cikCache.Unlock()
	return m, nil
}

// RunEarningsCalendarSync payload: mode=calendar|detect|catchup|av, days, since(YYYY-MM-DD), symbols(csv)
func (s *Service) RunEarningsCalendarSync(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	mode := strings.ToLower(fmt.Sprint(payloadOr(payload, "mode", "calendar")))
	out := map[string]interface{}{"mode": mode}
	uni, err := s.researchUniverse(ctx)
	if err != nil {
		return nil, fmt.Errorf("universe: %w", err)
	}
	out["universe"] = len(uni)
	switch mode {
	case "calendar":
		days := payloadInt(payload, "days", 14)
		n, err := s.syncNasdaqCalendar(ctx, uni, days)
		out["nasdaq_upserts"] = n
		if err != nil {
			out["nasdaq_error"] = err.Error()
		}
		// 每周一(UTC)或显式 av=true 时用 AV demo 交叉校验
		if time.Now().UTC().Weekday() == time.Monday || fmt.Sprint(payload["av"]) == "true" {
			a, c, err := s.syncAVCalendar(ctx, uni)
			out["av_rows"], out["av_conflicts"] = a, c
			if err != nil {
				out["av_error"] = err.Error()
			}
		}
		if err := s.fillCalendarCIK(ctx, uni); err != nil {
			out["cik_error"] = err.Error()
		}
		u, err := s.syncNextEarnings(ctx)
		out["next_earnings_updated"] = u
		if err != nil {
			return out, err
		}
		d, err := s.detectReleases(ctx, uni, payload, false)
		out["detect"] = d
		return out, err
	case "av":
		a, c, err := s.syncAVCalendar(ctx, uni)
		out["av_rows"], out["av_conflicts"] = a, c
		if err == nil {
			_, err = s.syncNextEarnings(ctx)
		}
		return out, err
	case "detect":
		d, err := s.detectReleases(ctx, uni, payload, false)
		out["detect"] = d
		return out, err
	case "catchup":
		d, err := s.detectReleases(ctx, uni, payload, true)
		out["detect"] = d
		if err == nil {
			_, err = s.syncNextEarnings(ctx)
		}
		return out, err
	default:
		return nil, fmt.Errorf("unknown mode %s", mode)
	}
}

func payloadOr(p map[string]interface{}, k string, def interface{}) interface{} {
	if v, ok := p[k]; ok && v != nil && fmt.Sprint(v) != "" {
		return v
	}
	return def
}

func payloadInt(p map[string]interface{}, k string, def int) int {
	v, ok := p[k]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		if n, err := strconv.Atoi(x); err == nil {
			return n
		}
	}
	return def
}

var monAbbr = map[string]string{"Jan": "01", "Feb": "02", "Mar": "03", "Apr": "04", "May": "05", "Jun": "06",
	"Jul": "07", "Aug": "08", "Sep": "09", "Oct": "10", "Nov": "11", "Dec": "12"}

// "Sep/2026" -> "2026-09"
func nasdaqPeriod(s string) string {
	p := strings.Split(strings.TrimSpace(s), "/")
	if len(p) == 2 && monAbbr[p[0]] != "" {
		return p[1] + "-" + monAbbr[p[0]]
	}
	return ""
}

func parseMoney(s string) sql.NullFloat64 {
	s = strings.TrimSpace(strings.NewReplacer("$", "", ",", "", "(", "-", ")", "").Replace(s))
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return sql.NullFloat64{Float64: f, Valid: true}
	}
	return sql.NullFloat64{}
}

func (s *Service) syncNasdaqCalendar(ctx context.Context, uni []researchSym, days int) (int, error) {
	want := map[string]bool{}
	for _, u := range uni {
		want[strings.ToUpper(u.Symbol)] = true
		want[strings.ReplaceAll(strings.ToUpper(u.Symbol), ".", "/")] = true
	}
	hdr := map[string]string{"User-Agent": nasdaqUA, "Accept": "application/json, text/plain, */*",
		"Origin": "https://www.nasdaq.com", "Referer": "https://www.nasdaq.com/", "Accept-Language": "en-US,en;q=0.9"}
	start := time.Now().UTC().AddDate(0, 0, -1)
	n, fails := 0, 0
	var lastErr error
	for i := 0; i <= days; i++ {
		d := start.AddDate(0, 0, i)
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		ds := d.Format("2006-01-02")
		b, code, err := earnGet(ctx, "https://api.nasdaq.com/api/calendar/earnings?date="+ds, hdr)
		if err != nil {
			fails++
			lastErr = fmt.Errorf("nasdaq %s: code=%d: %w", ds, code, err)
			continue
		}
		if code != 200 {
			fails++
			lastErr = fmt.Errorf("nasdaq %s: code=%d", ds, code)
			continue
		}
		var resp struct {
			Data struct {
				Rows []struct {
					Symbol string `json:"symbol"`
					Time   string `json:"time"`
					FQE    string `json:"fiscalQuarterEnding"`
					EPS    string `json:"epsForecast"`
				} `json:"rows"`
			} `json:"data"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			fails++
			lastErr = err
			continue
		}
		for _, r := range resp.Data.Rows {
			sym := strings.ToUpper(strings.TrimSpace(r.Symbol))
			if !want[sym] {
				continue
			}
			sym = strings.ReplaceAll(sym, "/", ".")
			per := nasdaqPeriod(r.FQE)
			if per == "" {
				per = d.AddDate(0, -1, 0).Format("2006-01")
			}
			tod := "unknown"
			if strings.Contains(r.Time, "pre") {
				tod = "bmo"
			} else if strings.Contains(r.Time, "after") {
				tod = "amc"
			}
			_, err := s.db.ExecContext(ctx, `INSERT INTO research_earnings_calendar(symbol,fiscal_period,expected_date,time_of_day,eps_estimate,source)
VALUES(?,?,?,?,?,'nasdaq')
ON DUPLICATE KEY UPDATE
 expected_date=IF(status='scheduled',VALUES(expected_date),expected_date),
 time_of_day=IF(status='scheduled',VALUES(time_of_day),time_of_day),
 eps_estimate=COALESCE(VALUES(eps_estimate),eps_estimate),
 source=IF(status='scheduled','nasdaq',source),
 date_conflict=IF(av_date IS NOT NULL AND ABS(DATEDIFF(av_date,VALUES(expected_date)))>2,1,0)`,
				sym, per, ds, tod, parseMoney(r.EPS))
			if err != nil {
				return n, err
			}
			n++
		}
		_ = ctxutil.Sleep(ctx, 400*time.Millisecond)
	}
	if fails > 0 && n == 0 {
		return n, lastErr
	}
	return n, nil
}

func (s *Service) syncAVCalendar(ctx context.Context, uni []researchSym) (int, int, error) {
	key := strings.TrimSpace(os.Getenv("ALPHAVANTAGE_API_KEY"))
	if key == "" {
		key = "demo"
	}
	b, code, err := earnGet(ctx, "https://www.alphavantage.co/query?function=EARNINGS_CALENDAR&horizon=3month&apikey="+key, map[string]string{"User-Agent": nasdaqUA})
	if err != nil {
		return 0, 0, fmt.Errorf("av code=%d: %w", code, err)
	}
	if code != 200 {
		return 0, 0, fmt.Errorf("av code=%d", code)
	}
	rd := csv.NewReader(strings.NewReader(string(b)))
	recs, err := rd.ReadAll()
	if err != nil {
		return 0, 0, fmt.Errorf("av csv parse (%d rows) %.120s: %w", len(recs), string(b), err)
	}
	if len(recs) < 2 || len(recs[0]) == 0 {
		return 0, 0, fmt.Errorf("av csv parse: %d rows %.120s", len(recs), string(b))
	}
	idx := map[string]int{}
	for i, h := range recs[0] {
		idx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	for _, required := range []string{"symbol", "reportdate", "fiscaldateending", "estimate"} {
		if _, ok := idx[required]; !ok {
			return 0, 0, fmt.Errorf("av csv missing header %s", required)
		}
	}
	want := map[string]bool{}
	for _, u := range uni {
		want[strings.ToUpper(u.Symbol)] = true
	}
	n := 0
	for _, r := range recs[1:] {
		if len(r) < len(recs[0]) {
			continue
		}
		sym := strings.ToUpper(strings.ReplaceAll(r[idx["symbol"]], "-", "."))
		if !want[sym] {
			continue
		}
		rep := r[idx["reportdate"]]
		fde := r[idx["fiscaldateending"]]
		if len(rep) != 10 || len(fde) < 7 {
			continue
		}
		per := fde[:7]
		_, err := s.db.ExecContext(ctx, `INSERT INTO research_earnings_calendar(symbol,fiscal_period,expected_date,av_date,eps_estimate,source)
VALUES(?,?,?,?,?,'alphavantage')
ON DUPLICATE KEY UPDATE av_date=VALUES(av_date),
 eps_estimate=COALESCE(eps_estimate,VALUES(eps_estimate)),
 date_conflict=IF(expected_date IS NOT NULL AND ABS(DATEDIFF(expected_date,VALUES(av_date)))>2,1,0)`,
			sym, per, rep, rep, parseMoney(r[idx["estimate"]]))
		if err != nil {
			return n, 0, err
		}
		n++
	}
	var conflicts int
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM research_earnings_calendar WHERE date_conflict=1 AND status='scheduled'`).Scan(&conflicts)
	return n, conflicts, nil
}

func (s *Service) fillCalendarCIK(ctx context.Context, uni []researchSym) error {
	for _, u := range uni {
		if u.CIK == "" {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE research_earnings_calendar SET cik=? WHERE symbol=? AND (cik IS NULL OR cik='')`, u.CIK, u.Symbol); err != nil {
			return err
		}
	}
	return nil
}

// syncNextEarnings 接管 research_company_rating.next_earnings：最新批次行 = 日历中最近的未来日期；
// 过去的日期挪到 last_earnings。
func (s *Service) syncNextEarnings(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE research_company_rating r
JOIN (SELECT b.batch_id FROM research_batch b WHERE b.batch_id=(SELECT b2.batch_id FROM research_batch b2 WHERE b2.index_code=b.index_code ORDER BY b2.as_of_date DESC,b2.batch_id DESC LIMIT 1)) lb ON lb.batch_id=r.batch_id
LEFT JOIN (SELECT symbol, MIN(expected_date) nd FROM research_earnings_calendar WHERE status='scheduled' AND expected_date>=UTC_DATE() GROUP BY symbol) c ON c.symbol=r.symbol
LEFT JOIN (SELECT symbol, MAX(DATE(COALESCE(filed_at,expected_date))) ld FROM research_earnings_calendar WHERE status IN ('released','analyzed','failed') GROUP BY symbol) l ON l.symbol=r.symbol
SET r.last_earnings=COALESCE(l.ld, IF(r.next_earnings<UTC_DATE(), r.next_earnings, r.last_earnings), r.last_earnings),
    r.next_earnings=IF(c.nd IS NOT NULL, c.nd, IF(r.next_earnings<UTC_DATE(), NULL, r.next_earnings))`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

type secRecent struct {
	Filings struct {
		Recent struct {
			Acc   []string `json:"accessionNumber"`
			Date  []string `json:"filingDate"`
			Acpt  []string `json:"acceptanceDateTime"`
			Form  []string `json:"form"`
			Items []string `json:"items"`
			Doc   []string `json:"primaryDocument"`
			Desc  []string `json:"primaryDocDescription"`
		} `json:"recent"`
	} `json:"filings"`
}

type releaseHit struct {
	Acc, Form, Date, Accepted, URL string
}

var earnWordsRe = regexp.MustCompile(`(?i)(quarter|q[1-4]|half[- ]year|full[- ]year|annual)[^.]{0,120}(results|net sales|revenue|earnings)|(results|earnings)[^.]{0,80}(quarter|q[1-4]|fiscal)`)

func secDocURL(cik, acc, doc string) string {
	c := strings.TrimLeft(cik, "0")
	return fmt.Sprintf("https://www.sec.gov/Archives/edgar/data/%s/%s/%s", c, strings.ReplaceAll(acc, "-", ""), doc)
}

// findRelease 在 submissions 中找 since 之后的财报发布信号。
// cutoff 非零时，SEC 接收时间不晚于 cutoff 的申报视为已被批次覆盖。
func (s *Service) findRelease(ctx context.Context, cik string, since, cutoff time.Time, expected sql.NullTime) ([]releaseHit, error) {
	b, err := secGet(ctx, "https://data.sec.gov/submissions/CIK"+cik+".json")
	if err != nil {
		return nil, err
	}
	var sub secRecent
	if err := json.Unmarshal(b, &sub); err != nil {
		return nil, err
	}
	r := sub.Filings.Recent
	hits := []releaseHit{}
	for i := range r.Acc {
		if i >= len(r.Date) || i >= len(r.Form) {
			break
		}
		fd, err := time.Parse("2006-01-02", r.Date[i])
		if err != nil || fd.Before(since) {
			continue
		}
		form := r.Form[i]
		items := ""
		if i < len(r.Items) {
			items = r.Items[i]
		}
		doc := ""
		if i < len(r.Doc) {
			doc = r.Doc[i]
		}
		h := releaseHit{Acc: r.Acc[i], Form: form, Date: r.Date[i], URL: secDocURL(cik, r.Acc[i], doc)}
		if i < len(r.Acpt) {
			h.Accepted = r.Acpt[i]
		}
		if !cutoff.IsZero() {
			if at, err := time.Parse(time.RFC3339, h.Accepted); err == nil {
				if !at.After(cutoff) {
					continue
				}
			} else if fd.Before(cutoff.Truncate(24 * time.Hour)) {
				continue
			}
		}
		switch form {
		case "8-K", "8-K/A":
			if strings.Contains(items, "2.02") {
				hits = append(hits, h)
			}
		case "10-Q", "10-Q/A", "10-K", "10-K/A":
			hits = append(hits, h)
		case "6-K":
			inWindow := expected.Valid && fd.Sub(expected.Time) >= -72*time.Hour && fd.Sub(expected.Time) <= 96*time.Hour
			if inWindow || s.sixKLooksLikeEarnings(ctx, h.URL) {
				hits = append(hits, h)
			}
		case "20-F", "40-F":
			hits = append(hits, h)
		}
	}
	return hits, nil
}

var tagRe = regexp.MustCompile(`(?s)<[^>]*>`)

func (s *Service) sixKLooksLikeEarnings(ctx context.Context, url string) bool {
	b, err := secGet(ctx, url)
	if err != nil {
		return false
	}
	if len(b) > 200000 {
		b = b[:200000]
	}
	txt := tagRe.ReplaceAllString(string(b), " ")
	return earnWordsRe.MatchString(txt)
}

// detectReleases：catchup=false 只查日历窗口内(预计日 -4..+1 天)的代码；catchup=true 查全体代码。
func (s *Service) detectReleases(ctx context.Context, uni []researchSym, payload map[string]interface{}, catchup bool) (map[string]interface{}, error) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	type cand struct {
		sym, cik, period string
		expected         sql.NullTime
		since, cutoff    time.Time
	}
	cikOf := map[string]string{}
	cutOf := map[string]time.Time{}
	for _, u := range uni {
		cikOf[u.Symbol] = u.CIK
		if t, ok := cutOf[u.Symbol]; !ok || u.Cutoff.After(t) {
			cutOf[u.Symbol] = u.Cutoff
		}
	}
	only := map[string]bool{}
	for _, x := range strings.Split(fmt.Sprint(payloadOr(payload, "symbols", "")), ",") {
		if x = strings.ToUpper(strings.TrimSpace(x)); x != "" {
			only[x] = true
		}
	}
	var sinceOverride time.Time
	if v := fmt.Sprint(payloadOr(payload, "since", "")); len(v) == 10 {
		sinceOverride, _ = time.Parse("2006-01-02", v)
	}
	cands := []cand{}
	if catchup || len(only) > 0 {
		days := payloadInt(payload, "days", 7)
		for _, u := range uni {
			if len(only) > 0 && !only[u.Symbol] {
				continue
			}
			since := today.AddDate(0, 0, -days)
			// 批次数据截止之前提交的财报已被批次覆盖（按 SEC 接收时间精确过滤，见 findRelease）
			if a := cutOf[u.Symbol].Truncate(24 * time.Hour); a.After(since) {
				since = a
			}
			if !sinceOverride.IsZero() {
				since = sinceOverride
			}
			c := cand{sym: u.Symbol, cik: u.CIK, since: since, cutoff: cutOf[u.Symbol]}
			var exp sql.NullTime
			var per sql.NullString
			_ = s.db.QueryRowContext(ctx, `SELECT expected_date, fiscal_period FROM research_earnings_calendar WHERE symbol=? AND status='scheduled' AND expected_date BETWEEN ? AND ? ORDER BY expected_date LIMIT 1`,
				u.Symbol, since.AddDate(0, 0, -4), today.AddDate(0, 0, 2)).Scan(&exp, &per)
			c.expected, c.period = exp, per.String
			cands = append(cands, c)
		}
	} else {
		rows, err := s.db.QueryContext(ctx, `SELECT symbol, fiscal_period, expected_date FROM research_earnings_calendar
WHERE status='scheduled' AND expected_date BETWEEN ? AND ?`, today.AddDate(0, 0, -4), today.AddDate(0, 0, 1))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c cand
			if err := rows.Scan(&c.sym, &c.period, &c.expected); err != nil {
				rows.Close()
				return nil, err
			}
			c.cik = cikOf[c.sym]
			c.since = c.expected.Time.AddDate(0, 0, -2)
			c.cutoff = cutOf[c.sym]
			if a := c.cutoff.Truncate(24 * time.Hour); a.After(c.since) {
				c.since = a
			}
			cands = append(cands, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	checked, found, queued, errs := 0, 0, 0, 0
	newTasks := []string{}
	var lastErr string
	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		if c.cik == "" {
			continue
		}
		checked++
		hits, err := s.findRelease(ctx, c.cik, c.since, c.cutoff, c.expected)
		if err != nil {
			errs++
			lastErr = c.sym + ": " + err.Error()
			continue
		}
		if len(hits) == 0 {
			continue
		}
		h := hits[0] // submissions 按时间倒序，取最新
		found++
		period := c.period
		if period == "" {
			period = "F" + h.Date[:7]
		}
		filedAt := h.Date + " 00:00:00"
		if accepted, err := time.Parse(time.RFC3339, h.Accepted); err == nil {
			filedAt = accepted.UTC().Format("2006-01-02 15:04:05")
		}
		ft := "domestic"
		if h.Form == "6-K" || h.Form == "20-F" || h.Form == "40-F" {
			ft = "foreign"
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO research_earnings_calendar(symbol,fiscal_period,expected_date,source,cik,filer_type,form,accession_no,filed_at,release_url,status)
VALUES(?,?,?,'edgar',?,?,?,?,?,?,'released')
ON DUPLICATE KEY UPDATE cik=VALUES(cik),filer_type=VALUES(filer_type),form=VALUES(form),accession_no=VALUES(accession_no),
 filed_at=VALUES(filed_at),release_url=VALUES(release_url),status=IF(status='scheduled','released',status)`,
			c.sym, period, h.Date, c.cik, ft, h.Form, h.Acc, filedAt, h.URL); err != nil {
			return nil, err
		}
		trig := "earnings"
		if catchup {
			trig = "catchup"
		}
		res, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO research_reanalysis_task(symbol,accession_no,form,filed_at,trigger_type,status)
VALUES(?,?,?,?,?,'pending')`, c.sym, h.Acc, h.Form, filedAt, trig)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			id, _ := res.LastInsertId()
			newTasks = append(newTasks, c.sym)
			if err := s.enqueueReanalyze(ctx, id, c.sym); err == nil {
				queued++
			}
		}
	}
	out := map[string]interface{}{"candidates": len(cands), "checked": checked, "released": found, "new_tasks": newTasks, "queued": queued, "errors": errs}
	if lastErr != "" {
		out["last_error"] = lastErr
	}
	return out, nil
}

func (s *Service) enqueueReanalyze(ctx context.Context, taskID int64, symbol string) error {
	if s.rdb == nil {
		return fmt.Errorf("no redis")
	}
	job := map[string]interface{}{
		"type":       "research_reanalyze",
		"payload":    map[string]interface{}{"task_id": taskID, "symbol": symbol},
		"jobId":      strings.ReplaceAll(uuid.NewString(), "-", ""),
		"queue":      "llm",
		"enqueuedAt": time.Now().Format("2006-01-02 15:04:05"),
	}
	raw, _ := json.Marshal(job)
	return s.rdb.LPush(ctx, researchLLMQueue, raw).Err()
}
