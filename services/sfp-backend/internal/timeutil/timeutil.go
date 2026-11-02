package timeutil

import "time"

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
	if _, off := t.Zone(); off == 0 {
		t = t.In(beijing)
	}
	return t.Format("2006-01-02 15:04:05")
}

func TodayBeijingStart() time.Time {
	now := NowBeijing()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, beijing)
}
