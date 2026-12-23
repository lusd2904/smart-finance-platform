package tradeexec

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // T5: 把 IANA 时区库编入二进制，镜像缺 tzdata 时不再静默回退 UTC
)

var cnLocation = mustLoad("Asia/Shanghai")
var hkLocation = mustLoad("Asia/Hong_Kong")
var usLocation = mustLoad("America/New_York")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		// T5: 交易时区缺失必须启动失败，而不是以 UTC 带病运行（美股时段 / 交易日历 / 北京日期全部错位）。
		panic(fmt.Sprintf("tradeexec: load timezone %s: %v", name, err))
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

// usHalfDays lists NYSE/NASDAQ early-close sessions (2025-2027), where regular
// trading closes at 13:00 ET (and extended after-hours close at 17:00 ET).
var usHalfDays = map[string]int{
	"2025-07-03": 13 * 60, // Day before Independence Day
	"2025-11-28": 13 * 60, // Day after Thanksgiving
	"2025-12-24": 13 * 60, // Christmas Eve
	"2026-11-27": 13 * 60, // Day after Thanksgiving
	"2026-12-24": 13 * 60, // Christmas Eve
	"2027-11-26": 13 * 60, // Day after Thanksgiving
}

// hkHalfDays lists HKEX half-day trading sessions (2025-2027): morning session
// 09:30-12:00 HKT only, with no afternoon session (Lunar New Year's Eve,
// Christmas Eve, and New Year's Eve falling on weekdays).
var hkHalfDays = map[string]int{
	"2025-01-28": 12 * 60, // Lunar New Year's Eve
	"2025-12-24": 12 * 60, // Christmas Eve
	"2025-12-31": 12 * 60, // New Year's Eve
	"2026-02-16": 12 * 60, // Lunar New Year's Eve
	"2026-12-24": 12 * 60, // Christmas Eve
	"2026-12-31": 12 * 60, // New Year's Eve
	"2027-02-05": 12 * 60, // Lunar New Year's Eve
	"2027-12-24": 12 * 60, // Christmas Eve
	"2027-12-31": 12 * 60, // New Year's Eve
}

var holidaysMu sync.RWMutex

func cloneHolidayMap(src map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(src))
	for k := range src {
		out[k] = struct{}{}
	}
	return out
}

func dateKey(d time.Time) string { return d.Format("2006-01-02") }

func holidayMapLocked(market string) map[string]struct{} {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "US":
		return usHolidays
	case "HK":
		return hkHolidays
	case "CN":
		return cnHolidays
	default:
		return nil
	}
}

// ResetDefaultHolidays restores the in-memory holiday calendar to built-in seed data.
func ResetDefaultHolidays() {
	holidaysMu.Lock()
	cnHolidays = cloneHolidayMap(defaultCNHolidays)
	usHolidays = cloneHolidayMap(defaultUSHolidays)
	hkHolidays = cloneHolidayMap(defaultHKHolidays)
	holidaysMu.Unlock()
}

// MergeMarketHolidays adds YYYY-MM-DD exchange holidays into the in-memory calendar (T13).
func MergeMarketHolidays(market string, dates []string) int {
	holidaysMu.Lock()
	defer holidaysMu.Unlock()
	tbl := holidayMapLocked(market)
	if tbl == nil {
		return 0
	}
	added := 0
	for _, raw := range dates {
		d := strings.TrimSpace(raw)
		if len(d) != 10 {
			continue
		}
		if _, err := time.Parse("2006-01-02", d); err != nil {
			continue
		}
		if _, exists := tbl[d]; !exists {
			tbl[d] = struct{}{}
			added++
		}
	}
	return added
}

