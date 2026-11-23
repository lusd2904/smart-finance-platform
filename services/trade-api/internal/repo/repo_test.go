package repo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"testing"
)

type repoState struct {
	ownerID     int64
	hasCredRow  bool
	hasIntent   bool
	rowsAffZero bool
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
		if c.st.hasIntent && c.st.rowsAffZero {
			return driver.RowsAffected(0), nil
		}
		c.st.hasIntent = true
		c.st.ownerID, _ = args[1].Value.(int64)
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

func (c *repoConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q := strings.ToUpper(query)
	switch {
	case strings.Contains(q, "FROM TRADE_ORDER_INTENT"):
		reqUID, _ := args[1].Value.(int64)
		if c.st.hasIntent && c.st.ownerID == reqUID {
			return &memRepoRows{cols: []string{"user_id"}, rows: [][]driver.Value{{c.st.ownerID}}}, nil
		}
		return &memRepoRows{cols: []string{"user_id"}}, nil
	case strings.Contains(q, "AUTO_TRADE_ENABLED"):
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

	s := rp.LoadSettings(ctx, 1)
	if !s.HasKeys || !s.AutoTradeEnabled {
		t.Fatalf("unexpected settings: %+v", s)
	}
	if err := rp.SaveAutoSettings(ctx, 1, false, 0.25, 0.15); err != nil {
		t.Fatal(err)
	}
	creds, err := rp.LoadCreds(ctx, 1)
	if err != nil || creds.AppKey != "ak" {
		t.Fatalf("LoadCreds failed: %+v err=%v", creds, err)
	}

	// Same user repeat write succeeds
	if err := rp.RecordOrderIntent(ctx, "ord-1", 1, "us", "aapl", "buy", "lo", 1, 100, "pending", "", "ok"); err != nil {
		t.Fatalf("same-user RecordOrderIntent should pass: %v", err)
	}
	// Cross-user collision returns error
	if err := rp.RecordOrderIntent(ctx, "ord-1", 2, "us", "aapl", "buy", "lo", 1, 100, "pending", "", "hijack"); err == nil {
		t.Fatal("cross-user client_order_id collision must fail")
	}
}
