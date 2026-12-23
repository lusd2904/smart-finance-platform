package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestPerfApplyFactorsReturns(t *testing.T) {
	for _, tc := range []struct {
		name, market string
		bars         []perfBar
		factors      map[string]float64
		base, ret    float64
		flag         string
	}{
		{name: "港股拆股", market: "HK", bars: []perfBar{{d: "2026-11-02", c: 100}, {d: "2026-11-03", c: 50}, {d: "2026-11-04", c: 55}}, factors: map[string]float64{"2026-10-01": 1, "2026-11-03": 2}, base: 50, ret: 10},
		{name: "A股拆股", market: "CN", bars: []perfBar{{d: "2026-11-02", c: 100}, {d: "2026-11-03", c: 50}, {d: "2026-11-04", c: 55}}, factors: map[string]float64{"2026-10-01": 1, "2026-11-03": 2}, base: 50, ret: 10},
		{name: "A股分红", market: "CN", bars: []perfBar{{d: "2026-11-02", c: 100}, {d: "2026-11-03", c: 70}, {d: "2026-11-04", c: 77}}, factors: map[string]float64{"2026-10-01": 1, "2026-11-03": 10.0 / 7}, base: 70, ret: 10},
		{name: "美股已前复权", market: "US", bars: []perfBar{{d: "2026-11-02", c: 50, adjusted: true}, {d: "2026-11-04", c: 55, adjusted: true}}, factors: map[string]float64{"2026-10-01": 1, "2026-11-03": 2}, base: 50, ret: 10},
		{name: "美股逐根跳过已复权行情", market: "US", bars: []perfBar{{d: "2026-11-02", c: 50, adjusted: true}, {d: "2026-11-03", c: 100}, {d: "2026-11-04", c: 55}}, factors: map[string]float64{"2026-10-01": 1, "2026-11-04": 2}, base: 50, ret: 10},
		{name: "无因子仍标注除权", market: "HK", bars: []perfBar{{d: "2026-11-02", c: 100}, {d: "2026-11-04", c: 55}}, base: 100, flag: "疑似除权"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := append([]perfBar(nil), tc.bars...)
			adjusted := perfApplyFactors(tc.bars, tc.factors)
			bars := map[string][]perfBar{"TEST": adjusted, pickBench[tc.market][0]: {{d: "2026-11-02", c: 100}, {d: "2026-11-04", c: 105}}}
			result := perfCompute(perfItem{TradeDate: "2026-11-02", Symbol: "TEST", Mkt: tc.market}, bars)
			if result.row["flag"] != tc.flag || math.Abs(result.row["baseClose"].(float64)-tc.base) > 1e-6 {
				t.Fatalf("复权基价或标记不符：%+v", result.row)
			}
			if tc.flag == "" {
				if !result.ok || math.Abs(result.row["returnPct"].(float64)-tc.ret) > 1e-6 || math.Abs(result.row["excessPct"].(float64)-(tc.ret-5)) > 1e-6 {
					t.Fatalf("复权收益或超额错误：%+v", result.row)
				}
			} else if result.ok || result.ret != nil {
				t.Fatalf("异常行情不应计入收益：%+v", result)
			}
			if !reflect.DeepEqual(original, tc.bars) {
				t.Fatal("复权修改了原始行情")
			}
		})
	}
}

func TestPerfApplyFactorsSparseAndInvalid(t *testing.T) {
	bars := []perfBar{{d: "2026-11-01", c: 80}, {d: "2026-11-02", c: 100}, {d: "2026-11-03", c: 110}, {d: "2026-11-04", c: 60}}
	factors := map[string]float64{"2026-11-02": 1, "2026-11-03": math.NaN(), "2026-11-04": 2, "2026-11-05": 4, "2026-10-01": -1, "2026-10-02": math.Inf(1), "2026-10-03": 0}
	got := perfApplyFactors(bars, factors)
	want := []float64{80, 50, 55, 60}
	for i, b := range got {
		if b.c != want[i] {
			t.Fatalf("第%d根行情：得到%v，预期%v", i, b.c, want[i])
		}
	}
	for _, f := range []map[string]float64{nil, {"2026-12-01": 2}, {"2026-11-01": math.NaN()}} {
		if got := perfApplyFactors(bars, f); !reflect.DeepEqual(got, bars) {
			t.Fatalf("无可用因子应保持原价：%+v", got)
		}
	}
}

