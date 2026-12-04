package quotes

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"log"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/cache"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/tencent"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/timeutil"
)

const (
	IndexTTLSeconds      = 30
	IndexEmptyTTLSeconds = 3
	LiveTTLSeconds       = 5
	LiveEmptyTTLSeconds  = 3
	LiveCachePrefix      = "market:live:quotes:"
	fetchChunk           = 40
)

// Fetcher is the Tencent (or test double) batch quote source.
type Fetcher interface {
	FetchBatch(ctx context.Context, codes []string) (map[string]tencent.Quote, error)
}

// JSONCache abstracts Redis JSON cache operations for testability.
type JSONCache interface {
	GetJSON(ctx context.Context, key string) (map[string]interface{}, error)
	SetJSON(ctx context.Context, key string, value interface{}, ttlSeconds int) error
}

type sfCall struct {
	done chan struct{}
	val  map[string]interface{}
}

type Service struct {
	Cache      *cache.Cache
	CacheStore JSONCache
	Fetcher    Fetcher

	sfMu     sync.Mutex
	inflight map[string]*sfCall
}

func (s *Service) store() JSONCache {
	if s.CacheStore != nil {
		return s.CacheStore
	}
	if s.Cache != nil {
		return s.Cache
	}
	return nil
}

func (s *Service) singleflight(ctx context.Context, key string, fn func(context.Context) map[string]interface{}) (map[string]interface{}, bool) {
	s.sfMu.Lock()
	if s.inflight == nil {
		s.inflight = map[string]*sfCall{}
	}
	if c, ok := s.inflight[key]; ok {
		s.sfMu.Unlock()
		select {
		case <-c.done:
			return cloneMap(c.val), true
		case <-ctx.Done():
			return nil, true
		}
	}
	c := &sfCall{done: make(chan struct{})}
	s.inflight[key] = c
	s.sfMu.Unlock()

	go func() {
		defer func() {
			s.sfMu.Lock()
			delete(s.inflight, key)
			s.sfMu.Unlock()
			close(c.done)
		}()
		sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		c.val = fn(sfCtx)
	}()

	select {
	case <-c.done:
		return cloneMap(c.val), false
	case <-ctx.Done():
		return nil, false
	}
}

func cloneMap(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}
	out := make(map[string]interface{}, len(src)+1)
	for k, v := range src {
		out[k] = v
	}
	return out
}

var indexSpecs = []struct {
	Code   string
	Name   string
	Market string
}{
	{"usINX", "标普500", "US"},
	{"usIXIC", "纳斯达克", "US"},
	{"usDJI", "道琼斯", "US"},
	{"r_hkHSI", "恒生指数", "HK"},
	{"r_hkHSTECH", "恒生科技", "HK"},
	{"r_hkHSCEI", "恒生国企", "HK"},
	{"sh000001", "上证指数", "CN"},
	{"sz399006", "创业板指数", "CN"},
	{"sh000688", "科创板指数", "CN"},
}

// IndexQuotes returns the FE index-bar payload (same shape as Python MarketIndexService).
func (s *Service) IndexQuotes(ctx context.Context) map[string]interface{} {
	st := s.store()
	if st != nil {
		if cached, err := st.GetJSON(ctx, cache.IndexQuotesKey); err == nil && cached != nil {
			out := cloneMap(cached)
			out["cached"] = true
			return out
		}
	}
	payload, shared := s.singleflight(ctx, "index:"+cache.IndexQuotesKey, func(sfCtx context.Context) map[string]interface{} {
		if st != nil {
			if cached, err := st.GetJSON(sfCtx, cache.IndexQuotesKey); err == nil && cached != nil {
				out := cloneMap(cached)
				out["cached"] = true
				return out
			}
		}
		items := s.fetchIndexItems(sfCtx)
		res := map[string]interface{}{
			"items": items,
			"asOf":  timeutil.NowBeijingRFC(),
		}
		if st != nil {
			ttl := IndexTTLSeconds
			if len(items) == 0 {
				ttl = IndexEmptyTTLSeconds
			}
			_ = st.SetJSON(sfCtx, cache.IndexQuotesKey, res, ttl)
		}
		res["cached"] = false
		return res
	})
	if payload == nil {
		return map[string]interface{}{"items": []map[string]interface{}{}, "asOf": timeutil.NowBeijingRFC(), "cached": false}
	}
	if shared {
		payload["cached"] = true
	}
	return payload
}

func (s *Service) fetchIndexItems(ctx context.Context) []map[string]interface{} {
	if s.Fetcher == nil {
		return []map[string]interface{}{}
	}
	codes := make([]string, 0, len(indexSpecs))
	for _, spec := range indexSpecs {
		codes = append(codes, spec.Code)
	}
	quotes, err := s.Fetcher.FetchBatch(ctx, codes)
	if err != nil {
		log.Printf("index-quotes: batch failed: %v", err)
		return []map[string]interface{}{}
	}
	items := make([]map[string]interface{}, 0, len(indexSpecs))
	for _, spec := range indexSpecs {
		quote, ok := quotes[spec.Code]
		if !ok || quote.Last == nil {
			continue
		}
		changePct := quote.ChangePct
		if changePct == nil && quote.Last != nil && quote.PrevClose != nil && *quote.PrevClose != 0 {
			v := round2((*quote.Last / *quote.PrevClose - 1.0) * 100)
			changePct = &v
		}
		items = append(items, map[string]interface{}{
			"market":    spec.Market,
			"symbol":    spec.Code,
			"name":      spec.Name,
			"last":      *quote.Last,
			"prevClose": nullFloat(quote.PrevClose),
			"changePct": nullFloat(changePct),
			"quoteTime": quote.QuoteTime,
		})
	}
	return items
}

