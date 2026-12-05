package v3block

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const v11Scenario = "../../scenarios/v3block/v11-upgrade.yaml"

// v11Step is one step of the v11-upgrade scenario as a run with the given
// run vars executes it: its phase and action, in order.
type v11Step struct {
	phase string
	a     tr.Action
}

// v11Steps lists the steps a run with cell and back (every other run var
// at its default) executes: every step whose condition, if any, holds.
func v11Steps(s *tr.Scenario, cell, back string) ([]v11Step, error) {
	vars := map[string]string{}
	for k, v := range s.Env {
		vars[k] = v
	}
	vars["cell"], vars["back"] = cell, back
	var out []v11Step
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if a.When != nil {
				v, ok := vars[a.When.Var]
				if !ok {
					return nil, fmt.Errorf("phase %s: %s conditioned on run var %q, which the scenario does not declare", p.Name, a.Action, a.When.Var)
				}
				if !a.When.Holds(v) {
					continue
				}
			}
			out = append(out, v11Step{p.Name, a})
		}
	}
	return out, nil
}

// v11HolderStart: a start of vol's holder by the new build (an attach of
// vol, or the restart of its process; v1 is blockvolume:0).
func v11HolderStart(a tr.Action, vol string) bool {
	if !strings.HasSuffix(a.Params["check_bin_dir"], "/bin/new") {
		return false
	}
	switch a.Action {
	case "v3_op_attach":
		return a.Params["volume"] == vol
	case "v3_op_restart_holder":
		return vol == "v1" && a.Params["process"] == "blockvolume:0"
	}
	return false
}

func v11Commit(a tr.Action, vol string) bool {
	return (a.Action == "v3_op_cut" || a.Action == "v3_op_snapshot") && a.Params["volume"] == vol
}