// SyncHolidaysFromDB loads rows from market_holiday and merges them into the in-memory calendar.
// Missing table errors (MySQL 1146) are ignored so pre-migration environments still start cleanly.
func SyncHolidaysFromDB(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT market, DATE_FORMAT(holiday_date, '%Y-%m-%d') FROM market_holiday`)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "1146") || strings.Contains(msg, "doesn't exist") {
			return nil
		}
		return err
	}
	defer rows.Close()
	perMarket := map[string][]string{}
	for rows.Next() {
		var mkt, d string
		if err := rows.Scan(&mkt, &d); err != nil {
			return err
		}
		mkt = strings.ToUpper(strings.TrimSpace(mkt))
		perMarket[mkt] = append(perMarket[mkt], d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for mkt, dates := range perMarket {
		MergeMarketHolidays(mkt, dates)
	}
	return nil
}

// HolidayCalendarMaxYear 返回节假日表覆盖到的最后年份（三个市场取最小值）。
func HolidayCalendarMaxYear() int {
	holidaysMu.RLock()
	defer holidaysMu.RUnlock()
	maxYear := 0
	for i, tbl := range []map[string]struct{}{cnHolidays, usHolidays, hkHolidays} {
		y := 0
		for k := range tbl {
			var ky int
			if _, err := fmt.Sscanf(k, "%d-", &ky); err == nil && ky > y {
				y = ky
			}
		}
		if i == 0 || y < maxYear {
			maxYear = y
		}
	}
	return maxYear
}

var (
	defaultCNHolidays = cloneHolidayMap(cnHolidays)
	defaultUSHolidays = cloneHolidayMap(usHolidays)
	defaultHKHolidays = cloneHolidayMap(hkHolidays)
)

func init() {
	if maxYear := HolidayCalendarMaxYear(); time.Now().Year() >= maxYear {
		log.Printf("tradeexec: WARNING exchange holiday calendar only covers up to %d; populate market_holiday or extend seed calendar (T13)", maxYear)
	}
}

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
	holidaysMu.RLock()
	_, closed := cnHolidays[dateKey(d)]
	holidaysMu.RUnlock()
	return !closed
}

func IsHKTradingDay(d time.Time) bool {
	if !IsWeekday(d) {
		return false
	}
	holidaysMu.RLock()
	_, closed := hkHolidays[dateKey(d)]
	holidaysMu.RUnlock()
	return !closed
}

func IsUSTradingDay(d time.Time) bool {
	if !IsWeekday(d) {
		return false
	}
	holidaysMu.RLock()
	_, closed := usHolidays[dateKey(d)]
	holidaysMu.RUnlock()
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

// IsUSHalfDay reports whether d (in America/New_York) is an NYSE/NASDAQ early-close trading day (13:00 ET).
func IsUSHalfDay(d time.Time) bool {
	if d.IsZero() {
		d = time.Now()
	}
	et := d.In(usLocation)
	if !IsUSTradingDay(et) {
		return false
	}
	_, ok := usHalfDays[dateKey(et)]
	return ok
}

// IsHKHalfDay reports whether d (in Asia/Hong_Kong) is an HKEX half-day session (morning 09:30-12:00 HKT only).
func IsHKHalfDay(d time.Time) bool {
	if d.IsZero() {
		d = time.Now()
	}
	hk := d.In(hkLocation)
	if !IsHKTradingDay(hk) {
		return false
	}
	_, ok := hkHalfDays[dateKey(hk)]
	return ok
}

// IsMarketHalfDay reports whether the given market has an early-close half-day session on d.
func IsMarketHalfDay(market string, d time.Time) bool {
	switch NormalizeMarket(market) {
	case "US", "":
		return IsUSHalfDay(d)
	case "HK":
		return IsHKHalfDay(d)
	default:
		return false
	}
}

func IsUSRegularSessionOpen(et time.Time) bool {
	if et.IsZero() {
		et = time.Now()
	}
	et = et.In(usLocation)
	if !IsUSTradingDay(et) {
		return false
	}
	h, m, _ := et.Clock()
	mins := h*60 + m
	closeMins := 16 * 60
	if earlyClose, ok := usHalfDays[dateKey(et)]; ok {
		closeMins = earlyClose
	}
	return mins >= 9*60+30 && mins < closeMins
}

func IsUSTradeSessionOpen(et time.Time) bool {
	if et.IsZero() {
		et = time.Now()
	}
	et = et.In(usLocation)
	if isUSOvernightOrderSession(et) {
		return true
	}
	if !IsUSTradingDay(et) {
		return false
	}
	h, m, _ := et.Clock()
	mins := h*60 + m
	closeMins := 20 * 60
	if _, halfDay := usHalfDays[dateKey(et)]; halfDay {
		// NYSE/NASDAQ extended after-hours close at 17:00 ET on 13:00 early-close days.
		closeMins = 17 * 60
	}
	return mins >= 4*60 && mins < closeMins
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

// IsRegularMarketSessionOpen strictly checks regular continuous trading hours
// (excluding US pre-market/after-hours/overnight and respecting US/HK half-day
// early closes) so daily-frequency strategies do not execute in thin liquidity.
func IsRegularMarketSessionOpen(market string, now time.Time) bool {
	if now.IsZero() {
		now = time.Now()
	}
	mkt := NormalizeMarket(market)
	if mkt == "" {
		mkt = "US"
	}
	switch mkt {
	case "US":
		return IsUSRegularSessionOpen(now)
	case "HK":
		local := now.In(hkLocation)
		if !IsHKTradingDay(local) {
			return false
		}
		h, m, _ := local.Clock()
		mins := h*60 + m
		if mins >= 9*60+30 && mins <= 12*60 {
			return true
		}
		if _, halfDay := hkHalfDays[dateKey(local)]; halfDay {
			return false
		}
		return mins >= 13*60 && mins <= 16*60
	case "CN":
		local := now.In(cnLocation)
		if !IsCNTradingDay(local) {
			return false
		}
		h, m, _ := local.Clock()
		mins := h*60 + m
		return (mins >= 9*60+30 && mins <= 11*60+30) || (mins >= 13*60 && mins <= 15*60)
	default:
		return IsUSRegularSessionOpen(now)
	}
}

// RegularSessionBlockReason returns an empty string when now is within regular
// trading hours for market, or a human-readable Chinese reason explaining why
// daily-frequency automated execution should wait or skip.
func RegularSessionBlockReason(market string, now time.Time) string {
	if now.IsZero() {
		now = time.Now()
	}
	mkt := NormalizeMarket(market)
	if mkt == "" {
		mkt = "US"
	}
	if !IsTradingDay(mkt, now) {
		return fmt.Sprintf("%s 非交易日，禁止触发下单", mkt)
	}
	if IsRegularMarketSessionOpen(mkt, now) {
		return ""
	}
	switch mkt {
	case "US":
		et := now.In(usLocation)
		if IsUSHalfDay(et) {
			h, m, _ := et.Clock()
			if h*60+m >= 13*60 {
				return "美股半日市已于 13:00 ET 提前收市，禁止常规策略下单"
			}
		}
		return "非美股常规交易时段（09:30-16:00 ET），盘前/盘后/夜盘低流动性禁止日频策略下单"
	case "HK":
		hk := now.In(hkLocation)
		if IsHKHalfDay(hk) {
			h, m, _ := hk.Clock()
			if h*60+m > 12*60 {
				return "港股半日市已于 12:00 HKT 休市（无下午盘），禁止下单"
			}
		}
		return "非港股常规交易时段（09:30-12:00 / 13:00-16:00 HKT），禁止下单"
	case "CN":
		return "非A股常规交易时段（09:30-11:30 / 13:00-15:00 CST），禁止下单"
	default:
		return "非市场常规交易时段，禁止下单"
	}
}

// IsMarketSessionOpen checks market-specific trading calendars, midday breaks,
// and US/HK half-day early closes.
func IsMarketSessionOpen(market string, now time.Time) bool {
	if now.IsZero() {
		now = time.Now()
	}
	mkt := NormalizeMarket(market)
	if mkt == "" {
		mkt = "US"
	}
	switch mkt {
	case "US":
		return IsUSTradeSessionOpen(now.In(usLocation))
	case "HK":
		return IsRegularMarketSessionOpen("HK", now)
	case "CN":
		return IsRegularMarketSessionOpen("CN", now)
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

// BeijingDayStartTimeUTC 返回指定时刻所属北京时间自然日 00:00:00 对应的 UTC 时间。
func BeijingDayStartTimeUTC(now time.Time) time.Time {
	bj := now.In(cnLocation)
	return time.Date(bj.Year(), bj.Month(), bj.Day(), 0, 0, 0, 0, cnLocation).UTC()
}

// BeijingDayStartUTC 返回北京时间今日 00:00:00 的 UTC DATETIME 字符串（匹配库内 UTC NOW()）。
func BeijingDayStartUTC(now ...time.Time) string {
	ref := time.Now()
	if len(now) > 0 && !now[0].IsZero() {
		ref = now[0]
	}
	return BeijingDayStartTimeUTC(ref).Format("2006-01-02 15:04:05")
}

// ExchangeLocation returns the IANA timezone for CN/HK/US (defaulting to CN).
func ExchangeLocation(market string) *time.Location {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "US":
		return usLocation
	case "HK":
		return hkLocation
	default:
		return cnLocation
	}
}

// ExchangeDayStartTimeUTC 返回指定市场当前交易自然日 00:00:00（交易所当地时间）对应的 UTC 时间（T6）。
func ExchangeDayStartTimeUTC(market string, now time.Time) time.Time {
	if now.IsZero() {
		now = time.Now()
	}
	loc := ExchangeLocation(market)
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc).UTC()
}

// ExchangeTradingDayStartUTC 返回指定市场交易所自然日 00:00:00 的 UTC DATETIME 字符串（匹配库内 UTC NOW()）。
func ExchangeTradingDayStartUTC(market string, now ...time.Time) string {
	ref := time.Now()
	if len(now) > 0 && !now[0].IsZero() {
		ref = now[0]
	}
	return ExchangeDayStartTimeUTC(market, ref).Format("2006-01-02 15:04:05")
}

// TodayDecisionWindowUTCArgs 返回按市场切分的当日窗口 UTC 起点：
// minStart 取三市场最早时刻用于索引范围扫描，后三项依次为 US / HK / CN 各自交易所当日 UTC 起点。
func TodayDecisionWindowUTCArgs(now ...time.Time) (minStart, usStart, hkStart, cnStart string) {
	ref := time.Now()
	if len(now) > 0 && !now[0].IsZero() {
		ref = now[0]
	}
	usT := ExchangeDayStartTimeUTC("US", ref)
	hkT := ExchangeDayStartTimeUTC("HK", ref)
	cnT := ExchangeDayStartTimeUTC("CN", ref)
	minT := cnT
	if usT.Before(minT) {
		minT = usT
	}
	if hkT.Before(minT) {
		minT = hkT
	}
	const layout = "2006-01-02 15:04:05"
	return minT.Format(layout), usT.Format(layout), hkT.Format(layout), cnT.Format(layout)
}
