package sf

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGroupDeduplicatesConcurrentCalls(t *testing.T) {
	var g Group[int]
	var runs int32
	var wg sync.WaitGroup
	results := make([]int, 12)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			val, err, _ := g.Do("k", func() (int, error) {
				atomic.AddInt32(&runs, 1)
				time.Sleep(25 * time.Millisecond)
				return 42, nil
			})
			if err != nil {
				t.Errorf("unexpected err: %v", err)
			}
			results[idx] = val
		}(i)
	}
	wg.Wait()
	if atomic.LoadInt32(&runs) != 1 {
		t.Fatalf("expected 1 execution, got %d", runs)
	}
	for i, v := range results {
		if v != 42 {
			t.Fatalf("results[%d]=%d, want 42", i, v)
		}
	}
}

func TestGroupReleasesWaitersOnPanic(t *testing.T) {
	var g Group[int]
	started := make(chan struct{})
	done := make(chan struct{})

	go func() {
		defer func() {
			_ = recover()
			close(done)
		}()
		_, _, _ = g.Do("boom", func() (int, error) {
			close(started)
			time.Sleep(15 * time.Millisecond)
			panic("boom")
		})
	}()

	<-started
	waiterDone := make(chan struct{})
	go func() {
		_, _, _ = g.Do("boom", func() (int, error) { return 99, nil })
		close(waiterDone)
	}()
	<-done
	select {
	case <-waiterDone:
	case <-time.After(time.Second):
		t.Fatal("waiter deadlocked after panic in singleflight fn")
	}
}
