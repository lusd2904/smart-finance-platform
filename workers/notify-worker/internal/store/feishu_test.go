package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/timeutil"
)

func TestDueNowUsesShanghaiWhenTimezoneInvalid(t *testing.T) {
	// 18:32 CST = 10:32 UTC
	now := time.Date(2026, 9, 3, 10, 32, 0, 0, time.UTC)
	if !dueNow("18:30", "Invalid/Timezone", now) {
		t.Fatal("dueNow should fall back to Shanghai for invalid timezone")
	}
}

func TestDueNowRespectsPushWindow(t *testing.T) {
	now := time.Date(2026, 9, 3, 10, 31, 0, 0, time.UTC) // 18:31 CST
	if !dueNow("18:30", timeutil.ShanghaiTZ, now) {
		t.Fatal("expected push window to match 18:30-18:34 CST")
	}
	early := time.Date(2026, 9, 3, 10, 20, 0, 0, time.UTC) // 18:20 CST
	if dueNow("18:30", timeutil.ShanghaiTZ, early) {
		t.Fatal("18:20 CST should be before push window")
	}
}

func TestShouldTriggerSentimentAlert(t *testing.T) {
	if !shouldTriggerSentimentAlert(-50, 0) {
		t.Fatal("score <= -50 should trigger alert")
	}
	if !shouldTriggerSentimentAlert(-20, 3.0) {
		t.Fatal("ratio >= 3.0 and score <= -20 should trigger alert")
	}
	if shouldTriggerSentimentAlert(-20, 2.5) {
		t.Fatal("score -20 without 3x news surge should not trigger alert")
	}
	if shouldTriggerSentimentAlert(10, 4.0) {
		t.Fatal("positive sentiment with news surge should not trigger negative risk alert")
	}
}

func TestBuildSentimentAlertCardAndDedup(t *testing.T) {
	card := buildSentimentAlertCard([]SentimentAlertItem{
		{UserID: 1, Symbol: "TSLA", Market: "US", Name: "特斯拉", Score: -62.5, EventRatio: 3.4, LastTitle: "负面突发报道"},
	}, "2026-12-04")
	cardMap := card["card"].(map[string]interface{})
	header := cardMap["header"].(map[string]interface{})
	if header["template"] != "red" {
		t.Fatalf("expected red template, got %v", header["template"])
	}
	elems := cardMap["elements"].([]map[string]interface{})
	text := elems[1]["text"].(map[string]interface{})["content"].(string)
	if !strings.Contains(text, "TSLA/US") || !strings.Contains(text, "-62.5") || !strings.Contains(text, "3.4") {
		t.Fatalf("unexpected alert card body: %s", text)
	}
	key := alertDedupKey(99, "TSLA", "2026-12-04")
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	releaseAlertDedup(context.Background(), nil, key)
	if !claimAlertDedup(context.Background(), nil, key, now) {
		t.Fatal("first claim should succeed")
	}
	if claimAlertDedup(context.Background(), nil, key, now.Add(time.Minute)) {
		t.Fatal("second claim within 24h should be deduped")
	}
	releaseAlertDedup(context.Background(), nil, key)
}

