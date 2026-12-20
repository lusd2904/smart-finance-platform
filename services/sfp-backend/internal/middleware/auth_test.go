package middleware

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
)

type errBackendConnector struct{}

func (errBackendConnector) Connect(context.Context) (driver.Conn, error) {
	return errBackendConn{}, nil
}
func (errBackendConnector) Driver() driver.Driver { return nil }

type errBackendConn struct{}

func (errBackendConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (errBackendConn) Close() error                        { return nil }
func (errBackendConn) Begin() (driver.Tx, error)           { return nil, nil }
func (errBackendConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, errors.New("mysql failure")
}

func TestBackendMiddlewareAuthPermsAndR7(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	cfg := &config.Config{
		JWTSecret:      "test-jwt-secret-key-for-unit-tests",
		JWTAlgorithm:   "HS256",
		JWTRedisExpire: time.Hour,
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "7",
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	if err != nil {
		t.Fatal(err)
	}
	mr.Set("access_token:7", tok)
	mr.Set("current_user:7", `{"epoch":"0","user":{"user":{"userId":7,"userName":"u7"},"permissions":["system:user:list"]}}`)

	mw := &Middleware{Auth: auth.New(cfg, rdb, nil)}

	// 1. Missing Authorization -> 401
	rec401 := httptest.NewRecorder()
	mw.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next must not run without auth")
	})).ServeHTTP(rec401, httptest.NewRequest(http.MethodGet, "/system/user/list", nil))
	var b map[string]any
	_ = json.Unmarshal(rec401.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 401 {
		t.Fatalf("expected 401, got %+v", b)
	}

	// 2. Missing perm -> 403
	req403 := httptest.NewRequest(http.MethodGet, "/system/user/edit", nil)
	req403.Header.Set("Authorization", "Bearer "+tok)
	rec403 := httptest.NewRecorder()
	mw.RequirePerms("system:user:edit")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next must not run on missing perm")
	})).ServeHTTP(rec403, req403)
	b = map[string]any{}
	_ = json.Unmarshal(rec403.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 403 {
		t.Fatalf("expected 403, got %+v", b)
	}

	// 3. Valid perm -> succeeds
	reqOK := httptest.NewRequest(http.MethodGet, "/system/user/list", nil)
	reqOK.Header.Set("Authorization", "Bearer "+tok)
	recOK := httptest.NewRecorder()
	okCalled := false
	mw.RequirePerms("system:user:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okCalled = true
		if u := auth.UserFrom(r.Context()); u == nil || u.UserID != 7 {
			t.Fatalf("missing user in ctx: %+v", u)
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recOK, reqOK)
	if !okCalled {
		t.Fatal("valid perm request was not forwarded")
	}

	// 4. R7: DB load failure on cache miss -> 500
	mr.Del("current_user:7")
	rawDB := sql.OpenDB(errBackendConnector{})
	defer rawDB.Close()
	mwFail := &Middleware{Auth: auth.New(cfg, rdb, &store.DB{DB: rawDB})}
	req500 := httptest.NewRequest(http.MethodGet, "/system/user/list", nil)
	req500.Header.Set("Authorization", "Bearer "+tok)
	rec500 := httptest.NewRecorder()
	mwFail.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec500, req500)
	b = map[string]any{}
	_ = json.Unmarshal(rec500.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 500 {
		t.Fatalf("expected 500 on R7 DB error, got %+v", b)
	}

	// 5. Cookie auth: GET passes without CSRF, POST requires matching X-CSRF-Token
	mr.Set("current_user:7", `{"epoch":"0","user":{"user":{"userId":7,"userName":"u7"},"permissions":["system:user:list"]}}`)
	reqCookieGet := httptest.NewRequest(http.MethodGet, "/system/user/list", nil)
	reqCookieGet.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	recCookieGet := httptest.NewRecorder()
	cookieGetOK := false
	mw.RequirePerms("system:user:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookieGetOK = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recCookieGet, reqCookieGet)
	if !cookieGetOK {
		t.Fatal("cookie GET should pass without CSRF token")
	}

	reqCookiePostBad := httptest.NewRequest(http.MethodPost, "/system/user/list", nil)
	reqCookiePostBad.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	recCookiePostBad := httptest.NewRecorder()
	mw.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("cookie POST without CSRF must be rejected")
	})).ServeHTTP(recCookiePostBad, reqCookiePostBad)
	b = map[string]any{}
	_ = json.Unmarshal(recCookiePostBad.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 403 {
		t.Fatalf("expected 403 on cookie POST without CSRF, got %+v", b)
	}

	reqCookiePostOK := httptest.NewRequest(http.MethodPost, "/system/user/list", nil)
	reqCookiePostOK.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	reqCookiePostOK.AddCookie(&http.Cookie{Name: "XSRF-TOKEN", Value: "csrf-ok"})
	reqCookiePostOK.Header.Set("X-CSRF-Token", "csrf-ok")
	recCookiePostOK := httptest.NewRecorder()
	cookiePostOK := false
	mw.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookiePostOK = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recCookiePostOK, reqCookiePostOK)
	if !cookiePostOK {
		t.Fatal("cookie POST with matching CSRF token should pass")
	}
}
