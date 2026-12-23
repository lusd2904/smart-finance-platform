package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/newscollect"
)

func TestResolveNewsEffectiveTime(t *testing.T) {
	pub := time.Date(2026, 12, 15, 8, 30, 0, 0, time.FixedZone("offset", 8*60*60))
	created := pub.Add(-2 * time.Hour)
	tests := []struct {
		name         string
		pub, created sql.NullTime
		want         time.Time
		source       string
		valid        bool
	}{
		{name: "publication time preferred", pub: sql.NullTime{Time: pub, Valid: true}, created: sql.NullTime{Time: created, Valid: true}, want: pub.UTC(), source: "pub_time", valid: true},
		{name: "creation time fallback", created: sql.NullTime{Time: created, Valid: true}, want: created.UTC(), source: "create_time", valid: true},
		{name: "both missing", source: "missing"},
		{name: "zero timestamp falls back", pub: sql.NullTime{Time: time.Time{}, Valid: true}, created: sql.NullTime{Time: created, Valid: true}, want: created.UTC(), source: "create_time", valid: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, source, ok := resolveNewsEffectiveTime(tc.pub, tc.created)
			if ok != tc.valid || source != tc.source || !got.Equal(tc.want) {
				t.Fatalf("resolve got (%v, %q, %v), want (%v, %q, %v)", got, source, ok, tc.want, tc.source, tc.valid)
			}
			if !ok && !got.IsZero() {
				t.Fatalf("missing time must remain zero, got %v", got)
			}
		})
	}
}

func TestSentimentLiveAndBackfillWindowsAreExclusiveAtBoundary(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-30 * time.Minute)
	maxAge := now.Add(-72 * time.Hour)
	cases := []struct {
		name                   string
		created                sql.NullTime
		pub                    sql.NullTime
		wantLive, wantBackfill bool
	}{
		{name: "recent publication", created: sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, pub: sql.NullTime{Time: now.Add(-20 * time.Minute), Valid: true}, wantLive: true},
		{name: "missing publication falls into live by creation time", created: sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, wantLive: true},
		{name: "exact live cutoff stays in live window", created: sql.NullTime{Time: cutoff, Valid: true}, pub: sql.NullTime{Time: cutoff, Valid: true}, wantLive: true},
		{name: "just before live cutoff enters backfill", created: sql.NullTime{Time: cutoff.Add(-time.Nanosecond), Valid: true}, pub: sql.NullTime{Time: cutoff.Add(-time.Nanosecond), Valid: true}, wantBackfill: true},
		{name: "old publication enters backfill despite recent ingestion", created: sql.NullTime{Time: now.Add(-10 * time.Minute), Valid: true}, pub: sql.NullTime{Time: now.Add(-25 * time.Hour), Valid: true}, wantBackfill: true},
		{name: "older than max age is outside analysis windows", created: sql.NullTime{Time: maxAge.Add(-time.Second), Valid: true}, pub: sql.NullTime{Time: maxAge.Add(-time.Second), Valid: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			effective, _, hasTime := resolveNewsEffectiveTime(tc.pub, tc.created)
			live := hasTime && tc.created.Valid && !tc.created.Time.Before(cutoff) && !effective.Before(now.Add(-24*time.Hour))
			backfill := !hasTime || (tc.created.Valid && !tc.created.Time.Before(maxAge) && (tc.created.Time.Before(cutoff) || (tc.pub.Valid && tc.pub.Time.Before(now.Add(-24*time.Hour)))))
			if live != tc.wantLive || backfill != tc.wantBackfill {
				t.Fatalf("live=%v backfill=%v, want %v/%v", live, backfill, tc.wantLive, tc.wantBackfill)
			}
			if live && backfill {
				t.Fatal("live and backfill windows overlap")
			}
		})
	}
}

func TestSentimentWindowSQLKeepsNullableTimeBranchesAndQuarantine(t *testing.T) {
	if !strings.Contains(liveEffectiveTimeSQL, "pub_time IS NOT NULL") || !strings.Contains(liveEffectiveTimeSQL, "pub_time IS NULL AND create_time IS NOT NULL") {
		t.Fatalf("live SQL must explicitly branch on nullable publication time: %s", liveEffectiveTimeSQL)
	}
	if strings.Contains(liveEffectiveTimeSQL, "COALESCE") {
		t.Fatal("live time filter must preserve explicit index-friendly branches")
	}
	if !strings.Contains(liveEffectiveTimeSQL, "create_time >= DATE_SUB") {
		t.Fatal("missing create_time fallback")
	}
	if !strings.Contains(missingTimeArchiveSQL, "'missing_time'") || !strings.Contains(missingTimeArchiveSQL, "INSERT IGNORE") {
		t.Fatalf("missing-time quarantine must archive idempotently with an explicit reason: %s", missingTimeArchiveSQL)
	}
}

