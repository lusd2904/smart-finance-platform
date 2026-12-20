package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
)

func TestPerfBarsCompositeMarketKeys(t *testing.T) {
	db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "open_price") {
			return &perfTestRows{n: 9, values: [][]driver.Value{
				{"DUP", "US", "2026-12-01", 10.0, 11.0, 9.0, 10.0, 100.0, ""},
				{"DUP", "CN", "2026-12-01", 20.0, 21.0, 19.0, 20.0, 100.0, ""},
			}}, nil
		}
		return &perfTestRows{n: 3}, nil
	})
	bars, err := db.perfBars(context.Background(), []string{"DUP"}, "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	if got := perfBarsForMarket(bars, "US", "DUP"); len(got) != 1 || got[0].c != 10 {
		t.Fatalf("US 行情被覆盖：%+v", got)
	}
	if got := perfBarsForMarket(bars, "CN", "DUP"); len(got) != 1 || got[0].c != 20 {
		t.Fatalf("CN 行情被覆盖：%+v", got)
	}
}

func TestPerfComputeT1ExecutionSkipsSuspensionAndLimitUp(t *testing.T) {
	bars := map[string][]perfBar{
		perfMarketSymbolKey("CN", "600000.SH"): {
			{d: "2026-12-01", c: 10, o: 10, h: 10, l: 10, v: 100, hasOHLC: true},
			{d: "2026-12-02", c: 10, o: 0, h: 0, l: 0, v: 0, hasOHLC: true},
			{d: "2026-12-03", c: 11, o: 11, h: 11.5, l: 10.5, v: 100, hasOHLC: true},
			{d: "2026-12-04", c: 12, o: 12, h: 12, l: 12, v: 100, hasOHLC: true},
		},
		perfMarketSymbolKey("CN", "000001.SH"): {
			{d: "2026-12-01", c: 100}, {d: "2026-12-03", c: 101}, {d: "2026-12-04", c: 102},
		},
	}
	c := perfCompute(perfItem{TradeDate: "2026-12-01", Symbol: "600000.SH", Mkt: "CN"}, bars)
	if c.row["execEntryDate"] != "2026-12-03" {
		t.Fatalf("T+1 停牌未顺延：%+v", c.row)
	}
	if c.row["netReturnPct"] != 8.94 {
		t.Fatalf("净收益错误：%+v", c.row)
	}

	bars[perfMarketSymbolKey("CN", "600000.SH")] = []perfBar{
		{d: "2026-12-01", c: 10, o: 10, h: 10, l: 10, v: 100, hasOHLC: true},
		{d: "2026-12-02", c: 11, o: 11, h: 11, l: 11, v: 100, hasOHLC: true},
		{d: "2026-12-03", c: 12, o: 12, h: 12, l: 12, v: 100, hasOHLC: true},
	}
	c = perfCompute(perfItem{TradeDate: "2026-12-01", Symbol: "600000.SH", Mkt: "CN"}, bars)
	if c.row["execEntryDate"] != "2026-12-03" {
		t.Fatalf("一字涨停未顺延：%+v", c.row)
	}
}

func TestPerfBarsLegacyFiveColumnFallback(t *testing.T) {
	calls := 0
	db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		if strings.Contains(q, "open_price") {
			return &perfTestRows{n: 9, values: [][]driver.Value{{"AAPL", "US", "2026-12-01", 10.0, ""}}}, nil
		}
		if strings.Contains(q, "total_adj_factor") {
			return &perfTestRows{n: 3}, nil
		}
		return &perfTestRows{n: 5, values: [][]driver.Value{{"AAPL", "US", "2026-12-01", 10.0, ""}}}, nil
	})
	bars, err := db.perfBars(context.Background(), []string{"AAPL"}, "2026-12-01")
	if err != nil || calls != 3 {
		t.Fatalf("旧五列回退失败：calls=%d err=%v", calls, err)
	}
	if got := perfBarsForMarket(bars, "US", "AAPL"); len(got) != 1 || got[0].hasOHLC {
		t.Fatalf("旧行情不应标记 OHLC：%+v", got)
	}
}
