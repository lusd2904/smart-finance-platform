package handlers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

type cookieLoginConnector struct {
	hash string
}

func (c cookieLoginConnector) Connect(context.Context) (driver.Conn, error) {
	return cookieLoginConn(c), nil
}
func (cookieLoginConnector) Driver() driver.Driver { return nil }

type cookieLoginConn struct {
	hash string
}

func (cookieLoginConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (cookieLoginConn) Close() error                        { return nil }
func (cookieLoginConn) Begin() (driver.Tx, error)           { return nil, nil }
func (cookieLoginConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), nil
}
func (c cookieLoginConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(query, "FROM sys_user"):
		return &cookieLoginRows{
			cols: []string{"user_id", "dept_id", "user_name", "nick_name", "user_type", "email", "phonenumber", "sex", "avatar", "password", "status", "del_flag", "login_ip", "pwd_update_date", "create_by", "create_time", "update_by", "update_time", "remark"},
			vals: [][]driver.Value{{int64(7), int64(1), "alice", "Alice", "00", "", "", "0", "", c.hash, "0", "0", "", nil, "", nil, "", nil, ""}},
		}, nil
	case strings.Contains(query, "FROM sys_config"):
		return &cookieLoginRows{cols: []string{"config_value"}}, nil
	default:
		return &cookieLoginRows{}, nil
	}
}

type cookieLoginRows struct {
	cols []string
	vals [][]driver.Value
	idx  int
}