func TestPerfItemsForRunsMarkets(t *testing.T) {
	runs := []pickRun{{PickID: 7, TradeDate: "2026-11-01", Market: "HK", Session: "legacy"}, {PickID: 7, TradeDate: "2026-11-02", Market: "CN", Session: "legacy"}, {PickID: 8, TradeDate: "2026-11-03", Market: "US"}, {PickID: 9, TradeDate: "2026-11-04", Market: "HK"}}
	items := []perfItem{{PickID: 7, Mkt: "CN", Symbol: "600000.SH", Rank: 1}, {PickID: 7, Mkt: "HK", Symbol: "00700.HK", Rank: 1}, {PickID: 7, Mkt: "HK", Symbol: "09988.HK", Rank: 2}, {PickID: 7, Mkt: "US", Symbol: "AAPL"}, {PickID: 8, Mkt: "HK", Symbol: "00700.HK"}, {PickID: 8, Mkt: "US", Symbol: "AAPL"}, {PickID: 10, Mkt: "HK", Symbol: "09988.HK"}}
	want := []perfItem{items[1], items[2], items[0], items[5]}
	want[0].TradeDate, want[1].TradeDate, want[2].TradeDate, want[3].TradeDate = "2026-11-01", "2026-11-01", "2026-11-02", "2026-11-03"
	want[0].Session, want[1].Session, want[2].Session, want[3].Session = "legacy", "legacy", "legacy", ""
	if got := perfItemsForRuns(runs, items); !reflect.DeepEqual(got, want) {
		t.Fatalf("版本及市场映射错误：%+v", got)
	}
	if got := perfPickIDs(runs); !reflect.DeepEqual(got, []int64{7, 8, 9}) {
		t.Fatalf("版本未去重：%v", got)
	}
	if got := perfItemsForRuns(nil, items); len(got) != 0 {
		t.Fatalf("空版本不应有明细：%+v", got)
	}
}

func TestPerfSourceAdjustedUsesAnySeparator(t *testing.T) {
	for _, source := range []string{"provider|qfq", "provider|hfq", "provider|raw"} {
		if !perfSourceAdjusted(source) {
			t.Errorf("source %q should be treated as adjusted", source)
		}
	}
	if perfSourceAdjusted("provider") {
		t.Fatal("source without separator should not be treated as adjusted")
	}
}

// 通过独立连接器模拟数据库，避免共享全局驱动状态影响竞态测试。
type perfTestQuery func(string, []driver.NamedValue) (driver.Rows, error)
type perfTestConnector struct{ query perfTestQuery }

func (c perfTestConnector) Connect(context.Context) (driver.Conn, error) {
	return perfTestConn(c), nil
}
func (c perfTestConnector) Driver() driver.Driver { return perfTestDriver{} }

type perfTestDriver struct{}

func (perfTestDriver) Open(string) (driver.Conn, error) { return nil, driver.ErrSkip }

type perfTestConn struct{ query perfTestQuery }

func (c perfTestConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c perfTestConn) Close() error                        { return nil }
func (c perfTestConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c perfTestConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(q, args)
}

type perfTestRows struct {
	n      int
	values [][]driver.Value
	err    error
}

func (r *perfTestRows) Columns() []string {
	cols := make([]string, r.n)
	for i := range cols {
		cols[i] = fmt.Sprint(i)
	}
	return cols
}
func (r *perfTestRows) Close() error { return nil }
func (r *perfTestRows) Next(dst []driver.Value) error {
	if len(r.values) == 0 {
		if r.err != nil {
			return r.err
		}
		return io.EOF
	}
	copy(dst, r.values[0])
	r.values = r.values[1:]
	return nil
}
func perfTestDB(t *testing.T, query perfTestQuery) *DB {
	t.Helper()
	db := sql.OpenDB(perfTestConnector{query: query})
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("关闭测试数据库失败：%v", err)
		}
	})
	return &DB{sql: db}
}

func TestPerfItemsBatchQuery(t *testing.T) {
	calls := 0
	db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		want := 100
		if calls == 3 {
			want = 1
		}
		if !strings.Contains(q, "WHERE pick_id IN (") || !strings.Contains(q, "ORDER BY pick_id, market, rank_no") || len(args) != want {
			t.Fatalf("批量查询错误：参数=%d，语句=%s", len(args), q)
		}
		rows := &perfTestRows{n: 9}
		for _, a := range args {
			for _, m := range []string{"CN", "HK", "US"} {
				rows.values = append(rows.values, []driver.Value{a.Value, m, m, "测试", int64(1), nil, nil, nil, nil})
			}
		}
		return rows, nil
	})
	runs := []pickRun{}
	for id := int64(1); id <= 201; id++ {
		for _, m := range []string{"HK", "US", "CN"} {
			runs = append(runs, pickRun{PickID: id, Market: m, TradeDate: "2026-11-01", Session: "legacy"})
		}
	}
	got, err := db.perfItems(context.Background(), runs)
	if err != nil || calls != 3 || len(got) != 603 {
		t.Fatalf("批次或数量错误：查询%d次，明细%d条，错误%v", calls, len(got), err)
	}
	for i, it := range got {
		if it.Mkt != runs[i].Market || it.TradeDate != runs[i].TradeDate || it.PickID != runs[i].PickID {
			t.Fatalf("映射未保留版本：%+v", it)
		}
	}
	if _, err := db.perfItems(context.Background(), nil); err != nil || calls != 3 {
		t.Fatalf("空输入不应查询：%v", err)
	}
}

