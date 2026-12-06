package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTencentCodeForAdj(t *testing.T) {
	cases := []struct {
		sym, mkt, want string
	}{
		{"0700.HK", "HK", "hk00700"},
		{"700", "HK", "hk00700"},
		{"600519.SH", "CN", "sh600519"},
		{"000001.SZ", "CN", "sz000001"},
		{"430047.BJ", "CN", "bj430047"},
		{"^HSI", "HK", ""},
	}
	for _, tc := range cases {
		if got := tencentCodeForAdj(tc.sym, tc.mkt); got != tc.want {
			t.Fatalf("tencentCodeForAdj(%q, %q)=%q want %q", tc.sym, tc.mkt, got, tc.want)
		}
	}
}

func TestBuildSparseAdjRowsSeparatesDividendAndSplit(t *testing.T) {
	raw := map[string]float64{
		"2026-01-01": 100.0, // pre-div
		"2026-01-02": 95.0,  // ex-div ~5% (TotalAdjFactor jumps 0.475->0.5, SplitFactor stays 0.5)
		"2026-01-03": 95.0,  // flat intermediate day (should be compressed away)
		"2026-01-04": 47.5,  // 2:1 split (SplitFactor & TotalAdjFactor jump 0.5->1.0)
		"2026-01-05": 47.5,  // latest anchor
	}
	qfq := map[string]float64{
		"2026-01-01": 47.5,
		"2026-01-02": 47.5,
		"2026-01-03": 47.5,
		"2026-01-04": 47.5,
		"2026-01-05": 47.5,
	}
	rows := buildSparseAdjRows("CN", "600519.SH", raw, qfq)
	if len(rows) != 4 {
		t.Fatalf("expected 4 sparse inflection/anchor rows, got %d: %+v", len(rows), rows)
	}
	if math.Abs(rows[0].TotalAdjFactor-0.475) > 1e-4 || math.Abs(rows[0].SplitFactor-0.5) > 1e-4 {
		t.Fatalf("unexpected row0=%+v want total=0.475 split=0.5", rows[0])
	}
	if math.Abs(rows[1].TotalAdjFactor-0.5) > 1e-4 || math.Abs(rows[1].SplitFactor-0.5) > 1e-4 {
		t.Fatalf("unexpected row1=%+v want total=0.5 split=0.5", rows[1])
	}
	if math.Abs(rows[2].TotalAdjFactor-1.0) > 1e-4 || math.Abs(rows[2].SplitFactor-1.0) > 1e-4 {
		t.Fatalf("unexpected row2=%+v want 1.0", rows[2])
	}
	last := rows[len(rows)-1]
	if last.TradeDate != "2026-01-05" || last.TotalAdjFactor != 1.0 || last.SplitFactor != 1.0 {
		t.Fatalf("expected latest anchor=1.0, got %+v", last)
	}
}

type adjWriteDriver struct {
	execQueries []string
	execArgs    [][]driver.NamedValue
}

func (d *adjWriteDriver) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *adjWriteDriver) Driver() driver.Driver                        { return nil }
func (d *adjWriteDriver) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (d *adjWriteDriver) Close() error                                 { return nil }
func (d *adjWriteDriver) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (d *adjWriteDriver) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	d.execQueries = append(d.execQueries, q)
	d.execArgs = append(d.execArgs, args)
	return driver.RowsAffected(1), nil
}

func TestSyncMarketAdjFactorsEndToEndWithHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		param := r.URL.Query().Get("param")
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(param, ",qfq") {
			_, _ = w.Write([]byte(`{"data":{"hk00700":{"qfqday":[["2026-01-01","100","200","100","100","1000"],["2026-01-02","100","100","100","100","2000"]]}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"hk00700":{"day":[["2026-01-01","100","400","100","100","1000"],["2026-01-02","100","100","100","100","2000"]]}}}`))
	}))
	defer srv.Close()

	drv := &adjWriteDriver{}
	db := sql.OpenDB(drv)
	defer db.Close()
	svc := &Service{db: db}

	res, err := svc.syncMarketAdjFactorsWithOpts(
		context.Background(),
		"HK",
		[]string{"0700.HK"},
		10,
		1,
		false,
		srv.Client(),
		func(string) string { return srv.URL },
	)
	if err != nil {
		t.Fatalf("syncMarketAdjFactorsWithOpts: %v", err)
	}
	if res["syncedSymbols"] != 1 || res["adjFactorRows"] != 2 {
		t.Fatalf("unexpected sync result: %+v", res)
	}
	if len(drv.execQueries) != 1 || !strings.Contains(drv.execQueries[0], "INSERT INTO market_adj_factor") {
		t.Fatalf("expected INSERT INTO market_adj_factor, got %v", drv.execQueries)
	}
}
