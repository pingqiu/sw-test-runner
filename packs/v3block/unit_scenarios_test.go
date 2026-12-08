package v3block

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"gopkg.in/yaml.v3"
)

// A holder cut by v3_op_fault_apply_net may exit (in production its unit
// relaunches it RestartSec later), so the runner must play the unit from the
// cut until the volume is judged recovered: some action between the cut and
// the next cut (or the scenario's end) has to relaunch an exited holder. The
// actions that do (faults.go supervise, or their own relaunch):
// v3_op_healthy, v3_op_restart, v3_op_swap, v3_gen_run (a fault run),
// v3_op_host_return, and v3_capacity_load with supervise "true". L-6 at
// seaweedfs 8ac17a92 ran its cuts under capacity loads with none of these:
// each cut holder exited 75 once, was never relaunched, and the recovery
// lines judged a host that met ECONNREFUSED.
func unitBearing(a tr.Action) bool {
	switch a.Action {
	case "v3_op_healthy", "v3_op_restart", "v3_op_swap", "v3_gen_run", "v3_op_host_return":
		return true
	case "v3_capacity_load":
		return a.Params["supervise"] == "true"
	}
	return false
}

// cutsWithoutUnit names each holder net cut of the phases with no
// unit-bearing action after it, before the next cut or the end.
func cutsWithoutUnit(phases []tr.Phase) []string {
	var bad []string
	open := ""
	for _, p := range phases {
		for i, a := range p.Actions {
			switch {
			case a.Action == "v3_op_fault_apply_net":
				if open != "" {
					bad = append(bad, open)
				}
				open = p.Name + "#" + strconv.Itoa(i)
			case open != "" && unitBearing(a):
				open = ""
			}
		}
	}
	if open != "" {
		bad = append(bad, open)
	}
	return bad
}

func TestEveryHolderNetCutRunsTheUnit(t *testing.T) {
	files, err := filepath.Glob("../../scenarios/v3block/*.yaml")
	if err != nil || len(files) < 10 {
		t.Fatalf("found %d scenario files (%v): the glob is wrong", len(files), err)
	}
	cuts := 0
	var bad []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var sc tr.Scenario
		if err := yaml.Unmarshal(raw, &sc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, p := range sc.Phases {
			for _, a := range p.Actions {
				if a.Action == "v3_op_fault_apply_net" {
					cuts++
				}
			}
		}
		for _, c := range cutsWithoutUnit(sc.Phases) {
			bad = append(bad, filepath.Base(f)+": cut at "+c)
		}
	}
	if cuts < 3 {
		t.Fatalf("found %d holder net cuts in the scenarios: the reader is wrong", cuts)
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("holder net cuts with no unit-bearing action before the next cut or the end (an exited holder is never relaunched):\n  %s", strings.Join(bad, "\n  "))
	}
}

// The control: a cut under plain loads is found; healthy after the heal, or
// a supervising load, clears it; a second cut needs its own.
func TestHolderNetCutWithoutTheUnitIsFound(t *testing.T) {
	act := func(name string, kv ...string) tr.Action {
		a := tr.Action{Action: name, Params: map[string]string{}}
		for i := 0; i+1 < len(kv); i += 2 {
			a.Params[kv[i]] = kv[i+1]
		}
		return a
	}
	cut, heal := act("v3_op_fault_apply_net"), act("v3_op_fault_restore_net")
	load, sload := act("v3_capacity_load"), act("v3_capacity_load", "supervise", "true")
	for name, c := range map[string]struct {
		phases []tr.Phase
		want   int
	}{
		"plain loads":            {[]tr.Phase{{Name: "s", Actions: []tr.Action{load, cut, load, heal, load}}}, 1},
		"healthy after the heal": {[]tr.Phase{{Name: "s", Actions: []tr.Action{cut, heal}}, {Name: "e", Actions: []tr.Action{act("v3_op_healthy")}}}, 0},
		"supervising loads":      {[]tr.Phase{{Name: "s", Actions: []tr.Action{sload, cut, sload, heal, sload}}}, 0},
		"second cut uncovered":   {[]tr.Phase{{Name: "a", Actions: []tr.Action{cut, sload, heal}}, {Name: "b", Actions: []tr.Action{cut, load, heal}}}, 1},
		"supervise not true":     {[]tr.Phase{{Name: "s", Actions: []tr.Action{cut, act("v3_capacity_load", "supervise", "false"), heal}}}, 1},
	} {
		if got := cutsWithoutUnit(c.phases); len(got) != c.want {
			t.Errorf("%s: %v, want %d", name, got, c.want)
		}
	}
}
