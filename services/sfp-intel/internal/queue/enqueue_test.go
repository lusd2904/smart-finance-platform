package queue

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/jobspec"
	"github.com/redis/go-redis/v9"
)

func newIntelQueuePipeRedis(t *testing.T) (*redis.Client, map[string]string, map[string][]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	kv := map[string]string{}
	lists := map[string][]string{}
	rdb := redis.NewClient(&redis.Options{
		Addr:     "intelq:6379",
		Protocol: 2,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			cConn, sConn := net.Pipe()
			go func() {
				defer sConn.Close()
				r := bufio.NewReader(sConn)
				inMulti := false
				var queued [][]string
				execOne := func(args []string) string {
					switch strings.ToUpper(args[0]) {
					case "LPUSH":
						mu.Lock()
						lists[args[1]] = append([]string{args[2]}, lists[args[1]]...)
						n := len(lists[args[1]])
						mu.Unlock()
						return fmt.Sprintf(":%d\r\n", n)
					case "HSET":
						mu.Lock()
						kv[args[1]+":"+args[2]] = args[3]
						mu.Unlock()
						return ":1\r\n"
					case "EXPIRE":
						return ":1\r\n"
					case "SET":
						mu.Lock()
						kv[args[1]] = args[2]
						mu.Unlock()
						return "+OK\r\n"
					case "GET":
						mu.Lock()
						v, ok := kv[args[1]]
						mu.Unlock()
						if !ok {
							return "$-1\r\n"
						}
						return fmt.Sprintf("$%d\r\n%s\r\n", len(v), v)
					default:
						return "+OK\r\n"
					}
				}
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
					cmd := strings.ToUpper(args[0])
					if cmd == "HELLO" {
						_, _ = sConn.Write([]byte("-ERR unknown command 'HELLO'\r\n"))
						continue
					}
					if cmd == "PING" {
						_, _ = sConn.Write([]byte("+PONG\r\n"))
						continue
					}
					if cmd == "MULTI" {
						inMulti = true
						queued = nil
						_, _ = sConn.Write([]byte("+OK\r\n"))
						continue
					}
					if cmd == "EXEC" {
						inMulti = false
						var sb strings.Builder
						fmt.Fprintf(&sb, "*%d\r\n", len(queued))
						for _, qArgs := range queued {
							sb.WriteString(execOne(qArgs))
						}
						_, _ = sConn.Write([]byte(sb.String()))
						queued = nil
						continue
					}
					if inMulti {
						queued = append(queued, args)
						_, _ = sConn.Write([]byte("+QUEUED\r\n"))
						continue
					}
					_, _ = sConn.Write([]byte(execOne(args)))
				}
			}()
			return cConn, nil
		},
	})
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb, kv, lists, &mu
}

func TestSubmitAndGetTicket(t *testing.T) {
	rdb, kv, lists, mu := newIntelQueuePipeRedis(t)
	enq := NewEnqueuer(rdb)
	ctx := context.Background()

	if _, err := enq.Submit(ctx, "invalid_job", nil); err == nil {
		t.Fatal("expected error for unknown job type")
	}

	ticket, err := enq.Submit(ctx, "sentiment_analyze", map[string]any{"batch": 1})
	if err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	if !ticket.Accepted || ticket.Queue != "llm" || ticket.JobID == "" {
		t.Fatalf("unexpected ticket: %+v", ticket)
	}

	mu.Lock()
	items := lists[queueLLM]
	active := kv[jobspec.ActiveIndexKey(jobspec.QueueLLM)+":"+ticket.JobID]
	mu.Unlock()
	if len(items) != 1 || active != "sentiment_analyze" {
		t.Fatalf("expected queued job and active index, items=%v active=%q", items, active)
	}

	got, err := enq.GetTicket(ctx, ticket.JobID)
	if err != nil {
		t.Fatalf("GetTicket failed: %v", err)
	}
	raw1, _ := json.Marshal(ticket)
	raw2, _ := json.Marshal(got)
	if string(raw1) != string(raw2) {
		t.Fatalf("ticket mismatch: %s vs %s", raw1, raw2)
	}

	if _, err := enq.GetTicket(ctx, "missing"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("expected missing ticket error, got %v", err)
	}
}
