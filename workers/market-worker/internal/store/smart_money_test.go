package store

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSmartMoneyForm4AggregatesPerSymbolAndHandlesLowercaseP(t *testing.T) {
	perSymbol := map[string]insiderAggregate{}
	perSymbol["NVDA"] = addForm4Transaction(perSymbol["NVDA"], "P", 12000)
	perSymbol["NVDA"] = addForm4Transaction(perSymbol["NVDA"], "S", 500)
	perSymbol["TSLA"] = addForm4Transaction(perSymbol["TSLA"], "p", 7000)
	perSymbol["NVDA"] = addForm4Transaction(perSymbol["NVDA"], "p", 3000)
	if perSymbol["NVDA"].BuyCount != 2 || perSymbol["NVDA"].SellCount != 1 || perSymbol["NVDA"].BuyAmount != 15000 || perSymbol["TSLA"].BuyCount != 1 || perSymbol["TSLA"].SellCount != 0 {
		t.Fatalf("unexpected per-symbol totals: %+v", perSymbol)
	}
	total := aggregateInsiders(perSymbol)
	if total.BuyCount != 3 || total.SellCount != 1 || smartMoneyScore("US", total, smartMarketData{}) != 21 {
		t.Fatalf("unexpected market aggregate: %+v", total)
	}
	if strings.Contains(smartMoneyEndpoint("HK"), "hsgtDetail/") {
		t.Fatal("HK endpoint must return parseable JSON, not the HTML detail page")
	}
}

func TestSmartMoneyNullNewsFieldsAreSafe(t *testing.T) {
	title := sql.NullString{String: "", Valid: false}
	content := sql.NullString{String: "$NVDA [Form4:P usd=12000]", Valid: true}
	if got := nullableNewsText(title, content); !strings.Contains(got, "NVDA") {
		t.Fatalf("valid content was lost with NULL title: %q", got)
	}
	if got := nullableNewsText(sql.NullString{}, sql.NullString{}); strings.TrimSpace(got) != "" {
		t.Fatalf("NULL fields should produce empty text: %q", got)
	}
}

func TestSmartMoneyHKCNJSONParsingAndGracefulNonJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{\"southbound_change\":120000000,\"short_ratio\":0.03,\"institution_net\":300000000,\"margin_change_5d\":2000000000}"))
	}))
	defer server.Close()
	data, err := fetchSmartMarketData(context.Background(), server.Client(), server.URL)
	if err != nil || data.SouthboundChange != 120000000 || data.InstitutionNet != 300000000 {
		t.Fatalf("unexpected JSON data: %+v, %v", data, err)
	}
	nested, err := decodeSmartMarketData([]byte("{\"result\":{\"data\":[{\"HOLD_SHARES_CHANGE\":\"125000000\",\"SHORT_SELL_RATIO\":\"0.04\",\"ORG_NET_BUY\":\"80000000\",\"MARGIN_BALANCE_CHANGE_5D\":\"100000000\"}]}}"))
	if err != nil || nested.SouthboundChange != 125000000 || nested.InstitutionNet != 80000000 {
		t.Fatalf("nested JSON parse: %+v, %v", nested, err)
	}
	perSymbol, err := decodeSmartMarketData([]byte("{\"data\":[{\"SECURITY_CODE\":\"0005.HK\",\"HOLD_SHARES_CHANGE\":\"125000000\"}]}"))
	if err != nil || perSymbol.SymbolData["0005.HK"].SouthboundChange != 125000000 {
		t.Fatalf("symbol-level JSON parse: %+v, %v", perSymbol.SymbolData, err)
	}
	if _, err := decodeSmartMarketData([]byte("<html>not json</html>")); err == nil {
		t.Fatal("non-JSON should safely return a decode error for neutral fallback")
	}
	service := &Service{}
	result, err := service.syncSmartMoneyWithClient(context.Background(), "ALL", "2026-12-22", server.Client(), func(string) string { return server.URL })
	if err != nil || len(result["markets"].(map[string]interface{})) != 3 {
		t.Fatalf("all market fallback failed: %+v, %v", result, err)
	}
	bad, err := service.syncSmartMoneyWithClient(context.Background(), "HK", "2026-12-22", server.Client(), func(string) string { return "http://127.0.0.1:1/unavailable" })
	if err != nil || bad["markets"] == nil {
		t.Fatalf("upstream failure should degrade safely: %+v, %v", bad, err)
	}
}
