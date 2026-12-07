package v3block

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// holdProbe runs a probe operation through probeSerial whose handler blocks
// until release is closed; it returns once the handler is running (the lock
// is held) and a channel closed when the call returns.
func holdProbe(t *testing.T, h *tr.History, params map[string]string, vars map[string]string) (release chan struct{}, done <-chan struct{}) {
	t.Helper()
	release, entered, d := make(chan struct{}), make(chan struct{}), make(chan struct{})
	f := probeSerial(func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		close(entered)
		<-release
		return nil, nil
	})
	go func() {
		defer close(d)
		_, _ = f(context.Background(), &tr.ActionContext{History: h, Vars: vars, Log: func(string, ...any) {}}, tr.Action{Action: "v3_op_write", Params: params})
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the holder never entered its handler")
	}
	return release, d
}

// startProbe runs a probe operation through probeSerial whose handler only
// records that it ran; ran is closed when the handler runs, done carries
// the call's error.
func startProbe(ctx context.Context, h *tr.History, params map[string]string, vars map[string]string) (ran chan struct{}, done chan error) {
	ran, done = make(chan struct{}), make(chan error, 1)
	f := probeSerial(func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
		close(ran)
		return nil, nil
	})
	go func() {
		_, err := f(ctx, &tr.ActionContext{History: h, Vars: vars, Log: func(string, ...any) {}}, tr.Action{Action: "v3_op_read", Params: params})
		done <- err
	}()
	return ran, done
}

func openTestHistory(t *testing.T) *tr.History {
	t.Helper()
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The lock's volume is the one the handler works: the param, else the
// run's var (the declared volume param reads vars). A probe that selects
// v002 by var waits on an explicit v002 probe; one that selects v003 by
// var does not.
func TestProbeLockResolvesTheVolumeAsTheHandlerDoes(t *testing.T) {
	vars := map[string]bool{}
	for _, a := range blockActions.File.Actions {
		for _, p := range a.Params {
			if p.Name == "volume" && (a.Action == "v3_op_read" || a.Action == "v3_op_write") {
				vars[a.Action] = p.Vars
			}
		}
	}
	if !vars["v3_op_read"] || !vars["v3_op_write"] {
		t.Fatalf("the declared volume param of read and write no longer reads vars (%v): revisit probeSerial's volume", vars)
	}
	h := openTestHistory(t)
	defer h.Close()
	release, held := holdProbe(t, h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	same, sameDone := startProbe(context.Background(), h, map[string]string{"probe": "true"}, map[string]string{"volume": "v002"})
	other, _ := startProbe(context.Background(), h, map[string]string{"probe": "true"}, map[string]string{"volume": "v003"})
	select {
	case <-other:
	case <-time.After(10 * time.Second):
		t.Error("a probe selecting v003 by var waited on v002's lock")
	}
	select {
	case <-same:
		t.Error("a probe selecting v002 by var ran while an explicit v002 probe held the lock")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	<-held
	select {
	case <-same:
		<-sameDone
	case <-time.After(10 * time.Second):
		t.Fatal("the var-selected v002 probe never ran after the release")
	}
}

// A probe queued on a held volume returns its context's error when the
// context ends, without running its handler; the holder is released
// afterwards, on its own, and finishes.
func TestAQueuedProbeHonoursCancellation(t *testing.T) {
	h := openTestHistory(t)
	defer h.Close()
	release, held := holdProbe(t, h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	ctx, cancel := context.WithCancel(context.Background())
	ran, done := startProbe(ctx, h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the cancelled waiter returned %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled waiter is still queued behind the holder")
	}
	select {
	case <-ran:
		t.Error("the cancelled waiter's handler ran")
	default:
	}
	close(release)
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the holder never finished after its release")
	}
	// The volume is free again: a new probe runs.
	again, _ := startProbe(context.Background(), h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	select {
	case <-again:
	case <-time.After(10 * time.Second):
		t.Fatal("the volume's lock was not released")
	}
}

// The lock lives in its history: a history that ran probes, once closed
// and dropped, is collected (nothing in the package keeps it).
func TestTheProbeLockDoesNotKeepAHistoryAlive(t *testing.T) {
	var collected atomic.Bool
	func() {
		h := openTestHistory(t)
		ran, done := startProbe(context.Background(), h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
		<-ran
		<-done
		h.Close()
		runtime.SetFinalizer(h, func(*tr.History) { collected.Store(true) })
	}()
	for i := 0; i < 50 && !collected.Load(); i++ {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	if !collected.Load() {
		t.Error("a closed history that ran a probe is still reachable: the probe lock keeps it")
	}
}
