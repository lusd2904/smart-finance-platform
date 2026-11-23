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
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/config"
	"github.com/redis/go-redis/v9"
)

func newAuthPipeRedis(t *testing.T, init map[string]string) *redis.Client {
	t.Helper()
	var mu sync.Mutex
	kv := make(map[string]string, len(init))
	for k, v := range init {
		kv[k] = v
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:     "authpipe:6379",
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
						mu.Lock()
						v, ok := kv[args[1]]
						mu.Unlock()
						if !ok {
							_, _ = sConn.Write([]byte("$-1\r\n"))
						} else {
							_, _ = fmt.Fprintf(sConn, "$%d\r\n%s\r\n", len(v), v)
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

func TestAuthenticatorAndHasPerm(t *testing.T) {
	cfg := &config.Config{
		JWTSecret:      "intel-auth-secret-0123456789abcdef",
		JWTAlgorithm:   "HS256",
		JWTRedisExpire: 30 * time.Minute,
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": "12",
		"exp":     time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(cfg.JWTSecret))
	if err != nil {
		t.Fatal(err)
	}
	rdb := newAuthPipeRedis(t, map[string]string{
		"access_token:12":    tok,
		"current_user_epoch": "3",
		"current_user:12":    `{"epoch":"3","user":{"userId":12,"userName":"alice","permissions":["sentiment:news:list"]}}`,
	})
	a := NewWithDB(cfg, rdb, nil)
	ctx := context.Background()

	user, err := a.Authenticate(ctx, "Bearer "+tok)
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	if user.UserID != 12 || user.UserName != "alice" || !user.HasPerm("sentiment:news:list") || user.HasPerm("admin:all") {
		t.Fatalf("unexpected user or perms: %+v", user)
	}
	if (*User)(nil).HasPerm("any") {
		t.Fatal("nil User must not satisfy permissions")
	}
	if _, err := a.Authenticate(ctx, ""); err == nil {
		t.Fatal("missing Authorization header must fail")
	}
	if _, err := a.Authenticate(ctx, "Bearer "+tok+"x"); err == nil {
		t.Fatal("tampered token must fail")
	}
	if err := WithUser(ctx, user); UserFrom(err) != user || UserFrom(ctx) != nil {
		t.Fatal("context user roundtrip failed")
	}
	_ = errors.New
}
