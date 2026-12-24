package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/sf"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/timeutil"
)

const (
	researchCacheTTLSec = 300
	researchCacheTTL    = 5 * time.Minute
	researchCacheMax    = 256
)

type researchMemEntry struct {
	raw     json.RawMessage
	expires time.Time
}

var (
	researchCacheMu sync.RWMutex
	researchMem     = map[string]researchMemEntry{}
	researchSF      sf.Group[json.RawMessage]
)

func getResearchMem(key string) (json.RawMessage, bool) {
	now := time.Now()
	researchCacheMu.RLock()
	e, ok := researchMem[key]
	researchCacheMu.RUnlock()
	if !ok || !now.Before(e.expires) || len(e.raw) == 0 {
		return nil, false
	}
	return e.raw, true
}

func setResearchMem(key string, raw json.RawMessage) {
	now := time.Now()
	researchCacheMu.Lock()
	for k, v := range researchMem {
		if !now.Before(v.expires) {
			delete(researchMem, k)
		}
	}
	if len(researchMem) >= researchCacheMax {
		researchMem = make(map[string]researchMemEntry, 64)
	}
	researchMem[key] = researchMemEntry{raw: raw, expires: now.Add(researchCacheTTL)}
	researchCacheMu.Unlock()
}

func researchCacheHashKey(prefix string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return prefix + hex.EncodeToString(sum[:12])
}

func researchBatchFromQuery(s *Server, r *http.Request) (int64, error) {
	q := r.URL.Query()
	id, _ := strconv.ParseInt(q.Get("batchId"), 10, 64)
	return s.DB.ResolveResearchBatch(r.Context(), id, q.Get("indexCode"))
}

// GET /market/research/batches?indexCode=
func (s *Server) ResearchBatches(w http.ResponseWriter, r *http.Request) {
	items, err := s.DB.ResearchBatches(r.Context(), r.URL.Query().Get("indexCode"))
	if err != nil {
		response.Error(w, "研究批次查询失败")
		return
	}
	Success(w, map[string]interface{}{"items": items, "count": len(items)})
}

