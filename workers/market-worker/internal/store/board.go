package store

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/cache"
)

type instrumentRow struct {
	Symbol   string
	Name     string
	Market   string
	Category string
}

func (s *Service) RefreshBoardQuotesCache(ctx context.Context) (map[string]interface{}, error) {
	instruments, err := s.listAllInstruments(ctx)
	if err != nil {
		return nil, err
	}
	byMarket := map[string][]string{}
	for _, inst := range instruments {
		if inst.Symbol == "" {
			continue
		}
		mkt := strings.ToUpper(inst.Market)
		if mkt == "" {
			mkt = "US"
		}
		byMarket[mkt] = append(byMarket[mkt], inst.Symbol)
	}

	barsBySymbol := map[string][]dailyBar{}
	for mkt, symbols := range byMarket {
		grouped, err := s.latestDailyBars(ctx, mkt, symbols, 2, "-60d")
		if err != nil {
			slog.Error("board_warmup: MySQL latest daily failed", "market", mkt, "symbols", len(symbols), "err", err)
			continue
		}
		for sym, bars := range grouped {
			barsBySymbol[mkt+"|"+sym] = bars
		}
	}

	quotes := assembleBoardQuotes(instruments, barsBySymbol)
	asOf := beijingNow()
	if s.rdb != nil {
		if err := writeBoardPayloads(ctx, quotes, asOf, func(c context.Context, key string, val interface{}, ttl time.Duration) error {
			return cache.SetJSON(c, s.rdb, key, val, ttl)
		}); err != nil {
			return nil, err
		}
	}
	return map[string]interface{}{"count": len(quotes), "asOf": asOf}, nil
}

func buildBoardPayload(quotes []map[string]interface{}, asOf string) map[string]interface{} {
	indices := []map[string]interface{}{}
	indexSymbols := map[string]bool{}
	for _, q := range quotes {
		cat, _ := q["category"].(string)
		sym, _ := q["symbol"].(string)
		if cat == "index" || strings.HasPrefix(sym, "^") {
			indices = append(indices, q)
			indexSymbols[sym] = true
		}
	}
	rows := []map[string]interface{}{}
	for _, q := range quotes {
		sym, _ := q["symbol"].(string)
		if !indexSymbols[sym] {
			rows = append(rows, q)
		}
	}
	return map[string]interface{}{
		"quotes":  quotes,
		"indices": indices,
		"rows":    rows,
		"source":  "cache",
		"count":   len(quotes),
		"asOf":    asOf,
		"stale":   false,
	}
}

// writeBoardPayloads publishes per-market sharded keys (sfp:cache:board:quotes:{US,HK,CN})
// alongside the legacy unified key so market-read can read market shards without loading 8MB.
func writeBoardPayloads(
	ctx context.Context,
	quotes []map[string]interface{},
	asOf string,
	setJSON func(context.Context, string, interface{}, time.Duration) error,
) error {
	byMarket := map[string][]map[string]interface{}{
		"US": {},
		"HK": {},
		"CN": {},
	}
	for _, q := range quotes {
		mkt := strings.ToUpper(strings.TrimSpace(fmt.Sprint(q["market"])))
		if _, ok := byMarket[mkt]; ok {
			byMarket[mkt] = append(byMarket[mkt], q)
		}
	}
	for _, mkt := range []string{"US", "HK", "CN"} {
		shardPayload := buildBoardPayload(byMarket[mkt], asOf)
		if err := setJSON(ctx, cache.BoardQuotesMarketKey(mkt), shardPayload, cache.BoardQuotesTTL); err != nil {
			return err
		}
	}
	return setJSON(ctx, cache.BoardQuotesKey, buildBoardPayload(quotes, asOf), cache.BoardQuotesTTL)
}

func (s *Service) latestDailyBars(ctx context.Context, market string, symbols []string, n int, start string) (map[string][]dailyBar, error) {
	if s.boardKlines != nil {
		return s.boardKlines.LatestDaily(ctx, market, symbols, n, start)
	}
	return queryLatestDailyMySQL(ctx, s.db, market, symbols, n, start)
}

