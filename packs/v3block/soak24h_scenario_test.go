package v3block

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

const soak24hScenario = "../../scenarios/v3block/soak-24h.yaml"

// The 24 h soak loads with its seeded generator, its coding session, its
// steady load and its resource sampler in ONE parallel phase (the engine
// runs a phase's actions at once and waits for all), the session and the
// steady load each on its own volume outside the generator's pool and fault
// targets, the sampler ending when the generator and the session write
// their end records (bounded by its duration), and the judge naming the
// deciding checkers and RG.
func TestSoak24hLoadsWithItsThreeActionsInOneParallelPhase(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	RegisterPack(r)
	if p := tr.ValidateVars(s, r); len(p) != 0 {
		t.Fatalf("refused at load: %v", p)
	}
	if s.Timeout.Duration != 29*time.Hour {
		t.Errorf("timeout %v, want 29h", s.Timeout.Duration)
	}
	for k, want := range map[string]string{"gen_ops": "72000", "gen_seconds": "86400", "faults": "0.030", "fault_master_outage": "0.0112", "fault_during": "v3_op_write v3_op_snapshot",
		"fault_store": "weed-filer", "checkers": "C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG", "exclusive": "true", "commit": "97657445e888403b358df98025b940e16b27cfe9",
		"edit_file": "src/shared/util.js", "checkpoint": "every", "interval_seconds": "30", "keep_last": "8", "sample_interval_seconds": "60",
		"plan_seconds": "86400", "session_seconds": "97200"} {
		if s.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, s.Env[k], want)
		}
	}
	var soak *tr.Phase
	for i := range s.Phases {
		if s.Phases[i].Name == "soak" {
			soak = &s.Phases[i]
		}
	}
	if soak == nil || !soak.Parallel {
		t.Fatalf("no parallel phase soak: %+v", soak)
	}
	got := map[string]tr.Action{}
	for _, a := range soak.Actions {
		got[a.Action] = a
	}
	if len(soak.Actions) != 4 || got["v3_gen_run"].Action == "" || got["v3_op_session"].Action == "" || got["v3_capacity_load"].Action == "" ||
		got["v3_sample_resources"].Action == "" {
		t.Fatalf("phase soak runs %v, want v3_gen_run, v3_op_session, v3_capacity_load and v3_sample_resources", soak.Actions)
	}
	gen, ses, smp := got["v3_gen_run"], got["v3_op_session"], got["v3_sample_resources"]
	if strings.Contains(" "+s.Env["gen_pool"]+" ", " "+ses.Params["volume"]+" ") || ses.Params["volume"] == "" {
		t.Errorf("the session's volume %q is in the generator's pool", ses.Params["volume"])
	}
	for _, p := range strings.Fields(s.Env["fault_processes"]) {
		if p == "blockvolume:"+ses.Params["volume"] {
			t.Errorf("the session's holder is a fault target: %s", p)
		}
	}
	for k, want := range map[string]string{"seed": "{{ gen_seed }}", "ops": "{{ gen_ops }}", "fault_master_outage": "{{ fault_master_outage }}", "checkers": "{{ checkers }}"} {
		if gen.Params[k] != want {
			t.Errorf("v3_gen_run %s = %q, want %q", k, gen.Params[k], want)
		}
	}
	for k, want := range map[string]string{"checkpoint": "{{ checkpoint }}", "interval_seconds": "{{ interval_seconds }}", "keep_last": "{{ keep_last }}",
		"commit": "{{ commit }}", "npm_cache": "{{ npm_cache }}", "env.HUSKY": "0", "env.EDIT_FILE": "{{ edit_file }}",
		"plan_seconds": "{{ plan_seconds }}", "session_seconds": "{{ session_seconds }}"} {
		if ses.Params[k] != want {
			t.Errorf("v3_op_session %s = %q, want %q", k, ses.Params[k], want)
		}
	}
	if smp.Params["until"] != "gen_coverage session_end" || smp.Params["interval_seconds"] != "{{ sample_interval_seconds }}" || smp.Params["duration_seconds"] == "" {
		t.Errorf("v3_sample_resources %v", smp.Params)
	}
	judged := false
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if strings.HasSuffix(a.Params["env.CHECK"], "/checkers/history_check.py") && strings.Contains(a.Params["cmd"], `--checkers "{{ checkers }}"`) {
				judged = true
			}
		}
	}
	if !judged {
		t.Error("no judge step passing --checkers from the env")
	}
}

