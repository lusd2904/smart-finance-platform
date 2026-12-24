package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

type signalTestConnector struct {
	queries []string
}

func (c *signalTestConnector) Connect(context.Context) (driver.Conn, error) {
	return signalTestConn{c: c}, nil
}
func (*signalTestConnector) Driver() driver.Driver { return nil }

type signalTestConn struct {
	c *signalTestConnector
}

func (signalTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (signalTestConn) Close() error                        { return nil }
func (signalTestConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }
func (cn signalTestConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	cn.c.queries = append(cn.c.queries, q)
	return driver.RowsAffected(1), nil
}

func TestReplaceDailyItemsBackticksSignal(t *testing.T) {
	conn := &signalTestConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	repo := &Repo{DB: db}
	err := repo.ReplaceDailyItems(context.Background(), 2, []DailyItem{
		{
			UserID: 101, TradeDate: "2026-12-25", Symbol: "NVDA", Market: "US",
			Name: "英伟达", Signal: "BUY", Score: 70.5, Confidence: 71,
			Reason: "test", Status: "listed", Side: "BUY", Quantity: 10, Price: 140.0,
		},
	})
	if err != nil {
		t.Fatalf("ReplaceDailyItems err: %v", err)
	}
	if len(conn.queries) != 2 {
		t.Fatalf("expected delete + insert queries, got %d: %v", len(conn.queries), conn.queries)
	}
	if !strings.Contains(conn.queries[1], "`signal`") {
		t.Fatalf("INSERT INTO quant_daily_list_item must backtick signal: %s", conn.queries[1])
	}
}
