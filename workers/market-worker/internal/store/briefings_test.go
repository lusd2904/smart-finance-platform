package store

import (
	"strings"
	"testing"
)

func TestInsertBriefingsSQLMatchesProductionSchema(t *testing.T) {
	sql := strings.ToLower(insertBriefingsSQL)
	if strings.Contains(sql, "create_time") || strings.Contains(sql, "update_time") {
		t.Fatalf("finance_briefing has no audit columns: %s", insertBriefingsSQL)
	}
	for _, col := range []string{
		"market", "briefing_type", "headline", "summary", "source_name",
		"source_link", "payload_json", "generated_at", "expires_at",
	} {
		if !strings.Contains(sql, col) {
			t.Fatalf("missing column %s in insert SQL", col)
		}
	}
	placeholderCount := strings.Count(insertBriefingsSQL, "?")
	if placeholderCount != 9 {
		t.Fatalf("expected 9 placeholders, got %d", placeholderCount)
	}
}

func TestCleanBriefingTextStripsHTMLEntitiesAndNbsp(t *testing.T) {
	raw := `<a href="https://example.com">美股收涨&nbsp;&nbsp;标普500创高</a>&amp;nbsp;&quot;科技股&quot;&#39;领涨&#39;`
	got := cleanBriefingText(raw)
	if strings.Contains(got, "&nbsp;") || strings.Contains(got, "&amp;") || strings.Contains(got, "&quot;") || strings.Contains(got, "<a") {
		t.Fatalf("HTML entities/tags not cleaned: %q", got)
	}
	want := `美股收涨 标普500创高 "科技股"'领涨'`
	if got != want {
		t.Fatalf("cleanBriefingText=%q want %q", got, want)
	}
}
