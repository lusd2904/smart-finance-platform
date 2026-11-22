package queue

import "testing"

// FIX 2026-11-22 (R4) 回归测试：交易类任务不自动重试。
func TestTradingJobsAreNotRetryable(t *testing.T) {
	for _, jt := range []string{"auto_trade_scan", "daily_list_open", "position_monitor"} {
		if isRetryableJob(jt) {
			t.Fatalf("%s must not be retried", jt)
		}
	}
	if !isRetryableJob("factor_scan") {
		t.Fatal("non-trading jobs keep retry semantics")
	}
}
