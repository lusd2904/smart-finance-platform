package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateRunes(t *testing.T) {
	s := strings.Repeat("新闻标题", 100) // 400 runes, 1200 bytes
	got := truncate(s, 190)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 190 {
		t.Fatalf("bad truncate: valid=%v runes=%d", utf8.ValidString(got), utf8.RuneCountInString(got))
	}
	if truncate("abc\xe6\x96", 10) != "abc" {
		t.Fatal("invalid utf8 not dropped")
	}
	if truncate("短", 5) != "短" {
		t.Fatal("short changed")
	}
}
