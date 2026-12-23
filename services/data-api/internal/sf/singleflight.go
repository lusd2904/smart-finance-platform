package sf

import "sync"

type call[T any] struct {
	wg  sync.WaitGroup
	val T
	err error
}

// Group deduplicates concurrent in-flight work sharing the same key with zero external dependencies.
type Group[T any] struct {
	mu    sync.Mutex
	calls map[string]*call[T]
}

// Do executes fn at most once for concurrent callers with the same key and returns the shared result.
func (g *Group[T]) Do(key string, fn func() (T, error)) (val T, err error, shared bool) {
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*call[T])
	}
	if c, ok := g.calls[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, c.err, true
	}
	c := &call[T]{}
	c.wg.Add(1)
	g.calls[key] = c
	g.mu.Unlock()

	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		c.wg.Done()
	}()

	c.val, c.err = fn()
	return c.val, c.err, false
}
