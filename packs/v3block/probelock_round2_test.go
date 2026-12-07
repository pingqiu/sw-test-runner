package v3block

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// joinWait bounds every wait of these fixtures.
const joinWait = 10 * time.Second

// mustJoin waits for ch within joinWait. A launched caller that does not
// finish stops the test binary here, before any history or temp dir is
// torn down under it.
func mustJoin(ch <-chan struct{}, what string) {
	select {
	case <-ch:
	case <-time.After(joinWait):
		panic(what + ": a launched caller did not finish within the bound; stopping before fixture teardown")
	}
}

// waitProbe waits for ch within joinWait, failing the test (not stopping it)
// when it does not come: the fixture's own cleanup still releases and joins.
func waitProbe(t *testing.T, ch <-chan struct{}, what string) bool {
	t.Helper()
	select {
	case <-ch:
		return true
	case <-time.After(joinWait):
		t.Errorf("%s did not happen within %s", what, joinWait)
		return false
	}
}

// openTestHistory opens a history closed by a cleanup registered before
// any caller's: callers' cleanups (registered later) run first.
func openTestHistory(t *testing.T) *tr.History {
	t.Helper()
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

// holdProbe runs a probe operation through probeSerial whose handler blocks
// until release is called. The release and a bounded join are registered
// before the launch; it returns once the handler runs (the lock is held).
func holdProbe(t *testing.T, h *tr.History, params, vars map[string]string) (release func(), done <-chan struct{}) {
	t.Helper()
	rel, entered, d := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(rel) }) }
	t.Cleanup(func() { release(); mustJoin(d, "the holding probe") })
	f := probeSerial(func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		close(entered)
		<-rel
		return nil, nil
	})
	go func() {
		defer close(d)
		_, _ = f(context.Background(), &tr.ActionContext{History: h, Vars: vars, Log: func(string, ...any) {}}, tr.Action{Action: "v3_op_write", Params: params})
	}()
	if !waitProbe(t, entered, "the holder entering its handler") {
		t.FailNow()
	}
	return release, d
}

// startProbe runs a probe operation through probeSerial whose handler only
// records that it ran. Its context's cancel and a bounded join are
// registered before the launch. ran is closed when the handler runs; done
// is closed when the call returns, err then holds its error.
type probeCall struct {
	ran, done chan struct{}
	err       error
	cancel    context.CancelFunc
}

func startProbe(t *testing.T, parent context.Context, h *tr.History, params, vars map[string]string) *probeCall {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	c := &probeCall{ran: make(chan struct{}), done: make(chan struct{}), cancel: cancel}
	t.Cleanup(func() { cancel(); mustJoin(c.done, "a queued probe") })
	launchProbe(ctx, h, params, vars, c)
	return c
}

func launchProbe(ctx context.Context, h *tr.History, params, vars map[string]string, c *probeCall) {
	f := probeSerial(func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
		close(c.ran)
		return nil, nil
	})
	go func() {
		defer close(c.done)
		_, c.err = f(ctx, &tr.ActionContext{History: h, Vars: vars, Log: func(string, ...any) {}}, tr.Action{Action: "v3_op_read", Params: params})
	}()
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
	release, held := holdProbe(t, h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	same := startProbe(t, context.Background(), h, map[string]string{"probe": "true"}, map[string]string{"volume": "v002"})
	other := startProbe(t, context.Background(), h, map[string]string{"probe": "true"}, map[string]string{"volume": "v003"})
	waitProbe(t, other.ran, "a probe selecting v003 by var running beside v002's held lock")
	select {
	case <-same.ran:
		t.Error("a probe selecting v002 by var ran while an explicit v002 probe held the lock")
	case <-time.After(300 * time.Millisecond):
	}
	release()
	waitProbe(t, held, "the holder finishing after its release")
	waitProbe(t, same.ran, "the var-selected v002 probe running after the release")
}

// A probe queued on a held volume returns its context's error when the
// context ends, without running its handler; the holder is released
// afterwards, on its own, and finishes.
func TestAQueuedProbeHonoursCancellation(t *testing.T) {
	h := openTestHistory(t)
	release, held := holdProbe(t, h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	q := startProbe(t, context.Background(), h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	time.Sleep(50 * time.Millisecond)
	q.cancel()
	if waitProbe(t, q.done, "the cancelled waiter returning") && !errors.Is(q.err, context.Canceled) {
		t.Errorf("the cancelled waiter returned %v, want context.Canceled", q.err)
	}
	select {
	case <-q.ran:
		t.Error("the cancelled waiter's handler ran")
	default:
	}
	release()
	waitProbe(t, held, "the holder finishing after its release")
	// The volume is free again: a new probe runs.
	again := startProbe(t, context.Background(), h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	waitProbe(t, again.ran, "a new v002 probe running after the release")
}

// The lock lives in its history: a history that ran probes, once closed
// and dropped, is collected (nothing in the package keeps it). No cleanup
// here refers to the history, so the fixture's waits are bounded inline.
func TestTheProbeLockDoesNotKeepAHistoryAlive(t *testing.T) {
	var collected atomic.Bool
	dir := t.TempDir()
	func() {
		h, err := tr.OpenHistory(filepath.Join(dir, "history.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		c := &probeCall{ran: make(chan struct{}), done: make(chan struct{})}
		launchProbe(context.Background(), h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{}, c)
		mustJoin(c.done, "the probe on the history to be dropped")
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

// The fixtures' own failure path: a test that leaves early (Skip here,
// the same Goexit path as Fatal) without releasing its holder or ending
// its queued probe still has both released and joined by their cleanups,
// which run before the history's close and the temp dir's removal.
func TestProbeFixturesReleaseAndJoinWhenATestLeavesEarly(t *testing.T) {
	var held <-chan struct{}
	var q *probeCall
	t.Run("leaves-early", func(st *testing.T) {
		h := openTestHistory(st)
		_, held = holdProbe(st, h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
		q = startProbe(st, context.Background(), h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
		st.Skip("leaves without releasing the holder or ending the queued probe")
	})
	for what, ch := range map[string]<-chan struct{}{"the holder": held, "the queued probe": q.done} {
		select {
		case <-ch:
		default:
			t.Errorf("%s was not released and joined by its cleanup", what)
		}
	}
}