func TestPerfRunsLegacyMarkets(t *testing.T) {
	db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		return &perfTestRows{n: 15, values: [][]driver.Value{{int64(7), "2026-11-01", "ALL", "close", "", "ok", int64(2), int64(0), nil, nil, nil, nil, nil, nil, nil}}}, nil
	})
	got, err := db.perfRuns(context.Background(), []string{"CN", "HK"}, "", 0, 1)
	if err != nil || len(got) != 2 {
		t.Fatalf("旧版整单读取失败：%+v，%v", got, err)
	}
	for i, m := range []string{"CN", "HK"} {
		if got[i].Market != m || got[i].Session != "legacy" {
			t.Fatalf("旧版市场映射错误：%+v", got[i])
		}
	}
}

func TestPerfQueryRowsErrors(t *testing.T) {
	boom := errors.New("读取行情中断")
	for _, kind := range []string{"版本", "明细", "行情", "因子"} {
		t.Run(kind, func(t *testing.T) {
			db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
				return &perfTestRows{n: 1, err: boom}, nil
			})
			var err error
			switch kind {
			case "版本":
				_, err = db.perfRuns(context.Background(), []string{"HK"}, "", 0, 200)
			case "明细":
				_, err = db.perfItems(context.Background(), []pickRun{{PickID: 7, Market: "HK"}})
			case "行情":
				_, err = db.perfBars(context.Background(), []string{"00700.HK"}, "2026-11-01")
			case "因子":
				_, err = db.perfFactors(context.Background(), "HK", []string{"00700.HK"}, "2026-11-01")
			}
			if !errors.Is(err, boom) {
				t.Fatalf("未返回迭代错误：%v", err)
			}
		})
	}
}

func TestPerfBarsAdjustmentQuery(t *testing.T) {
	factorCalls := 0
	db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "FROM market_price_history_daily") {
			if !strings.Contains(q, "IFNULL(source,'')") {
				t.Fatal("未读取复权标记")
			}
			return &perfTestRows{n: 5, values: [][]driver.Value{
				{"00700.HK", "HK", "2026-11-04", 55.0, "原始行情"}, {"00700.HK", "HK", "2026-11-02", 100.0, "原始行情"},
				{"AAPL", "US", "2026-11-02", 50.0, "finnhub|QFQ"}, {"AAPL", "US", "2026-11-04", 55.0, "原始行情"},
			}}, nil
		}
		factorCalls++
		if !strings.Contains(q, "total_adj_factor") || !strings.Contains(q, "trade_date>=?") || !strings.Contains(q, "trade_date<?") || !strings.Contains(q, "PARTITION BY symbol ORDER BY trade_date DESC") {
			t.Fatalf("未批量查询窗口及锚点：%s", q)
		}
		market := args[0].Value.(string)
		symbol := "00700.HK"
		if market == "US" {
			symbol = "AAPL"
		}
		if len(args) != 6 || args[1].Value != symbol || args[2].Value != "2026-11-01" || args[3].Value != market || args[4].Value != symbol || args[5].Value != "2026-11-01" {
			t.Fatalf("因子查询参数错误：%v", args)
		}
		return &perfTestRows{n: 3, values: [][]driver.Value{{symbol, "2026-10-01", 1.0}, {symbol, "2026-11-03", 2.0}}}, nil
	})
	bars, err := db.perfBars(context.Background(), []string{"00700.HK", "AAPL"}, "2026-11-01")
	if err != nil || factorCalls != 2 {
		t.Fatalf("复权查询失败：%v，次数%d", err, factorCalls)
	}
	for symbol, market := range map[string]string{"00700.HK": "HK", "AAPL": "US"} {
		result := perfCompute(perfItem{Symbol: symbol, Mkt: market, TradeDate: "2026-11-02"}, bars)
		if !result.ok || result.row["baseClose"] != 50.0 || result.row["returnPct"] != 10.0 {
			t.Fatalf("动态复权或防二次复权失败：%+v", result.row)
		}
	}
}

