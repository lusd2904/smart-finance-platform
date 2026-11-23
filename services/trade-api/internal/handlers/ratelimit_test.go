package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/service"
	"github.com/redis/go-redis/v9"
)

func newScriptPipeRedis(t *testing.T) *redis.Client {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int64{}
	rdb := redis.NewClient(&redis.Options{
		Addr:     "rlpipe:6379",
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
					case "EVALSHA":
						_, _ = sConn.Write([]byte("-NOSCRIPT No matching script. Please use EVAL.\r\n"))
					case "EVAL":
						if len(args) >= 4 {
							mu.Lock()
							counts[args[3]]++
							cur := counts[args[3]]
							mu.Unlock()
							_, _ = fmt.Fprintf(sConn, ":%d\r\n", cur)
						} else {
							_, _ = sConn.Write([]byte(":0\r\n"))
						}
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

func TestHighCostEndpointsRateLimit(t *testing.T) {
	rdb := newScriptPipeRedis(t)
	srv := &Server{Trade: &service.Trade{Redis: rdb}}
	ctx := context.Background()

	// BacktestRun: 10 requests allowed per user/minute, 11th returns rate-limit error
	for i := 0; i < 10; i++ {
		if !srv.allowUserRateLimit(ctx, "backtest", 42, 10, time.Minute) {
			t.Fatalf("backtest call %d should be allowed", i+1)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/trade/backtest/run", strings.NewReader(`{"symbol":"AAPL"}`))
	req = req.WithContext(auth.WithUser(req.Context(), &auth.User{UserID: 42}))
	rec := httptest.NewRecorder()
	srv.BacktestRun(rec, req)
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode BacktestRun response: %v", err)
	}
	if int(body["code"].(float64)) != 500 || !strings.Contains(fmt.Sprint(body["msg"]), "过于频繁") {
		t.Fatalf("expected backtest rate-limit response, got %+v", body)
	}
	if !srv.allowUserRateLimit(ctx, "backtest", 43, 10, time.Minute) {
		t.Fatalf("distinct user 43 must not share user 42 rate-limit bucket")
	}

	// SubmitAiBatch: 10 requests allowed per user/minute, 11th returns rate-limit error
	for i := 0; i < 10; i++ {
		if !srv.allowUserRateLimit(ctx, "ai_batch", 42, 10, time.Minute) {
			t.Fatalf("ai_batch call %d should be allowed", i+1)
		}
	}
	req2 := httptest.NewRequest(http.MethodPost, "/trade/ai/batches", strings.NewReader(`{"symbols":["AAPL"],"market":"US"}`))
	req2 = req2.WithContext(auth.WithUser(req2.Context(), &auth.User{UserID: 42}))
	rec2 := httptest.NewRecorder()
	srv.SubmitAiBatch(rec2, req2)
	body = map[string]interface{}{}
	if err := json.Unmarshal(rec2.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode SubmitAiBatch response: %v", err)
	}
	if int(body["code"].(float64)) != 500 || !strings.Contains(fmt.Sprint(body["msg"]), "过于频繁") {
		t.Fatalf("expected ai_batch rate-limit response, got %+v", body)
	}
}
