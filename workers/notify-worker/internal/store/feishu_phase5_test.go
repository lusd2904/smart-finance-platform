package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

type falsificationTestState struct {
	missingTable      bool
	alerted           bool
	unsubscribedCount int
	emptyWatchlist    bool
	queries           []string
	updates           int
}

type falsificationTestConnector falsificationTestConn

func (c falsificationTestConnector) Connect(context.Context) (driver.Conn, error) {
	return falsificationTestConn(c), nil
}
func (c falsificationTestConnector) Driver() driver.Driver { return falsificationTestDriver{} }

type falsificationTestDriver struct{}

func (falsificationTestDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("use connector")
}

type falsificationTestConn struct{ state *falsificationTestState }

func (c falsificationTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c falsificationTestConn) Close() error                        { return nil }
func (c falsificationTestConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c falsificationTestConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.state.queries = append(c.state.queries, query)
	switch {
	case strings.Contains(query, "FROM market_stock_pick_falsification"):
		if c.state.missingTable {
			return nil, errors.New("Error 1146: Table doesn't exist")
		}
		if c.state.alerted {
			return &falsificationTestRows{cols: []string{"id", "market", "symbol", "check_date", "trigger_metric", "trigger_op", "trigger_threshold", "actual_value", "reason"}}, nil
		}
		return &falsificationTestRows{cols: []string{"id", "market", "symbol", "check_date", "trigger_metric", "trigger_op", "trigger_threshold", "actual_value", "reason"}, rows: [][]driver.Value{{int64(8), "US", "NVDA", "2026-12-22", "momentum", "<", float64(30), float64(22), "动量跌破阈值"}}}, nil
	case strings.Contains(query, "FROM plat_feishu_subscription"):
		return &falsificationTestRows{cols: []string{"sub_id", "user_id", "personal_enabled", "group_enabled", "personal_webhook", "group_webhook"}, rows: [][]driver.Value{{int64(1), int64(7), "1", "0", "https://open.feishu.cn/open-apis/bot/v2/hook/test", ""}}}, nil
	case strings.Contains(query, "FROM market_watchlist"):
		if c.state.emptyWatchlist {
			return &falsificationTestRows{cols: []string{"market", "symbol"}}, nil
		}
		return &falsificationTestRows{cols: []string{"market", "symbol"}, rows: [][]driver.Value{{"US", "NVDA"}}}, nil
	default:
		return &falsificationTestRows{}, nil
	}
}
func (c falsificationTestConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "UPDATE market_stock_pick_falsification SET alerted=2") {
		c.state.unsubscribedCount++
		c.state.alerted = true
		return falsificationTestResult(1), nil
	}
	if strings.Contains(query, "UPDATE market_stock_pick_falsification SET alerted=1") {
		c.state.updates++
		if c.state.alerted {
			return falsificationTestResult(0), nil
		}
		c.state.alerted = true
		return falsificationTestResult(1), nil
	}
	if strings.Contains(query, "SET alerted=0") {
		c.state.alerted = false
	}
	return falsificationTestResult(1), nil
}

type falsificationTestRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r falsificationTestRows) Columns() []string { return r.cols }
func (r falsificationTestRows) Close() error      { return nil }
func (r *falsificationTestRows) Next(dst []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dst, r.rows[r.idx])
	r.idx++
	return nil
}

type falsificationTestResult int64

func (r falsificationTestResult) LastInsertId() (int64, error) { return 0, nil }
func (r falsificationTestResult) RowsAffected() (int64, error) { return int64(r), nil }

func openFalsificationTestDB(state *falsificationTestState) *sql.DB {
	db := sql.OpenDB(falsificationTestConnector{state: state})
	db.SetMaxOpenConns(1)
	return db
}

func TestBuildFalsificationAlertCard(t *testing.T) {
	card := buildFalsificationAlertCard([]falsificationAlertItem{{Symbol: "NVDA", Market: "US", Metric: "momentum", Operator: "<", Threshold: sql.NullFloat64{Float64: 30, Valid: true}, Actual: sql.NullFloat64{Float64: 22, Valid: true}, Reason: sql.NullString{String: "动量跌破阈值", Valid: true}}})
	header := card["card"].(map[string]interface{})["header"].(map[string]interface{})
	if header["template"] != "orange" {
		t.Fatalf("expected orange card: %#v", header)
	}
	body := card["card"].(map[string]interface{})["elements"].([]map[string]interface{})[0]["text"].(map[string]interface{})["content"].(string)
	for _, want := range []string{"NVDA/US", "momentum", "30", "22", "动量跌破阈值"} {
		if !strings.Contains(body, want) {
			t.Errorf("card body missing %q: %s", want, body)
		}
	}
}

func TestPushFalsificationAlertsClaimsAndDeduplicates(t *testing.T) {
	state := &falsificationTestState{}
	db := openFalsificationTestDB(state)
	defer db.Close()
	sends := 0
	sender := func(context.Context, string, map[string]interface{}) (bool, string) { sends++; return true, "ok" }
	first, err := pushFalsificationAlertsWithSender(context.Background(), db, sender)
	if err != nil || first != 1 {
		t.Fatalf("first push = %d, %v", first, err)
	}
	second, err := pushFalsificationAlertsWithSender(context.Background(), db, sender)
	if err != nil || second != 0 || sends != 1 || state.updates != 1 {
		t.Fatalf("duplicate push = %d, err=%v sends=%d claims=%d", second, err, sends, state.updates)
	}
}

func TestPushFalsificationAlertsMissingTableIsNoop(t *testing.T) {
	db := openFalsificationTestDB(&falsificationTestState{missingTable: true})
	defer db.Close()
	if got, err := pushFalsificationAlertsWithSender(context.Background(), db, func(context.Context, string, map[string]interface{}) (bool, string) {
		t.Fatal("sender called for missing table")
		return false, ""
	}); got != 0 || err != nil {
		t.Fatalf("missing table result = %d, %v", got, err)
	}
}

func TestPushFalsificationAlertsMarksUnsubscribedAsAlerted2(t *testing.T) {
	state := &falsificationTestState{emptyWatchlist: true}
	db := openFalsificationTestDB(state)
	defer db.Close()
	sent, err := pushFalsificationAlertsWithSender(context.Background(), db, func(context.Context, string, map[string]interface{}) (bool, string) {
		t.Fatal("sender must not be called when no subscriber watches symbol")
		return false, ""
	})
	if err != nil || sent != 0 {
		t.Fatalf("expected sent=0 err=nil, got sent=%d err=%v", sent, err)
	}
	if state.unsubscribedCount != 1 {
		t.Fatalf("expected unsubscribed falsification row marked alerted=2 to prevent LIMIT 50 starvation, got count=%d", state.unsubscribedCount)
	}
}
