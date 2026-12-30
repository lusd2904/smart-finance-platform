package handlers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

type cdTokenRow struct {
	id        int64
	tokenHash string
	userID    int64
	userName  string
	remark    string
	enabled   int64
	expiresAt any
}

type cdTokenFakeState struct {
	mu          sync.Mutex
	tokens      []cdTokenRow
	userStatus  string
	userDelFlag string
	touchedID   int64
	touchedIP   string
}

type cdTokenConnector struct {
	state *cdTokenFakeState
}

func (c cdTokenConnector) Connect(context.Context) (driver.Conn, error) {
	return cdTokenConn(c), nil
}
func (cdTokenConnector) Driver() driver.Driver { return nil }

type cdTokenConn struct {
	state *cdTokenFakeState
}

func (cdTokenConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (cdTokenConn) Close() error                        { return nil }
func (cdTokenConn) Begin() (driver.Tx, error)           { return nil, nil }

func (c cdTokenConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "UPDATE direct_access_tokens") && len(args) >= 2 {
		c.state.mu.Lock()
		if ip, ok := args[0].Value.(string); ok {
			c.state.touchedIP = ip
		}
		if id, ok := args[1].Value.(int64); ok {
			c.state.touchedID = id
		}
		c.state.mu.Unlock()
	}
	return driver.RowsAffected(1), nil
}

func (c cdTokenConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()

	switch {
	case strings.Contains(query, "FROM direct_access_tokens"):
		vals := make([][]driver.Value, 0, len(c.state.tokens))
		for _, tok := range c.state.tokens {
			if tok.enabled != 1 {
				continue
			}
			vals = append(vals, []driver.Value{
				tok.id, tok.tokenHash, tok.userID, tok.userName, tok.remark, tok.enabled, tok.expiresAt,
			})
		}
		return &cdTokenRows{
			cols: []string{"id", "token_hash", "user_id", "user_name", "remark", "enabled", "expires_at"},
			vals: vals,
		}, nil
	case strings.Contains(query, "FROM sys_user") && !strings.Contains(query, "JOIN ") && strings.Contains(query, "user_id=?"):
		if c.state.userStatus != "0" || c.state.userDelFlag != "0" {
			return &cdTokenRows{cols: []string{"user_id"}}, nil
		}
		return &cdTokenRows{
			cols: []string{"user_id", "dept_id", "user_name", "nick_name", "user_type", "email", "phonenumber", "sex", "avatar", "password", "status", "del_flag", "login_ip", "pwd_update_date", "create_by", "create_time", "update_by", "update_time", "remark"},
			vals: [][]driver.Value{{int64(101), int64(1), "lustone", "lustone", "00", "", "", "0", "", "$2a$10$dummy", "0", "0", "", nil, "", nil, "", nil, ""}},
		}, nil
	default:
		return &cdTokenRows{}, nil
	}
}

type cdTokenRows struct {
	cols []string
	vals [][]driver.Value
	idx  int
}

