package testrunner

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pingqiu/sw-test-runner/childcg"
	"github.com/pingqiu/sw-test-runner/infra"
)

// Review round 6 (finding 2): a command's leaf whose end fails is a run
// stop even when the caller's context has already ended. The native node
// adapter is called with an ended context; the command's leaf end (an
// injected leaf maker) answers a RunStopError. The step FAILs as stopped
// whatever its ignore_error: no later normal action starts, the always
// phase still runs. Nothing is started: PATH holds no shell.
func TestEngine_LeafEndStopSurvivesAnEndedCaller(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var ends atomic.Int32
	childcg.Set(func() (*childcg.Leaf, error) {
		return &childcg.Leaf{FD: -1, End: func() error {
			ends.Add(1)
			return &RunStopError{Err: errors.New("the leaf is still populated after its kill")}
		}}, nil
	})
	t.Cleanup(childcg.Clear)
	var marks, cleanups atomic.Int32
	registry := NewRegistry()
	registry.Register("node_run", TierCore, ActionHandlerFunc(func(ctx context.Context, _ *ActionContext, _ Action) (map[string]string, error) {
		ended, cancel := context.WithCancel(ctx)
		cancel()
		_, _, _, err := (&infra.Node{IsNative: true}).Run(ended, "true")
		return nil, err
	}))
	registry.Register("mark", TierCore, ActionHandlerFunc(func(context.Context, *ActionContext, Action) (map[string]string, error) {
		marks.Add(1)
		return nil, nil
	}))
	registry.Register("cleanup", TierCore, ActionHandlerFunc(func(context.Context, *ActionContext, Action) (map[string]string, error) {
		cleanups.Add(1)
		return nil, nil
	}))
	s := &Scenario{Name: "leaf end", Phases: []Phase{
		{Name: "work", Actions: []Action{{Action: "node_run", IgnoreError: true}, {Action: "mark"}}},
		{Name: "later", Actions: []Action{{Action: "mark"}}},
		{Name: "cleanup", Always: true, Actions: []Action{{Action: "cleanup"}}},
	}}
	r := NewEngine(registry, nil).Run(context.Background(), s, &ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
	if ends.Load() != 1 {
		t.Fatalf("the leaf's end ran %d times, want 1", ends.Load())
	}
	a := r.Phases[0].Actions[0]
	if r.Status != StatusFail || a.Status != StatusFail || !a.Stopped || !strings.Contains(a.Error, "still populated") {
		t.Fatalf("run %s, step %s stopped %v, error %q: the leaf end's run stop was dropped behind the ended context", r.Status, a.Status, a.Stopped, a.Error)
	}
	if marks.Load() != 0 || cleanups.Load() != 1 {
		t.Fatalf("%d later normal actions ran (want 0), the always phase ran %d times (want 1)", marks.Load(), cleanups.Load())
	}
}