func TestBuildRatingChangeCard(t *testing.T) {
	upCard := buildRatingChangeCard([]RatingChangeAlertItem{
		{ID: 1, Symbol: "AAPL", VersionNo: 2, OldRating: "持有观望", NewRating: "逢低关注", OldScore: 16, NewScore: 20, Direction: "up", ChangeTime: "2026-12-06 09:00"},
	})
	upHeader := upCard["card"].(map[string]interface{})["header"].(map[string]interface{})
	if upHeader["template"] != "green" {
		t.Fatalf("pure upgrade card should use green header template, got %v", upHeader["template"])
	}

	mixedCard := buildRatingChangeCard([]RatingChangeAlertItem{
		{ID: 1, Symbol: "AAPL", VersionNo: 2, OldRating: "持有观望", NewRating: "逢低关注", OldScore: 16, NewScore: 20, Direction: "up", ChangeTime: "2026-12-06 09:00"},
		{ID: 2, Symbol: "TSLA", VersionNo: 3, OldRating: "逢低关注", NewRating: "不建议买入", OldScore: 19, NewScore: 12, Direction: "down", ChangeTime: "2026-12-06 09:05"},
	})
	mixHeader := mixedCard["card"].(map[string]interface{})["header"].(map[string]interface{})
	if mixHeader["template"] != "red" {
		t.Fatalf("card with downgrade should use red header template, got %v", mixHeader["template"])
	}
	elems := mixedCard["card"].(map[string]interface{})["elements"].([]map[string]interface{})
	bodyText := elems[1]["text"].(map[string]interface{})["content"].(string)
	if !strings.Contains(bodyText, "TSLA") || !strings.Contains(bodyText, "下调") || !strings.Contains(bodyText, "AAPL") || !strings.Contains(bodyText, "上调") {
		t.Fatalf("unexpected rating change body: %s", bodyText)
	}
}

func TestBuildHighRiskEventCard(t *testing.T) {
	card := buildHighRiskEventCard([]HighRiskEventAlertItem{
		{
			ImpactID:     1,
			ClusterID:    10,
			Symbol:       "NVDA",
			Market:       "US",
			EventType:    "regulatory_probe",
			Sentiment:    -0.85,
			Surprise:     -1.8,
			RepTitle:     "[SEC 8-K] NVIDIA Investigation",
			RepSource:    "sec_edgar",
			RepURL:       "https://www.sec.gov/1",
			Summary:      "监管立案调查",
			WatchlistHit: true,
		},
	})
	cardMap := card["card"].(map[string]interface{})
	header := cardMap["header"].(map[string]interface{})
	if header["template"] != "red" {
		t.Fatalf("high risk card must use red header template, got %v", header["template"])
	}
	elems := cardMap["elements"].([]map[string]interface{})
	body := elems[1]["text"].(map[string]interface{})["content"].(string)
	if !strings.Contains(body, "NVDA/US") || !strings.Contains(body, "[自选命中]") || !strings.Contains(body, "regulatory_probe") {
		t.Fatalf("unexpected high risk card body: %s", body)
	}
}

type feishuSQLConnector struct{ queries *[]string }

func (c feishuSQLConnector) Connect(context.Context) (driver.Conn, error) {
	return feishuSQLConn{queries: c.queries}, nil
}
func (c feishuSQLConnector) Driver() driver.Driver { return nil }

type feishuSQLConn struct{ queries *[]string }

func (c feishuSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c feishuSQLConn) Close() error                        { return nil }
func (c feishuSQLConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }
func (c feishuSQLConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	*c.queries = append(*c.queries, q)
	if strings.Contains(q, "FROM quant_daily_list\n") || strings.Contains(q, "FROM quant_daily_list ") {
		return &feishuSQLRows{
			cols: []string{"list_id", "trade_date", "item_count", "status"},
			rows: [][]driver.Value{{int64(2), time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC), int64(1), "open"}},
		}, nil
	}
	return &feishuSQLRows{
		cols: []string{"symbol", "market", "signal", "score", "reason"},
		rows: [][]driver.Value{{"NVDA", "US", "BUY", 70.0, "ok"}},
	}, nil
}

type feishuSQLRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *feishuSQLRows) Columns() []string { return r.cols }
func (r *feishuSQLRows) Close() error      { return nil }
func (r *feishuSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestLatestOpenListQuotesSignalColumn(t *testing.T) {
	var queries []string
	db := sql.OpenDB(feishuSQLConnector{queries: &queries})
	defer db.Close()
	svc := &Service{db: db}
	_, items, _, err := svc.latestOpenList(context.Background(), 101)
	if err != nil {
		t.Fatalf("latestOpenList err: %v", err)
	}
	if len(items) != 1 || len(queries) != 2 {
		t.Fatalf("unexpected items=%#v queries=%v", items, queries)
	}
	if !strings.Contains(queries[1], "`signal`") {
		t.Fatalf("quant_daily_list_item query must backtick signal: %s", queries[1])
	}
}
