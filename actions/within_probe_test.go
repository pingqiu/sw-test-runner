package actions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/infra"
)

// fakeProbe is a node whose probes answer late or never: late answers out
// 300 ms past its within, whatever its context (the late success); stalled never
// answers until it is released: its context ends, or the test ends. Every
// probe is tracked (wg) so the test joins it before it restores the seams.
type fakeProbe struct {
	delay   time.Duration
	out     string
	stalled bool
	done    chan struct{}
	wg      sync.WaitGroup
}

// probeEntered, set by the matrix for each case, is told when a probe
// starts (a fake node's command, an HA wait, a master request).
var probeEntered = func() {}

func (f *fakeProbe) Run(ctx context.Context, cmd string) (string, string, int, error) {
	f.wg.Add(1)
	defer f.wg.Done()
	probeEntered()
	if f.stalled {
		return "", "", -1, stall(ctx, f.done)
	}
	lateSleep(ctx, f.delay)
	return f.out, "", 0, nil
}

// lateSleep is a late answer's wait: 300 ms past the probe's within (its
// context's deadline), whatever its context; d when it has none.
func lateSleep(ctx context.Context, d time.Duration) {
	if dl, ok := ctx.Deadline(); ok {
		d = time.Until(dl) + 300*time.Millisecond
	}
	time.Sleep(d)
}

// stall blocks as a probe that never answers would, until it is released
// (its context ends) or the test ends, or past the step's cap at the latest
// (so an unbounded handler still returns).
func stall(ctx context.Context, done chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
	case <-time.After(stepCap + time.Second):
	}
	return context.Canceled
}

// joinWG joins a test's probes, bounded: one still running 3 s on fails
// the test.
func joinWG(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a probe still running 3 s after its release: not joined")
	}
}

// slowServer answers every request after delay with body, or never (until
// the test ends) when stalled.
func slowServer(t *testing.T, delay time.Duration, body string, stalled bool, done chan struct{}) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeEntered()
		if stalled {
			select {
			case <-done:
			case <-r.Context().Done():
			}
			return
		}
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	return s
}

// stepCap is the step's cap in these controls; each case's within sits
// well below it, after the handler's first probe starts (a handler that
// polls on a fixed tick gets a within past that tick).
const stepCap = 5 * time.Second

type withinCase struct {
	name   string
	within time.Duration
	// run calls the handler with within w under a step context of stepCap;
	// its probe answers success w + 300ms after it starts (late, past
	// within whenever it starts) or never (stalled).
	run func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error)
}

