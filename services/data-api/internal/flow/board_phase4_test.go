package flow

import (
	"sync"
	"testing"
	"time"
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
