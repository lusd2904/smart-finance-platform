package platform

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/influx"
)

type portfolioKlineSource struct {
	series map[string][]klineread.Bar
}

func (s *portfolioKlineSource) QueryDaily(_ context.Context, market, symbol, _, _ string, _ *int) ([]klineread.Bar, error) {
	if bars, ok := s.series[market+":"+symbol]; ok {
		return bars, nil
	}
	return s.series[symbol], nil
}

func (s *portfolioKlineSource) QueryMinute(context.Context, string, string, string, string, *int) ([]klineread.Bar, error) {
	return nil, nil
}

func (s *portfolioKlineSource) LatestDailyDate(context.Context, string, string) (string, error) {
	return "2026-12-05", nil
}

type slipMockConnector struct {
	insertedRun bool
	runType     string
}

func (c *slipMockConnector) Connect(context.Context) (driver.Conn, error) {
	return &slipMockConn{c: c}, nil
}
func (c *slipMockConnector) Driver() driver.Driver { return nil }

type slipMockConn struct{ c *slipMockConnector }

func (c *slipMockConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *slipMockConn) Close() error                        { return nil }
func (c *slipMockConn) Begin() (driver.Tx, error)           { return &slipMockTx{}, nil }

type slipMockTx struct{}

func (slipMockTx) Commit() error   { return nil }
func (slipMockTx) Rollback() error { return nil }

type slipMockRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *slipMockRows) Columns() []string { return r.cols }
func (r *slipMockRows) Close() error      { return nil }
func (r *slipMockRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func (c *slipMockConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "FROM market_symbol_industry"):
		return &slipMockRows{
			cols: []string{"symbol", "industry"},
			rows: [][]driver.Value{
				{"AAPL", "Tech"},
				{"MSFT", "Tech"},
				{"JPM", "Finance"},
			},
		}, nil
	case strings.Contains(q, "FROM plat_auto_trade_decision"):
		t1 := time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC)
		t2 := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
		return &slipMockRows{
			cols: []string{"decision_id", "symbol", "market", "side", "quantity", "price", "status", "order_id", "error", "create_time"},
			rows: [][]driver.Value{
				{int64(1), "AAPL", "US", "BUY", int64(10), 100.50, "submitted", "OID-1", "cid=as_1", t1},
				{int64(2), "0700.HK", "HK", "SELL", int64(100), 298.50, "filled", "OID-2", "cid=as_2", t2},
			},
		}, nil
	case strings.Contains(q, "FROM trade_order_intent"):
		return &slipMockRows{
			cols: []string{"broker_order_id", "client_order_id", "price"},
			rows: [][]driver.Value{
				{"OID-1", "as_1", 100.0},
				{"OID-2", "as_2", 300.0},
			},
		}, nil
	default:
		return &slipMockRows{cols: []string{"c"}}, nil
	}
}

func (c *slipMockConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "INSERT INTO plat_backtest_run") {
		c.c.insertedRun = true
		if len(args) >= 13 {
			if s, ok := args[12].Value.(string); ok {
				c.c.runType = s
			}
		}
		return slipExecResult{id: 88, rows: 1}, nil
	}
	return slipExecResult{id: 1, rows: 1}, nil
}

type slipExecResult struct{ id, rows int64 }

func (r slipExecResult) LastInsertId() (int64, error) { return r.id, nil }
func (r slipExecResult) RowsAffected() (int64, error) { return r.rows, nil }

func mkKRBars(days int, start, drift float64, baseDate time.Time) []klineread.Bar {
	out := make([]klineread.Bar, 0, days)
	p := start
	f := func(v float64) *float64 { return &v }
	for i := 0; i < days; i++ {
		dt := baseDate.AddDate(0, 0, i).Format("2006-01-02")
		o := p
		c := p * (1.0 + drift + math.Sin(float64(i)*0.3)*0.005)
		hi := math.Max(o, c) * 1.005
		lo := math.Min(o, c) * 0.995
		out = append(out, klineread.Bar{
			Date: dt, Open: f(o), High: f(hi), Low: f(lo), Close: f(c), Volume: f(1_500_000),
		})
		p = c
	}
	return out
}

