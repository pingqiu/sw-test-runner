package actions

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/infra"
)

// ownedProbe is a probe whose lifetime the test can see: live counts the
// probes running now (maxLive the most at once), afterDone the probes
// dispatched with their context already done. releaseLag: it returns that
// long after its context ends (a probe that honours its release, slowly);
// ignore: it ignores its context and returns only when the test releases
// it. Every probe is tracked so the test joins it before it restores the
// seams.
type ownedProbe struct {
	out        string
	releaseLag time.Duration
	ignore     bool
	release    chan struct{}

	live, maxLive, afterDone, calls atomic.Int64
	wg                              sync.WaitGroup
}

func (f *ownedProbe) enter(ctx context.Context) func() {
	f.wg.Add(1)
	f.calls.Add(1)
	if ctx.Err() != nil {
		f.afterDone.Add(1)
	}
	n := f.live.Add(1)
	for {
		m := f.maxLive.Load()
		if n <= m || f.maxLive.CompareAndSwap(m, n) {
			break
		}
	}
	return func() { f.live.Add(-1); f.wg.Done() }
}

func (f *ownedProbe) wait(ctx context.Context) error {
	if f.ignore {
		<-f.release
		return context.Canceled
	}
	<-ctx.Done()
	time.Sleep(f.releaseLag)
	return ctx.Err()
}

func (f *ownedProbe) Run(ctx context.Context, cmd string) (string, string, int, error) {
	defer f.enter(ctx)()
	return "", "", -1, f.wait(ctx)
}

// ownerHandlers are the handlers whose probes run in process under the
// test's seams (a node's commands, the HA target's waits).
func ownerHandlers(f *ownedProbe) map[string]func(ctx context.Context, w time.Duration) (map[string]string, error) {
	quiet := func(string, ...interface{}) {}
	k8s := func() *tr.ActionContext {
		return &tr.ActionContext{Vars: map[string]string{"__kubectl_n": "kubectl"}, Log: quiet}
	}
	ha := &tr.ActionContext{Vars: map[string]string{}, Targets: map[string]tr.TargetRunner{"t1": &infra.HATarget{}}, Log: quiet}
	act := func(name string, w time.Duration, p map[string]string) tr.Action {
		p["within"] = w.String()
		return tr.Action{Action: name, Node: "n", Target: "t1", Params: p}
	}
	return map[string]func(ctx context.Context, w time.Duration) (map[string]string, error){
		"wait_cluster_ready": func(ctx context.Context, w time.Duration) (map[string]string, error) {
			// Its first probe is on its 1 s tick: within past it.
			return waitClusterReady(ctx, &tr.ActionContext{Vars: map[string]string{}, Log: quiet}, act("wait_cluster_ready", w+time.Second, map[string]string{"master_url": "http://m"}))
		},
		"kubectl_wait_condition": func(ctx context.Context, w time.Duration) (map[string]string, error) {
			return kubectlWaitCondition(ctx, k8s(), act("kubectl_wait_condition", w, map[string]string{"resource": "pod/p", "condition": "Ready=True"}))
		},
		"kubectl_rollout_status": func(ctx context.Context, w time.Duration) (map[string]string, error) {
			return kubectlRolloutStatus(ctx, k8s(), act("kubectl_rollout_status", w, map[string]string{"resource": "deploy/d"}))
		},
		"poll_shipper_state": func(ctx context.Context, w time.Duration) (map[string]string, error) {
			return pollShipperState(ctx, &tr.ActionContext{Vars: map[string]string{}, Log: quiet},
				act("poll_shipper_state", w, map[string]string{"host": "h", "port": "1", "expected_state": "in_sync", "poll_interval": "20ms"}))
		},
		"wait_role": func(ctx context.Context, w time.Duration) (map[string]string, error) {
			return waitRole(ctx, ha, act("wait_role", w, map[string]string{"role": "primary"}))
		},
		"wait_lsn": func(ctx context.Context, w time.Duration) (map[string]string, error) {
			return waitLSN(ctx, ha, act("wait_lsn", w, map[string]string{"min_lsn": "5"}))
		},
	}
}

