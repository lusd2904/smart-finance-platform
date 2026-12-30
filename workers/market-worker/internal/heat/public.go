package heat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/kline"
)

const (
	publicUA             = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36"
	amountSmallThreshold = 1e8
	sinaCapUnitThreshold = 1e11
	indexQuoteTimeout    = 6 * time.Second
	listSourceTimeout    = 12 * time.Second
)

var (
	httpClient          = &http.Client{Timeout: 20 * time.Second}
	quoteRetryDelay     = 250 * time.Millisecond
	eastmoneyIndexHosts = []string{"push2.eastmoney.com", "push2delay.eastmoney.com"}
)

type httpStatusError struct {
	URL        string
	StatusCode int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("GET %s status %d", e.URL, e.StatusCode)
}

func isRetryableStatus(code int) bool {
	return code == http.StatusTooManyRequests || code >= http.StatusInternalServerError
}

func isRetryableFetchErr(parentCtx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if parentCtx != nil && parentCtx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) {
		return isRetryableStatus(statusErr.StatusCode)
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, token := range []string{"status 500", "status 502", "status 503", "status 504", "status 429", "timeout", "connection reset", "eof"} {
		if strings.Contains(msg, token) {
			return true
		}
	}
	return false
}

func refererForURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "https://finance.sina.com.cn"
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case strings.Contains(host, "eastmoney.com"):
		return "https://quote.eastmoney.com/"
	case strings.Contains(host, "gtimg.cn"):
		return "https://gu.qq.com/"
	default:
		return "https://finance.sina.com.cn"
	}
}

type textGetter func(ctx context.Context, rawURL string) (string, error)

var getText textGetter = defaultGetText

func defaultGetText(ctx context.Context, rawURL string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", publicUA)
	req.Header.Set("Referer", refererForURL(rawURL))
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &httpStatusError{URL: rawURL, StatusCode: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	return decodeBestEffort(body), nil
}

func getTextWithTimeout(ctx context.Context, rawURL string, timeout time.Duration) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		return getText(ctx, rawURL)
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return getText(reqCtx, rawURL)
}

func decodeBestEffort(raw []byte) string {
	// Rank APIs are UTF-8/JSON. Tencent qt.gtimg.cn is GBK, but numeric ~ fields are ASCII.
	return string(raw)
}

func FetchPublicUniverse(ctx context.Context, market string) ([]Candidate, Extras) {
	if ctx == nil {
		ctx = context.Background()
	}
	switch market {
	case "CN":
		return fetchCN(ctx)
	case "HK":
		return fetchHK(ctx)
	default:
		return fetchUS(ctx)
	}
}

type indexQuoteBundle struct {
	tencent  map[string]any
	emIndex  map[string]any
	sina     map[string]any
	failures []string
}

func fetchMarketIndexBundle(ctx context.Context, market, tencentURL, emSecid string) indexQuoteBundle {
	var b indexQuoteBundle
	var tErr, emErr error

	b.tencent, tErr = fetchTencentQuote(ctx, tencentURL)
	if tErr != nil {
		b.failures = append(b.failures, fmt.Sprintf("tencent-index=%v", tErr))
		b.tencent = map[string]any{}
	}

	b.emIndex, emErr = FetchEastmoneyIndex(ctx, emSecid)
	if emErr != nil {
		b.failures = append(b.failures, fmt.Sprintf("eastmoney-index=%v", emErr))
		b.emIndex = map[string]any{}
	}

	hasChange := firstFloat(b.tencent["change_pct"], b.emIndex["change_pct"]) != nil
	if !hasChange {
		var sErr error
		b.sina, sErr = FetchSinaIndex(ctx, market)
		if sErr != nil {
			b.failures = append(b.failures, fmt.Sprintf("sina-index=%v", sErr))
			b.sina = map[string]any{}
		} else if len(b.sina) > 0 {
			hasChange = firstFloat(b.sina["change_pct"]) != nil
		}
	}

	if len(b.failures) > 0 {
		if hasChange {
			slog.Info("public heat index quote degraded with fallback", "market", market, "failures", strings.Join(b.failures, "; "))
		} else {
			slog.Warn("public heat quote source failed", "market", market, "source", "index", "err", strings.Join(b.failures, "; "))
		}
	}
	return b
}

