package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/cache"
)

type fakeBoardStore struct {
	mu    sync.RWMutex
	data  map[string]map[string]interface{}
	delay time.Duration
	calls int32
	keys  []string
}

func (f *fakeBoardStore) GetJSON(_ context.Context, key string) (map[string]interface{}, error) {
	atomic.AddInt32(&f.calls, 1)
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	f.mu.Lock()
	f.keys = append(f.keys, key)
	v, ok := f.data[key]
	f.mu.Unlock()
	if !ok {
		return nil, errors.New("miss")
	}
	return v, nil
}

func TestBoardQuotesPrefersShardedMarketKeyAndFallsBack(t *testing.T) {
	store := &fakeBoardStore{
		data: map[string]map[string]interface{}{
			cache.BoardQuotesKeyPrefix + "US": {
				"quotes": []interface{}{
					map[string]interface{}{"symbol": "AAPL", "market": "US", "category": "tech", "price": 200.0},
				},
				"source": "sharded-us",
			},
			cache.BoardQuotesKey: {
				"quotes": []interface{}{
					map[string]interface{}{"symbol": "00700", "market": "HK", "category": "tech", "price": 400.0},
				},
				"source": "legacy-full",
			},
		},
	}
	srv := &Server{BoardStore: store}

	// US should hit sharded key without reading legacy 8MB key.
	rec := httptest.NewRecorder()
	srv.BoardQuotes(rec, httptest.NewRequest(http.MethodGet, "/market/board/quotes?market=US", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	var body struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Data["source"] != "sharded-us" {
		t.Fatalf("expected sharded-us, got %v", body.Data["source"])
	}

	// HK shard missing -> should fall back to legacy key transparently.
	rec2 := httptest.NewRecorder()
	srv.BoardQuotes(rec2, httptest.NewRequest(http.MethodGet, "/market/board/quotes?market=HK", nil))
	var body2 struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body2.Data["source"] != "legacy-full" {
		t.Fatalf("expected legacy-full fallback, got %v", body2.Data["source"])
	}
}

func TestBoardQuotesParamAllowlistAndBoundedCache(t *testing.T) {
	store := &fakeBoardStore{
		data: map[string]map[string]interface{}{
			cache.BoardQuotesKeyPrefix + "US": {
				"quotes": []interface{}{
					map[string]interface{}{"symbol": "AAPL", "market": "US", "category": "tech", "price": 200.0},
				},
			},
		},
	}
	srv := &Server{BoardStore: store}

	// Invalid market & lite should NOT pollute in-memory boardCache.
	for i := 0; i < 10; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/market/board/quotes?market=INVALID_%d&lite=9", i), nil)
		srv.BoardQuotes(rec, req)
	}
	if got := srv.boardCache().len(); got != 0 {
		t.Fatalf("expected 0 cached entries for invalid params, got %d", got)
	}

	// Valid params with > maxBoardCacheEntries distinct categories must stay capped at maxBoardCacheEntries.
	for i := 0; i < maxBoardCacheEntries+20; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/market/board/quotes?market=US&category=cat_%d&lite=1", i), nil)
		srv.BoardQuotes(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d", rec.Code)
		}
	}
	if got := srv.boardCache().len(); got > maxBoardCacheEntries {
		t.Fatalf("cache size %d exceeded cap %d", got, maxBoardCacheEntries)
	}
}

