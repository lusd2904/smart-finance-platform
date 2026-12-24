package handlers

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/response"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/timeutil"
	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

func (s *Server) FactorSchema(w http.ResponseWriter, r *http.Request) {
	Success(w, quantfactor.GetSchema())
}

func (s *Server) FactorSnapshots(w http.ResponseWriter, r *http.Request) {
	items, err := s.DB.ListFactorSnapshots(r.Context(), intQuery(r.URL.Query().Get("limit"), 80))
	if err != nil {
		response.Error(w, "因子快照查询失败")
		return
	}
	Success(w, items)
}

func csvSafeCell(v interface{}) string {
	if v == nil {
		return ""
	}
	s := fmt.Sprint(v)
	if s == "" || s == "<nil>" {
		return ""
	}
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if trimmed != "" {
		switch trimmed[0] {
		case '=', '+', '-', '@':
			return "'" + s
		}
	}
	if s[0] == '\t' || s[0] == '\r' {
		return "'" + s
	}
	return s
}

func (s *Server) FactorSnapshotsExport(w http.ResponseWriter, r *http.Request) {
	items, err := s.DB.ListFactorSnapshots(r.Context(), 200)
	if err != nil {
		response.Error(w, "因子快照导出失败")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="factor_snapshots_%s.csv"`, time.Now().Format("20060102_150405")))
	_, _ = w.Write([]byte("\ufeff"))
	writer := csv.NewWriter(w)
	_ = writer.Write([]string{"symbol", "market", "asOf", "total", "riskLevel", "trendDirection", "alpha101Count", "alpha158Count", "alphaCsCount", "createTime"})
	for _, it := range items {
		_ = writer.Write([]string{
			csvSafeCell(it["symbol"]), csvSafeCell(it["market"]), csvSafeCell(it["asOf"]),
			csvSafeCell(it["total"]), csvSafeCell(it["riskLevel"]), csvSafeCell(it["trendDirection"]),
			csvSafeCell(it["alpha101Count"]), csvSafeCell(it["alpha158Count"]), csvSafeCell(it["alphaCsCount"]),
			csvSafeCell(it["createTime"]),
		})
	}
	writer.Flush()
}

func (s *Server) FactorQC(w http.ResponseWriter, r *http.Request) {
	market := defaultStr(r.URL.Query().Get("market"), "US")
	data, err := s.DB.FactorQCReport(r.Context(), market)
	if err != nil {
		response.Error(w, "因子质检查询失败")
		return
	}
	SuccessMsg(w, fmt.Sprint(data["message"]), data)
}

func (s *Server) FactorQCHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	market := defaultStr(q.Get("market"), "US")
	horizon := intQuery(q.Get("horizon"), 5)
	limit := intQuery(q.Get("limit"), 12)
	data, err := s.DB.FactorQCHistory(r.Context(), market, horizon, limit, r.URL.Query().Get("factorKey"))
	if err != nil {
		if store.IsMySQLMissingTable(err) || store.IsMySQLUnknownColumn(err) {
			SuccessDegraded(w, map[string]interface{}{
				"market":   strings.ToUpper(strings.TrimSpace(market)),
				"horizon":  horizon,
				"dates":    []string{},
				"series":   []map[string]interface{}{},
				"degraded": true,
			})
			return
		}
		response.Error(w, "因子质检历史查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) QuantWatchlistList(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	q := r.URL.Query()
	page, err := s.DB.QuantWatchlistPage(r.Context(), userID, q.Get("symbol"), q.Get("market"), q.Get("enabled"),
		intQuery(q.Get("pageNum"), 1), intQuery(q.Get("pageSize"), 10))
	if err != nil {
		response.Error(w, "量化自选查询失败")
		return
	}
	SuccessPage(w, page)
}

func (s *Server) QuantWatchlistAdd(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	body, err := readJSONBody(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	if err := s.DB.AddQuantWatchlist(r.Context(), userID, jsonString(body["symbol"]), jsonString(body["market"]), jsonString(body["note"])); err != nil {
		response.Error(w, "新增量化自选失败")
		return
	}
	writeEnvelope(w, http.StatusOK, envelope{Code: 200, Msg: "新增成功", Success: true, Time: timeutil.NowBeijingRFC()})
}

func (s *Server) QuantWatchlistDelete(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	idsRaw := strings.TrimPrefix(r.URL.Path, "/quant/watchlist/")
	if err := s.DB.DeleteQuantWatchlist(r.Context(), userID, parseIDs(idsRaw)); err != nil {
		response.Error(w, "删除量化自选失败")
		return
	}
	writeEnvelope(w, http.StatusOK, envelope{Code: 200, Msg: "删除成功", Success: true, Time: timeutil.NowBeijingRFC()})
}

func (s *Server) StrategyHistory(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	q := r.URL.Query()
	page, err := s.DB.StrategyHistoryPage(r.Context(), userID, q.Get("strategyProfile"), q.Get("beginTime"), q.Get("endTime"),
		intQuery(q.Get("pageNum"), 1), intQuery(q.Get("pageSize"), 10))
	if err != nil {
		response.Error(w, "策略历史查询失败")
		return
	}
	SuccessPage(w, page)
}

func (s *Server) ScanRuns(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	data, err := s.DB.ScanRuns(r.Context(), userID, intQuery(r.URL.Query().Get("limit"), 20))
	if err != nil {
		response.Error(w, "扫描台账查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) ScanRunDetail(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	u := auth.UserFrom(r.Context())
	isAdmin := u != nil && u.HasPerm("*:*:*")
	cycleID := strings.TrimPrefix(r.URL.Path, "/quant/scan-runs/")
	cycleID = strings.Trim(cycleID, "/")
	data, err := s.DB.ScanRunDetail(r.Context(), userID, isAdmin, cycleID)
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	Success(w, data)
}

func (s *Server) SymbolLatestScan(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	symbol := pathParam(r.URL.Path, "/quant/symbols/", "/latest")
	market := defaultStr(r.URL.Query().Get("market"), "US")
	data, err := s.DB.SymbolLatestScan(r.Context(), userID, symbol, market)
	if err != nil {
		response.Error(w, "标的扫描查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) DailyList(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	data, err := s.DB.DailyListLatest(r.Context(), userID)
	if err != nil {
		response.Error(w, "次日清单查询失败")
		return
	}
	Success(w, data)
}

func (s *Server) ReadmodelOverview(w http.ResponseWriter, r *http.Request) {
	userID, err := requireUser(r.Context())
	if err != nil {
		response.Error(w, httpx.PublicErrorMsg("data-api", err))
		return
	}
	var snapshot map[string]interface{}
	if s.Cache != nil {
		snapshot, err = s.Cache.GetJSON(r.Context(), fmt.Sprintf("readmodel:scheduled:overview:user:%d", userID))
		if (err != nil || snapshot == nil) && userID <= 1 {
			snapshot, err = s.Cache.GetJSON(r.Context(), "readmodel:scheduled:overview")
		}
	}
	if err != nil || snapshot == nil {
		fallback := map[string]interface{}{
			"configured": false,
			"message":    "量化读模型暂不可用，长桥服务或密钥未配置",
			"asset": map[string]interface{}{
				"configured": false, "totalCash": nil, "netAssets": nil,
				"availableCash": nil, "currency": nil,
			},
			"position": map[string]interface{}{"count": 0, "positions": []interface{}{}},
		}
		if s.DB != nil {
			if scan, serr := s.DB.FactorSnapshotOverview(r.Context(), 80); serr == nil && scan != nil {
				fallback["factorScan"] = scan
				fallback["refreshTime"] = scan["asOf"]
				fallback["source"] = "db_snapshot"
			}
		}
		Success(w, fallback)
		return
	}
	if snapshot["factorScan"] == nil && s.DB != nil {
		if scan, serr := s.DB.FactorSnapshotOverview(r.Context(), 80); serr == nil && scan != nil {
			snapshot["factorScan"] = scan
			if snapshot["refreshTime"] == nil || snapshot["refreshTime"] == "" {
				snapshot["refreshTime"] = scan["asOf"]
			}
		}
	}
	Success(w, snapshot)
}
