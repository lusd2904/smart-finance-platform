package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/middleware"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/repo"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/service"
)

type positionExitRepo struct {
	service.TradeRepo
	userID int
	items  []repo.PositionExitState
	err    error
}

func (rp *positionExitRepo) ListPositionExitStates(_ context.Context, uid int) ([]repo.PositionExitState, error) {
	rp.userID = uid
	return rp.items, rp.err
}

func TestPositionExitStatesResponseAndUserIsolation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		uid   int64
		items []repo.PositionExitState
		err   error
		code  int
	}{
		{"list", 42, []repo.PositionExitState{{Market: "US", Symbol: "AAPL", EntryDate: "2026-12-01", EntryPrice: 100, HighWaterMark: 110, TPStage: 1, LastATR: 2, TrailingStopPrice: 105, UpdateTime: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)}}, nil, 200},
		{"empty", 42, nil, nil, 200},
		{"anonymous", 0, nil, nil, 500},
		{"invalid user", -2, nil, nil, 500},
		{"db error", 42, nil, fmt.Errorf("db unavailable"), 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rp := &positionExitRepo{items: tc.items, err: tc.err}
			srv := &Server{Trade: &service.Trade{Repo: rp}}
			req := httptest.NewRequest(http.MethodGet, "/trade/positions/exit-states?userId=1", nil)
			if tc.uid != 0 {
				req = req.WithContext(auth.WithUser(req.Context(), &auth.User{UserID: tc.uid}))
			}
			rec := httptest.NewRecorder()
			srv.PositionExitStates(rec, req)
			var body struct {
				Code int `json:"code"`
				Data struct {
					Items []map[string]interface{} `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Code != tc.code {
				t.Fatalf("response: %s", rec.Body.String())
			}
			if tc.uid <= 0 && rp.userID != 0 {
				t.Fatal("invalid user queried repository")
			}
			if tc.uid > 0 && rp.userID != int(tc.uid) {
				t.Fatalf("query tenant %d, expected %d", rp.userID, tc.uid)
			}
			if tc.code == 200 {
				if body.Data.Items == nil || len(body.Data.Items) != len(tc.items) {
					t.Fatalf("items must be an array: %s", rec.Body.String())
				}
				if len(tc.items) > 0 {
					for _, field := range []string{"market", "symbol", "entryDate", "entryPrice", "highWaterMark", "tpStage", "lastAtr", "trailingStopPrice", "updateTime"} {
						if _, ok := body.Data.Items[0][field]; !ok {
							t.Errorf("missing field %s", field)
						}
					}
					if _, err := time.Parse(time.RFC3339, body.Data.Items[0]["updateTime"].(string)); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestPositionExitStatesRoutePermission(t *testing.T) {
	mainSource, err := os.ReadFile("../../cmd/trade-api/main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mainSource), `"GET /trade/positions/exit-states":`) || !strings.Contains(string(mainSource), `wrap([]string{"trade:position:list"}, srv.PositionExitStates)`) {
		t.Fatal("exit-states route must use the position-list permission")
	}
	for _, perm := range []string{"trade:position:list", "trade:account:list"} {
		t.Run(perm, func(t *testing.T) {
			cfg := &config.Config{JWTSecret: "exit-state-test-secret", JWTAlgorithm: "HS256", JWTRedisExpire: time.Hour}
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": "42", "exp": time.Now().Add(time.Hour).Unix()}).SignedString([]byte(cfg.JWTSecret))
			if err != nil {
				t.Fatal(err)
			}
			rdb, kv, mu := newPipeRedis(t)
			mu.Lock()
			kv["access_token:42"] = token
			kv["current_user:42"] = fmt.Sprintf(`{"epoch":"0","user":{"userId":42,"permissions":[%q]}}`, perm)
			mu.Unlock()
			rp := &positionExitRepo{}
			srv := &Server{Trade: &service.Trade{Repo: rp}}
			mw := &middleware.Middleware{Auth: auth.New(cfg, rdb)}
			router := &TradeRouter{Native: map[string]http.Handler{"GET /trade/positions/exit-states": mw.RequirePerms("trade:position:list")(http.HandlerFunc(srv.PositionExitStates))}}
			req := httptest.NewRequest(http.MethodGet, "/trade/positions/exit-states", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			var body struct {
				Code int `json:"code"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			want := 403
			if perm == "trade:position:list" {
				want = 200
			}
			if body.Code != want {
				t.Fatalf("permission response: %s", rec.Body.String())
			}
			if want == 403 && rp.userID != 0 {
				t.Fatal("forbidden request reached repository")
			}
		})
	}
}
