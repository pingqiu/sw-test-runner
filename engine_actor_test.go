package testrunner

import (
	"context"
	"sync"
	"testing"
	"time"
)

// A step's declared actor (its "actor" param) is the actor of everything
// the step records: the engine hands it to the step's context, for a
// sequential step and for each parallel one, and a step with none has none.
func TestTheEngineGivesEachStepItsDeclaredActor(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	registry := NewRegistry()
	registry.RegisterFunc("note", TierCore, func(_ context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		seen[act.Params["id"]] = actx.Actor
		return nil, nil
	})
	scenario := &Scenario{Name: "actors", Timeout: Duration{5 * time.Second}, Phases: []Phase{
		{Name: "seq", Actions: []Action{
			{Action: "note", Params: map[string]string{"id": "s1", "actor": "session"}},
			{Action: "note", Params: map[string]string{"id": "s2"}},
		}},
		{Name: "par", Parallel: true, Actions: []Action{
			{Action: "note", Params: map[string]string{"id": "p1", "actor": "generator"}},
			{Action: "note", Params: map[string]string{"id": "p2", "actor": "load"}},
			{Action: "note", Params: map[string]string{"id": "p3"}},
		}},
	}}
	actx := &ActionContext{Scenario: scenario, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if r := NewEngine(registry, nil).Run(context.Background(), scenario, actx); r.Status != StatusPass {
		t.Fatalf("status %s", r.Status)
	}
	want := map[string]string{"s1": "session", "s2": "", "p1": "generator", "p2": "load", "p3": ""}
	for id, a := range want {
		if seen[id] != a {
			t.Errorf("step %s: actor %q, want %q", id, seen[id], a)
		}
	}
	if actx.Actor != "" {
		t.Errorf("the run's context keeps actor %q after its steps", actx.Actor)
	}
}
