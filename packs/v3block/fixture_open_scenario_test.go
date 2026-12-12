package v3block

import (
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const fixtureOpenScenario = "../../scenarios/v3block/fixture-open.yaml"

// fixtureOpenChanges are the actions that would change the fixture's image
// or its volume set: the open gate runs none of them.
var fixtureOpenChanges = []string{"v3_op_write", "v3_op_fill", "v3_op_snapshot", "v3_op_snapshot_delete", "v3_op_restore",
	"v3_op_delete", "v3_op_create", "v3_op_release", "v3_op_move", "v3_op_move_same", "v3_op_force_move"}

// changesTheFixture names the scenario's actions that change the image.
func changesTheFixture(s *tr.Scenario) []string {
	var out []string
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if slices.Contains(fixtureOpenChanges, a.Action) {
				out = append(out, p.Name+"/"+a.Action)
			}
		}
	}
	return out
}

// The open gate's phases, actions and vars: every action registered, the
// teardown and judge always run, the run loads with the fixture and both
// checkouts and is refused without build_srcs; no action changes the
// fixture (red control: a write added is caught).
func TestFixtureOpenScenarioLoadsAndChangesNothing(t *testing.T) {
	s, err := tr.ParseFile(fixtureOpenScenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	var phases []string
	for _, p := range s.Phases {
		phases = append(phases, p.Name)
		if p.Always != (p.Name == "teardown" || p.Name == "judge") {
			t.Errorf("phase %s: always=%v", p.Name, p.Always)
		}
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", p.Name, a.Action)
			}
		}
	}
	if want := []string{"build", "store", "master", "open-new", "back-to-old", "teardown", "judge"}; !slices.Equal(phases, want) {
		t.Errorf("phases %v, want %v", phases, want)
	}
	load := func(edit func(map[string]string)) []error {
		s, err := tr.ParseFile(fixtureOpenScenario)
		if err != nil {
			t.Fatal(err)
		}
		s.Env["product_src_old"], s.Env["product_src_new"], s.Env["fixture_work"] = "/src/old", "/src/new", "/fix"
		edit(s.Env)
		return tr.ValidateVars(s, r)
	}
	if errs := load(func(map[string]string) {}); len(errs) != 0 {
		t.Fatalf("the run with the fixture and both checkouts is refused: %v", errs)
	}
	if errs := load(func(env map[string]string) { delete(env, "build_srcs") }); !strings.Contains(fmt.Sprint(errs), "unset or empty") {
		t.Errorf("no build_srcs: %v", errs)
	}
	if got := changesTheFixture(s); len(got) != 0 {
		t.Errorf("actions that change the fixture: %v", got)
	}
	red := *s
	red.Phases = append(slices.Clone(s.Phases), tr.Phase{Name: "red", Actions: []tr.Action{{Action: "v3_op_write"}}})
	if got := changesTheFixture(&red); !slices.Equal(got, []string{"red/v3_op_write"}) {
		t.Fatalf("red control: a write added is not caught: %v", got)
	}
}

// The builds in the gate's order: bin/host starts as the candidate and the
// holder attaches checked against bin/new; then the holder and the master
// stop, the three release binaries are installed from bin/old BEFORE the
// master's swap and the holder's restart, both checked against bin/old. The
// reads and verify run on each build, and the HEAD check after each.
func fixtureOpenSequence(t *testing.T, legs string) []string {
	t.Helper()
	s, err := tr.ParseFile(fixtureOpenScenario)
	if err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if a.When != nil && a.When.Var == "legs" && a.When.Equals != legs {
				continue
			}
			step := a.Action
			switch a.Action {
			case "v3_op_attach", "v3_op_swap", "v3_op_restart_holder":
				step += "@" + strings.TrimPrefix(a.Params["check_bin_dir"], "{{ work }}/bin/")
			case "v3_op_install":
				step += ":" + a.Params["name"] + "@" + strings.TrimPrefix(a.Params["from"], "{{ work }}/bin/")
			case "exec":
				switch {
				case strings.Contains(a.Params["cmd"], `cmp -s "$WORK/cluster-spec.yaml" "$FIX/cluster-spec.yaml"`):
					step = "spec=fixture"
				case strings.Contains(a.Params["env.CHECK"], "head-v10-check.py"):
					step = "head-check"
				case strings.Contains(a.Params["cmd"], `cp "$WORK/bin/$first/$b" "$WORK/bin/host/$b"`):
					step = "host=first"
				default:
					continue
				}
			case "v3_op_observe", "v3_history_end", "collect_path", "v3_run_plan", "v3_run_header":
				continue
			}
			seq = append(seq, p.Name+":"+step)
		}
	}
	return seq
}

func TestFixtureOpenScenarioOpensOnTheCandidateThenTheRelease(t *testing.T) {
	seq := fixtureOpenSequence(t, "both")
	want := []string{
		"build:host=first",
		"master:v3_op_spec", "master:spec=fixture",
		"open-new:v3_op_attach@new", "open-new:v3_op_read", "open-new:v3_op_verify", "open-new:v3_op_cut", "open-new:head-check",
		"back-to-old:v3_op_kill_term", "back-to-old:v3_op_stop_master",
		"back-to-old:v3_op_install:blockmaster@old", "back-to-old:v3_op_install:blockvolume@old", "back-to-old:v3_op_install:sw-block@old",
		"back-to-old:v3_op_swap@old", "back-to-old:v3_op_restart_holder@old",
		"back-to-old:v3_op_read", "back-to-old:v3_op_verify", "back-to-old:head-check",
	}
	if !slices.Equal(seq, want) {
		t.Errorf("order:\n got %v\nwant %v", seq, want)
	}
}

// Every exec command parses under POSIX sh (the engine runs them with sh).
func TestFixtureOpenExecCommandsRunUnderPOSIXSh(t *testing.T) {
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("no dash: the POSIX parse is checked on Linux")
	}
	s, err := tr.ParseFile(fixtureOpenScenario)
	if err != nil {
		t.Fatal(err)
	}
	vars := regexp.MustCompile(`\{\{ *[a-z_]+ *\}\}`)
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if a.Action != "exec" {
				continue
			}
			if out, err := exec.Command(dash, "-n", "-c", vars.ReplaceAllString(a.Params["cmd"], "X")).CombinedOutput(); err != nil {
				t.Errorf("phase %s: exec does not parse under sh: %v: %s", p.Name, err, out)
			}
		}
	}
}

// legs=old runs the release leg alone, on a HEAD a candidate leg already
// wrote: bin/host starts as the release, no candidate step and no swap runs,
// the release's holder attaches checked against bin/old, then the reads,
// the verify and the HEAD check.
func TestFixtureOpenScenarioRunsTheReleaseLegAlone(t *testing.T) {
	seq := fixtureOpenSequence(t, "old")
	want := []string{
		"build:host=first",
		"master:v3_op_spec", "master:spec=fixture",
		"back-to-old:v3_op_attach@old",
		"back-to-old:v3_op_read", "back-to-old:v3_op_verify", "back-to-old:head-check",
	}
	if !slices.Equal(seq, want) {
		t.Errorf("order:\n got %v\nwant %v", seq, want)
	}
}
