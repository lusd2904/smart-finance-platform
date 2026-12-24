package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/platform"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/service"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/redis/go-redis/v9"
)

func TestUnknownTradeRouteDoesNotProxy(t *testing.T) {
	tr := &TradeRouter{
		Native:   map[string]http.Handler{},
		Fallback: http.HandlerFunc(NotImplementedFallback),
	}
	req := httptest.NewRequest(http.MethodGet, "/trade/missing", nil)
	rec := httptest.NewRecorder()
	tr.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "route not implemented\n" {
		t.Fatalf("body %q", rec.Body.String())
	}
}

func newPipeRedis(t *testing.T) (*redis.Client, map[string]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	kv := map[string]string{}
	rdb := redis.NewClient(&redis.Options{
		Addr:     "mempipe:6379",
		Protocol: 2,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			cConn, sConn := net.Pipe()
			go func() {
				defer sConn.Close()
				r := bufio.NewReader(sConn)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					var args []string
					if strings.HasPrefix(line, "*") {
						n, _ := strconv.Atoi(line[1:])
						for i := 0; i < n; i++ {
							hdr, err := r.ReadString('\n')
							if err != nil {
								return
							}
							sz, _ := strconv.Atoi(strings.TrimPrefix(strings.TrimRight(hdr, "\r\n"), "$"))
							buf := make([]byte, sz+2)
							if _, err := io.ReadFull(r, buf); err != nil {
								return
							}
							args = append(args, string(buf[:sz]))
						}
					}
					if len(args) == 0 {
						continue
					}
					switch strings.ToUpper(args[0]) {
					case "HELLO":
						_, _ = sConn.Write([]byte("-ERR unknown command 'HELLO'\r\n"))
					case "PING":
						_, _ = sConn.Write([]byte("+PONG\r\n"))
					case "GET":
						mu.Lock()
						v, ok := kv[args[1]]
						mu.Unlock()
						if !ok {
							_, _ = sConn.Write([]byte("$-1\r\n"))
						} else {
							_, _ = fmt.Fprintf(sConn, "$%d\r\n%s\r\n", len(v), v)
						}
					case "SET":
						mu.Lock()
						kv[args[1]] = args[2]
						mu.Unlock()
						_, _ = sConn.Write([]byte("+OK\r\n"))
					default:
						_, _ = sConn.Write([]byte("+OK\r\n"))
					}
				}
			}()
			return cConn, nil
		},
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, kv, &mu
}

func TestPutHaltPermissionSeparation(t *testing.T) {
	rdb, kv, mu := newPipeRedis(t)
	srv := &Server{Trade: &service.Trade{Redis: rdb}}

	// 1. Normal user without trade:halt:global trying global halt -> 403 Forbidden
	req := httptest.NewRequest(http.MethodPut, "/trade/halt", strings.NewReader(`{"halted":true,"scope":"global"}`))
	req = req.WithContext(auth.WithUser(req.Context(), &auth.User{UserID: 10, Permissions: []string{"trade:aitrade:run"}}))
	rec := httptest.NewRecorder()
	srv.PutHalt(rec, req)
	var body map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if int(body["code"].(float64)) != 403 {
		t.Fatalf("expected 403 for non-admin global halt, got %+v", body)
	}

	// 2. Normal user without scope -> writes user-level key only
	req2 := httptest.NewRequest(http.MethodPut, "/trade/halt", strings.NewReader(`{"halted":true,"reason":"pause mine"}`))
	req2 = req2.WithContext(auth.WithUser(req2.Context(), &auth.User{UserID: 10, Permissions: []string{"trade:aitrade:run"}}))
	rec2 := httptest.NewRecorder()
	srv.PutHalt(rec2, req2)
	mu.Lock()
	_, hasGlobal := kv[tradeexec.HaltRedisKey]
	_, hasUser := kv[service.UserHaltRedisKey(10)]
	mu.Unlock()
	if hasGlobal || !hasUser {
		t.Fatalf("normal user must write user halt key only: hasGlobal=%v hasUser=%v", hasGlobal, hasUser)
	}

	// 3. Admin (*:*:*) without explicit scope -> writes global key (backward compatible)
	req3 := httptest.NewRequest(http.MethodPut, "/trade/halt", strings.NewReader(`{"halted":true,"reason":"emergency"}`))
	req3 = req3.WithContext(auth.WithUser(req3.Context(), &auth.User{UserID: 1, Permissions: []string{"*:*:*"}}))
	rec3 := httptest.NewRecorder()
	srv.PutHalt(rec3, req3)
	mu.Lock()
	_, hasGlobal = kv[tradeexec.HaltRedisKey]
	mu.Unlock()
	if !hasGlobal {
		t.Fatalf("admin call must write global halt key")
	}
}

