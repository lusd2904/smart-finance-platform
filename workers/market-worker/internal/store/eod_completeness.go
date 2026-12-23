package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// eodCoverageThreshold: session-bar coverage below this (vs. symbols active in
// the recent window) triggers a retry pass, then a warning/alert.
const eodCoverageThreshold = 0.90

// cnHolidays: SSE/SZSE/BSE market closures (2025-2027).
var cnHolidays = map[string]bool{
	"2025-01-01": true, "2025-01-28": true, "2025-01-29": true, "2025-01-30": true,
	"2025-01-31": true, "2025-02-01": true, "2025-02-02": true, "2025-02-03": true, "2025-02-04": true,
	"2025-04-04": true, "2025-04-05": true, "2025-04-06": true,
	"2025-05-01": true, "2025-05-02": true, "2025-05-03": true, "2025-05-04": true, "2025-05-05": true,
	"2025-05-31": true, "2025-06-01": true, "2025-06-02": true,
	"2025-10-01": true, "2025-10-02": true, "2025-10-03": true, "2025-10-04": true,
	"2025-10-05": true, "2025-10-06": true, "2025-10-07": true, "2025-10-08": true,
	"2026-01-01": true, "2026-01-02": true,
	"2026-02-15": true, "2026-02-16": true, "2026-02-17": true, "2026-02-18": true,
	"2026-02-19": true, "2026-02-20": true, "2026-02-21": true, "2026-02-22": true, "2026-02-23": true,
	"2026-04-04": true, "2026-04-05": true, "2026-04-06": true,
	"2026-05-01": true, "2026-05-02": true, "2026-05-03": true, "2026-05-04": true, "2026-05-05": true,
	"2026-06-19": true, "2026-06-20": true, "2026-06-21": true,
	"2026-09-25": true,
	"2026-10-01": true, "2026-10-02": true, "2026-10-03": true, "2026-10-04": true,
	"2026-10-05": true, "2026-10-06": true, "2026-10-07": true, "2026-10-08": true,
	"2027-01-01": true, "2027-01-02": true, "2027-01-03": true, "2027-02-06": true, "2027-02-07": true, "2027-02-08": true, "2027-02-09": true, "2027-02-10": true, "2027-02-11": true, "2027-02-12": true,
	"2027-04-05": true, "2027-05-03": true, "2027-05-04": true, "2027-05-05": true, "2027-06-09": true, "2027-09-15": true,
	"2027-10-01": true, "2027-10-02": true, "2027-10-03": true, "2027-10-04": true, "2027-10-05": true, "2027-10-06": true, "2027-10-07": true,
}

// hkHolidays: HKEX full-day closures (2025-2027).
var hkHolidays = map[string]bool{
	"2025-01-01": true, "2025-01-29": true, "2025-01-30": true, "2025-01-31": true,
	"2025-04-04": true, "2025-04-18": true, "2025-04-21": true, "2025-05-01": true,
	"2025-05-05": true, "2025-07-01": true, "2025-10-01": true, "2025-10-07": true,
	"2025-10-29": true, "2025-12-25": true, "2025-12-26": true,
	"2026-01-01": true, "2026-02-17": true, "2026-02-18": true, "2026-02-19": true,
	"2026-04-03": true, "2026-04-06": true, "2026-04-07": true, "2026-05-01": true,
	"2026-05-25": true, "2026-06-19": true, "2026-07-01": true, "2026-09-26": true,
	"2026-10-01": true, "2026-10-19": true, "2026-12-25": true,
	"2027-01-01": true, "2027-02-08": true, "2027-02-09": true, "2027-03-26": true,
	"2027-03-29": true, "2027-04-05": true, "2027-05-01": true, "2027-07-01": true,
	"2027-10-01": true, "2027-12-27": true,
}

