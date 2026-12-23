package quotes

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/tencent"
)

type stubFetcher map[string]tencent.Quote

func (s stubFetcher) FetchBatch(_ context.Context, codes []string) (map[string]tencent.Quote, error) {
	out := map[string]tencent.Quote{}
	for _, code := range codes {
		if q, ok := s[code]; ok {
			out[code] = q
		}
	}
	return out, nil
}

func f64(v float64) *float64 { return &v }

func TestIndexQuotesFromFetcher(t *testing.T) {
	svc := &Service{Fetcher: stubFetcher{
		"usINX":    {Name: "标普500", Last: f64(5000), PrevClose: f64(4900), ChangePct: f64(2.04), QuoteTime: "10:00"},
		"sh000001": {Name: "上证", Last: f64(3000), PrevClose: f64(3010), ChangePct: f64(-0.33)},
	}}
	out := svc.IndexQuotes(context.Background())
	if out["cached"] != false {
		t.Fatalf("cached=%v", out["cached"])
	}
	items, _ := out["items"].([]map[string]interface{})
	if len(items) != 2 {
		t.Fatalf("items=%d %#v", len(items), out["items"])
	}
	if items[0]["symbol"] != "usINX" || items[0]["market"] != "US" {
		t.Fatalf("first=%#v", items[0])
	}
}

func TestLiveQuotesTencentShape(t *testing.T) {
	svc := &Service{Fetcher: stubFetcher{
		"usAAPL":  {Name: "苹果", Last: f64(227.52), PrevClose: f64(226.01), ChangePct: f64(0.67), QuoteTime: "10:00"},
		"hk00700": {Name: "腾讯", Last: f64(400), PrevClose: f64(390), ChangePct: f64(2.56)},
	}}
	out := svc.LiveQuotes(context.Background(), []Pair{{"AAPL", "US"}, {"00700", "HK"}})
	if out["source"] != "tencent" {
		t.Fatalf("source=%v", out["source"])
	}
	items, _ := out["items"].([]map[string]interface{})
	if len(items) != 2 {
		t.Fatalf("items=%d", len(items))
	}
	if items[0]["symbol"] != "AAPL" || items[0]["source"] != "tencent" {
		t.Fatalf("%#v", items[0])
	}
	if items[1]["symbol"] != "00700" || items[1]["market"] != "HK" {
		t.Fatalf("%#v", items[1])
	}
}

func TestLiveQuotesEmpty(t *testing.T) {
	svc := &Service{Fetcher: stubFetcher{}}
	out := svc.LiveQuotes(context.Background(), nil)
	if out["source"] != "empty" {
		t.Fatalf("%#v", out)
	}
}

func TestLiveQuotesSSECompositeDoesNotCollideWithPingAnBank(t *testing.T) {
	svc := &Service{Fetcher: stubFetcher{
		"sh000001": {Name: "上证指数", Last: f64(3300.5), PrevClose: f64(3280.0), ChangePct: f64(0.63)},
		"sz000001": {Name: "平安银行", Last: f64(11.2), PrevClose: f64(11.1), ChangePct: f64(0.90)},
	}}
	out := svc.LiveQuotes(context.Background(), ParseSymbolsQuery("000001.SH,000001.SZ"))
	items, _ := out["items"].([]map[string]interface{})
	if len(items) != 2 {
		t.Fatalf("expected 2 distinct CN quotes, got %#v", items)
	}
	if items[0]["symbol"] != "000001.SH" || items[0]["last"] != 3300.5 {
		t.Fatalf("000001.SH must map to sh000001 SSE Composite, got %#v", items[0])
	}
	if items[1]["symbol"] != "000001.SZ" || items[1]["last"] != 11.2 {
		t.Fatalf("000001.SZ must map to sz000001 Ping An Bank, got %#v", items[1])
	}
}

type memJSONCache struct {
	mu      sync.Mutex
	entries map[string]struct {
		val map[string]interface{}
		ttl int
	}
}

func newMemJSONCache() *memJSONCache {
	return &memJSONCache{entries: map[string]struct {
		val map[string]interface{}
		ttl int
	}{}}
}

func (m *memJSONCache) GetJSON(_ context.Context, key string) (map[string]interface{}, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok {
		return nil, errors.New("miss")
	}
	return cloneMap(e.val), nil
}

func (m *memJSONCache) SetJSON(_ context.Context, key string, value interface{}, ttlSeconds int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	mp, _ := value.(map[string]interface{})
	m.entries[key] = struct {
		val map[string]interface{}
		ttl int
	}{val: cloneMap(mp), ttl: ttlSeconds}
	return nil
}

type countingFetcher struct {
	calls int32
	delay time.Duration
	resp  map[string]tencent.Quote
}

func (c *countingFetcher) FetchBatch(_ context.Context, _ []string) (map[string]tencent.Quote, error) {
	atomic.AddInt32(&c.calls, 1)
	if c.delay > 0 {
		time.Sleep(c.delay)
	}
	return c.resp, nil
}

func TestLiveCacheHashOrderIndependent(t *testing.T) {
	h1 := liveCacheHash([]Pair{{Symbol: "AAPL", Market: "US"}, {Symbol: "TSLA", Market: "US"}, {Symbol: "00700", Market: "HK"}})
	h2 := liveCacheHash([]Pair{{Symbol: "00700", Market: "HK"}, {Symbol: "TSLA", Market: "US"}, {Symbol: "AAPL", Market: "US"}})
	if h1 != h2 {
		t.Fatalf("expected identical hash regardless of input order: %s vs %s", h1, h2)
	}
}

func TestLiveQuotesNegativeCacheAndSingleflight(t *testing.T) {
	mc := newMemJSONCache()
	cf := &countingFetcher{delay: 25 * time.Millisecond, resp: map[string]tencent.Quote{}}
	svc := &Service{CacheStore: mc, Fetcher: cf}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = svc.LiveQuotes(context.Background(), []Pair{{Symbol: "UNKNOWN", Market: "US"}})
		}()
	}
	wg.Wait()
	if calls := atomic.LoadInt32(&cf.calls); calls != 1 {
		t.Fatalf("expected 1 upstream fetch under singleflight, got %d", calls)
	}

	// Second call must hit 3s negative cache and avoid upstream completely.
	res := svc.LiveQuotes(context.Background(), []Pair{{Symbol: "UNKNOWN", Market: "US"}})
	if res["cached"] != true {
		t.Fatalf("expected cached=true from negative cache, got %#v", res)
	}
	if calls := atomic.LoadInt32(&cf.calls); calls != 1 {
		t.Fatalf("expected negative cache hit without second fetch, got %d", calls)
	}
	mc.mu.Lock()
	for _, e := range mc.entries {
		if e.ttl != LiveEmptyTTLSeconds {
			t.Fatalf("expected negative cache ttl=%d, got %d", LiveEmptyTTLSeconds, e.ttl)
		}
	}
	mc.mu.Unlock()
}

func TestRound2NegativeNumbers(t *testing.T) {
	if got := round2(-0.336); got != -0.34 {
		t.Fatalf("round2(-0.336) = %v, want -0.34", got)
	}
	if got := round2(-1.256); got != -1.26 {
		t.Fatalf("round2(-1.256) = %v, want -1.26", got)
	}
	if got := round2(-1.254); got != -1.25 {
		t.Fatalf("round2(-1.254) = %v, want -1.25", got)
	}
	if got := round2(2.345); got != 2.35 {
		t.Fatalf("round2(2.345) = %v, want 2.35", got)
	}
}
