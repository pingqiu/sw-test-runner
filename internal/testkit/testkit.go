package testkit

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

var errUnbounded = errors.New("testkit: a deadline is required")

// Deadline caps a test operation at the earlier of its budget and the test deadline.
func Deadline(t *testing.T, parent context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(budget)
	if end, ok := t.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	return context.WithDeadline(parent, deadline)
}

// Poll retries a cooperative probe until it succeeds or the deadline expires.
// The probe must honor its context, including when it makes an RPC or runs a command.
func Poll(ctx context.Context, interval time.Duration, probe func(context.Context) (bool, error)) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return errUnbounded
	}
	if interval <= 0 {
		return errors.New("testkit: poll interval must be positive")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		done, err := probe(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		if done || err != nil {
			return err
		}
		timer := time.NewTimer(min(interval, time.Until(deadline)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Fixture owns a directory and any teardown registered through Cleanup.
// A timed-out join preserves all of it because the worker may still use it.
type Fixture struct {
	t       *testing.T
	dir     string
	stuck   atomic.Bool
	cleanup []func()
	workers []ownedWorker
}

type ownedWorker struct {
	cancel context.CancelFunc
	done   <-chan struct{}
	grace  time.Duration
}

func NewFixture(t *testing.T) *Fixture {
	t.Helper()
	dir, err := os.MkdirTemp("", "runner-test-*")
	if err != nil {
		t.Fatal(err)
	}
	f := &Fixture{t: t, dir: dir}
	t.Cleanup(func() {
		f.settleWorkers()
		if f.Stuck() {
			t.Logf("stuck fixture preserved at %s", dir)
			return
		}
		for i := len(f.cleanup) - 1; i >= 0; i-- {
			f.cleanup[i]()
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove fixture: %v", err)
		}
	})
	return f
}

func (f *Fixture) Dir() string { return f.dir }
func (f *Fixture) Stuck() bool { return f.stuck.Load() }

// Cleanup registers teardown on the test goroutine. It only runs if every join succeeded.
func (f *Fixture) Cleanup(fn func()) { f.cleanup = append(f.cleanup, fn) }

// OwnWorker registers settlement before the worker starts. The cancel function
// must return promptly, and the worker must close done when it stops using the
// fixture. Settlement runs even if the test exits before it calls Join.
func (f *Fixture) OwnWorker(cancel context.CancelFunc, done <-chan struct{}, grace time.Duration) {
	f.workers = append(f.workers, ownedWorker{cancel: cancel, done: done, grace: grace})
}

func (f *Fixture) settleWorkers() {
	for _, worker := range f.workers {
		worker.cancel()
	}
	// Start all join budgets together, after all workers have been signaled.
	start := time.Now()
	for _, worker := range f.workers {
		ctx, stop := Deadline(f.t, context.Background(), time.Until(start.Add(worker.grace)))
		err := f.Join(ctx, worker.done)
		stop()
		if err != nil {
			f.t.Errorf("settle fixture worker: %v", err)
		}
	}
}

// Join waits for a completion channel. Once a join fails, teardown stays disabled.
func (f *Fixture) Join(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	default:
	}
	if _, ok := ctx.Deadline(); !ok {
		f.stuck.Store(true)
		return errUnbounded
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		select {
		case <-done:
			return nil
		default:
			f.stuck.Store(true)
			return ctx.Err()
		}
	}
}
