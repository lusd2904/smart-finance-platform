package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/cache"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/timeutil"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

const sectorCachePrefix = "market:flow:board:"

var emHeaders = map[string]string{
	"User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36",
	"Referer":    "https://data.eastmoney.com/",
	"Accept":     "application/json, text/plain, */*",
}

var (
	eastmoneyPush2Base = "https://push2.eastmoney.com"
	eastmoneyDelayBase = "https://push2delay.eastmoney.com"
)

var sectorFS = map[string]string{
	"industry": "m:90+t:2",
	"concept":  "m:90+t:3",
}

type boardCall struct {
	done  chan struct{}
	value map[string]interface{}
}

type boardGroup struct {
	mu    sync.Mutex
	calls map[string]*boardCall
}

func (g *boardGroup) do(key string, fn func() map[string]interface{}) map[string]interface{} {
	g.mu.Lock()
	if call := g.calls[key]; call != nil {
		g.mu.Unlock()
		<-call.done
		return call.value
	}
	if g.calls == nil {
		g.calls = make(map[string]*boardCall)
	}
	call := &boardCall{done: make(chan struct{})}
	g.calls[key] = call
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		close(call.done)
		g.mu.Unlock()
	}()
	call.value = fn()
	return call.value
}

type Service struct {
	Cache  *cache.Cache
	Client *http.Client
	group  boardGroup
}

func New(cacheClient *cache.Cache) *Service {
	return &Service{
		Cache:  cacheClient,
		Client: httpx.NewSafePublicHTTPClient(12 * time.Second),
	}
}

func (s *Service) GetBoard(ctx context.Context, sectorKind string, limit int) map[string]interface{} {
	kind := sectorKind
	if kind != "industry" && kind != "concept" {
		kind = "industry"
	}
	if limit < 5 {
		limit = 5
	}
	if limit > 30 {
		limit = 30
	}
	cacheKey := fmt.Sprintf("%s%s:%d", sectorCachePrefix, kind, limit)
	staleKey := fmt.Sprintf("%sstale:%s:%d", sectorCachePrefix, kind, limit)
	if s.Cache != nil {
		if cached, err := s.Cache.GetJSON(ctx, cacheKey); err == nil && cached != nil && cached["sectors"] != nil {
			return cached
		}
	}
	return s.group.do(cacheKey, func() map[string]interface{} {
		// Isolate shared singleflight work from caller cancellation to prevent cancel contagion.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
		defer cancel()
		if s.Cache != nil {
			if cached, err := s.Cache.GetJSON(fetchCtx, cacheKey); err == nil && cached != nil && cached["sectors"] != nil {
				return cached
			}
		}
		sectors := s.fetchSectors(fetchCtx, kind, limit)
		staleFallback := len(sectors) == 0
		if staleFallback && s.Cache != nil {
			if stale, err := s.Cache.GetJSON(fetchCtx, staleKey); err == nil && stale != nil && stale["sectors"] != nil {
				stale["stale"] = true
				return stale
			}
		}
		industry := []map[string]interface{}{}
		concept := []map[string]interface{}{}
		if kind == "concept" {
			concept = sectors
		} else {
			industry = sectors
		}
		beijingNow := timeutil.NowBeijing()
		payload := map[string]interface{}{
			"asOf": beijingNow.Format("2006-01-02 15:04:05"), "tradeDate": beijingNow.Format("2006-01-02"),
			"sectorKind": kind, "sectors": sectors, "industry": industry, "concept": concept,
			"sources": map[string]string{"sectors": "eastmoney"}, "stale": staleFallback,
		}
		if s.Cache != nil {
			ttl := 90
			if len(sectors) == 0 {
				ttl = 5
			}
			_ = s.Cache.SetJSON(fetchCtx, cacheKey, payload, ttl)
			if len(sectors) > 0 {
				_ = s.Cache.SetJSON(fetchCtx, staleKey, payload, 3600)
			}
		}
		return payload
	})
}

func (s *Service) fetchSectors(ctx context.Context, kind string, limit int) []map[string]interface{} {
	fs, ok := sectorFS[kind]
	if !ok {
		fs = sectorFS["industry"]
	}
	items := s.fetchSectorsFrom(ctx, eastmoneyPush2Base, fs, limit)
	if len(items) == 0 {
		items = s.fetchSectorsFrom(ctx, eastmoneyDelayBase, fs, limit)
	}
	return items
}

func (s *Service) fetchSectorsFrom(ctx context.Context, base, fs string, limit int) []map[string]interface{} {
	url := fmt.Sprintf(
		"%s/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f62&fs=%s&fields=f12,f14,f2,f3,f62,f184,f204,f205",
		base, limit, fs)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil
	}
	for k, v := range emHeaders {
		req.Header.Set(k, v)
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil
	}
	var payload map[string]interface{}
	if json.Unmarshal(body, &payload) != nil {
		return nil
	}
	return parseSectorPayload(payload, limit)
}

func parseSectorPayload(payload map[string]interface{}, limit int) []map[string]interface{} {
	data, _ := payload["data"].(map[string]interface{})
	rows, _ := data["diff"].([]interface{})
	items := []map[string]interface{}{}
	for _, row := range rows {
		m, ok := row.(map[string]interface{})
		if !ok {
			continue
		}
		name := strings.TrimSpace(safeFlowStr(m["f14"]))
		if name == "" {
			continue
		}
		items = append(items, map[string]interface{}{
			"code":         safeFlowStr(m["f12"]),
			"name":         name,
			"last":         m["f2"],
			"changePct":    m["f3"],
			"netInflow":    m["f62"],
			"netInflowPct": m["f184"],
			"leaderName":   strings.ReplaceAll(safeFlowStr(m["f204"]), " ", ""),
			"leaderCode":   safeFlowStr(m["f205"]),
		})
		if len(items) >= limit {
			break
		}
	}
	return items
}

func safeFlowStr(v interface{}) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
