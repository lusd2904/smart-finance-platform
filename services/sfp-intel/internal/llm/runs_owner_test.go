package llm

import "testing"

// FIX 2026-11-22 (S3) 回归测试：只能取消自己的运行。
func TestRunRegistryCancelOwner(t *testing.T) {
	reg := NewRunRegistry()
	cancelled := false
	reg.RegisterOwner("run-a", 7, func() { cancelled = true })
	if reg.CancelOwner("run-a", 8) {
		t.Fatal("other user must not cancel the run")
	}
	if cancelled {
		t.Fatal("cancel func must not be called for other user")
	}
	if !reg.CancelOwner("run-a", 7) || !cancelled {
		t.Fatal("owner must be able to cancel")
	}
}
