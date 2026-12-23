package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
)

var form4Marker = regexp.MustCompile(`(?i)\[Form4:([PS])(?:\s+([^\]]*))?\]`)
var form4Symbol = regexp.MustCompile(`(?i)(?:symbol=|\$)([A-Z][A-Z0-9.\-]{0,9})`)

type insiderAggregate struct {
	BuyCount, SellCount   int
	BuyAmount, SellAmount float64
	Symbols               []string
}

type smartMarketData struct {
	SouthboundChange float64                    `json:"southbound_change"`
	ShortRatio       float64                    `json:"short_ratio"`
	HasShortRatio    bool                       `json:"-"`
	InstitutionNet   float64                    `json:"institution_net"`
	MarginChange5D   float64                    `json:"margin_change_5d"`
	ParsedRows       int                        `json:"-"`
	SymbolData       map[string]smartMarketData `json:"-"`
}

func (s *Service) SyncSmartMoney(ctx context.Context, market, tradeDate string) (map[string]interface{}, error) {
	return s.syncSmartMoneyWithClient(ctx, market, tradeDate, &http.Client{Timeout: 10 * time.Second}, smartMoneyEndpoint)
}

func smartMoneyEndpoint(m string) string {
	switch strings.ToUpper(strings.TrimSpace(m)) {
	case "HK":
		// D4-05: 东财港股通南向持股明细（MARKET_CODE="S"），替换原误用的北向 RPT_MUTUAL_HOLDSTOCKNORTHSTA。
		return `https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=RPT_MUTUAL_HOLD_DET&columns=ALL&filter=(MARKET_CODE=%22S%22)&pageNumber=1&pageSize=100&sortColumns=HOLD_DATE,HOLD_MARKET_CAPFIVE&sortTypes=-1,-1`
	case "CN":
		// D4-05: 补齐龙虎榜机构买卖明细必需参数 columns/page/sort。
		return `https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=RPT_ORGANIZATION_TRADE_DETAILS&columns=ALL&pageNumber=1&pageSize=100&sortColumns=TRADE_DATE&sortTypes=-1`
	default:
		return ""
	}
}