func TestBoardQuotesSingleflightPreventsStampede(t *testing.T) {
	store := &fakeBoardStore{
		delay: 30 * time.Millisecond,
		data: map[string]map[string]interface{}{
			cache.BoardQuotesKeyPrefix + "US": {
				"quotes": []interface{}{
					map[string]interface{}{"symbol": "AAPL", "market": "US", "price": 200.0},
				},
			},
		},
	}
	srv := &Server{BoardStore: store}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			srv.BoardQuotes(rec, httptest.NewRequest(http.MethodGet, "/market/board/quotes?market=US&lite=1", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("unexpected status %d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if calls := atomic.LoadInt32(&store.calls); calls != 1 {
		t.Fatalf("expected singleflight to coalesce 16 concurrent misses into 1 Redis read, got %d", calls)
	}
}

func TestBoardAllMarketsRequiresCompleteShardsBeforeMerge(t *testing.T) {
	store := &fakeBoardStore{
		data: map[string]map[string]interface{}{
			cache.BoardQuotesKeyPrefix + "US": {
				"quotes": []interface{}{map[string]interface{}{"symbol": "AAPL", "market": "US", "price": 200.0}},
				"source": "partial-us",
			},
			// HK & CN missing -> must fall back to legacy unified key instead of returning US-only
			cache.BoardQuotesKey: {
				"quotes": []interface{}{
					map[string]interface{}{"symbol": "AAPL", "market": "US", "price": 200.0},
					map[string]interface{}{"symbol": "00700", "market": "HK", "price": 400.0},
				},
				"source": "legacy-complete",
			},
		},
	}
	srv := &Server{BoardStore: store}
	rec := httptest.NewRecorder()
	srv.BoardQuotes(rec, httptest.NewRequest(http.MethodGet, "/market/board/quotes", nil))
	var body struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Data["source"] != "legacy-complete" {
		t.Fatalf("expected fallback to legacy-complete when shards are incomplete, got %v", body.Data["source"])
	}
}

func TestBoardQuotesExcludeWarrantsAndPagination(t *testing.T) {
	store := &fakeBoardStore{
		data: map[string]map[string]interface{}{
			cache.BoardQuotesKeyPrefix + "US": {
				"quotes": []interface{}{
					map[string]interface{}{"symbol": "AAPL", "market": "US", "name": "Apple Inc", "price": 220.5},
					map[string]interface{}{"symbol": "BNCWW", "market": "US", "name": "BNC Warrant", "price": 0.02},
					map[string]interface{}{"symbol": "GGROW", "market": "US", "name": "GGRO Tech", "price": 0.15},
					map[string]interface{}{"symbol": "MSFT", "market": "US", "name": "Microsoft", "price": 430.0},
					map[string]interface{}{"symbol": "NVDA", "market": "US", "name": "NVIDIA", "price": 140.0},
				},
				"source": "sharded-us",
			},
		},
	}
	srv := &Server{BoardStore: store}

	// excludeWarrants=1 filters low-price US warrants without polluting base cache.
	rec := httptest.NewRecorder()
	srv.BoardQuotes(rec, httptest.NewRequest(http.MethodGet, "/market/board/quotes?market=US&lite=1&excludeWarrants=1", nil))
	var body struct {
		Data struct {
			Count int                      `json:"count"`
			Rows  []map[string]interface{} `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(body.Data.Rows) != 3 || body.Data.Count != 3 {
		t.Fatalf("expected 3 non-warrant rows, got count=%d len=%d rows=%v", body.Data.Count, len(body.Data.Rows), body.Data.Rows)
	}

	// Pagination slices cached payload without mutating it.
	rec2 := httptest.NewRecorder()
	srv.BoardQuotes(rec2, httptest.NewRequest(http.MethodGet, "/market/board/quotes?market=US&lite=1&excludeWarrants=1&pageNum=2&pageSize=2", nil))
	var paged struct {
		Data struct {
			Total    int                      `json:"total"`
			PageNum  int                      `json:"pageNum"`
			PageSize int                      `json:"pageSize"`
			Rows     []map[string]interface{} `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &paged); err != nil {
		t.Fatalf("unmarshal paged: %v", err)
	}
	if paged.Data.Total != 3 || paged.Data.PageNum != 2 || paged.Data.PageSize != 2 || len(paged.Data.Rows) != 1 {
		t.Fatalf("unexpected paged result: %+v", paged.Data)
	}

	// Unfiltered request still sees all 5 rows.
	rec3 := httptest.NewRecorder()
	srv.BoardQuotes(rec3, httptest.NewRequest(http.MethodGet, "/market/board/quotes?market=US&lite=1", nil))
	var full struct {
		Data struct {
			Rows []map[string]interface{} `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &full); err != nil {
		t.Fatalf("unmarshal full: %v", err)
	}
	if len(full.Data.Rows) != 5 {
		t.Fatalf("expected 5 rows without excludeWarrants, got %d", len(full.Data.Rows))
	}
}