func TestSubmitOrderHandlerRejectsSymbolMarketConflict(t *testing.T) {
	srv := &Server{Trade: &service.Trade{}}
	req := httptest.NewRequest(http.MethodPost, "/trade/order", strings.NewReader(`{"symbol":"00700.HK","market":"US","side":"BUY","quantity":100,"orderType":"LO","price":300}`))
	req = req.WithContext(auth.WithUser(req.Context(), &auth.User{UserID: 12}))
	rec := httptest.NewRecorder()
	srv.SubmitOrder(rec, req)
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if int(body["code"].(float64)) == 200 || !strings.Contains(fmt.Sprint(body["msg"]), "冲突") {
		t.Fatalf("expected symbol/market conflict rejected by SubmitOrder handler, got %+v", body)
	}

	// Omitting market with suffixed symbol (00700.HK) must NOT falsely conflict with default US.
	req2 := httptest.NewRequest(http.MethodPost, "/trade/order", strings.NewReader(`{"symbol":"00700.HK","side":"BUY","quantity":100,"orderType":"LO","price":300}`))
	req2 = req2.WithContext(auth.WithUser(req2.Context(), &auth.User{UserID: 12}))
	rec2 := httptest.NewRecorder()
	srv.SubmitOrder(rec2, req2)
	var body2 map[string]interface{}
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(body2["msg"]), "冲突") {
		t.Fatalf("suffixed symbol without explicit market must not be rejected as conflict: %+v", body2)
	}

	// Reject negative limit price, fractional quantity, and non-board-lot CN buy at handler boundary.
	for _, payload := range []string{
		`{"symbol":"AAPL","market":"US","side":"BUY","quantity":10,"orderType":"LO","price":-10.5}`,
		`{"symbol":"AAPL","market":"US","side":"BUY","quantity":1.5,"orderType":"LO","price":100}`,
		`{"symbol":"000700","market":"CN","side":"BUY","quantity":150,"orderType":"LO","price":10}`,
	} {
		r := httptest.NewRequest(http.MethodPost, "/trade/order", strings.NewReader(payload))
		r = r.WithContext(auth.WithUser(r.Context(), &auth.User{UserID: 12}))
		w := httptest.NewRecorder()
		srv.SubmitOrder(w, r)
		var resp map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if int(resp["code"].(float64)) == 200 {
			t.Fatalf("invalid order %s must be rejected by SubmitOrder handler, got %+v", payload, resp)
		}
	}
}

func TestAutoRunRejectsMoreThan50Symbols(t *testing.T) {
	syms := make([]string, 51)
	for i := range syms {
		syms[i] = fmt.Sprintf(`"SYM%d"`, i)
	}
	payload := fmt.Sprintf(`{"symbols":[%s],"strategyProfile":"balanced"}`, strings.Join(syms, ","))
	srv := &Server{
		Platform: &platform.Service{Repo: &platform.Repo{}},
	}
	req := httptest.NewRequest(http.MethodPost, "/trade/auto/run", strings.NewReader(payload))
	req = req.WithContext(auth.WithUser(req.Context(), &auth.User{UserID: 12}))
	rec := httptest.NewRecorder()
	srv.AutoRun(rec, req)
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if int(body["code"].(float64)) != 400 || !strings.Contains(fmt.Sprint(body["msg"]), "50") {
		t.Fatalf("expected HTTP 400 rejection for >50 symbols, got %+v", body)
	}
}

func TestBarkHandlersRequireAuthAndValidateInputs(t *testing.T) {
	srv := &Server{
		Platform: &platform.Service{Repo: &platform.Repo{}},
	}
	// Missing user fails closed on all 4 Bark endpoints
	for _, tc := range []struct {
		method string
		path   string
		fn     http.HandlerFunc
	}{
		{http.MethodGet, "/trade/bark/config", srv.GetBarkConfig},
		{http.MethodPut, "/trade/bark/config", srv.PutBarkConfig},
		{http.MethodPost, "/trade/bark/test", srv.TestBark},
		{http.MethodGet, "/trade/bark/logs", srv.GetBarkLogs},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		tc.fn(rec, req)
		var body map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if int(body["code"].(float64)) == 200 {
			t.Fatalf("%s %s must fail without authenticated user, got %+v", tc.method, tc.path, body)
		}
	}
}