func (r *cdTokenRows) Columns() []string { return r.cols }
func (r *cdTokenRows) Close() error      { return nil }
func (r *cdTokenRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

func newTestCDTokenServer(t *testing.T, state *cdTokenFakeState) (*Server, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	// 强制开启图形验证码，验证直达换票必须绕过 captchaEnabled=true
	mr.Set("sys_config:sys.account.captchaEnabled", "true")

	db := sql.OpenDB(cdTokenConnector{state: state})
	t.Cleanup(func() { _ = db.Close() })
	cfg := &config.Config{
		JWTSecret:        strings.Repeat("cd-token-test-secret-", 3),
		JWTAlgorithm:     "HS256",
		JWTExpire:        8 * time.Hour,
		JWTRedisExpire:   8 * time.Hour,
		AppSameTimeLogin: true,
	}
	return &Server{
		Auth:   auth.New(cfg, rdb, &store.DB{DB: db}),
		Config: cfg,
		Redis:  rdb,
	}, mr
}

func TestCDTokenLoginBypassesCaptchaAndIssuesStandardSession(t *testing.T) {
	validRawToken := strings.Repeat("valid-direct-tok-", 3)
	state := &cdTokenFakeState{
		tokens: []cdTokenRow{
			{
				id:        11,
				tokenHash: auth.HashDirectToken(validRawToken),
				userID:    101,
				userName:  "lustone",
				remark:    "CloudDock",
				enabled:   1,
				expiresAt: nil,
			},
		},
		userStatus:  "0",
		userDelFlag: "0",
	}
	srv, _ := newTestCDTokenServer(t, state)

	// 1) Cookie 模式：不泄露 JWT 到 JSON body，同时签发 HttpOnly Admin-Token + XSRF-TOKEN
	req := httptest.NewRequest(http.MethodPost, "/auth/cd-token-login", strings.NewReader(`{"token":"`+validRawToken+`"}`))
	req.RemoteAddr = "127.0.0.1:43210"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Auth-Mode", "cookie")
	req.Header.Set("X-Real-IP", "203.0.113.10")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	srv.CDTokenLogin(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), validRawToken) {
		t.Fatal("response body must never echo plaintext cd_token")
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if int(body["code"].(float64)) != 200 || body["authenticated"] != true {
		t.Fatalf("unexpected cookie-mode body: %+v", body)
	}
	if _, hasTok := body["token"]; hasTok {
		t.Fatalf("cookie mode must not return token in JSON body: %+v", body)
	}

	res := rec.Result()
	defer res.Body.Close()
	var sessionCookie, csrfCookie *http.Cookie
	for _, c := range res.Cookies() {
		switch c.Name {
		case rbac.SessionCookieName:
			sessionCookie = c
		case rbac.CSRFCookieName:
			csrfCookie = c
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.Value == "" {
		t.Fatalf("unexpected session cookie: %+v", sessionCookie)
	}
	if csrfCookie == nil || csrfCookie.HttpOnly || !csrfCookie.Secure || csrfCookie.Value == "" {
		t.Fatalf("unexpected csrf cookie: %+v", csrfCookie)
	}

	// 验证签发出的 Admin-Token 与标准鉴权体系完全一致（Redis 会话有效）
	authedUser, err := srv.Auth.AuthenticateToken(context.Background(), sessionCookie.Value)
	if err != nil {
		t.Fatalf("issued session cookie failed standard AuthenticateToken: %v", err)
	}
	if authedUser.UserID != 101 || authedUser.UserName != "lustone" {
		t.Fatalf("unexpected authenticated user: %+v", authedUser)
	}
	if state.touchedID != 11 || state.touchedIP != "203.0.113.10" {
		t.Fatalf("expected last_used audit updated, got id=%d ip=%q", state.touchedID, state.touchedIP)
	}

	// 2) 非 cookie 模式（如 API/curl 验证）：同样签发标准 Cookie 且在 body 返回 token
	req2 := httptest.NewRequest(http.MethodPost, "/auth/cd-token-login", strings.NewReader(`{"token":"`+validRawToken+`"}`))
	req2.RemoteAddr = "127.0.0.1:43211"
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Real-IP", "203.0.113.11")
	rec2 := httptest.NewRecorder()
	srv.CDTokenLogin(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d body=%s", rec2.Code, rec2.Body.String())
	}
	var body2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	tokStr, _ := body2["token"].(string)
	if tokStr == "" {
		t.Fatalf("expected standard JWT token in non-cookie mode, got %+v", body2)
	}
	if err := srv.Auth.VerifySession(context.Background(), tokStr); err != nil {
		t.Fatalf("returned token failed VerifySession: %v", err)
	}
}

func TestCDTokenLoginRejectsInvalidExpiredRevokedAndRateLimitsIP(t *testing.T) {
	expiredRaw := strings.Repeat("expired-tok-", 4)
	revokedRaw := strings.Repeat("revoked-tok-", 4)
	validRaw := strings.Repeat("active-tok-", 4)

	state := &cdTokenFakeState{
		tokens: []cdTokenRow{
			{
				id:        1,
				tokenHash: auth.HashDirectToken(expiredRaw),
				userID:    101,
				userName:  "lustone",
				enabled:   1,
				expiresAt: time.Now().Add(-time.Hour),
			},
			{
				id:        2,
				tokenHash: auth.HashDirectToken(revokedRaw),
				userID:    101,
				userName:  "lustone",
				enabled:   0,
				expiresAt: nil,
			},
			{
				id:        3,
				tokenHash: auth.HashDirectToken(validRaw),
				userID:    101,
				userName:  "lustone",
				enabled:   1,
				expiresAt: nil,
			},
		},
		userStatus:  "0",
		userDelFlag: "0",
	}
	srv, _ := newTestCDTokenServer(t, state)

	send := func(rawBody, ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/auth/cd-token-login", strings.NewReader(rawBody))
		req.RemoteAddr = "127.0.0.1:43212"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Real-IP", ip)
		rec := httptest.NewRecorder()
		srv.CDTokenLogin(rec, req)
		return rec
	}

	// 过期、吊销、伪造、短串、畸形 JSON 全部统一返回真实 HTTP 401
	for _, tc := range []struct {
		name string
		body string
	}{
		{"expired", `{"token":"` + expiredRaw + `"}`},
		{"revoked", `{"token":"` + revokedRaw + `"}`},
		{"forged", `{"token":"` + strings.Repeat("forged-tok-", 4) + `"}`},
		{"short", `{"token":"too-short"}`},
		{"malformed", `{not-json`},
	} {
		rec := send(tc.body, "198.51.100.20")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected HTTP 401, got %d body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 单 IP 连续失败达到阈值（15次）后，第 16 次立即返回真实 HTTP 429 + Retry-After
	ip := "198.51.100.99"
	for i := 1; i <= 15; i++ {
		rec := send(`{"token":"`+strings.Repeat("wrong-tok-", 5)+`"}`, ip)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected HTTP 401, got %d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	recLimited := send(`{"token":"`+validRaw+`"}`, ip)
	if recLimited.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 16: expected HTTP 429, got %d body=%s", recLimited.Code, recLimited.Body.String())
	}
	if recLimited.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429")
	}

	// 另一正常 IP 不受影响，仍可用有效令牌登录
	recOtherIP := send(`{"token":"`+validRaw+`"}`, "198.51.100.100")
	if recOtherIP.Code != http.StatusOK {
		t.Fatalf("unrelated IP should succeed, got %d body=%s", recOtherIP.Code, recOtherIP.Body.String())
	}

	// 绑定用户被停用后，即便是启用状态的令牌也统一返回 HTTP 401
	state.userStatus = "1"
	recDisabled := send(`{"token":"`+validRaw+`"}`, "198.51.100.101")
	if recDisabled.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user must return HTTP 401, got %d body=%s", recDisabled.Code, recDisabled.Body.String())
	}
}