func TestSoak24hRunsCheckerPreflightBeforeBuilding(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	preflight := false
	for _, phase := range s.Phases {
		if phase.Name == "build" {
			break
		}
		if phase.Name != "checker-preflight" {
			continue
		}
		if phase.Parallel || len(phase.Actions) != 1 {
			t.Fatalf("unexpected checker preflight phase: %+v", phase)
		}
		action := phase.Actions[0]
		if action.Action != "exec" || action.Params["cmd"] != `python3 -B "$CHECKERS_DIR/test_soak_judgeability.py"` ||
			action.Params["env.CHECKERS_DIR"] != "{{ runner_src }}/checkers" ||
			action.Params["env.SOAK_CHECKERS"] != "{{ checkers }}" || action.Params["env.SOAK_LOAD_VOLUME"] != "{{ load_volume }}" {
			t.Fatalf("unexpected checker preflight action: %+v", action)
		}
		preflight = true
	}
	if !preflight {
		t.Fatal("checker preflight must finish before the build phase")
	}
}

func TestSoak24hCheckerEvidenceMatchesScenario(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*tr.Scenario)
		want   string
	}{
		{name: "release scenario"},
		{name: "missing final read", change: func(s *tr.Scenario) {
			s.Phases = slices.DeleteFunc(s.Phases, func(p tr.Phase) bool { return p.Name == "load-read" })
		}, want: "C1"},
		{name: "missing steady load volume", change: func(s *tr.Scenario) {
			delete(s.Env, "load_volume")
		}, want: "RG"},
		{name: "master outage disabled", change: func(s *tr.Scenario) {
			s.Env["fault_master_outage"] = "0"
		}, want: "MO"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := tr.ParseFile(soak24hScenario)
			if err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(s)
			}
			got := soakCheckerEvidence(s)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("release checker evidence: %v", got)
				}
			} else if got[tc.want] == "" {
				t.Fatalf("checker %s accepted missing evidence: %v", tc.want, got)
			}
		})
	}
}

