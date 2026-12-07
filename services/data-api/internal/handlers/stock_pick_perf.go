package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
)

// StockPickPerformance 只读：所选日期选股单 + 推荐后至今涨跌/超额 + 最近 N 日表现。
func (s *Server) StockPickPerformance(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	pid, _ := strconv.ParseInt(q.Get("pickId"), 10, 64)
	data, err := s.DB.StockPickPerformance(r.Context(), q.Get("market"), q.Get("tradeDate"), pid, intQuery(q.Get("history"), 10))
	if err != nil {
		response.Error(w, "选股表现查询失败")
		return
	}
	Success(w, data)
}

// StockPickRanking 只读：区间内推荐标的按推荐后收益排名（默认按标的合并重复推荐）。
func (s *Server) StockPickRanking(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	raw := q.Get("firstOnly")
	if strings.TrimSpace(raw) == "" {
		raw = q.Get("merge")
	}
	data, err := s.DB.StockPickRanking(r.Context(), q.Get("market"), rankDays(q.Get("days")), rankMergeParam(raw))
	if err != nil {
		response.Error(w, "推荐排行查询失败")
		return
	}
	Success(w, data)
}

func rankMergeParam(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	return s != "0" && s != "false"
}

func rankDays(v string) int {
	if v == "" {
		return 30
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
