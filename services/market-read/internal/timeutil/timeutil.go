package timeutil

import (
	"time"
)

var beijing = time.FixedZone("CST", 8*3600)

func NowBeijing() time.Time {
	return time.Now().In(beijing)
}

func NowBeijingRFC() string {
	return NowBeijing().Format("2006-01-02 15:04:05")
}

// ToBeijing is the single canonical conversion to Asia/Shanghai (UTC+8) for display
// and freshness checks, preventing double-shifting or missing +8h offsets when DB
// timestamps are scanned under loc=UTC.
func ToBeijing(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.In(beijing)
}

func FormatBeijing(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return ToBeijing(t).Format("2006-01-02 15:04:05")
}

func FormatBeijingMinute(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return ToBeijing(t).Format("2006-01-02 15:04")
}

func FormatDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return ToBeijing(t).Format("2006-01-02")
}
