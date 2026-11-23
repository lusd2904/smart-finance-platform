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

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/jobqueue"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/cache"
	"github.com/redis/go-redis/v9"
)

func newJobRatePipeRedis(t *testing.T) *redis.Client {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int64{}
	rdb := redis.NewClient(&redis.Options{
		Addr:     "jobrl:6379",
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
					case "LPUSH", "HSET", "EXPIRE":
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

func TestJobSubmitAndMoodRefreshRateLimit(t *testing.T) {
	rdb := newJobRatePipeRedis(t)
	srv := &Server{
		Cache: cache.NewWithClient(rdb),
		Queue: jobqueue.New(rdb),
	}

	userCtx := auth.WithUser(context.Background(), &auth.User{UserID: 7})
	for i := 0; i < 20; i++ {
		req := httptest.NewRequest(http.MethodPost, "/data/market/sync", strings.NewReader(`{"years":1}`))
		req = req.WithContext(userCtx)
		rec := httptest.NewRecorder()
		srv.MarketSync(rec, req)
		var resp map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response %d: %v", i, err)
		}
		if int(resp["code"].(float64)) != 200 {
			t.Fatalf("request %d should succeed, got %+v", i+1, resp)
		}
	}

	// 21st request for same user within 1 minute is rate-limited
	req21 := httptest.NewRequest(http.MethodPost, "/data/market/sync", strings.NewReader(`{"years":1}`))
	req21 = req21.WithContext(userCtx)
	rec21 := httptest.NewRecorder()
	srv.MarketSync(rec21, req21)
	var blocked map[string]interface{}
	if err := json.Unmarshal(rec21.Body.Bytes(), &blocked); err != nil {
		t.Fatalf("decode blocked response: %v", err)
	}
	if int(blocked["code"].(float64)) != 500 || !strings.Contains(fmt.Sprint(blocked["msg"]), "过于频繁") {
		t.Fatalf("expected 21st MarketSync call rate-limited, got %+v", blocked)
	}

	// Distinct user is allowed in parallel
	reqOther := httptest.NewRequest(http.MethodPost, "/data/market/sync", strings.NewReader(`{"years":1}`))
	reqOther = reqOther.WithContext(auth.WithUser(context.Background(), &auth.User{UserID: 8}))
	recOther := httptest.NewRecorder()
	srv.MarketSync(recOther, reqOther)
	var otherResp map[string]interface{}
	_ = json.Unmarshal(recOther.Body.Bytes(), &otherResp)
	if int(otherResp["code"].(float64)) != 200 {
		t.Fatalf("distinct user must not be blocked, got %+v", otherResp)
	}

	// IP fallback bucket + StockPickMoodRefresh independent limit
	for i := 0; i < 20; i++ {
		req := httptest.NewRequest(http.MethodPost, "/data/stock-pick/mood/refresh", nil)
		req.RemoteAddr = "192.0.2.50:9000"
		rec := httptest.NewRecorder()
		srv.StockPickMoodRefresh(rec, req)
		var resp map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if int(resp["code"].(float64)) != 200 {
			t.Fatalf("mood refresh %d should pass, got %+v", i+1, resp)
		}
	}
	reqMood21 := httptest.NewRequest(http.MethodPost, "/data/stock-pick/mood/refresh", nil)
	reqMood21.RemoteAddr = "192.0.2.50:9001"
	recMood21 := httptest.NewRecorder()
	srv.StockPickMoodRefresh(recMood21, reqMood21)
	var moodBlocked map[string]interface{}
	_ = json.Unmarshal(recMood21.Body.Bytes(), &moodBlocked)
	if int(moodBlocked["code"].(float64)) != 500 || !strings.Contains(fmt.Sprint(moodBlocked["msg"]), "过于频繁") {
		t.Fatalf("expected 21st mood refresh rate-limited, got %+v", moodBlocked)
	}
	_ = time.Second
}
