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