func TestRunPortfolioBacktestPersistsAndComputesMetrics(t *testing.T) {
	conn := &slipMockConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	src := &portfolioKlineSource{
		series: map[string][]klineread.Bar{
			"US:AAPL":  mkKRBars(75, 100, 0.003, base),
			"US:MSFT":  mkKRBars(75, 200, 0.002, base),
			"US:JPM":   mkKRBars(75, 150, 0.0025, base),
			"US:^GSPC": mkKRBars(75, 5000, 0.0015, base),
		},
	}

	svc := &Service{
		Repo:   &Repo{DB: db},
		Influx: influx.NewWithSource(src),
	}

	res, err := svc.RunPortfolioBacktest(context.Background(), 7, PortfolioRunInput{
		Symbols: []PortfolioSymbolSpec{
			{Symbol: "AAPL", Market: "US"},
			{Symbol: "MSFT", Market: "US"},
			{Symbol: "JPM", Market: "US"},
		},
		Days:           70,
		RebalanceDays:  5,
		InitialCapital: 100000,
		SlippageBps:    5,
	})
	if err != nil {
		t.Fatalf("RunPortfolioBacktest error: %v", err)
	}
	if !res.OK || res.ID != 88 || !conn.insertedRun || conn.runType != "portfolio" {
		t.Fatalf("expected persisted portfolio run id=88 run_type=portfolio, got res=%+v conn=%+v", res, conn)
	}
	if len(res.Sensitivity) != 4 || len(res.Holdings) != 3 {
		t.Fatalf("expected 4 sensitivity pts and 3 holdings, got sens=%d hold=%d", len(res.Sensitivity), len(res.Holdings))
	}
}

func TestExecutionSlippageReportCalculatesImplementationShortfall(t *testing.T) {
	conn := &slipMockConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	f := func(v float64) *float64 { return &v }
	src := &portfolioKlineSource{
		series: map[string][]klineread.Bar{
			// Average of (100+100+100+100)/4 = 100 -> BUY at 100.50 => +50 bps
			"US:AAPL": {{Date: "2026-12-04", Open: f(100), High: f(100), Low: f(100), Close: f(100), Volume: f(1e6)}},
			// Average of (300+300+300+300)/4 = 300 -> SELL at 298.50 => +50 bps
			"HK:0700.HK": {{Date: "2026-12-05", Open: f(300), High: f(300), Low: f(300), Close: f(300), Volume: f(1e6)}},
		},
	}

	svc := &Service{
		Repo:   &Repo{DB: db},
		Influx: influx.NewWithSource(src),
	}

	rep, err := svc.ExecutionSlippageReport(context.Background(), 7, 30)
	if err != nil {
		t.Fatalf("ExecutionSlippageReport error: %v", err)
	}
	if !rep.OK || rep.TotalCount != 2 {
		t.Fatalf("expected 2 execution rows, got %+v", rep)
	}
	if math.Abs(rep.AvgBps-50.0) > 0.1 || len(rep.ByMarket) != 2 || len(rep.BySymbol) != 2 {
		t.Fatalf("expected avgBps=50.0 across US & HK, got %+v", rep)
	}
	if rep.Items[0].CreateTime != "2026-12-04 23:00:00" {
		t.Fatalf("expected slippage CreateTime converted from 15:00 UTC to 23:00 CST, got %q", rep.Items[0].CreateTime)
	}
}

type btModeConnector struct {
	paramsJSON    []byte
	execCount     int
	insertedRun   bool
	insertedNotif bool
}

func (c *btModeConnector) Connect(context.Context) (driver.Conn, error) {
	return &btModeConn{c: c}, nil
}
func (c *btModeConnector) Driver() driver.Driver { return nil }

type btModeConn struct{ c *btModeConnector }

func (c *btModeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *btModeConn) Close() error                        { return nil }
func (c *btModeConn) Begin() (driver.Tx, error)           { return &slipMockTx{}, nil }
type btModeResult struct{}

func (btModeResult) LastInsertId() (int64, error) { return 9, nil }
func (btModeResult) RowsAffected() (int64, error) { return 1, nil }

func (c *btModeConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.c.execCount++
	if strings.Contains(q, "INSERT INTO plat_backtest_run") {
		c.c.insertedRun = true
	}
	if strings.Contains(q, "INSERT INTO plat_notification") {
		c.c.insertedNotif = true
	}
	return btModeResult{}, nil
}
func (c *btModeConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "FROM algo_model_versions") && len(c.c.paramsJSON) > 0 {
		return &slipMockRows{
			cols: []string{"params"},
			rows: [][]driver.Value{{c.c.paramsJSON}},
		}, nil
	}
	return &slipMockRows{}, nil
}

