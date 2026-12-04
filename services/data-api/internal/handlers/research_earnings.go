package handlers

import (
	"net/http"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
)

func clampInt(val, minVal, maxVal int) int {
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

// GET /market/research/earnings-calendar?from=YYYY-MM-DD&to=&status=scheduled,released,analyzed,failed&symbols=&limit=
func (s *Server) ResearchEarningsCalendar(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := clampInt(intQuery(q.Get("limit"), 500), 1, 500)
	items, err := s.DB.ResearchEarningsCalendar(r.Context(), q.Get("from"), q.Get("to"), q.Get("status"), q.Get("symbols"), limit)
	if err != nil {
		response.Error(w, "财报日历查询失败")
		return
	}
	Success(w, map[string]interface{}{"items": items, "count": len(items)})
}

// GET /market/research/versions/{symbol}?content=1
func (s *Server) ResearchVersions(w http.ResponseWriter, r *http.Request) {
	symbol := strings.Trim(strings.TrimPrefix(r.URL.Path, "/market/research/versions/"), "/")
	if symbol == "" {
		response.Error(w, "缺少代码")
		return
	}
	items, err := s.DB.ResearchVersions(r.Context(), symbol, r.URL.Query().Get("content") == "1")
	if err != nil {
		response.Error(w, "版本历史查询失败")
		return
	}
	Success(w, map[string]interface{}{"items": items, "count": len(items)})
}

// GET /market/research/reanalysis-tasks?status=&symbol=&limit=
func (s *Server) ResearchReanalysisTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := clampInt(intQuery(q.Get("limit"), 100), 1, 200)
	items, err := s.DB.ResearchReanalysisTasks(r.Context(), q.Get("status"), q.Get("symbol"), limit)
	if err != nil {
		response.Error(w, "重分析任务查询失败")
		return
	}
	Success(w, map[string]interface{}{"items": items, "count": len(items)})
}
