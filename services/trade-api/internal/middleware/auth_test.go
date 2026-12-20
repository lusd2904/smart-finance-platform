package middleware

import (
	"bufio"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/config"
	"github.com/redis/go-redis/v9"
)

type errConnector struct{}

func (errConnector) Connect(context.Context) (driver.Conn, error) { return errConn{}, nil }
func (errConnector) Driver() driver.Driver                        { return nil }

type errConn struct{}

func (errConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (errConn) Close() error                        { return nil }
func (errConn) Begin() (driver.Tx, error)           { return nil, nil }
func (errConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, errors.New("mysql timeout")
}

func newTMWPipeRedis(t *testing.T, kv map[string]string) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{
		Addr:     "tmw:6379",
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

func TestTradeMiddlewarePermsAndR7(t *testing.T) {
	cfg := &config.Config{JWTSecret: "test-jwt-secret-key-for-unit-tests", JWTAlgorithm: "HS256", JWTRedisExpire: time.Hour}
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "8",
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	rdb := newTMWPipeRedis(t, map[string]string{
		"access_token:8": tok,
		"current_user:8": `{"epoch":"0","user":{"userId":8,"permissions":["trade:account:list"]}}`,
	})
	mw := &Middleware{Auth: auth.New(cfg, rdb)}

	req := httptest.NewRequest(http.MethodGet, "/trade/account", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	mw.RequirePerms("trade:account:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := auth.UserFrom(r.Context()); u == nil || u.UserID != 8 {
			t.Fatal("missing user in ctx")
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	recOpt := httptest.NewRecorder()
	reqOpt := httptest.NewRequest(http.MethodGet, "/trade/opt", nil)
	reqOpt.Header.Set("Authorization", "Bearer "+tok)
	mw.OptionalUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.UserFrom(r.Context()) == nil {
			t.Fatal("OptionalUser should attach valid user")
		}
	})).ServeHTTP(recOpt, reqOpt)

	db := sql.OpenDB(errConnector{})
	defer db.Close()
	mwFail := &Middleware{Auth: auth.NewWithDB(cfg, newTMWPipeRedis(t, map[string]string{"access_token:8": tok}), db)}
	req500 := httptest.NewRequest(http.MethodGet, "/trade/account", nil)
	req500.Header.Set("Authorization", "Bearer "+tok)
	rec500 := httptest.NewRecorder()
	mwFail.RequirePerms("trade:account:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec500, req500)
	var b map[string]any
	_ = json.Unmarshal(rec500.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 500 {
		t.Fatalf("expected 500 on R7 DB error, got %+v", b)
	}

	// Cookie POST without CSRF -> 403; with matching CSRF -> ok; OptionalUser skips bad CSRF cookie.
	reqBad := httptest.NewRequest(http.MethodPost, "/trade/account", nil)
	reqBad.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	recBad := httptest.NewRecorder()
	mw.RequirePerms("trade:account:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("cookie POST without CSRF must be blocked")
	})).ServeHTTP(recBad, reqBad)
	b = map[string]any{}
	_ = json.Unmarshal(recBad.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 403 {
		t.Fatalf("expected 403 on missing CSRF, got %+v", b)
	}

	reqOptBad := httptest.NewRequest(http.MethodPost, "/trade/opt", nil)
	reqOptBad.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	recOptBad := httptest.NewRecorder()
	mw.OptionalUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.UserFrom(r.Context()) != nil {
			t.Fatal("OptionalUser must not inject user for cookie POST without CSRF")
		}
	})).ServeHTTP(recOptBad, reqOptBad)

	reqOK := httptest.NewRequest(http.MethodPost, "/trade/account", nil)
	reqOK.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	reqOK.AddCookie(&http.Cookie{Name: "XSRF-TOKEN", Value: "c1"})
	reqOK.Header.Set("X-CSRF-Token", "c1")
	recOK := httptest.NewRecorder()
	ok := false
	mw.RequirePerms("trade:account:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recOK, reqOK)
	if !ok {
		t.Fatal("expected cookie POST with matching CSRF to succeed")
	}
}