// GET /market/research/list?indexCode=&batchId=&sector=&rating=&keyword=&sortBy=&order=&pageNum=&pageSize=
func (s *Server) ResearchList(w http.ResponseWriter, r *http.Request) {
	bid, err := researchBatchFromQuery(s, r)
	if err != nil {
		response.Error(w, "研究批次查询失败")
		return
	}
	q := r.URL.Query()
	if bid == 0 {
		SuccessPageExtra(w, store.Page{Rows: []map[string]interface{}{}, PageNum: 1, PageSize: 20}, map[string]interface{}{"batch": nil})
		return
	}
	rq := store.ResearchQuery{
		BatchID: bid, Sector: q.Get("sector"), Rating: q.Get("rating"), Keyword: q.Get("keyword"),
		SortBy: q.Get("sortBy"), Order: q.Get("order"),
		PageNum: intQuery(q.Get("pageNum"), 1), PageSize: intQuery(q.Get("pageSize"), 20),
		EarningsFrom: q.Get("earningsFrom"), EarningsTo: q.Get("earningsTo"), Symbols: q.Get("symbols"),
		Member: q.Get("member"),
	}
	if v, e := strconv.ParseFloat(q.Get("minScore"), 64); e == nil {
		rq.MinScore = v
	}
	if v, e := strconv.ParseFloat(q.Get("minUpside"), 64); e == nil && q.Get("minUpside") != "" {
		rq.MinUpside, rq.HasMinUpside = v, true
	}

	// Only cache when DB is shared (real server) or Redis cache is configured.
	cacheKey := researchCacheHashKey(
		fmt.Sprintf("sfp:data:research:list:b%d:", bid),
		rq.Sector, rq.Rating, rq.Keyword, rq.SortBy, rq.Order,
		strconv.Itoa(rq.PageNum), strconv.Itoa(rq.PageSize),
		rq.EarningsFrom, rq.EarningsTo, rq.Symbols, rq.Member,
		strconv.FormatFloat(rq.MinScore, 'f', 4, 64),
		strconv.FormatBool(rq.HasMinUpside),
		strconv.FormatFloat(rq.MinUpside, 'f', 4, 64),
	)
	if s.Cache != nil {
		if raw, ok := getResearchMem(cacheKey); ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return
		}
		if cached, cerr := s.Cache.GetJSON(r.Context(), cacheKey); cerr == nil && cached != nil && cached["rows"] != nil {
			if raw, merr := json.Marshal(cached); merr == nil {
				setResearchMem(cacheKey, raw)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(raw)
				return
			}
		}
	}

	fetch := func(ctx context.Context) (store.Page, map[string]interface{}, error) {
		page, perr := s.DB.ResearchList(ctx, rq)
		if perr != nil {
			return store.Page{}, nil, perr
		}
		batch, _ := s.DB.ResearchBatchInfo(ctx, bid, false)
		return page, batch, nil
	}

	if s.Cache == nil {
		page, batch, ferr := fetch(r.Context())
		if ferr != nil {
			response.Error(w, "研究列表查询失败")
			return
		}
		SuccessPageExtra(w, page, map[string]interface{}{"batch": batch})
		return
	}

	raw, ferr, _ := researchSF.Do(cacheKey, func() (json.RawMessage, error) {
		if raw, ok := getResearchMem(cacheKey); ok {
			return raw, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		defer cancel()
		page, batch, err := fetch(fetchCtx)
		if err != nil {
			return nil, err
		}
		body := map[string]interface{}{
			"code": 200, "msg": "操作成功", "success": true, "time": timeutil.NowBeijingRFC(),
			"rows": page.Rows, "pageNum": page.PageNum, "pageSize": page.PageSize,
			"total": page.Total, "hasNext": page.HasNext,
			"batch": batch,
		}
		encoded, merr := json.Marshal(body)
		if merr != nil {
			return nil, merr
		}
		setResearchMem(cacheKey, encoded)
		_ = s.Cache.SetJSON(fetchCtx, cacheKey, body, researchCacheTTLSec)
		return json.RawMessage(encoded), nil
	})
	if ferr != nil {
		response.Error(w, "研究列表查询失败")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// GET /market/research/sectors?indexCode=&batchId=
func (s *Server) ResearchSectors(w http.ResponseWriter, r *http.Request) {
	bid, err := researchBatchFromQuery(s, r)
	if err != nil {
		response.Error(w, "研究批次查询失败")
		return
	}
	if bid == 0 {
		Success(w, map[string]interface{}{"sectors": []interface{}{}, "ratings": []interface{}{}, "total": 0, "batch": nil})
		return
	}
	withOverview := r.URL.Query().Get("withOverview") == "1"
	cacheKey := fmt.Sprintf("sfp:data:research:sectors:b%d:ov%t", bid, withOverview)

	if s.Cache != nil {
		if raw, ok := getResearchMem(cacheKey); ok {
			Success(w, raw)
			return
		}
		if cached, cerr := s.Cache.GetJSON(r.Context(), cacheKey); cerr == nil && cached != nil && cached["sectors"] != nil {
			if raw, merr := json.Marshal(cached); merr == nil {
				setResearchMem(cacheKey, raw)
				Success(w, json.RawMessage(raw))
				return
			}
		}
	}

	if s.Cache == nil {
		data, derr := s.DB.ResearchSectors(r.Context(), bid)
		if derr != nil {
			response.Error(w, "行业统计查询失败")
			return
		}
		batch, _ := s.DB.ResearchBatchInfo(r.Context(), bid, withOverview)
		data["batch"] = batch
		Success(w, data)
		return
	}

	raw, ferr, _ := researchSF.Do(cacheKey, func() (json.RawMessage, error) {
		if raw, ok := getResearchMem(cacheKey); ok {
			return raw, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
		defer cancel()
		data, derr := s.DB.ResearchSectors(fetchCtx, bid)
		if derr != nil {
			return nil, derr
		}
		batch, _ := s.DB.ResearchBatchInfo(fetchCtx, bid, withOverview)
		data["batch"] = batch
		encoded, merr := json.Marshal(data)
		if merr != nil {
			return nil, merr
		}
		setResearchMem(cacheKey, encoded)
		_ = s.Cache.SetJSON(fetchCtx, cacheKey, data, researchCacheTTLSec)
		return json.RawMessage(encoded), nil
	})
	if ferr != nil {
		response.Error(w, "行业统计查询失败")
		return
	}
	Success(w, raw)
}

// GET /market/research/detail/{symbol}?indexCode=&batchId=
func (s *Server) ResearchDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	symbol := strings.Trim(strings.TrimPrefix(r.URL.Path, "/market/research/detail/"), "/")
	if symbol == "" {
		response.Error(w, "缺少代码")
		return
	}
	bid, err := researchBatchFromQuery(s, r)
	if err != nil || bid == 0 {
		response.Error(w, "研究批次不存在")
		return
	}
	data, err := s.DB.ResearchDetail(r.Context(), bid, symbol)
	if err != nil {
		response.Error(w, "研究详情查询失败")
		return
	}
	if data == nil {
		response.Error(w, "该批次中没有此代码")
		return
	}
	Success(w, data)
}

// ResearchFinancials returns structured multi-period income/balance/cashflow & EPS surprise rows.
func (s *Server) ResearchFinancials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	symbol := strings.Trim(strings.TrimPrefix(r.URL.Path, "/market/research/financials/"), "/")
	if symbol == "" {
		response.Error(w, "缺少代码")
		return
	}
	market := strings.TrimSpace(r.URL.Query().Get("market"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.DB.ResearchFinancials(r.Context(), symbol, market, limit)
	if err != nil {
		response.Error(w, "结构化财报查询失败")
		return
	}
	Success(w, map[string]interface{}{
		"symbol": strings.ToUpper(symbol),
		"market": strings.ToUpper(market),
		"items":  items,
	})
}
