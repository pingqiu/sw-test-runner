package actions

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// discoveryProbe answers kubectl's discovery (which kubectl, the k3s
// fallback) late or never, and every other command at once with out. late:
// the discovery answers found (exit 0) w + 300 ms after it starts, whatever
// its context; stalled: it answers only when its context ends (released).
// Every Run is tracked so the test joins it before it restores the seams.
type discoveryProbe struct {
	w       time.Duration
	stalled bool
	out     string
	entered chan struct{}
	once    sync.Once
	wg      sync.WaitGroup
}

func (f *discoveryProbe) Run(ctx context.Context, cmd string) (string, string, int, error) {
	f.wg.Add(1)
	defer f.wg.Done()
	if !strings.HasPrefix(cmd, "which kubectl") && !strings.HasPrefix(cmd, "sudo k3s") {
		return f.out, "", 0, nil
	}
	f.once.Do(func() { close(f.entered) })
	if f.stalled {
		select {
		case <-ctx.Done():
			return "", "", -1, ctx.Err()
		case <-time.After(stepCap + time.Second):
			return "", "", 1, nil
		}
	}
	time.Sleep(f.w + 300*time.Millisecond)
	return "/usr/bin/kubectl", "", 0, nil
}

// kubectl's discovery, uncached, runs under the handler's within: a
// discovery that answers only after within, or never, ends the wait by
// within with the handler's own give-up, in both kubectl wait handlers.
func TestWithinBoundsKubectlDiscovery(t *testing.T) {
	const w = 300 * time.Millisecond
	for _, name := range []string{"kubectl_wait_condition", "kubectl_rollout_status"} {
		for _, stalled := range []bool{false, true} {
			mode := map[bool]string{false: "late discovery", true: "stalled discovery"}[stalled]
			t.Run(name+"/"+mode, func(t *testing.T) {
				f := &discoveryProbe{w: w, stalled: stalled, entered: make(chan struct{})}
				old := probeNode
				probeNode = func(*tr.ActionContext, string) (probeRunner, error) { return f, nil }
				ctx, cancel := context.WithTimeout(context.Background(), stepCap)
				// One teardown: release (end the step's context), join every
				// probe (bounded, else fail stop), then restore the seam.
				s := newSeams(t)
				s.release(cancel)
				s.join(&f.wg)
				s.restore(func() { probeNode = old })
				actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}} // no cached kubectl
				p := map[string]string{"within": w.String()}
				if name == "kubectl_wait_condition" {
					f.out = "True"
					p["resource"], p["condition"] = "pod/p", "Ready=True"
				} else {
					f.out = "rolled out"
					p["resource"] = "deploy/d"
				}
				act := tr.Action{Action: name, Node: "n", Params: p}
				began := time.Now()
				var out map[string]string
				var err error
				if name == "kubectl_wait_condition" {
					out, err = kubectlWaitCondition(ctx, actx, act)
				} else {
					out, err = kubectlRolloutStatus(ctx, actx, act)
				}
				took := time.Since(began)
				select {
				case <-f.entered:
				default:
					t.Fatalf("the discovery never ran (answer %v, error %v)", out, err)
				}
				if err == nil {
					t.Fatalf("accepted %v after %s: a discovery past within ends the wait", out, took)
				}
				if took > w+600*time.Millisecond || ctx.Err() != nil || !strings.Contains(err.Error(), "within") {
					t.Fatalf("returned after %s, error %q: the discovery is bounded by within (%s)", took, err, w)
				}
			})
		}
	}
}