// Check the configured evidence producers separately from the synthetic
// histories, which exercise the judges and do not prove this wiring.
func soakCheckerEvidence(s *tr.Scenario) map[string]string {
	action := func(phase, verb string) (tr.Action, int) {
		for i, p := range s.Phases {
			if p.Name != phase || p.Always {
				continue
			}
			for _, a := range p.Actions {
				if a.Action == verb && a.When == nil && !a.IgnoreError {
					return a, i
				}
			}
		}
		return tr.Action{}, -1
	}
	resolve := func(value string) string {
		if key, ok := strings.CutPrefix(value, "{{ "); ok {
			if key, ok = strings.CutSuffix(key, " }}"); ok {
				return s.Env[key]
			}
		}
		return value
	}
	positive := func(value string) bool {
		n, err := strconv.ParseFloat(resolve(value), 64)
		return err == nil && n > 0
	}
	gen, soakAt := action("soak", "v3_gen_run")
	weights := map[string]bool{}
	for _, entry := range strings.Fields(resolve(gen.Params["weights"])) {
		if op, weight, ok := strings.Cut(entry, "="); ok {
			weights[op] = positive(weight)
		}
	}
	hasOps := func(names ...string) bool {
		for _, name := range names {
			if !weights["v3_op_"+name] {
				return false
			}
		}
		return true
	}

	load, _ := action("soak", "v3_capacity_load")
	loadVolume := resolve(load.Params["volumes"])
	loadLbas := resolve(load.Params["lbas"])
	// The final read is conditional on the load's settlement only: it runs
	// whenever the load settled (settled_as), and an unsettled load leaves
	// C1 its unknown, never a read beside an unsettled operation.
	lastRead, readAt := tr.Action{}, -1
	for i, p := range s.Phases {
		if p.Name != "load-read" || p.Always {
			continue
		}
		for _, a := range p.Actions {
			if w := a.When; a.Action == "v3_op_read" && !a.IgnoreError && w != nil && w.Var == "load_settled" && w.Equals == "settled" && w.In == nil &&
				load.Params["settled_as"] == "load_settled" {
				lastRead, readAt = a, i
			}
		}
	}
	loadRead := loadVolume != "" && loadLbas != "" && soakAt >= 0 && readAt > soakAt &&
		resolve(lastRead.Params["volume"]) == loadVolume && resolve(lastRead.Params["lbas"]) == loadLbas
	faults := positive(gen.Params["faults"]) && resolve(gen.Params["fault_processes"]) != ""
	faultReadback := faults && hasOps("write", "read")
	negative := gen.Params["negative"]
	refusalBrackets := hasOps("delete", "snapshot_delete") && (negative == "" || positive(negative))
	create, createAt := action("load-volume", "v3_op_create")
	attach, attachAt := action("load-volume", "v3_op_attach")
	sampler, _ := action("soak", "v3_sample_resources")
	// The sampler's list combines several templates. Match the full token
	// for the independently attached steady-load volume.
	sampled := sampler.Action != "" && strings.Contains(" "+sampler.Params["volumes"]+" ", " {{ load_volume }} ")
	steadyLoad := loadVolume != "" && positive(load.Params["rate"]) &&
		load.Params["duration"] == "{{ plan_seconds }}s" && positive(s.Env["plan_seconds"]) &&
		createAt >= 0 && attachAt >= 0 && attachAt < soakAt &&
		resolve(create.Params["volume"]) == loadVolume && resolve(attach.Params["volume"]) == loadVolume &&
		sampled && positive(sampler.Params["interval_seconds"]) && positive(sampler.Params["duration_seconds"])

	checks := map[string]struct {
		present  bool
		evidence string
	}{
		"C0":  {positive(gen.Params["ops"]) && hasOps("create", "write"), "generated volume operations and completions"},
		"C1":  {hasOps("write", "read") && loadRead, "generated I/O and a final read of every steady-load LBA"},
		"C2":  {hasOps("snapshot", "restore", "read"), "snapshot/restore followed by readback"},
		"C3":  {hasOps("snapshot", "restore", "write", "read"), "snapshot/restore with branch writes and reads"},
		"C5":  {refusalBrackets, "generator negatives with before/after observations of refusals"},
		"C6":  {faultReadback, "holder kill/restart and recovery readback"},
		"C7":  {hasOps("delete", "create"), "volume deletion, the generator's coverage tail and subsequent observations"},
		"DUR": {faultReadback, "acknowledged writes, holder reset and readback"},
		"MO":  {positive(gen.Params["fault_master_outage"]) && hasOps("write"), "master outage with writes during the fault"},
		"RG":  {steadyLoad, "setup of the steady-load volume, full-window writes and resource sampling"},
	}
	missing := map[string]string{}
	for _, name := range strings.Split(s.Env["checkers"], ",") {
		check, ok := checks[name]
		if !ok {
			missing[name] = "no scenario evidence contract"
		} else if !check.present {
			missing[name] = check.evidence
		}
	}
	return missing
}

