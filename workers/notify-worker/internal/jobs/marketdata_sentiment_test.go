package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

// sentCaptureConnector 复用 msCaptureConnector 记录 SQL 与参数；对 sentiment_analysis 查询返回一条 create_time 可控的记录。
type sentCaptureConnector struct {
	*msCaptureConnector
	createTime time.Time
}

func (c *sentCaptureConnector) Connect(context.Context) (driver.Conn, error) {
	return &sentCaptureConn{msCaptureConn: &msCaptureConn{c: c.msCaptureConnector}, createTime: c.createTime}, nil
}

type sentCaptureConn struct {
	*msCaptureConn
	createTime time.Time
}

func (c *sentCaptureConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if _, err := c.msCaptureConn.QueryContext(ctx, q, args); err != nil {
		return nil, err
	}
	if !strings.Contains(q, "FROM sentiment_analysis") {
		return &stockPickP5Rows{}, nil
	}
	return &stockPickP5Rows{
		cols: []string{"summary", "us_score", "hk_score", "a_score", "us_direction", "hk_direction", "a_direction", "us_reason", "hk_reason", "a_reason", "create_time", "model_name"},
		rows: [][]driver.Value{{"偏暖震荡", 2.0, 1.0, 1.0, "bull", "neutral", "neutral", "r1", "r2", "r3", c.createTime, "mock"}},
	}, nil
}

func newSentCaptureService(t *testing.T, createTime time.Time) (*Service, *msCaptureConnector) {
	t.Helper()
	inner := &msCaptureConnector{}
	db := sql.OpenDB(&sentCaptureConnector{msCaptureConnector: inner, createTime: createTime})
	t.Cleanup(func() { _ = db.Close() })
	return &Service{db: db}, inner
}

func assertSentimentQuery(t *testing.T, q string, backfill bool) {
	t.Helper()
	if backfill {
		assertMSQuery(t, q, []string{"FROM sentiment_analysis WHERE status = '0' AND create_time < ? ORDER BY create_time DESC LIMIT 1"}, msNoColumnFuncs)
		return
	}
	assertMSQuery(t, q, []string{"FROM sentiment_analysis WHERE status = '0' ORDER BY create_time DESC LIMIT 1"},
		append([]string{"create_time <"}, msNoColumnFuncs...))
}

func TestMarketSentimentStaleBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	cst := time.FixedZone("CST", 8*3600)
	cases := []struct {
		name       string
		createTime time.Time
		backfill   bool
		wantStale  bool
		wantAge    int
	}{
		{"5h59m fresh", now.Add(-5*time.Hour - 59*time.Minute), false, false, 359},
		{"exactly 6h not stale", now.Add(-6 * time.Hour), false, false, 360},
		{"6h plus 1s stale", now.Add(-6*time.Hour - time.Second), false, true, 360},
		{"7h stale", now.Add(-7 * time.Hour), false, true, 420},
		{"no data", time.Time{}, false, true, -1},
		{"no data backfill", time.Time{}, true, true, -1},
		{"backfill never stale", now.Add(-30 * time.Hour), true, false, 1800},
		{"clock skew future", now.Add(5 * time.Minute), false, false, 0},
		{"clock skew future backfill", now.Add(time.Hour), true, false, 0},
		{"zoned value same instant", now.Add(-time.Hour).In(cst), false, false, 60},
	}
	for _, tc := range cases {
		stale, age := marketSentimentStale(tc.createTime, now, tc.backfill)
		if stale != tc.wantStale || age != tc.wantAge {
			t.Fatalf("%s: got stale=%v ageMin=%d want stale=%v ageMin=%d", tc.name, stale, age, tc.wantStale, tc.wantAge)
		}
	}
	if marketSentimentStaleAfter != 6*time.Hour {
		t.Fatalf("threshold changed: %v", marketSentimentStaleAfter)
	}
}

func TestLoadLatestSentimentRealtimeNoDateFilter(t *testing.T) {
	mkts := withPickToday(t, "2026-12-10")
	svc, conn := newSentCaptureService(t, time.Now().Add(-10*time.Minute))
	asOfs := []string{"", "2026-12-10", " 2026-12-11 "}
	for _, asOf := range asOfs {
		out, err := svc.loadLatestSentiment(context.Background(), "US", asOf)
		if err != nil {
			t.Fatalf("asOf %q: %v", asOf, err)
		}
		if out["stale"] != false || out["ageMin"] != 10 || out["summary"] != "偏暖震荡" || out["analyzedAt"] == nil {
			t.Fatalf("asOf %q: unexpected %v", asOf, out)
		}
	}
	if len(conn.queries) != len(asOfs) {
		t.Fatalf("want %d queries, got %d", len(asOfs), len(conn.queries))
	}
	for i, q := range conn.queries {
		assertSentimentQuery(t, q, false)
		if len(conn.args[i]) != 0 {
			t.Fatalf("query %d args got %v", i, conn.args[i])
		}
	}
	assertMSMarkets(t, mkts, "US")
}