func (s *Service) syncSmartMoneyWithClient(ctx context.Context, market, tradeDate string, client *http.Client, endpoint func(string) string) (map[string]interface{}, error) {
	markets := []string{strings.ToUpper(strings.TrimSpace(market))}
	if markets[0] == "" || markets[0] == "ALL" {
		markets = []string{"US", "HK", "CN"}
	}
	if tradeDate == "" {
		tradeDate = time.Now().Format("2006-01-02")
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	results := map[string]interface{}{}
	for _, m := range markets {
		if m != "US" && m != "HK" && m != "CN" {
			continue
		}
		data := smartMarketData{}
		insiders := map[string]insiderAggregate{}
		if m == "US" {
			var err error
			insiders, err = readInsiderAggregates(ctx, s.db, tradeDate)
			if err != nil {
				if isMissingTable(err) {
					results[m] = map[string]interface{}{"skipped": true, "reason": "sentiment_news missing"}
					continue
				}
				return nil, fmt.Errorf("smart money US insider read failed: %w", err)
			}
		} else {
			if endpoint == nil {
				return nil, fmt.Errorf("smart money %s endpoint not configured", m)
			}
			var err error
			data, err = fetchSmartMarketDataForMarket(ctx, client, m, endpoint(m))
			if err != nil {
				// D4-05: 上游失败或解析为 0 条时严禁降级写 0 值或 +8 伪看多分污染历史。
				return nil, fmt.Errorf("smart money %s upstream failed: %w", m, err)
			}
			if data.ParsedRows <= 0 {
				return nil, fmt.Errorf("smart money %s parsed 0 records", m)
			}
		}
		marketInsider := aggregateInsiders(insiders)
		score := smartMoneyScore(m, marketInsider, data)
		if s.db == nil {
			results[m] = map[string]interface{}{"score": score, "parsedRows": data.ParsedRows, "skipped": true}
			continue
		}
		symbols := []string{"MARKET"}
		for _, sym := range marketInsider.Symbols {
			symbols = appendUnique(symbols, sym)
		}
		extraSyms := make([]string, 0, len(data.SymbolData))
		for sym := range data.SymbolData {
			extraSyms = append(extraSyms, sym)
		}
		sort.Strings(extraSyms)
		for _, sym := range extraSyms {
			symbols = appendUnique(symbols, sym)
		}
		for _, symbol := range symbols {
			ins := insiders[symbol]
			rowData := data
			if symbol != "MARKET" {
				if symbolData, ok := data.SymbolData[symbol]; ok {
					rowData = symbolData
				} else {
					rowData = smartMarketData{}
				}
			}
			if symbol == "MARKET" {
				ins = marketInsider
			}
			rowScore := smartMoneyScore(m, ins, rowData)
			detail, _ := json.Marshal(map[string]interface{}{
				"insider_sell_usd_30d": ins.SellAmount,
				"southbound_change":    rowData.SouthboundChange,
				"short_ratio":          rowData.ShortRatio,
				"has_short_ratio":      rowData.HasShortRatio,
				"institution_net":      rowData.InstitutionNet,
				"margin_change_5d":     rowData.MarginChange5D,
			})
			_, e := s.db.ExecContext(ctx,
				"INSERT INTO market_smart_money_daily (market, symbol, trade_date, insider_buy_count_30d, insider_buy_usd_30d, insider_sell_count_30d, southbound_chg_5d, short_sell_ratio, lhb_inst_net_buy, margin_balance_chg_5d, smart_money_score, detail_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE insider_buy_count_30d=VALUES(insider_buy_count_30d), insider_buy_usd_30d=VALUES(insider_buy_usd_30d), insider_sell_count_30d=VALUES(insider_sell_count_30d), southbound_chg_5d=VALUES(southbound_chg_5d), short_sell_ratio=VALUES(short_sell_ratio), lhb_inst_net_buy=VALUES(lhb_inst_net_buy), margin_balance_chg_5d=VALUES(margin_balance_chg_5d), smart_money_score=VALUES(smart_money_score), detail_json=VALUES(detail_json)",
				m, symbol, tradeDate, ins.BuyCount, ins.BuyAmount, ins.SellCount, rowData.SouthboundChange, rowData.ShortRatio, rowData.InstitutionNet, rowData.MarginChange5D, rowScore, string(detail),
			)
			if e != nil {
				if isMissingTable(e) {
					return map[string]interface{}{"skipped": true}, nil
				}
				return nil, e
			}
		}
		results[m] = map[string]interface{}{
			"score":                 score,
			"parsedRows":            data.ParsedRows,
			"insider_buy_count_30d": marketInsider.BuyCount,
			"insider_sell_count_30d": marketInsider.SellCount,
			"symbols":               symbols,
		}
	}
	return map[string]interface{}{"markets": results}, nil
}

func readInsiderAggregates(ctx context.Context, db *sql.DB, date string) (map[string]insiderAggregate, error) {
	out := make(map[string]insiderAggregate)
	if db == nil {
		return out, nil
	}
	rows, e := db.QueryContext(ctx, "SELECT title, content, pub_time FROM sentiment_news WHERE source='sec_edgar' AND pub_time >= DATE_SUB(?, INTERVAL 35 DAY) AND pub_time < DATE_ADD(?, INTERVAL 1 DAY)", date, date)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	cut := mustDate(date).AddDate(0, 0, -30)
	for rows.Next() {
		var title, content sql.NullString
		var pub sql.NullTime
		if rows.Scan(&title, &content, &pub) != nil {
			continue
		}
		if !pub.Valid || (!title.Valid && !content.Valid) || pub.Time.Before(cut) {
			continue
		}
		text := nullableNewsText(title, content)
		symbols := form4Symbol.FindAllStringSubmatch(text, -1)
		for _, m := range form4Marker.FindAllStringSubmatch(text, -1) {
			amount := parseTaggedNumber(m[2], "usd")
			if amount == 0 {
				amount = parseTaggedNumber(m[2], "shares")
			}
			for _, symbol := range symbols {
				key := strings.ToUpper(symbol[1])
				ins := out[key]
				ins.Symbols = appendUnique(ins.Symbols, key)
				ins = addForm4Transaction(ins, m[1], amount)
				out[key] = ins
			}
		}
	}
	return out, rows.Err()
}

func nullableNewsText(title, content sql.NullString) string {
	return title.String + " " + content.String
}

func addForm4Transaction(ins insiderAggregate, side string, amount float64) insiderAggregate {
	if strings.ToUpper(side) == "P" {
		ins.BuyCount++
		ins.BuyAmount += amount
	} else {
		ins.SellCount++
		ins.SellAmount += amount
	}
	return ins
}

func aggregateInsiders(bySymbol map[string]insiderAggregate) insiderAggregate {
	var total insiderAggregate
	syms := make([]string, 0, len(bySymbol))
	for sym := range bySymbol {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	for _, symbol := range syms {
		value := bySymbol[symbol]
		total.BuyCount += value.BuyCount
		total.SellCount += value.SellCount
		total.BuyAmount += value.BuyAmount
		total.SellAmount += value.SellAmount
		total.Symbols = append(total.Symbols, symbol)
	}
	return total
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}

func mustDate(v string) time.Time {
	d, e := time.Parse("2006-01-02", v)
	if e != nil {
		return time.Now()
	}
	return d
}

func parseTaggedNumber(t, tag string) float64 {
	r := regexp.MustCompile(`(?i)(?:^|\s)` + regexp.QuoteMeta(tag) + `=([0-9]+(?:\.[0-9]+)?)`)
	m := r.FindStringSubmatch(t)
	if len(m) != 2 {
		return 0
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	return v
}

func smartMoneyScore(m string, i insiderAggregate, d smartMarketData) int {
	score := 0
	switch strings.ToUpper(m) {
	case "US":
		if i.BuyCount >= 2 {
			score += 20 + minInt(i.BuyCount-2, 3)*5
		}
		score -= minInt(i.SellCount, 5) * 4
	case "HK":
		score += clampFloat(d.SouthboundChange/1e8, -20, 20)
		// Only apply short-selling ratio contribution when upstream actually supplies it;
		// missing short_ratio=0 must NEVER fabricate a +8 bullish score.
		if d.HasShortRatio {
			score += clampFloat((0.08-d.ShortRatio)*100, -15, 15)
		}
	case "CN":
		score += clampFloat(d.InstitutionNet/1e8, -25, 25) + clampFloat(d.MarginChange5D/1e9, -15, 15)
	}
	return int(math.Max(-50, math.Min(50, float64(score))))
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clampFloat(v, lo, hi float64) int { return int(math.Max(lo, math.Min(hi, v))) }

func fetchSmartMarketData(ctx context.Context, c *http.Client, url string) (smartMarketData, error) {
	return fetchSmartMarketDataForMarket(ctx, c, "", url)
}

func fetchSmartMarketDataForMarket(ctx context.Context, c *http.Client, market, rawURL string) (smartMarketData, error) {
	var d smartMarketData
	if strings.TrimSpace(rawURL) == "" {
		return d, fmt.Errorf("empty endpoint")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if e != nil {
		return d, e
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; SFP-MarketWorker/1.0)")
	resp, e := c.Do(req)
	if e != nil {
		return d, e
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return d, fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if e != nil {
		return d, e
	}
	return decodeSmartMarketDataForMarket(market, b)
}

func decodeSmartMarketData(body []byte) (smartMarketData, error) {
	return decodeSmartMarketDataForMarket("", body)
}

func decodeSmartMarketDataForMarket(market string, body []byte) (smartMarketData, error) {
	var root map[string]interface{}
	if err := json.Unmarshal(body, &root); err != nil {
		return smartMarketData{}, err
	}
	if root == nil {
		return smartMarketData{}, fmt.Errorf("empty json root")
	}
	if okVal, exists := root["success"]; exists {
		if okBool, isBool := okVal.(bool); isBool && !okBool {
			msg := strings.TrimSpace(fmt.Sprint(root["message"]))
			return smartMarketData{}, fmt.Errorf("eastmoney error: %s", msg)
		}
	}

	rawRows := extractSmartRows(root)
	if len(rawRows) == 0 {
		// Flat market-level object (no result.data / data array)
		rowVals := extractNumericFields(root)
		d, matched := smartDataFromValuesForMarket(market, rowVals)
		if !matched {
			return smartMarketData{}, fmt.Errorf("no smart money rows parsed")
		}
		d.ParsedRows = 1
		d.SymbolData = map[string]smartMarketData{}
		return d, nil
	}

	// Keep only the latest date present in the page so multi-day pages don't cross-sum dates.
	latestDate := ""
	for _, r := range rawRows {
		if dt := extractRowDate(r); dt != "" && dt > latestDate {
			latestDate = dt
		}
	}

	type symbolAcc struct {
		southbound float64
		instNet    float64
		margin5d   float64
		shortSum   float64
		shortCount int
	}
	bySym := map[string]*symbolAcc{}
	var marketAcc symbolAcc
	parsedRows := 0

	for _, r := range rawRows {
		if latestDate != "" {
			if dt := extractRowDate(r); dt != "" && dt != latestDate {
				continue
			}
		}
		vals := extractNumericFields(r)
		item, matched := smartDataFromValuesForMarket(market, vals)
		if !matched {
			continue
		}
		parsedRows++
		marketAcc.southbound += item.SouthboundChange
		marketAcc.instNet += item.InstitutionNet
		marketAcc.margin5d += item.MarginChange5D
		if item.HasShortRatio {
			marketAcc.shortSum += item.ShortRatio
			marketAcc.shortCount++
		}
		if sym := extractRowSymbol(market, r); sym != "" {
			acc := bySym[sym]
			if acc == nil {
				acc = &symbolAcc{}
				bySym[sym] = acc
			}
			acc.southbound += item.SouthboundChange
			acc.instNet += item.InstitutionNet
			acc.margin5d += item.MarginChange5D
			if item.HasShortRatio {
				acc.shortSum += item.ShortRatio
				acc.shortCount++
			}
		}
	}
	if parsedRows == 0 {
		return smartMarketData{}, fmt.Errorf("no valid smart money records parsed")
	}

	symbolData := make(map[string]smartMarketData, len(bySym))
	for sym, acc := range bySym {
		sd := smartMarketData{
			SouthboundChange: acc.southbound,
			InstitutionNet:   acc.instNet,
			MarginChange5D:   acc.margin5d,
		}
		if acc.shortCount > 0 {
			sd.ShortRatio = acc.shortSum / float64(acc.shortCount)
			sd.HasShortRatio = true
		}
		symbolData[sym] = sd
	}

	agg := smartMarketData{
		SouthboundChange: marketAcc.southbound,
		InstitutionNet:   marketAcc.instNet,
		MarginChange5D:   marketAcc.margin5d,
		ParsedRows:       parsedRows,
		SymbolData:       symbolData,
	}
	if marketAcc.shortCount > 0 {
		agg.ShortRatio = marketAcc.shortSum / float64(marketAcc.shortCount)
		agg.HasShortRatio = true
	}
	return agg, nil
}

func extractSmartRows(root map[string]interface{}) []map[string]interface{} {
	toMaps := func(v interface{}) []map[string]interface{} {
		list, ok := v.([]interface{})
		if !ok {
			return nil
		}
		out := make([]map[string]interface{}, 0, len(list))
		for _, item := range list {
			if m, ok := item.(map[string]interface{}); ok {
				out = append(out, m)
			}
		}
		return out
	}
	if res, ok := root["result"].(map[string]interface{}); ok {
		if rows := toMaps(res["data"]); rows != nil {
			return rows
		}
	}
	if rows := toMaps(root["data"]); rows != nil {
		return rows
	}
	return nil
}

func extractNumericFields(row map[string]interface{}) map[string]float64 {
	vals := make(map[string]float64, len(row))
	for k, v := range row {
		if num, ok := jsonNumber(v); ok {
			vals[strings.ToLower(k)] = num
		}
	}
	return vals
}

func extractRowDate(row map[string]interface{}) string {
	for _, key := range []string{"TRADE_DATE", "HOLD_DATE", "trade_date", "hold_date", "date"} {
		if raw, ok := row[key]; ok && raw != nil {
			s := strings.TrimSpace(fmt.Sprint(raw))
			if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
				return s[:10]
			}
		}
	}
	return ""
}

func extractRowSymbol(market string, row map[string]interface{}) string {
	for _, key := range []string{"SECUCODE", "DERIVE_SECURITY_CODE", "secucode", "derive_security_code", "symbol", "SYMBOL", "SECURITY_CODE", "security_code", "stock_code", "STOCK_CODE", "code", "CODE"} {
		if raw, ok := row[key]; ok {
			if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
				s = strings.ToUpper(strings.TrimSpace(s))
				if market != "" {
					if norm := symnorm.Normalize(s, market); norm != "" {
						return norm
					}
				}
				return s
			}
		}
	}
	return ""
}

func smartDataFromValuesForMarket(market string, values map[string]float64) (smartMarketData, bool) {
	lookup := func(keys ...string) (float64, bool) {
		for _, key := range keys {
			if value, ok := values[key]; ok {
				return value, true
			}
		}
		return 0, false
	}
	var d smartMarketData
	matched := false
	mkt := strings.ToUpper(strings.TrimSpace(market))

	switch mkt {
	case "HK":
		if v, ok := lookup("southbound_change", "hold_market_capfive", "hold_market_capone", "hold_shares_change", "holdings_change", "net_buy_amt", "net_deal_amt"); ok {
			d.SouthboundChange = v
			matched = true
		}
		if v, ok := lookup("short_ratio", "short_sell_ratio", "short_volume_ratio"); ok {
			d.ShortRatio = v
			d.HasShortRatio = true
			matched = true
		}
	case "CN":
		if v, ok := lookup("institution_net", "net_buy_amt", "org_net_buy", "institution_net_buy", "jg_net_buy", "net"); ok {
			d.InstitutionNet = v
			matched = true
		}
		if v, ok := lookup("margin_change_5d", "rzye_change_5d", "margin_balance_change_5d"); ok {
			d.MarginChange5D = v
			matched = true
		}
	default:
		if v, ok := lookup("southbound_change", "hold_market_capfive", "hold_market_capone", "hold_shares_change", "holdings_change", "net_buy_amt"); ok {
			d.SouthboundChange = v
			matched = true
		}
		if v, ok := lookup("short_ratio", "short_sell_ratio", "short_volume_ratio"); ok {
			d.ShortRatio = v
			d.HasShortRatio = true
			matched = true
		}
		if v, ok := lookup("institution_net", "org_net_buy", "institution_net_buy", "jg_net_buy"); ok {
			d.InstitutionNet = v
			matched = true
		}
		if v, ok := lookup("margin_change_5d", "rzye_change_5d", "margin_balance_change_5d"); ok {
			d.MarginChange5D = v
			matched = true
		}
	}
	return d, matched
}

func jsonNumber(value interface{}) (float64, bool) {
	switch number := value.(type) {
	case float64:
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return 0, false
		}
		return number, true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}
