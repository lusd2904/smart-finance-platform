// Package calendar delegates trading-day helpers to services/trade-exec so all
// services share the same exchange calendar without CN makeup-weekend bugs.
package calendar

import (
	"time"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

var cnLocation = mustLoad("Asia/Shanghai")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

func TodayCN(now time.Time) time.Time {
	t := tradeexec.TodayCN(now)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, cnLocation)
}

func IsWeekday(day time.Time) bool {
	return tradeexec.IsWeekday(day)
}

// IsCNTradingDay delegates to tradeexec.IsCNTradingDay.
// Weekend makeup workdays are ALWAYS closed on SSE/SZSE.
func IsCNTradingDay(day time.Time) bool {
	if day.IsZero() {
		day = TodayCN(time.Now())
	}
	return tradeexec.IsCNTradingDay(day.In(cnLocation))
}

func IsTradingDay(market string, day time.Time) bool {
	if day.IsZero() {
		day = time.Now()
	}
	return tradeexec.IsTradingDay(market, day)
}

func NextCNTradingDay(day time.Time) time.Time {
	if day.IsZero() {
		day = TodayCN(time.Now())
	}
	next := tradeexec.NextCNTradingDay(day.In(cnLocation))
	return time.Date(next.Year(), next.Month(), next.Day(), 0, 0, 0, 0, cnLocation)
}

func NextTradingDay(market string, day time.Time) time.Time {
	if day.IsZero() {
		day = time.Now()
	}
	return tradeexec.NextTradingDay(market, day)
}

func FormatDate(day time.Time) string {
	return day.In(cnLocation).Format("2006-01-02")
}
