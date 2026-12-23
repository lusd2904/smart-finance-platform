package auth_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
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

func TestRevokeUserSessionsRevokesAccessSyncAndOpenTokens(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cfg := &config.Config{
		JWTSecret:        "unit-test-secret-key-at-least-32-bytes",
		JWTAlgorithm:     "HS256",
		JWTExpire:        time.Hour,
		JWTRedisExpire:   time.Hour,
		AppSameTimeLogin: true,
	}
	svc := auth.New(cfg, rdb, nil)
	ctx := context.Background()

	sign := func(uid int64, sid, scope string) string {
		tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"user_id":    fmt.Sprintf("%d", uid),
			"user_name":  fmt.Sprintf("u%d", uid),
			"session_id": sid,
			"scope":      scope,
			"exp":        time.Now().Add(time.Hour).Unix(),
		}).SignedString([]byte(cfg.JWTSecret))
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	// Target user 7: access_token + tracked/untracked sync_token + tracked/untracked open_token
	_ = rdb.Set(ctx, "access_token:s7", sign(7, "s7", ""), time.Hour).Err()
	_ = rdb.Set(ctx, "sync_token:st7-tracked", sign(7, "st7-tracked", "sync"), time.Hour).Err()
	_ = rdb.Set(ctx, "sync_token:st7-untracked", sign(7, "st7-untracked", "sync"), time.Hour).Err()
	_ = rdb.Set(ctx, "open_token:ot7-tracked", sign(7, "ot7-tracked", "open"), time.Hour).Err()
	_ = rdb.Set(ctx, "open_token:ot7-untracked", sign(7, "ot7-untracked", "open"), time.Hour).Err()
	svc.TrackUserSession(ctx, 7, "access_token:s7", time.Hour)
	svc.TrackUserSession(ctx, 7, "sync_token:st7-tracked", 30*time.Minute)
	svc.TrackUserSession(ctx, 7, "open_token:ot7-tracked", 60*time.Minute)
	_ = rdb.Set(ctx, "current_user:7", `{"user":{"userId":7}}`, time.Hour).Err()
	_ = rdb.Set(ctx, rbac.PermsCacheKey(7), `["system:user:list"]`, time.Hour).Err()

	// Unrelated user 8: must NOT be affected by revoking user 7
	_ = rdb.Set(ctx, "access_token:s8", sign(8, "s8", ""), time.Hour).Err()
	_ = rdb.Set(ctx, "sync_token:st8", sign(8, "st8", "sync"), time.Hour).Err()
	_ = rdb.Set(ctx, "open_token:ot8", sign(8, "ot8", "open"), time.Hour).Err()
	svc.TrackUserSession(ctx, 8, "access_token:s8", time.Hour)
	svc.TrackUserSession(ctx, 8, "sync_token:st8", 30*time.Minute)

	svc.RevokeUserSessions(ctx, 7)

	for _, key := range []string{
		"access_token:s7",
		"sync_token:st7-tracked",
		"sync_token:st7-untracked",
		"open_token:ot7-tracked",
		"open_token:ot7-untracked",
		auth.UserSessionsKey(7),
		"current_user:7",
		rbac.PermsCacheKey(7),
	} {
		if n, _ := rdb.Exists(ctx, key).Result(); n != 0 {
			t.Fatalf("expected key %q revoked for user 7, still exists", key)
		}
	}
	for _, key := range []string{
		"access_token:s8",
		"sync_token:st8",
		"open_token:ot8",
		auth.UserSessionsKey(8),
	} {
		if n, _ := rdb.Exists(ctx, key).Result(); n != 1 {
			t.Fatalf("expected unrelated user 8 key %q untouched, exists=%d", key, n)
		}
	}
}

type loginTestConnector struct {
	users map[string]struct {
		id   int64
		hash string
	}
}

func (c loginTestConnector) Connect(context.Context) (driver.Conn, error) {
	return loginTestConn(c), nil
}
func (loginTestConnector) Driver() driver.Driver { return nil }

type loginTestConn struct {
	users map[string]struct {
		id   int64
		hash string
	}
}

