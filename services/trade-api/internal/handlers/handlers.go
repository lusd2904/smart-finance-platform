package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/autoscan"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/platform"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/repo"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/response"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/service"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

type Server struct {
	Trade    *service.Trade
	Quotes   *service.Quotes
	Platform *platform.Service
	AutoScan *autoscan.StrategyEvaluator
	AutoKeys autoscan.Keys
}

func (s *Server) Health(w http.ResponseWriter, _ *http.Request) {
	response.Success(w, map[string]string{"status": "ok", "service": "trade-api"})
}

func userID(r *http.Request) int {
	u := auth.UserFrom(r.Context())
	if u == nil {
		return 0
	}
	return int(u.UserID)
}

func writeTradeErr(w http.ResponseWriter, err error) {
	var br *tradeexec.BrokerRejectError
	if errors.As(err, &br) {
		response.Fail(w, br.Code, br.Message)
		return
	}
	response.Error(w, publicErrMsg(err))
}

// writeSafeErr 返回给前端的错误信息统一走共享 httpx.PublicErrorMsg（S13a）。
func writeSafeErr(w http.ResponseWriter, err error) {
	response.Error(w, publicErrMsg(err))
}

func publicErrMsg(err error) string {
	return httpx.PublicErrorMsg("trade-api", err)
}

