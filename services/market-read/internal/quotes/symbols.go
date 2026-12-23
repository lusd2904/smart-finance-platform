package quotes

import (
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
)

const MaxLiveSymbols = 80

var markets = map[string]bool{"US": true, "HK": true, "CN": true}

type Pair struct {
	Symbol string
	Market string
}

func (p Pair) Key() string { return p.Symbol + "|" + p.Market }

func NormalizeSymbolMarket(symbol, market string) (Pair, bool) {
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	if raw == "" {
		return Pair{}, false
	}
	normSym, normMkt := symnorm.NormalizeWithMarket(raw, market)
	if normSym == "" {
		return Pair{}, false
	}
	if !markets[normMkt] {
		normMkt = "US"
		normSym = strings.TrimSuffix(raw, ".US")
	}
	switch normMkt {
	case "CN":
		// D4-08: CN 严禁剥离 .SH/.SZ/.BJ 后缀，防止 000001.SH（上证指数）退化为 000001（平安银行）。
		return Pair{Symbol: normSym, Market: "CN"}, true
	case "HK":
		// 保持前端行情推送约定：HK 订阅代码不带 .HK 后缀且保留零填充宽度（如 00700）。
		hkSym := strings.TrimSuffix(raw, ".HK")
		if hkSym == "" {
			return Pair{}, false
		}
		return Pair{Symbol: hkSym, Market: "HK"}, true
	default:
		if normSym == "" {
			return Pair{}, false
		}
		return Pair{Symbol: normSym, Market: "US"}, true
	}
}

func ParseSubscribeSymbols(raw interface{}) []Pair {
	items, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	pairs := make([]Pair, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		symbol := ""
		market := ""
		switch v := item.(type) {
		case string:
			text := strings.TrimSpace(v)
			if i := strings.Index(text, ":"); i >= 0 {
				symbol, market = text[:i], text[i+1:]
			} else {
				symbol = text
			}
		case map[string]interface{}:
			symbol = stringify(v["symbol"])
			market = stringify(v["market"])
		default:
			continue
		}
		pair, ok := NormalizeSymbolMarket(symbol, market)
		if !ok || seen[pair.Key()] {
			continue
		}
		seen[pair.Key()] = true
		pairs = append(pairs, pair)
		if len(pairs) >= MaxLiveSymbols {
			break
		}
	}
	return pairs
}

func ParseSymbolsQuery(raw string) []Pair {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	items := make([]interface{}, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			items = append(items, part)
		}
	}
	return ParseSubscribeSymbols(items)
}

func stringify(v interface{}) string {
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}