func recordQuoteSource(sources *[]string, name string, quote map[string]any) {
	if len(quote) > 0 {
		appendUniqueSource(sources, name)
	}
}

func fetchCN(ctx context.Context) ([]Candidate, Extras) {
	var sources []string
	idx := fetchMarketIndexBundle(ctx, "CN", "https://qt.gtimg.cn/q=sh000001", "1.000001")
	recordQuoteSource(&sources, "tencent-index", idx.tencent)
	recordQuoteSource(&sources, "eastmoney-index", idx.emIndex)
	recordQuoteSource(&sources, "sina-index", idx.sina)
	sinaRows := safeList("sina-rank", func() ([]Candidate, error) { return FetchSinaCNRank(ctx, 3) }, &sources)
	emRows := safeList("eastmoney-rank", func() ([]Candidate, error) {
		return FetchEastmoneyRank(ctx, "m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23", 1, 80)
	}, &sources)
	extras := Extras{Source: sources}
	extras.IndexChange = firstFloat(idx.emIndex["change_pct"], idx.tencent["change_pct"], idx.sina["change_pct"])
	extras.Advance = asIntPtr(idx.emIndex["advance"])
	extras.Decline = asIntPtr(idx.emIndex["decline"])
	extras.Flat = asIntPtr(idx.emIndex["flat"])
	extras.IndexTurnover = firstFloat(idx.emIndex["turnover"], idx.tencent["turnover"], idx.sina["turnover"])
	return MergeCandidates(emRows, sinaRows), extras
}

func fetchHK(ctx context.Context) ([]Candidate, Extras) {
	var sources []string
	idx := fetchMarketIndexBundle(ctx, "HK", "https://qt.gtimg.cn/q=r_hkHSI", "116.HSI")
	recordQuoteSource(&sources, "tencent-index", idx.tencent)
	recordQuoteSource(&sources, "eastmoney-index", idx.emIndex)
	recordQuoteSource(&sources, "sina-index", idx.sina)
	sinaRows := safeList("sina-rank", func() ([]Candidate, error) { return FetchSinaHKRank(ctx, 3) }, &sources)
	emRows := safeList("eastmoney-rank", func() ([]Candidate, error) {
		return FetchEastmoneyRank(ctx, "m:128+t:3,m:128+t:4,m:128+t:1,m:128+t:2", 1, 80)
	}, &sources)
	extras := Extras{Source: sources}
	extras.IndexChange = firstFloat(idx.tencent["change_pct"], idx.emIndex["change_pct"], idx.sina["change_pct"])
	extras.Advance = asIntPtr(idx.emIndex["advance"])
	extras.Decline = asIntPtr(idx.emIndex["decline"])
	extras.Flat = asIntPtr(idx.emIndex["flat"])
	extras.IndexTurnover = firstFloat(idx.tencent["turnover"], idx.emIndex["turnover"], idx.sina["turnover"])
	return MergeCandidates(emRows, sinaRows), extras
}

func fetchUS(ctx context.Context) ([]Candidate, Extras) {
	var sources []string
	sinaVol := safeList("sina-us", func() ([]Candidate, error) { return FetchSinaUSRank(ctx, 6, "volume") }, &sources)
	sinaAmt := safeList("sina-us", func() ([]Candidate, error) { return FetchSinaUSRank(ctx, 3, "amount") }, &sources)
	emRows := safeList("eastmoney-rank", func() ([]Candidate, error) {
		return FetchEastmoneyRank(ctx, "m:105,m:106,m:107", 1, 80)
	}, &sources)
	idx := fetchMarketIndexBundle(ctx, "US", "https://qt.gtimg.cn/q="+usHeatIndexTencent(), "100.SPX")
	recordQuoteSource(&sources, "tencent-index", idx.tencent)
	recordQuoteSource(&sources, "eastmoney-index", idx.emIndex)
	recordQuoteSource(&sources, "sina-index", idx.sina)
	extras := Extras{Source: sources}
	extras.IndexChange = firstFloat(idx.tencent["change_pct"], idx.emIndex["change_pct"], idx.sina["change_pct"])
	extras.Advance = asIntPtr(idx.emIndex["advance"])
	extras.Decline = asIntPtr(idx.emIndex["decline"])
	extras.Flat = asIntPtr(idx.emIndex["flat"])
	return MergeCandidates(emRows, sinaVol, sinaAmt), extras
}

