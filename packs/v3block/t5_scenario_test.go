package v3block

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const t5Scenario = "../../scenarios/v3block/t5-upgrade.yaml"

// t5CutKill is each interrupted-cut cell's kill: K2 the upgraded holder of
// v1 (blockvolume:0), timed by CurrentCut; S1 the old holder of its own
// volume v4 (blockvolume:3, large enough for a cut that stages for seconds),
// timed by the counters.
var t5CutKill = map[string]struct{ process, trigger, volume string }{
	"K2": {"blockvolume:0", "current", "v1"},
	"S1": {"blockvolume:3", "counters", "v4"},
}

func TestT5InterruptedCutCellsAreWired(t *testing.T) {
	s, err := tr.ParseFile(t5Scenario)
	if err != nil {
		t.Fatal(err)
	}
	for _, cell := range []string{"K2", "S1"} {
		found := false
		for _, p := range s.Phases {
			for _, a := range p.Actions {
				if a.Action == "v3_op_kill_cut" && a.When != nil && a.When.Equals == cell && a.When.Var == "cell" && a.Params["process"] == t5CutKill[cell].process && a.Params["trigger"] == t5CutKill[cell].trigger {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s has no interrupted-cut action", cell)
		}
	}
}

// T5 R9: the upgrade row's skeleton is registered and phased as the row's
// steps and cells (page #717's order: the master, M1, the holders with R1,
// the CLI, C1), the procedures, the cells still to build, then teardown and
// the judge, always.
func TestT5ScenarioActionsRegisteredAndPhases(t *testing.T) {
	s, err := tr.ParseFile(t5Scenario)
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
	want := []string{"build", "store", "master", "setup", "master-upgrade", "M1", "S1", "holders", "R1", "holders-rest", "K2", "cli", "C1", "gate-procedures", "procedures", "D1", "teardown", "judge"}
	var got []string
	for _, p := range s.Phases {
		got = append(got, p.Name)
		if p.Always != (p.Name == "teardown" || p.Name == "judge") {
			t.Errorf("phase %s: always=%v", p.Name, p.Always)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("phases %v, want %v", got, want)
	}
}

// The order the row and page #717 ask for, run through the engine with every
// action stubbed:
//   - setup on the old build, then a snapshot of each volume (page:15-16);
//   - the master: the graceful stop, the binary renamed over bin/host, the
//     same command line started and checked against bin/new;
//   - M1: writes, a snapshot and a restore after the master's swap and
//     BEFORE any holder's;
//   - the holders in place: v1's documented stop, then the blockvolume
//     rename, then the same holder started, checked against bin/new; R1
//     after it (a kill, then a restart checked against bin/new); the others;
//   - the CLI renamed last, before C1's verifies (without --orphans before
//     with) and the restore of a pre-upgrade snapshot;
//   - every typed operation runs from bin/host and names both builds;
//   - teardown and the judge last.
//
// Red controls: the loop interval reaches the master's command line ON
// and is absent OFF; no swap step names bin/old.
func TestT5ScenarioOrderAndBinaries(t *testing.T) {
	for _, c := range []struct{ loop, path, cell string }{{"", "in_place", ""}, {"30s", "in_place", ""}, {"", "seal_return", ""}, {"", "in_place", "K1"}, {"", "in_place", "K2"}, {"", "in_place", "S1"}, {"", "in_place", "K3"}, {"", "in_place", "K4"}, {"", "seal_return", "K4"}, {"", "in_place", "D1"}} {
		loop, path, cell := c.loop, c.path, c.cell
		t.Run("loop="+loop+",path="+path+",cell="+cell, func(t *testing.T) {
			s, err := tr.ParseFile(t5Scenario)
			if err != nil {
				t.Fatal(err)
			}
			s.Env["product_src_old"], s.Env["product_src_new"], s.Env["runner_src"], s.Env["weed"] = "/old", "/new", "/runner", "/bin/weed"
			s.Env["product_loop_interval"], s.Env["holder_path"], s.Env["cell"] = loop, path, cell
			s.Env["bundle_dir"], s.Env["artifacts_dir"], s.Env["run_id"] = "/bundle", "/bundle/artifacts", "run-1"
			var mu sync.Mutex
			var steps, bad, oldSteps []string
			var masterCmd, loopEnv string
			handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
				mu.Lock()
				defer mu.Unlock()
				for k, v := range a.Params {
					if strings.Contains(v, "{{") {
						bad = append(bad, fmt.Sprintf("%s %s=%q", a.Action, k, v))
					}
					if strings.Contains(v, "/bin/old") && a.Action != "exec" {
						// Only D1's mistaken downgrade names the old build:
						// its rename back and the holder's start on it.
						if cell == "D1" && (a.Action == "v3_op_install" || a.Action == "v3_op_restart_holder") {
							oldSteps = append(oldSteps, a.Action)
						} else {
							bad = append(bad, fmt.Sprintf("%s %s names the old build: %q", a.Action, k, v))
						}
					}
				}
				if a.Action == "v3_op_kill_cut" {
					if a.Params["process"] != t5CutKill[cell].process || a.Params["trigger"] != t5CutKill[cell].trigger {
						bad = append(bad, "wrong resolved interrupted-cut process/trigger")
					}
				}
				if strings.HasPrefix(a.Action, "v3_op_") && a.Action != "v3_op_spec" {
					if b := opParam(a, actx, "bin_dir"); b != "/w/bin/host" {
						bad = append(bad, fmt.Sprintf("%s runs from %q, not bin/host", a.Action, b))
					}
					if b := opParam(a, actx, "builds"); b != "/w/bin/old /w/bin/new" {
						bad = append(bad, fmt.Sprintf("%s builds %q", a.Action, b))
					}
				}
				steps = append(steps, strings.Join(strings.Fields(fmt.Sprintf("%s %s %s %s %s %s %s", a.Action, a.Params["volume"], a.Params["process"], a.Params["name"], a.Params["check_bin_dir"], a.Params["target_volume"], a.Params["round"])), " "))
				if a.Action == "exec" && strings.Contains(a.Params["cmd"], " spawn ") && strings.Contains(a.Params["cmd"], "blockmaster") {
					masterCmd, loopEnv = a.Params["cmd"], a.Params["env.LOOP"]
				}
				return map[string]string{"value": "ok"}, nil
			}
			r := tr.NewRegistry()
			for _, name := range []string{"exec", "collect_path", "v3_history_end", "v3_run_plan", "v3_op_spec", "v3_op_create", "v3_op_attach", "v3_op_write", "v3_op_read",
				"v3_op_delete", "v3_op_restart", "v3_op_snapshot", "v3_op_restore", "v3_op_move", "v3_op_observe", "v3_op_stop", "v3_op_stop_master", "v3_op_swap", "v3_op_install", "v3_op_healthy",
				"v3_op_kill_cut", "v3_op_kill", "v3_op_restart_holder", "v3_op_verify", "v3_op_verify_orphans", "v3_op_kill_term", "v3_op_move_same", "v3_op_await", "v3_op_cut", "v3_run_header", "v3_op_release", "v3_op_snapshot_delete", "v3_op_maintenance", "v3_op_kill_starting"} {
				r.RegisterFunc(name, tr.TierCore, handler)
			}
			actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{"work": "/w", "master_port": "1", "weed_filer_grpc_port": "2", "nqn_prefix": "nqn.x-", "holder_base_port": "3",
				"weed_master_port": "4", "weed_master_grpc_port": "5", "weed_volume_port": "6", "weed_volume_grpc_port": "7", "weed_filer_port": "8",
				"slots": "21 31", "listeners": "-/127.0.0.1/1", "netns_name": "cut-x"}, Log: func(string, ...interface{}) {}}
			res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
			if res.Status != tr.StatusPass {
				t.Fatalf("status %s error %q", res.Status, res.Error)
			}
			for _, b := range bad {
				t.Error(b)
			}
			idxFrom := func(prefix string, from int) int {
				for i := from; i < len(steps); i++ {
					if strings.HasPrefix(steps[i], prefix) {
						return i
					}
				}
				t.Fatalf("no step %q from step %d in\n%s", prefix, from, strings.Join(steps, "\n"))
				return -1
			}
			idx := func(prefix string) int { return idxFrom(prefix, 0) }
			for _, o := range [][2]string{
				{"v3_op_restore v2 v3", "v3_op_snapshot v1 pre"},
				{"v3_op_snapshot v3 pre", "v3_op_stop_master"},
				{"v3_op_stop_master", "v3_op_install blockmaster"},
				{"v3_op_install blockmaster", "v3_op_swap blockmaster /w/bin/new"},
				{"v3_op_swap blockmaster /w/bin/new", "v3_op_write v1 m1"},
				{"v3_op_snapshot v2 m1", "v3_op_install blockvolume"},
				{"v3_op_await v1", "v3_op_install blockvolume"},
				{"v3_op_swap blockmaster /w/bin/new", "v3_op_await v1"},
				{"v3_op_kill blockvolume:1", "v3_op_restart_holder blockvolume:1 /w/bin/new"},
				{"v3_op_restart_holder blockvolume:1 /w/bin/new", "v3_op_install sw-block"},
				{"v3_op_install sw-block", "v3_op_verify v1"},
				{"v3_op_verify v3", "v3_op_verify_orphans v1"},
				{"v3_op_verify_orphans v3", "v3_op_restore v2 v6"},
				{"v3_op_read v6", "v3_op_move v1"},
			} {
				if a, b := idx(o[0]), idx(o[1]); a >= b {
					t.Errorf("%q (step %d) is not before %q (step %d)", o[0], a, o[1], b)
				}
			}
			// The holders' path: each holder stopped, then the rename, then
			// started from bin/host checked against bin/new, by holder_path;
			// the other path's steps do not run. Searched after the master's
			// swap: the setup's cuts (the backlog) come before it.
			swap := idx("v3_op_swap blockmaster")
			first, stop, start, others := "v3_op_cut v1", "v3_op_kill_term blockvolume:0", "v3_op_restart_holder blockvolume:0 /w/bin/new", []string{"v3_op_move_same"}
			if path == "seal_return" {
				first, stop, start, others = "v3_op_move_same v1", "v3_op_move_same v1", "v3_op_attach v1 /w/bin/new", []string{"v3_op_kill_term", "v3_op_cut"}
			}
			for _, o := range [][2]string{{"v3_op_restore v2 v5", first}, {first, stop}, {stop, "v3_op_install blockvolume"}, {"v3_op_install blockvolume", start}, {start, "v3_op_kill blockvolume:1"}} {
				if o[0] == o[1] {
					continue
				}
				if a, b := idxFrom(o[0], swap), idxFrom(o[1], idxFrom(o[0], swap)); a > b {
					t.Errorf("%s: %q (step %d) is not before %q (step %d)", path, o[0], a, o[1], b)
				}
			}
			// An unknown cut is placed by the observations right around it
			// (the product reader's place_cut): each cut has an observation
			// of its volume as the step right before and right after it.
			cuts := 0
			for i, st := range steps {
				if f := strings.Fields(st); len(f) == 2 && f[0] == "v3_op_cut" {
					cuts++
					want := "v3_op_observe " + f[1]
					if i == 0 || i == len(steps)-1 || !strings.HasPrefix(steps[i-1], want) || !strings.HasPrefix(steps[i+1], want) {
						t.Errorf("%s: %q (step %d) is not between two observations of its volume", path, st, i)
					}
				}
			}
			// Each holder started on the new build (a restart, or the seal
			// path's attach checked against bin/new) is followed by a
			// healthy point before anything else touches a volume (row step
			// 2, C6), and the released refusal is declared.
			starts := 0
			for i, st := range steps {
				if strings.HasPrefix(st, "v3_op_restart_holder ") || (strings.HasPrefix(st, "v3_op_attach ") && strings.HasSuffix(st, "/w/bin/new")) {
					starts++
					// Other holders started right after it (K4: the host's
					// units at boot) touch no volume; the healthy point
					// follows the last of them.
					j := i + 1
					for j < len(steps) && strings.HasPrefix(st, "v3_op_restart_holder ") && strings.HasPrefix(steps[j], "v3_op_restart_holder ") {
						j++
					}
					if j >= len(steps) || steps[j] != "v3_op_healthy" {
						t.Errorf("%s: %q (step %d) is not followed by a healthy point: %q", path, st, i, steps[min(j, len(steps)-1)])
					}
				}
			}
			if want := map[string]int{"K4": 8, "D1": 5, "K2": 5, "S1": 5}[cell]; starts != max(want, 4) {
				t.Errorf("%s: %d holder starts on the new build, want %d", path, starts, max(want, 4))
			}
			// The first new-build pass of each backlog volume, waited for right
			// after its holder's start on the new build (BL: count 1).
			for _, c := range [][2]string{{"v1", "v3_op_read v1"}, {"v2", "v3_op_read v2"}} {
				m := idxFrom("v3_op_maintenance "+c[0], idx("v3_op_install blockvolume"))
				if !strings.HasPrefix(steps[m-1], c[1]) || steps[m+1] != "v3_op_await "+c[0] || m > idx("v3_op_install sw-block") {
					t.Errorf("%s: %s's first-pass wait is not right after its read-back on the new build: %q", path, c[0], steps[m-1:m+2])
				}
			}
			// C1's wait: after the CLI and before the --orphans verify, each
			// backlog volume's maintenance observed, two waits for a pass, then
			// its store listing.
			for _, v := range []string{"v1", "v2"} {
				m := idxFrom("v3_op_maintenance "+v, idx("v3_op_install sw-block"))
				if steps[m+1] != "v3_op_await "+v || steps[m+2] != "v3_op_await "+v || steps[m+3] != "v3_op_observe "+v || m > idx("v3_op_verify_orphans v1") {
					t.Errorf("%s: C1's wait for %s is not maintenance, await, await, observe before the --orphans verify: %q", path, v, steps[m:m+4])
				}
			}
			// The crash cells: each only in its own run, at its point.
			kills := 0
			for _, st := range steps {
				if strings.HasPrefix(st, "v3_op_kill_starting ") {
					kills++
				}
			}
			switch cell {
			case "K2", "S1":
				k := t5CutKill[cell]
				cut := idx("v3_op_kill_cut " + k.process)
				if steps[cut-1] != "v3_op_observe "+k.volume || steps[cut+1] != "v3_op_observe "+k.volume {
					t.Fatal("cut kill lacks adjacent observations")
				}
				if cut <= idx("v3_op_write "+k.volume+" "+strings.ToLower(cell)) {
					t.Fatal("cut kill did not follow its dirtying write")
				}
				restart := idxFrom("v3_op_restart_holder "+k.process+" /w/bin/new", cut)
				read := idxFrom("v3_op_read "+k.volume, restart)
				if !(cut < restart && restart < read) {
					t.Fatal("cut kill/restart/read order")
				}
				count := 0
				for _, st := range steps {
					if strings.HasPrefix(st, "v3_op_kill_cut") {
						count++
					}
				}
				if count != 1 {
					t.Fatalf("%s: %d cut kills", cell, count)
				}
			case "K1":
				k := idx("v3_op_kill_starting blockmaster")
				if kills != 1 || k <= idx("v3_op_install blockmaster") || k >= idx("v3_op_swap blockmaster") {
					t.Errorf("K1: the kill while the new master starts is not once, between its install and its start (%d kills)", kills)
				}
			case "K3":
				k := idx("v3_op_kill_starting blockvolume:0")
				if kills != 1 || k <= idx("v3_op_install blockvolume") || k >= idx("v3_op_restart_holder blockvolume:0") {
					t.Errorf("K3: the kill while the new holder starts is not once, between the rename and its restart (%d kills)", kills)
				}
			case "K4":
				// Every holder of the host killed, mid-way: after v1's holder
				// serves on the new build, before R1; then each restarted.
				from := idxFrom("v3_op_read v1", idx("v3_op_install blockvolume"))
				to := idxFrom("v3_op_restart_holder blockvolume:0", from)
				var killed []string
				for _, st := range steps[from:to] {
					if strings.HasPrefix(st, "v3_op_kill blockvolume:") {
						killed = append(killed, strings.TrimPrefix(st, "v3_op_kill "))
					}
				}
				if strings.Join(killed, " ") != "blockvolume:0 blockvolume:1 blockvolume:2 blockvolume:4" {
					t.Errorf("K4: killed %q between v1's read-back and the restarts", killed)
				}
				// All started again as a boot starts the host's units, then one
				// healthy point: the healthy step is host-wide, so one after
				// each restart waits out its bound on the holders not yet
				// started (the run of 2026-11-28: C6 timed each restart to
				// the last). Red control: a healthy step between restarts.
				for i, want := range []string{"v3_op_restart_holder blockvolume:0", "v3_op_restart_holder blockvolume:1",
					"v3_op_restart_holder blockvolume:2", "v3_op_restart_holder blockvolume:4", "v3_op_healthy"} {
					if !strings.HasPrefix(steps[to+i], want) {
						t.Errorf("K4: step %d is %q, want %q (all holders started again, then one healthy point)", to+i, steps[to+i], want)
					}
				}
				if strings.HasPrefix(steps[to+5], "v3_op_healthy") {
					t.Errorf("K4: a second healthy step after the restarts: %q", steps[to+5])
				}
			case "D1":
				// The mistaken downgrade, after the procedures: v5's holder
				// stopped, the old binary renamed back, the same holder started
				// on it (checked against bin/old), healthy, read back.
				d := idxFrom("v3_op_kill_term blockvolume:4", idx("v3_op_move v2"))
				for i, want := range []string{"v3_op_kill_term blockvolume:4", "v3_op_install blockvolume", "v3_op_restart_holder blockvolume:4 /w/bin/old", "v3_op_healthy", "v3_op_observe v5", "v3_op_read v5"} {
					if !strings.HasPrefix(steps[d+i], want) {
						t.Errorf("D1: step %d is %q, want %q", d+i, steps[d+i], want)
					}
				}
				if strings.Join(oldSteps, " ") != "v3_op_install v3_op_restart_holder" {
					t.Errorf("D1: the steps naming the old build are %q", oldSteps)
				}
			case "":
				if kills != 0 {
					t.Errorf("no cell: %d kills while starting ran", kills)
				}
			}
			if !strings.Contains(strings.Join(steps, "\n"), "v3_op_release v2 v3") {
				t.Errorf("%s: no release of the live restore target (C5's refusal)", path)
			}
			// The setup's four (the backlog by construction) and, in place,
			// one per holder.
			if want := map[string]int{"in_place": 7, "seal_return": 4}[path]; cuts != want {
				t.Errorf("%s: %d cuts, want %d", path, cuts, want)
			}
			for _, st := range steps[swap:] {
				for _, other := range others {
					if strings.HasPrefix(st, other) {
						t.Errorf("%s: the other path's step ran: %q", path, st)
					}
				}
			}
			if !strings.Contains(masterCmd, `"$WORK/bin/host/blockmaster"`) {
				t.Errorf("the master does not start from bin/host: %q", masterCmd)
			}
			if !strings.Contains(masterCmd, `${LOOP:+--lifecycle-product-loop-interval "$LOOP"}`) || loopEnv != loop {
				t.Errorf("the master's loop: env %q, want %q; command %q", loopEnv, loop, masterCmd)
			}
			n := len(steps)
			if !strings.HasPrefix(steps[n-5], "exec") || !strings.HasPrefix(steps[n-4], "v3_history_end") || !strings.HasPrefix(steps[n-1], "exec") {
				t.Errorf("the run does not end with teardown, log collection and the checkers: %q", steps[n-5:])
			}
		})
	}
}

// A run var a step reads must be set at load: the T5 run with its two
// checkouts loads; without them, or without build_srcs (the first real
// run: the master swap's unit read from an unset product_src), it is
// refused at load, naming the step, before any step runs.
func TestT5ScenarioRefusesAnUnsetVarAtLoad(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	load := func(edit func(env map[string]string)) []error {
		s, err := tr.ParseFile(t5Scenario)
		if err != nil {
			t.Fatal(err)
		}
		s.Env["product_src_old"], s.Env["product_src_new"] = "/src/old", "/src/new"
		edit(s.Env)
		return tr.ValidateVars(s, r)
	}
	if errs := load(func(map[string]string) {}); len(errs) != 0 {
		t.Fatalf("the run with both checkouts is refused: %v", errs)
	}
	// Review P2: holder_path and cell are enums, refused at load.
	for _, bad := range [][2]string{{"holder_path", "in-place"}, {"holder_path", ""}, {"cell", "K9"}} {
		errs := load(func(env map[string]string) { env[bad[0]] = bad[1] })
		if !strings.Contains(fmt.Sprint(errs), fmt.Sprintf("env %s=%q is not one of", bad[0], bad[1])) {
			t.Errorf("%s=%q loaded: %v", bad[0], bad[1], errs)
		}
	}
	for name, edit := range map[string]func(map[string]string){
		"no build_srcs (the first run's YAML)": func(env map[string]string) { delete(env, "build_srcs") },
		"the new checkout empty":               func(env map[string]string) { env["product_src_new"] = "" },
		"neither checkout":                     func(env map[string]string) { env["product_src_old"], env["product_src_new"] = "", "" },
	} {
		errs := load(edit)
		if len(errs) == 0 {
			t.Errorf("%s: loaded", name)
			continue
		}
		if !strings.Contains(fmt.Sprint(errs), `(v3_op_swap): a run var it reads is unset or empty`) {
			t.Errorf("%s: %v", name, errs)
		}
	}
}

// T5 judges exactly the row's pass line: the judge runs the checker with
// that set and --only, so no other checker's verdict is written or decides.
func TestT5JudgesExactlyThePassLine(t *testing.T) {
	s, err := tr.ParseFile(t5Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Env["checkers"]; got != "AW,BL,C0,C1,C2,C3,DUR,C5,C6,C7,MO,NB,TM,VF" {
		t.Errorf("checkers %q", got)
	}
	found := false
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "exec" && strings.Contains(a.Params["env.CHECK"], "history_check.py") {
				found = true
				if !strings.Contains(a.Params["cmd"], `--checkers "{{ checkers }}" --only`) {
					t.Errorf("the judge does not restrict to the pass line: %q", a.Params["cmd"])
				}
				// The blocked mechanism stays wired (a checker named there is
				// written, decides nothing, and the summary says the run is
				// not verified by it), and nothing is blocked now: VF (#709)
				// and BL (#737, after #705) are in product main 77bc0fd2.
				// Red control: an entry left behind names its checker.
				if !strings.Contains(a.Params["cmd"], `IFS='|'; for b in $BLOCKED;`) || !strings.Contains(a.Params["cmd"], `--only "$@"`) ||
					a.Params["env.BLOCKED"] != "{{ blocked_checkers }}" || s.Env["blocked_checkers"] != "" {
					t.Errorf("the judge blocks a checker or lost the mechanism: %q, env %q", a.Params["cmd"], s.Env["blocked_checkers"])
				}
			}
		}
	}
	if !found {
		t.Error("no judge step")
	}
}