func TestLoadLatestSentimentRealtimeStale(t *testing.T) {
	svc, _ := newSentCaptureService(t, time.Now().Add(-7*time.Hour))
	out, err := svc.loadLatestSentiment(context.Background(), "", "")
	if err != nil || out["stale"] != true || out["ageMin"] != 420 || out["summary"] != "偏暖震荡" {
		t.Fatalf("got %v err %v", out, err)
	}
}

func TestLoadLatestSentimentBackfillCutoff(t *testing.T) {
	cases := []struct {
		name, today, asOf, wantUpper string
		createTime                   time.Time
		wantAge                      int
	}{
		{"same month", "2026-12-10", "2026-12-05", "2026-12-06", time.Date(2026, 12, 5, 7, 0, 0, 0, time.UTC), 17 * 60},
		{"cross year", "2027-01-04", "2026-12-31", "2027-01-01", time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), 12 * 24 * 60},
	}
	for _, tc := range cases {
		mkts := withPickToday(t, tc.today)
		svc, conn := newSentCaptureService(t, tc.createTime)
		out, err := svc.loadLatestSentiment(context.Background(), "CN", tc.asOf)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(conn.queries) != 1 {
			t.Fatalf("%s: want 1 query, got %d", tc.name, len(conn.queries))
		}
		assertSentimentQuery(t, conn.queries[0], true)
		if !reflect.DeepEqual(conn.args[0], []any{tc.wantUpper}) {
			t.Fatalf("%s: args got %v", tc.name, conn.args[0])
		}
		if out["stale"] != false || out["ageMin"] != tc.wantAge {
			t.Fatalf("%s: backfill must not be stale, got %v", tc.name, out)
		}
		assertMSMarkets(t, mkts, "CN")
	}
}

func TestLoadLatestSentimentInvalidAsOfFailsClosed(t *testing.T) {
	withPickToday(t, "2026-12-10")
	svc, conn := newSentCaptureService(t, time.Now())
	want := map[string]interface{}{"stale": true, "ageMin": -1}
	for _, asOf := range []string{"bad", "2026/12/09", "2026-13-01"} {
		out, err := svc.loadLatestSentiment(context.Background(), "US", asOf)
		if err != nil || !reflect.DeepEqual(out, want) {
			t.Fatalf("asOf %q: got %v err %v", asOf, out, err)
		}
	}
	if len(conn.queries) != 0 {
		t.Fatalf("invalid asOf must not query, got %d", len(conn.queries))
	}
}

func TestLoadLatestSentimentNoRows(t *testing.T) {
	svc, conn := newMSCaptureService(t)
	out, err := svc.loadLatestSentiment(context.Background(), "", "")
	want := map[string]interface{}{"stale": true, "ageMin": -1}
	if err != nil || !reflect.DeepEqual(out, want) {
		t.Fatalf("got %v err %v", out, err)
	}
	if len(conn.queries) != 1 {
		t.Fatalf("want 1 query, got %d", len(conn.queries))
	}
}

func TestPickMarketSentiment(t *testing.T) {
	field := market.SentimentField["US"]
	if field == "" {
		t.Fatalf("missing US sentiment field")
	}
	raw, review, stale, age := pickMarketSentiment(map[string]interface{}{"summary": "偏暖震荡", field: 2.0, "stale": false, "ageMin": 30}, "US")
	if raw == nil || *raw != 2 || review != "偏暖震荡" || stale || age != 30 {
		t.Fatalf("fresh: raw=%v review=%q stale=%v age=%d", raw, review, stale, age)
	}
	raw, _, _, _ = pickMarketSentiment(map[string]interface{}{"summary": "x", field: 3, "stale": false, "ageMin": 0}, "US")
	if raw == nil || *raw != 3 {
		t.Fatalf("int score: raw=%v", raw)
	}
	cases := []struct {
		name    string
		in      map[string]interface{}
		wantAge int
	}{
		{"stale", map[string]interface{}{"summary": "旧总结", field: 8.0, "stale": true, "ageMin": 400}, 400},
		{"no data", map[string]interface{}{"stale": true, "ageMin": -1}, -1},
		{"missing stale key fails closed", map[string]interface{}{"summary": "x", field: 2.0}, -1},
	}
	for _, tc := range cases {
		raw, review, stale, age := pickMarketSentiment(tc.in, "US")
		if raw != nil || review != "市场舆情数据已过期" || !stale || age != tc.wantAge {
			t.Fatalf("%s: raw=%v review=%q stale=%v age=%d", tc.name, raw, review, stale, age)
		}
		if market.NormalizeSentiment(raw) != 50 {
			t.Fatalf("%s: stale sentiment must be neutral", tc.name)
		}
	}
}