func (r *cookieLoginRows) Columns() []string { return r.cols }
func (r *cookieLoginRows) Close() error      { return nil }
func (r *cookieLoginRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

func TestLoginCookieModeGetInfoAndLogoutCSRF(t *testing.T) {
	hashBytes, err := bcrypt.GenerateFromPassword([]byte("StrongPass#123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()
	mr.Set("sys_config:sys.account.captchaEnabled", "false")

	db := sql.OpenDB(cookieLoginConnector{hash: string(hashBytes)})
	defer func() { _ = db.Close() }()
	cfg := &config.Config{
		JWTSecret:        "cookie-login-test-secret-0123456789abcdef",
		JWTAlgorithm:     "HS256",
		JWTExpire:        8 * time.Hour,
		JWTRedisExpire:   8 * time.Hour,
		AppSameTimeLogin: true,
	}
	srv := &Server{
		Auth:   auth.New(cfg, rdb, &store.DB{DB: db}),
		Config: cfg,
		Redis:  rdb,
	}

	form := url.Values{"username": {"alice"}, "password": {"StrongPass#123"}}
	loginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginReq.Header.Set("X-Auth-Mode", "cookie")
	loginReq.Header.Set("X-Forwarded-Proto", "https")
	loginRec := httptest.NewRecorder()
	srv.Login(loginRec, loginReq)

	var loginBody map[string]any
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginBody); err != nil {
		t.Fatalf("invalid login json: %v body=%s", err, loginRec.Body.String())
	}
	if int(loginBody["code"].(float64)) != 200 {
		t.Fatalf("expected 200 login, got %+v", loginBody)
	}
	if _, leaked := loginBody["token"]; leaked {
		t.Fatalf("cookie mode login must not leak token in JSON body: %+v", loginBody)
	}
	if loginBody["authenticated"] != true {
		t.Fatalf("expected authenticated=true, got %+v", loginBody)
	}

	var sessionCookie, csrfCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		switch c.Name {
		case rbac.SessionCookieName:
			sessionCookie = c
		case rbac.CSRFCookieName:
			csrfCookie = c
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteLaxMode || sessionCookie.Value == "" {
		t.Fatalf("unexpected session cookie: %+v", sessionCookie)
	}
	if csrfCookie == nil || csrfCookie.HttpOnly || !csrfCookie.Secure || csrfCookie.Value == "" {
		t.Fatalf("unexpected csrf cookie: %+v", csrfCookie)
	}

	// GetInfo re-issues missing XSRF-TOKEN when session cookie is present.
	infoReq := httptest.NewRequest(http.MethodGet, "/getInfo", nil)
	infoReq.AddCookie(sessionCookie)
	infoReq = infoReq.WithContext(auth.WithUser(infoReq.Context(), &auth.User{
		UserID: 7,
		Payload: store.CurrentUserPayload{
			User: map[string]any{"userId": 7, "userName": "alice"},
		},
	}))
	infoRec := httptest.NewRecorder()
	srv.GetInfo(infoRec, infoReq)
	var reissuedCSRF bool
	for _, c := range infoRec.Result().Cookies() {
		if c.Name == rbac.CSRFCookieName && c.Value != "" && !c.HttpOnly {
			reissuedCSRF = true
		}
	}
	if !reissuedCSRF {
		t.Fatal("expected GetInfo to reissue missing XSRF-TOKEN cookie")
	}

	// Logout via cookie without CSRF must be rejected (403).
	badLogoutReq := httptest.NewRequest(http.MethodPost, "/logout", nil)
	badLogoutReq.AddCookie(sessionCookie)
	badLogoutRec := httptest.NewRecorder()
	srv.Logout(badLogoutRec, badLogoutReq)
	var badLogoutBody map[string]any
	_ = json.Unmarshal(badLogoutRec.Body.Bytes(), &badLogoutBody)
	if int(badLogoutBody["code"].(float64)) != 403 {
		t.Fatalf("expected 403 on logout CSRF mismatch, got %+v", badLogoutBody)
	}

	// Logout via cookie with matching CSRF clears both cookies.
	okLogoutReq := httptest.NewRequest(http.MethodPost, "/logout", nil)
	okLogoutReq.AddCookie(sessionCookie)
	okLogoutReq.AddCookie(csrfCookie)
	okLogoutReq.Header.Set(rbac.CSRFHeaderName, csrfCookie.Value)
	okLogoutRec := httptest.NewRecorder()
	srv.Logout(okLogoutRec, okLogoutReq)
	clearedSession, clearedCSRF := false, false
	for _, c := range okLogoutRec.Result().Cookies() {
		if c.Name == rbac.SessionCookieName && c.MaxAge < 0 {
			clearedSession = true
		}
		if c.Name == rbac.CSRFCookieName && c.MaxAge < 0 {
			clearedCSRF = true
		}
	}
	if !clearedSession || !clearedCSRF {
		t.Fatalf("expected both cookies cleared on logout, session=%v csrf=%v", clearedSession, clearedCSRF)
	}
}

func TestLoginHandlerPerAccountGlobalLockoutAcrossRotatingIPs(t *testing.T) {
	hashBytes, err := bcrypt.GenerateFromPassword([]byte("StrongPass#123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	mr.Set("sys_config:sys.account.captchaEnabled", "false")

	db := sql.OpenDB(cookieLoginConnector{hash: string(hashBytes)})
	t.Cleanup(func() { _ = db.Close() })
	cfg := &config.Config{
		JWTSecret:        "cookie-login-test-secret-0123456789abcdef",
		JWTAlgorithm:     "HS256",
		JWTExpire:        8 * time.Hour,
		JWTRedisExpire:   8 * time.Hour,
		AppSameTimeLogin: true,
	}
	srv := &Server{
		Auth:   auth.New(cfg, rdb, &store.DB{DB: db}),
		Config: cfg,
		Redis:  rdb,
	}

	sendLogin := func(username, password, ip string) map[string]any {
		form := url.Values{"username": {username}, "password": {password}}
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Real-IP", ip)
		rec := httptest.NewRecorder()
		srv.Login(rec, req)
		var out map[string]any
		if uerr := json.Unmarshal(rec.Body.Bytes(), &out); uerr != nil {
			t.Fatalf("invalid login json: %v body=%s", uerr, rec.Body.String())
		}
		return out
	}

	// 15 failed logins across 15 distinct IPs lock alice globally (including case/whitespace variations).
	for i := 1; i <= 15; i++ {
		ip := "198.51.100." + string(rune('0'+i/10)) + string(rune('0'+i%10))
		if i < 10 {
			ip = "198.51.100." + string(rune('0'+i))
		}
		name := "Alice"
		if i%2 == 0 {
			name = " alice "
		}
		sendLogin(name, "WrongPass#1", ip)
	}
	body := sendLogin("alice", "StrongPass#123", "203.0.113.55")
	if int(body["code"].(float64)) == 200 {
		t.Fatalf("expected global account lockout on /login from new IP, got %+v", body)
	}
	if msg, _ := body["msg"].(string); !strings.Contains(msg, "锁定") {
		t.Fatalf("expected lockout message, got %+v", body)
	}
}