func (loginTestConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (loginTestConn) Close() error                        { return nil }
func (loginTestConn) Begin() (driver.Tx, error)           { return nil, nil }
func (loginTestConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}

func (c loginTestConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM sys_user") && strings.Contains(query, "user_name=?") && len(args) > 0 {
		name := strings.ToLower(strings.TrimSpace(fmt.Sprint(args[0].Value)))
		if u, ok := c.users[name]; ok {
			return &loginTestRows{
				cols: []string{"user_id", "dept_id", "user_name", "nick_name", "user_type", "email", "phonenumber", "sex", "avatar", "password", "status", "del_flag", "login_ip", "pwd_update_date", "create_by", "create_time", "update_by", "update_time", "remark"},
				vals: [][]driver.Value{{u.id, int64(1), name, name, "00", "", "", "0", "", u.hash, "0", "0", "", nil, "", nil, "", nil, ""}},
			}, nil
		}
	}
	return &loginTestRows{cols: []string{"c"}}, nil
}

type loginTestRows struct {
	cols []string
	vals [][]driver.Value
	idx  int
}

func (r *loginTestRows) Columns() []string { return r.cols }
func (r *loginTestRows) Close() error      { return nil }
func (r *loginTestRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

func TestLoginAccountGlobalLockoutAcrossRotatingIPs(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	aliceHash, err := bcrypt.GenerateFromPassword([]byte("AlicePass#123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	bobHash, err := bcrypt.GenerateFromPassword([]byte("BobPass#123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB := sql.OpenDB(loginTestConnector{
		users: map[string]struct {
			id   int64
			hash string
		}{
			"alice": {id: 7, hash: string(aliceHash)},
			"bob":   {id: 8, hash: string(bobHash)},
		},
	})
	t.Cleanup(func() { _ = sqlDB.Close() })

	cfg := &config.Config{
		JWTSecret:        "unit-test-secret-key-at-least-32-bytes",
		JWTAlgorithm:     "HS256",
		JWTExpire:        time.Hour,
		JWTRedisExpire:   time.Hour,
		AppSameTimeLogin: true,
	}
	svc := auth.New(cfg, rdb, &store.DB{DB: sqlDB})
	ctx := context.Background()

	// 1) 6 failures from one IP locks that (alice, IP1) pair without globally locking alice yet.
	for i := 0; i < 6; i++ {
		_, _ = svc.LoginFromIP(ctx, "alice", "wrong-pass", "", "", false, "10.0.0.1")
	}
	if _, err := svc.LoginFromIP(ctx, "alice", "AlicePass#123", "", "", false, "10.0.0.1"); err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("expected user+IP lock on 10.0.0.1, got %v", err)
	}

	// 2) Continue rotating IPs (mixing case & spaces) up to 15 total failures on alice -> global account lockout.
	variants := []string{"alice", "Alice", "ALICE ", " alice"}
	var lastErr error
	for i := 6; i < 15; i++ {
		ip := fmt.Sprintf("10.0.1.%d", i)
		_, lastErr = svc.LoginFromIP(ctx, variants[i%len(variants)], "wrong-pass", "", "", false, ip)
	}
	if lastErr == nil || !strings.Contains(lastErr.Error(), "临时锁定") {
		t.Fatalf("expected global account lockout on 15th failure across rotating IPs, got %v", lastErr)
	}

	// 3) Even with the correct password from a brand new IP, alice is now locked globally.
	if _, err := svc.LoginFromIP(ctx, "alice", "AlicePass#123", "", "", false, "10.0.9.99"); err == nil || !strings.Contains(err.Error(), "锁定") {
		t.Fatalf("expected global account lockout from fresh IP, got %v", err)
	}

	// 4) Another account (bob) from the same fresh IP still logs in normally.
	if tok, err := svc.LoginFromIP(ctx, "bob", "BobPass#123", "", "", false, "10.0.9.99"); err != nil || tok == "" {
		t.Fatalf("unrelated account bob must not be locked out, got tok=%q err=%v", tok, err)
	}
}
