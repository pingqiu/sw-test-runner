package v3block

import (
	"slices"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// lRatedPhases are the L scenarios' rated steps: the open loop at the base
// rate x 1 and x 2, and (L-8) the declared crash.
var lRatedPhases = []string{"step-1x", "step-2x"}

// lDispatched is the actions a run with env would dispatch in each phase,
// read as the engine reads a step's condition. An action that runs and
// saves a var is taken to save the value its dependents wait for (the
// worst case: a dependent the env does not otherwise rule out runs).
func lDispatched(s *tr.Scenario, env map[string]string) map[string][]string {
	vars := map[string]string{}
	for k, v := range s.Env {
		vars[k] = v
	}
	for k, v := range env {
		vars[k] = v
	}
	waited := map[string]string{} // a saved var -> the value a condition waits for
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.When != nil && a.When.In == nil {
				waited[a.When.Var] = a.When.Equals
			}
		}
	}
	out := map[string][]string{}
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.When != nil && !a.When.Holds(vars[a.When.Var]) {
				continue
			}
			out[ph.Name] = append(out[ph.Name], a.Action)
			if a.SaveAs != "" {
				vars[a.SaveAs] = waited[a.SaveAs]
			}
		}
	}
	return out
}

// steps=baseline runs the baseline only: the measured rate a recorded_rate
// is the median of (Q3), without the rated steps' load, add or crash. The
// setup, the baseline, every step's end, the series and the judge run as in
// a full run; the judge's 1x and 2x lines then read no window (UNKNOWN).
// steps=all (the default) dispatches what the scenario dispatched before
// the knob.
func TestLScenariosRunTheBaselineOnly(t *testing.T) {
	for _, path := range []string{l7Scenario, l8Scenario} {
		s, err := tr.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if s.Env["steps"] != "all" || !slices.Equal(s.EnvEnums["steps"], []string{"all", "baseline"}) {
			t.Errorf("%s: steps %q enum %q, want default all, one of [all baseline]", path, s.Env["steps"], s.EnvEnums["steps"])
			continue
		}
		all := lDispatched(s, map[string]string{"steps": "all"})
		base := lDispatched(s, map[string]string{"steps": "baseline"})
		for _, ph := range lRatedPhases {
			if len(all[ph]) == 0 {
				t.Errorf("%s: steps=all dispatches nothing in %s", path, ph)
			}
			if len(base[ph]) != 0 {
				t.Errorf("%s: steps=baseline still dispatches %v in %s", path, base[ph], ph)
			}
		}
		for _, ph := range s.Phases {
			if slices.Contains(lRatedPhases, ph.Name) {
				continue
			}
			if !slices.Equal(all[ph.Name], base[ph.Name]) {
				t.Errorf("%s: phase %s dispatches %v with steps=baseline, %v with steps=all; only the rated steps may differ", path, ph.Name, base[ph.Name], all[ph.Name])
			}
			for _, a := range ph.Actions {
				if a.When != nil && a.When.Var == "steps" {
					t.Errorf("%s: phase %s gates %s on steps; only the rated steps may", path, ph.Name, a.Action)
				}
			}
		}
	}
}