// usHolidays: NYSE full-day closures (no daily bar is expected).
var usHolidays = map[string]bool{
	"2025-01-01": true, "2025-01-09": true, "2025-01-20": true, "2025-02-17": true,
	"2025-04-18": true, "2025-05-26": true, "2025-06-19": true, "2025-07-04": true,
	"2025-09-01": true, "2025-11-27": true, "2025-12-25": true,
	"2026-01-01": true, "2026-01-19": true, "2026-02-16": true, "2026-04-03": true,
	"2026-05-25": true, "2026-06-19": true, "2026-07-03": true, "2026-09-07": true,
	"2026-11-26": true, "2026-12-25": true,
	"2027-01-01": true, "2027-01-18": true, "2027-02-15": true, "2027-03-26": true,
	"2027-05-31": true, "2027-06-18": true, "2027-07-05": true, "2027-09-06": true,
	"2027-11-25": true, "2027-12-24": true,
}

func isMarketHoliday(market string, day time.Time) bool {
	key := day.Format("2006-01-02")
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "CN":
		return cnHolidays[key]
	case "HK":
		return hkHolidays[key]
	case "US":
		return usHolidays[key]
	default:
		return false
	}
}

const holidayCacheTTL = 10 * time.Minute

type holidayCacheEntry struct {
	isHoliday bool
	expiresAt time.Time
}

var (
	holidayCache    sync.Map
	holidayClockNow = time.Now
)

func (s *Service) isMarketHolidayDB(ctx context.Context, market string, day time.Time) bool {
	market = strings.ToUpper(strings.TrimSpace(market))
	date := day.Format("2006-01-02")
	key := market + "|" + date
	if s == nil || s.db == nil {
		return isMarketHoliday(market, day)
	}
	now := holidayClockNow()
	if cached, ok := holidayCache.Load(key); ok {
		if entry, valid := cached.(holidayCacheEntry); valid && now.Before(entry.expiresAt) {
			return entry.isHoliday
		}
	}
	var found int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM market_holiday WHERE market=? AND holiday_date=? LIMIT 1`, market, date).Scan(&found)
	if err == nil {
		holidayCache.Store(key, holidayCacheEntry{isHoliday: true, expiresAt: now.Add(holidayCacheTTL)})
		return true
	}
	if err == sql.ErrNoRows {
		fallback := isMarketHoliday(market, day)
		holidayCache.Store(key, holidayCacheEntry{isHoliday: fallback, expiresAt: now.Add(holidayCacheTTL)})
		return fallback
	}
	return isMarketHoliday(market, day)
}

type EODCoverage struct {
	Session string  `json:"session"`
	Got     int     `json:"got"`
	Active  int     `json:"active"`
	Enabled int     `json:"enabled"`
	Ratio   float64 `json:"ratio"`
	At      string  `json:"at"`
}

// eodCompleteness: Got = enabled symbols with a bar on the session date;
// Active = enabled symbols with a bar on one of the last five actual trading dates
// (warrants/units that never trade would otherwise make 90% unreachable).
func (s *Service) eodCompleteness(ctx context.Context, mkt string, session time.Time) EODCoverage {
	sess := session.Format("2006-01-02")
	cov := EODCoverage{Session: sess, At: time.Now().UTC().Format(time.RFC3339)}
	_ = s.db.QueryRowContext(ctx, `
SELECT COUNT(DISTINCT CASE WHEN d.trade_date=? THEN d.symbol END), COUNT(DISTINCT d.symbol)
FROM market_price_history_daily d
JOIN market_instrument i ON i.symbol=d.symbol AND i.market=d.market AND i.enabled='1'
WHERE d.market=? AND d.trade_date IN (SELECT trade_date FROM (SELECT DISTINCT trade_date FROM market_price_history_daily WHERE market=? AND trade_date<=? ORDER BY trade_date DESC LIMIT 5) x)`, sess, mkt, mkt, sess).Scan(&cov.Got, &cov.Active)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM market_instrument WHERE enabled='1' AND market=?`, mkt).Scan(&cov.Enabled)
	if cov.Active > 0 {
		cov.Ratio = float64(cov.Got) / float64(cov.Active)
	}
	return cov
}

