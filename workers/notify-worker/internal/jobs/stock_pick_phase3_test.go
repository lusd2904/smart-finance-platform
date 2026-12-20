package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

type stockPickPhase3Connector struct {
	query string
	args  []driver.NamedValue
	err   error
	rows  [][]driver.Value
}

func (c *stockPickPhase3Connector) Connect(context.Context) (driver.Conn, error) {
	return &stockPickPhase3Conn{c}, nil
}
func (*stockPickPhase3Connector) Driver() driver.Driver { return nil }

type stockPickPhase3Conn struct{ c *stockPickPhase3Connector }

func (*stockPickPhase3Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*stockPickPhase3Conn) Close() error                        { return nil }
func (*stockPickPhase3Conn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *stockPickPhase3Conn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.c.query = q
	c.c.args = args
	if c.c.err != nil {
		return nil, c.c.err
	}
	return &stockPickPhase3Rows{rows: c.c.rows}, nil
}

type stockPickPhase3Rows struct {
	rows [][]driver.Value
	idx  int
}

func (*stockPickPhase3Rows) Columns() []string { return []string{"symbol", "value"} }
func (*stockPickPhase3Rows) Close() error      { return nil }
func (r *stockPickPhase3Rows) Next(dst []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dst, r.rows[r.idx])
	r.idx++
	return nil
}

func TestLoadPreviousPickHoldingsSkipsEmptyAndUsesItemMarketExists(t *testing.T) {
	c := &stockPickPhase3Connector{rows: [][]driver.Value{{"HELD", 0.2}}}
	db := sql.OpenDB(c)
	defer db.Close()
	got := (&Service{db: db}).loadPreviousPickHoldings(context.Background(), "US", "2026-12-16")
	if got["HELD"] != 0.2 {
		t.Fatalf("got %#v", got)
	}
	if strings.Count(c.query, "status IN ('ok','partial')") != 3 || strings.Contains(c.query, "'empty'") {
		t.Fatalf("bad status filter: %s", c.query)
	}
	if strings.Count(c.query, "EXISTS (SELECT 1 FROM market_stock_pick_item pi") != 2 {
		t.Fatalf("missing EXISTS: %s", c.query)
	}
	if len(c.args) != 6 || c.args[0].Value != "US" || c.args[1].Value != "US" || c.args[2].Value != "US" || c.args[3].Value != "2026-12-16" || c.args[4].Value != "US" || c.args[5].Value != "US" {
		t.Fatalf("args %#v", c.args)
	}
}

func TestUpcomingEarningsRiskAndCaps(t *testing.T) {
	c := &stockPickPhase3Connector{rows: [][]driver.Value{{"AAPL", "2026-12-19"}}}
	db := sql.OpenDB(c)
	defer db.Close()
	s := &Service{db: db}
	got := s.loadUpcomingEarningsRiskSymbols(context.Background(), "US", []string{"AAPL"}, "2026-12-17")
	if got["AAPL"] != "2026-12-19" || c.args[0].Value != "2026-12-17" || c.args[1].Value != "2026-12-19" {
		t.Fatalf("earnings %#v query=%s args=%#v", got, c.query, c.args)
	}
	rows := []map[string]interface{}{{"symbol": "AAPL", "market": "US", "tags": []string{}, "riskWarning": "无", "metrics": map[string]interface{}{"liquidityAvg20": 4_000_000.0}}}
	if n := applyPickRiskCaps(rows, got, "US"); n != 1 {
		t.Fatalf("count %d", n)
	}
	m := rows[0]["metrics"].(map[string]interface{})
	if floatFrom(m["maxTargetWeightCap"]) != 0.10 || m["liquidityCapped"] != true || rows[0]["upcomingEarningsRisk"] != true {
		t.Fatalf("row %#v", rows[0])
	}
	if !strings.Contains(rows[0]["indicatorReview"].(string), "财报临近控仓") || !strings.Contains(rows[0]["riskWarning"].(string), "未来2日内临近财报披露") {
		t.Fatalf("metadata %#v", rows[0])
	}
}

func TestUpcomingEarningsRiskMissingTableDegradesToEmpty(t *testing.T) {
	c := &stockPickPhase3Connector{err: &mysql.MySQLError{Number: 1146, Message: "missing"}}
	db := sql.OpenDB(c)
	defer db.Close()
	if got := (&Service{db: db}).loadUpcomingEarningsRiskSymbols(context.Background(), "US", []string{"AAPL"}, "2026-12-17"); len(got) != 0 {
		t.Fatalf("got %#v", got)
	}
}
