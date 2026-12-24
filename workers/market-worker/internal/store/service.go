package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/redis/go-redis/v9"
	"log/slog"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/influx"
	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/kline"
)

type Instrument struct {
	Symbol   string
	Name     string
	Market   string
	Category string
	Bars     int
	LastDate sql.NullString
}

type Service struct {
	db          *sql.DB
	influx      *influx.Writer
	reader      *influx.Reader
	kline       *kline.Client
	rdb         *redis.Client
	cfg         config.Config
	boardKlines boardKlineSource
}

func NewService(cfg config.Config, writer *influx.Writer, reader *influx.Reader, klineClient *kline.Client, rdb *redis.Client) (*Service, error) {
	dsn := fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?charset=utf8mb4&parseTime=true&loc=Local&timeout=5s&readTimeout=120s&writeTimeout=60s",
		cfg.MySQLUser, cfg.MySQLPassword, cfg.MySQLHost, cfg.MySQLPort, cfg.MySQLDatabase)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetConnMaxLifetime(30 * time.Minute) // P6: 统一连接生命周期，避免被 MySQL wait_timeout / 代理断开的陈旧连接
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetMaxIdleConns(2)
	if err := db.Ping(); err != nil {
		return nil, err
	}
	if reader == nil {
		reader = influx.NewReader(db)
	}
	return &Service{
		db: db, influx: writer, reader: reader, kline: klineClient, rdb: rdb, cfg: cfg,
		boardKlines: mysqlBoardKlines{db: db},
	}, nil
}

func (s *Service) Close() error {
	return s.db.Close()
}

func (s *Service) DB() *sql.DB {
	return s.db
}

// SyncSymbol fetches daily bars and upserts MySQL first. Influx WriteDaily is
// best-effort so eod_kline_sync / market_sync can fill ^GSPC and featured
// dailies when sentiment-influxdb is down.
func (s *Service) SyncSymbol(ctx context.Context, symbol, market string, years int) (int, error) {
	rows, _ := s.kline.FetchReal(ctx, symbol, market, years)
	rows = kline.CapRows(rows, s.eodSessionDate(ctx, market).Format("2006-01-02"))
	if len(rows) == 0 {
		return 0, nil
	}
	var influxW dailyInfluxWriter
	if s.influx != nil {
		influxW = s.influx
	}
	return writeDailyDual(ctx, influxW, s.db, market, rows)
}

func (s *Service) SyncFeatured(ctx context.Context, years int) (map[string]interface{}, error) {
	targets, err := s.listUniverse(ctx, []string{"US", "CN", "HK"}, false)
	if err != nil {
		return nil, err
	}
	return s.syncTargets(ctx, targets, years, s.cfg.SymbolInterval, true)
}

func (s *Service) SyncUniverse(ctx context.Context, years int) (map[string]interface{}, error) {
	targets, err := s.listUniverse(ctx, []string{"US", "CN", "HK"}, true)
	if err != nil {
		return nil, err
	}
	interval := s.cfg.SymbolInterval
	if interval < 1.0 {
		interval = 1.5
	}
	return s.syncTargets(ctx, targets, years, interval, true)
}

// EODOptions controls eod_kline_sync.
//   - default (incremental): only bars in [session-Days, session] are written.
//   - Full=true: legacy behaviour, Years of history per symbol (heavy: ~2.8M rows for US).
//   - Symbols: restrict to these symbols (manual backfill).
//   - Force: do not skip symbols that already have the session bar.
type EODOptions struct {
	Days       int
	Full       bool
	Years      int
	Symbols    []string
	Force      bool
	SkipMinute bool
}

