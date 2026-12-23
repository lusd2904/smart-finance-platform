package jobspec

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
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
	if got := GroupFor("bark_push"); got != QueueLLM || !KnownType("bark_push") {
		t.Errorf("bark_push: got queue %q, known=%t; want llm, true", got, KnownType("bark_push"))
	}
}

func TestSlowMarketAndSlowLLMJobTypesSingleSource(t *testing.T) {
	requiredSlowMarket := []string{
		"market_sync",
		"eod_kline_sync",
		"klines_slow",
		"listings_sync",
		"symbol_detail_snapshot",
		"split_adjust",
		"sector_backfill",
		"microstructure_compute",
		"earnings_calendar_sync",
	}
	for _, jt := range requiredSlowMarket {
		if !SlowMarketJobTypes[jt] || !IsSlowMarketJob(jt) || !IsSlowJob(jt) {
			t.Errorf("%s must be in SlowMarketJobTypes", jt)
		}
		if IsSlowLLMJob(jt) {
			t.Errorf("%s must not be in SlowLLMJobTypes", jt)
		}
	}
	for jt := range SlowMarketJobTypes {
		if !KnownType(jt) || GroupFor(jt) != QueueMarket {
			t.Errorf("SlowMarketJobTypes entry %q must be a known market job", jt)
		}
	}
	for jt := range SlowLLMJobTypes {
		if !KnownType(jt) || GroupFor(jt) != QueueLLM {
			t.Errorf("SlowLLMJobTypes entry %q must be a known llm job", jt)
		}
		if !IsSlowLLMJob(jt) || !IsSlowJob(jt) {
			t.Errorf("IsSlowLLMJob/IsSlowJob(%q) must be true", jt)
		}
	}
	// Fast jobs must not be classified as slow.
	for _, fast := range []string{"market_heat_snapshot", "feishu_push", "factor_scan"} {
		if IsSlowJob(fast) || IsSlowMarketJob(fast) || IsSlowLLMJob(fast) {
			t.Errorf("fast job %q must not be classified as slow", fast)
		}
	}
}

func TestBuildTicketPayloadPreservesUserID(t *testing.T) {
	if BuildTicketPayload(nil, "running", "", nil, "") != nil {
		t.Fatal("nil job must return nil ticket")
	}

	// 1. existingUserID takes priority over payload userId / ownerUserId.
	job := &Job{
		Type:       "watchlist_analyze",
		JobID:      "job-1",
		EnqueuedAt: "2026-12-23 12:00:00",
		Retries:    1,
		NotBefore:  1700000000000,
		Payload:    map[string]any{"userId": float64(99), "ownerUserId": float64(88)},
	}
	tk := BuildTicketPayload(job, "running", "", nil, "42")
	if tk["userId"] != int64(42) || tk["queue"] != "llm" || tk["status"] != "running" || tk["notBefore"] != int64(1700000000000) {
		t.Fatalf("existingUserID must win as int64(42), got %+v", tk)
	}

	// 2. Falls back to job.Payload["userId"] (JSON float64) when existingUserID is empty/"0".
	tk2 := BuildTicketPayload(job, "done", "", strings.Repeat("中", 300), "0")
	if tk2["userId"] != int64(99) {
		t.Fatalf("expected payload userId int64(99), got %#v", tk2["userId"])
	}
	preview, _ := tk2["resultPreview"].(string)
	if !utf8.ValidString(preview) || utf8.RuneCountInString(preview) != 240 {
		t.Fatalf("resultPreview rune truncation failed: runes=%d valid=%v", utf8.RuneCountInString(preview), utf8.ValidString(preview))
	}

	// 3. Falls back to job.Payload["ownerUserId"] when userId is absent/0.
	jobOwnerOnly := &Job{
		Type:    "strategy_run",
		JobID:   "job-2",
		Payload: map[string]any{"userId": 0, "ownerUserId": json.Number("77")},
	}
	tk3 := BuildTicketPayload(jobOwnerOnly, "failed", strings.Repeat("错", 600), nil, "")
	if tk3["userId"] != int64(77) || tk3["queue"] != "quant" {
		t.Fatalf("expected ownerUserId int64(77) and queue quant, got %+v", tk3)
	}
	errStr, _ := tk3["error"].(string)
	if !utf8.ValidString(errStr) || utf8.RuneCountInString(errStr) != 500 {
		t.Fatalf("error rune truncation failed: runes=%d valid=%v", utf8.RuneCountInString(errStr), utf8.ValidString(errStr))
	}

	// 4. Non-numeric string userId is preserved; empty/system job omits userId.
	jobNonNum := &Job{Type: "ai_analyze", JobID: "job-3", Payload: map[string]any{"userId": "svc-account"}}
	tk4 := BuildTicketPayload(jobNonNum, "running", "", nil, "")
	if tk4["userId"] != "svc-account" {
		t.Fatalf("non-numeric userId not preserved: %#v", tk4["userId"])
	}
	jobSys := &Job{Type: "market_heat_snapshot", JobID: "job-4"}
	tk5 := BuildTicketPayload(jobSys, "done", "", nil, "")
	if _, exists := tk5["userId"]; exists {
		t.Fatalf("system job without owner must omit userId, got %+v", tk5)
	}

	// 5. ExtractTicketUserID round-trips both JSON number and string tickets.
	rawNum, _ := json.Marshal(tk)
	if got := ExtractTicketUserID(string(rawNum)); got != "42" {
		t.Fatalf("ExtractTicketUserID(numeric) = %q, want 42", got)
	}
	rawStr, _ := json.Marshal(tk4)
	if got := ExtractTicketUserID(string(rawStr)); got != "svc-account" {
		t.Fatalf("ExtractTicketUserID(string) = %q, want svc-account", got)
	}
	if got := ExtractTicketUserID(`{"status":"queued"}`); got != "" {
		t.Fatalf("ExtractTicketUserID(missing) = %q, want empty", got)
	}
}