// installOwned stands f in for every in-process probe seam, on t's one
// teardown: release f's probes, join them (bounded, else fail stop), then
// restore the seams.
func installOwned(t *testing.T, f *ownedProbe) {
	t.Helper()
	oldN, oldR, oldL := probeNode, haWaitRole, haWaitLSN
	probeNode = func(*tr.ActionContext, string) (probeRunner, error) { return f, nil }
	haWaitRole = func(_ *infra.HATarget, ctx context.Context, _ string) error { defer f.enter(ctx)(); return f.wait(ctx) }
	haWaitLSN = func(_ *infra.HATarget, ctx context.Context, _ uint64) error { defer f.enter(ctx)(); return f.wait(ctx) }
	s := seamsOf(t)
	s.release(func() { close(f.release) })
	s.join(&f.wg)
	s.restore(func() { probeNode, haWaitRole, haWaitLSN = oldN, oldR, oldL })
}

// A wait handler owns its probes: when it returns, the probe its within
// ended has been released (its context ended) and joined; across repeated
// expiries at most one probe is live at a time, and none is dispatched
// with its context already done.
func TestWithinProbesAreJoinedAtTeardown(t *testing.T) {
	const w = 200 * time.Millisecond
	for name := range ownerHandlers(nil) {
		t.Run(name, func(t *testing.T) {
			f := &ownedProbe{releaseLag: 150 * time.Millisecond, release: make(chan struct{})}
			installOwned(t, f)
			h := ownerHandlers(f)[name]
			for i := 0; i < 5; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), stepCap)
				_, err := h(ctx, w)
				cancel()
				if err == nil || !strings.Contains(err.Error(), "within") {
					t.Fatalf("expiry %d: error %v: the handler's own give-up", i, err)
				}
				if n := f.live.Load(); n != 0 {
					t.Fatalf("expiry %d: %d probe(s) still live when the handler returned: released and joined at its teardown", i, n)
				}
			}
			if f.calls.Load() == 0 {
				t.Fatal("no probe ran")
			}
			if m := f.maxLive.Load(); m > 1 {
				t.Fatalf("%d probes live at once: at most one per handler", m)
			}
			if n := f.afterDone.Load(); n != 0 {
				t.Fatalf("%d probe(s) dispatched with their context already done", n)
			}
		})
	}
}

// A probe that ignores its release is not left silently: the handler waits
// for it a bounded grace after within, then fails stop, naming the probe
// that outlived its within; at most one such probe per handler.
func TestWithinUnjoinedProbeFailsStop(t *testing.T) {
	const w = 200 * time.Millisecond
	g := probeJoinGrace
	probeJoinGrace = 300 * time.Millisecond
	newSeams(t).restore(func() { probeJoinGrace = g })
	for name := range ownerHandlers(nil) {
		t.Run(name, func(t *testing.T) {
			f := &ownedProbe{ignore: true, release: make(chan struct{})}
			installOwned(t, f)
			ctx, cancel := context.WithTimeout(context.Background(), stepCap)
			seamsOf(t).release(cancel)
			began := time.Now()
			_, err := ownerHandlers(f)[name](ctx, w)
			took := time.Since(began)
			// Pinned to the case itself: the probe entered and is still
			// running, unjoined, when the handler answers.
			if f.calls.Load() < 1 || f.live.Load() != 1 {
				t.Fatalf("%d probe(s) entered, %d live at the answer: the control needs one outstanding unjoined probe", f.calls.Load(), f.live.Load())
			}
			if err == nil || !strings.Contains(err.Error(), "outlived its within") {
				t.Fatalf("error %v after %s: a probe not joined in the grace fails stop, named", err, took)
			}
			if took > 2*time.Second+w+probeJoinGrace+500*time.Millisecond {
				t.Fatalf("returned after %s: the join is bounded by the grace", took)
			}
			if m := f.maxLive.Load(); m > 1 {
				t.Fatalf("%d probes live at once", m)
			}
		})
	}
}
