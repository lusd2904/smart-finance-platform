package jobs

import (
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
)

func TestCatalogDelegatesToJobspec(t *testing.T) {
	if len(NativeGoWorkerTypes) != len(jobspec.JobGroups) {
		t.Fatalf("native count=%d want=%d", len(NativeGoWorkerTypes), len(jobspec.JobGroups))
	}
	newJobs := map[string]QueueName{
		"learner_run":            QueueLLM,
		"split_adjust":           QueueMarket,
		"earnings_calendar_sync": QueueMarket,
		"market_heat_snapshot":   QueueMarket,
		"symbol_detail_snapshot": QueueMarket,
		"research_reanalyze":     QueueLLM,
		"symbol_ai_digest":       QueueLLM,
	}
	for jt, wantQ := range newJobs {
		if !KnownType(jt) || !NativeGoWorkerTypes[jt] || !IsDelegatable(jt) {
			t.Fatalf("new job %s should be known and native", jt)
		}
		if err := ValidateType(jt); err != nil {
			t.Fatalf("validate %s: %v", jt, err)
		}
		if got := GroupFor(jt); got != wantQ {
			t.Fatalf("%s queue=%s want=%s", jt, got, wantQ)
		}
		if BridgeLabel(jt) != "redis-go-worker" {
			t.Fatalf("%s bridge label=%q", jt, BridgeLabel(jt))
		}
	}
}

func TestBridgeLabels(t *testing.T) {
	if BridgeLabel("sentiment_collect") != "redis-go-worker" {
		t.Fatalf("expected redis worker for sentiment_collect")
	}
	if BridgeLabel("factor_scan") != "redis-go-worker" {
		t.Fatalf("expected redis worker")
	}
	if BridgeLabel("unknown_job") != "" {
		t.Fatalf("expected empty label for unknown job")
	}
	if err := ValidateType("unknown_job"); err == nil {
		t.Fatalf("expected error for unknown job")
	}
}