// v11FinalizeFindings: gate rows 2 and 3 on the format level (products
// #933, #942): an upgraded cluster stays at level 0 until the finalize, and
// a holder runs the level it attached at. So in the cells clean and
// unclean, with every value of back, a finalize expected ok follows the new
// holder's install and every back=early step, and precedes the version-1
// expectations: for v1 and v2, no commit between the new holder's install
// and the finalize, a start by the new build after the finalize, then the
// first commit after it; the back cell's old-build install follows those
// commits. The gate cell rolling runs no finalize. Each finding names what
// is out of place.
func v11FinalizeFindings(s *tr.Scenario) []string {
	var f []string
	for _, cell := range []string{"clean", "unclean"} {
		for _, back := range []string{"", "after_cut", "early"} {
			name := cell + "/back=" + back
			steps, err := v11Steps(s, cell, back)
			if err != nil {
				return append(f, err.Error())
			}
			newHolder, fin := -1, -1
			for i, st := range steps {
				a := st.a
				if newHolder < 0 && a.Action == "v3_op_install" && a.Params["name"] == "blockvolume" && strings.HasSuffix(a.Params["from"], "/bin/new") {
					newHolder = i
				}
				if fin < 0 && a.Action == "v3_op_finalize_format" && a.Params["expect"] == "" {
					fin = i
				}
			}
			if newHolder < 0 {
				f = append(f, name+": no install of the new holder")
				continue
			}
			if fin < 0 {
				f = append(f, name+": no finalize expected ok: the cluster stays at format level 0 and no HEAD is version 1")
				continue
			}
			if fin < newHolder {
				f = append(f, fmt.Sprintf("%s: the finalize (step %d) before the new holder's install (step %d): an old host is registered", name, fin, newHolder))
			}
			// The simple shape (product #952: the finalize counts only hosts
			// with work or a report): no host retired and no master restart
			// in these cells. v2 is started by the new build before the
			// finalize: the spec's placement of v2 holds a-v2, so #952 still
			// counts a-v2 and refuses the finalize until its process reports.
			v2before := false
			for i, st := range steps {
				a := st.a
				if a.Action == "v3_op_retire_host" {
					f = append(f, fmt.Sprintf("%s: step %d retires host %s: with #952 an idle host does not block the finalize", name, i, a.Params["server"]))
				}
				if i > newHolder && (a.Action == "v3_op_stop_master" || a.Action == "v3_op_restart" && a.Params["process"] == "blockmaster") {
					f = append(f, fmt.Sprintf("%s: step %d (%s) restarts the master after the holder's upgrade: not part of the simple shape", name, i, a.Action))
				}
				if i > newHolder && i < fin && v11HolderStart(a, "v2") {
					v2before = true
				}
			}
			if !v2before {
				f = append(f, name+": v2 not started by the new build before the finalize: a-v2 holds v2's placement and has not reported, so the finalize is refused")
			}
			for i, st := range steps {
				if st.phase == "back-early" && i > fin {
					f = append(f, fmt.Sprintf("%s: back-early step %d (%s) after the finalize (step %d): it runs at level 0", name, i, st.a.Action, fin))
				}
			}
			lastCommit := -1
			for _, vol := range []string{"v1", "v2"} {
				start, commit := -1, -1
				for i := fin + 1; i < len(steps) && commit < 0; i++ {
					if v11HolderStart(steps[i].a, vol) && start < 0 {
						start = i
					}
					if v11Commit(steps[i].a, vol) {
						commit = i
					}
				}
				for i := newHolder; i < fin; i++ {
					if v11Commit(steps[i].a, vol) {
						f = append(f, fmt.Sprintf("%s: %s committed at step %d (%s) between the new holder's install and the finalize: a version-0 commit where version 1 is expected", name, vol, i, steps[i].a.Action))
					}
				}
				switch {
				case commit < 0:
					f = append(f, fmt.Sprintf("%s: no commit of %s after the finalize", name, vol))
				case start < 0 || start > commit:
					f = append(f, fmt.Sprintf("%s: %s's first commit after the finalize (step %d) follows no start by the new build after it: its holder still runs level 0", name, vol, commit))
				}
				if commit > lastCommit {
					lastCommit = commit
				}
			}
			// v1's start at level 1 repeats the cell's stop, so the store
			// upgrade at that attach is the cell's: clean, the seal and move
			// just before it (the start proves a clean stop: the seeded
			// upgrade); unclean, a write after the finalize, then SIGKILL and
			// the relaunch (no clean stop: the compare pass), and a cut of v1
			// at once after the relaunch (only the readiness wait between):
			// the cut the pass holds, typed in_progress, while it runs.
			start := -1
			for i := fin + 1; i < len(steps); i++ {
				if v11HolderStart(steps[i].a, "v1") {
					start = i
					break
				}
			}
			if start > 0 {
				prev := steps[start-1].a
				switch cell {
				case "clean":
					if steps[start].a.Action != "v3_op_attach" || prev.Action != "v3_op_move_same" || prev.Params["volume"] != "v1" {
						f = append(f, fmt.Sprintf("%s: v1's start at level 1 (step %d, %s) does not follow the seal and move of v1: no clean stop, no seeded upgrade", name, start, steps[start].a.Action))
					}
				case "unclean":
					wrote := false
					for i := fin + 1; i < start-1; i++ {
						if steps[i].a.Action == "v3_op_write" && steps[i].a.Params["volume"] == "v1" {
							wrote = true
						}
					}
					if steps[start].a.Action != "v3_op_restart_holder" || prev.Action != "v3_op_kill" || prev.Params["process"] != "blockvolume:0" || !wrote {
						f = append(f, fmt.Sprintf("%s: v1's start at level 1 (step %d, %s) does not follow a write after the finalize and SIGKILL of its holder: no unclean upgrade", name, start, steps[start].a.Action))
					}
					j := start + 1
					for j < len(steps) && steps[j].a.Action == "v3_op_healthy" {
						j++
					}
					if j >= len(steps) || !v11Commit(steps[j].a, "v1") {
						f = append(f, fmt.Sprintf("%s: no cut of v1 at once after its relaunch at level 1 (step %d): no commit the compare pass can hold", name, start))
					}
				}
			}
			if back == "after_cut" {
				for i, st := range steps {
					if st.phase == "back" && st.a.Action == "v3_op_install" && strings.HasSuffix(st.a.Params["from"], "/bin/old") && i < lastCommit {
						f = append(f, fmt.Sprintf("%s: the old build installed at step %d before the version-1 commits (step %d)", name, i, lastCommit))
					}
				}
			}
		}
	}
	steps, err := v11Steps(s, "rolling", "")
	if err != nil {
		return append(f, err.Error())
	}
	for _, st := range steps {
		if st.a.Action == "v3_op_finalize_format" {
			f = append(f, "rolling: a finalize in phase "+st.phase+": row 5 runs before any finalize")
		}
	}
	return f
}