func assembleBoardQuotes(instruments []instrumentRow, barsBySymbol map[string][]dailyBar) []map[string]interface{} {
	quotes := make([]map[string]interface{}, 0, len(instruments))
	for _, inst := range instruments {
		mkt := strings.ToUpper(inst.Market)
		if mkt == "" {
			mkt = "US"
		}
		bars := barsBySymbol[mkt+"|"+inst.Symbol]
		if len(bars) == 0 {
			bars = barsBySymbol[inst.Symbol]
		}
		quote := buildQuoteFromKlines(bars)
		source := "none"
		if len(bars) > 0 {
			source = "mysql"
		}
		last := quote["last"]
		changeRate := quote["changeRate"]
		changeText := "--"
		up := true
		if rate, ok := changeRate.(float64); ok {
			changeText = fmt.Sprintf("%+.2f%%", rate)
			up = rate >= 0
		}
		quotes = append(quotes, map[string]interface{}{
			"symbol":     inst.Symbol,
			"name":       inst.Name,
			"market":     mkt,
			"category":   inst.Category,
			"price":      last,
			"open":       quote["open"],
			"high":       quote["high"],
			"low":        quote["low"],
			"volume":     quote["volume"],
			"change":     quote["change"],
			"changeRate": changeRate,
			"prevClose":  quote["prevClose"],
			"tradeDate":  quote["tradeDate"],
			"changeText": changeText,
			"up":         up,
			"source":     source,
			"bars":       len(bars),
		})
	}
	return quotes
}

// The enabled instrument list (~15k rows, ~1.5 MB over the ~41ms cross-DC
// link) only changes when listings sync runs. board_warmup runs every 10 min,
// so a plain 5-10 min TTL would never hit; instead a cheap index-only
// fingerprint (enabled COUNT + MAX(id)) decides whether to reload, with a hard
// TTL so renames/category edits still show up within instrumentListMaxAge.
const instrumentListMaxAge = 30 * time.Minute

var instrumentListCache struct {
	sync.Mutex
	rows []instrumentRow
	fp   string
	at   time.Time
}

func (s *Service) instrumentFingerprint(ctx context.Context) string {
	var n, maxID int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(instrument_id),0) FROM market_instrument WHERE enabled='1'`).Scan(&n, &maxID); err != nil {
		return ""
	}
	return fmt.Sprintf("%d/%d", n, maxID)
}

func (s *Service) listAllInstruments(ctx context.Context) ([]instrumentRow, error) {
	instrumentListCache.Lock()
	defer instrumentListCache.Unlock()
	fp := s.instrumentFingerprint(ctx)
	c := &instrumentListCache
	if c.rows != nil && fp != "" && fp == c.fp && time.Since(c.at) < instrumentListMaxAge {
		return c.rows, nil
	}
	out, err := s.queryAllInstruments(ctx)
	if err != nil {
		if c.rows != nil {
			slog.Warn("instrument list refresh failed, serving cached list", "err", err)
			return c.rows, nil
		}
		return nil, err
	}
	c.rows, c.fp, c.at = out, fp, time.Now()
	return out, nil
}

func (s *Service) queryAllInstruments(ctx context.Context) ([]instrumentRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, name, market, category
FROM market_instrument
WHERE enabled='1'
ORDER BY FIELD(market, 'US','HK','CN'), symbol`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []instrumentRow
	for rows.Next() {
		var inst instrumentRow
		if err := rows.Scan(&inst.Symbol, &inst.Name, &inst.Market, &inst.Category); err != nil {
			continue
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

func buildQuoteFromKlines(bars []dailyBar) map[string]interface{} {
	if len(bars) == 0 {
		return map[string]interface{}{}
	}
	last := bars[len(bars)-1]
	var prev *dailyBar
	if len(bars) > 1 {
		p := bars[len(bars)-2]
		prev = &p
	}
	var change, changeRate interface{}
	if prev != nil && prev.Close > 0 && last.Close > 0 {
		chg := last.Close - prev.Close
		change = round4(chg)
		changeRate = round4(chg / prev.Close * 100)
	}
	prevClose := interface{}(nil)
	if prev != nil {
		prevClose = prev.Close
	}
	return map[string]interface{}{
		"last":       last.Close,
		"open":       last.Open,
		"high":       last.High,
		"low":        last.Low,
		"volume":     last.Volume,
		"tradeDate":  last.Date,
		"change":     change,
		"changeRate": changeRate,
		"prevClose":  prevClose,
	}
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func beijingNow() string {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.Now().Format("2006-01-02 15:04:05")
	}
	return time.Now().In(loc).Format("2006-01-02 15:04:05")
}
