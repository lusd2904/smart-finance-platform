package timeutil

import (
	"strconv"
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
	// 库里 DATETIME 存的是 UTC；DSN 用 loc=Local 解析，容器 TZ 为 UTC 时 Location 是 time.Local
	// 而不是 time.UTC 指针，原来的 == time.UTC 判断会漏掉，页面时间慢 8 小时。按偏移量判断
	// （与 sfp-backend 32f1269 一致）；已带 +08:00 的时间不会重复加。
	if _, off := t.Zone(); off == 0 {
		t = t.In(beijing)
	}
	return t.Format("2006-01-02 15:04:05")
}

// TodayBeijingStart 北京时间今天 00:00（带 +08:00，驱动写参数时会换算成库里的 UTC）。
func TodayBeijingStart() time.Time {
	now := NowBeijing()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing)
}

// BeijingDayRange 把页面上按北京日期选的 [begin, end]（YYYY-MM-DD）换成带 +08:00 的
// [begin 00:00:00, end 23:59:59]，查询 UTC 存储的列时由驱动换算，避免筛选区间偏 8 小时。
func BeijingDayRange(begin, end string) (time.Time, time.Time, bool) {
	b, okB := parseBeijingBound(begin, false)
	e, okE := parseBeijingBound(end, true)
	if !okB || !okE {
		return time.Time{}, time.Time{}, false
	}
	return b, e, true
}

func parseBeijingBound(s string, isEnd bool) (time.Time, bool) {
	s = stringsTrim(s)
	if t, err := time.ParseInLocation("2006-01-02", s, beijing); err == nil {
		if isEnd {
			t = t.Add(24*time.Hour - time.Second)
		}
		return t, true
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, beijing); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func ParseFlexible(s string) time.Time {
	s = stringsTrim(s)
	if s == "" {
		return NowBeijing()
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n > 100000000000 {
			return time.UnixMilli(n).In(beijing)
		}
		if n > 1000000000 {
			return time.Unix(n, 0).In(beijing)
		}
	}
	if t, err := time.ParseInLocation(time.RFC3339, stringsReplaceZ(s), beijing); err == nil {
		return t
	}
	for _, layout := range []string{
		time.RFC1123, time.RFC1123Z, time.RFC822, time.RFC822Z,
		"Mon Jan 02 15:04:05 -0700 2006", "Mon Jan 02 15:04:05 MST 2006",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, beijing); err == nil {
			return t
		}
	}
	return NowBeijing()
}

func stringsTrim(s string) string {
	i, j := 0, len(s)
	for i < j && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n') {
		i++
	}
	for j > i && (s[j-1] == ' ' || s[j-1] == '\t' || s[j-1] == '\n') {
		j--
	}
	return s[i:j]
}

func stringsReplaceZ(s string) string {
	if len(s) > 0 && s[len(s)-1] == 'Z' {
		return s[:len(s)-1] + "+00:00"
	}
	return s
}