// reportEODCompleteness stores the status in redis and, if coverage is still
// below threshold well after the close (so the vendor lag is no excuse),
// raises one in-app notification per market/session.
func (s *Service) reportEODCompleteness(ctx context.Context, mkt string, session time.Time, cov EODCoverage, missing int) {
	raw, _ := json.Marshal(map[string]interface{}{"coverage": cov, "missing": missing, "threshold": eodCoverageThreshold})
	if s.rdb != nil {
		_ = s.rdb.Set(ctx, "sfp:market:eod_completeness:"+mkt, raw, 7*24*time.Hour).Err()
	}
	if session.Weekday() == time.Saturday || session.Weekday() == time.Sunday || s.isMarketHolidayDB(ctx, mkt, session) {
		slog.Info("eod completeness skipped on holiday or weekend", "market", mkt, "session", cov.Session)
		return
	}
	if cov.Active == 0 || cov.Ratio >= eodCoverageThreshold {
		slog.Info("eod completeness ok", "market", mkt, "session", cov.Session, "got", cov.Got, "active", cov.Active, "ratio", cov.Ratio)
		return
	}
	hoursSinceClose := time.Since(sessionClose(mkt, session)).Hours()
	slog.Error("eod completeness below threshold", "market", mkt, "session", cov.Session,
		"got", cov.Got, "active", cov.Active, "ratio", cov.Ratio, "missing", missing, "hoursSinceClose", hoursSinceClose)
	if hoursSinceClose < 4 || s.rdb == nil {
		return // vendor (Sina) publishes US bars ~3h after the close; the follow-up run will retry
	}
	key := fmt.Sprintf("sfp:market:eod_alert:%s:%s", mkt, cov.Session)
	ok, err := s.rdb.SetNX(ctx, key, "1", 3*24*time.Hour).Result()
	if err != nil || !ok {
		return
	}
	title := fmt.Sprintf("日K同步不完整：%s %s", mkt, cov.Session)
	content := fmt.Sprintf("%s 市场 %s 日K覆盖 %d/%d（%.1f%%，阈值 %.0f%%），仍缺 %d 个标的。已自动重试一轮；请检查数据源或手动触发 eod_kline_sync。",
		mkt, cov.Session, cov.Got, cov.Active, cov.Ratio*100, eodCoverageThreshold*100, missing)
	for _, uid := range alertUserIDs() {
		_, err := s.db.ExecContext(ctx, `INSERT INTO plat_notification (user_id, title, content, level, category, is_read, create_time)
VALUES (?, ?, ?, 'warning', 'system', '0', ?)`, uid, title, content, time.Now().In(beijing()).Format("2006-01-02 15:04:05"))
		if err != nil {
			slog.Warn("eod alert insert failed", "user", uid, "err", err)
		}
	}
}

func alertUserIDs() []int {
	raw := strings.TrimSpace(os.Getenv("EOD_ALERT_USER_IDS"))
	if raw == "" {
		raw = "1,101"
	}
	var out []int
	for _, p := range strings.Split(raw, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

func beijing() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

func sessionClose(mkt string, session time.Time) time.Time {
	locName := map[string]string{"CN": "Asia/Shanghai", "HK": "Asia/Hong_Kong", "US": "America/New_York"}[strings.ToUpper(mkt)]
	if locName == "" {
		locName = "America/New_York"
	}
	loc, err := time.LoadLocation(locName)
	if err != nil {
		loc = time.UTC
	}
	hour := map[string]int{"CN": 15, "HK": 16, "US": 16}[strings.ToUpper(mkt)]
	if hour == 0 {
		hour = 16
	}
	y, m, d := session.Date()
	return time.Date(y, m, d, hour, 0, 0, 0, loc)
}
