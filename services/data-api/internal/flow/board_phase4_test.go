package flow

import (
	"bufio"
	"context"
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

	"github.com/lusd2904/smart-finance-platform/services/market-read/pkg/cache"
	"github.com/redis/go-redis/v9"
)

func TestBoardGroupSingleflight(t *testing.T) {
	var g boardGroup
	var mu sync.Mutex
	calls := 0
	results := make(chan map[string]interface{}, 8)
	for i := 0; i < 8; i++ {
		go func() {
			results <- g.do("same", func() map[string]interface{} {
				mu.Lock()
				calls++
				mu.Unlock()
				time.Sleep(30 * time.Millisecond)
				return map[string]interface{}{"ok": true}
			})
		}()
	}
	for i := 0; i < 8; i++ {
		if got := <-results; got["ok"] != true {
			t.Fatalf("unexpected result: %#v", got)
		}
	}
	if calls != 1 {
		t.Fatalf("singleflight calls=%d, want 1", calls)
	}
}

func TestGetBoardIsolatesCallerCancelAndShortNegativeCache(t *testing.T) {
	var ttlMu sync.Mutex
	var recordedTTLs []int
	rdb := redis.NewClient(&redis.Options{
		Addr:     "boardmem:6379",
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
						_, _ = sConn.Write([]byte("-ERR unknown\r\n"))
					case "PING":
						_, _ = sConn.Write([]byte("+PONG\r\n"))
					case "GET":
						_, _ = sConn.Write([]byte("$-1\r\n"))
					case "SET", "SETEX":
						if strings.EqualFold(args[0], "SETEX") && len(args) >= 3 {
							if sec, err := strconv.Atoi(args[2]); err == nil {
								ttlMu.Lock()
								recordedTTLs = append(recordedTTLs, sec)
								ttlMu.Unlock()
							}
						} else {
							for i := 3; i+1 < len(args); i++ {
								if strings.EqualFold(args[i], "EX") {
									if sec, err := strconv.Atoi(args[i+1]); err == nil {
										ttlMu.Lock()
										recordedTTLs = append(recordedTTLs, sec)
										ttlMu.Unlock()
									}
								}
							}
						}
						_, _ = sConn.Write([]byte("+OK\r\n"))
					default:
						_, _ = sConn.Write([]byte("+OK\r\n"))
					}
				}
			}()
			return cConn, nil
		},
	})
	t.Cleanup(func() { _ = rdb.Close() })

	// 1. Caller cancellation must not poison concurrent waiter sharing singleflight
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		time.Sleep(40 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(sampleSectorJSON())
	}))
	defer srv.Close()

	prevPush, prevDelay := eastmoneyPush2Base, eastmoneyDelayBase
	eastmoneyPush2Base, eastmoneyDelayBase = srv.URL, srv.URL
	t.Cleanup(func() { eastmoneyPush2Base, eastmoneyDelayBase = prevPush, prevDelay })

	svc := &Service{Cache: cache.NewWithClient(rdb), Client: srv.Client()}
	ctx1, cancel1 := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var res2 map[string]interface{}
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = svc.GetBoard(ctx1, "industry", 5)
	}()
	<-started
	cancel1() // cancel first caller mid-flight
	go func() {
		defer wg.Done()
		res2 = svc.GetBoard(context.Background(), "industry", 5)
	}()
	wg.Wait()
	if sectors, _ := res2["sectors"].([]map[string]interface{}); len(sectors) != 1 {
		t.Fatalf("second caller poisoned by first caller cancel: %#v", res2)
	}

	// 2. Empty upstream result must use 5s negative cache TTL (never 90s)
	emptySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"diff":[]}}`))
	}))
	defer emptySrv.Close()
	eastmoneyPush2Base, eastmoneyDelayBase = emptySrv.URL, emptySrv.URL

	ttlMu.Lock()
	recordedTTLs = nil
	ttlMu.Unlock()
	_ = svc.GetBoard(context.Background(), "concept", 5)
	ttlMu.Lock()
	gotTTLs := append([]int(nil), recordedTTLs...)
	ttlMu.Unlock()
	if len(gotTTLs) != 1 || gotTTLs[0] != 5 {
		t.Fatalf("expected 5s negative cache TTL for empty board, got %v (len=%d)", gotTTLs, len(gotTTLs))
	}
	_ = fmt.Sprint(gotTTLs)
}
