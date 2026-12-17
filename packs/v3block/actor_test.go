package v3block

import (
	"context"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// Every invoke a typed operation records carries the actor of the step
// that runs it: the provenance a checker reads to tell the generator's
// requests from a declared other actor's.
func TestAnOperationsInvokeCarriesItsStepsActor(t *testing.T) {
	dev := (&fakeNode{}).on("subsysnqn", ok(oneDevice)).on("skip=", ok(strings.Repeat("a", 64)+"\n"))
	actx, p := deadlineCtx(t, dev)
	actx.Actor = "load"
	if _, err := blockActions.Handler("v3_op_read")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "lbas": "0"}}); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	n := 0
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryInvoke {
			n++
			if r.Actor != "load" {
				t.Fatalf("invoke %+v: actor %q, want load", r, r.Actor)
			}
		}
	}
	if n == 0 {
		t.Fatal("no invoke recorded")
	}
}

// The soak declares who issues what: the generator, the session (its
// volume's steps and the session) and the steady load (its volume's steps,
// the load and the late read), so a checker can prove each request's actor.
func TestTheSoakDeclaresEachStepsActor(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"session-volume": "session", "load-volume": "load", "load-read": "load"}
	soak := map[string]string{"v3_gen_run": "generator", "v3_op_session": "session", "v3_capacity_load": "load"}
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if w, ok := want[ph.Name]; ok && strings.HasPrefix(a.Action, "v3_op_") && a.Params["actor"] != w {
				t.Errorf("phase %s step %s: actor %q, want %q", ph.Name, a.Action, a.Params["actor"], w)
			}
			if w, ok := soak[a.Action]; ok && ph.Name == "soak" && a.Params["actor"] != w {
				t.Errorf("soak step %s: actor %q, want %q", a.Action, a.Params["actor"], w)
			}
		}
	}
}
