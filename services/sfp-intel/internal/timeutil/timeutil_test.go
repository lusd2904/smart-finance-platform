package timeutil

import (
	"testing"
	"time"
)

func TestFormatBeijingLocalUTC(t *testing.T) {
	// 驱动 loc=Local、容器 TZ=UTC 时得到的是零偏移的非 time.UTC Location
	local := time.FixedZone("UTC", 0)
	in := time.Date(2026, 10, 30, 1, 11, 9, 0, local)
	if got := FormatBeijing(in); got != "2026-10-30 09:11:09" {
		t.Fatalf("got %s", got)
	}
	if got := FormatBeijing(in.UTC()); got != "2026-10-30 09:11:09" {
		t.Fatalf("utc got %s", got)
	}
	// 已是北京时间的不重复加
	bj := time.Date(2026, 10, 30, 9, 11, 9, 0, beijing)
	if got := FormatBeijing(bj); got != "2026-10-30 09:11:09" {
		t.Fatalf("bj got %s", got)
	}
}

func TestBeijingDayRange(t *testing.T) {
	b, e, ok := BeijingDayRange("2026-10-30", "2026-10-30")
	if !ok {
		t.Fatal("not ok")
	}
	if b.UTC().Format("2006-01-02 15:04:05") != "2026-10-29 16:00:00" || e.UTC().Format("2006-01-02 15:04:05") != "2026-10-30 15:59:59" {
		t.Fatalf("range %v %v", b.UTC(), e.UTC())
	}
	if _, _, ok := BeijingDayRange("x", "2026-10-30"); ok {
		t.Fatal("expected fail")
	}
}

func TestParseFlexibleEpochAndRubyDate(t *testing.T) {
	sec := ParseFlexible("1790000000")
	ms := ParseFlexible("1790000000000")
	ruby := ParseFlexible("Mon Dec 21 10:00:00 +0800 2026")
	if sec.Unix() != 1790000000 || ms.Unix() != 1790000000 {
		t.Fatalf("epoch parsing failed: %v %v", sec, ms)
	}
	if ruby.Year() != 2026 || ruby.Month() != time.December || ruby.Day() != 21 {
		t.Fatalf("ruby date parsing failed: %v", ruby)
	}
}
