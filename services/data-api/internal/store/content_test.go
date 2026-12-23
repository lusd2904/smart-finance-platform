package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestValidatePublicURLBlocksSSRF(t *testing.T) {
	badURLs := []string{
		"",
		"file:///etc/passwd",
		"ftp://example.com/news",
		"http://user:pass@example.com/news",
		"http://localhost:8080/health",
		"http://127.0.0.1/metrics",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://172.16.0.5/secret",
		"http://192.168.1.1/",
		"http://100.64.0.1/",
		"http://metadata.internal/",
		"http://foo.local/",
		"http://[::1]/",
	}
	for _, u := range badURLs {
		if err := validatePublicURL(u); err == nil {
			t.Fatalf("expected SSRF URL %q to be blocked", u)
		}
	}
	if err := validatePublicURL("https://www.reuters.com/markets/us/"); err != nil {
		t.Fatalf("expected public https URL to be allowed, got %v", err)
	}
}

func TestContentFallbackAnnouncementHasNoMarketColumn(t *testing.T) {
	var sawSQL string
	var sawArgs []driver.NamedValue
	db := sql.OpenDB(streakConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		sawSQL = q
		sawArgs = args
		return &streakRows{count: 9, rows: [][]driver.Value{
			{"2026Q3", "8-K", "0001-26-000001", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "https://sec.gov/1", "0000320193", 1.8, 1.6, "released"},
		}}, nil
	}})
	defer db.Close()
	items, src := (&DB{sql: db}).contentFallback(context.Background(), "AAPL", "US", "announcement", 5)
	if src != "sec_edgar" || len(items) != 1 {
		t.Fatalf("fallback items=%v src=%q", items, src)
	}
	if strings.Contains(sawSQL, "AND market = ?") || len(sawArgs) != 2 {
		t.Fatalf("research_earnings_calendar must not filter by nonexistent market column: sql=%s args=%v", sawSQL, sawArgs)
	}
}

func TestContentRefreshRateLimitAndPageBudget(t *testing.T) {
	contentRefreshMu.Lock()
	contentRefreshAt = map[string]time.Time{}
	contentRefreshMu.Unlock()

	now := time.Now()
	if !allowContentRefresh("AAPL|US|news", now) {
		t.Fatal("first refresh should be allowed")
	}
	if allowContentRefresh("AAPL|US|news", now.Add(5*time.Second)) {
		t.Fatal("second refresh within cooldown should be rate-limited")
	}
	if !allowContentRefresh("AAPL|US|news", now.Add(contentRefreshCooldown+time.Second)) {
		t.Fatal("refresh after cooldown should be allowed")
	}
	if contentPageFetchBudget != 3*time.Second {
		t.Fatalf("contentPageFetchBudget=%v, want 3s", contentPageFetchBudget)
	}
	// Expired budget context returns immediately without making network requests.
	expiredCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := fetchPageText(expiredCtx, http.DefaultClient, "https://www.reuters.com/markets/us/"); got != "" {
		t.Fatalf("expected empty result on canceled budget ctx, got %q", got)
	}
}
