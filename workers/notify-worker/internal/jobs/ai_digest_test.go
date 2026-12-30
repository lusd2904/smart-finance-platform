package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/influx"
)

func seedDailyBars(store *klineread.MemStore, market, symbol string, count int, basePrice float64) {
	var dates []string
	for d := time.Now(); len(dates) < count; d = d.AddDate(0, 0, -1) {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		dates = append(dates, d.Format("2006-01-02"))
	}
	for i := 0; i < len(dates); i++ {
		tradeDate := dates[len(dates)-1-i]
		px := basePrice + float64(i)*0.05
		store.UpsertDaily(klineread.DailyRow{
			Symbol:    symbol,
			Market:    market,
			TradeDate: tradeDate,
			Open:      px - 0.1,
			High:      px + 0.3,
			Low:       px - 0.3,
			Close:     px,
			Volume:    100000,
		})
	}
}

func TestLoadSymbolKlinesResolvesCNBareAndHKIndexCanonicalMismatch(t *testing.T) {
	mem := klineread.NewMemStore()
	seedDailyBars(mem, "CN", "600885", 80, 30.0)
	seedDailyBars(mem, "HK", "HSI", 80, 20000.0)
	seedDailyBars(mem, "HK", "HSCEI", 80, 7200.0)
	seedDailyBars(mem, "HK", "HSTECH", 80, 4500.0)
	// Verify CN 000001 (Ping An Bank) and 000001.SH (SSE Composite) never collide.
	seedDailyBars(mem, "CN", "000001", 80, 11.5)
	seedDailyBars(mem, "CN", "000001.SH", 80, 3300.0)

	svc := &Service{influx: influx.NewReaderWithStore(mem)}
	ctx := context.Background()

	// Production regression: CN task stores bare "600885", loadKlines keys map by "600885.SH".
	barsBare, err := svc.loadSymbolKlines(ctx, "CN", "600885")
	if err != nil || len(barsBare) != 80 {
		t.Fatalf("CN bare 600885 loadSymbolKlines len=%d err=%v, want 80", len(barsBare), err)
	}
	barsSuffixed, err := svc.loadSymbolKlines(ctx, "CN", "600885.SH")
	if err != nil || len(barsSuffixed) != 80 {
		t.Fatalf("CN suffixed 600885.SH loadSymbolKlines len=%d err=%v, want 80", len(barsSuffixed), err)
	}

	// Production regression: HK indices stored as HSI / HSCEI / HSTECH without .HK suffix.
	for _, sym := range []string{"HSI", "HSI.HK", "^HSI", "HSCEI", "HSTECH"} {
		bars, err := svc.loadSymbolKlines(ctx, "HK", sym)
		if err != nil || len(bars) != 80 {
			t.Fatalf("HK index %s loadSymbolKlines len=%d err=%v, want 80", sym, len(bars), err)
		}
	}

	// Cross-exchange collision guard: 000001.SH must stay SSE (~3300), bare 000001 must stay Ping An (~11.5).
	sse, err := svc.loadSymbolKlines(ctx, "CN", "000001.SH")
	if err != nil || len(sse) != 80 || sse[0].Close < 3000 {
		t.Fatalf("000001.SH should resolve to SSE Composite (~3300), got len=%d first=%+v err=%v", len(sse), sse, err)
	}
	pingan, err := svc.loadSymbolKlines(ctx, "CN", "000001")
	if err != nil || len(pingan) != 80 || pingan[0].Close > 100 {
		t.Fatalf("bare 000001 should resolve to Ping An Bank (~11.5), got len=%d first=%+v err=%v", len(pingan), pingan, err)
	}
}

type digestTaskTestDB struct {
	mu           sync.Mutex
	market       string
	symbol       string
	session      string
	reason       string
	attempts     int
	updateStatus string
	updateErr    string
}

type digestTaskTestConnector struct{ d *digestTaskTestDB }
type digestTaskTestConn struct{ d *digestTaskTestDB }
type digestTaskTestRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (c *digestTaskTestConnector) Connect(context.Context) (driver.Conn, error) {
	return &digestTaskTestConn{d: c.d}, nil
}
func (c *digestTaskTestConnector) Driver() driver.Driver { return nil }
func (c *digestTaskTestConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unsupported")
}
func (c *digestTaskTestConn) Close() error              { return nil }
func (c *digestTaskTestConn) Begin() (driver.Tx, error) { return nil, errors.New("unsupported") }