func TestRunBacktestWithModeStaticAndActive(t *testing.T) {
	conn := &btModeConnector{
		paramsJSON: []byte(`{"weights":{"trend":0.45,"momentum":0.15,"volatility":0.10,"mean_reversion":0.05,"volume":0.05,"quality":0.10,"value":0.05,"sentiment":0.05}}`),
	}
	db := sql.OpenDB(conn)
	defer db.Close()

	f := func(v float64) *float64 { return &v }
	bars := make([]klineread.Bar, 0, 90)
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 90; i++ {
		px := 100.0 + float64(i)*0.5
		bars = append(bars, klineread.Bar{
			Date:   base.AddDate(0, 0, i).Format("2006-01-02"),
			Open:   f(px),
			High:   f(px + 1),
			Low:    f(px - 1),
			Close:  f(px + 0.2),
			Volume: f(1e6),
		})
	}
	svc := &Service{
		Repo:   &Repo{DB: db},
		Influx: influx.NewWithSource(&portfolioKlineSource{series: map[string][]klineread.Bar{"US:AAPL": bars}}),
	}

	activeRes, err := svc.RunBacktestWithMode(context.Background(), 7, "AAPL", "US", 90, "balanced", "active")
	if err != nil || !activeRes.OK {
		t.Fatalf("active backtest failed: res=%+v err=%v", activeRes, err)
	}
	if activeRes.WeightMode != "active" || activeRes.WeightSource != "active_learned" || activeRes.InSampleWarning == "" {
		t.Fatalf("expected active_learned with in-sample warning, got mode=%q source=%q warn=%q", activeRes.WeightMode, activeRes.WeightSource, activeRes.InSampleWarning)
	}

	staticRes, err := svc.RunBacktestWithMode(context.Background(), 7, "AAPL", "US", 90, "balanced", "static")
	if err != nil || !staticRes.OK {
		t.Fatalf("static backtest failed: res=%+v err=%v", staticRes, err)
	}
	if staticRes.WeightMode != "static" || staticRes.WeightSource != "market_static" || staticRes.InSampleWarning != "" {
		t.Fatalf("expected market_static without warning, got mode=%q source=%q warn=%q", staticRes.WeightMode, staticRes.WeightSource, staticRes.InSampleWarning)
	}

	// Verify dryRun=true skips DB inserts into plat_backtest_run and plat_notification.
	conn.execCount = 0
	conn.insertedRun = false
	conn.insertedNotif = false
	dryRes, err := svc.RunBacktestWithOptions(context.Background(), 7, "AAPL", "US", 90, "balanced", "static", true)
	if err != nil || !dryRes.OK || !dryRes.DryRun || dryRes.ID != 0 {
		t.Fatalf("single backtest dryRun failed: res=%+v err=%v", dryRes, err)
	}
	if conn.execCount != 0 || conn.insertedRun || conn.insertedNotif {
		t.Fatalf("single backtest dryRun must not write DB, got execCount=%d run=%v notif=%v", conn.execCount, conn.insertedRun, conn.insertedNotif)
	}
}

func TestRunPortfolioBacktestDryRunSkipsPersistence(t *testing.T) {
	conn := &slipMockConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	base := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	src := &portfolioKlineSource{
		series: map[string][]klineread.Bar{
			"US:AAPL": mkKRBars(75, 100, 0.003, base),
			"US:MSFT": mkKRBars(75, 200, 0.002, base),
		},
	}
	svc := &Service{
		Repo:   &Repo{DB: db},
		Influx: influx.NewWithSource(src),
	}

	res, err := svc.RunPortfolioBacktest(context.Background(), 7, PortfolioRunInput{
		Symbols: []PortfolioSymbolSpec{
			{Symbol: "AAPL", Market: "US"},
			{Symbol: "MSFT", Market: "US"},
		},
		Days:           70,
		RebalanceDays:  5,
		InitialCapital: 100000,
		DryRun:         true,
	})
	if err != nil || !res.OK || !res.DryRun || res.ID != 0 {
		t.Fatalf("portfolio dryRun failed: res=%+v err=%v", res, err)
	}
	if conn.insertedRun {
		t.Fatal("portfolio dryRun must not insert into plat_backtest_run")
	}
	if res.Beta != nil {
		t.Fatalf("missing benchmark must produce nil Beta, got %v", *res.Beta)
	}
}
