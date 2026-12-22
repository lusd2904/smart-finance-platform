package jobspec

import (
	"errors"
	"fmt"
	"testing"
)

func TestPermanentErrorChain(t *testing.T) {
	if Permanent(nil) != nil {
		t.Fatal("Permanent(nil) must return nil")
	}
	if IsPermanent(nil) {
		t.Fatal("IsPermanent(nil) must be false")
	}
	if IsPermanent(errors.New("transient")) {
		t.Fatal("plain error must not be permanent")
	}
	base := errors.New("missing api key")
	pErr := Permanent(base)
	if !IsPermanent(pErr) {
		t.Fatal("expected IsPermanent(pErr) to be true")
	}
	if !errors.Is(pErr, base) {
		t.Fatal("expected Unwrap to preserve underlying error identity")
	}
	wrapped := fmt.Errorf("sentiment analyze: %w", pErr)
	if !IsPermanent(wrapped) {
		t.Fatal("expected IsPermanent to detect wrapped permanent error")
	}
	if wrapped.Error() != "sentiment analyze: missing api key" {
		t.Fatalf("unexpected wrapped error text: %q", wrapped.Error())
	}
}

func TestSlowLLMJobTypesIncludeLongRunningJobs(t *testing.T) {
	for _, jobType := range []string{"stock_pick_run", "learner_run", "research_reanalyze", "ai_batch"} {
		if !SlowLLMJobTypes[jobType] {
			t.Errorf("%s must be marked as a slow LLM job", jobType)
		}
	}
}

func TestRoutingAndIndexHelpers(t *testing.T) {
	if got := GroupFor("eod_kline_sync"); got != QueueMarket {
		t.Fatalf("eod_kline_sync group=%q", got)
	}
	if got := GroupFor("factor_scan"); got != QueueQuant {
		t.Fatalf("factor_scan group=%q", got)
	}
	if got := GroupFor("sentiment_analyze"); got != QueueLLM {
		t.Fatalf("sentiment_analyze group=%q", got)
	}
	if got := GroupFor("unknown_custom_job"); got != QueueMarket {
		t.Fatalf("unknown fallback group=%q", got)
	}
	if ActiveIndexKey(QueueLLM) != "sfp:job:active_idx:llm" || ActiveIndexKey("") != "" {
		t.Fatal("unexpected ActiveIndexKey output")
	}
	if SlowIndexKey(QueueLLM) != "sfp:job:slow_idx:llm" || SlowIndexKey("") != "" {
		t.Fatal("unexpected SlowIndexKey output")
	}
	if !KnownType("research_reanalyze") || KnownType("nope") {
		t.Fatal("unexpected KnownType output")
	}
	if len(AllTypes()) != len(JobGroups) || len(CopyGroups()) != len(JobGroups) {
		t.Fatal("unexpected AllTypes/CopyGroups lengths")
	}
}

func TestPhaseFiveJobsRouteToExpectedQueues(t *testing.T) {
	for _, jobType := range []string{"sector_backfill", "microstructure_compute", "smart_money_sync", "macro_calendar_sync"} {
		if got := GroupFor(jobType); got != QueueMarket || !KnownType(jobType) {
			t.Errorf("%s: got queue %q, known=%t; want market, true", jobType, got, KnownType(jobType))
		}
	}
	if got := GroupFor("falsification_watch"); got != QueueLLM || !KnownType("falsification_watch") {
		t.Errorf("falsification_watch: got queue %q, known=%t; want llm, true", got, KnownType("falsification_watch"))
	}
}