// usHeatIndexTencent maps heat IndexSymbol ^GSPC to Tencent usINX (not usGSPC).
func usHeatIndexTencent() string {
	if code, _, ok := kline.VendorIndex(MarketMeta["US"].IndexSymbol, "US"); ok && code != "" {
		return code
	}
	return "usINX"
}

// IndexDailySymbols are market_price_history_daily keys used to fill index_change_pct
// from the last two daily closes when the live quote is missing.
func IndexDailySymbols(market string) []string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "US":
		return []string{"^GSPC", "^DJI", "^IXIC"}
	case "HK":
		return []string{"HSI", "HSI.HK"}
	case "CN":
		return []string{"000001.SH"}
	default:
		return nil
	}
}

// DailyBarChangePct is (last/prev - 1) * 100 from two index daily closes.
func DailyBarChangePct(last, prev float64) *float64 {
	if last <= 0 || prev <= 0 {
		return nil
	}
	v := round4((last/prev - 1) * 100)
	return &v
}

func isCNAshareTencentPrefix(prefix string) bool {
	p := strings.ToLower(strings.TrimSpace(prefix))
	return strings.HasPrefix(p, "v_sh") || strings.HasPrefix(p, "v_sz") || strings.HasPrefix(p, "v_bj")
}

func ParseTencentQuote(text string) (map[string]any, error) {
	start := strings.Index(text, `="`)
	if start < 0 {
		return map[string]any{}, nil
	}
	prefix := text[:start]
	rest := text[start+2:]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return map[string]any{}, nil
	}
	parts := strings.Split(rest[:end], "~")
	const minParts = 6
	if len(parts) < minParts {
		return map[string]any{}, nil
	}
	last := parseFloat(indexAt(parts, 3))
	prev := parseFloat(indexAt(parts, 4))
	var change *float64
	if len(parts) > 32 {
		change = parseFloat(parts[32])
	}
	if change == nil && last != nil && prev != nil && *prev != 0 {
		v := round4((*last / *prev - 1) * 100)
		change = &v
	}
	var turnover *float64
	if len(parts) > 37 {
		turnover = parseFloat(parts[37])
		if turnover != nil && isCNAshareTencentPrefix(prefix) {
			// Tencent qt.gtimg.cn reports A-share turnover (parts[37]) in 万元; never fall back to parts[36] (volume).
			v := *turnover * 1e4
			turnover = &v
		}
	}
	out := map[string]any{"name": indexAt(parts, 1), "last": last, "prev": prev, "change_pct": change, "turnover": turnover}
	return out, nil
}

