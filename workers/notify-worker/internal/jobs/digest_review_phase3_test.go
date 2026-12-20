package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
)

type digestReviewDB struct {
	mu      sync.Mutex
	queries []string
	mode    string
}
type digestReviewConnector struct{ d *digestReviewDB }
type digestReviewConn struct{ d *digestReviewDB }
type digestReviewRows struct {
	cols []string
	rows [][]driver.Value
	i    int
}

func (c *digestReviewConnector) Connect(context.Context) (driver.Conn, error) {
	return &digestReviewConn{d: c.d}, nil
}
func (c *digestReviewConnector) Driver() driver.Driver { return nil }
func (c *digestReviewConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unsupported")
}
func (c *digestReviewConn) Close() error              { return nil }
func (c *digestReviewConn) Begin() (driver.Tx, error) { return nil, errors.New("unsupported") }
func (c *digestReviewConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.queries = append(c.d.queries, q)
	if strings.Contains(q, "FROM sentiment_event_cluster c JOIN sentiment_entity_impact") {
		if c.d.mode == "market-missing-table" {
			return nil, errors.New("Error 1146: Table doesn't exist")
		}
		if strings.Contains(q, "multi_source_summary") && c.d.mode == "market-missing-summary" {
			return nil, errors.New("Error 1054: Unknown column 'multi_source_summary'")
		}
		if c.d.mode == "market-missing-revoked" && strings.Contains(q, "COALESCE(ei.revoked,0)") {
			return nil, errors.New("Error 1054: Unknown column 'revoked'")
		}
		if len(args) != 2 || args[0].Value != "US" || args[1].Value != int64(5) {
			return nil, errors.New("unexpected market args")
		}
		return &digestReviewRows{cols: []string{"id", "summary", "type", "surprise", "sentiment", "sources", "velocity", "risk"}, rows: [][]driver.Value{{int64(7), "聚合摘要", "earnings", float64(-2.4), float64(-.4), int64(4), float64(2.1), int64(1)}}}, nil
	}
	if strings.Contains(q, "FROM sentiment_entity_impact ei") {
		if c.d.mode == "digest-missing-table" && strings.Contains(q, "LEFT JOIN sentiment_event_cluster") {
			return nil, errors.New("Error 1146: Table doesn't exist")
		}
		if strings.Contains(q, "multi_source_summary") && c.d.mode == "digest-missing-columns" {
			return nil, errors.New("Error 1054: Unknown column 'multi_source_summary'")
		}
		if c.d.mode == "digest-missing-revoked" && strings.Contains(q, "COALESCE(ei.revoked,0)") {
			return nil, errors.New("Error 1054: Unknown column 'revoked'")
		}
		if len(args) != 3 || args[0].Value != "US" || args[1].Value != "NVDA" || args[2].Value != int64(3) {
			return nil, errors.New("unexpected digest args")
		}
		return &digestReviewRows{cols: []string{"type", "role", "surprise", "risk", "sources", "summary"}, rows: [][]driver.Value{{"earnings_beat", "company", float64(1.7), int64(1), int64(3), "NVIDIA 多源财报摘要"}}}, nil
	}
	return &digestReviewRows{cols: []string{"x"}}, nil
}
func (r *digestReviewRows) Columns() []string { return r.cols }
func (r *digestReviewRows) Close() error      { return nil }
func (r *digestReviewRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.i])
	r.i++
	return nil
}
func newDigestReviewService(mode string) (*Service, *digestReviewDB, func()) {
	d := &digestReviewDB{mode: mode}
	db := sql.OpenDB(&digestReviewConnector{d: d})
	return NewServiceWithDB(db, mwcfg.Config{}), d, func() { _ = db.Close() }
}

func TestMarketReviewCoreClustersQueryAndInjection(t *testing.T) {
	svc, d, closeDB := newDigestReviewService("")
	defer closeDB()
	clusters := svc.loadMarketHighImpactClusters(context.Background(), "US", 5)
	if len(clusters) != 1 || clusters[0]["summary"] != "聚合摘要" {
		t.Fatalf("multi-source summary not preferred: %#v", clusters)
	}
	q := d.queries[0]
	for _, part := range []string{"multi_source_summary", "ei.market = ?", "COALESCE(ei.revoked,0) = 0", "ORDER BY hr DESC, ABS(c.surprise) DESC", "LIMIT ?"} {
		if !strings.Contains(q, part) {
			t.Fatalf("query missing %q: %s", part, q)
		}
	}
	ctx := map[string]interface{}{"news": []map[string]interface{}{{"headline": "existing"}}}
	addMarketCoreClustersToReviewContext(ctx, clusters)
	news := ctx["news"].([]map[string]interface{})
	if len(news) != 2 || !strings.Contains(news[0]["headline"].(string), "市场核心事件簇（多源聚合）") || !strings.Contains(news[0]["summary"].(string), "聚合摘要") {
		t.Fatalf("core event context not injected: %#v", ctx)
	}
}

func TestMarketReviewFallbackAndMissingTable(t *testing.T) {
	svc, d, closeDB := newDigestReviewService("market-missing-revoked")
	got := svc.loadMarketHighImpactClusters(context.Background(), "US", 5)
	closeDB()
	if len(got) != 1 || len(d.queries) != 3 || strings.Contains(d.queries[2], "multi_source_summary") || strings.Contains(d.queries[2], "revoked") {
		t.Fatalf("market schema fallback failed: got=%v queries=%d", got, len(d.queries))
	}
	svc, d, closeDB = newDigestReviewService("market-missing-table")
	defer closeDB()
	if got = svc.loadMarketHighImpactClusters(context.Background(), "US", 5); len(got) != 0 || len(d.queries) != 1 {
		t.Fatalf("missing table should return empty without retries: %#v %d", got, len(d.queries))
	}
}

func TestDigestLoadsRecentUnrevokedEventClustersAndFallsBack(t *testing.T) {
	svc, d, closeDB := newDigestReviewService("")
	events := svc.loadDigestEventClusters(context.Background(), "US", "NVDA", 3)
	closeDB()
	if len(events) != 1 || events[0]["summary"] != "NVIDIA 多源财报摘要" {
		t.Fatalf("event cluster not loaded: %#v", events)
	}
	q := d.queries[0]
	for _, part := range []string{"multi_source_summary", "ei.market=?", "ei.symbol=?", "INTERVAL 72 HOUR", "COALESCE(ei.revoked,0)=0", "ORDER BY ei.high_risk DESC, ABS(ei.surprise) DESC"} {
		if !strings.Contains(q, part) {
			t.Fatalf("digest query missing %q: %s", part, q)
		}
	}
	for _, mode := range []string{"digest-missing-columns", "digest-missing-revoked"} {
		svc, d, closeDB = newDigestReviewService(mode)
		got := svc.loadDigestEventClusters(context.Background(), "US", "NVDA", 3)
		closeDB()
		if len(got) != 1 || len(d.queries) < 2 {
			t.Fatalf("%s fallback failed: events=%v queries=%d", mode, got, len(d.queries))
		}
	}
	svc, d, closeDB = newDigestReviewService("digest-missing-table")
	defer closeDB()
	if got := svc.loadDigestEventClusters(context.Background(), "US", "NVDA", 3); len(got) != 1 || len(d.queries) != 3 {
		t.Fatalf("missing cluster table should fall back to impact summary: %v %d", got, len(d.queries))
	}
}
