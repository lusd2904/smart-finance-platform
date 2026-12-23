package jobs

import (
	"fmt"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
)

func TestResolveEnabledProductionJobs(t *testing.T) {
	cases := []struct {
		id      int
		target  string
		jobType string
		queue   QueueName
		payload map[string]any
	}{
		{100, "module_task.sentiment_task.collect_and_analyze_job", "sentiment_collect", QueueLLM, map[string]any{"analyze": true}},
		{101, "module_task.market_task.sync_market_job", "market_sync", QueueMarket, map[string]any{"years": 10}},
		{103, "module_task.market_task.refresh_finance_briefings_job", "finance_briefings", QueueMarket, map[string]any{}},
		{104, "module_task.market_task.refresh_symbol_content_job", "symbol_content", QueueMarket, map[string]any{}},
		{107, "module_task.quant_task.run_indicator_refresh_job", "indicator_refresh", QueueQuant, map[string]any{}},
		{113, "module_task.market_task.collect_market_heat_cn_job", "market_heat_collect", QueueMarket, map[string]any{"market": "CN", "tradeDate": nil}},
		{114, "module_task.market_task.collect_market_heat_hk_job", "market_heat_collect", QueueMarket, map[string]any{"market": "HK", "tradeDate": nil}},
		{115, "module_task.market_task.collect_market_heat_us_job", "market_heat_collect", QueueMarket, map[string]any{"market": "US", "tradeDate": nil}},
		{117, "module_task.trade_task.run_feishu_push_job", "feishu_push", QueueLLM, map[string]any{}},
		{119, "module_task.market_task.run_stock_pick_job", "stock_pick_run", QueueLLM, map[string]any{"trigger": "schedule"}},
		{121, "module_task.market_task.eod_kline_sync_cn_job", "eod_kline_sync", QueueMarket, map[string]any{"market": "CN"}},
		{122, "module_task.market_task.eod_kline_sync_hk_job", "eod_kline_sync", QueueMarket, map[string]any{"market": "HK"}},
		{123, "module_task.market_task.eod_kline_sync_us_job", "eod_kline_sync", QueueMarket, map[string]any{"market": "US"}},
		{124, "module_task.quant_task.run_reconcile_unknown_orders_job", "reconcile_unknown_orders", QueueQuant, map[string]any{}},
		{169, "module_task.trade_task.run_bark_push_job", "bark_push", QueueLLM, map[string]any{}},
	}
	seen := map[int]bool{}
	for _, tc := range cases {
		seen[tc.id] = true
		spec, err := Resolve(tc.target, "", "")
		if err != nil {
			t.Fatalf("job %d: %v", tc.id, err)
		}
		if spec.JobType != tc.jobType {
			t.Fatalf("job %d type=%s want=%s", tc.id, spec.JobType, tc.jobType)
		}
		if spec.Queue != tc.queue {
			t.Fatalf("job %d queue=%s want=%s", tc.id, spec.Queue, tc.queue)
		}
		if !payloadEqual(spec.Payload, tc.payload) {
			t.Fatalf("job %d payload=%v want=%v", tc.id, spec.Payload, tc.payload)
		}
	}
	for _, id := range EnabledProductionIDs {
		if !seen[id] {
			t.Fatalf("enabled production id %d missing from checklist", id)
		}
	}
}

func TestResolveQuantArgs(t *testing.T) {
	spec, err := Resolve("module_task.quant_task.run_strategy_job", "aggressive", `{"userId": 7}`)
	if err != nil {
		t.Fatal(err)
	}
	if spec.JobType != "strategy_run" || spec.Queue != QueueQuant {
		t.Fatalf("unexpected spec %#v", spec)
	}
	if spec.Payload["profile"] != "aggressive" {
		t.Fatalf("profile=%v", spec.Payload["profile"])
	}
	if spec.Payload["userId"] != 7 {
		t.Fatalf("userId=%v", spec.Payload["userId"])
	}
}

