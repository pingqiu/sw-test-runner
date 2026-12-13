package v3block

import (
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const masterRestartScenario = "../../scenarios/v3block/master-restart-scale.yaml"

// liveIn is the when-set of live volume k (1..8): it runs when live >= k.
func liveIn(k int) []string {
	var out []string
	for i := k; i <= 8; i++ {
		out = append(out, strconv.Itoa(i))
	}
	return out
}

// The master-restart scale scenario loads (every var it reads is set) and
// states its prediction before any run; one file serves declared 999 and
// the control at 33. The restart phase is ONE parallel phase: the stop with
// its restart (delayed, so the writes run when it lands), and per live
// volume k (v00k, gated on live >= k) one long guest write and one await of
// the holder's readiness (v3_op_ready, status.ready) with start last and
// back, every every_seconds; the phase before it observes each live
// volume's readiness (the awaits' start), and nothing else runs between.
// Red controls: an await without start last, or a stop without restart,
// fails this test.
func TestMasterRestartScaleLoadsWithOneParallelRestartPhase(t *testing.T) {
	s, err := tr.ParseFile(masterRestartScenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	RegisterPack(r)
	// The run's inputs, as the command line sets them.
	s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
	if p := tr.ValidateVars(s, r); len(p) != 0 {
		t.Fatalf("refused at load: %v", p)
	}
	full := tr.NewRegistry() // as swblock registers: the core actions and this pack
	actions.RegisterCore(full)
	RegisterPack(full)
	if p := tr.ValidateAgainstRegistry(s, full); len(p) != 0 {
		t.Fatalf("refused by the registry: %v", p)
	}
	raw, err := os.ReadFile(masterRestartScenario)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "# Prediction, stated before any run: at declared 999, all 8 holders fence\n# 20 to 30 s after the stop.") {
		t.Error("the header does not state the prediction")
	}
	for k, want := range map[string]string{"declared": "999", "live": "8", "every_seconds": "1", "exclusive": "true", "checkers": "C0,VF"} {
		if s.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, s.Env[k], want)
		}
	}
	idx := map[string]int{}
	for i, ph := range s.Phases {
		idx[ph.Name] = i
	}
	before, restart := s.Phases[idx["before"]], s.Phases[idx["master-restart"]]
	if !restart.Parallel || before.Parallel || idx["master-restart"] != idx["before"]+1 {
		t.Fatalf("before %d (parallel %v), master-restart %d (parallel %v)", idx["before"], before.Parallel, idx["master-restart"], restart.Parallel)
	}
	stops, writes, awaits := 0, map[string]tr.Action{}, map[string]tr.Action{}
	// The injection is chosen by env fault (X7: restart; X3: pause_master,
	// pause_holder; the X3 twin: none): exactly one step of each kind per
	// fault, each gated on it.
	faultSteps := map[string]int{}
	for _, a := range restart.Actions {
		switch a.Action {
		case "v3_op_stop_master":
			stops++
			if a.Params["restart"] != "true" || a.Params["delay"] != "{{ stop_delay }}" || a.Params["restart_ready_seconds"] != "{{ restart_ready_seconds }}" ||
				a.When == nil || a.When.Var != "fault" || a.When.Equals != "restart" {
				t.Errorf("the stop %+v", a)
			}
		case "v3_op_fault_apply_store", "v3_op_fault_restore_store":
			if a.When == nil || a.When.Var != "fault" || (a.When.Equals != "pause_master" && a.When.Equals != "pause_holder") {
				t.Errorf("a pause step not gated on its fault: %+v", a)
				continue
			}
			want := map[string]string{"pause_master": "blockmaster", "pause_holder": "blockvolume-a-v001"}[a.When.Equals]
			if a.Params["store"] != want {
				t.Errorf("%s pauses %q, want %q", a.When.Equals, a.Params["store"], want)
			}
			if a.Action == "v3_op_fault_apply_store" && (a.Params["bound_seconds"] != "{{ pause_seconds }}" || a.Params["delay"] != "{{ stop_delay }}") {
				t.Errorf("the pause %+v", a)
			}
			if a.Action == "v3_op_fault_restore_store" && a.Params["delay"] != "{{ restore_delay }}" {
				t.Errorf("the restore %+v", a)
			}
			faultSteps[a.When.Equals+" "+a.Action]++
		case "v3_op_write":
			writes[a.Params["volume"]] = a
		case "v3_op_await":
			awaits[a.Params["volume"]] = a
		default:
			t.Errorf("master-restart runs %s", a.Action)
		}
	}
	if stops != 1 || len(writes) != 8 || len(awaits) != 8 || len(faultSteps) != 4 || len(restart.Actions) != 21 {
		t.Fatalf("master-restart: %d stops, %d writes, %d awaits, pause steps %v, %d steps", stops, len(writes), len(awaits), faultSteps, len(restart.Actions))
	}
	for k, n := range faultSteps {
		if n != 1 {
			t.Errorf("%s: %d steps, want 1", k, n)
		}
	}
	readies := map[string]tr.Action{}
	for i, a := range before.Actions {
		// X3's pauses look at every holder first (healthy: DUR's holder
		// restart is a pid change between two healthy looks), then the
		// readiness reads the awaits start from.
		if i == 0 && a.Action == "v3_op_healthy" && a.When != nil && a.When.Var == "fault" &&
			slices.Equal(a.When.In, []string{"pause_holder", "pause_master"}) {
			continue
		}
		if a.Action != "v3_op_ready" {
			t.Errorf("before runs %s", a.Action)
		}
		readies[a.Params["volume"]] = a
	}
	for k := 1; k <= 8; k++ {
		v := "v00" + strconv.Itoa(k)
		w, aw, rd := writes[v], awaits[v], readies[v]
		for _, a := range []tr.Action{w, aw, rd} {
			if a.When == nil || a.When.Var != "live" || !slices.Equal(a.When.In, liveIn(k)) {
				t.Errorf("%s %s: when %+v, want live in %v", a.Action, v, a.When, liveIn(k))
			}
		}
		if w.Params["lbas"] != "{{ write_lbas }}" || w.Params["round"] != "mr" {
			t.Errorf("write %s: %v", v, w.Params)
		}
		for k, want := range map[string]string{"observe": "v3_op_ready", "field": "status.ready", "start": "last", "back": "true",
			"every_seconds": "{{ every_seconds }}", "within_seconds": "{{ await_bound }}", "back_within_seconds": "{{ back_bound }}"} {
			if aw.Params[k] != want {
				t.Errorf("await %s: %s = %q, want %q", v, k, aw.Params[k], want)
			}
		}
	}
	// The plan sizes the run's block by every declared name and bind-tests
	// the live ones only.
	var plan tr.Action
	for _, a := range s.Phases[idx["build"]].Actions {
		if a.Action == "v3_run_plan" {
			plan = a
		}
	}
	if plan.Params["volumes"] != "{{ declared_volumes }}" || plan.Params["listen_volumes"] != "{{ live_volumes }}" {
		t.Errorf("v3_run_plan %v", plan.Params)
	}
	for _, a := range s.Phases[idx["master"]].Actions {
		if a.Action == "v3_op_spec" && a.Params["volumes"] != "{{ declared_volumes }}" {
			t.Errorf("v3_op_spec declares %q", a.Params["volumes"])
		}
	}
}

