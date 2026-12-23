package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type smartMoneySQLDriver struct {
	execs []string
}

func (d *smartMoneySQLDriver) Connect(context.Context) (driver.Conn, error) {
	return &smartMoneySQLConn{d: d}, nil
}
func (d *smartMoneySQLDriver) Driver() driver.Driver { return nil }

type smartMoneySQLConn struct{ d *smartMoneySQLDriver }

func (c *smartMoneySQLConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *smartMoneySQLConn) Close() error                        { return nil }
func (c *smartMoneySQLConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *smartMoneySQLConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.d.execs = append(c.d.execs, query)
	return driver.RowsAffected(1), nil
}
func (c *smartMoneySQLConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &smartMoneyEmptyRows{}, nil
}

type smartMoneyEmptyRows struct{}

func (smartMoneyEmptyRows) Columns() []string         { return nil }
func (smartMoneyEmptyRows) Close() error              { return nil }
func (smartMoneyEmptyRows) Next([]driver.Value) error { return io.EOF }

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
	hkURL := smartMoneyEndpoint("HK")
	if strings.Contains(hkURL, "hsgtDetail/") || strings.Contains(hkURL, "NORTH") {
		t.Fatalf("HK endpoint must query Eastmoney southbound report, got %s", hkURL)
	}
	if !strings.Contains(hkURL, "MARKET_CODE") {
		t.Fatalf("HK endpoint missing southbound filter: %s", hkURL)
	}
	cnURL := smartMoneyEndpoint("CN")
	if !strings.Contains(cnURL, "RPT_ORGANIZATION_TRADE_DETAILS") || !strings.Contains(cnURL, "columns=ALL") || !strings.Contains(cnURL, "pageSize=") {
		t.Fatalf("CN LHB endpoint missing required query params: %s", cnURL)
	}
}