type sentimentInsertTestConnector struct {
	insertArgs [][]driver.NamedValue
	archived   bool
}

func (c *sentimentInsertTestConnector) Connect(context.Context) (driver.Conn, error) {
	return &sentimentInsertTestConn{c: c}, nil
}
func (*sentimentInsertTestConnector) Driver() driver.Driver { return nil }

type sentimentInsertTestConn struct{ c *sentimentInsertTestConnector }

func (c *sentimentInsertTestConn) Prepare(q string) (driver.Stmt, error) {
	return &sentimentInsertTestStmt{c: c.c, q: q}, nil
}
func (*sentimentInsertTestConn) Close() error              { return nil }
func (*sentimentInsertTestConn) Begin() (driver.Tx, error) { return &sentimentInsertTestTx{}, nil }
func (*sentimentInsertTestConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "SELECT uniq_hash FROM sentiment_news") {
		return &symbolPhase3Rows{cols: []string{"uniq_hash"}}, nil
	}
	if strings.Contains(q, "information_schema.COLUMNS") {
		return &symbolPhase3Rows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(1)}}}, nil
	}
	return &symbolPhase3Rows{cols: []string{"v"}}, nil
}
func (c *sentimentInsertTestConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "INSERT IGNORE INTO sentiment_news_dropped") {
		c.c.archived = true
	}
	return driver.RowsAffected(1), nil
}

type sentimentInsertTestStmt struct {
	c *sentimentInsertTestConnector
	q string
}

func (*sentimentInsertTestStmt) Close() error  { return nil }
func (*sentimentInsertTestStmt) NumInput() int { return -1 }
func (*sentimentInsertTestStmt) Exec([]driver.Value) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}
func (*sentimentInsertTestStmt) Query([]driver.Value) (driver.Rows, error) {
	return &symbolPhase3Rows{cols: []string{"v"}}, nil
}
func (s *sentimentInsertTestStmt) ExecContext(_ context.Context, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(s.q, "INSERT IGNORE INTO sentiment_news ") {
		s.c.insertArgs = append(s.c.insertArgs, append([]driver.NamedValue(nil), args...))
		return clusterInsertResult{id: int64(len(s.c.insertArgs)), rows: 1}, nil
	}
	return driver.RowsAffected(1), nil
}

type sentimentInsertTestTx struct{}

func (*sentimentInsertTestTx) Commit() error   { return nil }
func (*sentimentInsertTestTx) Rollback() error { return nil }

func TestInsertSentimentNewsQuarantinesZeroPubTime(t *testing.T) {
	conn := &sentimentInsertTestConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	validPub := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	saved, err := (&Service{db: db}).insertSentimentNews(context.Background(), []newscollect.Item{
		{Source: "eastmoney", Title: "valid news", Content: "body", PubTime: validPub, UniqHash: "h-valid"},
		{Source: "eastmoney", Title: "missing time news", Content: "body", PubTime: time.Time{}, UniqHash: "h-zero"},
	})
	if err != nil {
		t.Fatalf("insertSentimentNews failed: %v", err)
	}
	if saved != 1 {
		t.Fatalf("only valid timed news should count as active saved, got %d", saved)
	}
	if len(conn.insertArgs) != 2 {
		t.Fatalf("expected 2 inserts, got %d", len(conn.insertArgs))
	}
	// [4]=pub_time, [7]=skip_analysis
	if conn.insertArgs[0][4].Value == nil || conn.insertArgs[0][7].Value != int64(0) {
		t.Fatalf("valid news must have non-nil pub_time and skip_analysis=0: %+v", conn.insertArgs[0])
	}
	if conn.insertArgs[1][4].Value != nil || conn.insertArgs[1][7].Value != int64(1) {
		t.Fatalf("zero pub_time news must be inserted with NULL pub_time and skip_analysis=1: %+v", conn.insertArgs[1])
	}
	if !conn.archived {
		t.Fatal("zero pub_time news must be archived to sentiment_news_dropped")
	}
}