// RG judges a series only under load comparable to its early hours, and a
// holder's series is one process lifetime: the generator's volumes move,
// stop and die by its faults, and the session volume's setup calls count as
// a load that ended, so in soak 4f no series was judged. The steady load
// (v3_capacity_load) writes its own volume at a fixed rate for the planned
// duration: one volume outside the generator's pool, spares and fault
// targets, never the session's, declared in the cluster spec after the
// session's (a holder fault names a spec index the generator holds), set up
// with the maintenance pass on (its objects bounded, its WAL cut), sampled,
// and declared to the soak verdict (--load-volume: its calls carry no
// expectation row).
func TestSoak24hLoadsOneSteadyVolumeForRG(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	ld := s.Env["load_volume"]
	if ld == "" || ld == s.Env["session_volume"] {
		t.Fatalf("env load_volume %q: a volume of its own, not the session's %q", ld, s.Env["session_volume"])
	}
	for _, k := range []string{"gen_pool", "spare_volumes"} {
		if strings.Contains(" "+s.Env[k]+" ", " "+ld+" ") {
			t.Errorf("the load volume %s is in %s", ld, k)
		}
	}
	var load, smp, spec *tr.Action
	var setup []tr.Action
	for i := range s.Phases {
		for j := range s.Phases[i].Actions {
			a := &s.Phases[i].Actions[j]
			switch {
			case a.Action == "v3_capacity_load":
				load = a
			case a.Action == "v3_sample_resources":
				smp = a
			case a.Action == "v3_op_spec":
				spec = a
			case a.Params["volume"] == "{{ load_volume }}" && s.Phases[i].Name == "load-volume":
				setup = append(setup, *a)
			}
		}
	}
	if load == nil || smp == nil || spec == nil {
		t.Fatalf("load %v, sampler %v, spec %v", load, smp, spec)
	}
	for k, want := range map[string]string{"volumes": "{{ load_volume }}", "duration": "{{ plan_seconds }}s", "step": "1x",
		"rate": "{{ load_rate }}", "max_inflight": "{{ load_max_inflight }}", "lbas": "{{ load_lbas }}", "load_blocks": "{{ load_blocks }}",
		"cut_every": "{{ load_cut_every }}", "cut_timeout_seconds": "{{ load_cut_timeout_seconds }}"} {
		if load.Params[k] != want {
			t.Errorf("v3_capacity_load %s = %q, want %q", k, load.Params[k], want)
		}
	}
	for _, k := range []string{"until", "min_ok", "inflight", "cut_first"} {
		if load.Params[k] != "" {
			t.Errorf("v3_capacity_load %s = %q: the steady load runs its whole duration, open loop", k, load.Params[k])
		}
	}
	if !strings.HasSuffix(smp.Params["volumes"], " {{ load_volume }}") {
		t.Errorf("the sampler does not sample the load volume: %q", smp.Params["volumes"])
	}
	if !strings.HasSuffix(spec.Params["volumes"], "{{ session_volume }} {{ load_volume }}") {
		t.Errorf("the cluster spec does not declare the load volume last: %q", spec.Params["volumes"])
	}
	verbs := []string{}
	for _, a := range setup {
		verbs = append(verbs, a.Action)
		if a.Action == "v3_op_attach" && a.Params["chunk_maintenance_interval"] != "1h" {
			t.Errorf("the load volume's attach runs no hourly maintenance pass: %v", a.Params)
		}
	}
	if strings.Join(verbs, " ") != "v3_op_create v3_op_observe v3_op_attach v3_op_observe" {
		t.Errorf("the load volume's setup is %v, want create, observe, attach, observe", verbs)
	}
	// C1 owes a read after the last write of every written block: after the
	// soak, a phase reads the load's blocks (soak 4f's short run: C1 FAIL on
	// coverage, "written, never read afterwards", ld lba 0..7).
	soakAt, readAt := -1, -1
	for i, ph := range s.Phases {
		if ph.Name == "soak" {
			soakAt = i
		}
		for _, a := range ph.Actions {
			if a.Action == "v3_op_read" && a.Params["volume"] == "{{ load_volume }}" && a.Params["lbas"] == "{{ load_lbas }}" && !ph.Always {
				readAt = i
			}
		}
	}
	if readAt < 0 || readAt <= soakAt {
		t.Errorf("no read of the load volume's blocks in a phase after the soak (soak %d, read %d)", soakAt, readAt)
	}
	// The read runs only when the load settled: an unknown answer stops the
	// load and leaves load_settled unresolved (a read beside an unsettled
	// operation would overlap it physically).
	if readAt >= 0 {
		var read tr.Action
		for _, a := range s.Phases[readAt].Actions {
			if a.Action == "v3_op_read" {
				read = a
			}
		}
		if w := read.When; w == nil || w.Var != "load_settled" || w.Equals != "settled" || w.In != nil {
			t.Errorf("the load volume's final read runs without the load's settlement: when %v", read.When)
		}
	}
	if load.Params["settled_as"] != "load_settled" || s.Env["load_settled"] == "settled" {
		t.Errorf("v3_capacity_load settled_as %q, env load_settled %q: the load must set load_settled, and it must not start settled",
			load.Params["settled_as"], s.Env["load_settled"])
	}
	// Its rate in an hour is RG's early median: well above the one-off calls.
	rate, err := strconv.ParseFloat(s.Env["load_rate"], 64)
	if err != nil || rate*3600 < 1000 {
		t.Errorf("env load_rate %q: at least 1000 writes an hour", s.Env["load_rate"])
	}
}

