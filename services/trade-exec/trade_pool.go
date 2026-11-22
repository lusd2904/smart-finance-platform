package tradeexec

import (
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
	mu      sync.Mutex
	entries map[string]*tradeEntry
	factory func(Creds) (*tradeSession, error)
	now     func() time.Time
	idleTTL time.Duration
}

func newTradePool(factory func(Creds) (*tradeSession, error)) *tradePool {
	return &tradePool{
		entries: make(map[string]*tradeEntry),
		factory: factory,
		now:     time.Now,
		idleTTL: tradeIdleTTL,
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

var sharedTrade = newTradePool(newSDKTradeSession)

// CloseTradeSessions closes every cached HTTP TradeContext. Call on process shutdown.
func CloseTradeSessions() {
	sharedTrade.CloseAll()
}

func (p *tradePool) CloseAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.entries {
		if e == nil || e.sess == nil {
			continue
		}
		old := e.sess
		e.sess = nil
		_ = old.close()
	}
}

func (p *tradePool) acquire(creds Creds) (*tradeSession, error) {
	key := creds.Signature()
	p.mu.Lock()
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
		<-call.done
		return call.sess, call.err
	}

	call := &tradeCreate{done: make(chan struct{})}
	e.create = call
	p.mu.Unlock()

	sess, err := p.factory(creds)

	p.mu.Lock()
	e.create = nil
	if err != nil {
		call.err = err
		close(call.done)
		p.mu.Unlock()
		return nil, err
	}
	e.sess = sess
	e.lastUsed = p.now()
	call.sess = sess
	close(call.done)
	p.mu.Unlock()
	return sess, nil
}

func (p *tradePool) evictStaleLocked(userID int, keepKey string) {
	if userID <= 0 {
		return
	}
	prefix := itoa(userID) + ":"
	for k, e := range p.entries {
		if k == keepKey || e == nil || e.sess == nil {
			continue
		}
		if strings.HasPrefix(k, prefix) {
			old := e.sess
			e.sess = nil
			delete(p.entries, k)
			go func(s *tradeSession) { _ = s.close() }(old)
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
			go func(s *tradeSession) { _ = s.close() }(old)
		}
	}
}

func acquireTradeCtx(creds Creds) (*trade.TradeContext, error) {
	sess, err := sharedTrade.acquire(creds)
	if err != nil {
		return nil, err
	}
	if sess == nil || sess.tctx == nil {
		return nil, errors.New("longbridge trade context unavailable")
	}
	return sess.tctx, nil
}

func acquireTradeHTTP(creds Creds) (*lbhttp.Client, error) {
	sess, err := sharedTrade.acquire(creds)
	if err != nil {
		return nil, err
	}
	if sess == nil || sess.http == nil {
		return nil, errors.New("longbridge http client unavailable")
	}
	return sess.http, nil
}