func TestSmartMoneyHKMissingShortRatioDoesNotFabricatePlus8(t *testing.T) {
	if score := smartMoneyScore("HK", insiderAggregate{}, smartMarketData{}); score != 0 {
		t.Fatalf("empty HK data must score 0 (never +8), got %d", score)
	}
	if score := smartMoneyScore("HK", insiderAggregate{}, smartMarketData{SouthboundChange: 2e8}); score != 2 {
		t.Fatalf("HK southbound without short_ratio want 2, got %d", score)
	}
	if score := smartMoneyScore("HK", insiderAggregate{}, smartMarketData{SouthboundChange: 2e8, ShortRatio: 0.03, HasShortRatio: true}); score != 7 {
		t.Fatalf("HK southbound + explicit short_ratio want 7, got %d", score)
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

func TestSmartMoneyEastmoneyHKAndCNExplicitAggregation(t *testing.T) {
	hkBody := []byte(`{"success":true,"result":{"data":[
		{"SECUCODE":"00700.HK","HOLD_DATE":"2026-12-22 00:00:00","HOLD_MARKET_CAPFIVE":300000000},
		{"SECUCODE":"00939.HK","HOLD_DATE":"2026-12-22 00:00:00","HOLD_MARKET_CAPFIVE":200000000},
		{"SECUCODE":"00700.HK","HOLD_DATE":"2026-12-21 00:00:00","HOLD_MARKET_CAPFIVE":999999999}
	]}}`)
	hkData, err := decodeSmartMarketDataForMarket("HK", hkBody)
	if err != nil {
		t.Fatalf("HK decode err: %v", err)
	}
	if hkData.ParsedRows != 2 || hkData.SouthboundChange != 500000000 {
		t.Fatalf("expected MARKET sum 500000000 across latest date only, got %+v", hkData)
	}
	if hkData.SymbolData["0700.HK"].SouthboundChange != 300000000 || hkData.SymbolData["0939.HK"].SouthboundChange != 200000000 {
		t.Fatalf("unexpected HK per-symbol data: %+v", hkData.SymbolData)
	}

	cnBody := []byte(`{"success":true,"result":{"data":[
		{"SECUCODE":"000001.SZ","TRADE_DATE":"2026-12-23 00:00:00","NET_BUY_AMT":150000000},
		{"SECUCODE":"600519.SH","TRADE_DATE":"2026-12-23 00:00:00","NET_BUY_AMT":-50000000}
	]}}`)
	cnData, err := decodeSmartMarketDataForMarket("CN", cnBody)
	if err != nil {
		t.Fatalf("CN decode err: %v", err)
	}
	if cnData.ParsedRows != 2 || cnData.InstitutionNet != 100000000 || cnData.SouthboundChange != 0 {
		t.Fatalf("CN NET_BUY_AMT must map to InstitutionNet and aggregate to MARKET=100000000, got %+v", cnData)
	}
	if cnData.SymbolData["000001.SZ"].InstitutionNet != 150000000 || cnData.SymbolData["600519.SH"].InstitutionNet != -50000000 {
		t.Fatalf("unexpected CN per-symbol data: %+v", cnData.SymbolData)
	}
}

func TestSmartMoneyUpstreamFailureAndZeroRowsAbortWithoutDBWrites(t *testing.T) {
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"result":{"data":[]}}`))
	}))
	defer emptySrv.Close()

	drv := &smartMoneySQLDriver{}
	db := sql.OpenDB(drv)
	defer db.Close()
	svc := &Service{db: db}

	// Upstream network failure must fail closed and write 0 rows.
	if _, err := svc.syncSmartMoneyWithClient(context.Background(), "HK", "2026-12-22", emptySrv.Client(), func(string) string { return "http://127.0.0.1:1/unavailable" }); err == nil {
		t.Fatal("upstream failure must return error instead of writing zero/fake score")
	}
	if len(drv.execs) != 0 {
		t.Fatalf("expected 0 DB writes on upstream failure, got %d", len(drv.execs))
	}

	// Upstream returning 0 rows must fail closed and write 0 rows.
	if _, err := svc.syncSmartMoneyWithClient(context.Background(), "CN", "2026-12-22", emptySrv.Client(), func(string) string { return emptySrv.URL }); err == nil {
		t.Fatal("0-row payload must return error instead of polluting history")
	}
	if len(drv.execs) != 0 {
		t.Fatalf("expected 0 DB writes on 0-row payload, got %d", len(drv.execs))
	}

	// Non-JSON body returns error.
	if _, err := decodeSmartMarketData([]byte("<html>not json</html>")); err == nil {
		t.Fatal("non-JSON must return decode error")
	}
}

func TestSmartMoneyHKCNJSONParsingSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"southbound_change":120000000,"short_ratio":0.03,"institution_net":300000000,"margin_change_5d":2000000000}`))
	}))
	defer server.Close()
	data, err := fetchSmartMarketData(context.Background(), server.Client(), server.URL)
	if err != nil || data.SouthboundChange != 120000000 || data.InstitutionNet != 300000000 {
		t.Fatalf("unexpected JSON data: %+v, %v", data, err)
	}
	nested, err := decodeSmartMarketData([]byte(`{"result":{"data":[{"HOLD_SHARES_CHANGE":"125000000","SHORT_SELL_RATIO":"0.04","ORG_NET_BUY":"80000000","MARGIN_BALANCE_CHANGE_5D":"100000000"}]}}`))
	if err != nil || nested.SouthboundChange != 125000000 || nested.InstitutionNet != 80000000 {
		t.Fatalf("nested JSON parse: %+v, %v", nested, err)
	}
	perSymbol, err := decodeSmartMarketDataForMarket("HK", []byte(`{"data":[{"SECURITY_CODE":"0005.HK","HOLD_SHARES_CHANGE":"125000000"}]}`))
	if err != nil || perSymbol.SymbolData["0005.HK"].SouthboundChange != 125000000 {
		t.Fatalf("symbol-level JSON parse: %+v, %v", perSymbol.SymbolData, err)
	}
	service := &Service{}
	result, err := service.syncSmartMoneyWithClient(context.Background(), "ALL", "2026-12-22", server.Client(), func(string) string { return server.URL })
	if err != nil || len(result["markets"].(map[string]interface{})) != 3 {
		t.Fatalf("all market sync failed: %+v, %v", result, err)
	}
}
