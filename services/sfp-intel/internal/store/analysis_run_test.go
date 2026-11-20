package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/llm"
)

type stubTxRecorder struct {
	begins    int
	commits   int
	rollbacks int
	execs     []string
	args      [][]driver.Value
	failOn    string
}

type stubConnector struct{ rec *stubTxRecorder }
type stubConn struct{ rec *stubTxRecorder }
type stubTx struct{ rec *stubTxRecorder }

func (c stubConnector) Connect(context.Context) (driver.Conn, error) { return stubConn{rec: c.rec}, nil }
func (c stubConnector) Driver() driver.Driver                        { return nil }

func (c stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c stubConn) Close() error                        { return nil }
func (c stubConn) Begin() (driver.Tx, error)           { return c.BeginTx(context.Background(), driver.TxOptions{}) }
func (c stubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.rec.begins++
	return stubTx{rec: c.rec}, nil
}
type stubResult struct {
	lastID   int64
	affected int64
}

func (r stubResult) LastInsertId() (int64, error) { return r.lastID, nil }
func (r stubResult) RowsAffected() (int64, error) { return r.affected, nil }

func (c stubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.rec.execs = append(c.rec.execs, query)
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	c.rec.args = append(c.rec.args, vals)
	if c.rec.failOn != "" && strings.Contains(query, c.rec.failOn) {
		return nil, errors.New("injected sql failure")
	}
	return stubResult{lastID: 42, affected: 1}, nil
}

func (t stubTx) Commit() error {
	t.rec.commits++
	return nil
}
func (t stubTx) Rollback() error {
	t.rec.rollbacks++
	return nil
}

func TestPersistAnalysisSingleTransactionBatchUpdate(t *testing.T) {
	rec := &stubTxRecorder{}
	db := sql.OpenDB(stubConnector{rec: rec})
	defer db.Close()

	st := &Store{db: db}
	resp := llm.AnalyzeResponse{
		OK: true,
		Result: &llm.AnalysisResult{
			Summary:    "summary",
			US:         llm.MarketScore{Direction: "利多", Score: 4, Reason: "r1"},
			HK:         llm.MarketScore{Direction: "中性", Score: 0, Reason: "r2"},
			A:          llm.MarketScore{Direction: "利空", Score: -2, Reason: "r3"},
			RiskEvents: "无",
		},
	}

	id, err := st.persistAnalysis(context.Background(), []int64{101, 102, 103}, "gpt-test", resp)
	if err != nil {
		t.Fatalf("persistAnalysis failed: %v", err)
	}
	if id != 42 {
		t.Fatalf("unexpected insert id: %d", id)
	}
	if rec.begins != 1 || rec.commits != 1 || rec.rollbacks != 0 {
		t.Fatalf("tx lifecycle begins=%d commits=%d rollbacks=%d", rec.begins, rec.commits, rec.rollbacks)
	}
	if len(rec.execs) != 2 {
		t.Fatalf("expected 1 INSERT + 1 batch UPDATE, got %d queries: %v", len(rec.execs), rec.execs)
	}
	if !strings.Contains(rec.execs[0], "INSERT INTO sentiment_analysis") {
		t.Fatalf("expected first query to insert sentiment_analysis, got %s", rec.execs[0])
	}
	if !strings.Contains(rec.execs[1], "UPDATE sentiment_news SET analyzed='1' WHERE news_id IN (?,?,?)") {
		t.Fatalf("expected batch update with IN (?,?,?), got %s", rec.execs[1])
	}
	if len(rec.args[1]) != 3 || rec.args[1][0] != int64(101) || rec.args[1][2] != int64(103) {
		t.Fatalf("unexpected batch update args: %v", rec.args[1])
	}
}

func TestPersistAnalysisRollsBackOnUpdateFailure(t *testing.T) {
	rec := &stubTxRecorder{failOn: "UPDATE sentiment_news"}
	db := sql.OpenDB(stubConnector{rec: rec})
	defer db.Close()

	st := &Store{db: db}
	resp := llm.AnalyzeResponse{
		OK: true,
		Result: &llm.AnalysisResult{
			Summary: "summary",
		},
	}
	if _, err := st.persistAnalysis(context.Background(), []int64{1, 2}, "gpt-test", resp); err == nil {
		t.Fatal("expected error when batch UPDATE fails")
	}
	if rec.begins != 1 || rec.commits != 0 || rec.rollbacks != 1 {
		t.Fatalf("expected rollback on update error: begins=%d commits=%d rollbacks=%d", rec.begins, rec.commits, rec.rollbacks)
	}
}
