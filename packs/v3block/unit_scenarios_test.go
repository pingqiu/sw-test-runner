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

// A holder cut by v3_op_fault_apply_net may exit; in production its unit
// starts it again RestartSec later. A scenario plays that unit one of two
// ways. Either the runner emulates it (faults.go supervise, run by
// v3_op_healthy, v3_op_restart, v3_op_swap, v3_gen_run, v3_op_host_return),
// or the holders run as transient systemd units with the product unit's
// restart properties (env holder_unit, m0-own.sh spawn --unit). In that case
// the unit restarts them, and v3_unit_restarts (or healthy) reads each
// restart into the history. Some such action has to follow every cut before
// the next cut or the scenario's end. L-6 at seaweedfs 8ac17a92 ran its cuts
// under capacity loads with neither: each cut holder exited 75 once, was
// never started again, and the recovery lines judged a host that met
// ECONNREFUSED.
func unitBearing(a tr.Action, units bool) bool {
	switch a.Action {
	case "v3_op_healthy":
		return true
	case "v3_unit_restarts":
		return units
	case "v3_op_restart", "v3_op_swap", "v3_gen_run", "v3_op_host_return":
		return !units
	}
	return false
}

// cutsWithoutUnit names each holder net cut of the phases with no
// unit-bearing action after it, before the next cut or the end.
func cutsWithoutUnit(phases []tr.Phase, units bool) []string {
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
			case open != "" && unitBearing(a, units):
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
		for _, c := range cutsWithoutUnit(sc.Phases, sc.Env["holder_unit"] != "") {
			bad = append(bad, filepath.Base(f)+": cut at "+c)
		}
	}
	if cuts < 3 {
		t.Fatalf("found %d holder net cuts in the scenarios: the reader is wrong", cuts)
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("holder net cuts with no unit-bearing action before the next cut or the end (an exited holder is never started again, or its restart never read):\n  %s", strings.Join(bad, "\n  "))
	}
}

// The control: a cut under plain loads is found; healthy after the heal
// clears it; a unit read clears it only when the holders run as units, an
// emulating restart only when they do not; a second cut needs its own.
func TestHolderNetCutWithoutTheUnitIsFound(t *testing.T) {
	act := func(name string) tr.Action { return tr.Action{Action: name, Params: map[string]string{}} }
	cut, heal, load := act("v3_op_fault_apply_net"), act("v3_op_fault_restore_net"), act("v3_capacity_load")
	read, restart := act("v3_unit_restarts"), act("v3_op_restart")
	for name, c := range map[string]struct {
		phases []tr.Phase
		units  bool
		want   int
	}{
		"plain loads":              {[]tr.Phase{{Name: "s", Actions: []tr.Action{load, cut, load, heal, load}}}, true, 1},
		"healthy after the heal":   {[]tr.Phase{{Name: "s", Actions: []tr.Action{cut, heal}}, {Name: "e", Actions: []tr.Action{act("v3_op_healthy")}}}, false, 0},
		"unit read, units":         {[]tr.Phase{{Name: "s", Actions: []tr.Action{cut, load, heal, load, read}}}, true, 0},
		"unit read, no units":      {[]tr.Phase{{Name: "s", Actions: []tr.Action{cut, load, heal, load, read}}}, false, 1},
		"emulated restart, units":  {[]tr.Phase{{Name: "s", Actions: []tr.Action{cut, heal, restart}}}, true, 1},
		"second cut uncovered":     {[]tr.Phase{{Name: "a", Actions: []tr.Action{cut, heal, read}}, {Name: "b", Actions: []tr.Action{cut, load, heal}}}, true, 1},
		"read before the cut only": {[]tr.Phase{{Name: "s", Actions: []tr.Action{read, cut, heal}}}, true, 1},
	} {
		if got := cutsWithoutUnit(c.phases, c.units); len(got) != c.want {
			t.Errorf("%s: %v, want %d", name, got, c.want)
		}
	}
}
