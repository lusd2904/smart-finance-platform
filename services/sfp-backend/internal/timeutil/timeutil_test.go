package timeutil

import (
	"testing"
	"time"
)

func TestFormatBeijing(t *testing.T) {
	utc := time.Date(2026, 10, 29, 16, 32, 39, 0, time.UTC)
	local := time.Date(2026, 10, 29, 16, 32, 39, 0, time.FixedZone("", 0)) // 模拟 loc=Local 且容器 TZ=UTC
	bj := time.Date(2026, 10, 30, 0, 32, 39, 0, beijing)
	for name, in := range map[string]time.Time{"utc": utc, "local0": local, "beijing": bj} {
		if got := FormatBeijing(in); got != "2026-10-30 00:32:39" {
			t.Fatalf("%s: got %s", name, got)
		}
	}
	if FormatBeijing(time.Time{}) != "" {
		t.Fatal("zero time")
	}
}
