package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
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
	InstitutionNet   float64                    `json:"institution_net"`
	MarginChange5D   float64                    `json:"margin_change_5d"`
	SymbolData       map[string]smartMarketData `json:"-"`
}

func (s *Service) SyncSmartMoney(ctx context.Context, market, tradeDate string) (map[string]interface{}, error) {
	return s.syncSmartMoneyWithClient(ctx, market, tradeDate, &http.Client{Timeout: 8 * time.Second}, smartMoneyEndpoint)
}
func smartMoneyEndpoint(m string) string {
	if m == "HK" {
		return "https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=RPT_MUTUAL_HOLDSTOCKNORTHSTA&columns=ALL&pageNumber=1&pageSize=100"
	}
	if m == "CN" {
		return "https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=RPT_ORGANIZATION_TRADE_DETAILS"
	}
	return ""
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
		client = &http.Client{Timeout: 8 * time.Second}
	}
	results := map[string]interface{}{}
	for _, m := range markets {
		if m != "US" && m != "HK" && m != "CN" {
			continue
		}
		data := smartMarketData{}
		insiders := map[string]insiderAggregate{}
		if m == "US" {
			insiders, _ = readInsiderAggregates(ctx, s.db, tradeDate)
		} else if endpoint != nil {
			var e error
			data, e = fetchSmartMarketData(ctx, client, endpoint(m))
			if e != nil {
				slog.Warn("smart money upstream unavailable; using neutral inputs", "market", m, "err", e)
			}
		}
		marketInsider := aggregateInsiders(insiders)
		score := smartMoneyScore(m, marketInsider, data)
		if s.db == nil {
			results[m] = map[string]interface{}{"score": score, "skipped": true}
			continue
		}
		symbols := append([]string{"MARKET"}, marketInsider.Symbols...)
		for symbol := range data.SymbolData {
			symbols = appendUnique(symbols, symbol)
		}
		for _, symbol := range symbols {
			ins := insiders[symbol]
			rowData := data
			if symbol != "MARKET" {
				if symbolData, ok := data.SymbolData[symbol]; ok {
					rowData = symbolData
				}
			}
			if symbol == "MARKET" {
				ins = marketInsider
			}
			rowScore := smartMoneyScore(m, ins, rowData)
			detail, _ := json.Marshal(map[string]interface{}{"insider_sell_usd_30d": ins.SellAmount, "southbound_change": rowData.SouthboundChange, "short_ratio": rowData.ShortRatio, "institution_net": rowData.InstitutionNet, "margin_change_5d": rowData.MarginChange5D})
			_, e := s.db.ExecContext(ctx, "INSERT INTO market_smart_money_daily (market, symbol, trade_date, insider_buy_count_30d, insider_buy_usd_30d, insider_sell_count_30d, southbound_chg_5d, short_sell_ratio, lhb_inst_net_buy, margin_balance_chg_5d, smart_money_score, detail_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON DUPLICATE KEY UPDATE insider_buy_count_30d=VALUES(insider_buy_count_30d), insider_buy_usd_30d=VALUES(insider_buy_usd_30d), insider_sell_count_30d=VALUES(insider_sell_count_30d), southbound_chg_5d=VALUES(southbound_chg_5d), short_sell_ratio=VALUES(short_sell_ratio), lhb_inst_net_buy=VALUES(lhb_inst_net_buy), margin_balance_chg_5d=VALUES(margin_balance_chg_5d), smart_money_score=VALUES(smart_money_score), detail_json=VALUES(detail_json)", m, symbol, tradeDate, ins.BuyCount, ins.BuyAmount, ins.SellCount, rowData.SouthboundChange, rowData.ShortRatio, rowData.InstitutionNet, rowData.MarginChange5D, rowScore, string(detail))
			if e != nil {
				if isMissingTable(e) {
					return map[string]interface{}{"skipped": true}, nil
				}
				return nil, e
			}
		}
		results[m] = map[string]interface{}{"score": score, "insider_buy_count_30d": marketInsider.BuyCount, "insider_sell_count_30d": marketInsider.SellCount, "symbols": marketInsider.Symbols}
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
	for symbol, value := range bySymbol {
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
	switch m {
	case "US":
		if i.BuyCount >= 2 {
			score += 20 + minInt(i.BuyCount-2, 3)*5
		}
		score -= minInt(i.SellCount, 5) * 4
	case "HK":
		score += clampFloat(d.SouthboundChange/1e8, -20, 20) + clampFloat((.08-d.ShortRatio)*100, -15, 15)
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
	var d smartMarketData
	if strings.TrimSpace(url) == "" {
		return d, fmt.Errorf("empty endpoint")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if e != nil {
		return d, e
	}
	req.Header.Set("Accept", "application/json")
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
	return decodeSmartMarketData(b)
}

func decodeSmartMarketData(body []byte) (smartMarketData, error) {
	var root interface{}
	if err := json.Unmarshal(body, &root); err != nil {
		return smartMarketData{}, err
	}
	values := make(map[string]float64)
	symbolData := make(map[string]smartMarketData)
	var walk func(interface{})
	walk = func(value interface{}) {
		switch node := value.(type) {
		case map[string]interface{}:
			row := make(map[string]float64)
			for key, child := range node {
				if number, ok := jsonNumber(child); ok {
					row[strings.ToLower(key)] = number
					values[strings.ToLower(key)] = number
				}
				walk(child)
			}
			for key, child := range node {
				if strings.EqualFold(key, "symbol") || strings.EqualFold(key, "security_code") || strings.EqualFold(key, "stock_code") || strings.EqualFold(key, "code") {
					value, ok := child.(string)
					if !ok || value == "" {
						continue
					}
					symbolData[strings.ToUpper(value)] = smartDataFromValues(row)
					break
				}
			}
		case []interface{}:
			for _, child := range node {
				walk(child)
			}
		}
	}
	walk(root)
	data := smartDataFromValues(values)
	data.SymbolData = symbolData
	return data, nil
}

func smartDataFromValues(values map[string]float64) smartMarketData {
	lookup := func(keys ...string) float64 {
		for _, key := range keys {
			if value, ok := values[key]; ok {
				return value
			}
		}
		return 0
	}
	return smartMarketData{
		SouthboundChange: lookup("southbound_change", "hold_shares_change", "holdings_change", "net_buy_amt"),
		ShortRatio:       lookup("short_ratio", "short_sell_ratio", "short_volume_ratio"),
		InstitutionNet:   lookup("institution_net", "org_net_buy", "institution_net_buy", "jg_net_buy"),
		MarginChange5D:   lookup("margin_change_5d", "rzye_change_5d", "margin_balance_change_5d"),
	}
}

func jsonNumber(value interface{}) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}
