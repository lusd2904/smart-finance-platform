package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

type streakConnector struct {
	query func(string, []driver.NamedValue) (driver.Rows, error)
}

func (c streakConnector) Connect(context.Context) (driver.Conn, error) {
	return streakConn{c.query}, nil
}
func (c streakConnector) Driver() driver.Driver { return streakDriver{} }

type streakDriver struct{}

func (streakDriver) Open(string) (driver.Conn, error) { return nil, errors.New("use connector") }

type streakConn struct {
	query func(string, []driver.NamedValue) (driver.Rows, error)
}

func (streakConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (streakConn) Close() error                        { return nil }
func (streakConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }
func (c streakConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(q, args)
}

type streakRows struct {
	count int
	rows  [][]driver.Value
	err   error
}

func (r *streakRows) Columns() []string { return make([]string, r.count) }
func (r *streakRows) Close() error      { return nil }
func (r *streakRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		if r.err != nil {
			return r.err
		}
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func TestStockPickLatestHistoryFallback(t *testing.T) {
	for _, failure := range []string{"no history", "query error", "rows error"} {
		t.Run(failure, func(t *testing.T) {
			historyQueries := 0
			db := sql.OpenDB(streakConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(q, "LEFT JOIN market_stock_pick_item") {
					historyQueries++
					if strings.Contains(q, "WITH selected_markets") || strings.Contains(q, "i.market = d.market") {
						t.Fatalf("history query must avoid CTE collation join: %s", q)
					}
					if strings.Count(q, "?") != len(args) {
						t.Fatalf("history placeholder mismatch: %d != %d", strings.Count(q, "?"), len(args))
					}
					if failure == "query error" {
						return nil, errors.New("unavailable history")
					}
					r := &streakRows{count: 6}
					if failure == "rows error" {
						r.err = errors.New("history read failed")
					}
					return r, nil
				}
				if strings.Contains(q, "FROM market_stock_pick_item") {
					return &streakRows{count: 22, rows: [][]driver.Value{{"AAA", "US", "Alpha", int64(1), nil, nil, nil, float64(80), "关注", "持有", nil, nil, nil, nil, nil, nil, nil, "rule", "{}", "", "", int64(0)}}}, nil
				}
				r := &streakRows{count: 15}
				if len(args) > 0 && args[0].Value == "US" {
					r.rows = [][]driver.Value{{int64(1), "2026-12-14", "US", "close", "close", "ok", int64(1), int64(0), nil, nil, nil, nil, nil, nil, nil}}
				}
				return r, nil
			}})
			defer db.Close()
			out, err := (&DB{sql: db}).StockPickLatest(context.Background(), "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			items := out["items"].([]map[string]interface{})
			if len(items) != 1 || items[0]["consecutiveDays"] != 1 || historyQueries != 1 {
				t.Fatalf("unexpected fallback: %#v, queries=%d", out, historyQueries)
			}
			dropped := out["droppedItems"].([]map[string]interface{})
			if dropped == nil || len(dropped) != 0 {
				t.Fatalf("dropped items must be []: %#v", dropped)
			}
		})
	}
}

func TestCalculatePickStreakNewContinuedAndGap(t *testing.T) {
	item := func(symbol string) map[string]interface{} { return map[string]interface{}{"symbol": symbol} }
	history := []pickHistoryDay{
		{tradeDate: "2026-12-11", items: []map[string]interface{}{item("AAA")}},
		{tradeDate: "2026-12-10", items: []map[string]interface{}{item("AAA")}},
		{tradeDate: "2026-12-09", items: []map[string]interface{}{item("AAA")}},
		{tradeDate: "2026-12-08", items: []map[string]interface{}{item("BBB")}},
	}
	got, _ := calculatePickStreak([]map[string]interface{}{item("AAA"), item("NEW")}, history, "2026-12-14", "US")
	threeDays, _ := calculatePickStreak([]map[string]interface{}{item("AAA")}, history[:2], "2026-12-14", "US")
	if threeDays["AAA"]["consecutiveDays"] != 3 {
		t.Fatalf("expected three days: %#v", threeDays)
	}
	if got["AAA"]["entryStatus"] != "continued" || got["AAA"]["consecutiveDays"] != 4 || got["AAA"]["firstPickedDate"] != "2026-12-09" {
		t.Fatalf("unexpected AAA streak: %#v", got["AAA"])
	}
	if got["NEW"]["entryStatus"] != "new" || got["NEW"]["consecutiveDays"] != 1 || got["NEW"]["firstPickedDate"] != "2026-12-14" {
		t.Fatalf("unexpected NEW streak: %#v", got["NEW"])
	}
	gap, _ := calculatePickStreak([]map[string]interface{}{item("BBB")}, history, "2026-12-14", "US")
	if gap["BBB"]["consecutiveDays"] != 1 || gap["BBB"]["firstPickedDate"] != "2026-12-14" || gap["BBB"]["entryStatus"] != "new" {
		t.Fatalf("gap did not reset streak: %#v", gap["BBB"])
	}
	noHistory, dropped := calculatePickStreak([]map[string]interface{}{item("AAA")}, nil, "2026-12-14", "US")
	if noHistory["AAA"]["consecutiveDays"] != 1 || noHistory["AAA"]["entryStatus"] != "new" || len(dropped) != 0 {
		t.Fatalf("no-history fallback: %#v %#v", noHistory, dropped)
	}
}

func TestCalculatePickStreakDroppedItem(t *testing.T) {
	previous := map[string]interface{}{"symbol": "OLD", "name": "Old Co", "recommendation": "关注", "pickScore": 77.5}
	_, dropped := calculatePickStreak([]map[string]interface{}{{"symbol": "KEEP"}}, []pickHistoryDay{{tradeDate: "2026-12-11", items: []map[string]interface{}{previous}}}, "2026-12-14", "HK")
	if len(dropped) != 1 || dropped[0]["symbol"] != "OLD" || dropped[0]["market"] != "HK" || dropped[0]["prevTradeDate"] != "2026-12-11" || dropped[0]["reason"] != "较上期调出" {
		t.Fatalf("unexpected dropped items: %#v", dropped)
	}
}

func TestAttachPickFactorMetadata(t *testing.T) {
	item := map[string]interface{}{}
	attachPickFactorMetadata(item, `{"mlEnsemble10d":0.7,"mlResonance":true,"mlBlendWeight":0.4,"mlFromPool":true,"liquidityAvg20":1234,"debateDowngraded":true,"debateRiskNote":"风险"}`)
	var output map[string]interface{}
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &output); err != nil {
		t.Fatal(err)
	}
	ml := output["ml"].(map[string]interface{})
	for _, key := range []string{"mlEnsemble10d", "mlResonance", "mlBlendWeight", "mlFromPool"} {
		if _, ok := ml[key]; !ok {
			t.Errorf("missing %s", key)
		}
	}
	if _, ok := output["portfolio"].(map[string]interface{})["liquidityAvg20"]; !ok {
		t.Fatal("missing liquidityAvg20")
	}
	guard := output["debateGuard"].(map[string]interface{})
	if guard["downgraded"] != true || guard["riskNote"] != "风险" {
		t.Fatalf("unexpected debate guard: %#v", guard)
	}
}

