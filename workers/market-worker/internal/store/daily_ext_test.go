package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/kline"
)

func TestUpsertDailyBarsCNTurnoverMultiplies100(t *testing.T) {
	db := newMemDailyDB()
	rows := []kline.Row{
		{Symbol: "600519", Market: "CN", TradeDate: "2026-12-04", Close: 1500, Volume: 1000, Turnover: 0},
		{Symbol: "688981.SH", Market: "CN", TradeDate: "2026-12-04", Close: 90, Volume: 50000, Turnover: 0},
		{Symbol: "689009", Market: "CN", TradeDate: "2026-12-04", Close: 45, Volume: 20000, Turnover: 0},
		{Symbol: "AAPL", Market: "US", TradeDate: "2026-12-04", Close: 200, Volume: 1000, Turnover: 0},
	}
	if _, err := upsertDailyBars(context.Background(), db, rows); err != nil {
		t.Fatal(err)
	}
	cn := db.rows[dailyKey("600519", "2026-12-04")]
	if math.Abs(cn.Turnover-1500*1000*100) > 1e-6 {
		t.Fatalf("CN main-board fallback turnover=%v want %v", cn.Turnover, 1500*1000*100.0)
	}
	star688 := db.rows[dailyKey("688981.SH", "2026-12-04")]
	if math.Abs(star688.Turnover-90*50000) > 1e-6 {
		t.Fatalf("CN STAR 688 fallback turnover must not multiply by 100: got %v want %v", star688.Turnover, 90*50000.0)
	}
	star689 := db.rows[dailyKey("689009", "2026-12-04")]
	if math.Abs(star689.Turnover-45*20000) > 1e-6 {
		t.Fatalf("CN STAR 689 fallback turnover must not multiply by 100: got %v want %v", star689.Turnover, 45*20000.0)
	}
	us := db.rows[dailyKey("AAPL", "2026-12-04")]
	if math.Abs(us.Turnover-200*1000) > 1e-6 {
		t.Fatalf("US fallback turnover=%v want %v", us.Turnover, 200*1000.0)
	}
}

func TestTruncateNoteAndContentRuneSafe(t *testing.T) {
	s := strings.Repeat("沪深港", 500)
	gotNote := truncateNote(s)
	if !utf8.ValidString(gotNote) || utf8.RuneCountInString(gotNote) != 1000 {
		t.Fatalf("truncateNote runes=%d valid=%v", utf8.RuneCountInString(gotNote), utf8.ValidString(gotNote))
	}
	gotContent := truncateRunesContent(s, 12)
	if !utf8.ValidString(gotContent) || utf8.RuneCountInString(gotContent) != 12 {
		t.Fatalf("truncateRunesContent runes=%d valid=%v", utf8.RuneCountInString(gotContent), utf8.ValidString(gotContent))
	}
}

type splitFakeDriver struct {
	lockVal      int64
	eventStatus  string
	txStarted    int
	txCommitted  int
	txRolledBack int
	queries      []string
	execs        []string
}

func (d *splitFakeDriver) Connect(context.Context) (driver.Conn, error) {
	return &splitFakeConn{d: d}, nil
}
func (d *splitFakeDriver) Driver() driver.Driver { return nil }

type splitFakeConn struct{ d *splitFakeDriver }

func (c *splitFakeConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *splitFakeConn) Close() error                        { return nil }
func (c *splitFakeConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *splitFakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.d.txStarted++
	return &splitFakeTx{d: c.d}, nil
}
func (c *splitFakeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.queries = append(c.d.queries, query)
	if strings.Contains(query, "GET_LOCK") {
		return &splitRows{cols: []string{"l"}, rows: [][]driver.Value{{c.d.lockVal}}}, nil
	}
	if strings.Contains(query, "SELECT status FROM market_split_event") {
		if c.d.eventStatus == "" {
			return &splitRows{cols: []string{"status"}}, nil
		}
		return &splitRows{cols: []string{"status"}, rows: [][]driver.Value{{c.d.eventStatus}}}, nil
	}
	if strings.Contains(query, "SELECT COUNT(*)") {
		return &splitRows{cols: []string{"c"}, rows: [][]driver.Value{{int64(0)}}}, nil
	}
	return &splitRows{cols: []string{"x"}}, nil
}
func (c *splitFakeConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.d.execs = append(c.d.execs, query)
	return driver.RowsAffected(2), nil
}

type splitFakeTx struct{ d *splitFakeDriver }

func (t *splitFakeTx) Commit() error {
	t.d.txCommitted++
	return nil
}
func (t *splitFakeTx) Rollback() error {
	t.d.txRolledBack++
	return nil
}

type splitRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *splitRows) Columns() []string { return r.cols }
func (r *splitRows) Close() error      { return nil }
func (r *splitRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestSplitAdjustLockAndApplyTxIdempotency(t *testing.T) {
	d := &splitFakeDriver{lockVal: 0}
	db := sql.OpenDB(d)
	defer db.Close()
	svc := &Service{db: db}

	// Lock busy -> skipped without running job
	out, err := svc.SplitAdjust(context.Background(), map[string]any{"dryRun": false})
	if err != nil {
		t.Fatal(err)
	}
	if out["skipped"] != "locked" {
		t.Fatalf("expected skipped=locked when GET_LOCK=0, got %+v", out)
	}

	// Idempotent check FOR UPDATE skips already applied event inside single tx
	d2 := &splitFakeDriver{eventStatus: "applied"}
	db2 := sql.OpenDB(d2)
	defer db2.Close()
	svc2 := &Service{db: db2}
	n, already, err := svc2.applySplitAndRecord(context.Background(), 1, "US", "AAPL", splitEv{Ex: "2020-08-31", Ratio: 4}, "yahoo+db", "ok")
	if err != nil || !already || n != 0 || len(d2.execs) != 0 {
		t.Fatalf("expected idempotent skip, n=%d already=%v err=%v execs=%v", n, already, err, d2.execs)
	}

	// Fresh apply commits backup + update + applied event in single tx
	d3 := &splitFakeDriver{eventStatus: ""}
	db3 := sql.OpenDB(d3)
	defer db3.Close()
	svc3 := &Service{db: db3}
	n3, already3, err := svc3.applySplitAndRecord(context.Background(), 1, "US", "AAPL", splitEv{Ex: "2020-08-31", Ratio: 4}, "yahoo+db", "ok")
	if err != nil || already3 || n3 != 2 || d3.txStarted != 1 || d3.txCommitted != 1 {
		t.Fatalf("expected committed tx adjust, n=%d already=%v err=%v d=%+v", n3, already3, err, d3)
	}

	// refixUntagged uses NULL-safe source check
	_, _ = svc3.refixUntagged(context.Background(), 1, "US", "AAPL", []splitEv{{Ex: "2020-08-31", Ratio: 4}}, true)
	if len(d3.queries) == 0 || !strings.Contains(d3.queries[len(d3.queries)-1], "source IS NULL OR source NOT LIKE '%|%'") {
		t.Fatalf("expected NULL-safe source filter in refixUntagged, queries=%v", d3.queries)
	}
}
