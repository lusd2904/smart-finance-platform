package handlers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

type rp8Connector struct{}

func (c *rp8Connector) Connect(context.Context) (driver.Conn, error) { return &rp8Conn{}, nil }
func (c *rp8Connector) Driver() driver.Driver                        { return nil }

type rp8Conn struct{}

func (c *rp8Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *rp8Conn) Close() error                        { return nil }
func (c *rp8Conn) Begin() (driver.Tx, error)           { return &rp8Tx{}, nil }

type rp8Tx struct{}

func (rp8Tx) Commit() error   { return nil }
func (rp8Tx) Rollback() error { return nil }

type rp8Rows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *rp8Rows) Columns() []string { return r.cols }
func (r *rp8Rows) Close() error      { return nil }
func (r *rp8Rows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func (c *rp8Conn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "FROM research_batch") && strings.Contains(q, "ORDER BY"):
		return &rp8Rows{cols: []string{"batch_id"}, rows: [][]driver.Value{{int64(10)}}}, nil
	case strings.Contains(q, "FROM research_batch WHERE batch_id=?"):
		return &rp8Rows{cols: []string{"batch_id", "batch_code", "index_code"}, rows: [][]driver.Value{{int64(10), "2026-Q3", "SP500"}}}, nil
	case strings.Contains(q, "SELECT p.batch_id FROM research_batch"):
		return &rp8Rows{cols: []string{"batch_id"}}, nil
	case strings.Contains(q, "FROM research_company_rating r"):
		return &rp8Rows{
			cols: []string{"batch_id", "index_code", "market", "symbol", "rating", "total_score"},
			rows: [][]driver.Value{{int64(10), "SP500", "US", "AAPL", "建议买入", 24.5}},
		}, nil
	case strings.Contains(q, "FROM research_company_report"):
		return &rp8Rows{cols: []string{"report_type", "title", "source_doc", "content_md", "update_time"}}, nil
	case strings.Contains(q, "FROM research_company_rating r JOIN research_batch"):
		return &rp8Rows{cols: []string{"batch_id", "batch_code", "index_code", "as_of_date", "rank_no", "rating", "total_score"}}, nil
	case strings.Contains(q, "FROM research_company_financials"):
		return &rp8Rows{
			cols: []string{"symbol", "market", "period_end", "period_type", "fiscal_year", "fiscal_period", "revenue", "revenue_yoy", "net_income", "free_cash_flow", "eps_actual", "eps_estimate", "eps_surprise_pct", "source"},
			rows: [][]driver.Value{
				{"AAPL", "US", "2026-09-30", "quarterly", int64(2026), "Q3", 96000000000.0, 20.0, 25000000000.0, 27000000000.0, 1.68, 1.40, 20.0, "sec_xbrl"},
			},
		}, nil
	case strings.Contains(q, "FROM research_company_rating_version"):
		deb := `{"symbol":"AAPL","market":"US","verdict":"看多","confidence":82,"citationValid":true,"numberCheckPassed":true}`
		return &rp8Rows{
			cols: []string{"debate_json"},
			rows: [][]driver.Value{{deb}},
		}, nil
	default:
		return &rp8Rows{cols: []string{"c"}}, nil
	}
}

func TestResearchFinancialsAndDetailAttachFinancialsAndDebate(t *testing.T) {
	db := sql.OpenDB(&rp8Connector{})
	defer db.Close()

	srv := &Server{DB: store.NewWithSQL(db)}

	// 1. /market/research/financials/{symbol}
	req1 := httptest.NewRequest(http.MethodGet, "/market/research/financials/AAPL?market=US&limit=4", nil)
	rec1 := httptest.NewRecorder()
	srv.ResearchFinancials(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec1.Code, rec1.Body.String())
	}
	var resp1 struct {
		Code int `json:"code"`
		Data struct {
			Symbol string                   `json:"symbol"`
			Items  []map[string]interface{} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if resp1.Code != 200 || len(resp1.Data.Items) != 1 || resp1.Data.Items[0]["source"] != "sec_xbrl" {
		t.Fatalf("unexpected financials response: %+v", resp1)
	}

	// 2. /market/research/detail/{symbol} attaches financials & debate
	req2 := httptest.NewRequest(http.MethodGet, "/market/research/detail/AAPL?batchId=10", nil)
	rec2 := httptest.NewRecorder()
	srv.ResearchDetail(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec2.Code)
	}
	var resp2 struct {
		Code int                    `json:"code"`
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	fins, ok := resp2.Data["financials"].([]interface{})
	if !ok || len(fins) != 1 {
		t.Fatalf("expected attached financials in detail, got %+v", resp2.Data)
	}
	deb, ok := resp2.Data["debate"].(map[string]interface{})
	if !ok || deb["verdict"] != "看多" {
		t.Fatalf("expected attached debate in detail, got %+v", resp2.Data)
	}
}
