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
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/config"
	"github.com/redis/go-redis/v9"
)

type failDBConnector struct{}

func (failDBConnector) Connect(context.Context) (driver.Conn, error) { return failDBConn{}, nil }
func (failDBConnector) Driver() driver.Driver                        { return nil }

type failDBConn struct{}

func (failDBConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (failDBConn) Close() error                        { return nil }
func (failDBConn) Begin() (driver.Tx, error)           { return nil, nil }
func (failDBConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, errors.New("db down")
}

func newMRPipeRedis(t *testing.T, kv map[string]string) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{
		Addr:     "mrmw:6379",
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

func TestRequirePermsAndOptionalUser(t *testing.T) {
	cfg := &config.Config{JWTSecret: "market-read-mw-secret-0123456789ab", JWTAlgorithm: "HS256", JWTRedisExpire: time.Hour}
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "3",
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	rdb := newMRPipeRedis(t, map[string]string{
		"access_token:3": tok,
		"current_user:3": `{"epoch":"0","user":{"userId":3,"permissions":["market:kline:list"]}}`,
	})
	mw := &Middleware{Auth: auth.New(cfg, rdb)}

	// OptionalUser without token still reaches handler with nil User
	recOpt := httptest.NewRecorder()
	mw.OptionalUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.UserFrom(r.Context()) != nil {
			t.Fatal("expected nil user without header")
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recOpt, httptest.NewRequest(http.MethodGet, "/opt", nil))

	// RequirePerms 403 on missing perm
	req403 := httptest.NewRequest(http.MethodGet, "/m", nil)
	req403.Header.Set("Authorization", "Bearer "+tok)
	rec403 := httptest.NewRecorder()
	mw.RequirePerms("market:write")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("must not pass 403")
	})).ServeHTTP(rec403, req403)
	var b map[string]any
	_ = json.Unmarshal(rec403.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 403 {
		t.Fatalf("expected 403, got %+v", b)
	}

	// R7 DB failure -> 500
	db := sql.OpenDB(failDBConnector{})
	defer db.Close()
	mwFail := &Middleware{Auth: auth.NewWithDB(cfg, newMRPipeRedis(t, map[string]string{"access_token:3": tok}), db)}
	req500 := httptest.NewRequest(http.MethodGet, "/m", nil)
	req500.Header.Set("Authorization", "Bearer "+tok)
	rec500 := httptest.NewRecorder()
	mwFail.RequirePerms("market:kline:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(rec500, req500)
	b = map[string]any{}
	_ = json.Unmarshal(rec500.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 500 {
		t.Fatalf("expected 500 on R7 failure, got %+v", b)
	}

	// Cookie auth: POST without CSRF -> 403; POST with matching CSRF -> ok; OptionalUser skips bad CSRF cookie
	reqBad := httptest.NewRequest(http.MethodPost, "/m", nil)
	reqBad.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	recBad := httptest.NewRecorder()
	mw.RequirePerms("market:kline:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("cookie POST without CSRF must be blocked")
	})).ServeHTTP(recBad, reqBad)
	b = map[string]any{}
	_ = json.Unmarshal(recBad.Body.Bytes(), &b)
	if int(b["code"].(float64)) != 403 {
		t.Fatalf("expected 403 on missing CSRF, got %+v", b)
	}

	reqOptBad := httptest.NewRequest(http.MethodPost, "/opt", nil)
	reqOptBad.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	recOptBad := httptest.NewRecorder()
	mw.OptionalUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.UserFrom(r.Context()) != nil {
			t.Fatal("OptionalUser must not inject user without valid CSRF")
		}
	})).ServeHTTP(recOptBad, reqOptBad)

	reqOK := httptest.NewRequest(http.MethodPost, "/m", nil)
	reqOK.AddCookie(&http.Cookie{Name: "Admin-Token", Value: tok})
	reqOK.AddCookie(&http.Cookie{Name: "XSRF-TOKEN", Value: "mr-csrf"})
	reqOK.Header.Set("X-CSRF-Token", "mr-csrf")
	recOK := httptest.NewRecorder()
	ok := false
	mw.RequirePerms("market:kline:list")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recOK, reqOK)
	if !ok {
		t.Fatal("expected cookie POST with matching CSRF to succeed")
	}
}