func TestPerfFactorsFallback(t *testing.T) {
	boom := errors.New("数据库不可用")
	for _, tc := range []struct {
		name     string
		queryErr error
		wantErr  bool
	}{
		{name: "缺表", queryErr: fmt.Errorf("查询失败：%w", &mysql.MySQLError{Number: 1146})},
		{name: "无因子"}, {name: "查询失败", queryErr: boom, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if tc.queryErr != nil {
					return nil, tc.queryErr
				}
				return &perfTestRows{n: 3}, nil
			})
			got, err := db.perfFactors(context.Background(), "HK", []string{"00700.HK"}, "2026-11-01")
			if tc.wantErr {
				if !errors.Is(err, boom) {
					t.Fatalf("未返回数据库错误：%v", err)
				}
				return
			}
			if err != nil || len(got) != 0 {
				t.Fatalf("降级失败：%v，%v", got, err)
			}
		})
	}
}

func TestPerfBarsMarketGroupedINAndDedupHints(t *testing.T) {
	var seenQueries []string
	var seenArgs [][]driver.NamedValue
	db := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "FROM market_price_history_daily") {
			seenQueries = append(seenQueries, q)
			seenArgs = append(seenArgs, args)
			if strings.Contains(q, " OR ") {
				t.Fatalf("perfBars must not build OR chains when market hints exist: %s", q)
			}
			if !strings.Contains(q, "WHERE market = ? AND symbol IN (") {
				t.Fatalf("perfBars must group by market IN clause: %s", q)
			}
			return &perfTestRows{n: 9}, nil
		}
		return &perfTestRows{n: 3}, nil
	})
	hints := map[string][]string{
		"AAPL":    {"US", "US", "us", "US"},
		"MSFT":    {"US", "US"},
		"0700.HK": {"HK", "HK", "hk"},
	}
	if _, err := db.perfBars(context.Background(), []string{"AAPL", "MSFT", "0700.HK"}, "2026-11-01", hints); err != nil {
		t.Fatal(err)
	}
	if len(seenQueries) != 2 {
		t.Fatalf("expected 2 market-grouped queries (HK + US), got %d: %v", len(seenQueries), seenQueries)
	}
	// HK batch: market="HK", symbol="0700.HK", from="2026-11-01" (3 args)
	if len(seenArgs[0]) != 3 || seenArgs[0][0].Value != "HK" {
		t.Fatalf("unexpected HK args: %#v", seenArgs[0])
	}
	// US batch: market="US", symbols=["AAPL","MSFT"], from="2026-11-01" (4 args)
	if len(seenArgs[1]) != 4 || seenArgs[1][0].Value != "US" {
		t.Fatalf("unexpected US args: %#v", seenArgs[1])
	}

	// Non-1054 DB error on perfBars must NOT retry 5-column query
	errCalls := 0
	dbErr := perfTestDB(t, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		errCalls++
		return nil, errors.New("connection refused")
	})
	if _, err := dbErr.perfBars(context.Background(), []string{"AAPL"}, "2026-11-01", hints); err == nil || errCalls != 1 {
		t.Fatalf("non-1054 error must not retry legacy query: err=%v calls=%d", err, errCalls)
	}
}

func TestPerfCacheSingleflightAndBatchEviction(t *testing.T) {
	perfMu.Lock()
	perfCache = map[string]perfCacheEntry{}
	perfMu.Unlock()

	var runs int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := perfCachedOrCompute(context.Background(), "sf-key", func(ctx context.Context) (map[string]interface{}, error) {
				atomic.AddInt32(&runs, 1)
				time.Sleep(25 * time.Millisecond)
				return map[string]interface{}{"ok": true}, nil
			})
			if err != nil || got["ok"] != true {
				t.Errorf("unexpected perf singleflight result: %v %v", got, err)
			}
			// Mutate returned map to ensure caller isolation under -race.
			got["callerMut"] = 1
		}()
	}
	wg.Wait()
	if atomic.LoadInt32(&runs) != 1 {
		t.Fatalf("expected 1 singleflight computation, got %d", runs)
	}

	// Verify batch eviction trims oldest batch without full wipe.
	perfMu.Lock()
	perfCache = map[string]perfCacheEntry{}
	base := time.Now()
	for i := 0; i < perfCacheMax; i++ {
		perfCache[fmt.Sprintf("p-%d", i)] = perfCacheEntry{
			at:   base.Add(time.Duration(i) * time.Millisecond),
			data: json.RawMessage(`{}`),
		}
	}
	evictPerfCacheLocked(base.Add(time.Second))
	gotLen := len(perfCache)
	_, oldestKept := perfCache["p-0"]
	_, newestKept := perfCache[fmt.Sprintf("p-%d", perfCacheMax-1)]
	perfMu.Unlock()
	if gotLen != perfCacheMax-perfCacheEvictBatch || oldestKept || !newestKept {
		t.Fatalf("unexpected perfCache batch eviction: len=%d oldestKept=%v newestKept=%v", gotLen, oldestKept, newestKept)
	}
}