func FetchEastmoneyIndex(ctx context.Context, secid string) (map[string]any, error) {
	qs := url.Values{"fltt": {"2"}, "secids": {secid}, "fields": {"f3,f6,f14,f104,f105,f106"}}
	encoded := qs.Encode()
	hosts := eastmoneyIndexHosts
	if len(hosts) == 0 {
		hosts = []string{"push2.eastmoney.com"}
	}
	var payload map[string]any
	var lastErr error
	for i, host := range hosts {
		rawURL := "https://" + host + "/api/qt/ulist.np/get?" + encoded
		payload, lastErr = getJSONWithTimeout(ctx, rawURL, indexQuoteTimeout)
		if lastErr == nil {
			break
		}
		if i+1 >= len(hosts) || !isRetryableFetchErr(ctx, lastErr) {
			return nil, lastErr
		}
		if quoteRetryDelay > 0 {
			if sleepErr := ctxutil.Sleep(ctx, quoteRetryDelay); sleepErr != nil {
				return nil, sleepErr
			}
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	rows := jsonList(jsonMap(payload["data"])["diff"])
	if len(rows) == 0 {
		return map[string]any{}, nil
	}
	row := jsonMap(rows[0])
	return map[string]any{
		"name":       fmt.Sprint(row["f14"]),
		"change_pct": anyFloat(row["f3"]),
		"turnover":   anyFloat(row["f6"]),
		"advance":    anyInt(row["f104"]),
		"decline":    anyInt(row["f105"]),
		"flat":       anyInt(row["f106"]),
	}, nil
}

func sinaIndexCode(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "CN":
		return "s_sh000001"
	case "HK":
		return "rt_hkHSI"
	case "US":
		return "gb_$inx"
	default:
		return ""
	}
}

// FetchSinaIndex queries Sina's lightweight index quote endpoint as a fast
// fallback when both Tencent and Eastmoney index endpoints fail.
func FetchSinaIndex(ctx context.Context, market string) (map[string]any, error) {
	code := sinaIndexCode(market)
	if code == "" {
		return map[string]any{}, nil
	}
	text, err := getTextWithTimeout(ctx, "https://hq.sinajs.cn/list="+code, indexQuoteTimeout)
	if err != nil {
		return nil, err
	}
	return ParseSinaIndexQuote(market, text), nil
}

// ParseSinaIndexQuote parses Sina hq.sinajs.cn index payloads for CN/HK/US.
func ParseSinaIndexQuote(market, text string) map[string]any {
	start := strings.Index(text, `="`)
	if start < 0 {
		return map[string]any{}
	}
	rest := text[start+2:]
	end := strings.Index(rest, `"`)
	if end < 0 {
		return map[string]any{}
	}
	parts := strings.Split(rest[:end], ",")
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "CN":
		// s_sh000001: name,last,change,change_pct,volume,turnover_wan
		if len(parts) < 4 {
			return map[string]any{}
		}
		chg := parseFloat(parts[3])
		if chg == nil {
			return map[string]any{}
		}
		var turnover *float64
		if len(parts) > 5 {
			if tw := parseFloat(parts[5]); tw != nil && *tw > 0 {
				v := *tw * 1e4
				turnover = &v
			}
		}
		return map[string]any{"name": strings.TrimSpace(parts[0]), "last": parseFloat(parts[1]), "change_pct": chg, "turnover": turnover}
	case "HK":
		// rt_hkHSI: en_name,cn_name,open,prev_close,high,low,last,change,change_pct,...,turnover(11)
		if len(parts) < 9 {
			return map[string]any{}
		}
		last := parseFloat(parts[6])
		prev := parseFloat(parts[3])
		chg := parseFloat(parts[8])
		if chg == nil && last != nil && prev != nil && *prev != 0 {
			v := round4((*last / *prev - 1) * 100)
			chg = &v
		}
		if chg == nil {
			return map[string]any{}
		}
		var turnover *float64
		if len(parts) > 11 {
			if tv := parseFloat(parts[11]); tv != nil && *tv > 0 {
				turnover = tv
			}
		}
		return map[string]any{"name": strings.TrimSpace(parts[1]), "last": last, "prev": prev, "change_pct": chg, "turnover": turnover}
	default:
		// gb_$inx: name,last,change_pct,time,change,...
		if len(parts) < 3 {
			return map[string]any{}
		}
		chg := parseFloat(parts[2])
		if chg == nil {
			return map[string]any{}
		}
		return map[string]any{"name": strings.TrimSpace(parts[0]), "last": parseFloat(parts[1]), "change_pct": chg}
	}
}

