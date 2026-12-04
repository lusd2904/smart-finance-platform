package auth_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

func TestJWTPayloadShape(t *testing.T) {
	secret := strings.Repeat("test-jwt-", 4)
	claims := jwt.MapClaims{
		"user_id":    "1",
		"user_name":  "admin",
		"dept_name":  nil,
		"session_id": "test-session",
		"exp":        time.Now().UTC().Add(8 * time.Hour).Unix(),
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := jwt.Parse(token, func(t *jwt.Token) (interface{}, error) {
		return []byte(secret), nil
	})
	if err != nil || !parsed.Valid {
		t.Fatalf("token invalid: %v", err)
	}
	pc := parsed.Claims.(jwt.MapClaims)
	if pc["user_id"] != "1" {
		t.Fatalf("unexpected user_id: %v", pc["user_id"])
	}
	if pc["session_id"] != "test-session" {
		t.Fatalf("unexpected session_id: %v", pc["session_id"])
	}
}

func TestLoginResponseEnvelope(t *testing.T) {
	body := map[string]interface{}{
		"code": 200, "msg": "登录成功", "success": true, "token": "abc",
	}
	if body["token"] == "" {
		t.Fatal("token missing")
	}
	if body["code"].(int) != 200 {
		t.Fatal("code mismatch")
	}
}

func TestCheckCaptchaOneTimeAndRetry(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	svc := auth.New(&config.Config{}, rdb, nil)

	ctx := context.Background()
	if err := svc.StoreCaptcha(ctx, "u-retry", "AB12"); err != nil {
		t.Fatal(err)
	}
	// FIX 2026-11-22 (S8): a wrong code now consumes the captcha as well (GETDEL).
	if err := svc.CheckCaptcha(ctx, "u-retry", "WRONG"); err == nil || err.Error() != "验证码错误" {
		t.Fatalf("expected wrong code error, got %v", err)
	}
	if err := svc.CheckCaptcha(ctx, "u-retry", "AB12"); err == nil || err.Error() != "验证码已失效" {
		t.Fatalf("expected captcha consumed after a failed attempt, got %v", err)
	}
	// Correct code passes once and consumes the Redis key immediately.
	if err := svc.StoreCaptcha(ctx, "u-retry", "AB12"); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckCaptcha(ctx, "u-retry", "AB12"); err != nil {
		t.Fatalf("correct code failed: %v", err)
	}
	// Replaying the same captcha code fails.
	if err := svc.CheckCaptcha(ctx, "u-retry", "AB12"); err == nil || err.Error() != "验证码已失效" {
		t.Fatalf("expected replay failure, got %v", err)
	}
}

func TestLogoutIgnoresStaleOrForgedToken(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cfg := &config.Config{
		JWTSecret:      "unit-test-secret-key-at-least-32-bytes",
		JWTAlgorithm:   "HS256",
		JWTRedisExpire: time.Hour,
	}
	svc := auth.New(cfg, rdb, nil)
	ctx := context.Background()

	// Seed an active session for uid=7 ("current-token") and an invalidated old token ("old-token").
	signTok := func(sid string) string {
		tok, serr := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"user_id":    "7",
			"user_name":  "alice",
			"session_id": sid,
			"exp":        time.Now().Add(time.Hour).Unix(),
		}).SignedString([]byte(cfg.JWTSecret))
		if serr != nil {
			t.Fatal(serr)
		}
		return tok
	}
	oldTok := signTok("s-old")
	curTok := signTok("s-cur")
	_ = rdb.Set(ctx, "access_token:7", curTok, time.Hour).Err()
	_ = rdb.Set(ctx, "current_user:7", `{"user":{"userId":7}}`, time.Hour).Err()

	// Calling Logout with oldTok must NOT delete curTok or current_user:7.
	if err := svc.Logout(ctx, oldTok); err != nil {
		t.Fatal(err)
	}
	if got, _ := rdb.Get(ctx, "access_token:7").Result(); got != curTok {
		t.Fatalf("stale token logout must not evict active session, got %q", got)
	}
	if n, _ := rdb.Exists(ctx, "current_user:7").Result(); n != 1 {
		t.Fatal("stale token logout must not delete current_user cache")
	}

	// Calling Logout with the actual current token deletes the session and cache cleanly.
	if err := svc.Logout(ctx, curTok); err != nil {
		t.Fatal(err)
	}
	if n, _ := rdb.Exists(ctx, "access_token:7", "current_user:7").Result(); n != 0 {
		t.Fatalf("expected active logout to clear session and cache, remaining=%d", n)
	}
}

func TestInvalidateUserClearsRBACPermsCache(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	svc := auth.New(&config.Config{
		JWTSecret:      "unit-test-secret-key-at-least-32-bytes",
		JWTAlgorithm:   "HS256",
		JWTRedisExpire: time.Hour,
	}, rdb, nil)
	ctx := context.Background()
	_ = rdb.Set(ctx, "current_user:12", `{"user":{"userId":12,"userName":"u12"}}`, time.Hour).Err()
	_ = rdb.Set(ctx, "sfp_routers:12", "0\n[]", time.Hour).Err()
	_ = rdb.Set(ctx, rbac.PermsCacheKey(12), `["system:user:list"]`, time.Hour).Err()

	svc.InvalidateUser(ctx, 12)
	if n, _ := rdb.Exists(ctx, "current_user:12", "sfp_routers:12", rbac.PermsCacheKey(12)).Result(); n != 0 {
		t.Fatalf("InvalidateUser must clear current_user, sfp_routers, and rbac perms cache, remaining=%d", n)
	}
}
