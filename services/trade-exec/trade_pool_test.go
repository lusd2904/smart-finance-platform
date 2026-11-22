package tradeexec

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type fakeLotBroker struct {
	SDKBroker
	lot int
}

func (f *fakeLotBroker) LotSize(_ context.Context, _ Creds, _ string, market string) int {
	if market == "HK" && f.lot > 0 {
		return f.lot
	}
	return LotForMarket(market)
}

func TestTradePoolReuseRotateAndIdleEvict(t *testing.T) {
	var created, closed atomic.Int32
	now := time.Unix(1700000000, 0)
	pool := newTradePool(func(creds Creds) (*tradeSession, error) {
		created.Add(1)
		return &tradeSession{
			closeFn: func() error {
				closed.Add(1)
				return nil
			},
		}, nil
	})
	pool.now = func() time.Time { return now }
	pool.idleTTL = 10 * time.Minute

	c1 := Creds{UserID: 7, AppKey: "ak1", AppSecret: "as1", AccessToken: "tok1", Region: "cn"}
	s1, err := pool.acquire(c1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := pool.acquire(c1)
	if err != nil {
		t.Fatal(err)
	}
	if s1 != s2 || created.Load() != 1 {
		t.Fatalf("expected pooled reuse (created=%d)", created.Load())
	}

	// Rotating token for the same UserID evicts the stale session.
	c1Rotated := Creds{UserID: 7, AppKey: "ak1", AppSecret: "as1", AccessToken: "tok2", Region: "cn"}
	if _, err := pool.acquire(c1Rotated); err != nil {
		t.Fatal(err)
	}
	if created.Load() != 2 {
		t.Fatalf("expected new session on rotation, created=%d", created.Load())
	}

	// Advancing time beyond idleTTL evicts other idle users' sessions when another user acquires.
	now = now.Add(11 * time.Minute)
	c2 := Creds{UserID: 8, AppKey: "ak2", AppSecret: "as2", AccessToken: "tok3", Region: "cn"}
	if _, err := pool.acquire(c2); err != nil {
		t.Fatal(err)
	}
	pool.CloseAll()

	// Allow async eviction goroutines a moment to invoke closeFn.
	deadline := time.Now().Add(time.Second)
	for closed.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if closed.Load() != 3 {
		t.Fatalf("expected all 3 created sessions closed, got closed=%d", closed.Load())
	}
}

func TestLotCacheAndBuyQuantityWithLot(t *testing.T) {
	fx := NewFxRates() // USDHKD = 7.8
	// Budget $2000 = 15600 HKD at 30 HKD/share -> 520 raw shares.
	// With BYD-like lotSize=500, must floor to 500 rather than 500-by-100 coincidence (at 20 HKD -> 780 raw -> 500 vs 700).
	qty500 := BuyQuantityWithLot(2000, 20, "HK", 500, fx)
	if qty500 != 500 {
		t.Fatalf("expected lot=500 qty 500, got %d", qty500)
	}
	qty400 := BuyQuantityWithLot(2000, 20, "HK", 400, fx)
	if qty400 != 400 {
		t.Fatalf("expected lot=400 qty 400, got %d", qty400)
	}
	// Budget insufficient for 1 board lot of 500 shares -> returns 0.
	if qty := BuyQuantityWithLot(1000, 20, "HK", 500, fx); qty != 0 {
		t.Fatalf("expected 0 when below one 500-share lot, got %d", qty)
	}

	// LotCache store & expiry.
	c := &lotCache{entries: make(map[string]lotCacheEntry), now: time.Now}
	c.set("1211.HK", 500)
	if lot, ok := c.get("1211.HK"); !ok || lot != 500 {
		t.Fatalf("lot cache get = (%d, %v), want (500, true)", lot, ok)
	}

	b := &fakeLotBroker{lot: 500}
	if lot := ResolveLotSize(context.Background(), b, Creds{}, "1211.HK", "HK"); lot != 500 {
		t.Fatalf("ResolveLotSize = %d, want 500", lot)
	}
	if lot := ResolveLotSize(context.Background(), nil, Creds{}, "AAPL", "US"); lot != 1 {
		t.Fatalf("ResolveLotSize fallback US = %d, want 1", lot)
	}
}

func TestDecimalMathPrecisionRegression(t *testing.T) {
	// 7800 / 78 exact integer division must not floor to 99 due to binary float drift.
	fx := NewFxRates() // USDHKD = 7.80
	if qty := BuyQuantityWithLot(1000, 78, "HK", 100, fx); qty != 100 {
		t.Fatalf("expected 100 shares on 1000*7.8/78, got %d", qty)
	}
	// Asymmetric classic IEEE-754 addition/multiplication edge case: 19.99 * 1.015.
	if p := CollarLimitPrice(19.99, "BUY", "US", 0.015); p != 20.29 {
		t.Fatalf("CollarLimitPrice(19.99) = %v, want 20.29", p)
	}
	if r := round2(-1.235); r != -1.24 {
		t.Fatalf("round2(-1.235) = %v, want -1.24", r)
	}
	if n := OrderNotional(0.1+0.2, 100); n != 30 {
		t.Fatalf("OrderNotional(0.3, 100) = %v, want 30", n)
	}
}
