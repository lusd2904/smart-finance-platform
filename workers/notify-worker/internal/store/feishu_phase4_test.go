package store

import (
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/timeutil"
)

func TestPhase4UrgencyRoutingAndRoles(t *testing.T) {
	item := HighRiskEventAlertItem{Sentiment: -0.9, Surprise: -3, RepSource: "sec_edgar", Role: "direct"}
	if got := urgencyForEvent(item, 1.2); got < 1.2 {
		t.Fatalf("expected P0 urgency, got %.3f", got)
	}
	if sourceWeight("reuters") != 0.8 || sourceWeight("rss") != 0.65 || sourceWeight("x_monitor") != 0.35 {
		t.Fatal("source tier weights do not match the shared contract")
	}
	if roleWeight("upstream") != 0.6 || roleWeight("competitor") != 0.4 || roleWeight("incidental") != 0 {
		t.Fatal("role weights do not match the routing contract")
	}
	if routeHighRisk(1.3, "sec_edgar", 1, "incidental") != "P2" {
		t.Fatal("incidental impact must not produce a red card")
	}
	if routeHighRisk(1.2, "reuters", 2, "direct") != "P0" {
		t.Fatal("independently corroborated event should route as P0")
	}
	if routeHighRisk(0.8, "reuters", 1, "direct") != "P1" {
		t.Fatal("expected P1 route")
	}
}

func TestPhase4DueNowAcrossMidnightAndMarkdownURL(t *testing.T) {
	now := time.Date(2026, 9, 3, 11, 0, 0, 0, time.UTC) // 19:00 Shanghai
	if !dueNow("18:58", timeutil.ShanghaiTZ, now) {
		t.Fatal("18:58 should still be inside the five minute window at 19:00")
	}
	if sanitizeMarkdownURL("javascript:alert(1)") != "" {
		t.Fatal("unsafe scheme must not render as a link")
	}
	url := sanitizeMarkdownURL("https://example.test/a(b).c")
	if !strings.Contains(url, "%28") || !strings.Contains(url, "%29") {
		t.Fatalf("markdown URL delimiters were not escaped: %q", url)
	}
}

func TestPhase4ClarificationCardAndSymbolSQL(t *testing.T) {
	for _, tc := range []struct{ symbol, market, want string }{
		{"00700.HK", "HK", "0700"}, {"0700", "HK", "0700"}, {"600519.SH", "CN", "600519"}, {"600519", "CN", "600519"},
	} {
		if got := canonicalAlertSymbol(tc.symbol, tc.market); got != tc.want {
			t.Errorf("canonical symbol %s/%s = %s, want %s", tc.symbol, tc.market, got, tc.want)
		}
	}
	card := buildHighRiskClarificationCard([]HighRiskEventAlertItem{{Symbol: "600519", Market: "CN", VerificationState: "refuted"}})
	header := card["card"].(map[string]interface{})["header"].(map[string]interface{})
	if header["template"] != "green" {
		t.Fatalf("expected green clarification card, got %v", header["template"])
	}
	if !strings.Contains(canonicalSQLSymbol("w.symbol", "w.market"), "REPLACE") {
		t.Fatal("expected SQL symbol normalization expression")
	}
	orange := buildHighRiskEventCardWithTemplate([]HighRiskEventAlertItem{{Symbol: "NVDA"}}, "orange", "聚合摘要")
	if got := orange["card"].(map[string]interface{})["header"].(map[string]interface{})["template"]; got != "orange" {
		t.Fatalf("expected orange summary, got %v", got)
	}
}