// exec runs a command under sh -c (actions.prefixEnvVars), which is dash on
// Debian and Ubuntu: every T5 exec command must parse there, and the judge's
// --blocked arguments must come out one per "|"-separated entry, spaces kept.
// Red control: the earlier bash form (B=(), read -ra, <<<) fails dash -n
// ("Syntax error: "(" unexpected", the run of 2026-11-28). Needs dash; a
// system without it (Windows) skips.
func TestT5ExecCommandsRunUnderPOSIXSh(t *testing.T) {
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("no dash: the POSIX parse is checked on Linux")
	}
	s, err := tr.ParseFile(t5Scenario)
	if err != nil {
		t.Fatal(err)
	}
	vars := regexp.MustCompile(`\{\{ *[a-z_]+ *\}\}`)
	parse := func(cmd string) error {
		c := exec.Command(dash, "-n", "-c", cmd)
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return nil
	}
	if parse(`B=(); IFS='|' read -ra E <<< "$BLOCKED"`) == nil {
		t.Fatal("red control: dash parsed the bash form")
	}
	var judge string
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action != "exec" {
				continue
			}
			cmd := vars.ReplaceAllString(a.Params["cmd"], "X")
			if err := parse(cmd); err != nil {
				t.Errorf("phase %s: exec does not parse under sh: %v\n%s", ph.Name, err, a.Params["cmd"])
			}
			if strings.Contains(a.Params["env.CHECK"], "history_check.py") {
				judge = cmd
			}
		}
	}
	if judge == "" {
		t.Fatal("no judge step")
	}
	// The judge's arguments, with python3 a stub that prints them one per line.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "python3"), []byte("#!/bin/sh\nfor a in \"$@\"; do echo \"$a\"; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args := func(blocked string) []string {
		c := exec.Command(dash, "-c", judge)
		c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "BLOCKED="+blocked, "HIST=h", "OUT=o", "CHECK=c")
		out, err := c.Output()
		if err != nil {
			t.Fatalf("judge under sh, BLOCKED %q: %v", blocked, err)
		}
		return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	}
	got := args("VF=verify * #709|BL=a b, #705||")
	i := slices.Index(got, "--only")
	if i < 0 || !slices.Equal(got[i+1:], []string{"--blocked", "VF=verify * #709", "--blocked", "BL=a b, #705"}) {
		t.Errorf("blocked args %q", got)
	}
	got = args("")
	if i := slices.Index(got, "--only"); i < 0 || i != len(got)-1 {
		t.Errorf("no blocked checker, args %q", got)
	}
}