// The names phase, run as the engine runs an exec step (sh -c with its
// env), prints the declared and live names and the write's blocks; its
// output drives the plan and the spec. Declared 999 and the control 33 both
// plan: the block of 999 is 9998 ports in 11 slots, 71 listeners; the spec
// text of 999 volumes is above the kernel's bound on one argument (written
// in pieces by v3_op_spec). Red controls: declared 1000, declared below
// live, live 9 and write_blocks above durable_blocks are refused. Linux
// only (the step's shell tools).
func TestMasterRestartScaleNamesAndPlanOffline(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the names step runs sh, seq and tr: Linux")
	}
	s, err := tr.ParseFile(masterRestartScenario)
	if err != nil {
		t.Fatal(err)
	}
	var names []tr.Action
	for _, ph := range s.Phases {
		if ph.Name == "names" {
			names = ph.Actions
		}
	}
	if len(names) != 3 {
		t.Fatalf("names phase: %d steps", len(names))
	}
	run := func(a tr.Action, env map[string]string) (string, bool) {
		c := exec.Command("sh", "-c", a.Params["cmd"])
		c.Env = os.Environ()
		for k, v := range env {
			c.Env = append(c.Env, k+"="+v)
		}
		out, err := c.Output()
		return strings.TrimSpace(string(out)), err == nil
	}
	for _, n := range []int{999, 33} {
		declared, ok := run(names[0], map[string]string{"N": strconv.Itoa(n), "L": "8"})
		if !ok || declared != strings.Join(mrNames(n), " ") {
			t.Fatalf("declared %d: %v %q...", n, ok, declared[:min(40, len(declared))])
		}
		live, ok := run(names[1], map[string]string{"L": "8"})
		if !ok || live != strings.Join(mrNames(8), " ") {
			t.Fatalf("live: %v %q", ok, live)
		}
		vars := map[string]string{}
		actx := &tr.ActionContext{Vars: vars, Log: func(string, ...interface{}) {}}
		if _, err := v3RunPlan(t.Context(), actx, tr.Action{Params: map[string]string{"port_base": "23000", "volumes": declared, "listen_volumes": live, "run_tag": "mr"}}); err != nil {
			t.Fatalf("declared %d: %v", n, err)
		}
		if got := len(strings.Fields(vars["listeners"])); got != 71 {
			t.Errorf("declared %d: %d listeners", n, got)
		}
		vs, err := specVolumes(strings.Fields(declared), 23000, vars["nqn_prefix"])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("declared %d: slots %s, last holder port %d, spec %d bytes", n, vars["slots"], 23000+10*n+7, len(specText(vs)))
		if n == 999 && (vars["slots"] != "23 24 25 26 27 28 29 30 31 32 33" || len(specText(vs)) < maxArgStrlen) {
			t.Errorf("999: slots %q, spec %d bytes", vars["slots"], len(specText(vs)))
		}
	}
	lbas, ok := run(names[2], map[string]string{"S": "16777216", "B": "4096", "W": "1024"})
	if f := strings.Fields(lbas); !ok || len(f) != 1024 || f[0] != "0" || f[1023] != "1023" {
		t.Fatalf("write_lbas: %v %d", ok, len(f))
	}
	for _, bad := range []map[string]string{{"N": "1000", "L": "8"}, {"N": "7", "L": "8"}, {"N": "33", "L": "9"}, {"N": "", "L": "8"}} {
		if _, ok := run(names[0], bad); ok {
			t.Errorf("names %v was taken", bad)
		}
	}
	if _, ok := run(names[2], map[string]string{"S": "16777216", "B": "4096", "W": "4097"}); ok {
		t.Error("write_blocks above durable_blocks was taken")
	}
}

