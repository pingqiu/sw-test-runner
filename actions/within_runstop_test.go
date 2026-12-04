package actions

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/infra"
)

// An unjoined probe stops the run: a wait handler that could not join its
// probe (it ignored its release past the grace) fails its step whatever
// its ignore_error, and the run stops (no later step of its phase, no
// later normal phase) and FAILs. So steps of uncooperative probes cannot
// pile up unjoined workers across actions: one per action of the stopping
// phase at most, the always phases still run.
func TestWithinUnjoinedProbeStopsTheRun(t *testing.T) {
	g := probeJoinGrace
	probeJoinGrace = 300 * time.Millisecond
	newSeams(t).restore(func() { probeJoinGrace = g })
	wait := func(parallel bool) *tr.Scenario {
		step := tr.Action{Action: "wait_role", Target: "t1", IgnoreError: true, Params: map[string]string{"role": "primary", "within": "200ms"}}
		work := tr.Phase{Name: "work", Parallel: parallel, Actions: []tr.Action{step, step}}
		later := tr.Phase{Name: "later", Actions: []tr.Action{step}}
		cleanup := tr.Phase{Name: "cleanup", Always: true, Actions: []tr.Action{{Action: "mark"}}}
		return &tr.Scenario{Name: "unjoined", Phases: []tr.Phase{work, later, cleanup}}
	}
	for name, parallel := range map[string]bool{"sequential, ignore_error": false, "parallel, ignore_error": true} {
		t.Run(name, func(t *testing.T) {
			f := &ownedProbe{ignore: true, release: make(chan struct{})}
			installOwned(t, f)
			var marks atomic.Int32
			registry := tr.NewRegistry()
			RegisterBlockActions(registry)
			registry.Register("mark", tr.TierCore, tr.ActionHandlerFunc(func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
				marks.Add(1)
				return nil, nil
			}))
			s := wait(parallel)
			actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{}, Targets: map[string]tr.TargetRunner{"t1": &infra.HATarget{}}, Log: func(string, ...interface{}) {}}
			r := tr.NewEngine(registry, nil).Run(context.Background(), s, actx)
			want := map[bool]int64{false: 1, true: 2}[parallel] // the stopping phase's actions that ran
			if r.Status != tr.StatusFail || !strings.Contains(r.Error, "outlived its within") {
				t.Errorf("status %s error %q: an unjoined probe stops the run, whatever ignore_error", r.Status, r.Error)
			}
			if n := f.calls.Load(); n != want {
				t.Errorf("%d probe(s) dispatched, want %d: no step after the stop", n, want)
			}
			if n := f.live.Load(); n > want {
				t.Errorf("%d unjoined probe(s) live: they piled up across actions", n)
			}
			if marks.Load() != 1 {
				t.Errorf("the always phase ran %d time(s), want 1", marks.Load())
			}
		})
	}
}
