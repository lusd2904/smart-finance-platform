package tradeexec

import (
	"strings"
	"time"
)

var cnLocation = mustLoad("Asia/Shanghai")
var hkLocation = mustLoad("Asia/Hong_Kong")
var usLocation = mustLoad("America/New_York")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// cnHolidays lists A-share exchange closed weekdays.
// Note: Chinese State Council weekend makeup workdays are ALWAYS closed on SSE/SZSE.
var cnHolidays = map[string]struct{}{
	"2025-01-01": {}, "2025-01-28": {}, "2025-01-29": {}, "2025-01-30": {},
	"2025-01-31": {}, "2025-02-01": {}, "2025-02-02": {}, "2025-02-03": {}, "2025-02-04": {},
	"2025-04-04": {}, "2025-04-05": {}, "2025-04-06": {},
	"2025-05-01": {}, "2025-05-02": {}, "2025-05-03": {}, "2025-05-04": {}, "2025-05-05": {},
	"2025-05-31": {}, "2025-06-01": {}, "2025-06-02": {},
	"2025-10-01": {}, "2025-10-02": {}, "2025-10-03": {}, "2025-10-04": {},
	"2025-10-05": {}, "2025-10-06": {}, "2025-10-07": {}, "2025-10-08": {},
	"2026-01-01": {}, "2026-01-02": {},
	"2026-02-15": {}, "2026-02-16": {}, "2026-02-17": {}, "2026-02-18": {},
	"2026-02-19": {}, "2026-02-20": {}, "2026-02-21": {}, "2026-02-22": {}, "2026-02-23": {},
	"2026-04-04": {}, "2026-04-05": {}, "2026-04-06": {},
	"2026-05-01": {}, "2026-05-02": {}, "2026-05-03": {}, "2026-05-04": {}, "2026-05-05": {},
	"2026-06-19": {}, "2026-06-20": {}, "2026-06-21": {},
	"2026-10-01": {}, "2026-10-02": {}, "2026-10-03": {}, "2026-10-04": {},
	"2026-10-05": {}, "2026-10-06": {}, "2026-10-07": {}, "2026-10-08": {},
	"2027-01-01": {},
}

// usHolidays lists NYSE/NASDAQ full-day market holidays (2025-2027).
var usHolidays = map[string]struct{}{
	"2025-01-01": {}, "2025-01-09": {}, "2025-01-20": {}, "2025-02-17": {},
	"2025-04-18": {}, "2025-05-26": {}, "2025-06-19": {}, "2025-07-04": {},
	"2025-09-01": {}, "2025-11-27": {}, "2025-12-25": {},
	"2026-01-01": {}, "2026-01-19": {}, "2026-02-16": {}, "2026-04-03": {},
	"2026-05-25": {}, "2026-06-19": {}, "2026-07-03": {}, "2026-09-07": {},
	"2026-11-26": {}, "2026-12-25": {},
	"2027-01-01": {}, "2027-01-18": {}, "2027-02-15": {}, "2027-03-26": {},
	"2027-05-31": {}, "2027-06-18": {}, "2027-07-05": {}, "2027-09-06": {},
	"2027-11-25": {}, "2027-12-24": {},
}

// hkHolidays lists HKEX full-day market holidays (2025-2027).
var hkHolidays = map[string]struct{}{
	"2025-01-01": {}, "2025-01-29": {}, "2025-01-30": {}, "2025-01-31": {},
	"2025-04-04": {}, "2025-04-18": {}, "2025-04-21": {}, "2025-05-01": {},
	"2025-05-05": {}, "2025-07-01": {}, "2025-10-01": {}, "2025-10-07": {},
	"2025-10-29": {}, "2025-12-25": {}, "2025-12-26": {},
	"2026-01-01": {}, "2026-02-17": {}, "2026-02-18": {}, "2026-02-19": {},
	"2026-04-03": {}, "2026-04-06": {}, "2026-04-07": {}, "2026-05-01": {},
	"2026-05-25": {}, "2026-06-19": {}, "2026-07-01": {}, "2026-09-26": {},
	"2026-10-01": {}, "2026-10-19": {}, "2026-12-25": {},
	"2027-01-01": {}, "2027-02-08": {}, "2027-02-09": {}, "2027-03-26": {},
	"2027-03-29": {}, "2027-04-05": {}, "2027-05-01": {}, "2027-07-01": {},
	"2027-10-01": {}, "2027-12-27": {},
}

func dateKey(d time.Time) string { return d.Format("2006-01-02") }

func TodayCN(now time.Time) time.Time {
	if now.IsZero() {
		now = time.Now()
	}
	return now.In(cnLocation)
}