func (s *Service) SyncEODMarket(ctx context.Context, market string, opt EODOptions) (map[string]interface{}, error) {
	mkt := strings.ToUpper(market)
	session := s.eodSessionDate(ctx, mkt)
	sessionStr := session.Format("2006-01-02")
	if opt.Days <= 0 {
		opt.Days = 10
	}
	if opt.Years <= 0 {
		opt.Years = 2
	}
	fromStr := session.AddDate(0, 0, -opt.Days).Format("2006-01-02")
	targets, err := s.listUniverse(ctx, []string{mkt}, true)
	if err != nil {
		return nil, err
	}
	if len(opt.Symbols) > 0 {
		want := map[string]bool{}
		for _, x := range opt.Symbols {
			want[strings.ToUpper(strings.TrimSpace(x))] = true
		}
		kept := targets[:0]
		for _, t := range targets {
			if want[strings.ToUpper(t.Symbol)] {
				kept = append(kept, t)
			}
		}
		targets = kept
	}
	interval := s.cfg.SymbolInterval
	details := map[string]int{}
	skipped := []string{}
	total := 0
	syncOne := func(t Instrument) (int, bool, error) {
		var rows []kline.Row
		if opt.Full {
			rows, _ = s.kline.FetchReal(ctx, t.Symbol, t.Market, opt.Years)
			rows = kline.CapRows(rows, sessionStr)
		} else {
			// akfix 2026-10-29: if the symbol's last stored bar is older than the
			// window, widen the window back to that bar (max 1 year, the vendors'
			// recent depth) so missed days self-heal instead of leaving a gap.
			from := gapAwareFrom(fromStr, t, session)
			rows, _ = s.kline.FetchRecent(ctx, t.Symbol, t.Market, from, sessionStr)
		}
		has := false
		for _, r := range rows {
			if r.TradeDate == sessionStr {
				has = true
				break
			}
		}
		if len(rows) == 0 {
			return 0, false, nil
		}
		var influxW dailyInfluxWriter
		if s.influx != nil {
			influxW = s.influx
		}
		n, err := writeDailyDual(ctx, influxW, s.db, t.Market, rows)
		return n, has && err == nil, err
	}
	pass := func(list []Instrument) []Instrument {
		return runBoundedEODPass(ctx, list, s.cfg.EODConcurrency, interval, syncOne, details, &total)
	}
	var work []Instrument
	for _, t := range targets {
		last := ""
		if t.LastDate.Valid {
			last = t.LastDate.String
		}
		if !opt.Force && shouldSkipEOD(last, session) {
			skipped = append(skipped, t.Symbol)
			continue
		}
		work = append(work, t)
	}
	missing := pass(work)
	firstMissing := len(missing)
	cov := s.eodCompleteness(ctx, mkt, session)
	retried := 0
	// Completeness check: retry missing symbols once when coverage is below
	// threshold or when only a small batch (<=500) failed transiently.
	if shouldRetryEODMissing(cov, len(missing)) && ctx.Err() == nil {
		retried = len(missing)
		slog.Warn("eod completeness retry triggered for missing symbols",
			"market", mkt, "session", sessionStr, "got", cov.Got, "active", cov.Active,
			"ratio", cov.Ratio, "retry", retried)
		missing = pass(missing)
		cov = s.eodCompleteness(ctx, mkt, session)
	}
	s.reportEODCompleteness(ctx, mkt, session, cov, len(missing))
	var minute map[string]interface{}
	if !opt.SkipMinute {
		minute, err = s.SyncMinutes(ctx, mkt, interval)
		if err != nil {
			return nil, err
		}
	}
	synced := []string{}
	for sym, pts := range details {
		if pts > 0 {
			synced = append(synced, sym)
		}
	}
	failed := make([]string, 0, len(missing))
	for _, t := range missing {
		failed = append(failed, t.Symbol)
	}
	if len(failed) > 300 {
		failed = append(failed[:300], fmt.Sprintf("...(+%d)", len(missing)-300))
	}
	return map[string]interface{}{
		"market":      mkt,
		"sessionDate": sessionStr,
		"mode":        map[bool]string{true: "full", false: "incremental"}[opt.Full],
		"window":      []string{fromStr, sessionStr},
		"daily": map[string]interface{}{
			"scanned":        len(targets),
			"synced_symbols": len(synced),
			"skipped":        len(skipped),
			"missing_first":  firstMissing,
			"retried":        retried,
			"failed":         failed,
			"total_points":   total,
		},
		"completeness": cov,
		"minute":       minute,
	}, nil
}

func shouldRetryEODMissing(cov EODCoverage, missingCount int) bool {
	if missingCount <= 0 {
		return false
	}
	return (cov.Active > 0 && cov.Ratio < eodCoverageThreshold) || missingCount <= 500
}

