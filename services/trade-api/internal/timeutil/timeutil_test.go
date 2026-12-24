package timeutil

import (
	"testing"
	"time"
)

func TestFormatBeijingConvertsUTCToAsiaShanghai(t *testing.T) {
	// 14:02 UTC -> 22:02 CST (+8h)
	utcT := time.Date(2026, 12, 24, 14, 2, 15, 0, time.UTC)
	if got := FormatBeijing(utcT); got != "2026-12-24 22:02:15" {
		t.Fatalf("FormatBeijing(UTC) = %q, want 2026-12-24 22:02:15", got)
	}
	if got := FormatBeijingMinute(utcT); got != "2026-12-24 22:02" {
		t.Fatalf("FormatBeijingMinute(UTC) = %q, want 2026-12-24 22:02", got)
	}

	// Cross-midnight UTC -> next day CST
	lateUTC := time.Date(2026, 12, 24, 18, 30, 0, 0, time.UTC)
	if got := FormatBeijing(lateUTC); got != "2026-12-25 02:30:00" {
		t.Fatalf("FormatBeijing(late UTC) = %q, want 2026-12-25 02:30:00", got)
	}
	if got := FormatDate(lateUTC); got != "2026-12-25" {
		t.Fatalf("FormatDate(late UTC) = %q, want 2026-12-25", got)
	}

	// Already CST -> stays identical (no double +8h)
	cstLoc := time.FixedZone("CST", 8*3600)
	cstT := time.Date(2026, 12, 24, 22, 2, 15, 0, cstLoc)
	if got := FormatBeijing(cstT); got != "2026-12-24 22:02:15" {
		t.Fatalf("FormatBeijing(CST) = %q, want 2026-12-24 22:02:15", got)
	}

	// Non-UTC timezone (UTC-5) -> converts cleanly to +8h (+13h delta)
	estLoc := time.FixedZone("EST", -5*3600)
	estT := time.Date(2026, 12, 24, 9, 30, 0, 0, estLoc)
	if got := FormatBeijing(estT); got != "2026-12-24 22:30:00" {
		t.Fatalf("FormatBeijing(EST) = %q, want 2026-12-24 22:30:00", got)
	}

	// Zero time -> empty string
	if got := FormatBeijing(time.Time{}); got != "" {
		t.Fatalf("FormatBeijing(zero) = %q, want empty", got)
	}
}

func TestFormatBeijingString(t *testing.T) {
	cases := map[string]string{
		"":                        "",
		"2026-12-24 14:02:00":     "2026-12-24 22:02:00",
		"2026-12-24 14:02":        "2026-12-24 22:02",
		"2026-12-24T14:02:00Z":    "2026-12-24 22:02:00",
		"2026-12-24T22:02:00+08:00": "2026-12-24 22:02:00",
	}
	for in, want := range cases {
		if got := FormatBeijingString(in); got != want {
			t.Fatalf("FormatBeijingString(%q) = %q, want %q", in, got, want)
		}
	}
}