// LiveQuotes returns the FE quotes snapshot (Tencent + Redis 5s cache).
// Longbridge push stays on Python until P1; this is the same fallback Python uses
// when QuoteContext is unavailable.
func (s *Service) LiveQuotes(ctx context.Context, pairs []Pair) map[string]interface{} {
	normalized := make([]Pair, 0, len(pairs))
	seen := map[string]bool{}
	for _, pair := range pairs {
		p, ok := NormalizeSymbolMarket(pair.Symbol, pair.Market)
		if !ok || seen[p.Key()] {
			continue
		}
		seen[p.Key()] = true
		normalized = append(normalized, p)
		if len(normalized) >= MaxLiveSymbols {
			break
		}
	}
	if len(normalized) == 0 {
		return map[string]interface{}{
			"items":  []interface{}{},
			"asOf":   timeutil.NowBeijingRFC(),
			"source": "empty",
			"cached": false,
		}
	}
	cacheKey := LiveCachePrefix + liveCacheHash(normalized)
	st := s.store()
	if st != nil {
		if cached, err := st.GetJSON(ctx, cacheKey); err == nil && cached != nil {
			if _, ok := cached["items"]; ok {
				out := cloneMap(cached)
				out["cached"] = true
				return out
			}
		}
	}
	payload, shared := s.singleflight(ctx, "live:"+cacheKey, func(sfCtx context.Context) map[string]interface{} {
		if st != nil {
			if cached, err := st.GetJSON(sfCtx, cacheKey); err == nil && cached != nil {
				if _, ok := cached["items"]; ok {
					out := cloneMap(cached)
					out["cached"] = true
					return out
				}
			}
		}
		items := s.fetchLiveItems(sfCtx, normalized)
		res := map[string]interface{}{
			"items":  items,
			"asOf":   timeutil.NowBeijingRFC(),
			"source": payloadSource(items),
		}
		if st != nil {
			ttl := LiveTTLSeconds
			if len(items) == 0 {
				// Short negative cache prevents thundering herd on Tencent API when symbols return empty.
				ttl = LiveEmptyTTLSeconds
			}
			_ = st.SetJSON(sfCtx, cacheKey, res, ttl)
		}
		res["cached"] = false
		return res
	})
	if payload == nil {
		return map[string]interface{}{"items": []map[string]interface{}{}, "asOf": timeutil.NowBeijingRFC(), "source": "tencent", "cached": false}
	}
	if shared {
		payload["cached"] = true
	}
	return payload
}

func (s *Service) fetchLiveItems(ctx context.Context, pairs []Pair) []map[string]interface{} {
	if s.Fetcher == nil {
		return []map[string]interface{}{}
	}
	codeMap := map[string]Pair{}
	codes := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		code := tencent.Symbol(pair.Symbol, pair.Market)
		if code == "" || codeMap[code].Symbol != "" {
			continue
		}
		codeMap[code] = pair
		codes = append(codes, code)
	}
	quotes := map[string]tencent.Quote{}
	for i := 0; i < len(codes); i += fetchChunk {
		end := i + fetchChunk
		if end > len(codes) {
			end = len(codes)
		}
		chunk, err := s.Fetcher.FetchBatch(ctx, codes[i:end])
		if err != nil {
			log.Printf("live-quotes: tencent batch failed n=%d: %v", end-i, err)
			continue
		}
		for k, v := range chunk {
			quotes[k] = v
		}
	}
	items := make([]map[string]interface{}, 0, len(pairs))
	for _, pair := range pairs {
		code := tencent.Symbol(pair.Symbol, pair.Market)
		quote, ok := quotes[code]
		if !ok || quote.Last == nil {
			continue
		}
		changePct := quote.ChangePct
		if changePct == nil && quote.PrevClose != nil && *quote.PrevClose != 0 {
			v := round2((*quote.Last / *quote.PrevClose - 1.0) * 100)
			changePct = &v
		}
		name := quote.Name
		if name == "" {
			name = pair.Symbol
		}
		items = append(items, map[string]interface{}{
			"symbol":     pair.Symbol,
			"market":     pair.Market,
			"name":       name,
			"last":       *quote.Last,
			"prevClose":  nullFloat(quote.PrevClose),
			"changePct":  nullFloat(changePct),
			"changeRate": nullFloat(changePct),
			"quoteTime":  quote.QuoteTime,
			"source":     "tencent",
		})
	}
	return items
}

func liveCacheHash(pairs []Pair) string {
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, p.Market+":"+p.Symbol)
	}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, ",")))
	return hex.EncodeToString(sum[:])[:16]
}

func payloadSource(items []map[string]interface{}) string {
	if len(items) == 0 {
		return "tencent"
	}
	return "tencent"
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func nullFloat(v *float64) interface{} {
	if v == nil {
		return nil
	}
	return *v
}