func runBoundedEODPass(
	ctx context.Context,
	list []Instrument,
	concurrency int,
	interval float64,
	syncOne func(Instrument) (int, bool, error),
	details map[string]int,
	total *int,
) []Instrument {
	if len(list) == 0 {
		return nil
	}
	workers := concurrency
	if workers <= 0 {
		workers = 1
	}
	if workers > len(list) {
		workers = len(list)
	}
	jobs := make(chan Instrument, len(list))
	for _, t := range list {
		jobs <- t
	}
	close(jobs)

	var mu sync.Mutex
	var missing []Instrument
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			first := true
			for t := range jobs {
				if ctx.Err() != nil {
					return
				}
				if !first && interval > 0 {
					if err := ctxutil.Sleep(ctx, time.Duration(interval*float64(time.Second))); err != nil {
						return
					}
				}
				first = false
				pts, has, err := syncOne(t)
				mu.Lock()
				details[t.Symbol] = pts
				*total += pts
				if !has || err != nil {
					missing = append(missing, t)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	sort.Slice(missing, func(i, j int) bool {
		return missing[i].Symbol < missing[j].Symbol
	})
	return missing
}

func (s *Service) SyncMinutes(ctx context.Context, market string, interval float64) (map[string]interface{}, error) {
	targets, err := s.minuteTargets(ctx, market, 80)
	if err != nil {
		return nil, err
	}
	synced := []string{}
	failed := []string{}
	total := 0
	for i, sym := range targets {
		if ctx.Err() != nil {
			break
		}
		rows, fetchErr := s.kline.FetchMinute(ctx, sym, market)
		if fetchErr != nil || len(rows) == 0 {
			failed = append(failed, sym)
			continue
		}
		bars := minuteBarsFromRows(rows)
		var influxW minuteInfluxWriter
		if s.influx != nil {
			influxW = s.influx
		}
		n, writeErr := writeMinutesDual(ctx, influxW, s.db, market, minuteSource(rows), bars)
		if writeErr != nil || n == 0 {
			failed = append(failed, sym)
			continue
		}
		synced = append(synced, sym)
		total += n
		if interval > 0 && i < len(targets)-1 {
			if sleepErr := ctxutil.Sleep(ctx, time.Duration(interval*float64(time.Second))); sleepErr != nil {
				break
			}
		}
	}
	return map[string]interface{}{ //nolint:nilerr // 上下文取消时返回已同步的部分统计结果
		"market": market, "scanned": len(targets),
		"synced_symbols": synced, "failed": failed, "total_points": total,
	}, nil
}

func (s *Service) syncTargets(ctx context.Context, targets []Instrument, years int, interval float64, skipSynced bool) (map[string]interface{}, error) {
	details := map[string]int{}
	skipped := []string{}
	failed := []string{}
	total := 0
	for i, t := range targets {
		if ctx.Err() != nil {
			break
		}
		last := ""
		if t.LastDate.Valid {
			last = t.LastDate.String
		}
		if skipSynced && shouldSkipSynced(t.Bars, last, s.cfg.SkipMinBars, s.cfg.SkipFreshDays) {
			skipped = append(skipped, t.Symbol)
			details[t.Symbol] = 0
			continue
		}
		pts, err := s.SyncSymbol(ctx, t.Symbol, t.Market, years)
		details[t.Symbol] = pts
		total += pts
		if pts <= 0 || err != nil {
			failed = append(failed, t.Symbol)
		} else if interval > 0 && i < len(targets)-1 {
			if err := ctxutil.Sleep(ctx, time.Duration(interval*float64(time.Second))); err != nil {
				break
			}
		}
	}
	synced := []string{}
	for sym, pts := range details {
		if pts > 0 {
			synced = append(synced, sym)
		}
	}
	return map[string]interface{}{
		"synced_symbols": synced,
		"skipped":        skipped,
		"total_points":   total,
		"details":        details,
		"failed":         failed,
		"scanned":        len(targets),
	}, nil
}

func (s *Service) listUniverse(ctx context.Context, markets []string, includeListed bool) ([]Instrument, error) {
	if len(markets) == 0 {
		markets = []string{"US", "CN", "HK"}
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(markets)), ",")
	args := make([]interface{}, len(markets))
	for i, m := range markets {
		args[i] = strings.ToUpper(m)
	}
	query := fmt.Sprintf(`
SELECT i.symbol, i.name, i.market, i.category,
       COALESCE(p.bars, 0) AS bars, p.last_date
FROM market_instrument i
LEFT JOIN LATERAL (
  SELECT COUNT(*) AS bars, MAX(trade_date) AS last_date
  FROM market_price_history_daily d
  WHERE d.symbol = i.symbol
) p ON TRUE
WHERE i.enabled='1' AND i.market IN (%s)`, placeholders)
	if !includeListed {
		query += " AND i.category <> 'listed'"
	}
	query += " ORDER BY FIELD(i.market, 'US','HK','CN'), i.symbol"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Instrument
	for rows.Next() {
		var inst Instrument
		if err := rows.Scan(&inst.Symbol, &inst.Name, &inst.Market, &inst.Category, &inst.Bars, &inst.LastDate); err != nil {
			continue
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

func (s *Service) minuteTargets(ctx context.Context, market string, cap int) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol FROM market_top50_snapshot
WHERE market=? AND trade_date=(SELECT MAX(trade_date) FROM market_top50_snapshot WHERE market=?)
ORDER BY rank_no`, market, market)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var sym string
			if err := rows.Scan(&sym); err != nil || sym == "" || seen[sym] {
				continue
			}
			seen[sym] = true
			out = append(out, sym)
		}
	}
	featured := featuredSymbols(market)
	for _, sym := range featured {
		if !seen[sym] {
			seen[sym] = true
			out = append(out, sym)
		}
	}
	if cap > 0 && len(out) > cap {
		out = out[:cap]
	}
	return out, nil
}

func featuredSymbols(market string) []string {
	// Featured stocks plus pinned indices so eod minute / market_sync keep writing them.
	// 上证指数 is 000001.SH only. Bare 000001 and 000001.SZ stay 平安银行 (do not pin as index).
	all := map[string][]string{
		"US": {"AAPL", "MSFT", "NVDA", "TSLA", "GOOGL", "AMZN", "META"},
		"HK": {"0700.HK", "9988.HK", "3690.HK", "HSI", "HSTECH", "HSCEI"},
		"CN": {"600519.SH", "000001.SZ", "000001.SH", "399001", "399006"},
	}
	return all[strings.ToUpper(market)]
}

func shouldSkipSynced(bars int, lastDate string, minBars, freshDays int) bool {
	if bars < minBars || lastDate == "" {
		return false
	}
	last, err := time.Parse("2006-01-02", lastDate[:10])
	if err != nil {
		return false
	}
	return time.Since(last) <= time.Duration(freshDays)*24*time.Hour
}

func gapAwareFrom(fromStr string, t Instrument, session time.Time) string {
	if !t.LastDate.Valid || len(t.LastDate.String) < 10 {
		return fromStr
	}
	last := t.LastDate.String[:10]
	if last >= fromStr {
		return fromStr
	}
	floor := session.AddDate(-1, 0, 0).Format("2006-01-02")
	if last < floor {
		return floor
	}
	return last
}

func shouldSkipEOD(lastDate string, session time.Time) bool {
	if lastDate == "" {
		return false
	}
	last, err := time.Parse("2006-01-02", lastDate[:10])
	if err != nil {
		return false
	}
	return !last.Before(session)
}

func (s *Service) eodSessionDate(ctx context.Context, market string) time.Time {
	return eodSessionDateWith(market, time.Now(), func(m string, d time.Time) bool {
		return s.isMarketHolidayDB(ctx, m, d)
	})
}

func eodSessionDateWith(market string, nowInstant time.Time, holidayFn func(string, time.Time) bool) time.Time {
	locName := map[string]string{"CN": "Asia/Shanghai", "HK": "Asia/Hong_Kong", "US": "America/New_York"}[strings.ToUpper(market)]
	if locName == "" {
		locName = "America/New_York"
	}
	loc, err := time.LoadLocation(locName)
	if err != nil {
		loc = time.UTC
	}
	closeHour := map[string]int{"CN": 15, "HK": 16, "US": 16}[strings.ToUpper(market)]
	if closeHour == 0 {
		closeHour = 16
	}
	now := nowInstant.In(loc)
	day := now
	if now.Hour() < closeHour || (now.Hour() == closeHour && now.Minute() < 5) {
		day = now.AddDate(0, 0, -1)
	}
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday || holidayFn(market, day) {
		day = day.AddDate(0, 0, -1)
	}
	y, m, d := day.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
