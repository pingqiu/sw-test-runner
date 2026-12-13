package v3block

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// An operation that ends the window cancels ctx and only then frees its slot
// (cap 1). The scheduler may have read ctx as live just before; it must look
// again after it sees the slot free and before it admits work, or the freed
// slot starts an operation after the one that stopped the load. The hook holds
// the scheduler between its first cancellation check and its slot check until
// the running operation has cancelled and freed its slot: that interleaving,
// forced, admits nothing.
func TestOpenLoopAdmitsNothingAfterACancelThatFreedTheSlot(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := &loadRun{fail: make(chan struct{})}
	cfg := churnConfig{rate: 200, factor: 1, maxInflight: 1}

	var started atomic.Int64
	var once sync.Once
	openLoopAdmitHook = func(inflight *atomic.Int64) {
		if started.Load() != 1 {
			return
		}
		once.Do(func() {
			// Hold until the first operation has cancelled the window and
			// its deferred decrement has freed the slot.
			deadline := time.Now().Add(5 * time.Second)
			for (ctx.Err() == nil || inflight.Load() != 0) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
		})
	}
	defer func() { openLoopAdmitHook = nil }()

	var wg sync.WaitGroup
	next := func() func(context.Context) {
		n := started.Add(1)
		return func(context.Context) {
			if n == 1 {
				cancel() // its answer ends the window; its slot is freed after it returns
			}
		}
	}
	done := make(chan struct{})
	go func() {
		l.openLoop(ctx, context.Background(), cfg, 2*time.Second, time.Now().Add(-time.Second), &wg, next)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("openLoop did not return after its window was cancelled")
	}
	wg.Wait()
	if n := started.Load(); n != 1 {
		t.Fatalf("%d operations started; the one that cancelled the window freed its slot and the scheduler admitted %d more", n, n-1)
	}
}