// v11Mutant is the scenario with every step drop selects removed.
func v11Mutant(t *testing.T, drop func(phase string, a tr.Action) bool) *tr.Scenario {
	t.Helper()
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	for i := range s.Phases {
		var keep []tr.Action
		for _, a := range s.Phases[i].Actions {
			if !drop(s.Phases[i].Name, a) {
				keep = append(keep, a)
			}
		}
		s.Phases[i].Actions = keep
	}
	return s
}

// The scenario: every action registered, and the clean and unclean cells
// finalize before their version-1 expectations (v11FinalizeFindings).
func TestV11UpgradeCleanAndUncleanFinalizeBeforeTheVersion1Expectations(t *testing.T) {
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", p.Name, a.Action)
			}
		}
	}
	for _, x := range v11FinalizeFindings(s) {
		t.Error(x)
	}
}

// The controls' red cases, on mutants of the scenario: the clean and
// unclean cells without their finalize; with the finalize but without the
// holders' starts at level 1 after it (the finalize alone leaves each
// running holder at the level it attached at); and a finalize leaked into
// the rolling cell.
func TestV11UpgradeFinalizeControlCatchesItsMutants(t *testing.T) {
	inFinalizePhase := func(phase string) bool { return phase == "finalize-upgrade" }
	cases := []struct {
		name string
		drop func(string, tr.Action) bool
		want string
	}{
		{"no finalize", func(p string, a tr.Action) bool {
			return inFinalizePhase(p) && a.Action == "v3_op_finalize_format"
		}, "no finalize expected ok"},
		{"no start at level 1", func(p string, a tr.Action) bool {
			return inFinalizePhase(p) && (v11HolderStart(a, "v1") || v11HolderStart(a, "v2"))
		}, "follows no start by the new build after it"},
		{"clean: no seal before the start at level 1", func(p string, a tr.Action) bool {
			return inFinalizePhase(p) && a.Action == "v3_op_move_same" && a.Params["volume"] == "v1"
		}, "does not follow the seal and move of v1"},
		{"unclean: no SIGKILL before the relaunch at level 1", func(p string, a tr.Action) bool {
			return inFinalizePhase(p) && a.Action == "v3_op_kill"
		}, "no unclean upgrade"},
		{"unclean: no cut at once after the relaunch", func(p string, a tr.Action) bool {
			return inFinalizePhase(p) && v11Commit(a, "v1")
		}, "no cut of v1 at once after its relaunch"},
		{"v2 not started before the finalize", func() func(string, tr.Action) bool {
			dropped := false
			return func(p string, a tr.Action) bool {
				if !dropped && inFinalizePhase(p) && v11HolderStart(a, "v2") {
					dropped = true
					return true
				}
				return false
			}
		}(), "v2 not started by the new build before the finalize"},
	}
	for _, c := range cases {
		f := v11FinalizeFindings(v11Mutant(t, c.drop))
		hit := 0
		for _, x := range f {
			if strings.Contains(x, c.want) {
				hit++
			}
		}
		if hit == 0 {
			t.Errorf("%s: no finding %q (findings %q)", c.name, c.want, f)
		}
	}
	// A retired idle host in the clean and unclean cells: the shape before
	// #952.
	r := v11Mutant(t, func(string, tr.Action) bool { return false })
	for i := range r.Phases {
		if r.Phases[i].Name == "finalize-upgrade" {
			r.Phases[i].Actions = append([]tr.Action{{Action: "v3_op_retire_host", Node: "host", Params: map[string]string{"server": "b-v1"},
				When: &tr.StepWhen{Var: "cell", In: []string{"clean", "unclean"}}}}, r.Phases[i].Actions...)
		}
	}
	if f := v11FinalizeFindings(r); len(f) != 6 || !strings.Contains(f[0], "retires host b-v1") {
		t.Errorf("a retired host: findings %q", f)
	}
	s := v11Mutant(t, func(string, tr.Action) bool { return false })
	for i := range s.Phases {
		if s.Phases[i].Name == "gate-rolling" {
			s.Phases[i].Actions = append(s.Phases[i].Actions, tr.Action{Action: "v3_op_finalize_format", Node: "host", When: &tr.StepWhen{Var: "cell", Equals: "rolling"}})
		}
	}
	f := v11FinalizeFindings(s)
	if len(f) != 1 || !strings.Contains(f[0], "rolling: a finalize") {
		t.Errorf("a finalize in the rolling cell: findings %q", f)
	}
}

