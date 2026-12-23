package quotes

import "testing"

func TestNormalizeSymbolSuffixes(t *testing.T) {
	pair, ok := NormalizeSymbolMarket("aapl.us", "HK")
	if !ok || pair != (Pair{Symbol: "AAPL", Market: "US"}) {
		t.Fatalf("got %+v ok=%v", pair, ok)
	}
	pair, ok = NormalizeSymbolMarket("00700.HK", "")
	if !ok || pair != (Pair{Symbol: "00700", Market: "HK"}) {
		t.Fatalf("got %+v ok=%v", pair, ok)
	}
	pair, ok = NormalizeSymbolMarket("600519.SS", "")
	if !ok || pair != (Pair{Symbol: "600519.SH", Market: "CN"}) {
		t.Fatalf("got %+v ok=%v", pair, ok)
	}
	pair, ok = NormalizeSymbolMarket("000001.SH", "CN")
	if !ok || pair != (Pair{Symbol: "000001.SH", Market: "CN"}) {
		t.Fatalf("SSE composite must retain .SH suffix, got %+v ok=%v", pair, ok)
	}
	pair, ok = NormalizeSymbolMarket("000001.SZ", "CN")
	if !ok || pair != (Pair{Symbol: "000001.SZ", Market: "CN"}) {
		t.Fatalf("Ping An Bank must retain .SZ suffix, got %+v ok=%v", pair, ok)
	}
	if _, ok = NormalizeSymbolMarket("", ""); ok {
		t.Fatal("empty should fail")
	}
}

func TestParseSubscribeMixedAndCap(t *testing.T) {
	pairs := ParseSubscribeSymbols([]interface{}{
		"AAPL:US",
		map[string]interface{}{"symbol": "00700", "market": "HK"},
		"AAPL.US",
		"MSFT",
	})
	want := []Pair{{"AAPL", "US"}, {"00700", "HK"}, {"MSFT", "US"}}
	if len(pairs) != len(want) {
		t.Fatalf("len=%d want %d: %#v", len(pairs), len(want), pairs)
	}
	for i := range want {
		if pairs[i] != want[i] {
			t.Fatalf("pairs[%d]=%+v want %+v", i, pairs[i], want[i])
		}
	}
	huge := make([]interface{}, 200)
	for i := 0; i < 200; i++ {
		huge[i] = "S" + itoa(i) + ":US"
	}
	if got := ParseSubscribeSymbols(huge); len(got) != MaxLiveSymbols {
		t.Fatalf("cap=%d", len(got))
	}
}

func TestParseSymbolsQuery(t *testing.T) {
	pairs := ParseSymbolsQuery("AAPL:US, 00700.HK")
	if len(pairs) != 2 || pairs[0] != (Pair{"AAPL", "US"}) || pairs[1] != (Pair{"00700", "HK"}) {
		t.Fatalf("%#v", pairs)
	}
	if ParseSymbolsQuery("") != nil {
		t.Fatal("empty query")
	}
}

func TestParseSubscribePreservesDotAndMapsCNExchanges(t *testing.T) {
	pairs := ParseSubscribeSymbols([]interface{}{
		"BRK.B",
		"600519.SH",
		"000001.SH",
		"000001.SZ",
		"830799.BJ",
		"920001:BJ",
	})
	want := []Pair{
		{Symbol: "BRK.B", Market: "US"},
		{Symbol: "600519.SH", Market: "CN"},
		{Symbol: "000001.SH", Market: "CN"},
		{Symbol: "000001.SZ", Market: "CN"},
		{Symbol: "830799.BJ", Market: "CN"},
		{Symbol: "920001.BJ", Market: "CN"},
	}
	if len(pairs) != len(want) {
		t.Fatalf("len=%d want %d: %#v", len(pairs), len(want), pairs)
	}
	for i := range want {
		if pairs[i] != want[i] {
			t.Fatalf("pairs[%d]=%+v want %+v", i, pairs[i], want[i])
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