func FetchEastmoneyRank(ctx context.Context, fs string, pages, pageSize int) ([]Candidate, error) {
	out := []Candidate{}
	for page := 1; page <= pages; page++ {
		if ctx != nil && ctx.Err() != nil {
			return out, ctx.Err()
		}
		qs := url.Values{
			"pn": {strconv.Itoa(page)}, "pz": {strconv.Itoa(pageSize)}, "po": {"1"}, "np": {"1"},
			"fltt": {"2"}, "invt": {"2"}, "fs": {fs}, "fid": {"f6"},
			"fields": {"f12,f14,f2,f3,f4,f6,f7,f8,f9,f10,f15,f16,f18,f20,f62"},
		}
		payload, err := getJSONWithTimeout(ctx, "https://push2.eastmoney.com/api/qt/clist/get?"+qs.Encode(), listSourceTimeout)
		if err != nil {
			return out, err
		}
		rows := jsonList(jsonMap(payload["data"])["diff"])
		if len(rows) == 0 {
			break
		}
		for _, raw := range rows {
			out = append(out, candidateFromEastmoney(jsonMap(raw)))
		}
	}
	return out, nil
}

func FetchSinaCNRank(ctx context.Context, pages int) ([]Candidate, error) {
	out := []Candidate{}
	for page := 1; page <= pages; page++ {
		if ctx != nil && ctx.Err() != nil {
			return out, ctx.Err()
		}
		qs := url.Values{"page": {strconv.Itoa(page)}, "num": {"80"}, "sort": {"amount"}, "asc": {"0"}, "node": {"hs_a"}}
		text, err := getTextWithTimeout(ctx, "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/Market_Center.getHQNodeData?"+qs.Encode(), listSourceTimeout)
		if err != nil {
			return out, err
		}
		var rows []map[string]any
		if uerr := json.Unmarshal([]byte(text), &rows); uerr != nil || len(rows) == 0 {
			if len(out) == 0 && uerr != nil {
				return nil, uerr
			}
			break
		}
		for _, row := range rows {
			cap := anyFloat(row["mktcap"])
			if cap != nil && *cap < sinaCapUnitThreshold {
				v := *cap * 10000
				cap = &v
			}
			c := Candidate{
				Symbol:       fmt.Sprint(orDefault(row["code"], row["symbol"])),
				Name:         fmt.Sprint(orDefault(row["name"], "")),
				MarketCap:    cap,
				Turnover:     anyFloat(row["amount"]),
				ChangePct:    anyFloat(row["changepercent"]),
				Last:         anyFloat(row["trade"]),
				ChangeAmount: pickFloat(row, "pricechange", "change"),
				TurnoverRate: pickFloat(row, "turnoverratio", "turnoverRatio"),
				PE:           pickFloat(row, "per", "pe"),
			}
			fillDerived(&c, anyFloat(row["high"]), anyFloat(row["low"]), pickFloat(row, "settlement", "preclose", "prevclose"))
			out = append(out, c)
		}
	}
	return out, nil
}

func FetchSinaHKRank(ctx context.Context, pages int) ([]Candidate, error) {
	out := []Candidate{}
	for page := 1; page <= pages; page++ {
		if ctx != nil && ctx.Err() != nil {
			return out, ctx.Err()
		}
		qs := url.Values{"page": {strconv.Itoa(page)}, "num": {"80"}, "sort": {"amount"}, "asc": {"0"}, "node": {"qbgg_hk"}}
		text, err := getTextWithTimeout(ctx, "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/Market_Center.getHKStockData?"+qs.Encode(), listSourceTimeout)
		if err != nil {
			return out, err
		}
		var rows []map[string]any
		if uerr := json.Unmarshal([]byte(text), &rows); uerr != nil || len(rows) == 0 {
			if len(out) == 0 && uerr != nil {
				return nil, uerr
			}
			break
		}
		for _, row := range rows {
			cap := anyFloat(row["market_value"])
			if cap != nil && *cap <= 0 {
				cap = nil
			}
			c := Candidate{
				Symbol:       fmt.Sprint(orDefault(row["symbol"], "")),
				Name:         fmt.Sprint(orDefault(row["name"], row["engname"])),
				MarketCap:    cap,
				Turnover:     anyFloat(row["amount"]),
				ChangePct:    anyFloat(row["changepercent"]),
				Last:         anyFloat(row["lasttrade"]),
				ChangeAmount: pickFloat(row, "change", "pricechange"),
				PE:           pickFloat(row, "pe", "per"),
			}
			fillDerived(&c, anyFloat(row["high"]), anyFloat(row["low"]), pickFloat(row, "prevclose", "preclose", "settlement"))
			out = append(out, c)
		}
	}
	return out, nil
}

