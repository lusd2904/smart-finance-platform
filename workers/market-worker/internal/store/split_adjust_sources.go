package store

// Split candidate cliff scanning and Yahoo Finance / StockAnalysis HTTP fetchers.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
)

// splitCliffScan: 最近 N 个交易日内前收/开 ≥1.8 倍或 ≤1/1.8 的断崖（候选，非证据）。
func (s *Service) splitCliffScan(ctx context.Context, market string, days int) (map[string]string, error) {
	var from string
	err := s.db.QueryRowContext(ctx, `SELECT MIN(trade_date) FROM (SELECT DISTINCT trade_date FROM market_price_history_daily WHERE market=? AND trade_date>=? ORDER BY trade_date DESC LIMIT ?) t`,
		market, time.Now().AddDate(0, 0, -days*2-7).Format("2006-01-02"), days+1).Scan(&from)
	if err != nil || from == "" {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT symbol,trade_date,pc,op FROM (
 SELECT symbol,trade_date,IF(open_price>0,open_price,close_price) op, LAG(close_price) OVER (PARTITION BY symbol ORDER BY trade_date) pc
 FROM market_price_history_daily WHERE market=? AND trade_date>=?) t
 WHERE pc>0 AND op>0 AND (pc/op>=1.8 OR op/pc>=1.8)`, market, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var sym, d string
		var pc, op float64
		if rows.Scan(&sym, &d, &pc, &op) == nil {
			out[sym] = d
		}
	}
	return out, rows.Err()
}

func fetchYahooDaily(ctx context.Context, sym string) (map[string]float64, []splitEv, error) {
	p2 := time.Now().Add(24 * time.Hour).Unix()
	p1 := time.Now().AddDate(-3, 0, 0).Unix()
	u := fmt.Sprintf("https://query2.finance.yahoo.com/v8/finance/chart/%s?period1=%d&period2=%d&interval=1d&events=split", strings.ReplaceAll(sym, ".", "-"), p1, p2)
	var body []byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		body, err = httpGet(ctx, u)
		if err == nil {
			break
		}
		if err := ctxutil.Sleep(ctx, time.Duration(2+attempt*3)*time.Second); err != nil {
			return nil, nil, err
		}
	}
	if err != nil {
		return nil, nil, err
	}
	var j struct {
		Chart struct {
			Result []struct {
				Timestamp []int64 `json:"timestamp"`
				Events    struct {
					Splits map[string]struct {
						Date        int64   `json:"date"`
						Numerator   float64 `json:"numerator"`
						Denominator float64 `json:"denominator"`
						SplitRatio  string  `json:"splitRatio"`
					} `json:"splits"`
				} `json:"events"`
				Indicators struct {
					Quote []struct {
						Close []*float64 `json:"close"`
					} `json:"quote"`
				} `json:"indicators"`
			} `json:"result"`
		} `json:"chart"`
	}
	if err := json.Unmarshal(body, &j); err != nil {
		return nil, nil, err
	}
	if len(j.Chart.Result) == 0 {
		return nil, nil, fmt.Errorf("yahoo no result")
	}
	r := j.Chart.Result[0]
	ny := nyLoc()
	cl := map[string]float64{}
	if len(r.Indicators.Quote) > 0 {
		q := r.Indicators.Quote[0].Close
		for i, ts := range r.Timestamp {
			if i < len(q) && q[i] != nil {
				cl[time.Unix(ts, 0).In(ny).Format("2006-01-02")] = *q[i]
			}
		}
	}
	var evs []splitEv
	for _, v := range r.Events.Splits {
		if v.Numerator > 0 && v.Denominator > 0 {
			evs = append(evs, splitEv{Ex: time.Unix(v.Date, 0).In(ny).Format("2006-01-02"), Ratio: v.Numerator / v.Denominator, Label: v.SplitRatio})
		}
	}
	sort.Slice(evs, func(i, k int) bool { return evs[i].Ex < evs[k].Ex })
	return cl, evs, nil
}

func httpGet(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", splitUA)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := splitHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return b, err
}

type saSplit struct {
	Ex, Sym string
	Ratio   float64
}

func (x saSplit) Ex2Days(d string) float64 { return absDays(x.Ex, d) }

var (
	reSATr   = regexp.MustCompile(`(?s)<tr[^>]*>(.*?)</tr>`)
	reSATd   = regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`)
	reTag    = regexp.MustCompile(`<[^>]+>`)
	reSAFor  = regexp.MustCompile(`([\d.]+)\s+for\s+([\d.]+)`)
	reSALast = regexp.MustCompile(`The last stock split was on ([A-Za-z]+ \d+, \d{4})\. It was an? [a-z ]*split with a ratio of (\d+(?:\.\d+)?):(\d+(?:\.\d+)?)`)
)

// fetchSARecentSplits parses https://stockanalysis.com/actions/splits/ (最近约 50 条)。
func fetchSARecentSplits(ctx context.Context) ([]saSplit, error) {
	b, err := httpGet(ctx, "https://stockanalysis.com/actions/splits/")
	if err != nil {
		return nil, err
	}
	var out []saSplit
	for _, tr := range reSATr.FindAllStringSubmatch(string(b), -1) {
		tds := reSATd.FindAllStringSubmatch(tr[1], -1)
		if len(tds) < 5 {
			continue
		}
		cell := func(i int) string { return strings.TrimSpace(reTag.ReplaceAllString(tds[i][1], "")) }
		t, err := time.Parse("Jan 2, 2006", cell(0))
		if err != nil {
			continue
		}
		m := reSAFor.FindStringSubmatch(cell(4))
		if m == nil {
			continue
		}
		a, _ := strconv.ParseFloat(m[1], 64)
		c, _ := strconv.ParseFloat(m[2], 64)
		if a <= 0 || c <= 0 {
			continue
		}
		out = append(out, saSplit{Ex: t.Format("2006-01-02"), Sym: strings.ToUpper(strings.ReplaceAll(cell(1), "$", "")), Ratio: a / c})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("sa list parse empty")
	}
	return out, nil
}

func fetchSALastSplit(ctx context.Context, sym string) (float64, string, error) {
	b, err := httpGet(ctx, "https://stockanalysis.com/stocks/"+strings.ToLower(strings.ReplaceAll(sym, ".", "-"))+"/statistics/")
	if err != nil {
		return 0, "", err
	}
	m := reSALast.FindStringSubmatch(string(b))
	if m == nil {
		return 0, "", fmt.Errorf("no split info")
	}
	t, err := time.Parse("January 2, 2006", m[1])
	if err != nil {
		return 0, "", err
	}
	a, _ := strconv.ParseFloat(m[2], 64)
	c, _ := strconv.ParseFloat(m[3], 64)
	if a <= 0 || c <= 0 {
		return 0, "", fmt.Errorf("bad ratio")
	}
	return a / c, t.Format("2006-01-02"), nil
}

var _ = sql.ErrNoRows
