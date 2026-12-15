package v3block

import (
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const tmScenario = "../../scenarios/v3block/tm-start-after-move.yaml"

// TM's other branch and the never-started move, which generated runs do not
// exercise (a generated move is always started at once): the targeted
// scenario, on one host, (1) moves v1 cleanly, waits past 65 s on the
// runner's clock (the core sleep step, nothing between the move and the
// start), then attaches v1 on its new host; (2) moves v2 cleanly, never
// attaches it, waits for its lease seen expired (v3_op_await on the
// observation's lease state, started right after the move), then out the
// lapse margin (1.5 x skew + 2 s at the master's default 20 s skew), and
// deletes it. The judge runs TM. The structure only: the run needs a box.
func TestTMScenarioStartsPast65sAndDeletesANeverStartedMove(t *testing.T) {
	s, err := tr.ParseFile(tmScenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterCore(r)
	RegisterPack(r)
	if p := tr.ValidateVars(s, r); len(p) != 0 {
		t.Fatalf("refused at load: %v", p)
	}
	var steps []tr.Action
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", ph.Name, a.Action)
			}
			steps = append(steps, a)
		}
	}
	find := func(from int, ok func(a tr.Action) bool) int {
		for i := max(from, 0); i < len(steps); i++ {
			if ok(steps[i]) {
				return i
			}
		}
		return -1
	}
	is := func(action, vol string) func(a tr.Action) bool {
		return func(a tr.Action) bool { return a.Action == action && a.Params["volume"] == vol }
	}
	sleepOf := func(a tr.Action) time.Duration {
		v := a.Params["duration"]
		if name, ok := strings.CutPrefix(v, "{{"); ok {
			v = s.Env[strings.TrimSpace(strings.TrimSuffix(name, "}}"))]
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("sleep duration %q: %v", a.Params["duration"], err)
		}
		return d
	}

	// (1) v1: create, attach, clean move, a sleep past 65 s, attach on host 1.
	c1 := find(0, is("v3_op_create", "v1"))
	a1 := find(c1, is("v3_op_attach", "v1"))
	m1 := find(a1, is("v3_op_move", "v1"))
	s1 := find(m1, func(a tr.Action) bool { return a.Action == "sleep" })
	b1 := find(m1, is("v3_op_attach", "v1"))
	if c1 < 0 || a1 < 0 || m1 < 0 || s1 < 0 || b1 < 0 || s1 > b1 {
		t.Fatalf("v1: create %d, attach %d, move %d, sleep %d, attach after the move %d: not in that order", c1, a1, m1, s1, b1)
	}
	if steps[b1].Params["host"] != "1" {
		t.Errorf("v1's start after its move is on host %q, want its new host 1", steps[b1].Params["host"])
	}
	var waited time.Duration
	for _, a := range steps[m1+1 : b1] {
		switch {
		case a.Action == "sleep":
			waited += sleepOf(a)
		case a.Params["volume"] == "v1" && a.Action != "v3_op_observe":
			t.Errorf("v1: %s between its move and its start", a.Action)
		}
	}
	if waited <= 65*time.Second {
		t.Errorf("v1: %v slept between the move and the start, want past 65 s (TM's not-before-65-s branch)", waited)
	}

	// (2) v2: create, attach, clean move, never attached again; its lease
	// awaited until seen expired, the lapse margin slept out, then deleted.
	c2 := find(0, is("v3_op_create", "v2"))
	a2 := find(c2, is("v3_op_attach", "v2"))
	m2 := find(a2, is("v3_op_move", "v2"))
	w2 := find(m2, is("v3_op_await", "v2"))
	d2 := find(m2, is("v3_op_delete", "v2"))
	if c2 < 0 || a2 < 0 || m2 < 0 || w2 < 0 || d2 < 0 || w2 > d2 {
		t.Fatalf("v2: create %d, attach %d, move %d, await %d, delete %d: not in that order", c2, a2, m2, w2, d2)
	}
	if b := find(m2, is("v3_op_attach", "v2")); b >= 0 {
		t.Errorf("v2 is attached after its move (step %d): the never-started move is not exercised", b)
	}
	if f := steps[w2].Params["field"]; f != "workspace.lease state" {
		t.Errorf("v2's await reads %q, want the observation's lease state (workspace.lease state)", f)
	}
	for _, a := range steps[m2+1 : w2] {
		if a.Action == "sleep" {
			t.Error("v2: a sleep between its move and its lease await: the await's first try must still read the lease granted")
		}
	}
	var margin time.Duration
	for _, a := range steps[w2+1 : d2] {
		if a.Action == "sleep" {
			margin += sleepOf(a)
		}
	}
	if want := time.Duration(lapseMarginNs(int64(20 * time.Second))); margin < want {
		t.Errorf("v2: %v slept between the lease seen expired and the delete, want at least the lapse margin %v", margin, want)
	}
	// v2's move comes after v1's start: its lease is not lapsing through v1's wait.
	if m2 < b1 {
		t.Errorf("v2 moves (step %d) before v1's start (step %d)", m2, b1)
	}

	// The judge runs TM.
	j := find(0, func(a tr.Action) bool {
		return a.Action == "exec" && strings.Contains(a.Params["cmd"]+a.Params["env.CHECK"], "history_check.py")
	})
	if j < 0 || !strings.Contains(steps[j].Params["cmd"], "--checkers") || !strings.Contains(steps[j].Params["cmd"], "TM") {
		t.Fatalf("no judge step running TM")
	}
}
