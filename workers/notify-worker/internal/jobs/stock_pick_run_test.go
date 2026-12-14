package jobs

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestShouldMarkStockPickRunFailed(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name   string
		pickID int64
		err    error
		want   bool
	}{
		{"running row written then error", 42, boom, true},
		{"success", 42, nil, false},
		{"run row not written", 0, boom, false},
		{"run row not written, success", 0, nil, false},
	}
	for _, tc := range cases {
		if got := shouldMarkStockPickRunFailed(tc.pickID, tc.err); got != tc.want {
			t.Errorf("%s: shouldMarkStockPickRunFailed(%d, %v) = %v, want %v", tc.name, tc.pickID, tc.err, got, tc.want)
		}
	}
}

func TestStockPickRunFailedMessage(t *testing.T) {
	if got := stockPickRunFailedMessage(errors.New("db down")); got != "db down" {
		t.Fatalf("short message = %q, want %q", got, "db down")
	}
	long := stockPickRunFailedMessage(errors.New(strings.Repeat("错", 600)))
	if n := utf8.RuneCountInString(long); n != stockPickRunFailedMsgRunes+1 {
		t.Fatalf("truncated rune count = %d, want %d", n, stockPickRunFailedMsgRunes+1)
	}
	if !strings.HasSuffix(long, "…") {
		t.Fatalf("truncated message should end with ellipsis: %q", long)
	}
	if utf8.RuneCountInString(long) > 500 {
		t.Fatalf("message exceeds VARCHAR(500)")
	}
}
