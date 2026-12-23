package tradeexec

import (
	"fmt"
	"strings"
)

// NormalizeMarket maps market/exchange aliases (e.g. SH/SZ/BJ/A -> CN) into canonical US/HK/CN.
func NormalizeMarket(market string) string {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	switch mkt {
	case "":
		return ""
	case "US":
		return "US"
	case "HK":
		return "HK"
	case "CN", "SH", "SZ", "BJ", "A":
		return "CN"
	default:
		return mkt
	}
}

// ExplicitSymbolMarket extracts the explicit market suffix (.US/.HK/.SH/.SZ/.BJ)
// when present. Symbols without a recognized market suffix (including share classes
// like BRK.B) return ok=false.
func ExplicitSymbolMarket(raw string) (code, market string, ok bool) {
	text := strings.ToUpper(strings.TrimSpace(raw))
	if i := strings.LastIndex(text, "."); i > 0 {
		suffix := text[i+1:]
		switch suffix {
		case "US", "HK":
			return text[:i], suffix, true
		case "SH", "SZ", "BJ":
			return text[:i], "CN", true
		}
	}
	return text, "", false
}

// ValidateSymbolMarketConflict returns a non-empty rejection reason when symbol
// carries an explicit market suffix that conflicts with a non-empty market argument.
func ValidateSymbolMarketConflict(symbol, market string) string {
	text := strings.ToUpper(strings.TrimSpace(symbol))
	_, explicitMkt, hasExplicit := ExplicitSymbolMarket(text)
	if !hasExplicit {
		return ""
	}
	rawMkt := strings.ToUpper(strings.TrimSpace(market))
	if rawMkt == "" {
		return ""
	}
	normMkt := NormalizeMarket(rawMkt)
	if normMkt != explicitMkt {
		return fmt.Sprintf("标的代码 %s 显式市场(%s)与传入市场(%s)冲突，已拒绝委托", strings.TrimSpace(symbol), explicitMkt, rawMkt)
	}
	if explicitMkt == "CN" && (rawMkt == "SH" || rawMkt == "SZ" || rawMkt == "BJ") {
		if i := strings.LastIndex(text, "."); i > 0 && text[i+1:] != rawMkt {
			return fmt.Sprintf("标的代码 %s 交易所后缀(.%s)与传入市场(%s)冲突，已拒绝委托", strings.TrimSpace(symbol), text[i+1:], rawMkt)
		}
	}
	return ""
}

// CanonicalMarketSymbol builds a market-scoped deduplication key such as
// "AAPL.US", "700.HK" (HK leading zeros stripped), or "600519.CN".
func CanonicalMarketSymbol(symbol, market string) string {
	code, mkt := ParseSymbolMarket(symbol, market)
	if code == "" {
		return ""
	}
	mkt = NormalizeMarket(mkt)
	if mkt == "" {
		mkt = "US"
	}
	if mkt == "HK" && isDigits(code) {
		stripped := strings.TrimLeft(code, "0")
		if stripped == "" {
			stripped = "0"
		}
		code = stripped
	}
	return code + "." + mkt
}

// ParseSymbolMarket splits AAPL.US / 00700.HK / 600519.SH / 430047.BJ into (code, market).
// SH/SZ/BJ suffixes map to CN. Bare codes keep defaultMarket (US if empty).
func ParseSymbolMarket(raw, defaultMarket string) (code, market string) {
	if c, m, ok := ExplicitSymbolMarket(raw); ok {
		return c, m
	}
	text := strings.ToUpper(strings.TrimSpace(raw))
	if defaultMarket == "" {
		defaultMarket = "US"
	}
	defaultMarket = strings.ToUpper(strings.TrimSpace(defaultMarket))
	return text, defaultMarket
}

