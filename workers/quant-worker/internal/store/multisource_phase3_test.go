package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/factorqc"
)

type phase3DBFixture struct {
	versionRows   [][]driver.Value
	ratingRows    [][]driver.Value
	sentimentRows [][]driver.Value
	anomalyRows   [][]driver.Value
	sectorRows    [][]driver.Value
	latestRows    [][]driver.Value
}

type phase3Connector struct{ fixture *phase3DBFixture }
type phase3Conn struct{ fixture *phase3DBFixture }
type phase3Rows struct {
	columns []string
	rows    [][]driver.Value
	index   int
}

func (c *phase3Connector) Connect(context.Context) (driver.Conn, error) {
	return &phase3Conn{fixture: c.fixture}, nil
}
func (c *phase3Connector) Driver() driver.Driver          { return nil }
func (c *phase3Conn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *phase3Conn) Close() error                        { return nil }
func (c *phase3Conn) Begin() (driver.Tx, error)           { return nil, nil }
func (c *phase3Conn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	var columns []string
	var rows [][]driver.Value
	switch {
	case strings.Contains(query, "FROM market_symbol_industry"):
		columns, rows = []string{"symbol", "industry"}, [][]driver.Value{{"AAPL", "Technology"}}
	case strings.Contains(query, "SELECT MAX(trade_date)"):
		columns, rows = []string{"MAX(trade_date)"}, [][]driver.Value{{"2026-12-15"}}
	case strings.Contains(query, "FROM market_heat_snapshot") && strings.Contains(query, "GROUP BY"):
		columns, rows = []string{"trade_date", "industry", "change", "heat"}, c.fixture.sectorRows
	case strings.Contains(query, "FROM market_heat_snapshot"):
		columns, rows = []string{"symbol", "industry", "market_cap", "heat_score", "change_pct"}, c.fixture.latestRows
	case strings.Contains(query, "FROM research_company_rating_version"):
		columns, rows = []string{"symbol", "eff_date", "total", "valuation", "growth", "financial", "moat"}, c.fixture.versionRows
	case strings.Contains(query, "FROM research_company_rating"):
		columns, rows = []string{"symbol", "eff_date", "total", "valuation", "growth", "financial", "moat", "upside", "market_cap_b"}, c.fixture.ratingRows
	case strings.Contains(query, "FROM algo_symbol_sentiment"):
		columns, rows = []string{"symbol", "as_of", "score", "ts_zscore", "cs_rank", "divergence", "absa", "propagated"}, c.fixture.sentimentRows
	case strings.Contains(query, "FROM algo_heat_anomaly"):
		columns, rows = []string{"symbol", "trade_date", "score", "turnover_z", "change_pct"}, c.fixture.anomalyRows
	default:
		columns = []string{"empty"}
	}
	return &phase3Rows{columns: columns, rows: rows}, nil
}
func (c *phase3Conn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}
func (r *phase3Rows) Columns() []string { return r.columns }
func (r *phase3Rows) Close() error      { return nil }
func (r *phase3Rows) Next(dest []driver.Value) error {
	if r.index >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.index])
	r.index++
	return nil
}

func phase3DB(t *testing.T, fixture *phase3DBFixture) *sql.DB {
	t.Helper()
	db := sql.OpenDB(&phase3Connector{fixture: fixture})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestEnrichQCPanelFundamentalsDoNotLookAhead(t *testing.T) {
	db := phase3DB(t, &phase3DBFixture{
		versionRows: [][]driver.Value{{"AAPL", "2026-12-10", float64(95), float64(90), float64(90), float64(90), float64(90)}},
		latestRows:  [][]driver.Value{{"AAPL", "Technology", float64(1e12), float64(90), float64(15)}},
	})
	p := &factorqc.Panel{Dates: []string{"2026-12-01", "2026-12-09", "2026-12-10"}, Symbols: []string{"AAPL"}}
	enrichQCPanel(context.Background(), db, "US", p)
	if !math.IsNaN(p.Fundamental[0][0]) || !math.IsNaN(p.Fundamental[1][0]) {
		t.Fatalf("future rating leaked before its effective date: %v", p.Fundamental)
	}
	if math.IsNaN(p.Fundamental[2][0]) {
		t.Fatalf("rating did not become effective on its publication date: %v", p.Fundamental)
	}
}

func TestEnrichQCPanelCNSentimentPointInTimeAndExpiry(t *testing.T) {
	db := phase3DB(t, &phase3DBFixture{
		sentimentRows: [][]driver.Value{{"AAPL", "2026-12-10", float64(80), float64(0), float64(0), float64(0), float64(0), float64(0)}},
		latestRows:    [][]driver.Value{{"AAPL", "Technology", float64(1e12), float64(90), float64(15)}},
	})
	p := &factorqc.Panel{Dates: []string{"2026-12-10", "2026-12-11", "2026-12-17", "2026-12-18"}, Symbols: []string{"AAPL"}}
	enrichQCPanel(context.Background(), db, "CN", p)
	if !math.IsNaN(p.Sentiment[0][0]) {
		t.Fatalf("CN same-day sentiment must be excluded: %v", p.Sentiment)
	}
	if math.IsNaN(p.Sentiment[1][0]) || math.IsNaN(p.Sentiment[2][0]) {
		t.Fatalf("sentiment should be effective next day and remain fresh through day 7: %v", p.Sentiment)
	}
	if !math.IsNaN(p.Sentiment[3][0]) {
		t.Fatalf("sentiment older than 7 days was not expired: %v", p.Sentiment)
	}
}

func TestEnrichQCPanelSectorHeatUsesPointInTimeInputs(t *testing.T) {
	db := phase3DB(t, &phase3DBFixture{
		anomalyRows: [][]driver.Value{{"AAPL", "2026-12-01", float64(40), float64(2), float64(3)}},
		latestRows:  [][]driver.Value{{"AAPL", "Technology", float64(1e12), float64(95), float64(30)}},
	})
	p := &factorqc.Panel{Dates: []string{"2026-12-01"}, Symbols: []string{"AAPL"}}
	enrichQCPanel(context.Background(), db, "US", p)
	_, _, want := quantfactor.ComputeMultiSourceFamilies(quantfactor.MultiSourceInputs{
		HasSectorFlow: true, SectorChangePct: 3, SectorHeatScore: 50, AnomalyScore: 40, TurnoverZ: 2,
	})
	if want == nil || math.Abs(p.SectorFlow[0][0]-*want) > 1e-9 {
		t.Fatalf("historical sector flow used latest sector snapshot: got=%v want=%v", p.SectorFlow[0][0], want)
	}
}
