package timeutil

import (
	"strings"
	"time"
)

var beijing = time.FixedZone("CST", 8*3600)

func NowBeijing() time.Time {
	return time.Now().In(beijing)
}

func NowBeijingRFC() string {
	return NowBeijing().Format("2006-01-02 15:04:05")
}

func FormatBeijing(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	// 库里 DATETIME 存的是 UTC；驱动以 loc=Local 解析，容器 TZ 为 UTC 时 Location 是 time.Local
	// 而不是 time.UTC 指针，原来的判断会漏掉，导致页面显示的时间比北京时间慢 8 小时。按偏移量判断。
	if _, off := t.Zone(); off != 8*3600 {
		t = t.In(beijing)
	}
	return t.Format("2006-01-02 15:04:05")
}

// FormatTimestampBeijing converts a timestamp string (RFC3339, offset-bearing, or naive
// "2006-01-02 15:04:05" in defaultTZ) into Beijing time ("2006-01-02 15:04:05").
// When defaultTZ is empty or cannot be loaded, naive timestamps are interpreted as UTC.
func FormatTimestampBeijing(raw, defaultTZ string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04:05-0700",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(beijing).Format("2006-01-02 15:04:05")
		}
	}
	srcLoc := resolveLocation(defaultTZ)
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	} {
		if t, err := time.ParseInLocation(layout, s, srcLoc); err == nil {
			return t.In(beijing).Format("2006-01-02 15:04:05")
		}
	}
	return s
}

func resolveLocation(tz string) *time.Location {
	tz = strings.TrimSpace(tz)
	switch strings.ToUpper(tz) {
	case "", "UTC", "GMT", "Z":
		return time.UTC
	case "ASIA/SHANGHAI", "CST", "PRC", "BEIJING", "UTC+8", "+08:00":
		return beijing
	}
	if loc, err := time.LoadLocation(tz); err == nil && loc != nil {
		return loc
	}
	return time.UTC
}

func TodayBeijingStart() time.Time {
	now := NowBeijing()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing)
}
