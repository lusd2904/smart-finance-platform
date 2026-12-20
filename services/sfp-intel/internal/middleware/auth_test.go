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

	"bufio"
	"fmt"
	"github.com/golang-jwt/jwt/v5"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/config"
	"github.com/redis/go-redis/v9"
	"io"
	"net"
	"strconv"
	"strings"
)

type failingDBConnector struct{}

func (failingDBConnector) Connect(context.Context) (driver.Conn, error) {
	return failingDBConn{}, nil
}
func (failingDBConnector) Driver() driver.Driver { return nil }

type failingDBConn struct{}

func (failingDBConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (failingDBConn) Close() error                        { return nil }
func (failingDBConn) Begin() (driver.Tx, error)           { return nil, nil }
func (failingDBConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, errors.New("mysql down")
}

func newMWPipeRedis(t *testing.T, kv map[string]string) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{
		Addr:     "mwpipe:6379",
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
						if v, ok := kv[args[1]]; ok {
							_, _ = fmt.Fprintf(sConn, "$%d\r\n%s\r\n", len(v), v)
						} else {
							_, _ = sConn.Write([]byte("$-1\r\n"))
						}
					case "EXPIRE":
						_, _ = sConn.Write([]byte(":1\r\n"))
					default:
						_, _ = sConn.Write([]byte("+OK\r\n"))
					}
				}
			}()
			return cConn, nil
		},
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}

func TestRequireAuthAndPerms(t *testing.T) {
	cfg := &config.Config{JWTSecret: "test-jwt-secret-key-for-unit-tests", JWTAlgorithm: "HS256", JWTRedisExpire: time.Hour}
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "5",
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))

	rdb := newMWPipeRedis(t, map[string]string{
		"access_token:5": tok,
		"current_user:5": `{"epoch":"0","user":{"userId":5,"userName":"bob","permissions":["intel:read"]}}`,
	})
	mw := &Middleware{Auth: auth.New(cfg, rdb)}

	// 1. Unauthenticated -> code 401
	rec := httptest.NewRecorder()
	mw.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next handler should not run on unauth request")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/intel", nil))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if int(body["code"].(float64)) != 401 {
		t.Fatalf("expected 401 envelope, got %+v", body)
	}

	// 2. Authorized user lacking perm -> code 403
	req2 := httptest.NewRequest(http.MethodGet, "/intel", nil)
	req2.Header.Set("Authorization", "Bearer "+tok)
	rec2 := httptest.NewRecorder()
	mw.RequirePerms("intel:admin")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("next handler should not run without permission")
	})).ServeHTTP(rec2, req2)
	body = map[string]any{}
	_ = json.Unmarshal(rec2.Body.Bytes(), &body)
	if int(body["code"].(float64)) != 403 {
		t.Fatalf("expected 403 envelope, got %+v", body)
	}

	// 3. Matching perm -> passes with User in ctx
	req3 := httptest.NewRequest(http.MethodGet, "/intel", nil)
	req3.Header.Set("Authorization", "Bearer "+tok)
	rec3 := httptest.NewRecorder()
	called := false
	mw.RequirePerms("intel:read")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if u := auth.UserFrom(r.Context()); u == nil || u.UserID != 5 {
			t.Fatalf("missing user in ctx: %+v", u)
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec3, req3)
	if !called {
		t.Fatal("next handler was not invoked")
	}

	// 4. R7: DB fallback error returns 500 instead of 401 logout
	db := sql.OpenDB(failingDBConnector{})
	defer db.Close()
	mwFail := &Middleware{Auth: auth.NewWithDB(cfg, newMWPipeRedis(t, map[string]string{"access_token:5": tok}), db)}
	req4 := httptest.NewRequest(http.MethodGet, "/intel", nil)
	req4.Header.Set("Authorization", "Bearer "+tok)
	rec4 := httptest.NewRecorder()
	mwFail.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec4, req4)
	body = map[string]any{}
	_ = json.Unmarshal(rec4.Body.Bytes(), &body)
	if int(body["code"].(float64)) != 500 {
		t.Fatalf("expected 500 on R7 DB load failure, got %+v", body)
	}

	// 5. Cookie auth: GET passes, POST without CSRF returns 403, POST with matching CSRF passes
	reqCookiePostBad := httptest.NewRequest(http.MethodPost, "/intel", nil)
	reqCookiePostBad.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	recCookiePostBad := httptest.NewRecorder()
	mw.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("cookie POST without CSRF must be blocked")
	})).ServeHTTP(recCookiePostBad, reqCookiePostBad)
	body = map[string]any{}
	_ = json.Unmarshal(recCookiePostBad.Body.Bytes(), &body)
	if int(body["code"].(float64)) != 403 {
		t.Fatalf("expected 403 on missing CSRF, got %+v", body)
	}

	reqCookiePostOK := httptest.NewRequest(http.MethodPost, "/intel", nil)
	reqCookiePostOK.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	reqCookiePostOK.AddCookie(&http.Cookie{Name: "XSRF-TOKEN", Value: "tok-csrf"})
	reqCookiePostOK.Header.Set("X-CSRF-Token", "tok-csrf")
	recCookiePostOK := httptest.NewRecorder()
	cookieOK := false
	mw.RequirePerms("intel:read")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookieOK = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recCookiePostOK, reqCookiePostOK)
	if !cookieOK {
		t.Fatal("cookie POST with valid CSRF should pass")
	}
}