func (c *digestTaskTestConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if strings.Contains(q, "FROM symbol_ai_digest_task WHERE id=?") {
		return &digestTaskTestRows{
			cols: []string{"market", "symbol", "session_date", "reason", "attempts"},
			rows: [][]driver.Value{{c.d.market, c.d.symbol, c.d.session, c.d.reason, int64(c.d.attempts)}},
		}, nil
	}
	return &digestTaskTestRows{cols: []string{"x"}}, nil
}

func (c *digestTaskTestConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if strings.Contains(q, "UPDATE symbol_ai_digest_task SET status='skipped'") {
		c.d.updateStatus = "skipped"
		if len(args) > 0 {
			c.d.updateErr, _ = args[0].Value.(string)
		}
		return driver.RowsAffected(1), nil
	}
	if strings.Contains(q, "UPDATE symbol_ai_digest_task SET status=?") {
		if len(args) > 0 {
			c.d.updateStatus, _ = args[0].Value.(string)
		}
		if len(args) > 1 {
			c.d.updateErr, _ = args[1].Value.(string)
		}
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

func (r *digestTaskTestRows) Columns() []string { return r.cols }
func (r *digestTaskTestRows) Close() error      { return nil }
func (r *digestTaskTestRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestRunDigestTaskSkipsMissingOrInsufficientKlinesWithoutRetries(t *testing.T) {
	// Case 1: Truly missing klines -> terminal status 'skipped' on attempt 1 (no pending retry).
	state := &digestTaskTestDB{
		market:   "US",
		symbol:   "NODATA",
		session:  "2026-12-30",
		reason:   "filing",
		attempts: 1,
	}
	db := sql.OpenDB(&digestTaskTestConnector{d: state})
	defer db.Close()

	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.influx = influx.NewReaderWithStore(klineread.NewMemStore())
	svc.runDigestTask(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), 158337, moodPayload{})

	if state.updateStatus != "skipped" {
		t.Fatalf("missing klines must settle directly to skipped without retrying, got status=%q err=%q", state.updateStatus, state.updateErr)
	}
	if state.updateErr != "no klines" {
		t.Fatalf("expected last_error='no klines', got %q", state.updateErr)
	}

	// Case 2: CN bare 600885 with valid klines does NOT fail with "no klines" and
	// reaches model resolution (permanent "no ai model configured" -> terminal failed on attempt 1).
	mem := klineread.NewMemStore()
	seedDailyBars(mem, "CN", "600885", 80, 32.0)
	stateCN := &digestTaskTestDB{
		market:   "CN",
		symbol:   "600885",
		session:  "2026-12-30",
		reason:   "rotation",
		attempts: 1,
	}
	dbCN := sql.OpenDB(&digestTaskTestConnector{d: stateCN})
	defer dbCN.Close()

	svcCN := NewServiceWithDB(dbCN, mwcfg.Config{})
	svcCN.influx = influx.NewReaderWithStore(mem)
	svcCN.runDigestTask(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), 158338, moodPayload{})

	if strings.Contains(stateCN.updateErr, "no klines") || strings.Contains(stateCN.updateErr, "klines insufficient") {
		t.Fatalf("CN 600885 must load its daily klines, got err=%q", stateCN.updateErr)
	}
	if stateCN.updateStatus != "failed" || !strings.Contains(stateCN.updateErr, "no ai model configured") {
		t.Fatalf("permanent model error should settle directly to failed on attempt 1, got status=%q err=%q", stateCN.updateStatus, stateCN.updateErr)
	}
}

func TestAnalyzeSymbolResolvesCNBareSymbolKlines(t *testing.T) {
	mem := klineread.NewMemStore()
	seedDailyBars(mem, "CN", "600885", 80, 33.0)

	db := sql.OpenDB(&digestTaskTestConnector{d: &digestTaskTestDB{}})
	defer db.Close()

	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.influx = influx.NewReaderWithStore(mem)

	res, err := svc.analyzeSymbol(context.Background(), "600885", "CN", false, "宏发股份")
	if err != nil {
		t.Fatalf("analyzeSymbol err: %v", err)
	}
	if !boolFrom(res["ok"], false) {
		t.Fatalf("expected analyzeSymbol to succeed for CN bare 600885, got %#v", res)
	}
	if intFrom(res["klineCount"]) != 80 {
		t.Fatalf("expected klineCount=80, got %v", res["klineCount"])
	}
}
