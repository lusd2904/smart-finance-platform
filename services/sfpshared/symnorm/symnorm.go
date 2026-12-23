// Package symnorm provides unified symbol normalization and alias expansion
// across US, HK, and CN (SH/SZ/BJ) markets so services and workers share one
// unambiguous canonical representation without cross-exchange collisions.
package symnorm

import "strings"

// NormalizeMarket maps market/exchange aliases (e.g. SH/SZ/SS/BJ/A -> CN)
// into canonical US, HK, or CN market codes.
func NormalizeMarket(market string) string {
	mkt := strings.ToUpper(strings.TrimSpace(market))
	switch mkt {
	case "":
		return ""
	case "US":
		return "US"
	case "HK":
		return "HK"
	case "CN", "SH", "SZ", "SS", "BJ", "A":
		return "CN"
	default:
		return mkt
	}
}

// Normalize returns the canonical symbol string for (symbol, market):
//   - US: bare uppercase ticker with any trailing ".US" removed (preserves share
//     classes like "BRK.B" and index symbols like "^GSPC").
//   - HK: 4-digit zero-padded code + ".HK" (e.g. "700" -> "0700.HK",
//     "00700.HK" -> "0700.HK", "09988.HK" -> "9988.HK"; 5-digit non-zero codes
//     such as "80700.HK" keep all significant digits).
//   - CN: strictly preserves explicit ".SH"/".SZ"/".BJ" exchange suffixes (and
//     normalizes Yahoo ".SS" -> ".SH") so indices such as "000001.SH" (SSE
//     Composite) are never stripped or confused with "000001.SZ" (Ping An Bank).
//     When no exchange suffix is present on a 6-digit CN code, exchange is safely
//     inferred by code range: 6/688/689 -> ".SH", 0/3 -> ".SZ" (bare "000001"
//     follows the A-share stock convention ".SZ"; Shanghai indices must specify
//     ".SH" or market "SH"), 4/8/920 -> ".BJ".
func Normalize(symbol, market string) string {
	norm, _ := NormalizeWithMarket(symbol, market)
	return norm
}

// NormalizeWithMarket returns both the canonical symbol and canonical market ("US", "HK", "CN").
func NormalizeWithMarket(symbol, market string) (normSymbol string, normMarket string) {
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	if raw == "" {
		return "", ""
	}
	rawMkt := strings.ToUpper(strings.TrimSpace(market))

	base := raw
	mkt := ""
	cnExch := ""

	// 1. Parse explicit market/exchange suffix on symbol (explicit suffix wins).
	switch {
	case strings.HasSuffix(raw, ".US"):
		base = raw[:len(raw)-3]
		mkt = "US"
	case strings.HasSuffix(raw, ".HK"):
		base = raw[:len(raw)-3]
		mkt = "HK"
	case strings.HasSuffix(raw, ".SH"), strings.HasSuffix(raw, ".SS"):
		base = raw[:len(raw)-3]
		mkt = "CN"
		cnExch = ".SH"
	case strings.HasSuffix(raw, ".SZ"):
		base = raw[:len(raw)-3]
		mkt = "CN"
		cnExch = ".SZ"
	case strings.HasSuffix(raw, ".BJ"):
		base = raw[:len(raw)-3]
		mkt = "CN"
		cnExch = ".BJ"
	case strings.HasSuffix(raw, ".CN"):
		base = raw[:len(raw)-3]
		mkt = "CN"
	}

	// 2. Support Tencent/Sina CN prefix format (e.g. SH000001, SZ000001, BJ920001)
	//    when no explicit suffix is present and market is empty or CN.
	if mkt == "" && (rawMkt == "" || NormalizeMarket(rawMkt) == "CN") && len(raw) == 8 && isDigits(raw[2:]) {
		switch raw[:2] {
		case "SH":
			base = raw[2:]
			mkt = "CN"
			cnExch = ".SH"
		case "SZ":
			base = raw[2:]
			mkt = "CN"
			cnExch = ".SZ"
		case "BJ":
			base = raw[2:]
			mkt = "CN"
			cnExch = ".BJ"
		}
	}

	// 3. Fall back to caller-supplied market (defaulting to US when omitted).
	if mkt == "" {
		switch rawMkt {
		case "SH", "SS":
			mkt = "CN"
			cnExch = ".SH"
		case "SZ":
			mkt = "CN"
			cnExch = ".SZ"
		case "BJ":
			mkt = "CN"
			cnExch = ".BJ"
		case "":
			mkt = "US"
		default:
			mkt = NormalizeMarket(rawMkt)
		}
	}

	if base == "" {
		return "", ""
	}

	switch mkt {
	case "US":
		return base, "US"
	case "HK":
		if strings.HasPrefix(base, "^") {
			return base, "HK"
		}
		if isDigits(base) {
			return formatHKCanonicalDigits(base) + ".HK", "HK"
		}
		return base + ".HK", "HK"
	case "CN":
		if cnExch != "" {
			return base + cnExch, "CN"
		}
		if inferred := inferCNExchange(base); inferred != "" {
			return base + inferred, "CN"
		}
		return base, "CN"
	default:
		return raw, mkt
	}
}

