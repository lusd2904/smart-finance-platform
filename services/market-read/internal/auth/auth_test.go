package auth

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/config"
	"github.com/redis/go-redis/v9"
)

func newPipeAuthRedis(t *testing.T, kv map[string]string) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{
		Addr:     "mrauth:6379",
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

func TestAuthenticateTokenAndContext(t *testing.T) {
	cfg := &config.Config{
		JWTSecret:      "market-read-auth-secret-0123456789",
		JWTAlgorithm:   "HS256",
		JWTRedisExpire: time.Hour,
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": 9,
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	if err != nil {
		t.Fatal(err)
	}
	rdb := newPipeAuthRedis(t, map[string]string{
		"access_token:9":     tok,
		"current_user_epoch": "1",
		"current_user:9":     `{"epoch":"1","user":{"userId":9,"permissions":["market:kline:list"]}}`,
	})
	a := New(cfg, rdb)
	u, err := a.Authenticate(context.Background(), "Bearer "+tok)
	if err != nil || u.UserID != 9 || !u.HasPerm("market:kline:list") || u.HasPerm("market:admin") {
		t.Fatalf("unexpected auth result: u=%+v err=%v", u, err)
	}
	if _, err := a.VerifySession(context.Background(), ""); err == nil {
		t.Fatal("empty token must fail")
	}
	if ctx := WithUser(context.Background(), u); UserFrom(ctx) != u || (*User)(nil).HasPerm("x") {
		t.Fatal("context or nil HasPerm failure")
	}
}

func TestVerifySessionNoRefreshAndRedisErrorReturns500Error(t *testing.T) {
	cfg := &config.Config{
		JWTSecret:      "market-read-auth-secret-0123456789",
		JWTAlgorithm:   "HS256",
		JWTRedisExpire: time.Hour,
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": 11,
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	if err != nil {
		t.Fatal(err)
	}
	var expireCalls int
	rdb := redis.NewClient(&redis.Options{
		Addr: "mrauth-norefresh:6379", Protocol: 2,
		Dialer: func(ctx context.Context, _, _ string) (net.Conn, error) {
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
					case "GET":
						_, _ = fmt.Fprintf(sConn, "$%d\r\n%s\r\n", len(tok), tok)
					case "EXPIRE":
						expireCalls++
						_, _ = sConn.Write([]byte(":1\r\n"))
					default:
						_, _ = sConn.Write([]byte("+OK\r\n"))
					}
				}
			}()
			return cConn, nil
		},
	})
	defer rdb.Close()
	a := New(cfg, rdb)
	if uid, err := a.VerifySessionNoRefresh(context.Background(), tok); err != nil || uid != 11 {
		t.Fatalf("VerifySessionNoRefresh failed: uid=%d err=%v", uid, err)
	}
	if expireCalls != 0 {
		t.Fatalf("VerifySessionNoRefresh must not call EXPIRE, got %d", expireCalls)
	}

	// Disconnected/unreachable Redis must return ErrUserLoadFailed rather than treating as expired token.
	downRDB := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 20 * time.Millisecond, MaxRetries: 0})
	defer downRDB.Close()
	aDown := New(cfg, downRDB)
	if _, err := aDown.VerifySession(context.Background(), tok); !errors.Is(err, ErrUserLoadFailed) {
		t.Fatalf("expected ErrUserLoadFailed on redis down, got %v", err)
	}
}
