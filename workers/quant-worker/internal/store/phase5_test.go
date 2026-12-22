package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

type phase5Fixture struct{ legacy bool }
type phase5Connector struct{ fixture *phase5Fixture }
type phase5Conn struct{ fixture *phase5Fixture }
type phase5Rows struct {
	columns []string
	rows    [][]driver.Value
	index   int
}

func (c *phase5Connector) Connect(context.Context) (driver.Conn, error) {
	return &phase5Conn{fixture: c.fixture}, nil
}
func (c *phase5Connector) Driver() driver.Driver          { return nil }
func (c *phase5Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (c *phase5Conn) Close() error                        { return nil }
func (c *phase5Conn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }
func (c *phase5Conn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "algo_symbol_sentiment") {
		if c.fixture.legacy && strings.Contains(query, "sent_mom") {
			return nil, errors.New("unknown column sent_mom")
		}
		if strings.Contains(query, "sent_mom") {
			return &phase5Rows{columns: []string{"symbol", "date", "score", "tsz", "rank", "divergence", "absa", "propagated", "surprise", "novelty", "risk", "sent_mom", "disagreement"}, rows: [][]driver.Value{{"AAA", "2026-12-20", float64(70), float64(1), float64(2), float64(3), float64(4), float64(5), float64(6), float64(7), int64(1), float64(8), float64(9)}}}, nil
		}
		return &phase5Rows{columns: []string{"symbol", "date", "score", "tsz", "rank", "divergence", "absa", "propagated", "surprise", "novelty", "risk"}, rows: [][]driver.Value{{"AAA", "2026-12-20", float64(70), float64(1), float64(2), float64(3), float64(4), float64(5), float64(6), float64(7), int64(1)}}}, nil
	}
	if strings.Contains(query, "algo_heat_anomaly") {
		if c.fixture.legacy && strings.Contains(query, "anomaly_type") {
			return nil, errors.New("unknown column anomaly_type")
		}
		if strings.Contains(query, "anomaly_type") {
			return &phase5Rows{columns: []string{"symbol", "score", "turnover", "change", "type", "clv", "chip", "news"}, rows: [][]driver.Value{{"AAA", float64(60), float64(2), float64(1), "breakout", float64(.8), float64(1.5), float64(.7)}}}, nil
		}
		return &phase5Rows{columns: []string{"symbol", "score", "turnover", "change"}, rows: [][]driver.Value{{"AAA", float64(60), float64(2), float64(1)}}}, nil
	}
	if strings.Contains(query, "market_microstructure_daily") || strings.Contains(query, "market_smart_money_daily") {
		if c.fixture.legacy {
			return nil, errors.New("table does not exist")
		}
		value := float64(42)
		if strings.Contains(query, "smart_money_score") {
			value = 24
		}
		return &phase5Rows{columns: []string{"symbol", "score"}, rows: [][]driver.Value{{"AAA", value}}}, nil
	}
	if strings.Contains(query, "research_company_financials") {
		if c.fixture.legacy {
			return nil, errors.New("table does not exist")
		}
		return &phase5Rows{columns: []string{"symbol", "raw_json"}, rows: [][]driver.Value{{"AAA", "{\"quality\":{\"piotroskiFScore\":7,\"accruals\":-0.12}}"}}}, nil
	}
	if strings.Contains(query, "research_filing_diff") {
		if c.fixture.legacy {
			return nil, errors.New("table does not exist")
		}
		return &phase5Rows{columns: []string{"symbol", "text_change_score", "risk_tone_delta"}, rows: [][]driver.Value{{"AAA", float64(33), float64(-4)}}}, nil
	}
	return nil, errors.New("table does not exist")
}
func (c *phase5Conn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}
func (r *phase5Rows) Columns() []string { return r.columns }
func (r *phase5Rows) Close() error      { return nil }
func (r *phase5Rows) Next(dest []driver.Value) error {
	if r.index >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.index])
	r.index++
	return nil
}

func phase5DB(t *testing.T, legacy bool) *sql.DB {
	t.Helper()
	db := sql.OpenDB(&phase5Connector{fixture: &phase5Fixture{legacy: legacy}})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestPhase5MultiSourceSignalsAndLegacyFallback(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		db := phase5DB(t, legacy)
		sent := loadLatestSentimentInputs(context.Background(), db, "US", []string{"AAA"})["AAA"]
		if sent.Score != 70 {
			t.Fatalf("legacy=%v sentiment base signal missing: %+v", legacy, sent)
		}
		if !legacy && (sent.SentMom != 8 || sent.Disagreement != 9) {
			t.Fatalf("new sentiment fields missing: %+v", sent)
		}
		anom := loadHeatAnomalyLatest(context.Background(), db, "US", []string{"AAA"})["AAA"]
		if anom.Score != 60 {
			t.Fatalf("legacy=%v anomaly base signal missing: %+v", legacy, anom)
		}
		if !legacy && (anom.AnomalyType != "breakout" || anom.CLV != .8 || anom.ChipZ != 1.5 || anom.NewsResonance != .7) {
			t.Fatalf("new anomaly fields missing: %+v", anom)
		}
		micro := loadRecentScore(context.Background(), db, "market_microstructure_daily", "micro_score", "US", []string{"AAA"})
		smart := loadRecentScore(context.Background(), db, "market_smart_money_daily", "smart_money_score", "US", []string{"AAA"})
		quality := loadQualityMetrics(context.Background(), db, "US", []string{"AAA"})["AAA"]
		filings := loadFilingDiffs(context.Background(), db, "US", []string{"AAA"})
		filing := filings["AAA"]
		if legacy {
			if len(micro)+len(smart)+len(filings) != 0 || quality.HasQualityMetrics {
				t.Fatal("missing phase 5 tables should safely return empty data")
			}
			continue
		}
		if micro["AAA"] != 42 || smart["AAA"] != 24 {
			t.Fatalf("microstructure/smart money missing: micro=%v smart=%v", micro, smart)
		}
		if quality.PiotroskiFScore != 7 || quality.Accruals != -.12 || !quality.HasQualityMetrics {
			t.Fatalf("quality metrics missing: %+v", quality)
		}
		if filing.TextChangeScore != 33 || filing.RiskToneDelta != -4 {
			t.Fatalf("filing diff metrics missing: %+v", filing)
		}
		if got := loadRecentScore(context.Background(), db, "absent_table", "micro_score", "US", []string{"AAA"}); len(got) != 0 {
			t.Fatalf("missing table should safely return empty data: %v", got)
		}
	}
}

func TestPhase5AttachIdioMetricsIntegration(t *testing.T) {
	stock := make([]quantfactor.Bar, 90)
	index := make([]quantfactor.Bar, 90)
	for i := range stock {
		stock[i] = quantfactor.Bar{Date: "2026-01-01", Open: 100 + float64(i), High: 102 + float64(i), Low: 99 + float64(i), Close: 101 + float64(i), Volume: 1000}
		index[i] = quantfactor.Bar{Date: "2026-01-01", Open: 200 + float64(i)*.5, High: 202 + float64(i)*.5, Low: 199 + float64(i)*.5, Close: 201 + float64(i)*.5, Volume: 1000}
	}
	m := quantfactor.ComputeMetrics(stock)
	got := quantfactor.AttachIdioMetrics(&m, stock, index)
	for _, key := range []string{"ivol60", "resMom60"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("AttachIdioMetrics omitted %s: %v", key, got)
		}
		if _, ok := m.GetStrict(key); !ok {
			t.Fatalf("idio metric %s was not attached to metrics", key)
		}
	}
}
