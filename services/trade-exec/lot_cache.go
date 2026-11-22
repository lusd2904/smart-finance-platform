package tradeexec

import (
	"context"
	"strings"
	"sync"
	"time"
)

// FIX 2026-11-22 (T7): 港股真实每手股数（static_info.lot_size）进程内有界缓存，
// 避免每笔港股买单按固定 100 股取整导致腾讯/比亚迪等大/小手数标的被券商拒单。
const (
	lotCacheTTL        = 24 * time.Hour
	maxLotCacheEntries = 4096
)

// LotSizer 是 Broker 的可选扩展接口：提供按标的查询真实每手股数的能力。
// 未实现该接口的 Broker / 测试替身将由 ResolveLotSize 自动回退到 LotForMarket。
type LotSizer interface {
	LotSize(ctx context.Context, creds Creds, symbol, market string) int
}

type lotCacheEntry struct {
	lotSize   int
	expiresAt time.Time
}

type lotCache struct {
	mu      sync.RWMutex
	entries map[string]lotCacheEntry
	now     func() time.Time
}

var sharedLotCache = &lotCache{
	entries: make(map[string]lotCacheEntry),
	now:     time.Now,
}

func (c *lotCache) get(lbSymbol string) (int, bool) {
	if c == nil || lbSymbol == "" {
		return 0, false
	}
	c.mu.RLock()
	e, ok := c.entries[lbSymbol]
	now := c.now()
	c.mu.RUnlock()
	if !ok || e.lotSize <= 0 || now.After(e.expiresAt) {
		return 0, false
	}
	return e.lotSize, true
}

func (c *lotCache) set(lbSymbol string, lot int) {
	if c == nil || lbSymbol == "" || lot <= 0 {
		return
	}
	now := c.now()
	c.mu.Lock()
	if _, exists := c.entries[lbSymbol]; !exists && len(c.entries) >= maxLotCacheEntries {
		for k, v := range c.entries {
			if now.After(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxLotCacheEntries {
			for k := range c.entries {
				delete(c.entries, k)
				break
			}
		}
	}
	c.entries[lbSymbol] = lotCacheEntry{lotSize: lot, expiresAt: now.Add(lotCacheTTL)}
	c.mu.Unlock()
}

// ResolveLotSize returns the board lot size for symbol/market, querying LotSizer
// when available (primarily for HK stocks whose lot sizes vary by ticker) and
// safely falling back to LotForMarket.
func ResolveLotSize(ctx context.Context, broker Broker, creds Creds, symbol, market string) int {
	if broker != nil {
		if sizer, ok := broker.(LotSizer); ok {
			if lot := sizer.LotSize(ctx, creds, symbol, market); lot > 0 {
				return lot
			}
		}
	}
	return LotForMarket(market)
}

// LotSize returns the board lot size for symbol/market. Non-HK markets use static
// market rules; HK symbols query StaticInfo with a 24h cache and fall back to 100.
func (s *SDKBroker) LotSize(ctx context.Context, creds Creds, symbol, market string) int {
	_, mkt := ParseSymbolMarket(symbol, market)
	if !strings.EqualFold(mkt, "HK") {
		return LotForMarket(mkt)
	}
	lb := ToLongbridgeSymbol(symbol, mkt)
	if lb == "" {
		return LotForMarket(mkt)
	}
	if lot, ok := sharedLotCache.get(lb); ok {
		return lot
	}
	if !creds.Configured() {
		return LotForMarket(mkt)
	}
	qctx, err := quoteCtx(creds)
	if err != nil {
		return LotForMarket(mkt)
	}
	qTimeoutCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := qctx.StaticInfo(qTimeoutCtx, []string{lb})
	if err == nil && len(rows) > 0 && rows[0] != nil && rows[0].LotSize > 0 {
		lot := int(rows[0].LotSize)
		sharedLotCache.set(lb, lot)
		return lot
	}
	return LotForMarket(mkt)
}
