package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
)

type mrInsertConnector struct {
	execQuery string
	execArgs  []driver.NamedValue
}

func (c *mrInsertConnector) Connect(context.Context) (driver.Conn, error) {
	return &mrInsertConn{c: c}, nil
}
func (c *mrInsertConnector) Driver() driver.Driver { return nil }

type mrInsertConn struct{ c *mrInsertConnector }

func (c *mrInsertConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *mrInsertConn) Close() error                        { return nil }
func (c *mrInsertConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }
func (c *mrInsertConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	return &mrEmptyRows{}, nil
}
func (c *mrInsertConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.c.execQuery = q
	c.c.execArgs = args
	return driver.RowsAffected(1), nil
}

type mrEmptyRows struct{}

func (r *mrEmptyRows) Columns() []string         { return []string{"review_id"} }
func (r *mrEmptyRows) Close() error              { return nil }
func (r *mrEmptyRows) Next([]driver.Value) error { return io.EOF }

func TestUpsertMarketReviewInsertOmitsCreateTime(t *testing.T) {
	conn := &mrInsertConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	_, err := svc.upsertMarketReview(
		context.Background(),
		"US",
		map[string]interface{}{"tradeDate": "2026-12-24"},
		map[string]interface{}{
			"title": "标题", "stance": "偏多", "score": 68, "summary": "摘要",
			"index_review": "指数", "news_review": "资讯", "sentiment_review": "舆情",
			"outlook": "关注", "risk_warning": "风险",
		},
		"ai", "gpt-test", nil, nil,
	)
	if err != nil {
		t.Fatalf("upsertMarketReview err: %v", err)
	}
	if strings.Contains(conn.execQuery, "create_time") {
		t.Fatalf("INSERT must not reference nonexistent create_time column: %s", conn.execQuery)
	}
	if len(conn.execArgs) != 16 {
		t.Fatalf("expected 16 INSERT args, got %d", len(conn.execArgs))
	}
}