// After the master's restart the healthy point WAITS (K1, gates4 seq 137:
// one look, healthy false, and the run went on while the holders waited
// for their re-grant): the step right after the master's start is
// v3_op_healthy with wait_seconds healthy_wait, and healthy_wait is the
// re-grant plus the start wait of product/checks.json recovery. Every
// other healthy point of the row waits the same. Red control: the step as
// it was (no wait_seconds) is caught.
func TestT5HealthyAfterTheMasterRestartWaitsForTheRegrant(t *testing.T) {
	s, err := tr.ParseFile(t5Scenario)
	if err != nil {
		t.Fatal(err)
	}
	regrant, startWait, err := recoveryTerms()
	if err != nil {
		t.Fatal(err)
	}
	if want := strconv.Itoa(int((regrant + startWait) / time.Second)); s.Env["healthy_wait"] != want {
		t.Fatalf("healthy_wait %q, want the re-grant plus the start wait %s", s.Env["healthy_wait"], want)
	}
	waits := func(a tr.Action) bool {
		return a.Action == "v3_op_healthy" && a.Params["wait_seconds"] == "{{ healthy_wait }}"
	}
	var afterMaster []tr.Action
	healthy := 0
	for _, ph := range s.Phases {
		for i, a := range ph.Actions {
			if a.Action == "v3_op_swap" && a.Params["process"] == "blockmaster" && i+1 < len(ph.Actions) {
				afterMaster = append(afterMaster, ph.Actions[i+1])
			}
			if a.Action == "v3_op_healthy" && a.Params["look"] == "" {
				healthy++
				if !waits(a) {
					t.Errorf("phase %s: a healthy point that does not wait: %v", ph.Name, a.Params)
				}
			}
		}
	}
	if len(afterMaster) != 1 || !waits(afterMaster[0]) {
		t.Fatalf("the step after the master's start: %+v", afterMaster)
	}
	if healthy < 2 {
		t.Fatalf("%d healthy points", healthy)
	}
	if waits(tr.Action{Action: "v3_op_healthy", Params: map[string]string{}}) {
		t.Fatal("red control: a healthy step with no wait_seconds passed")
	}
}

