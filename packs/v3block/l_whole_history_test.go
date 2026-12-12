package v3block

import (
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// lPrecondition is the precondition C0's refusal rule and C1 need and an L
// run's concurrent history does not hold (checkers/test_l_whole_history.py).
const lPrecondition = "concurrent history: one-at-a-time precondition"

// An L run judges its whole history by C0's structural subset (C0S) only,
// and writes C0 and C1 not applicable with the precondition named: the
// data is the overload judge's L1 on the probe view, the load's answers its
// L3. The flags are the ones the Python controls run.
func TestLScenariosJudgeTheWholeHistoryStructurally(t *testing.T) {
	want := `--checkers "{{ checkers }}" --not-applicable "C0=$NA" --not-applicable "C1=$NA"`
	for _, path := range []string{l6Scenario, l7Scenario, l8Scenario} {
		s, err := tr.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if s.Env["checkers"] != "C0S" {
			t.Errorf("%s: checkers %q, want C0S", path, s.Env["checkers"])
		}
		n := 0
		for _, ph := range s.Phases {
			for _, a := range ph.Actions {
				if !strings.HasSuffix(a.Params["env.CHECK"], "/checkers/history_check.py") {
					continue
				}
				n++
				if a.Params["env.NA"] != lPrecondition {
					t.Errorf("%s: phase %s history_check env.NA %q, want %q", path, ph.Name, a.Params["env.NA"], lPrecondition)
				}
				if !strings.HasSuffix(a.Params["cmd"], want) {
					t.Errorf("%s: phase %s history_check cmd %q, want it to end %q", path, ph.Name, a.Params["cmd"], want)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s: %d history_check execs, want 1", path, n)
		}
	}
}
