package repo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

type repoState struct {
	ownerID       int64
	hasCredRow    bool
	hasIntent     bool
	rowsAffZero   bool
	failSettings  bool
	exitRows      []driver.Value
	exitErr       error
	exitQueryUser int64
}

type repoConnector struct{ st *repoState }

func (c *repoConnector) Connect(context.Context) (driver.Conn, error) {
	return &repoConn{st: c.st}, nil
}
func (c *repoConnector) Driver() driver.Driver { return nil }

type repoConn struct{ st *repoState }

func (c *repoConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *repoConn) Close() error                        { return nil }
func (c *repoConn) Begin() (driver.Tx, error)           { return nil, nil }

func (c *repoConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	q := strings.ToUpper(query)
	if strings.Contains(q, "INSERT INTO TRADE_ORDER_INTENT") {
		if !strings.Contains(q, "ON DUPLICATE KEY UPDATE") && c.st.hasIntent {
			return nil, fmt.Errorf("Error 1062 (23000): Duplicate entry")
		}
		if c.st.hasIntent && c.st.rowsAffZero {
			return driver.RowsAffected(0), nil
		}
		c.st.hasIntent = true
		c.st.ownerID, _ = args[1].Value.(int64)
		return driver.RowsAffected(1), nil
	}
	if strings.Contains(q, "UPDATE TRADE_ORDER_INTENT") {
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

func (c *repoConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q := strings.ToUpper(query)
	if strings.Contains(q, "FROM QUANT_POSITION_EXIT_STATE") {
		uid, _ := args[0].Value.(int64)
		c.st.exitQueryUser = uid
		if c.st.exitErr != nil {
			return nil, c.st.exitErr
		}
		rows := &memRepoRows{cols: []string{"market", "symbol", "entry_date", "entry_price", "high_water_mark", "tp_stage", "last_atr", "trailing_stop_price", "update_time"}}
		if c.st.exitRows != nil {
			rows.rows = [][]driver.Value{c.st.exitRows}
		}
		return rows, nil
	}
	switch {
	case strings.Contains(q, "FROM TRADE_ORDER_INTENT"):
		reqUID, _ := args[1].Value.(int64)
		if c.st.hasIntent && c.st.ownerID == reqUID {
			return &memRepoRows{cols: []string{"user_id"}, rows: [][]driver.Value{{c.st.ownerID}}}, nil
		}
		return &memRepoRows{cols: []string{"user_id"}}, nil
	case strings.Contains(q, "AUTO_TRADE_ENABLED"):
		if c.st.failSettings {
			return nil, fmt.Errorf("simulated db connection lost")
		}
		if !c.st.hasCredRow {
			return &memRepoRows{cols: []string{"app_key", "access_token", "auto_trade_enabled", "daily_buy_ratio", "max_symbol_position_pct"}}, nil
		}
		return &memRepoRows{
			cols: []string{"app_key", "access_token", "auto_trade_enabled", "daily_buy_ratio", "max_symbol_position_pct"},
			rows: [][]driver.Value{{"ak", "tok", "1", 0.5, 0.2}},
		}, nil
	default:
		if !c.st.hasCredRow {
			return &memRepoRows{cols: []string{"app_key", "app_secret", "access_token", "region"}}, nil
		}
		return &memRepoRows{
			cols: []string{"app_key", "app_secret", "access_token", "region"},
			rows: [][]driver.Value{{"ak", "as", "tok", "us"}},
		}, nil
	}
}

type memRepoRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *memRepoRows) Columns() []string { return r.cols }
func (r *memRepoRows) Close() error      { return nil }
func (r *memRepoRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestRepoSettingsAndOrderIntentIsolation(t *testing.T) {
	st := &repoState{hasCredRow: true, hasIntent: true, ownerID: 1, rowsAffZero: true}
	db := sql.OpenDB(&repoConnector{st: st})
	defer db.Close()

	rp := &Repo{DB: db, AppEnv: "dev"}
	ctx := context.Background()

	s, err := rp.LoadSettings(ctx, 1)
	if err != nil || !s.HasKeys || !s.AutoTradeEnabled {
		t.Fatalf("unexpected settings: %+v err=%v", s, err)
	}
	st.failSettings = true
	if _, err := rp.LoadSettings(ctx, 1); err == nil {
		t.Fatal("LoadSettings DB error must propagate fail-closed")
	}
	st.failSettings = false

	if err := rp.SaveAutoSettings(ctx, 1, false, 0.25, 0.15); err != nil {
		t.Fatal(err)
	}
	creds, err := rp.LoadCreds(ctx, 1)
	if err != nil || creds.AppKey != "ak" {
		t.Fatalf("LoadCreds failed: %+v err=%v", creds, err)
	}

	// Same user repeat write succeeds on RecordOrderIntent
	if err := rp.RecordOrderIntent(ctx, "ord-1", 1, "us", "aapl", "buy", "lo", 1, 100, "pending", "", "ok"); err != nil {
		t.Fatalf("same-user RecordOrderIntent should pass: %v", err)
	}
	// Cross-user collision returns error
	if err := rp.RecordOrderIntent(ctx, "ord-1", 2, "us", "aapl", "buy", "lo", 1, 100, "pending", "", "hijack"); err == nil {
		t.Fatal("cross-user client_order_id collision must fail")
	}
	// Strict CreatePendingOrderIntent rejects any duplicate without overwriting
	if err := rp.CreatePendingOrderIntent(ctx, "ord-1", 1, "us", "aapl", "buy", "lo", 1, 100, "dup"); err == nil {
		t.Fatal("CreatePendingOrderIntent must fail on duplicate without overwrite")
	}
	st.hasIntent = false
	if err := rp.CreatePendingOrderIntent(ctx, "ord-new", 1, "us", "aapl", "buy", "lo", 1, 100, "init"); err != nil {
		t.Fatalf("CreatePendingOrderIntent fresh insert failed: %v", err)
	}
	if err := rp.UpdateOrderIntent(ctx, "ord-new", 1, "submitted", "B-1", "ok"); err != nil {
		t.Fatalf("UpdateOrderIntent failed: %v", err)
	}
}

func TestListPositionExitStatesTenantIsolationAndMissingTable(t *testing.T) {
	st := &repoState{exitRows: []driver.Value{"US", "AAPL", "2026-12-01", 100.0, 110.0, int64(1), 2.5, 105.0, time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)}}
	db := sql.OpenDB(&repoConnector{st: st})
	defer db.Close()
	rp := &Repo{DB: db}
	items, err := rp.ListPositionExitStates(context.Background(), 42)
	if err != nil || len(items) != 1 {
		t.Fatalf("ListPositionExitStates items=%+v err=%v", items, err)
	}
	if st.exitQueryUser != 42 || items[0].Symbol != "AAPL" || items[0].TPStage != 1 {
		t.Fatalf("tenant filtering or scan incorrect: uid=%d items=%+v", st.exitQueryUser, items)
	}
	if _, err := rp.ListPositionExitStates(context.Background(), 0); err == nil {
		t.Fatal("non-positive userID must fail closed")
	}
	st.exitErr = &mysql.MySQLError{Number: 1146, Message: "Table 'db.quant_position_exit_state' doesn't exist"}
	items, err = rp.ListPositionExitStates(context.Background(), 42)
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("missing table must return empty slice, items=%v err=%v", items, err)
	}
	st.exitErr = fmt.Errorf("connection reset")
	if _, err := rp.ListPositionExitStates(context.Background(), 42); err == nil || err.Error() != "connection reset" {
		t.Fatalf("non-1146 errors must propagate, got %v", err)
	}
}