// v11UntypedGateMoves lists the forced moves of the gate cells (rows 5 and
// 6) that do not ask for the typed answer: the rows judge only typed fields
// (product #939: force-move --json carries the master's typed reason), so
// each sends --json on the move and the dry run alike (typed_answer all).
func v11UntypedGateMoves(s *tr.Scenario) []string {
	var out []string
	for _, p := range s.Phases {
		if p.Name != "gate-rolling" && p.Name != "gate-finalize" {
			continue
		}
		for i, a := range p.Actions {
			if a.Action == "v3_op_force_move" && a.Params["typed_answer"] != "all" {
				out = append(out, fmt.Sprintf("%s[%d] (dry_run %s): typed_answer %q", p.Name, i, a.Params["dry_run"], a.Params["typed_answer"]))
			}
		}
	}
	return out
}

func TestV11GateCellsAskForTypedAnswers(t *testing.T) {
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range v11UntypedGateMoves(s) {
		t.Error(x)
	}
	// Red: the same scenario with the typed answer dropped from one move.
	m := v11Mutant(t, func(string, tr.Action) bool { return false })
	for i := range m.Phases {
		for j := range m.Phases[i].Actions {
			if m.Phases[i].Name == "gate-rolling" && m.Phases[i].Actions[j].Action == "v3_op_force_move" {
				delete(m.Phases[i].Actions[j].Params, "typed_answer")
			}
		}
	}
	if len(v11UntypedGateMoves(m)) != 3 {
		t.Errorf("a gate move without its typed answer not caught: %q", v11UntypedGateMoves(m))
	}
}

// Every volume a run writes is read afterwards (C1: a write never read is
// unjudged), in every cell and back value.
func TestV11EveryWriteIsReadAfterwards(t *testing.T) {
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	for _, cell := range []string{"clean", "unclean", "rolling", "finalize"} {
		for _, back := range []string{"", "after_cut", "early"} {
			steps, err := v11Steps(s, cell, back)
			if err != nil {
				t.Fatal(err)
			}
			for i, st := range steps {
				if st.a.Action != "v3_op_write" {
					continue
				}
				vol, read := st.a.Params["volume"], false
				for _, later := range steps[i+1:] {
					if later.a.Action == "v3_op_read" && later.a.Params["volume"] == vol {
						read = true
						break
					}
				}
				if !read {
					t.Errorf("%s/back=%s: %s written at step %d (phase %s), never read afterwards", cell, back, vol, i, st.phase)
				}
			}
		}
	}
}

// The refusals the model makes certain are declared (C0 judges an
// undeclared refusal a violation): in the back phase the old holder on the
// v1.1 store exits at once (the store marker), so the kill after its starts
// finds nothing; in the finalize cell the dry run comes while v1's lease is
// alive (the barrier).
func TestV11CertainRefusalsAreDeclared(t *testing.T) {
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, p := range s.Phases {
		oldRestarts := 0
		for i, a := range p.Actions {
			if p.Name == "back" && a.Action == "v3_op_restart_holder" && strings.HasSuffix(a.Params["check_bin_dir"], "/bin/old") {
				oldRestarts++
			}
			if p.Name == "back" && a.Action == "v3_op_kill" && oldRestarts > 0 {
				found["back kill"] = true
				if a.Params["expect"] != "refused" {
					t.Errorf("back[%d]: the kill after the old holder's starts declares no refusal (expect %q)", i, a.Params["expect"])
				}
			}
			if p.Name == "gate-finalize" && a.Action == "v3_op_force_move" && a.Params["dry_run"] == "true" {
				found["finalize dry run"] = true
				if a.Params["expect"] != "refused" {
					t.Errorf("gate-finalize[%d]: the dry run declares no refusal (expect %q)", i, a.Params["expect"])
				}
			}
		}
	}
	for _, k := range []string{"back kill", "finalize dry run"} {
		if !found[k] {
			t.Errorf("no %s step", k)
		}
	}
}

