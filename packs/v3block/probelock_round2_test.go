package v3block

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// joinWait bounds every wait of these fixtures.
const joinWait = 10 * time.Second

// cleanupTB is what the fixtures need of a test: a real *testing.T, or the
// recorder the stuck-join control drives.
type cleanupTB interface {
	Helper()
	Cleanup(func())
	Errorf(string, ...any)
	Logf(string, ...any)
}

// probeFixture owns a temp dir and, optionally, a history in it. Every
// caller a fixture launches is joined (bounded) by a cleanup registered
// after the dir's and the history's, so it runs first. A join that fails
// marks the fixture stuck and fails the test; the history's close and the
// dir's removal then do nothing but log the dir, so nothing is torn down
// under a live caller.
type probeFixture struct {
	tb    cleanupTB
	dir   string
	h     *tr.History
	wait  time.Duration
	stuck atomic.Bool
}

func newProbeFixture(tb cleanupTB, withHistory bool) (*probeFixture, error) {
	tb.Helper()
	dir, err := os.MkdirTemp("", "probelock-")
	if err != nil {
		return nil, err
	}
	fx := &probeFixture{tb: tb, dir: dir, wait: joinWait}
	tb.Cleanup(func() {
		if fx.stuck.Load() {
			tb.Logf("left %s in place: a launched caller did not join", dir)
			return
		}
		os.RemoveAll(dir)
	})
	if !withHistory {
		return fx, nil
	}
	if fx.h, err = tr.OpenHistory(filepath.Join(dir, "history.jsonl")); err != nil {
		return nil, err
	}
	h := fx.h
	tb.Cleanup(func() {
		if !fx.stuck.Load() {
			h.Close()
		}
	})
	return fx, nil
}

func mustFixture(t *testing.T, withHistory bool) *probeFixture {
	t.Helper()
	fx, err := newProbeFixture(t, withHistory)
	if err != nil {
		t.Fatal(err)
	}
	return fx
}

// join waits for ch within the fixture's bound; past it, the fixture is
// stuck (its teardown is skipped) and the test fails.
func (fx *probeFixture) join(ch <-chan struct{}, what string) bool {
	select {
	case <-ch:
		return true
	case <-time.After(fx.wait):
		fx.stuck.Store(true)
		fx.tb.Errorf("%s did not finish within %s: %s and its history are left in place", what, fx.wait, fx.dir)
		return false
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

// holdProbe runs a probe operation through probeSerial whose handler blocks
// until release is called. The release and a bounded join are registered
// before the launch; it returns once the handler runs (the lock is held),
// or after failing the test.
func holdProbe(t *testing.T, fx *probeFixture, params, vars map[string]string) (release func(), done <-chan struct{}) {
	t.Helper()
	rel, entered, d := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(rel) }) }
	fx.tb.Cleanup(func() { release(); fx.join(d, "the holding probe") })
	f := probeSerial(func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		close(entered)
		<-rel
		return nil, nil
	})
	h := fx.h
	go func() {
		defer close(d)
		_, _ = f(context.Background(), &tr.ActionContext{History: h, Vars: vars, Log: func(string, ...any) {}}, tr.Action{Action: "v3_op_write", Params: params})
	}()
	if !waitProbe(t, entered, "the holder entering its handler") {
		t.FailNow()
	}
	return release, d
}

// probeCall is one launched probe: ran is closed when its handler runs,
// done when the call returns (err then holds its error).
type probeCall struct {
	ran, done chan struct{}
	err       error
	cancel    context.CancelFunc
}