func TestResolveUnknownTarget(t *testing.T) {
	if _, err := Resolve("module_task.scheduler_test.job", "", ""); err == nil {
		t.Fatal("expected error")
	}
	if _, err := Resolve("not_a_job", "", ""); err == nil {
		t.Fatal("expected error for unknown go key")
	}
}

func TestResolveGoNativeAliasesMatchPythonPaths(t *testing.T) {
	cases := []struct {
		pythonTarget string
		goTarget     string
		jobArgs      string
		jobKwargs    string
	}{
		{"module_task.market_task.refresh_finance_briefings_job", "finance_briefings", "", ""},
		{"module_task.quant_task.run_indicator_refresh_job", "indicator_refresh", "", ""},
		{"module_task.trade_task.run_feishu_push_job", "feishu_push", "", ""},
		{"module_task.trade_task.run_bark_push_job", "bark_push", "", ""},
		{"module_task.market_task.sync_market_job", "market_sync", "", ""},
		{"module_task.market_task.refresh_symbol_content_job", "symbol_content", "", ""},
		{"module_task.market_task.collect_market_heat_us_job", "market_heat_collect", "", `{"market":"US"}`},
		{"module_task.market_task.eod_kline_sync_cn_job", "eod_kline_sync", "", `{"market":"CN"}`},
	}
	for _, tc := range cases {
		py, err := Resolve(tc.pythonTarget, tc.jobArgs, tc.jobKwargs)
		if err != nil {
			t.Fatalf("python %s: %v", tc.pythonTarget, err)
		}
		goSpec, err := Resolve(tc.goTarget, tc.jobArgs, tc.jobKwargs)
		if err != nil {
			t.Fatalf("go %s: %v", tc.goTarget, err)
		}
		if py.JobType != goSpec.JobType || py.Queue != goSpec.Queue {
			t.Fatalf("%s vs %s: py=%#v go=%#v", tc.pythonTarget, tc.goTarget, py, goSpec)
		}
		if !payloadEqual(py.Payload, goSpec.Payload) {
			t.Fatalf("%s vs %s payload py=%v go=%v", tc.pythonTarget, tc.goTarget, py.Payload, goSpec.Payload)
		}
	}
}

func TestResolveEnabledProductionJobsGoKeys(t *testing.T) {
	goKeys := map[int]string{
		100: "sentiment_collect",
		101: "market_sync",
		103: "finance_briefings",
		104: "symbol_content",
		107: "indicator_refresh",
		117: "feishu_push",
		119: "stock_pick_run",
		124: "reconcile_unknown_orders",
		169: "bark_push",
	}
	kwargs := map[int]string{
		113: `{"market":"CN"}`,
		114: `{"market":"HK"}`,
		115: `{"market":"US"}`,
		121: `{"market":"CN"}`,
		122: `{"market":"HK"}`,
		123: `{"market":"US"}`,
	}
	for _, id := range EnabledProductionIDs {
		target := goKeys[id]
		if target == "" {
			target = "market_heat_collect"
			if id >= 121 {
				target = "eod_kline_sync"
			}
		}
		kw := kwargs[id]
		spec, err := Resolve(target, "", kw)
		if err != nil {
			t.Fatalf("job %d key %s: %v", id, target, err)
		}
		if spec.JobType == "" {
			t.Fatalf("job %d empty job type", id)
		}
	}
}

