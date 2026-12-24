package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type reviewTestConnector struct {
	query func(string, []driver.NamedValue) (driver.Rows, error)
}

func (c reviewTestConnector) Connect(context.Context) (driver.Conn, error) {
	return reviewTestConn(c), nil
}
func (c reviewTestConnector) Driver() driver.Driver { return nil }

type reviewTestConn struct {
	query func(string, []driver.NamedValue) (driver.Rows, error)
}

func (c reviewTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c reviewTestConn) Close() error                        { return nil }
func (c reviewTestConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }
func (c reviewTestConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(q, args)
}

type reviewTestRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *reviewTestRows) Columns() []string { return r.cols }
func (r *reviewTestRows) Close() error      { return nil }
func (r *reviewTestRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestListReviewLatestAndHistorySchema(t *testing.T) {
	var seen []string
	at := time.Date(2026, 12, 24, 16, 35, 0, 0, time.UTC)
	db := sql.OpenDB(reviewTestConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		seen = append(seen, q)
		for _, bad := range []string{"heat_score", "index_change_pct", "status", "message"} {
			if strings.Contains(q, bad) {
				t.Fatalf("review query references nonexistent column %q: %s", bad, q)
			}
		}
		return &reviewTestRows{
			cols: []string{
				"review_id", "market", "trade_date", "title", "stance", "score", "summary",
				"index_review", "news_review", "sentiment_review", "outlook", "risk_warning",
				"source", "model_name", "analysis_time",
			},
			rows: [][]driver.Value{{
				int64(10), "US", "2026-12-24", nil, "偏多", nil, "摘要",
				"指数解读", "资讯解读", "舆情解读", "次日关注", "风险提示",
				"ai", "gpt-test", at,
			}},
		}, nil
	}})
	defer db.Close()

	storeDB := &DB{sql: db}
	latest, err := storeDB.ListReviewLatest(context.Background())
	if err != nil {
		t.Fatalf("ListReviewLatest err: %v", err)
	}
	if len(latest) != 1 || latest[0]["marketLabel"] != "美股" || latest[0]["title"] != nil || latest[0]["score"] != nil || latest[0]["indexReview"] != "指数解读" || latest[0]["riskWarning"] != "风险提示" {
		t.Fatalf("unexpected latest row: %#v", latest)
	}
	hist, err := storeDB.ListReviewHistory(context.Background(), "hk", 20)
	if err != nil {
		t.Fatalf("ListReviewHistory err: %v", err)
	}
	if len(hist) != 1 || len(seen) != 2 {
		t.Fatalf("unexpected history=%#v queries=%d", hist, len(seen))
	}
}

func TestDailyListLatestAndScanRunDetailBacktickSignal(t *testing.T) {
	var seen []string
	scanDate := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	tradeDate := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	db := sql.OpenDB(reviewTestConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		seen = append(seen, q)
		switch {
		case strings.Contains(q, "FROM quant_daily_list WHERE user_id = ?"):
			return &reviewTestRows{
				cols: []string{"list_id", "scan_date", "trade_date", "profile", "status", "auto_enabled", "item_count", "message", "create_time", "update_time"},
				rows: [][]driver.Value{{int64(2), scanDate, tradeDate, "balanced", "open", "1", int64(1), "ok", scanDate, tradeDate}},
			}, nil
		case strings.Contains(q, "FROM quant_daily_list_item WHERE list_id = ?"):
			if !strings.Contains(q, "`signal`") {
				t.Fatalf("daily list item query must backtick signal: %s", q)
			}
			return &reviewTestRows{
				cols: []string{"item_id", "symbol", "market", "name", "signal", "score", "confidence", "reason", "selected", "auto_trade", "status", "side", "quantity", "price", "order_id", "error"},
				rows: [][]driver.Value{{int64(11), "NVDA", "US", "英伟达", "BUY", 70.5, int64(71), "动量", "1", "1", "submitted", "BUY", int64(10), 140.5, "OID-1", nil}},
			}, nil
		case strings.Contains(q, "FROM quant_strategy_run WHERE run_id = ?"):
			return &reviewTestRows{
				cols: []string{"run_id", "cycle_id", "strategy_profile", "symbols_count", "signal_count", "create_time"},
				rows: [][]driver.Value{{int64(9), "cyc-1", "balanced", int64(1), int64(1), tradeDate}},
			}, nil
		case strings.Contains(q, "FROM quant_strategy_signal WHERE run_id = ?"):
			if !strings.Contains(q, "`signal`") {
				t.Fatalf("strategy signal query must backtick signal: %s", q)
			}
			return &reviewTestRows{
				cols: []string{"symbol", "signal", "score", "confidence", "reason", "factor_json"},
				rows: [][]driver.Value{{"NVDA", "BUY", 70.5, int64(71), "ok", "{}"}},
			}, nil
		default:
			return nil, errors.New("unexpected query: " + q)
		}
	}})
	defer db.Close()

	storeDB := &DB{sql: db}
	out, err := storeDB.DailyListLatest(context.Background(), 101)
	if err != nil {
		t.Fatalf("DailyListLatest err: %v", err)
	}
	items := out["list"].(map[string]interface{})["items"].([]map[string]interface{})
	if len(items) != 1 || items[0]["quantity"] != int64(10) || items[0]["price"] != 140.5 || items[0]["orderId"] != "OID-1" || items[0]["error"] != nil {
		t.Fatalf("unexpected daily list items: %#v", items)
	}
	detail, err := storeDB.ScanRunDetail(context.Background(), 101, true, "9")
	if err != nil {
		t.Fatalf("ScanRunDetail err: %v", err)
	}
	if detail["opportunityCount"] != 1 || len(seen) != 4 {
		t.Fatalf("unexpected scan run detail=%#v queries=%d", detail, len(seen))
	}
}