func (s *Server) Account(w http.ResponseWriter, r *http.Request) {
	data, err := s.Trade.Account(r.Context(), userID(r))
	if err != nil {
		writeTradeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) Positions(w http.ResponseWriter, r *http.Request) {
	data, err := s.Trade.Positions(r.Context(), userID(r))
	if err != nil {
		writeTradeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) PositionExitStates(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	if uid <= 0 {
		response.Error(w, "无法识别当前用户")
		return
	}
	items, err := s.Trade.PositionExitStates(r.Context(), uid)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	if items == nil {
		items = []repo.PositionExitState{}
	}
	response.Success(w, map[string]interface{}{"items": items})
}

func (s *Server) Orders(w http.ResponseWriter, r *http.Request) {
	data, err := s.Trade.Orders(r.Context(), userID(r), r.URL.Query().Get("scope"))
	if err != nil {
		writeTradeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) OrderDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/trade/order/")
	data, err := s.Trade.OrderDetail(r.Context(), userID(r), id)
	if err != nil {
		writeTradeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) SubmitOrder(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	// FIX 2026-11-22 (T9): 数量 / 价格解析失败或非有限正数时直接拒绝，不再吞掉错误按 0 继续。
	qty, qerr := strconv.ParseFloat(strings.TrimSpace(str(body["quantity"])), 64)
	if qerr != nil || math.IsNaN(qty) || math.IsInf(qty, 0) || qty <= 0 {
		response.Error(w, "委托数量无效")
		return
	}
	priceRaw := body["price"]
	hasPrice := priceRaw != nil && strings.TrimSpace(str(priceRaw)) != ""
	price := 0.0
	if hasPrice {
		p, perr := strconv.ParseFloat(strings.TrimSpace(str(priceRaw)), 64)
		if perr != nil || math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
			response.Error(w, "委托价格无效")
			return
		}
		price = p
	}
	clientOrderID := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if clientOrderID == "" {
		clientOrderID = strings.TrimSpace(strOr(body["clientOrderId"], strOr(body["client_order_id"], str(body["idempotencyKey"]))))
	}
	if len(clientOrderID) > 64 {
		response.Error(w, "幂等键长度不能超过64个字符")
		return
	}
	symbol := strings.TrimSpace(str(body["symbol"]))
	rawMarket := strings.TrimSpace(str(body["market"]))
	if conflict := tradeexec.ValidateSymbolMarketConflict(symbol, rawMarket); conflict != "" {
		response.Error(w, conflict)
		return
	}
	market := rawMarket
	if market == "" {
		_, market = tradeexec.ParseSymbolMarket(symbol, "US")
	}
	side := str(body["side"])
	orderType := strOr(body["orderType"], "LO")
	if vmsg := tradeexec.ValidateOrderInputWithMarket(symbol, market, side, qty, orderType, price, hasPrice); vmsg != "" {
		response.Error(w, vmsg)
		return
	}
	data, err := s.Trade.SubmitManualOrder(r.Context(), userID(r), service.SubmitInput{
		Symbol:        symbol,
		Side:          side,
		Quantity:      qty,
		OrderType:     orderType,
		Price:         price,
		HasPrice:      hasPrice,
		Market:        market,
		ClientOrderID: clientOrderID,
	})
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) CancelOrder(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/trade/order/")
	id := strings.TrimSuffix(path, "/cancel")
	data, err := s.Trade.CancelOrder(r.Context(), userID(r), id)
	if err != nil {
		writeTradeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) QuoteRealtime(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("symbols")
	parts := make([]string, 0)
	for _, p := range strings.Split(raw, ",") {
		if t := strings.TrimSpace(p); t != "" {
			parts = append(parts, t)
		}
	}
	data, err := s.Trade.RealtimeQuotes(r.Context(), userID(r), parts, r.URL.Query().Get("market"))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) GetHalt(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	gh, gerr := s.Trade.ReadGlobalHalt(r.Context())
	h := s.Trade.ReadHalt(r.Context(), uid)
	scope := "user"
	if gerr != nil || gh.Halted || !h.Halted {
		scope = "global"
	}
	response.Success(w, map[string]interface{}{
		"halted":       h.Halted,
		"reason":       h.Reason,
		"by":           h.By,
		"at":           h.At,
		"scope":        scope,
		"globalHalted": gh.Halted,
	})
}

func (s *Server) PutHalt(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	halted := false
	if v, ok := body["halted"]; ok {
		halted = truthy(v)
	} else if v, ok := body["halt"]; ok {
		halted = truthy(v)
	}
	u := auth.UserFrom(r.Context())
	isGlobalPerm := u != nil && u.HasPerm("trade:halt:global")
	scope := strings.ToLower(strings.TrimSpace(str(body["scope"])))
	wantGlobal := isGlobalPerm
	if scope == "global" || (body["global"] != nil && truthy(body["global"])) {
		if !isGlobalPerm {
			response.Forbidden(w, "仅管理员或具备全局停机权限的用户可操作全局停机")
			return
		}
		wantGlobal = true
	} else if scope == "user" || (body["global"] != nil && !truthy(body["global"])) {
		wantGlobal = false
	} else if !halted {
		// FIX 2026-11-22 (T12): 解除停机且未显式指定 scope=global 时只作用于本账户，
		// 避免管理员误操作把全局停机一并解除（停机方向仍保持向后兼容：管理员默认全局）。
		wantGlobal = false
	}
	h, werr := s.Trade.WriteHalt(r.Context(), halted, str(body["reason"]), userID(r), wantGlobal)
	if werr != nil {
		writeSafeErr(w, fmt.Errorf("写入停机状态失败: %w", werr))
		return
	}
	actualScope := "user"
	if wantGlobal {
		actualScope = "global"
	}
	response.Success(w, map[string]interface{}{
		"halted": h.Halted,
		"reason": h.Reason,
		"by":     h.By,
		"at":     h.At,
		"scope":  actualScope,
	})
}

func (s *Server) AutoStatus(w http.ResponseWriter, r *http.Request) {
	data, err := s.Trade.AutoStatus(r.Context(), userID(r))
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) AutoSettings(w http.ResponseWriter, r *http.Request) {
	body, err := readJSON(r)
	if err != nil {
		response.Error(w, "请求体无效")
		return
	}
	enabled := truthy(body["autoTradeEnabled"])
	ratio := 0.20
	if rawRatio := strings.TrimSpace(strOr(body["dailyBuyRatio"], str(body["buyRatio"]))); rawRatio != "" {
		v, perr := strconv.ParseFloat(rawRatio, 64)
		if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1 {
			response.Fail(w, http.StatusBadRequest, "dailyBuyRatio 无效，需在 (0, 1] 之间")
			return
		}
		ratio = v
	}
	pct := 0.10
	if rawPct := strings.TrimSpace(str(body["maxSymbolPositionPct"])); rawPct != "" {
		v, perr := strconv.ParseFloat(rawPct, 64)
		if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1 {
			response.Fail(w, http.StatusBadRequest, "maxSymbolPositionPct 无效，需在 (0, 1] 之间")
			return
		}
		pct = v
	}
	data, err := s.Trade.SaveAutoSettings(r.Context(), userID(r), enabled, ratio, pct)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func (s *Server) QuoteDepth(w http.ResponseWriter, r *http.Request) {
	data := s.Quotes.QuoteDepth(r.Context(), userID(r), r.URL.Query().Get("symbol"), r.URL.Query().Get("market"))
	response.Success(w, data)
}

func (s *Server) QuoteTrades(w http.ResponseWriter, r *http.Request) {
	count, _ := strconv.Atoi(r.URL.Query().Get("count"))
	data := s.Quotes.QuoteTrades(r.Context(), userID(r), r.URL.Query().Get("symbol"), r.URL.Query().Get("market"), count)
	response.Success(w, data)
}

func (s *Server) QuoteSnapshot(w http.ResponseWriter, r *http.Request) {
	data := s.Quotes.QuoteSnapshot(r.Context(), userID(r), r.URL.Query().Get("symbol"), r.URL.Query().Get("market"))
	response.Success(w, data)
}

func (s *Server) QuoteKline(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	data, err := s.Quotes.QuoteKline(r.Context(), userID(r), r.URL.Query().Get("symbol"), r.URL.Query().Get("market"), r.URL.Query().Get("period"), limit)
	if err != nil {
		writeSafeErr(w, err)
		return
	}
	response.Success(w, data)
}

func readJSON(r *http.Request) (map[string]interface{}, error) {
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return map[string]interface{}{}, nil
	}
	var out map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func str(v interface{}) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func strOr(v interface{}, fallback string) string {
	s := strings.TrimSpace(str(v))
	if s == "" {
		return fallback
	}
	return s
}

func truthy(v interface{}) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "yes", "on":
			return true
		}
	case float64:
		return x != 0
	}
	return false
}