// ToLongbridgeSymbol mirrors Python LongbridgeService.to_longbridge_symbol.
func ToLongbridgeSymbol(symbol, market string) string {
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if raw == "" {
		return raw
	}
	if strings.Contains(raw, ".") || strings.HasPrefix(raw, "^") {
		return raw
	}
	if mkt == "" {
		mkt = "US"
	}
	suffix := mkt
	switch mkt {
	case "US":
		suffix = "US"
	case "HK":
		suffix = "HK"
	case "CN":
		suffix = "SH"
		if isDigits(raw) && !strings.HasPrefix(raw, "6") {
			suffix = "SZ"
		}
	}
	return raw + "." + suffix
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// SymbolMatchKeys normalizes AAPL.US / 00700.HK / 700 into overlapping keys.
func SymbolMatchKeys(symbol string) map[string]struct{} {
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	out := map[string]struct{}{}
	if raw == "" {
		return out
	}
	add := func(k string) {
		if k != "" {
			out[k] = struct{}{}
		}
	}
	add(raw)
	if i := strings.LastIndex(raw, "."); i > 0 {
		code, suffix := raw[:i], raw[i+1:]
		add(code)
		if isDigits(code) {
			stripped := strings.TrimLeft(code, "0")
			if stripped == "" {
				stripped = "0"
			}
			add(stripped)
			add(stripped + "." + suffix)
		}
	} else if isDigits(raw) {
		stripped := strings.TrimLeft(raw, "0")
		if stripped == "" {
			stripped = "0"
		}
		add(stripped)
	}
	return out
}

func keysIntersect(a, b map[string]struct{}) bool {
	for k := range a {
		if _, ok := b[k]; ok {
			return true
		}
	}
	return false
}

// MatchPosition finds a Longbridge position row for symbol/market.
// When a target market is known (from market arg or explicit symbol suffix) and
// a position carries an explicit market suffix, markets MUST match to prevent
// cross-market bare-code collisions (e.g. 00700.HK vs 700.US or 00001.HK vs 000001.SZ).
func MatchPosition(positions []Position, symbol, market string) *Position {
	if ValidateSymbolMarketConflict(symbol, market) != "" {
		return nil
	}
	_, symMkt, hasSymMkt := ExplicitSymbolMarket(symbol)
	inMkt := NormalizeMarket(market)
	targetMkt := inMkt
	if hasSymMkt {
		targetMkt = symMkt
	}

	keys := SymbolMatchKeys(symbol)
	if targetMkt != "" {
		lb := ToLongbridgeSymbol(symbol, targetMkt)
		for k := range SymbolMatchKeys(lb) {
			keys[k] = struct{}{}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	for i := range positions {
		if targetMkt != "" {
			if _, posMkt, hasPosMkt := ExplicitSymbolMarket(positions[i].Symbol); hasPosMkt && posMkt != targetMkt {
				continue
			}
		}
		if keysIntersect(keys, SymbolMatchKeys(positions[i].Symbol)) {
			p := positions[i]
			return &p
		}
	}
	return nil
}

func IsCNMarket(market, symbol string) bool {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "CN" || mkt == "SH" || mkt == "SZ" || mkt == "BJ" || mkt == "A" {
		return true
	}
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	return strings.HasSuffix(raw, ".SH") || strings.HasSuffix(raw, ".SZ") || strings.HasSuffix(raw, ".BJ")
}

func IsAutoTradeMarket(market, symbol string) bool {
	if IsCNMarket(market, symbol) {
		return false
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "CN" || mkt == "SH" || mkt == "SZ" || mkt == "BJ" || mkt == "A" {
		return false
	}
	return mkt == "US" || mkt == "HK" || mkt == ""
}

func IsUSListed(lbSymbol, market string) bool {
	raw := strings.ToUpper(strings.TrimSpace(lbSymbol))
	if strings.HasSuffix(raw, ".HK") || strings.HasSuffix(raw, ".SH") || strings.HasSuffix(raw, ".SZ") || strings.HasSuffix(raw, ".BJ") || strings.HasSuffix(raw, ".CN") {
		return false
	}
	if strings.HasSuffix(raw, ".US") {
		return true
	}
	return strings.ToUpper(strings.TrimSpace(market)) == "US"
}