func TestListFinanceBriefingsConvertsUTCToBeijingTime(t *testing.T) {
	genUTC := time.Date(2026, 12, 24, 17, 15, 0, 0, time.UTC)
	expUTC := time.Date(2026, 12, 24, 18, 45, 0, 0, time.UTC)
	db := sql.OpenDB(reviewTestConnector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		return &reviewTestRows{
			cols: []string{"id", "market", "briefing_type", "headline", "summary", "source_name", "source_link", "payload_json", "generated_at", "expires_at"},
			rows: [][]driver.Value{{int64(1), "CN", "market-news", "标题", "摘要", "Google News RSS", nil, nil, genUTC, expUTC}},
		}, nil
	}})
	defer db.Close()

	items, err := (&DB{sql: db}).ListFinanceBriefings(context.Background(), "CN", "", 10)
	if err != nil {
		t.Fatalf("ListFinanceBriefings err: %v", err)
	}
	if len(items) != 1 || items[0]["generatedAt"] != "2026-12-25 01:15:00" || items[0]["expiresAt"] != "2026-12-25 02:45:00" {
		t.Fatalf("expected Beijing time (+8h), got %#v", items)
	}
}

func TestLatestWatchlistAnalysisBatchUsesCoveringSubqueryJoin(t *testing.T) {
	var sawQuery string
	db := sql.OpenDB(reviewTestConnector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		sawQuery = q
		return &reviewTestRows{
			cols: []string{
				"analysis_id", "symbol", "market", "price", "change_percent", "stance", "recommendation", "confidence",
				"summary", "indicator_review", "news_review", "sentiment_review", "operation_advice", "risk_warning",
				"news_json", "sentiment_json", "analysis_time", "source", "model_name",
			},
			rows: [][]driver.Value{{
				int64(99), "AAPL", "US", 225.5, 1.25, "偏多", "关注", int64(80),
				"摘要", "指标", "资讯", "舆情", "操作", "风险",
				"[]", "{}", time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), "ai", "deepseek",
			}},
		}, nil
	}})
	defer db.Close()

	res, err := (&DB{sql: db}).LatestWatchlistAnalysisBatch(context.Background(), 7)
	if err != nil {
		t.Fatalf("LatestWatchlistAnalysisBatch err: %v", err)
	}
	if !strings.Contains(sawQuery, "JOIN market_watchlist_analysis a ON a.analysis_id = latest.analysis_id") {
		t.Fatalf("expected covering subquery + PK join query, got: %s", sawQuery)
	}
	if res["AAPL|US"]["price"] != 225.5 {
		t.Fatalf("unexpected batch result: %#v", res)
	}
}

func TestFactorSnapshotOverviewAggregatesCounts(t *testing.T) {
	db := sql.OpenDB(reviewTestConnector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		return &reviewTestRows{
			cols: []string{"symbol", "market", "as_of", "score_total", "risk_level", "trend_direction", "alpha101_count", "alpha158_count", "alpha_json", "create_time"},
			rows: [][]driver.Value{
				{"NVDA", "US", "2026-12-24", 82.0, "medium", "up", int64(45), int64(120), "{}", time.Date(2026, 12, 24, 22, 0, 0, 0, time.UTC)},
				{"AAPL", "US", "2026-12-23", 74.0, "low", "up", int64(40), int64(110), "{}", time.Date(2026, 12, 23, 22, 0, 0, 0, time.UTC)},
			},
		}, nil
	}})
	defer db.Close()

	ov, err := (&DB{sql: db}).FactorSnapshotOverview(context.Background(), 80)
	if err != nil {
		t.Fatalf("FactorSnapshotOverview err: %v", err)
	}
	if ov["asOf"] != "2026-12-24" || ov["count"] != 2 || ov["alpha101Total"] != int64(85) || ov["alpha158Total"] != int64(230) {
		t.Fatalf("unexpected overview aggregate: %#v", ov)
	}
}