// ephemeralLow is the low end of Linux's default ephemeral port range
// (net.ipv4.ip_local_port_range 32768 60999): a listener there can collide
// with any outgoing connection's local port, and the preflight refuses it.
const ephemeralLow = 32768

// At the scenario's default port_base, every port the run plans at
// declared 999 (the holders up to P+10*999+7 and the gRPC ports P+10000..
// P+10002) stays below the default ephemeral range. Red control: the first
// default, 23000, reaches 33002 (the live run's preflight refused it). The
// header keeps the prediction and states the measured result beside it, and
// names the second product input.
func TestMasterRestartScaleDefaultPortsBelowTheEphemeralRange(t *testing.T) {
	s, err := tr.ParseFile(masterRestartScenario)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := strconv.Atoi(s.Env["port_base"])
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, err := v3RunPlan(t.Context(), actx, tr.Action{Params: map[string]string{"port_base": s.Env["port_base"], "volumes": strings.Join(mrNames(999), " "), "listen_volumes": strings.Join(mrNames(8), " "), "run_tag": "mr"}}); err != nil {
		t.Fatal(err)
	}
	top := max(pb+10*999+7, pb+10002)
	for _, row := range strings.Fields(actx.Vars["listeners"]) {
		p, _ := strconv.Atoi(row[strings.LastIndex(row, "/")+1:])
		top = max(top, p)
	}
	if top >= ephemeralLow {
		t.Fatalf("port_base %d: the run's highest port %d is in the default ephemeral range (from %d)", pb, top, ephemeralLow)
	}
	raw, err := os.ReadFile(masterRestartScenario)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# Prediction, stated before any run: at declared 999, all 8 holders fence\n# 20 to 30 s after the stop.",
		"# Measured, beside the prediction:",
		"all 8 stopped answering 12 to 20 s after the stop",
		"# A fence is proven only by the holder's own answer naming its lease",
		"-env product_src=/path/seaweed-block-at-9bc36b68",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the header does not say %q", want)
		}
	}
}
