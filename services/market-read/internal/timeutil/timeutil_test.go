package timeutil

import (
	"testing"
	"time"
)

func TestToBeijingAndFormatSingleConversion(t *testing.T) {
	utcInstant := time.Date(2026, 12, 23, 8, 30, 0, 0, time.UTC)
	if got := FormatBeijing(utcInstant); got != "2026-12-23 16:30:00" {
		t.Fatalf("UTC -> Beijing = %q want 2026-12-23 16:30:00", got)
	}
	// Already in CST (+8): must NOT double-add 8 hours.
	cstInstant := time.Date(2026, 12, 23, 16, 30, 0, 0, time.FixedZone("CST", 8*3600))
	if got := FormatBeijing(cstInstant); got != "2026-12-23 16:30:00" {
		t.Fatalf("CST -> Beijing double-shifted: %q", got)
	}
	// Other non-UTC zone (UTC-5): must still convert accurately to Beijing.
	estInstant := time.Date(2026, 12, 23, 3, 30, 0, 0, time.FixedZone("EST", -5*3600))
	if got := FormatBeijing(estInstant); got != "2026-12-23 16:30:00" {
		t.Fatalf("EST -> Beijing = %q want 2026-12-23 16:30:00", got)
	}
	if got := FormatBeijingMinute(utcInstant); got != "2026-12-23 16:30" {
		t.Fatalf("FormatBeijingMinute = %q", got)
	}
	if got := FormatDate(time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)); got != "2026-12-24" {
		t.Fatalf("FormatDate across midnight = %q want 2026-12-24", got)
	}
	if FormatBeijing(time.Time{}) != "" || !ToBeijing(time.Time{}).IsZero() {
		t.Fatal("zero time must stay empty/zero")
	}
}
