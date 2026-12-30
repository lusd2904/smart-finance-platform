package heatsnap

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTencentCodeBJAnd920(t *testing.T) {
	cases := [][3]string{
		{"CN", "920001", "bj920001"},
		{"CN", "920001.BJ", "bj920001"},
		{"CN", "430047.BJ", "bj430047"},
		{"CN", "835185", "bj835185"},
		{"CN", "600519", "sh600519"},
		{"CN", "900901", "sh900901"},
		{"CN", "000001", "sz000001"},
	}
	for _, tc := range cases {
		if got := tencentCode(tc[0], tc[1]); got != tc[2] {
			t.Fatalf("tencentCode(%s,%s)=%q want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

type hsTxConnDriver struct {
	txStarted   int
	txCommitted int
	execCount   int
}

func (d *hsTxConnDriver) Connect(context.Context) (driver.Conn, error) { return &hsTxConn{d: d}, nil }
func (d *hsTxConnDriver) Driver() driver.Driver                        { return nil }

type hsTxConn struct{ d *hsTxConnDriver }

func (c *hsTxConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *hsTxConn) Close() error                        { return nil }
func (c *hsTxConn) Begin() (driver.Tx, error)           { return c.BeginTx(context.Background(), driver.TxOptions{}) }
func (c *hsTxConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.d.txStarted++
	return &hsTx{d: c.d}, nil
}
func (c *hsTxConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &hsEmptyRows{}, nil
}
func (c *hsTxConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.d.execCount++
	return driver.ResultNoRows, nil
}

type hsTx struct{ d *hsTxConnDriver }

func (t *hsTx) Commit() error {
	t.d.txCommitted++
	return nil
}
func (t *hsTx) Rollback() error { return nil }

type hsEmptyRows struct{}

func (hsEmptyRows) Columns() []string         { return nil }
func (hsEmptyRows) Close() error              { return nil }
func (hsEmptyRows) Next([]driver.Value) error { return io.EOF }

func TestSaveRowsSingleTx(t *testing.T) {
	d := &hsTxConnDriver{}
	db := sql.OpenDB(d)
	defer db.Close()

	rows := make([]*Row, 305)
	for i := range rows {
		rows[i] = &Row{Symbol: "600519", Name: "test", Last: 10, Prev: 9}
	}
	if err := saveRows(context.Background(), db, "CN", "2026-12-04", time.Now(), "CNY", rows); err != nil {
		t.Fatal(err)
	}
	if d.txStarted != 1 || d.txCommitted != 1 || d.execCount != 2 {
		t.Fatalf("expected 1 tx commit & 2 chunk execs, got %+v", d)
	}
}

func TestSinaGetRespectsContextCancel(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := sinaGet(ctx, srv.URL)
		errCh <- err
	}()

	<-started
	cancel()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected context cancel error from sinaGet")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sinaGet did not abort promptly when context was canceled")
	}
}

func TestFetchQuotesAndGenerateAnalysisRespectCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	t0 := time.Now()
	quotes := fetchQuotes(ctx, []string{"sh000001", "sz000001"})
	if len(quotes) != 0 {
		t.Fatalf("canceled fetchQuotes should return empty map, got %v", quotes)
	}
	if time.Since(t0) > time.Second {
		t.Fatalf("canceled fetchQuotes took too long: %s", time.Since(t0))
	}

	txt, src := generateAnalysis(ctx, nil, &Summary{Market: "CN", Label: "A股"})
	if txt != "" || src != "" {
		t.Fatalf("canceled generateAnalysis must short-circuit without template write, got src=%q len=%d", src, len(txt))
	}
}
