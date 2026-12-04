package tradeexec

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	lbhttp "github.com/longbridge/openapi-go/http"
	"github.com/longbridge/openapi-go/trade"
)

// FIX 2026-11-22 (T10): 复用按用户凭据签名隔离的 HTTP TradeContext / HTTP Client，
// 避免每次 AccountBalance / Positions / SubmitOrder / RealtimeQuotes 都重新创建
// config 与 http.Client（从而无法复用 TLS keep-alive 连接），降低下单与风控延迟。
const tradeIdleTTL = 10 * time.Minute

type tradeSession struct {
	tctx    *trade.TradeContext
	http    *lbhttp.Client
	closeFn func() error
}

func (s *tradeSession) close() error {
	if s == nil {
		return nil
	}
	if s.closeFn != nil {
		return s.closeFn()
	}
	if s.tctx != nil {
		return s.tctx.Close()
	}
	return nil
}

type tradeCreate struct {
	done chan struct{}
	sess *tradeSession
	err  error
}

type tradeEntry struct {
	sess     *tradeSession
	create   *tradeCreate
	lastUsed time.Time
}

type tradePool struct {
	mu           sync.Mutex
	entries      map[string]*tradeEntry
	pendingClose map[*tradeSession]*time.Timer
	factory      func(Creds) (*tradeSession, error)
	now          func() time.Time
	idleTTL      time.Duration
	evictDelay   time.Duration
	closed       bool
}

func newTradePool(factory func(Creds) (*tradeSession, error)) *tradePool {
	return &tradePool{
		entries:      make(map[string]*tradeEntry),
		pendingClose: make(map[*tradeSession]*time.Timer),
		factory:      factory,
		now:          time.Now,
		idleTTL:      tradeIdleTTL,
	}
}

func newSDKTradeSession(creds Creds) (*tradeSession, error) {
	cfg, err := buildConfig(creds)
	if err != nil {
		return nil, ClassifyBrokerError(err)
	}
	tctx, err := trade.NewHTTPFromCfg(cfg)
	if err != nil {
		return nil, err
	}
	hc, err := lbhttp.NewFromCfg(cfg)
	if err != nil {
		_ = tctx.Close()
		return nil, err
	}
	return &tradeSession{tctx: tctx, http: hc}, nil
}

var sharedTrade = func() *tradePool {
	p := newTradePool(newSDKTradeSession)
	p.evictDelay = 15 * time.Second
	return p
}()

// CloseTradeSessions closes every cached HTTP TradeContext. Call on process shutdown.
func CloseTradeSessions() {
	sharedTrade.CloseAll()
}

func (p *tradePool) CloseAll() {
	p.mu.Lock()
	p.closed = true
	toClose := make([]*tradeSession, 0, len(p.entries)+len(p.pendingClose))
	for k, e := range p.entries {
		if e != nil && e.sess != nil {
			toClose = append(toClose, e.sess)
			e.sess = nil
		}
		delete(p.entries, k)
	}
	for s, timer := range p.pendingClose {
		if timer != nil {
			timer.Stop()
		}
		if s != nil {
			toClose = append(toClose, s)
		}
		delete(p.pendingClose, s)
	}
	p.mu.Unlock()
	for _, s := range toClose {
		_ = s.close()
	}
}

func (p *tradePool) acquire(creds Creds) (*tradeSession, error) {
	return p.acquireCtx(context.Background(), creds)
}

func (p *tradePool) acquireCtx(ctx context.Context, creds Creds) (*tradeSession, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := creds.Signature()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("trade session pool closed")
	}
	e := p.entries[key]
	if e == nil {
		e = &tradeEntry{}
		p.entries[key] = e
	}
	p.evictStaleLocked(creds.UserID, key)
	p.evictIdleLocked(key)

	if e.sess != nil {
		sess := e.sess
		e.lastUsed = p.now()
		p.mu.Unlock()
		return sess, nil
	}
	if e.create != nil {
		call := e.create
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
			return call.sess, call.err
		}
	}

	call := &tradeCreate{done: make(chan struct{})}
	e.create = call
	p.mu.Unlock()

	sess, err := p.factory(creds)

	p.mu.Lock()
	e.create = nil
	if err != nil {
		if p.entries[key] == e && e.sess == nil {
			delete(p.entries, key)
		}
		call.err = err
		close(call.done)
		p.mu.Unlock()
		return nil, err
	}
	if p.closed {
		delete(p.entries, key)
		call.err = errors.New("trade session pool closed")
		close(call.done)
		p.mu.Unlock()
		if sess != nil {
			_ = sess.close()
		}
		return nil, call.err
	}
	e.sess = sess
	e.lastUsed = p.now()
	call.sess = sess
	close(call.done)
	p.mu.Unlock()
	return sess, nil
}

func (p *tradePool) scheduleCloseLocked(old *tradeSession) {
	if old == nil {
		return
	}
	if p.evictDelay <= 0 {
		go func(s *tradeSession) { _ = s.close() }(old)
		return
	}
	t := time.AfterFunc(p.evictDelay, func() {
		p.mu.Lock()
		delete(p.pendingClose, old)
		p.mu.Unlock()
		_ = old.close()
	})
	p.pendingClose[old] = t
}

func (p *tradePool) evictStaleLocked(userID int, keepKey string) {
	if userID <= 0 {
		return
	}
	prefix := itoa(userID) + ":"
	for k, e := range p.entries {
		if k == keepKey || e == nil || e.sess == nil || e.create != nil {
			continue
		}
		if strings.HasPrefix(k, prefix) {
			old := e.sess
			e.sess = nil
			delete(p.entries, k)
			p.scheduleCloseLocked(old)
		}
	}
}

func (p *tradePool) evictIdleLocked(keepKey string) {
	now := p.now()
	ttl := p.idleTTL
	if ttl <= 0 {
		ttl = tradeIdleTTL
	}
	for k, e := range p.entries {
		if k == keepKey || e == nil || e.sess == nil || e.create != nil || e.lastUsed.IsZero() {
			continue
		}
		if now.Sub(e.lastUsed) > ttl {
			old := e.sess
			e.sess = nil
			delete(p.entries, k)
			p.scheduleCloseLocked(old)
		}
	}
}

func acquireTradeCtxCtx(ctx context.Context, creds Creds) (*trade.TradeContext, error) {
	sess, err := sharedTrade.acquireCtx(ctx, creds)
	if err != nil {
		return nil, err
	}
	if sess == nil || sess.tctx == nil {
		return nil, errors.New("longbridge trade context unavailable")
	}
	return sess.tctx, nil
}

func acquireTradeHTTPCtx(ctx context.Context, creds Creds) (*lbhttp.Client, error) {
	sess, err := sharedTrade.acquireCtx(ctx, creds)
	if err != nil {
		return nil, err
	}
	if sess == nil || sess.http == nil {
		return nil, errors.New("longbridge http client unavailable")
	}
	return sess.http, nil
}
