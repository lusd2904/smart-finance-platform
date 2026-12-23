package symnorm

import (
	"slices"
	"testing"
)

func TestNormalizeUS(t *testing.T) {
	cases := []struct {
		symbol, market, want, wantMkt string
	}{
		{"aapl", "US", "AAPL", "US"},
		{"AAPL.US", "US", "AAPL", "US"},
		{" aapl.us ", "", "AAPL", "US"},
		{"aapl.us", "HK", "AAPL", "US"},
		{"brk.b", "US", "BRK.B", "US"},
		{"brk.b.us", "US", "BRK.B", "US"},
		{"^gspc", "US", "^GSPC", "US"},
		{"", "US", "", ""},
		{"   ", "", "", ""},
	}
	for _, tc := range cases {
		got, gotMkt := NormalizeWithMarket(tc.symbol, tc.market)
		if got != tc.want || gotMkt != tc.wantMkt {
			t.Errorf("NormalizeWithMarket(%q, %q) = (%q, %q), want (%q, %q)", tc.symbol, tc.market, got, gotMkt, tc.want, tc.wantMkt)
		}
		if Normalize(tc.symbol, tc.market) != tc.want {
			t.Errorf("Normalize(%q, %q) = %q, want %q", tc.symbol, tc.market, Normalize(tc.symbol, tc.market), tc.want)
		}
	}

	aliases := Aliases("AAPL.US", "US")
	if !slices.Equal(aliases, []string{"AAPL", "AAPL.US"}) {
		t.Fatalf("unexpected US aliases: %v", aliases)
	}
	if got := Aliases("^GSPC", "US"); !slices.Equal(got, []string{"^GSPC"}) {
		t.Fatalf("unexpected US index aliases: %v", got)
	}
}

func TestNormalizeAndAliasesHK(t *testing.T) {
	cases := []struct {
		symbol, market, want string
	}{
		{"700", "HK", "0700.HK"},
		{"0700", "HK", "0700.HK"},
		{"0700.HK", "HK", "0700.HK"},
		{"00700", "HK", "0700.HK"},
		{"00700.HK", "HK", "0700.HK"},
		{"00700.hk", "", "0700.HK"},
		{"5", "HK", "0005.HK"},
		{"00005.HK", "HK", "0005.HK"},
		{"09988.HK", "HK", "9988.HK"},
		{"9988", "HK", "9988.HK"},
		{"80700.HK", "HK", "80700.HK"}, // 5-digit non-leading-zero dual counter preserved
		{"^HSI", "HK", "^HSI"},
	}
	for _, tc := range cases {
		if got := Normalize(tc.symbol, tc.market); got != tc.want {
			t.Errorf("Normalize(%q, %q) = %q, want %q", tc.symbol, tc.market, got, tc.want)
		}
	}

	aliases := Aliases("00700.HK", "HK")
	for _, want := range []string{"0700.HK", "00700.HK", "0700", "00700", "700"} {
		if !slices.Contains(aliases, want) {
			t.Errorf("Aliases(00700.HK, HK) = %v, missing %q", aliases, want)
		}
	}
	if aliases[0] != "0700.HK" {
		t.Fatalf("first HK alias must be canonical 0700.HK, got %v", aliases)
	}

	aliases5 := Aliases("9988", "HK")
	for _, want := range []string{"9988.HK", "09988.HK", "9988", "09988"} {
		if !slices.Contains(aliases5, want) {
			t.Errorf("Aliases(9988, HK) = %v, missing %q", aliases5, want)
		}
	}
}

func TestNormalizeAndAliasesCNStrictSuffixAndNoCollision(t *testing.T) {
	cases := []struct {
		symbol, market, want string
	}{
		// Explicit suffixes MUST be strictly preserved (never strip .SH!).
		{"000001.SH", "CN", "000001.SH"},
		{"000001.SH", "", "000001.SH"},
		{"000001.SS", "CN", "000001.SH"},
		{"000001.SZ", "CN", "000001.SZ"},
		{"000300.SH", "CN", "000300.SH"},
		{"600519.SH", "CN", "600519.SH"},
		{"600519.SS", "", "600519.SH"},
		{"300750.SZ", "CN", "300750.SZ"},
		{"430047.BJ", "CN", "430047.BJ"},
		{"830799.BJ", "", "830799.BJ"},
		{"920001.BJ", "CN", "920001.BJ"},
		// Exchange-prefixed format (Tencent/Sina)
		{"sh000001", "CN", "000001.SH"},
		{"sz000001", "CN", "000001.SZ"},
		{"sh000688", "CN", "000688.SH"},
		{"bj920001", "", "920001.BJ"},
		// Explicit exchange via market parameter
		{"000001", "SH", "000001.SH"},
		{"000001", "SZ", "000001.SZ"},
		{"920001", "BJ", "920001.BJ"},
		// Bare 6-digit CN codes inferred safely by range
		{"600519", "CN", "600519.SH"},
		{"688981", "CN", "688981.SH"},
		{"689009", "CN", "689009.SH"},
		{"000001", "CN", "000001.SZ"}, // bare 0-prefix follows A-share stock rule (.SZ)
		{"002594", "CN", "002594.SZ"},
		{"300750", "CN", "300750.SZ"},
		{"430047", "CN", "430047.BJ"},
		{"830799", "CN", "830799.BJ"},
		{"920001", "CN", "920001.BJ"},
		{"600519.CN", "CN", "600519.SH"},
	}
	for _, tc := range cases {
		if got := Normalize(tc.symbol, tc.market); got != tc.want {
			t.Errorf("Normalize(%q, %q) = %q, want %q", tc.symbol, tc.market, got, tc.want)
		}
	}

	// CRITICAL: 000001.SH (SSE Composite) must NEVER expand to 000001.SZ or bare 000001!
	sseAliases := Aliases("000001.SH", "CN")
	if !slices.Equal(sseAliases, []string{"000001.SH", "000001.SS"}) {
		t.Fatalf("000001.SH aliases must NOT include .SZ or bare 000001, got %v", sseAliases)
	}

	// CRITICAL: 000001.SZ (Ping An Bank) must NEVER expand to 000001.SH or 000001.SS!
	pingAnAliases := Aliases("000001.SZ", "CN")
	if !slices.Equal(pingAnAliases, []string{"000001.SZ", "000001"}) {
		t.Fatalf("000001.SZ aliases must NOT include .SH/.SS, got %v", pingAnAliases)
	}

	// Unambiguous 6-prefix SH stock includes .SH, .SS, and bare code.
	moutaiAliases := Aliases("600519", "CN")
	if !slices.Equal(moutaiAliases, []string{"600519.SH", "600519.SS", "600519"}) {
		t.Fatalf("600519 aliases mismatch: got %v", moutaiAliases)
	}

	// BJ stock includes .BJ and bare code only.
	bjAliases := Aliases("920001", "CN")
	if !slices.Equal(bjAliases, []string{"920001.BJ", "920001"}) {
		t.Fatalf("920001 aliases mismatch: got %v", bjAliases)
	}

	if got := Aliases("", "CN"); got != nil {
		t.Fatalf("empty symbol aliases must be nil, got %v", got)
	}
}
