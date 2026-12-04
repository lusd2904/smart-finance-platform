package ws

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/scheduler"
)

const (
	minIntervalSeconds     = 3
	maxIntervalSeconds     = 30
	defaultIntervalSeconds = 5
	authFrameTimeout       = 5 * time.Second
	wsReadLimitBytes       = 64 << 10
	wsWriteTimeout         = 10 * time.Second
	closeAuthCode          = 4401
	wsPongWait             = 75 * time.Second
	wsPingInterval         = 30 * time.Second
	wsReauthInterval       = 60 * time.Second
)

type JobsGateway struct {
	Auth           *auth.Service
	Scheduler      *scheduler.Runtime
	AllowedOrigins []string
}

func (g *JobsGateway) allowedOrigins() []string {
	if g != nil && len(g.AllowedOrigins) > 0 {
		return g.AllowedOrigins
	}
	raw := strings.TrimSpace(os.Getenv("WS_ALLOWED_ORIGINS"))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// CheckOrigin enforces same-origin or explicit WS_ALLOWED_ORIGINS allowlist to prevent CSWSH.
func (g *JobsGateway) CheckOrigin(r *http.Request) bool {
	if r == nil {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Non-browser clients (CLI/mobile/service-to-service) omit Origin.
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if r.Host != "" && strings.EqualFold(u.Host, r.Host) {
		return true
	}
	originNorm := strings.TrimRight(strings.ToLower(origin), "/")
	originHost := strings.ToLower(u.Host)
	for _, allowed := range g.allowedOrigins() {
		a := strings.TrimRight(strings.ToLower(strings.TrimSpace(allowed)), "/")
		if a == "" {
			continue
		}
		if a == "*" || a == originNorm || a == originHost {
			return true
		}
	}
	return false
}

type connWriter struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func (w *connWriter) writeJSON(v interface{}) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return w.conn.WriteJSON(v)
}

func (w *connWriter) writeText(s string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	return w.conn.WriteMessage(websocket.TextMessage, []byte(s))
}

func (w *connWriter) closeAuth() {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(closeAuthCode, "未授权"),
		time.Now().Add(time.Second),
	)
}

func (g *JobsGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	upgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     g.CheckOrigin,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("jobs ws upgrade: %v", err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(wsReadLimitBytes)

	writer := &connWriter{conn: conn}
	token, ok := g.authorize(r.Context(), writer, r)
	if !ok {
		writer.closeAuth()
		return
	}

	_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})
	done := make(chan struct{})
	defer close(done)
	go jobsPingLoop(conn, done)

	readDone := make(chan struct{})
	go g.readLoop(conn, writer, readDone)

	interval := normalizeInterval(r.URL.Query().Get("interval"))
	lastVerify := time.Now()
	log.Printf("[jobs-ws] connected interval=%ds", interval)

	if err := writer.writeJSON(scheduler.JobsLiteSnapshot(r.Context(), g.Scheduler)); err != nil {
		return
	}

	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-readDone:
			return
		case <-ticker.C:
			if time.Since(lastVerify) >= wsReauthInterval {
				user, err := g.Auth.AuthenticateToken(r.Context(), token)
				if err != nil || !user.HasPerm("analysis:job:list") {
					writer.closeAuth()
					return
				}
				lastVerify = time.Now()
			}
			if err := writer.writeJSON(scheduler.JobsLiteSnapshot(r.Context(), g.Scheduler)); err != nil {
				return
			}
		}
	}
}

func (g *JobsGateway) readLoop(conn *websocket.Conn, writer *connWriter, readDone chan<- struct{}) {
	defer close(readDone)
	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
		if string(msg) == "ping" {
			if err := writer.writeText("pong"); err != nil {
				return
			}
		}
	}
}

func jobsPingLoop(conn *websocket.Conn, done <-chan struct{}) {
	t := time.NewTicker(wsPingInterval)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)); err != nil {
				return
			}
		}
	}
}

func (g *JobsGateway) authorize(ctx context.Context, writer *connWriter, r *http.Request) (string, bool) {
	if cookie, err := r.Cookie("Admin-Token"); err == nil && strings.TrimSpace(cookie.Value) != "" {
		user, err := g.Auth.AuthenticateToken(ctx, cookie.Value)
		if err == nil && user.HasPerm("analysis:job:list") {
			return cookie.Value, true
		}
	}
	_ = writer.conn.SetReadDeadline(time.Now().Add(authFrameTimeout))
	_, raw, err := writer.conn.ReadMessage()
	if err != nil {
		return "", false
	}
	_ = writer.conn.SetReadDeadline(time.Now().Add(wsPongWait))
	token := tokenFromAuthFrame(string(raw))
	if token == "" {
		return "", false
	}
	user, err := g.Auth.AuthenticateToken(ctx, token)
	return token, err == nil && user.HasPerm("analysis:job:list")
}

func tokenFromAuthFrame(raw string) string {
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return ""
	}
	if data["type"] != "auth" {
		return ""
	}
	token, _ := data["token"].(string)
	return token
}

func normalizeInterval(raw string) int {
	if raw == "" {
		return defaultIntervalSeconds
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return defaultIntervalSeconds
	}
	if value < minIntervalSeconds {
		return minIntervalSeconds
	}
	if value > maxIntervalSeconds {
		return maxIntervalSeconds
	}
	return value
}
