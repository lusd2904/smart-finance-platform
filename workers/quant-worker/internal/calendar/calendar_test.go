package calendar

import (
	"testing"
	"time"
)

func TestCNTradingDayWeekendAndHoliday(t *testing.T) {
	sat := time.Date(2026, 9, 5, 12, 0, 0, 0, cnLocation) // Saturday
	if IsCNTradingDay(sat) {
		t.Fatal("Saturday should not be a CN trading day")
	}
	national := time.Date(2026, 10, 1, 12, 0, 0, 0, cnLocation)
	if IsCNTradingDay(national) {
		t.Fatal("National Day should be a holiday")
	}
	makeup := time.Date(2026, 10, 10, 12, 0, 0, 0, cnLocation) // Saturday State Council makeup workday
	if IsCNTradingDay(makeup) {
		t.Fatal("makeup Saturday must NOT trade on SSE/SZSE")
	}
	weekday := time.Date(2026, 9, 8, 12, 0, 0, 0, cnLocation) // Tuesday
	if !IsCNTradingDay(weekday) {
		t.Fatal("Tuesday should trade")
	}
}

func TestIsTradingDayPerMarket(t *testing.T) {
	// 2026-10-01 is CN/HK National Day holiday, but US market is open on Thursday.
	oct1 := time.Date(2026, 10, 1, 15, 0, 0, 0, time.UTC)
	if IsTradingDay("CN", oct1) {
		t.Fatal("CN should be closed on 2026-10-01")
	}
	if !IsTradingDay("US", oct1) {
		t.Fatal("US should be open on 2026-10-01")
	}
}

func TestNextCNTradingDaySkipsWeekend(t *testing.T) {
	friday := time.Date(2026, 9, 4, 0, 0, 0, 0, cnLocation)
	next := NextCNTradingDay(friday)
	if FormatDate(next) != "2026-09-07" {
		t.Fatalf("next trading day after Friday = %s", FormatDate(next))
	}
}