// Aliases returns a deterministic, deduplicated list of symbol spellings starting
// with the canonical Normalize(symbol, market) form, suitable for legacy DB/cache lookups:
//   - US: canonical bare code + ".US" (and raw input if distinct).
//   - HK: 4-digit ".HK", 5-digit ".HK", 4-digit bare, 5-digit bare, minimal digits
//     (and raw input if distinct).
//   - CN: canonical code with exchange suffix; ".SH" also adds Yahoo ".SS"; bare
//     6-digit code is added ONLY when prefix inference maps unambiguously back to
//     the same exchange (so "000001.SH" NEVER expands to bare "000001" or "000001.SZ",
//     and "000001.SZ" NEVER expands to "000001.SH").
func Aliases(symbol, market string) []string {
	raw := strings.ToUpper(strings.TrimSpace(symbol))
	if raw == "" {
		return nil
	}
	norm, mkt := NormalizeWithMarket(raw, market)
	if norm == "" {
		return nil
	}

	seen := make(map[string]struct{}, 8)
	out := make([]string, 0, 8)
	add := func(v string) {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}

	add(norm)

	switch mkt {
	case "US":
		if !strings.HasPrefix(norm, "^") {
			add(norm + ".US")
		}
		add(raw)
	case "HK":
		base := strings.TrimSuffix(norm, ".HK")
		if isDigits(base) {
			trimmed := trimLeadingZeros(base)
			hk4 := padLeftZeros(trimmed, 4)
			hk5 := padLeftZeros(trimmed, 5)
			add(hk4 + ".HK")
			add(hk5 + ".HK")
			add(hk4)
			add(hk5)
			add(trimmed)
		} else {
			add(base)
			if !strings.HasPrefix(base, "^") {
				add(base + ".HK")
			}
		}
		add(raw)
	case "CN":
		code, exch := splitCNSuffix(norm)
		switch exch {
		case ".SH":
			add(code + ".SS")
			if inferCNExchange(code) == ".SH" {
				add(code)
			}
		case ".SZ":
			if inferCNExchange(code) == ".SZ" {
				add(code)
			}
		case ".BJ":
			if inferCNExchange(code) == ".BJ" {
				add(code)
			}
		default:
			add(code)
		}
	default:
		add(raw)
	}
	return out
}

func splitCNSuffix(sym string) (code, exch string) {
	for _, suf := range []string{".SH", ".SZ", ".BJ"} {
		if strings.HasSuffix(sym, suf) {
			return sym[:len(sym)-len(suf)], suf
		}
	}
	return sym, ""
}

// inferCNExchange safely infers the A-share exchange suffix for bare 6-digit codes:
//   - 6 / 688 / 689 -> ".SH"
//   - 0 / 3         -> ".SZ"
//   - 4 / 8 / 920   -> ".BJ"
// Returns "" for non-6-digit or unrecognized code ranges.
func inferCNExchange(code string) string {
	if len(code) != 6 || !isDigits(code) {
		return ""
	}
	switch {
	case strings.HasPrefix(code, "688"), strings.HasPrefix(code, "689"), strings.HasPrefix(code, "6"):
		return ".SH"
	case strings.HasPrefix(code, "0"), strings.HasPrefix(code, "3"):
		return ".SZ"
	case strings.HasPrefix(code, "920"), strings.HasPrefix(code, "4"), strings.HasPrefix(code, "8"):
		return ".BJ"
	default:
		return ""
	}
}

func formatHKCanonicalDigits(digits string) string {
	return padLeftZeros(trimLeadingZeros(digits), 4)
}

func trimLeadingZeros(digits string) string {
	trimmed := strings.TrimLeft(digits, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

func padLeftZeros(s string, width int) string {
	if len(s) >= width {
		return s
	}
	return strings.Repeat("0", width-len(s)) + s
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
