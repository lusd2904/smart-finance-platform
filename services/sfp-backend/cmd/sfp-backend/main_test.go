package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/handlers"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/middleware"
)

func TestGracefulShutdownTimeoutIs25Seconds(t *testing.T) {
	if gracefulShutdownTimeout != 25*time.Second {
		t.Fatalf("expected gracefulShutdownTimeout=25s, got %v", gracefulShutdownTimeout)
	}
}

func TestRoleMenuTreeselectRequiresSystemRoleQueryPerm(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cfg := &config.Config{
		JWTSecret:        "main-route-perm-test-secret-key-0123456789",
		JWTAlgorithm:     "HS256",
		JWTExpire:        time.Hour,
		JWTRedisExpire:   time.Hour,
		AppSameTimeLogin: true,
	}
	authSvc := auth.New(cfg, rdb, nil)
	mw := &middleware.Middleware{Auth: authSvc}
	srv := &handlers.Server{Auth: authSvc, Config: cfg, Redis: rdb}

	mux := http.NewServeMux()
	registerSystemRoutes(mux, mw, srv)

	ctx := context.Background()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id":    "22",
		"user_name":  "viewer",
		"session_id": "sid-22",
		"exp":        time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	if err != nil {
		t.Fatal(err)
	}
	_ = rdb.Set(ctx, "access_token:sid-22", tok, time.Hour).Err()
	_ = rdb.Set(ctx, "current_user_epoch", "0", time.Hour).Err()
	_ = rdb.Set(ctx, "current_user:22", `{"epoch":"0","user":{"permissions":["system:user:list"],"roles":["viewer"],"user":{"userId":22,"userName":"viewer"}}}`, time.Hour).Err()

	req := httptest.NewRequest(http.MethodGet, "/system/menu/roleMenuTreeselect/2", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json response: %v body=%s", err, rec.Body.String())
	}
	if int(body["code"].(float64)) != http.StatusForbidden {
		t.Fatalf("expected 403 without system:role:query, got %+v", body)
	}
}
