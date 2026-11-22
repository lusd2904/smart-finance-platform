// Package ws implements WS /ws/market/quotes with the Python FE contract.
package ws

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/quotes"
)

const (
	authFrameTimeout = 5 * time.Second
	wsReadLimitBytes = 64 << 10
	wsWriteTimeout   = 10 * time.Second
	closeAuthCode    = 4401
	// R11b: 读超时 + 协议层 ping/pong，及时回收半开连接。
	wsPongWait     = 75 * time.Second
	wsPingInterval = 30 * time.Second
	// S13f: 连接期间定期复核会话，登出 / 停用 / 改密后连接会被关闭。
	wsReauthInterval = 60 * time.Second
)

type Gateway struct {
	Auth           *auth.Authenticator
	Quotes         *quotes.Service
	AllowedOrigins []string
}

func (g *Gateway) allowedOrigins() []string {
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
func (g *Gateway) CheckOrigin(r *http.Request) bool {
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

func (g *Gateway) ServeMarketQuotes(w http.ResponseWriter, r *http.Request) {
	upgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     g.CheckOrigin,
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("ws upgrade: %v", err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(wsReadLimitBytes)

	writer := &connWriter{conn: conn}
	token, ok := g.authorizeToken(r.Context(), writer, r)
	if !ok {
		writer.closeAuth()
		return
	}

	interval := NormalizeInterval(r.URL.Query().Get("interval"))
	incoming := make(chan clientFrame, 8)
	go readLoop(conn, incoming)
	done := make(chan struct{})
	defer close(done)
	go pingLoop(conn, done)
	lastVerify := time.Now()

	subscribed := []quotes.Pair{}
	reason := "interval"
	log.Printf("market-ws connected interval=%ds", interval)
	for {
		if reason == "closed" {
			return
		}
		if time.Since(lastVerify) >= wsReauthInterval {
			if _, err := g.Auth.VerifySession(r.Context(), token); err != nil {
				writer.closeAuth()
				return
			}
			lastVerify = time.Now()
		}
		if reason == "interval" {
			if err := writer.writeJSON(g.indexPayload(r.Context())); err != nil {
				return
			}
		}
		if len(subscribed) > 0 {
			if err := writer.writeJSON(g.quotesPayload(r.Context(), subscribed)); err != nil {
				return
			}
		}
		reason = waitInterval(incoming, interval, writer, &subscribed)
		if reason == "quote" && len(subscribed) == 0 {
			reason = "interval"
		}
	}
}

// authorizeToken 完成握手鉴权并返回会话令牌，供连接期间定期复核（S13f）。
func (g *Gateway) authorizeToken(ctx context.Context, writer *connWriter, r *http.Request) (string, bool) {
	if cookie, err := r.Cookie("Admin-Token"); err == nil && cookie.Value != "" {
		_, err := g.Auth.VerifySession(ctx, cookie.Value)
		return cookie.Value, err == nil
	}
	_ = writer.conn.SetReadDeadline(time.Now().Add(authFrameTimeout))
	_, raw, err := writer.conn.ReadMessage()
	_ = writer.conn.SetReadDeadline(time.Time{})
	if err != nil {
		return "", false
	}
	token := tokenFromAuthFrame(string(raw))
	if token == "" {
		return "", false
	}
	_, err = g.Auth.VerifySession(ctx, token)
	return token, err == nil
}

// pingLoop 定期发送协议层 ping（R11b）；WriteControl 可与其他写方法并发调用。
func pingLoop(conn *websocket.Conn, done <-chan struct{}) {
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

func readLoop(conn *websocket.Conn, out chan<- clientFrame) {
	defer close(out)
	// R11b: 读超时 + Pong 续期，半开连接在 wsPongWait 内被回收。
	_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
		frame := parseClientFrame(string(raw))
		select {
		case out <- frame:
		default:
		}
	}
}

func waitInterval(incoming <-chan clientFrame, seconds int, writer *connWriter, subscribed *[]quotes.Pair) string {
	remaining := time.Duration(seconds) * time.Second
	for remaining > 0 {
		started := time.Now()
		timer := time.NewTimer(remaining)
		select {
		case frame, ok := <-incoming:
			timer.Stop()
			if !ok {
				return "closed"
			}
			if handleFrame(frame, writer, subscribed) == "quote" {
				return "quote"
			}
			remaining -= time.Since(started)
		case <-timer.C:
			return "interval"
		}
	}
	return "interval"
}

func handleFrame(frame clientFrame, writer *connWriter, subscribed *[]quotes.Pair) string {
	switch frame.Kind {
	case kindPing:
		_ = writer.writeText("pong")
	case kindSubscribe:
		*subscribed = append([]quotes.Pair(nil), frame.Symbols...)
		return "quote"
	case kindUnsubscribe:
		if len(frame.Symbols) == 0 {
			*subscribed = []quotes.Pair{}
			return ""
		}
		drop := map[string]bool{}
		for _, p := range frame.Symbols {
			drop[p.Key()] = true
		}
		kept := make([]quotes.Pair, 0, len(*subscribed))
		for _, p := range *subscribed {
			if !drop[p.Key()] {
				kept = append(kept, p)
			}
		}
		*subscribed = kept
	}
	return ""
}

func (g *Gateway) indexPayload(ctx context.Context) map[string]interface{} {
	data := map[string]interface{}{"items": []interface{}{}, "asOf": nil, "cached": false}
	if g.Quotes != nil {
		data = g.Quotes.IndexQuotes(ctx)
	}
	return map[string]interface{}{
		"code":    200,
		"msg":     "操作成功",
		"channel": "index",
		"data":    data,
	}
}

func (g *Gateway) quotesPayload(ctx context.Context, pairs []quotes.Pair) map[string]interface{} {
	data := map[string]interface{}{"items": []interface{}{}, "asOf": nil, "source": "empty", "cached": false}
	if g.Quotes != nil {
		data = g.Quotes.LiveQuotes(ctx, pairs)
	}
	return map[string]interface{}{
		"code":    200,
		"msg":     "操作成功",
		"channel": "quotes",
		"quotes":  data,
	}
}