func withinCases() []withinCase {
	healthy := `{"name":"v1","volume_server":"new:1","replica_factor":1}`
	quiet := func(string, ...interface{}) {}
	node := func(t *testing.T, w time.Duration, stalled bool, done chan struct{}, out string) {
		f := &fakeProbe{delay: w + 300*time.Millisecond, out: out, stalled: stalled, done: done}
		old := probeNode
		probeNode = func(*tr.ActionContext, string) (probeRunner, error) { return f, nil }
		t.Cleanup(func() {
			joinWG(t, &f.wg) // join every probe before the seam is restored
			probeNode = old
		})
	}
	api := func(t *testing.T, w time.Duration, stalled bool, done chan struct{}, body string) *tr.ActionContext {
		s := slowServer(t, w+300*time.Millisecond, body, stalled, done)
		t.Cleanup(s.Close)
		return &tr.ActionContext{Vars: map[string]string{"master_url": s.URL}, Log: quiet}
	}
	act := func(name string, w time.Duration, p map[string]string) tr.Action {
		p["within"] = w.String()
		return tr.Action{Action: name, Params: p}
	}
	ha := func(t *testing.T, w time.Duration, stalled bool, done chan struct{}) *tr.ActionContext {
		var wg sync.WaitGroup
		wait := func(ctx context.Context) error {
			wg.Add(1)
			defer wg.Done()
			probeEntered()
			if stalled {
				return stall(ctx, done)
			}
			lateSleep(ctx, w+300*time.Millisecond)
			return nil
		}
		oldR, oldL := haWaitRole, haWaitLSN
		haWaitRole = func(_ *infra.HATarget, ctx context.Context, _ string) error { return wait(ctx) }
		haWaitLSN = func(_ *infra.HATarget, ctx context.Context, _ uint64) error { return wait(ctx) }
		t.Cleanup(func() {
			joinWG(t, &wg)
			haWaitRole, haWaitLSN = oldR, oldL
		})
		return &tr.ActionContext{Vars: map[string]string{}, Targets: map[string]tr.TargetRunner{"t1": &infra.HATarget{}}, Log: quiet}
	}
	return []withinCase{
		{"wait_cluster_ready", 1300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			node(t, w, stalled, done, `{"IsLeader":true}`)
			return waitClusterReady(ctx, &tr.ActionContext{Vars: map[string]string{}, Log: quiet}, act("", w, map[string]string{"master_url": "http://m"}))
		}},
		{"wait_block_servers", 2300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			return waitBlockServers(ctx, api(t, w, stalled, done, `[{"address":"a:1","block_capable":true}]`), act("", w, map[string]string{"count": "1"}))
		}},
		{"wait_block_primary", 2300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			return waitBlockPrimary(ctx, api(t, w, stalled, done, healthy), act("", w, map[string]string{"name": "v1", "not": "old:1"}))
		}},
		{"wait_volume_healthy", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			return waitVolumeHealthy(ctx, api(t, w, stalled, done, healthy), act("", w, map[string]string{"name": "v1", "poll_interval": "20ms"}))
		}},
		{"measure_recovery", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			return measureRecovery(ctx, api(t, w, stalled, done, healthy), act("", w, map[string]string{"name": "v1", "poll_interval": "20ms"}))
		}},
		{"measure_rebuild", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			return measureRebuild(ctx, api(t, w, stalled, done, healthy), act("", w, map[string]string{"name": "v1", "poll_interval": "20ms"}))
		}},
		{"kubectl_wait_condition", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			node(t, w, stalled, done, "True")
			a := &tr.ActionContext{Vars: map[string]string{"__kubectl_n": "kubectl"}, Log: quiet}
			p := act("", w, map[string]string{"resource": "pod/p", "condition": "Ready=True"})
			p.Node = "n"
			return kubectlWaitCondition(ctx, a, p)
		}},
		{"kubectl_rollout_status", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			node(t, w, stalled, done, "rolled out")
			a := &tr.ActionContext{Vars: map[string]string{"__kubectl_n": "kubectl"}, Log: quiet}
			p := act("", w, map[string]string{"resource": "deploy/d"})
			p.Node = "n"
			return kubectlRolloutStatus(ctx, a, p)
		}},
		{"poll_shipper_state", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			node(t, w, stalled, done, `[{"path":"/v/v1.blk","shippers":[{"state":"in_sync"}]}]`)
			return pollShipperState(ctx, &tr.ActionContext{Vars: map[string]string{}, Log: quiet},
				act("", w, map[string]string{"host": "h", "port": "1", "expected_state": "in_sync", "poll_interval": "20ms"}))
		}},
		{"wait_role", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			a := act("", w, map[string]string{"role": "primary"})
			a.Target = "t1"
			return waitRole(ctx, ha(t, w, stalled, done), a)
		}},
		{"wait_lsn", 300 * time.Millisecond, func(t *testing.T, ctx context.Context, w time.Duration, stalled bool, done chan struct{}) (map[string]string, error) {
			a := act("", w, map[string]string{"min_lsn": "5"})
			a.Target = "t1"
			return waitLSN(ctx, ha(t, w, stalled, done), a)
		}},
	}
}

// Every migrated wait handler bounds each probe by its within: a probe that
// answers success only after within is not accepted, and a probe that never
// answers does not hold the step past within; either way the handler gives
// up by within with its own outcome, well before the step's cap.
func TestWithinBoundsEveryProbe(t *testing.T) {
	for _, c := range withinCases() {
		for _, stalled := range []bool{false, true} {
			mode := map[bool]string{false: "late success", true: "stalled probe"}[stalled]
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				done := make(chan struct{})
				defer close(done)
				entered := make(chan struct{})
				var once sync.Once
				probeEntered = func() { once.Do(func() { close(entered) }) }
				defer func() { probeEntered = func() {} }()
				ctx, cancel := context.WithTimeout(context.Background(), stepCap)
				defer cancel()
				began := time.Now()
				out, err := c.run(t, ctx, c.within, stalled, done)
				took := time.Since(began)
				// The probe ran (entered before the handler answered): the
				// give-up below is the probe's expiry, not a refusal.
				select {
				case <-entered:
				default:
					t.Fatalf("no probe entered (answer %v, error %v): the expiry is a probe's", out, err)
				}
				if err == nil {
					t.Fatalf("accepted %v after %s: a probe that answers after within (%s) is not a success", out, took, c.within)
				}
				if took > c.within+600*time.Millisecond {
					t.Fatalf("returned after %s (%v): the give-up is within (%s), not the probe's answer or the step's cap", took, err, c.within)
				}
				if ctx.Err() != nil || !strings.Contains(err.Error(), "within") {
					t.Fatalf("error %q (step context %v): the handler's own give-up names within", err, ctx.Err())
				}
			})
		}
	}
}