// The soak verdict is the judge's last step: it reads the checkers' output
// the step before writes, the window, gap limit and untyped share from the
// env (24 h, 5 min), and the exit status file of every owned start and
// teardown step, each written by that step whatever it answers.
// TestSoak24hLoadRunsOneOperationAtATime: the history checkers C1, C2, C3,
// C5, C6 and DUR judge only one-at-a-time histories; one overlapping pair on
// any volume makes each of them UNKNOWN for the whole run. The load volume's
// open loop starts its next operation only while fewer than max_inflight are
// in flight, so only max_inflight 1 keeps its operations from overlapping
// when one answers slowly (a soak of record found 69 overlaps at 8).
func TestSoak24hLoadRunsOneOperationAtATime(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Env["load_max_inflight"]; got != "1" {
		t.Fatalf("env load_max_inflight %q: the load volume's operations must not overlap (the one-at-a-time checkers refuse any overlap): 1", got)
	}
}

func TestSoak24hEndsWithTheSoakVerdict(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"soak_window_seconds": "86400", "soak_gap_limit_seconds": "300"} {
		if s.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, s.Env[k], want)
		}
	}
	if s.Env["soak_untyped_share"] == "" {
		t.Error("env soak_untyped_share is not declared")
	}
	last := s.Phases[len(s.Phases)-1]
	if last.Name != "judge" || !last.Always {
		t.Fatalf("the last phase is %q (always %v), want judge, always", last.Name, last.Always)
	}
	v := last.Actions[len(last.Actions)-1]
	cmd := v.Params["cmd"]
	if !strings.HasSuffix(v.Params["env.VERDICT"], "/checkers/soak_verdict.py") || v.Params["env.CHECKS"] != "{{ artifacts_dir }}/checks.json" ||
		v.Params["env.OUT"] != "{{ artifacts_dir }}/soak-verdict.json" {
		t.Fatalf("the judge's last step is not the soak verdict on the checks: %v", v.Params)
	}
	for _, want := range []string{`--checkers "{{ checkers }}"`, `--window "{{ soak_window_seconds }}"`, `--gap-limit "{{ soak_gap_limit_seconds }}"`,
		`--untyped-share "{{ soak_untyped_share }}"`, `--expectations "$EXPECT"`, `--sampler-streams "{{ soak_sampler_streams }}"`, `--session-volume "{{ session_volume }}"`,
		`--load-volume "{{ load_volume }}"`, `--load-rate "{{ load_rate }}"`} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the soak verdict's command does not pass %s: %s", want, cmd)
		}
	}
	// V2 judges each answer against the rule row its op names: the table is the runner's.
	if v.Params["env.EXPECT"] != "{{ runner_src }}/packs/v3block/product/expectations.json" {
		t.Errorf("the soak verdict does not read the expectation table: env.EXPECT = %q", v.Params["env.EXPECT"])
	}
	owned := map[string]string{"start-preflight.rc": "--start-rc", "teardown-umount.rc": "--teardown-rc", "teardown-own.rc": "--teardown-rc"}
	for file, flag := range owned {
		if !strings.Contains(cmd, flag+` "$OWNED/`+file+`"`) || v.Params["env.OWNED"] != "{{ artifacts_dir }}/owned" {
			t.Errorf("the soak verdict does not read %s %s", flag, file)
		}
		writers := 0
		for _, ph := range s.Phases {
			for _, a := range ph.Actions {
				if a.Params["env.RC"] == "{{ artifacts_dir }}/owned/"+file && strings.Contains(a.Params["cmd"], `|| rc=$?`) &&
					strings.Contains(a.Params["cmd"], `echo "$rc" > "$RC"`) && strings.Contains(a.Params["cmd"], "exit $rc") {
					writers++
				}
			}
		}
		if writers != 1 {
			t.Errorf("%s: %d steps write it whatever they answer, want 1", file, writers)
		}
	}
}