func TestStockPickHistoryMultiMarketUnionAllAndArgs(t *testing.T) {
	var gotQuery string
	var gotArgs []any
	db := sql.OpenDB(streakConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		gotQuery = q
		for _, a := range args {
			gotArgs = append(gotArgs, a.Value)
		}
		return &streakRows{count: 6, rows: [][]driver.Value{
			{"US", "2026-12-11", "AAPL", "Apple", "买入", float64(90)},
			{"HK", "2026-12-11", "00700", "Tencent", "关注", float64(82)},
		}}, nil
	}})
	defer db.Close()

	history, err := (&DB{sql: db}).stockPickHistory(context.Background(), []pickRun{
		{PickID: 1, Market: "US", TradeDate: "2026-12-14"},
		{PickID: 2, Market: "HK", TradeDate: "2026-12-14"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery, " UNION ALL ") || strings.Contains(gotQuery, "WITH selected_markets") || strings.Contains(gotQuery, "i.market = d.market") {
		t.Fatalf("unexpected multi-market history SQL: %s", gotQuery)
	}
	if strings.Count(gotQuery, "?") != len(gotArgs) || len(gotArgs) != 8 {
		t.Fatalf("placeholder/args mismatch: count=%d len=%d args=%v", strings.Count(gotQuery, "?"), len(gotArgs), gotArgs)
	}
	if strings.Count(gotQuery, "LIMIT 30") != 2 {
		t.Fatalf("history query must use 30-day window per market: %s", gotQuery)
	}
	if len(history["US"]) != 1 || len(history["HK"]) != 1 {
		t.Fatalf("unexpected history map: %#v", history)
	}
}

func TestCalculatePickStreakUsesThirtyDayHistory(t *testing.T) {
	item := func(symbol string) map[string]interface{} { return map[string]interface{}{"symbol": symbol} }
	history := make([]pickHistoryDay, 30)
	for i := range history {
		history[i] = pickHistoryDay{tradeDate: fmt.Sprintf("2026-11-%02d", 30-i), items: []map[string]interface{}{item("AAA")}}
	}
	got, _ := calculatePickStreak([]map[string]interface{}{item("AAA")}, history, "2026-12-14", "US")
	if got["AAA"]["consecutiveDays"] != 31 {
		t.Fatalf("expected 31-day streak with 30-day history, got %#v", got["AAA"])
	}
}