func TestResolveAllJobspecTypesAndNewJobs(t *testing.T) {
	if got := len(AllTypes()); got != len(jobspec.JobGroups) {
		t.Fatalf("AllTypes count=%d want=%d", got, len(jobspec.JobGroups))
	}
	for jobType, wantQ := range jobspec.JobGroups {
		if !KnownType(jobType) {
			t.Fatalf("job type %q missing from KnownType", jobType)
		}
		if gotQ := GroupFor(jobType); gotQ != wantQ {
			t.Fatalf("GroupFor(%q)=%q want=%q", jobType, gotQ, wantQ)
		}
		if jobType == "eod_kline_sync" {
			spec, err := Resolve(jobType, "", `{"market":"US"}`)
			if err != nil || spec.Queue != wantQ {
				t.Fatalf("Resolve(%q) err=%v spec=%+v", jobType, err, spec)
			}
			continue
		}
		spec, err := Resolve(jobType, "", "")
		if err != nil {
			t.Fatalf("Resolve(%q) failed: %v", jobType, err)
		}
		if spec.Queue != wantQ || !spec.Known {
			t.Fatalf("Resolve(%q) got queue=%q known=%v want=%q", jobType, spec.Queue, spec.Known, wantQ)
		}
	}

	// Explicitly verify all 7 newly added job types and kwargs passthrough.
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
		spec, err := Resolve(jt, "", `{"market":"US","final":true}`)
		if err != nil {
			t.Fatalf("new job %q failed: %v", jt, err)
		}
		if spec.JobType != jt || spec.Queue != wantQ || !spec.Known {
			t.Fatalf("new job %q spec=%+v want queue=%q", jt, spec, wantQ)
		}
		if spec.Payload["market"] != "US" || spec.Payload["final"] != true {
			t.Fatalf("new job %q kwargs not passed through: %+v", jt, spec.Payload)
		}
	}
}

func payloadEqual(got, want map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for k, wv := range want {
		gv, ok := got[k]
		if !ok {
			return false
		}
		if fmt.Sprint(gv) != fmt.Sprint(wv) {
			return false
		}
	}
	return true
}

func TestResolveStockPickKwargsPassthrough(t *testing.T) {
	kw := `{"market":"HK","session":"intraday","slot":"14:00","localTime":"2026-12-04 14:00","useAi":true,"aiConcurrency":2}`
	for _, target := range []string{"module_task.market_task.run_stock_pick_job", "stock_pick_run"} {
		spec, err := Resolve(target, "", kw)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if spec.JobType != "stock_pick_run" || spec.Queue != QueueLLM {
			t.Fatalf("%s unexpected spec: %+v", target, spec)
		}
		if spec.Payload["trigger"] != "schedule" {
			t.Fatalf("%s missing default trigger=schedule: %+v", target, spec.Payload)
		}
		if spec.Payload["market"] != "HK" || spec.Payload["session"] != "intraday" || spec.Payload["slot"] != "14:00" {
			t.Fatalf("%s lost kwargs: %+v", target, spec.Payload)
		}
		if spec.Payload["useAi"] != true || fmt.Sprint(spec.Payload["aiConcurrency"]) != "2" {
			t.Fatalf("%s lost AI kwargs: %+v", target, spec.Payload)
		}
	}

	emptySpec, err := Resolve("module_task.market_task.run_stock_pick_job", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if emptySpec.Payload["trigger"] != "schedule" || len(emptySpec.Payload) != 1 {
		t.Fatalf("empty stock_pick_run payload=%+v", emptySpec.Payload)
	}
}
func TestResolveSentimentCollectPreservesKwargs(t *testing.T) {
	kwargs := `{"includeFilings":true,"analyze":false,"markets":["US","HK"]}`
	for _, target := range []string{"module_task.sentiment_task.collect_and_analyze_job", "sentiment_collect"} {
		spec, err := Resolve(target, "", kwargs)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		if spec.Payload["includeFilings"] != true || spec.Payload["analyze"] != false || spec.Payload["markets"] == nil {
			t.Fatalf("%s lost kwargs: %+v", target, spec.Payload)
		}
	}
	defaultSpec, err := Resolve("sentiment_collect", "", `{"includeFilings":true}`)
	if err != nil || defaultSpec.Payload["analyze"] != true || defaultSpec.Payload["includeFilings"] != true {
		t.Fatalf("default sentiment payload=%+v err=%v", defaultSpec.Payload, err)
	}
}