func FetchSinaUSRank(ctx context.Context, pages int, sortField string) ([]Candidate, error) {
	out := []Candidate{}
	for page := 1; page <= pages; page++ {
		if ctx != nil && ctx.Err() != nil {
			return out, ctx.Err()
		}
		qs := url.Values{"page": {strconv.Itoa(page)}, "num": {"80"}, "sort": {sortField}, "asc": {"0"}, "market": {""}, "id": {""}}
		text, err := getTextWithTimeout(ctx, "https://stock.finance.sina.com.cn/usstock/api/jsonp.php/var%20xx=/US_CategoryService.getList?"+qs.Encode(), listSourceTimeout)
		if err != nil {
			return out, err
		}
		raw, perr := extractJSONP(text)
		if perr != nil {
			if len(out) == 0 {
				return nil, perr
			}
			break
		}
		var payload map[string]any
		if uerr := json.Unmarshal(raw, &payload); uerr != nil {
			var rows []map[string]any
			if rerr := json.Unmarshal(raw, &rows); rerr != nil {
				if len(out) == 0 {
					return nil, rerr
				}
				break
			}
			for _, row := range rows {
				out = append(out, sinaUSRow(row))
			}
			continue
		}
		rows := jsonList(payload["data"])
		if len(rows) == 0 {
			break
		}
		for _, rawRow := range rows {
			out = append(out, sinaUSRow(jsonMap(rawRow)))
		}
	}
	return out, nil
}

func sinaUSRow(row map[string]any) Candidate {
	price := anyFloat(row["price"])
	volume := anyFloat(row["volume"])
	amount := anyFloat(row["amount"])
	if amount == nil && price != nil && volume != nil {
		v := *price * *volume
		amount = &v
	}
	c := Candidate{
		Symbol:       strings.ToUpper(fmt.Sprint(orDefault(row["symbol"], ""))),
		Name:         fmt.Sprint(orDefault(row["cname"], row["name"])),
		MarketCap:    anyFloat(row["mktcap"]),
		Turnover:     amount,
		ChangePct:    anyFloat(row["chg"]),
		Last:         price,
		ChangeAmount: pickFloat(row, "diff", "pricechange", "change"),
		TurnoverRate: pickFloat(row, "turnoverratio", "turnoverRate"),
		VolumeRatio:  pickFloat(row, "volumeRatio", "volratio"),
		Amplitude:    pickFloat(row, "amplitude"),
		PE:           pickFloat(row, "pe", "per", "perc"),
	}
	fillDerived(&c, anyFloat(row["high"]), anyFloat(row["low"]), pickFloat(row, "preclose", "prevclose", "settlement"))
	return c
}

func candidateFromEastmoney(row map[string]any) Candidate {
	c := Candidate{
		Symbol:        fmt.Sprint(row["f12"]),
		Name:          fmt.Sprint(orDefault(row["f14"], row["f12"])),
		MarketCap:     anyFloat(row["f20"]),
		Turnover:      anyFloat(row["f6"]),
		ChangePct:     anyFloat(row["f3"]),
		Last:          anyFloat(row["f2"]),
		ChangeAmount:  anyFloat(row["f4"]),
		TurnoverRate:  anyFloat(row["f8"]),
		VolumeRatio:   anyFloat(row["f10"]),
		Amplitude:     anyFloat(row["f7"]),
		PE:            anyFloat(row["f9"]),
		MainNetInflow: anyFloat(row["f62"]),
	}
	fillDerived(&c, anyFloat(row["f15"]), anyFloat(row["f16"]), anyFloat(row["f18"]))
	return c
}

