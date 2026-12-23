package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"
)

type listingsSQLDriver struct {
	execQueries []string
	argCounts   []int
}

func (d *listingsSQLDriver) Connect(context.Context) (driver.Conn, error) {
	return &listingsSQLConn{d: d}, nil
}
func (d *listingsSQLDriver) Driver() driver.Driver { return nil }

type listingsSQLConn struct{ d *listingsSQLDriver }

func (c *listingsSQLConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *listingsSQLConn) Close() error                        { return nil }
func (c *listingsSQLConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *listingsSQLConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.d.execQueries = append(c.d.execQueries, query)
	c.d.argCounts = append(c.d.argCounts, len(args))
	return driver.RowsAffected(int64(len(args) / 4)), nil
}

func TestUpsertListedRowsUsesTrueMultiValueBatchInsert(t *testing.T) {
	drv := &listingsSQLDriver{}
	db := sql.OpenDB(drv)
	defer db.Close()
	svc := &Service{db: db}

	rows := make([]map[string]string, 0, 850)
	for i := 0; i < 850; i++ {
		rows = append(rows, map[string]string{
			"symbol": fmt.Sprintf("SYM%04d", i),
			"name":   "",
			"market": "US",
		})
	}
	// Duplicate must be deduped before chunking.
	rows = append(rows, map[string]string{"symbol": "SYM0000", "name": "dup", "market": "US"})

	res, err := svc.upsertListedRows(context.Background(), rows)
	if err != nil {
		t.Fatal(err)
	}
	if res["fetched"] != 850 || res["affected"] != 850 {
		t.Fatalf("unexpected result: %+v", res)
	}
	// 850 unique rows / chunk 400 -> exactly 3 multi-value INSERT statements (400, 400, 50).
	if len(drv.execQueries) != 3 {
		t.Fatalf("expected 3 batched INSERTs, got %d", len(drv.execQueries))
	}
	if drv.argCounts[0] != 1600 || drv.argCounts[1] != 1600 || drv.argCounts[2] != 200 {
		t.Fatalf("unexpected arg counts: %v", drv.argCounts)
	}
	if !strings.Contains(drv.execQueries[0], "VALUES (?, ?, ?, ?, '1', NOW()),(?, ?, ?, ?, '1', NOW())") {
		t.Fatalf("expected multi-value VALUES (...),(...) SQL, got: %.160s", drv.execQueries[0])
	}
}
