package tradeexec

import "testing"

func TestToLongbridgeSymbol(t *testing.T) {
	cases := []struct{ symbol, market, want string }{
		{"AAPL", "US", "AAPL.US"},
		{"700", "HK", "700.HK"},
		{"600519", "CN", "600519.SH"},
		{"000858", "CN", "000858.SZ"},
		{"300750", "CN", "300750.SZ"},
		{"NVDA.US", "US", "NVDA.US"},
		{"^GSPC", "US", "^GSPC"},
		{"", "US", ""},
		{"aapl", "us", "AAPL.US"},
	}
	for _, c := range cases {
		got := ToLongbridgeSymbol(c.symbol, c.market)
		if got != c.want {
			t.Fatalf("ToLongbridgeSymbol(%q,%q)=%q want %q", c.symbol, c.market, got, c.want)
		}
	}
}

func TestParseSymbolMarket(t *testing.T) {
	code, mkt := ParseSymbolMarket("AAPL.US", "HK")
	if code != "AAPL" || mkt != "US" {
		t.Fatalf("got %s %s", code, mkt)
	}
	code, mkt = ParseSymbolMarket("600519.SH", "US")
	if code != "600519" || mkt != "CN" {
		t.Fatalf("got %s %s", code, mkt)
	}
	code, mkt = ParseSymbolMarket("00700.HK", "")
	if code != "00700" || mkt != "HK" {
		t.Fatalf("got %s %s", code, mkt)
	}
	code, mkt = ParseSymbolMarket("TSLA", "US")
	if code != "TSLA" || mkt != "US" {
		t.Fatalf("got %s %s", code, mkt)
	}
}

func TestSymbolMatchKeysIntersect(t *testing.T) {
	a := SymbolMatchKeys("00700.HK")
	b := SymbolMatchKeys("700")
	if !keysIntersect(a, b) {
		t.Fatal("00700.HK should match 700")
	}
	pos := []Position{{Symbol: "AAPL.US", Quantity: 10}}
	if MatchPosition(pos, "AAPL", "US") == nil {
		t.Fatal("expected AAPL match")
	}
	if MatchPosition(pos, "MSFT", "US") != nil {
		t.Fatal("did not expect MSFT match")
	}
}

func TestIsAutoTradeMarket(t *testing.T) {
	if !IsAutoTradeMarket("US", "AAPL") {
		t.Fatal("US should trade")
	}
	if !IsAutoTradeMarket("HK", "700") {
		t.Fatal("HK should trade")
	}
	if IsAutoTradeMarket("CN", "600519") {
		t.Fatal("CN should not auto-trade")
	}
	if IsAutoTradeMarket("US", "600519.SH") {
		t.Fatal("SH suffix should not auto-trade")
	}
}

func TestIsUSListed(t *testing.T) {
	if !IsUSListed("AAPL.US", "US") {
		t.Fatal()
	}
	if IsUSListed("700.HK", "HK") {
		t.Fatal()
	}
	if IsUSListed("600519.SH", "CN") {
		t.Fatal()
	}
	if IsUSListed("430047.BJ", "CN") {
		t.Fatal("BJ suffix must not be US listed")
	}
}

func TestMatchPositionCrossMarketIsolation(t *testing.T) {
	positions := []Position{
		{Symbol: "00700.HK", Quantity: 200, AvailableQuantity: 200, Currency: "HKD"},
		{Symbol: "00001.HK", Quantity: 500, AvailableQuantity: 500, Currency: "HKD"},
		{Symbol: "AAPL.US", Quantity: 10, AvailableQuantity: 10, Currency: "USD"},
		{Symbol: "600519.SH", Quantity: 100, AvailableQuantity: 100, Currency: "CNY"},
		{Symbol: "430047.BJ", Quantity: 100, AvailableQuantity: 100, Currency: "CNY"},
	}

	// Bare numeric code in another market must NEVER match across markets.
	if p := MatchPosition(positions, "700", "US"); p != nil {
		t.Fatalf("700/US must not match 00700.HK: %+v", p)
	}
	if p := MatchPosition(positions, "000001", "CN"); p != nil {
		t.Fatalf("000001/CN must not collide with 00001.HK: %+v", p)
	}
	if p := MatchPosition(positions, "AAPL", "HK"); p != nil {
		t.Fatalf("AAPL/HK must not match AAPL.US: %+v", p)
	}
	if p := MatchPosition(positions, "700.US", ""); p != nil {
		t.Fatalf("700.US must not match 00700.HK: %+v", p)
	}
	if p := MatchPosition(positions, "00700.HK", "US"); p != nil {
		t.Fatalf("conflicting symbol/market must return nil: %+v", p)
	}
	if p := MatchPosition(positions, "430047", "HK"); p != nil {
		t.Fatalf("430047/HK must not match 430047.BJ: %+v", p)
	}

	// Same-market queries must still match accurately (including HK leading-zero normalization).
	if p := MatchPosition(positions, "700", "HK"); p == nil || p.Symbol != "00700.HK" {
		t.Fatalf("expected 700/HK to match 00700.HK, got %+v", p)
	}
	if p := MatchPosition(positions, "00700", "HK"); p == nil || p.Symbol != "00700.HK" {
		t.Fatalf("expected 00700/HK to match 00700.HK, got %+v", p)
	}
	if p := MatchPosition(positions, "AAPL", "US"); p == nil || p.Symbol != "AAPL.US" {
		t.Fatalf("expected AAPL/US to match AAPL.US, got %+v", p)
	}
	if p := MatchPosition(positions, "AAPL", ""); p == nil || p.Symbol != "AAPL.US" {
		t.Fatalf("expected bare AAPL with empty market to stay backward-compatible, got %+v", p)
	}
	if p := MatchPosition(positions, "600519", "CN"); p == nil || p.Symbol != "600519.SH" {
		t.Fatalf("expected 600519/CN to match 600519.SH, got %+v", p)
	}
	if p := MatchPosition(positions, "430047", "CN"); p == nil || p.Symbol != "430047.BJ" {
		t.Fatalf("expected 430047/CN to match 430047.BJ, got %+v", p)
	}
}

func TestExplicitSymbolMarketAndBJ(t *testing.T) {
	if code, mkt, ok := ExplicitSymbolMarket("430047.BJ"); !ok || code != "430047" || mkt != "CN" {
		t.Fatalf("430047.BJ -> (%q,%q,%v)", code, mkt, ok)
	}
	if _, _, ok := ExplicitSymbolMarket("BRK.B"); ok {
		t.Fatal("BRK.B must not be misclassified as explicit market suffix")
	}
	if !IsCNMarket("BJ", "430047") || !IsCNMarket("", "430047.BJ") {
		t.Fatal("BJ should be treated as CN market")
	}
	if IsAutoTradeMarket("US", "430047.BJ") {
		t.Fatal("BJ suffix must not auto-trade")
	}
	if got := CanonicalMarketSymbol("00700.HK", "HK"); got != "700.HK" {
		t.Fatalf("CanonicalMarketSymbol(00700.HK)=%q want 700.HK", got)
	}
	if got := CanonicalMarketSymbol("000001.SZ", "CN"); got != "000001.CN" {
		t.Fatalf("CanonicalMarketSymbol(000001.SZ)=%q want 000001.CN", got)
	}
}
