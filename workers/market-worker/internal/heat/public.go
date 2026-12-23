package heat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/kline"
)

const (
	publicUA             = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36"
	amountSmallThreshold = 1e8
	sinaCapUnitThreshold = 1e11
)

var httpClient = &http.Client{Timeout: 20 * time.Second}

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
	req.Header.Set("Referer", "https://finance.sina.com.cn")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("GET %s status %d", rawURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	return decodeBestEffort(body), nil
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

func fetchCN(ctx context.Context) ([]Candidate, Extras) {
	var sources []string
	tencent := safeQuote("tencent-index", func() (map[string]any, error) {
		return fetchTencentQuote(ctx, "https://qt.gtimg.cn/q=sh000001")
	}, &sources)
	emIndex := safeQuote("eastmoney-index", func() (map[string]any, error) {
		return FetchEastmoneyIndex(ctx, "1.000001")
	}, &sources)
	sinaRows := safeList("sina-rank", func() ([]Candidate, error) { return FetchSinaCNRank(ctx, 3) }, &sources)
	emRows := safeList("eastmoney-rank", func() ([]Candidate, error) {
		return FetchEastmoneyRank(ctx, "m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23", 1, 80)
	}, &sources)
	extras := Extras{Source: sources}
	extras.IndexChange = firstFloat(emIndex["change_pct"], tencent["change_pct"])
	extras.Advance = asIntPtr(emIndex["advance"])
	extras.Decline = asIntPtr(emIndex["decline"])
	extras.Flat = asIntPtr(emIndex["flat"])
	extras.IndexTurnover = firstFloat(emIndex["turnover"], tencent["turnover"])
	return MergeCandidates(emRows, sinaRows), extras
}

func fetchHK(ctx context.Context) ([]Candidate, Extras) {
	var sources []string
	tencent := safeQuote("tencent-index", func() (map[string]any, error) {
		return fetchTencentQuote(ctx, "https://qt.gtimg.cn/q=r_hkHSI")
	}, &sources)
	emIndex := safeQuote("eastmoney-index", func() (map[string]any, error) {
		return FetchEastmoneyIndex(ctx, "116.HSI")
	}, &sources)
	sinaRows := safeList("sina-rank", func() ([]Candidate, error) { return FetchSinaHKRank(ctx, 3) }, &sources)
	emRows := safeList("eastmoney-rank", func() ([]Candidate, error) {
		return FetchEastmoneyRank(ctx, "m:128+t:3,m:128+t:4,m:128+t:1,m:128+t:2", 1, 80)
	}, &sources)
	extras := Extras{Source: sources}
	extras.IndexChange = firstFloat(tencent["change_pct"], emIndex["change_pct"])
	extras.Advance = asIntPtr(emIndex["advance"])
	extras.Decline = asIntPtr(emIndex["decline"])
	extras.Flat = asIntPtr(emIndex["flat"])
	extras.IndexTurnover = firstFloat(tencent["turnover"], emIndex["turnover"])
	return MergeCandidates(emRows, sinaRows), extras
}

func fetchUS(ctx context.Context) ([]Candidate, Extras) {
	var sources []string
	sinaVol := safeList("sina-us", func() ([]Candidate, error) { return FetchSinaUSRank(ctx, 6, "volume") }, &sources)
	sinaAmt := safeList("sina-us", func() ([]Candidate, error) { return FetchSinaUSRank(ctx, 3, "amount") }, &sources)
	emRows := safeList("eastmoney-rank", func() ([]Candidate, error) {
		return FetchEastmoneyRank(ctx, "m:105,m:106,m:107", 1, 80)
	}, &sources)
	tencent := safeQuote("tencent-index", func() (map[string]any, error) {
		return fetchTencentQuote(ctx, "https://qt.gtimg.cn/q="+usHeatIndexTencent())
	}, &sources)
	emIndex := safeQuote("eastmoney-index", func() (map[string]any, error) {
		return FetchEastmoneyIndex(ctx, "100.SPX")
	}, &sources)
	extras := Extras{Source: sources}
	extras.IndexChange = firstFloat(tencent["change_pct"], emIndex["change_pct"])
	extras.Advance = asIntPtr(emIndex["advance"])
	extras.Decline = asIntPtr(emIndex["decline"])
	extras.Flat = asIntPtr(emIndex["flat"])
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
	payload, err := getJSON(ctx, "https://push2.eastmoney.com/api/qt/ulist.np/get?"+qs.Encode())
	if err != nil {
		return nil, err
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
		payload, err := getJSON(ctx, "https://push2.eastmoney.com/api/qt/clist/get?"+qs.Encode())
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
		text, err := getText(ctx, "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/Market_Center.getHQNodeData?"+qs.Encode())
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
		text, err := getText(ctx, "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/Market_Center.getHKStockData?"+qs.Encode())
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
		text, err := getText(ctx, "https://stock.finance.sina.com.cn/usstock/api/jsonp.php/var%20xx=/US_CategoryService.getList?"+qs.Encode())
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

func getJSON(ctx context.Context, rawURL string) (map[string]any, error) {
	text, err := getText(ctx, rawURL)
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
	text, err := getText(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	return ParseTencentQuote(text)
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

func safeQuote(source string, fn func() (map[string]any, error), sources *[]string) map[string]any {
	out, err := fn()
	if err != nil {
		slog.Warn("public heat quote source failed", "source", source, "err", err)
		return map[string]any{}
	}
	if len(out) == 0 {
		return map[string]any{}
	}
	appendUniqueSource(sources, source)
	return out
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