// These are the gate's public scenario/typed-history seams: a new-build
// restore of old data with both isolation directions, successful delete,
// and a guest write and single healthy look inside the recorded outage.
func TestT5PostUpgradeCoverage(t *testing.T) {
	s, err := tr.ParseFile(t5Scenario)
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	oldSnapshot, newCLI, restored := false, false, false
	for _, phase := range s.Phases {
		for _, a := range phase.Actions {
			if phase.Name == "setup" && a.Action == "v3_op_snapshot" && a.Params["volume"] == "v2" && a.Params["name"] == "s1" {
				oldSnapshot = true
			}
			if a.Action == "v3_op_install" && a.Params["name"] == "sw-block" {
				newCLI = oldSnapshot
			}
			if phase.Name == "gate-procedures" && a.Action == "v3_op_restore" && a.Params["volume"] == "v2" && a.Params["snapshot"] == "s1" && a.Params["target_volume"] == "v6" {
				restored = newCLI
			}
		}

		if phase.Name != "gate-procedures" {
			continue
		}
		for _, a := range phase.Actions {
			if a.When != nil {
				continue
			}
			if a.Action == "v3_op_create" && a.Params["volume"] == "v6" && a.Params["expect"] != "refused" {
				t.Error("deleted-name create must declare the refusal")
			}
			steps = append(steps, strings.Join([]string{a.Action, a.Params["volume"], a.Params["target_volume"], a.Params["round"], a.Params["process"], a.Params["look"]}, "|"))
		}
	}
	if !restored {
		t.Error("old-build snapshot is not restored by the new CLI")
	}
	index := func(want string, from int) int {
		for i := from; i < len(steps); i++ {
			if steps[i] == want {
				return i
			}
		}
		t.Errorf("missing gate step %s", want)
		return -1
	}
	ordered := func(wants ...string) {
		last := -1
		for _, want := range wants {
			next := index(want, last+1)
			if next <= last {
				t.Errorf("gate step out of order: %s", want)
			}
			last = next
		}
	}
	ordered("v3_op_restore|v2|v6|||", "v3_op_read|v6||||")
	for _, target := range []string{"v3", "v5", "v6"} {
		ordered("v3_op_write|v2||isolation_source||", "v3_op_read|"+target+"||||", "v3_op_write|"+target+"||isolation_"+target+"||", "v3_op_read|"+target+"||||", "v3_op_read|v2||||")
	}
	ordered("v3_op_stop|v6||||", "v3_op_delete|v6||||", "v3_op_observe|v6||||", "v3_op_create|v6||||", "v3_op_observe|v6||||")
	ordered("v3_op_kill||||blockmaster|", "v3_op_write|v1||master_outage||", "v3_op_healthy|||||single", "v3_op_restart||||blockmaster|")
	for _, name := range []string{"C3", "C7", "MO"} {
		if !slices.Contains(strings.Split(s.Env["checkers"], ","), name) {
			t.Errorf("missing gate checker %s", name)
		}
	}
}
