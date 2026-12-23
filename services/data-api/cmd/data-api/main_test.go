package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/handlers"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/metrics"
)

type apiEnvelope struct {
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Success bool   `json:"success"`
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) apiEnvelope {
	t.Helper()
	var env apiEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response JSON %q: %v", rec.Body.String(), err)
	}
	return env
}

func TestRouteWatchlistSub_PermissionIsolation(t *testing.T) {
	handler := routeWatchlistSub(&handlers.Server{})

	// 1. 仅持有只读权限 market:watchlist:list 的用户尝试 DELETE 必须被拦截（返回 403）
	req := httptest.NewRequest(http.MethodDelete, "/market/watchlist/123", nil)
	req = req.WithContext(auth.WithUser(req.Context(), &auth.User{
		UserID:      101,
		Permissions: []string{"market:watchlist:list"},
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	env := decodeEnvelope(t, rec)
	if env.Code != 403 || env.Success {
		t.Fatalf("expected 403 forbidden for read-only user deleting watchlist, got %+v", env)
	}

	// 2. 仅持有删除权限 market:watchlist:remove 的用户尝试 GET 分析接口必须被拦截
	for _, path := range []string{
		"/market/watchlist/AAPL/analysis",
		"/market/watchlist/AAPL/backtest",
		"/market/watchlist/AAPL/correlation",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(auth.WithUser(req.Context(), &auth.User{
			UserID:      102,
			Permissions: []string{"market:watchlist:remove"},
		}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		env := decodeEnvelope(t, rec)
		if env.Code != 403 || env.Success {
			t.Fatalf("expected 403 forbidden for remove-only user hitting %s, got %+v", path, env)
		}
	}

	// 3. 未认证请求必须返回 401
	unauthReq := httptest.NewRequest(http.MethodDelete, "/market/watchlist/123", nil)
	unauthRec := httptest.NewRecorder()
	handler.ServeHTTP(unauthRec, unauthReq)
	unauthEnv := decodeEnvelope(t, unauthRec)
	if unauthEnv.Code != 401 || unauthEnv.Success {
		t.Fatalf("expected 401 unauthorized, got %+v", unauthEnv)
	}

	// 4. 不支持的路径返回 404
	notFoundReq := httptest.NewRequest(http.MethodPost, "/market/watchlist/unknown", nil)
	notFoundRec := httptest.NewRecorder()
	handler.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", notFoundRec.Code)
	}
}

func TestRouteSymbols_PermissionIsolation(t *testing.T) {
	handler := routeSymbols(&handlers.Server{})

	// 1. 仅持有只读行情/概览权限的用户禁止触发 POST /ai-analyze AI 研判
	for _, perms := range [][]string{
		{"market:symbol:overview"},
		{"market:kline:list"},
		{"market:symbol:content"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/market/symbols/AAPL/ai-analyze", nil)
		req = req.WithContext(auth.WithUser(req.Context(), &auth.User{
			UserID:      201,
			Permissions: perms,
		}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		env := decodeEnvelope(t, rec)
		if env.Code != 403 || env.Success {
			t.Fatalf("expected 403 for perms=%v calling POST ai-analyze, got %+v", perms, env)
		}
	}

	// 2. 仅持有 market:ai:analyze 但无 overview/kline 权限禁止访问 GET /overview 和 GET /content
	for _, path := range []string{
		"/market/symbols/AAPL/overview",
		"/market/symbols/AAPL/content",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(auth.WithUser(req.Context(), &auth.User{
			UserID:      202,
			Permissions: []string{"market:ai:analyze"},
		}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		env := decodeEnvelope(t, rec)
		if env.Code != 403 || env.Success {
			t.Fatalf("expected 403 for ai-only user calling GET %s, got %+v", path, env)
		}
	}
}

func TestRequireSubPerms_AllowedAndAdmin(t *testing.T) {
	// 精确权限放行
	req := httptest.NewRequest(http.MethodPost, "/market/symbols/AAPL/ai-analyze", nil)
	req = req.WithContext(auth.WithUser(req.Context(), &auth.User{
		UserID:      1,
		Permissions: []string{"market:ai:analyze"},
	}))
	rec := httptest.NewRecorder()
	if !requireSubPerms(rec, req, "market:ai:analyze") {
		t.Fatal("expected exact permission to pass")
	}

	// 管理员通配符放行
	adminReq := httptest.NewRequest(http.MethodDelete, "/market/watchlist/99", nil)
	adminReq = adminReq.WithContext(auth.WithUser(adminReq.Context(), &auth.User{
		UserID:      1,
		Permissions: []string{"*:*:*"},
	}))
	adminRec := httptest.NewRecorder()
	if !requireSubPerms(adminRec, adminReq, "market:watchlist:remove") {
		t.Fatal("expected admin wildcard permission to pass")
	}
}

func TestMetricsHandlerRequiresAuthorizationAndShutdownTimeout(t *testing.T) {
	if shutdownTimeout != 25*time.Second {
		t.Fatalf("shutdownTimeout=%v, want 25s", shutdownTimeout)
	}
	t.Setenv("METRICS_TOKEN", "secret-prom-token")
	reg := metrics.New("data-api")
	h := metricsHandler(reg)

	// Missing Authorization header -> 401
	recUnauth := httptest.NewRecorder()
	h(recUnauth, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recUnauth.Code)
	}

	// Wrong token -> 401
	reqBad := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong")
	recBad := httptest.NewRecorder()
	h(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", recBad.Code)
	}

	// Correct Bearer token -> 200
	reqOK := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	reqOK.Header.Set("Authorization", "Bearer secret-prom-token")
	recOK := httptest.NewRecorder()
	h(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", recOK.Code)
	}
}
