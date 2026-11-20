package internaljobs

import "testing"

func TestRouterKnownJobs(t *testing.T) {
	r := New("secret", "", "", nil)
	for _, jt := range []string{
		"factor_scan", "sentiment_collect", "req_send", "market_heat_collect",
		"learner_run", "split_adjust", "earnings_calendar_sync",
		"market_heat_snapshot", "symbol_detail_snapshot",
		"research_reanalyze", "symbol_ai_digest",
	} {
		if !r.IsKnown(jt) {
			t.Fatalf("%s should be known", jt)
		}
	}
	if r.IsKnown("strategy_evaluate") {
		t.Fatalf("legacy strategy_evaluate bridge should be removed")
	}
	if r.IsKnown("unknown_job") {
		t.Fatalf("unknown_job should not be known")
	}
}

func TestAuthorizeConstantTime(t *testing.T) {
	r := New("secret-token-123", "", "", nil)
	if !r.Authorize("secret-token-123") {
		t.Fatalf("expected authorized")
	}
	if !r.Authorize("  secret-token-123  ") {
		t.Fatalf("expected trimmed token authorized")
	}
	if r.Authorize("bad") || r.Authorize("") || r.Authorize("secret-token-124") {
		t.Fatalf("expected unauthorized")
	}
	empty := New("", "", "", nil)
	if empty.Authorize("") {
		t.Fatalf("empty configured token must never authorize")
	}
}
