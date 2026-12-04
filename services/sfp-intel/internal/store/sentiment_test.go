package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

type newsConnector struct {
	mu          sync.Mutex
	queries     []string
	fail1191OnF bool
}

func (c *newsConnector) Connect(context.Context) (driver.Conn, error) { return &newsConn{c: c}, nil }
func (c *newsConnector) Driver() driver.Driver                        { return nil }

type newsConn struct{ c *newsConnector }

func (n *newsConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (n *newsConn) Close() error                        { return nil }
func (n *newsConn) Begin() (driver.Tx, error)           { return nil, nil }
func (n *newsConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	n.c.mu.Lock()
	n.c.queries = append(n.c.queries, query)
	failFT := n.c.fail1191OnF && strings.Contains(query, "MATCH(title) AGAINST")
	n.c.mu.Unlock()
	if failFT {
		return nil, errors.New("Error 1191 (HY000): Can't find FULLTEXT index matching the column list")
	}
	if strings.Contains(query, "SELECT COUNT(*)") {
		return &newsMemRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(42)}}}, nil
	}
	return &newsMemRows{
		cols: []string{"news_id", "source", "title", "content", "url", "pub_time", "uniq_hash", "analyzed", "create_time"},
	}, nil
}

type newsMemRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *newsMemRows) Columns() []string { return r.cols }
func (r *newsMemRows) Close() error      { return nil }
func (r *newsMemRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestBuildTitleFulltextBooleanQuery(t *testing.T) {
	q, ok := buildTitleFulltextBooleanQuery("苹果 财报")
	if !ok || q != `+"苹果" +"财报"` {
		t.Fatalf("got q=%q ok=%v", q, ok)
	}
	if _, ok := buildTitleFulltextBooleanQuery("涨"); ok {
		t.Fatal("1-rune query must fall back to LIKE because ngram_token_size=2")
	}
	q2, ok2 := buildTitleFulltextBooleanQuery(`+"AAPL"-`)
	if !ok2 || q2 != `+"AAPL"` {
		t.Fatalf("expected sanitized boolean query, got %q ok=%v", q2, ok2)
	}
}

func TestListNewsFulltextKeysetAndFallback(t *testing.T) {
	conn := &newsConnector{fail1191OnF: true}
	db := sql.OpenDB(conn)
	defer db.Close()
	st := &Store{db: db}

	// BeforeID > 0 with >=2 rune keyword skips COUNT(*), tries MATCH...AGAINST and falls back to LIKE on 1191.
	_, total, err := st.ListNews(context.Background(), NewsQuery{BeforeID: 100, Title: "降息", SummaryOnly: true, PageSize: 20})
	if err != nil {
		t.Fatalf("ListNews failed: %v", err)
	}
	if total != 0 {
		t.Fatalf("BeforeID keyset query should skip COUNT(*), got total=%d", total)
	}
	conn.mu.Lock()
	qs := append([]string(nil), conn.queries...)
	conn.mu.Unlock()
	if len(qs) != 2 || !strings.Contains(qs[0], "MATCH(title) AGAINST") || !strings.Contains(qs[1], "title LIKE ?") {
		t.Fatalf("expected MATCH attempt then LIKE fallback without COUNT, got %v", qs)
	}
	if !strings.Contains(qs[1], "LEFT(IFNULL(content,''), 240)") || !strings.Contains(qs[1], "ORDER BY news_id DESC") {
		t.Fatalf("expected summary projection and keyset ordering, got %s", qs[1])
	}
}

func TestSelectModelRowPrefersGrokInSentimentScopeFirst(t *testing.T) {
	models := []AiModelRow{
		{ModelID: 1, Scope: sql.NullString{String: "sentiment", Valid: true}, ModelCode: sql.NullString{String: "gpt-4o", Valid: true}, ModelSort: 1},
		{ModelID: 2, Scope: sql.NullString{String: "sentiment", Valid: true}, ModelCode: sql.NullString{String: "x-ai/grok-4.6", Valid: true}, ModelSort: 2},
		{ModelID: 3, Scope: sql.NullString{String: "chat", Valid: true}, ModelCode: sql.NullString{String: "grok-4.6", Valid: true}, ModelSort: 0},
	}
	chosen := selectModelRow(models)
	if chosen == nil || chosen.ModelID != 2 {
		t.Fatalf("expected ModelID 2 (sentiment+preferred), got %+v", chosen)
	}
}