// startProbe runs a probe operation through probeSerial whose handler only
// records that it ran. Its context's cancel and a bounded join are
// registered before the launch.
func startProbe(fx *probeFixture, parent context.Context, params, vars map[string]string) *probeCall {
	ctx, cancel := context.WithCancel(parent)
	c := &probeCall{ran: make(chan struct{}), done: make(chan struct{}), cancel: cancel}
	fx.tb.Cleanup(func() { cancel(); fx.join(c.done, "a queued probe") })
	launchProbe(ctx, fx.h, params, vars, c)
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
	fx := mustFixture(t, true)
	release, held := holdProbe(t, fx, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	same := startProbe(fx, context.Background(), map[string]string{"probe": "true"}, map[string]string{"volume": "v002"})
	other := startProbe(fx, context.Background(), map[string]string{"probe": "true"}, map[string]string{"volume": "v003"})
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
	fx := mustFixture(t, true)
	release, held := holdProbe(t, fx, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	q := startProbe(fx, context.Background(), map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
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
	again := startProbe(fx, context.Background(), map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
	waitProbe(t, again.ran, "a new v002 probe running after the release")
}

// The lock lives in its history: a history that ran probes, once closed
// and dropped, is collected (nothing in the package keeps it). No cleanup
// here refers to the history, so the fixture's waits are bounded inline.
func TestTheProbeLockDoesNotKeepAHistoryAlive(t *testing.T) {
	var collected atomic.Bool
	fx := mustFixture(t, false) // the dir only: no cleanup refers to the history dropped below
	if !func() bool {
		h, err := tr.OpenHistory(filepath.Join(fx.dir, "history.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		c := &probeCall{ran: make(chan struct{}), done: make(chan struct{})}
		launchProbe(context.Background(), h, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{}, c)
		if !fx.join(c.done, "the probe on the history to be dropped") {
			return false // stuck: the history stays open, the dir in place
		}
		h.Close()
		runtime.SetFinalizer(h, func(*tr.History) { collected.Store(true) })
		return true
	}() {
		return
	}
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
// which run before the history's close and the dir's removal.
func TestProbeFixturesReleaseAndJoinWhenATestLeavesEarly(t *testing.T) {
	var held <-chan struct{}
	var q *probeCall
	var dir string
	t.Run("leaves-early", func(st *testing.T) {
		fx := mustFixture(st, true)
		dir = fx.dir
		_, held = holdProbe(st, fx, map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
		q = startProbe(fx, context.Background(), map[string]string{"volume": "v002", "probe": "true"}, map[string]string{})
		st.Skip("leaves without releasing the holder or ending the queued probe")
	})
	for what, ch := range map[string]<-chan struct{}{"the holder": held, "the queued probe": q.done} {
		select {
		case <-ch:
		default:
			t.Errorf("%s was not released and joined by its cleanup", what)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the joined fixture's dir %s was not removed (%v)", dir, err)
	}
}

// recorder is a cleanupTB that keeps its cleanups and errors, so a control
// can drive a failing fixture without failing the test that checks it.
type recorder struct {
	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (r *recorder) Helper()          {}
func (r *recorder) Cleanup(f func()) { r.mu.Lock(); r.cleanups = append(r.cleanups, f); r.mu.Unlock() }
func (r *recorder) Errorf(f string, a ...any) {
	r.mu.Lock()
	r.errs = append(r.errs, fmt.Sprintf(f, a...))
	r.mu.Unlock()
}
func (r *recorder) Logf(string, ...any) {}
func (r *recorder) runCleanups() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

// A caller that does not join within the bound (its handler ignores the
// release) fails the fixture and leaves its history open and its dir in
// place: nothing is torn down under it. The control then lets the caller
// go and tears down itself.
func TestAStuckProbeJoinLeavesTheHistoryAndDirInPlace(t *testing.T) {
	r := &recorder{}
	fx, err := newProbeFixture(r, true)
	if err != nil {
		t.Fatal(err)
	}
	fx.wait = 100 * time.Millisecond
	stuck, entered, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r.Cleanup(func() { fx.join(done, "the stuck probe") })
	f := probeSerial(func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
		close(entered)
		<-stuck // never released by the fixture
		return nil, nil
	})
	go func() {
		defer close(done)
		_, _ = f(context.Background(), &tr.ActionContext{History: fx.h, Vars: map[string]string{}, Log: func(string, ...any) {}},
			tr.Action{Action: "v3_op_read", Params: map[string]string{"volume": "v002", "probe": "true"}})
	}()
	defer func() { // the control's own teardown, after the caller is let go
		close(stuck)
		select {
		case <-done:
		case <-time.After(joinWait):
			t.Errorf("the stuck caller never returned after its release: %s left in place", fx.dir)
			return
		}
		fx.h.Close()
		os.RemoveAll(fx.dir)
	}()
	if !waitProbe(t, entered, "the stuck caller entering its handler") {
		return
	}
	r.runCleanups()
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], "the stuck probe did not finish") {
		t.Errorf("the fixture's errors %q, want one naming the stuck probe", r.errs)
	}
	if !fx.stuck.Load() {
		t.Error("the fixture is not marked stuck")
	}
	if err := fx.h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "check"}); err != nil {
		t.Errorf("the history was closed under the live caller: %v", err)
	}
	if _, err := os.Stat(fx.dir); err != nil {
		t.Errorf("the dir was removed under the live caller: %v", err)
	}
}