func pickFloat(row map[string]any, keys ...string) *float64 {
	for _, key := range keys {
		if f := anyFloat(row[key]); f != nil {
			return f
		}
	}
	return nil
}

func fillDerived(c *Candidate, high, low, prev *float64) {
	if c == nil {
		return
	}
	if c.ChangeAmount == nil && c.Last != nil && c.ChangePct != nil {
		denom := 100 + *c.ChangePct
		if denom != 0 {
			v := *c.Last * *c.ChangePct / denom
			c.ChangeAmount = &v
		}
	}
	if c.Amplitude == nil && high != nil && low != nil && prev != nil && *prev != 0 {
		v := (*high - *low) / *prev * 100
		c.Amplitude = &v
	}
}

func extractJSONP(raw string) ([]byte, error) {
	start := strings.Index(raw, "(")
	end := strings.LastIndex(raw, ")")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("jsonp payload missing")
	}
	return []byte(raw[start+1 : end]), nil
}

func getJSONWithTimeout(ctx context.Context, rawURL string, timeout time.Duration) (map[string]any, error) {
	text, err := getTextWithTimeout(ctx, rawURL, timeout)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func fetchTencentQuote(ctx context.Context, rawURL string) (map[string]any, error) {
	var text string
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		text, err = getTextWithTimeout(ctx, rawURL, indexQuoteTimeout)
		if err == nil {
			return ParseTencentQuote(text)
		}
		if attempt == 1 || !isRetryableFetchErr(ctx, err) {
			return nil, err
		}
		if quoteRetryDelay > 0 {
			if sleepErr := ctxutil.Sleep(ctx, quoteRetryDelay); sleepErr != nil {
				return nil, sleepErr
			}
		}
	}
	return nil, err
}

func appendUniqueSource(sources *[]string, name string) {
	if sources == nil || name == "" {
		return
	}
	for _, s := range *sources {
		if s == name {
			return
		}
	}
	*sources = append(*sources, name)
}

func safeList(source string, fn func() ([]Candidate, error), sources *[]string) []Candidate {
	out, err := fn()
	if err != nil {
		slog.Warn("public heat list source failed", "source", source, "err", err)
		return []Candidate{}
	}
	if len(out) == 0 {
		return []Candidate{}
	}
	appendUniqueSource(sources, source)
	return out
}

func parseFloat(raw string) *float64 {
	text := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, ",", ""), "%", ""))
	if text == "" || text == "-" {
		return nil
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil
	}
	return &v
}

func anyFloat(v any) *float64 {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case float64:
		return &x
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return nil
		}
		return &f
	case int:
		f := float64(x)
		return &f
	case string:
		return parseFloat(x)
	default:
		return parseFloat(fmt.Sprint(x))
	}
}

func anyInt(v any) int {
	f := anyFloat(v)
	if f == nil {
		return 0
	}
	return int(*f)
}

func asIntPtr(v any) *int {
	if v == nil {
		return nil
	}
	n := anyInt(v)
	return &n
}

func firstFloat(vals ...any) *float64 {
	for _, v := range vals {
		if f := asFloatPtr(v); f != nil {
			return f
		}
	}
	return nil
}

func asFloatPtr(v any) *float64 {
	if v == nil {
		return nil
	}
	if f, ok := v.(*float64); ok {
		return f
	}
	return anyFloat(v)
}

func jsonMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func jsonList(v any) []any {
	if list, ok := v.([]any); ok {
		return list
	}
	return nil
}

func indexAt(parts []string, i int) string {
	if i < 0 || i >= len(parts) {
		return ""
	}
	return parts[i]
}

func orDefault(v, fallback any) any {
	if v == nil {
		return fallback
	}
	s := fmt.Sprint(v)
	if s == "" || s == "<nil>" {
		return fallback
	}
	return v
}
