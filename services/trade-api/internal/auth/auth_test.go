package auth

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/config"
	"github.com/redis/go-redis/v9"
)

func newTradeAuthPipeRedis(t *testing.T, kv map[string]string) *redis.Client {
	t.Helper()
	rdb := redis.NewClient(&redis.Options{
		Addr:     "tradeauth:6379",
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

func TestTradeAuthenticator(t *testing.T) {
	cfg := &config.Config{
		JWTSecret:      "test-jwt-secret-key-for-unit-tests",
		JWTAlgorithm:   "HS256",
		JWTRedisExpire: time.Hour,
	}
	tok, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "21",
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	rdb := newTradeAuthPipeRedis(t, map[string]string{
		"access_token:21":    tok,
		"current_user_epoch": "2",
		"current_user:21":    `{"epoch":"2","user":{"userId":21,"permissions":["trade:order:submit"]}}`,
	})
	a := New(cfg, rdb)
	u, err := a.Authenticate(context.Background(), "Bearer "+tok)
	if err != nil || u.UserID != 21 || !u.HasPerm("trade:order:submit") {
		t.Fatalf("Authenticate failed: u=%+v err=%v", u, err)
	}
	if _, err := a.Authenticate(context.Background(), "bad"); err == nil {
		t.Fatal("invalid bearer header must fail")
	}
}
