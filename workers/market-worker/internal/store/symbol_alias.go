package store

import (
	"strings"
	"unicode"
)

func priceSymbolAliases(symbol, market string) []string {
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	if raw == "" {
		return nil
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	base := raw
	if i := strings.LastIndex(raw, "."); i >= 0 {
		suffix := raw[i+1:]
		switch suffix {
		case "US", "HK", "SH", "SZ", "SS", "BJ":
			base = raw[:i]
			if mkt == "" {
				switch suffix {
				case "US":
					mkt = "US"
				case "HK":
					mkt = "HK"
				default:
					mkt = "CN"
				}
			}
		}
	}
	aliases := []string{raw, base}
	switch mkt {
	case "HK":
		aliases = append(aliases, base+".HK")
		if digits := digitsOnly(base); digits != "" && len(digits) == len(base) {
			stripped := strings.TrimLeft(digits, "0")
			if stripped == "" {
				stripped = "0"
			}
			aliases = append(aliases, digits, stripped, padLeft(stripped, 4), padLeft(stripped, 5), padLeft(stripped, 4)+".HK", padLeft(stripped, 5)+".HK")
		}
	case "CN":
		aliases = append(aliases, base+".SH", base+".SZ", base+".BJ", base+".SS")
	case "US":
		aliases = append(aliases, base+".US")
		if strings.ContainsAny(base, ".-") {
			dot := strings.ReplaceAll(base, "-", ".")
			hyphen := strings.ReplaceAll(base, ".", "-")
			aliases = append(aliases, dot, hyphen, dot+".US", hyphen+".US")
		}
	}
	out := make([]string, 0, len(aliases))
	seen := map[string]struct{}{}
	for _, item := range aliases {
		key := strings.ToUpper(strings.TrimSpace(item))
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	return out
}

func mapClosesByAlias(requested []string, found map[string]float64, market string) map[string]float64 {
	out := map[string]float64{}
	for _, symbol := range requested {
		key := strings.ToUpper(strings.TrimSpace(symbol))
		if key == "" {
			continue
		}
		if _, done := out[key]; done {
			continue
		}
		for _, alias := range priceSymbolAliases(key, market) {
			if close := found[alias]; close > 0 {
				out[key] = close
				break
			}
		}
	}
	return out
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func padLeft(s string, n int) string {
	if len(s) >= n {
		return s
	}
	return strings.Repeat("0", n-len(s)) + s
}