// The soak verdict's V1 requires the sampler streams the scenario declares:
// one volume stream per pool slot (the generator announces slot k for the
// k-th pool name, 0-based, and the sampler names it in each sample of the
// slot's occupant), so volume@N with N the pool's size, and the holder,
// host, master and store series the sampler step records (its weed_master
// and store_dir set: the store series).
func TestSoak24hDeclaresTheSamplerStreams(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Fields(s.Env["soak_sampler_streams"])
	want := map[string]bool{"volume@" + strconv.Itoa(len(strings.Fields(s.Env["gen_pool"]))): true, "holder:holder": true, "host": true, "master": true, "store": true}
	if len(got) != len(want) {
		t.Fatalf("soak_sampler_streams %q, want %v", s.Env["soak_sampler_streams"], want)
	}
	for _, g := range got {
		if !want[g] {
			t.Errorf("soak_sampler_streams names %q, want only %v", g, want)
		}
	}
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_sample_resources" && (a.Params["weed_master"] == "" || a.Params["store_dir"] == "") {
				t.Errorf("the sampler step records no store series (weed_master %q, store_dir %q), yet the verdict requires it",
					a.Params["weed_master"], a.Params["store_dir"])
			}
		}
	}
}

// The always path through the real engine, its durations scaled down
// (alwaysScale): the scenario's always phases alone, every step a
// recording handler that sleeps its declared bound (a step with none: a
// minute) and the checkers' step failing (a checker not PASS). The verdict
// still runs, after every earlier always step, with at least its own bound
// left on the one context the always phases share: always_timeout covers
// the whole path, never only the verdict's 30m.
func TestSoak24hAlwaysPathLeavesTheVerdictItsBound(t *testing.T) {
	const alwaysScale = 3600 // 1h of the scenario is 1s here
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	var always []tr.Phase
	for _, ph := range s.Phases {
		if ph.Always {
			always = append(always, ph)
		}
	}
	s.Phases = always
	s.Timeout.Duration = time.Hour
	scaled := s.AlwaysTimeout.Duration / alwaysScale
	s.AlwaysTimeout.Duration = scaled
	for k, v := range map[string]string{"product_src": "/src", "runner_src": "/runner", "weed": "/weed", "bundle_dir": "/bundle",
		"artifacts_dir": "/bundle/artifacts", "work": "/work", "owner": "tok", "nqn_prefix": "nqn"} {
		s.Env[k] = v
	}
	var mu sync.Mutex
	var order []string
	verdictLeft, verdictBound := time.Duration(-1), time.Duration(0)
	handler := func(ctx context.Context, _ *tr.ActionContext, a tr.Action) (map[string]string, error) {
		name := a.Action
		switch {
		case a.Params["env.CHECK"] != "":
			name = "checkers"
		case a.Params["env.VERDICT"] != "":
			name = "verdict"
		}
		mu.Lock()
		order = append(order, name)
		mu.Unlock()
		if name == "verdict" {
			dl, ok := ctx.Deadline()
			if !ok {
				return nil, errors.New("the verdict step has no deadline")
			}
			verdictLeft = time.Until(dl)
			verdictBound, _ = time.ParseDuration(a.Timeout)
			return map[string]string{"value": "ok"}, nil
		}
		bound := time.Minute
		if d, err := time.ParseDuration(a.Timeout); err == nil && d > 0 {
			bound = d
		}
		// The step runs to its scaled bound on the engine's context (a
		// step the shared bound ends earlier answers its context's error).
		begun := time.Now()
		if err := testkit.Poll(ctx, time.Millisecond, func(context.Context) (bool, error) {
			return time.Since(begun) >= bound/alwaysScale, nil
		}); err != nil {
			return nil, err
		}
		if name == "checkers" {
			return nil, fmt.Errorf("history_check: a checker FAIL (exit 1)")
		}
		return map[string]string{"value": "ok"}, nil
	}
	r := tr.NewRegistry()
	for _, ph := range always {
		for _, a := range ph.Actions {
			r.RegisterFunc(a.Action, tr.TierCore, handler)
		}
	}
	actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
	if res.Status == tr.StatusPass {
		t.Fatalf("the run passed with the checkers' step failing")
	}
	if len(order) == 0 || order[len(order)-1] != "verdict" {
		t.Fatalf("always steps %v: the verdict did not run last after a failed checkers step", order)
	}
	if verdictBound <= 0 {
		t.Fatal("the verdict step declares no timeout")
	}
	if want := verdictBound / alwaysScale; verdictLeft < want {
		t.Fatalf("the verdict started with %v of the always bound left (always_timeout %v scaled), want at least its own bound %v scaled (%v): steps %v",
			verdictLeft, scaled*alwaysScale, verdictBound, want, order)
	}
}