// DUR is judged exactly in the runs that kill a holder (its precondition: a
// kill of a holder or an unflushed write; the clean stop and the finalize
// cell have neither): the judge's per-run checker set, chosen by cell and
// back when the checkers run var is empty, names DUR iff the run's steps
// kill a holder; UP and C0, C1 always.
func TestV11JudgeNamesDURExactlyWhereAHolderIsKilled(t *testing.T) {
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if s.Env["checkers"] != "" {
		t.Fatalf("checkers run var %q: empty selects the run's own set", s.Env["checkers"])
	}
	var judge string
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if a.Action == "exec" && strings.Contains(a.Params["cmd"], "--checkers") {
				judge = a.Params["cmd"]
			}
		}
	}
	m := regexp.MustCompile(`case "\$CELL/\$BACK" in ([^)]*)\) C=C0,C1,UP ;; \*\) C=C0,C1,DUR,UP ;; esac`).FindStringSubmatch(judge)
	if m == nil {
		t.Fatalf("the judge chooses no per-run checker set: %q", judge)
	}
	noDUR := strings.Split(m[1], "|")
	for _, cell := range []string{"clean", "unclean", "rolling", "finalize"} {
		for _, back := range []string{"", "after_cut", "early"} {
			steps, err := v11Steps(s, cell, back)
			if err != nil {
				t.Fatal(err)
			}
			kills := false
			for _, st := range steps {
				if (st.a.Action == "v3_op_kill" || st.a.Action == "v3_op_kill_term") && strings.HasPrefix(st.a.Params["process"], "blockvolume") {
					kills = true
				}
			}
			dur := true
			for _, pat := range noDUR {
				if ok, _ := path.Match(pat, cell+"/"+back); ok {
					dur = false
				}
			}
			if dur != kills {
				t.Errorf("%s/back=%s: DUR judged %v, a holder killed %v", cell, back, dur, kills)
			}
		}
	}
}

// In the rolling cell every attach of a volume lands on a host that volume
// has not run on, unless right after the seal and move to its own host
// (move_same: the same local root, its claim continuing): a planned move
// away and back leaves the returning host a local root from an earlier
// claim, which the layout start refuses by design (a fresh root is the
// cure), so the old build would never be shown serving the new build's
// commit (row 5).
func TestV11RollingAttachesOnlyOnFreshHosts(t *testing.T) {
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := v11Steps(s, "rolling", "")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]map[string]bool{}
	lastOn := map[string]string{}
	for i, st := range steps {
		a := st.a
		vol := a.Params["volume"]
		switch a.Action {
		case "v3_op_move_same":
			lastOn[vol] = "move_same"
		case "v3_op_attach":
			host := a.Params["host"]
			if host == "" {
				host = "0"
			}
			if used[vol] == nil {
				used[vol] = map[string]bool{}
			}
			if used[vol][host] && lastOn[vol] != "move_same" {
				t.Errorf("rolling step %d (phase %s): %s attached again on host %s, which it ran on before, with no move_same: a local root from an earlier claim", i, st.phase, vol, host)
			}
			used[vol][host] = true
			lastOn[vol] = "attach"
		default:
			if vol != "" && a.Action != "v3_op_observe" && a.Action != "v3_op_read" {
				lastOn[vol] = a.Action
			}
		}
	}
}

// The finalize cell's ok finalize comes past the master's freshness window
// after the last old-build holder ended (a process holding a volume
// blocks while its level-0 report is fresh; product finalizeCheck), by a
// declared wait, and retires no host (a host the volume moved away from is
// still counted as holding it, so its retire is refused): the step just
// before the first finalize expected ok is the wait, and the wait's run var
// exceeds the master's default window (blockmaster --freshness-window,
// 30 s; the scenario sets no flag).
func TestV11FinalizeCellWaitsOutTheFreshnessWindow(t *testing.T) {
	s, err := tr.ParseFile(v11Scenario)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := v11Steps(s, "finalize", "")
	if err != nil {
		t.Fatal(err)
	}
	fin := -1
	for i, st := range steps {
		if st.phase == "gate-finalize" && st.a.Action == "v3_op_retire_host" {
			t.Errorf("gate-finalize step %d retires %s", i, st.a.Params["server"])
		}
		if fin < 0 && st.a.Action == "v3_op_finalize_format" && st.a.Params["expect"] == "" {
			fin = i
		}
	}
	if fin < 1 {
		t.Fatal("no finalize expected ok in the finalize cell")
	}
	prev := steps[fin-1].a
	if prev.Action != "exec" || strings.TrimSpace(prev.Params["cmd"]) != "sleep {{ freshness_wait_seconds }}" {
		t.Errorf("the step before the ok finalize is %s %q, not the wait past the freshness window", prev.Action, prev.Params["cmd"])
	}
	if w, err := strconv.Atoi(s.Env["freshness_wait_seconds"]); err != nil || w <= 30 {
		t.Errorf("freshness_wait_seconds %q: more than the master's 30 s freshness window", s.Env["freshness_wait_seconds"])
	}
}