func IsWeekday(d time.Time) bool {
	w := d.Weekday()
	return w != time.Saturday && w != time.Sunday
}

func IsCNTradingDay(d time.Time) bool {
	if !IsWeekday(d) {
		return false
	}
	_, closed := cnHolidays[dateKey(d)]
	return !closed
}

func IsHKTradingDay(d time.Time) bool {
	if !IsWeekday(d) {
		return false
	}
	_, closed := hkHolidays[dateKey(d)]
	return !closed
}

func IsUSTradingDay(d time.Time) bool {
	if !IsWeekday(d) {
		return false
	}
	_, closed := usHolidays[dateKey(d)]
	return !closed
}

// IsTradingDay checks exchange open status per market without mixing CN holidays into US/HK.
func IsTradingDay(market string, d time.Time) bool {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "HK":
		return IsHKTradingDay(d.In(hkLocation))
	case "US":
		return IsUSTradingDay(d.In(usLocation))
	default:
		return IsCNTradingDay(d.In(cnLocation))
	}
}

func NextCNTradingDay(d time.Time) time.Time {
	return NextTradingDay("CN", d)
}

func NextTradingDay(market string, d time.Time) time.Time {
	cursor := d.AddDate(0, 0, 1)
	for i := 0; i < 20; i++ {
		if IsTradingDay(market, cursor) {
			return cursor
		}
		cursor = cursor.AddDate(0, 0, 1)
	}
	return cursor
}

// isUSOvernightOrderSession matches Mon-Fri 00:00..03:50 ET and Sun-Thu 20:00..23:59 ET.
// Explicitly requires weekday >= Monday for the early-morning window so Sunday 00:00..03:50 ET
// (Go time.Sunday == 0) is never misclassified as open.
func isUSOvernightOrderSession(et time.Time) bool {
	weekday := et.Weekday()
	h, m, _ := et.Clock()
	mins := h*60 + m
	end := 3*60 + 50
	overnight := 20 * 60
	if weekday >= time.Monday && weekday <= time.Friday && mins < end {
		return IsUSTradingDay(et)
	}
	if mins >= overnight && (weekday == time.Sunday || (weekday >= time.Monday && weekday <= time.Thursday)) {
		nextDay := et.AddDate(0, 0, 1)
		return IsUSTradingDay(nextDay)
	}
	return false
}

func IsUSRegularSessionOpen(et time.Time) bool {
	if !IsUSTradingDay(et) {
		return false
	}
	h, m, _ := et.Clock()
	mins := h*60 + m
	return mins >= 9*60+30 && mins < 16*60
}

func IsUSTradeSessionOpen(et time.Time) bool {
	if isUSOvernightOrderSession(et) {
		return true
	}
	if !IsUSTradingDay(et) {
		return false
	}
	h, m, _ := et.Clock()
	mins := h*60 + m
	return mins >= 4*60 && mins < 20*60
}

func USOutsideRTHMode(now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	et := now.In(usLocation)
	if isUSOvernightOrderSession(et) {
		return "overnight"
	}
	return "anytime"
}

// IsMarketSessionOpen checks market-specific trading calendars and midday breaks.
func IsMarketSessionOpen(market string, now time.Time) bool {
	if now.IsZero() {
		now = time.Now()
	}
	mkt := strings.ToUpper(strings.TrimSpace(market))
	if mkt == "" {
		mkt = "US"
	}
	switch mkt {
	case "US":
		return IsUSTradeSessionOpen(now.In(usLocation))
	case "HK":
		local := now.In(hkLocation)
		if !IsHKTradingDay(local) {
			return false
		}
		h, m, _ := local.Clock()
		mins := h*60 + m
		// HKEX morning 09:30-12:00, afternoon 13:00-16:00 (excludes midday lunch break)
		return (mins >= 9*60+30 && mins <= 12*60) || (mins >= 13*60 && mins <= 16*60)
	case "CN":
		local := now.In(cnLocation)
		if !IsCNTradingDay(local) {
			return false
		}
		h, m, _ := local.Clock()
		mins := h*60 + m
		// SSE/SZSE morning 09:30-11:30, afternoon 13:00-15:00
		return (mins >= 9*60+30 && mins <= 11*60+30) || (mins >= 13*60 && mins <= 15*60)
	default:
		return IsUSTradeSessionOpen(now.In(usLocation))
	}
}

func BeijingNow() string {
	return time.Now().In(cnLocation).Format("2006-01-02 15:04:05")
}

func BeijingDate() string {
	return time.Now().In(cnLocation).Format("2006-01-02")
}
