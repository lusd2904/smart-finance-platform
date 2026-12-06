package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
)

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
	page, err := s.DB.ResearchList(r.Context(), rq)
	if err != nil {
		response.Error(w, "研究列表查询失败")
		return
	}
	batch, _ := s.DB.ResearchBatchInfo(r.Context(), bid, false)
	SuccessPageExtra(w, page, map[string]interface{}{"batch": batch})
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
	data, err := s.DB.ResearchSectors(r.Context(), bid)
	if err != nil {
		response.Error(w, "行业统计查询失败")
		return
	}
	batch, _ := s.DB.ResearchBatchInfo(r.Context(), bid, r.URL.Query().Get("withOverview") == "1")
	data["batch"] = batch
	Success(w, data)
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