// The soak's session volume runs the holder's maintenance pass (1 h), so its
// cleaning removes what retired checkpoints alone referenced and its
// fallback deletes' intents are consumed: with the pass off its objects grew
// for the whole run and its live checkpoints reached the cap. The periodic
// cut and the scheduled snapshots stay off: every cut and every retirement
// in the run is still the session's own.
func TestSoak24hSessionVolumeRunsItsMaintenancePass(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action != "v3_op_attach" || a.Params["volume"] != "{{ session_volume }}" {
				continue
			}
			found++
			if a.Params["chunk_maintenance_interval"] != "1h" {
				t.Errorf("session volume attach: chunk_maintenance_interval %q, want 1h (the pass on)", a.Params["chunk_maintenance_interval"])
			}
			if a.Params["chunk_capture_interval"] != "0" || a.Params["chunk_snapshot_schedule"] != "off" {
				t.Errorf("session volume attach %v: the periodic cut and scheduled snapshots stay off", a.Params)
			}
		}
	}
	if found != 1 {
		t.Fatalf("%d session volume attaches, want 1", found)
	}
}

// RG's scope bound (rg_until) is opt-in: the shared card judges RG on the
// whole run, and a card that bounds it (the S1 soak) sets rg_until itself.
// A shortened profile (the 1 h row) never inherits a bound whose late
// window its generator does not plan. Both judge steps pass --rg-until only
// when rg_until is set.
func TestSoak24hRGBoundIsOptIn(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Env["rg_until"]; !ok || v != "" {
		t.Fatalf("rg_until = %q (declared %v), want declared and empty: the bound is the card's opt-in", v, ok)
	}
	steps := 0
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			cmd := a.Params["cmd"]
			if !strings.Contains(cmd, "history_check.py") && !strings.Contains(cmd, "$CHECK\"") && !strings.Contains(cmd, "$VERDICT\"") {
				continue
			}
			if a.Params["env.CHECK"] == "" && a.Params["env.VERDICT"] == "" {
				continue
			}
			steps++
			if a.Params["env.RG_UNTIL"] != "{{ rg_until }}" || !strings.Contains(cmd, `$([ -n "$RG_UNTIL" ] && echo --rg-until "$RG_UNTIL")`) {
				t.Errorf("judge step %q does not pass --rg-until only when rg_until is set: %q", a.Params["env.CHECK"]+a.Params["env.VERDICT"], cmd)
			}
		}
	}
	if steps != 2 {
		t.Errorf("found %d judge steps, want 2 (checkers and verdict)", steps)
	}
}
