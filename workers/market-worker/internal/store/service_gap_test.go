package store

import (
	"database/sql"
	"testing"
	"time"
)

func TestGapAwareFrom(t *testing.T) {
	session := time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC)
	from := "2026-10-18"
	mk := func(s string, ok bool) Instrument { return Instrument{LastDate: sql.NullString{String: s, Valid: ok}} }
	cases := []struct {
		in   Instrument
		want string
	}{
		{mk("", false), from},
		{mk("2026-10-23", true), from},
		{mk("2026-09-11", true), "2026-09-11"},
		{mk("2024-01-02", true), "2025-10-28"},
	}
	for _, c := range cases {
		if got := gapAwareFrom(from, c.in, session); got != c.want {
			t.Fatalf("%v: got %s want %s", c.in.LastDate, got, c.want)
		}
	}
}
