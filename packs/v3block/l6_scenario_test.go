package v3block

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const l6Scenario = "../../scenarios/v3block/l6-failover-storm.yaml"

// l6Parse loads the L-6 scenario with the run's required env set, refused
// at load as swblock would refuse it, and indexes its phases by name.
func l6Parse(t *testing.T) (*tr.Scenario, map[string]int) {
	t.Helper()
	s, err := tr.ParseFile(l6Scenario)
	if err != nil {
		t.Fatal(err)
	}
	s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
	full := tr.NewRegistry()
	actions.RegisterCore(full)
	RegisterPack(full)
	if p := tr.ValidateAgainstRegistry(s, full); len(p) != 0 {
		t.Fatalf("refused at load: %v", p)
	}
	idx := map[string]int{}
	for i, ph := range s.Phases {
		idx[ph.Name] = i
	}
	return s, idx
}

func l6Int(t *testing.T, s *tr.Scenario, k string) int {
	t.Helper()
	n, err := strconv.Atoi(s.Env[k])
	if err != nil {
		t.Fatalf("env %s %q: %v", k, s.Env[k], err)
	}
	return n
}

// The L-6 failover storm loads and wires the overload judge's producers
// (the sampler and the probe series around every step; each step its
// load_step start, its window, its stop; each step's end reads, observes
// and verifies every volume) over T8's topology with the run plan's group
// split: group A (K = N/4) dials relay A, group B (K) relay B, the other
// N/2 are bystanders. The baseline has no cut; 1x cuts group A (its relay
// port as the only server port, its holders' data and ctrl, its relay as
// the probe), held for hold_seconds, then healed with the same probe port;
// 2x cuts groups A and B in one table, both relay ports as probe ports.
// The judge phase runs the overload judge on baseline, 1x and 2x with
// --cell failover --recovery-from fault_restore.
func TestL6ScenarioWiresTheFailoverStorm(t *testing.T) {
	s, idx := l6Parse(t)
	need := []string{"build", "store", "master", "volumes", "series-start", "step-baseline", "step-baseline-end", "step-1x", "step-1x-end",
		"step-2x", "step-2x-end", "series-stop", "teardown", "judge"}
	for i, n := range need {
		if _, ok := idx[n]; !ok {
			t.Fatalf("no phase %s (phases %v)", n, idx)
		}
		if i > 0 && idx[n] <= idx[need[i-1]] {
			t.Fatalf("phase %s is not after %s", n, need[i-1])
		}
	}
	if len(s.Phases) != len(need) {
		t.Errorf("%d phases, want %d (a phase twice, or one not wired)", len(s.Phases), len(need))
	}
	if !s.Phases[idx["teardown"]].Always || !s.Phases[idx["judge"]].Always {
		t.Fatal("teardown and judge must always run")
	}
	// The holders run as units of the product's unit file, written by the
	// build at the commit built.
	raw, err := os.ReadFile(l6Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if s.Env["holder_unit"] != "{{ work }}/sw-blockvolume.service" || !strings.Contains(string(raw), `show "$(cat "$WORK/product.sha"):./deploy/systemd/sw-blockvolume.service" > "$WORK/sw-blockvolume.service"`) {
		t.Fatalf("holder_unit %q: want the product unit file written by the build", s.Env["holder_unit"])
	}
	// Under systemd the product refuses the test-only lock directory
	// (INVOCATION_ID set): the holders take the host's, as shipped.
	if s.Env["lock_dirs_test_only"] == "true" {
		t.Fatal("lock_dirs_test_only true with holders run as units: the product refuses --volume-lock-dir-test-only under systemd")
	}
	// N, K and the split: host 0's holders are half the pool, K = N/4 each.
	pool, cut := strings.Fields(s.Env["pool"]), strings.Fields(s.Env["cut_volumes"])
	if len(pool) != l6Int(t, s, "count") || 2*len(cut) != len(pool) || len(cut)%2 != 0 {
		t.Fatalf("pool %v, cut_volumes %v: want N volumes and cut_volumes N/2 (two groups of K = N/4)", pool, cut)
	}
	for i, n := range cut {
		if pool[i] != n {
			t.Fatalf("cut_volumes %v are not the pool's first N/2", cut)
		}
	}
	var plan, spec *tr.Action
	for _, ph := range []string{"build", "master"} {
		for i, a := range s.Phases[idx[ph]].Actions {
			switch a.Action {
			case "v3_run_plan":
				plan = &s.Phases[idx[ph]].Actions[i]
			case "v3_op_spec":
				spec = &s.Phases[idx[ph]].Actions[i]
			}
		}
	}
	if plan == nil || plan.Params["cut_volumes"] != "{{ cut_volumes }}" || plan.Params["cut_groups"] != "{{ cut_groups }}" || s.Env["cut_groups"] != "2" {
		t.Fatalf("run plan: %+v (cut_groups env %q)", plan, s.Env["cut_groups"])
	}
	if spec == nil || spec.Params["cut_volumes"] != "{{ cut_volumes }}" || spec.Params["cut_master"] != "{{ cut_master_a }}" ||
		spec.Params["cut_volumes_b"] != "{{ cut_group_b }}" || spec.Params["cut_master_b"] != "{{ cut_master_b }}" {
		t.Fatalf("spec: %+v", spec)
	}
	// Both relays launched, each on its own port.
	relays := 0
	for _, a := range s.Phases[idx["master"]].Actions {
		c := a.Params["cmd"]
		if strings.Contains(c, `spawn "$WORK" "$TOK" relay-master $RPA`) && strings.Contains(c, `spawn "$WORK" "$TOK" relay-master-b $RPB`) &&
			a.Params["env.RPA"] == "{{ cut_relay_port }}" && a.Params["env.RPB"] == "{{ cut_relay_port_b }}" {
			relays++
		}
	}
	if relays != 1 {
		t.Fatal("the master phase does not launch relay A and relay B on their ports")
	}
	// Every volume created and attached (chunk-backed holders: v3_op_attach).
	got := map[string]bool{}
	for _, a := range s.Phases[idx["volumes"]].Actions {
		got[a.Action+" "+a.Params["volume"]] = a.When == nil
	}
	for _, v := range pool {
		if !got["v3_op_create "+v] || !got["v3_op_attach "+v] {
			t.Errorf("volume %s not created and attached unconditionally", v)
		}
	}
	load := func(step string, a tr.Action, dur string) {
		t.Helper()
		lp := a.Params
		if a.Action != "v3_capacity_load" || lp["step"] != step || lp["volumes"] != "{{ pool }}" || lp["cut_every"] != "{{ cut_every }}" ||
			lp["inflight"] != "1" || lp["duration"] != dur || lp["until"] != "" || lp["min_ok"] != "" {
			t.Errorf("step %s load: %s %v, want duration %s", step, a.Action, lp, dur)
		}
	}
	groups := map[string][4]string{
		"1x": {"{{ cut_group_a }}", "{{ cut_server_ports_a }}", "{{ cut_host_ports_a }}", "{{ cut_probe_port_a }}"},
		"2x": {"{{ cut_group_a }} {{ cut_group_b }}", "{{ cut_server_ports_a }},{{ cut_server_ports_b }}", "{{ cut_host_ports_a }},{{ cut_host_ports_b }}",
			"{{ cut_probe_port_a }},{{ cut_probe_port_b }}"},
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		acts := s.Phases[idx["step-"+step]].Actions
		first, last := acts[0], acts[len(acts)-1]
		if first.Action != "v3_load_step" || first.Params["step"] != step || first.Params["edge"] != "start" || first.Params["crash"] != "none" ||
			last.Action != "v3_load_step" || last.Params["step"] != step || last.Params["edge"] != "stop" {
			t.Fatalf("step %s: first %+v last %+v", step, first, last)
		}
		mid := acts[1 : len(acts)-1]
		if step == "baseline" {
			if len(mid) != 1 {
				t.Fatalf("baseline window: %d actions, want the load only (no cut)", len(mid))
			}
			load(step, mid[0], "{{ baseline_duration }}")
			continue
		}
		if len(mid) != 7 {
			t.Fatalf("step %s window: %d actions, want load, cut, load (the hold), heal, load, unit read, publish read", step, len(mid))
		}
		if mid[5].Action != "v3_unit_restarts" || mid[6].Action != "v3_master_publishes" {
			t.Errorf("step %s: %s, %s before the stop, want v3_unit_restarts then v3_master_publishes (the cut holders' unit restarts and re-admissions inside the step's window)", step, mid[5].Action, mid[6].Action)
		}
		load(step, mid[0], "{{ pre_seconds }}s")
		load(step, mid[2], "{{ hold_seconds }}s")
		load(step, mid[4], "{{ after_seconds }}s")
		g := groups[step]
		cp, hp := mid[1].Params, mid[3].Params
		if mid[1].Action != "v3_op_fault_apply_net" || cp["grouped"] != "true" || cp["group_volumes"] != g[0] || cp["group_server_ports"] != g[1] ||
			cp["group_host_ports"] != g[2] || cp["group_probe_ports"] != g[3] || cp["failsafe_seconds"] != "{{ cut_failsafe_seconds }}" ||
			cp["max_cut_seconds"] != "{{ cut_max_seconds }}" || cp["barrier_seconds"] != "{{ regrant_seconds }}" {
			t.Errorf("step %s cut: %s %v", step, mid[1].Action, cp)
		}
		if mid[3].Action != "v3_op_fault_restore_net" || hp["grouped"] != "true" || hp["group_probe_ports"] != g[3] {
			t.Errorf("step %s heal: %s %v", step, mid[3].Action, hp)
		}
	}
	// No cut anywhere else (the judge reads one cut per cut step).
	for _, ph := range s.Phases {
		if ph.Name == "step-1x" || ph.Name == "step-2x" {
			continue
		}
		for _, a := range ph.Actions {
			if a.Action == "v3_op_fault_apply_net" || a.Action == "v3_op_fault_restore_net" || a.Action == "v3_op_cut" {
				t.Errorf("phase %s runs %s", ph.Name, a.Action)
			}
		}
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		end := map[string]tr.Action{}
		for _, a := range s.Phases[idx["step-"+step+"-end"]].Actions {
			end[a.Action+" "+a.Params["volume"]] = a
		}
		for _, v := range pool {
			rd := end["v3_op_read "+v]
			if rd.Params["probe"] != "true" || rd.Params["client"] != "{{ probe_client }}" || rd.Params["lbas"] != "{{ probe_lbas }}" {
				t.Errorf("step %s end, settle read %s: %v", step, v, rd.Params)
			}
			if _, ok := end["v3_op_verify "+v]; !ok {
				t.Errorf("step %s end: no verify of %s", step, v)
			}
		}
	}
	lb := l6Int(t, s, "load_blocks")
	for _, l := range strings.Fields(s.Env["load_lbas"]) {
		if n, err := strconv.Atoi(l); err != nil || n >= lb {
			t.Errorf("load lba %q not below load_blocks %d", l, lb)
		}
	}
	for _, l := range strings.Fields(s.Env["probe_lbas"]) {
		if n, err := strconv.Atoi(l); err != nil || n < lb {
			t.Errorf("probe lba %q inside the load's lbas", l)
		}
	}
	// The load runs no cut in practice: cut_every is the load's maximum.
	if s.Env["cut_every"] != strconv.Itoa(capacityMaxCount) {
		t.Errorf("cut_every %q, want the load's maximum %d (a write load)", s.Env["cut_every"], capacityMaxCount)
	}
	jacts := s.Phases[idx["judge"]].Actions
	if jacts[0].Action != "v3_judgeable" || jacts[1].Action != "v3_run_header" || jacts[1].Params["deviation"] != "{{ deviation }}" || jacts[2].Action != "v3_history_end" {
		t.Fatal("the judge phase must gate the run (v3_judgeable), record the deviation, then close the history")
	}
	judged := map[string]bool{}
	for _, a := range jacts {
		c := a.Params["cmd"]
		if !strings.HasSuffix(a.Params["env.JUDGE"], "/checkers/overload_judge.py") {
			continue
		}
		for _, step := range []string{"baseline", "1x", "2x"} {
			if strings.Contains(c, "--step "+step+" ") {
				if !strings.Contains(c, "--cell failover") || !strings.Contains(c, "--recovery-from fault_restore") {
					t.Errorf("step %s judged without --cell failover --recovery-from fault_restore: %s", step, c)
				}
				judged[step] = true
			}
		}
	}
	if !judged["baseline"] || !judged["1x"] || !judged["2x"] {
		t.Fatalf("the overload judge runs for %v, want baseline, 1x and 2x", judged)
	}
}

// A run with incomplete unit evidence or an uncertified teardown is not
// judged, while its teardown, history end and collection still run: the
// teardown marks WORK/teardown.certified only on exit 0; the judge phase
// first runs v3_judgeable (WORK/judgeable only when judgeable), and every
// checker or judge there exits 3 (UNKNOWN), writing no verdict, without it.
func TestL6JudgesOnlyAJudgeableRun(t *testing.T) {
	s, idx := l6Parse(t)
	own := filepath.Join(t.TempDir(), "own.sh")
	// The certification is m0-own.sh's own (its token, on exit 0), never
	// the step's; the claim step clears one left in WORK first, whether or
	// not the claim then succeeds.
	if td := l6Step(t, s, idx, "teardown", "teardown"); strings.Contains(td.Params["cmd"], "teardown.certified") {
		t.Errorf("the teardown step writes the certification itself: %s", td.Params["cmd"])
	}
	cl := l6Step(t, s, idx, "build", `claim "$WORK"`)
	for _, rc := range []int{0, 1} {
		work := t.TempDir()
		for _, f := range []string{"teardown.certified", "judgeable"} {
			if err := os.WriteFile(filepath.Join(work, f), []byte("stale\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(own, []byte(fmt.Sprintf("exit %d\n", rc)), 0o755); err != nil {
			t.Fatal(err)
		}
		code, out := l6Guard(t, cl, map[string]string{"OWN": own, "WORK": work})
		for _, f := range []string{"teardown.certified", "judgeable"} {
			if _, err := os.Stat(filepath.Join(work, f)); code != rc || err == nil {
				t.Errorf("claim exit %d: step exit %d, a stale %s left (%s)", rc, code, f, out)
			}
		}
	}
	// Every unit read is named and followed by the master's publish read
	// (v3_master_publishes: the relaunched holders' re-admissions, NH's
	// V1 end), and the gate requires exactly those.
	var reads []string
	for _, step := range []string{"step-1x", "step-2x"} {
		acts := s.Phases[idx[step]].Actions
		for i, a := range acts {
			if a.Action == "v3_unit_restarts" {
				reads = append(reads, a.Params["read"])
				if i+1 >= len(acts) || acts[i+1].Action != "v3_master_publishes" || acts[i+1].Node != "host" {
					t.Errorf("%s: the unit read %q is not followed by v3_master_publishes on the host", step, a.Params["read"])
					continue
				}
				reads = append(reads, acts[i+1].Params["read"])
			}
		}
	}
	if strings.Join(reads, " ") != "1x publishes-1x 2x publishes-2x" {
		t.Errorf("unit reads named %q, want 1x, publishes-1x, 2x and publishes-2x", reads)
	}
	jacts := s.Phases[idx["judge"]].Actions
	if jacts[0].Action != "v3_judgeable" || jacts[0].Node != "host" {
		t.Fatalf("the judge phase's first action is %s, want v3_judgeable on the host", jacts[0].Action)
	}
	if jacts[0].Params["unit_reads"] != strings.Join(reads, " ") {
		t.Errorf("v3_judgeable requires unit reads %q, want the scenario's %q", jacts[0].Params["unit_reads"], reads)
	}
	kinds := map[string]bool{}
	gated := 0
	for _, a := range jacts[1:] {
		kinds[a.Action] = true
		if a.Action != "exec" || !strings.Contains(a.Params["cmd"], "python3") {
			continue
		}
		work, outDir := t.TempDir(), t.TempDir()
		code, out := l6Guard(t, a, map[string]string{"WORK": work, "OUT": outDir, "HIST": filepath.Join(work, "none.jsonl")})
		left, _ := os.ReadDir(outDir)
		if code != 3 || !strings.Contains(out, "not judgeable") || len(left) != 0 {
			t.Errorf("without WORK/judgeable: exit %d, %d files written (%s), want exit 3 and none: %s", code, len(left), out, a.Params["cmd"])
		}
		gated++
	}
	if gated != 4 {
		t.Errorf("%d checkers or judges gated, want 4 (history checks, baseline, 1x, 2x)", gated)
	}
	if !kinds["v3_history_end"] || !kinds["collect_path"] || !kinds["v3_run_header"] {
		t.Errorf("the judge phase must still close the history and collect: %v", kinds)
	}
}

// The header states what the cell rests on: lab only; the two DEVIATIONs
// (the holder identity not exercised, a cut holder keeping weed and the
// filer); chunk-backed holders only with the start-wait cite that makes one
// relaunch per cut; walstore as the #13422 known issue; why the probe is
// answered inside the cut (the NVMe and status ports never cut). And every
// holder is chunk-backed: v3_op_attach launches walstore-chunk with a chunk
// filer.
func TestL6HeaderStatesItsDeviationsAndChunkBackedHolders(t *testing.T) {
	raw, err := os.ReadFile(l6Scenario)
	if err != nil {
		t.Fatal(err)
	}
	header := strings.SplitN(string(raw), "\nname:", 2)[0]
	flat := strings.Join(strings.Fields(strings.ReplaceAll(header, "#", " ")), " ")
	for _, want := range []string{
		"lab only", "DEVIATIONS", "INV-AUTH-HOLDER-IDENTITY-001", "a cut holder keeps weed and the filer",
		"Chunk-backed holders only", "walstore-chunk", "core/host/volume/master_wait.go: 245-248 at d0504edd4", "the 13422 known issue",
		"the NVMe and status ports are never in the cut table", "each relay's cut proven by its own probe",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("the header does not state %q", want)
		}
	}
	src, err := os.ReadFile("product/actions.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Actions []struct {
			Action  string          `json:"action"`
			Process json.RawMessage `json:"process"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(src, &file); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range file.Actions {
		if a.Action != "v3_op_attach" {
			continue
		}
		body := string(a.Process)
		found = strings.Contains(body, `"--durable-impl", "walstore-chunk"`) && strings.Contains(body, `"--chunk-filer", "{{config.filer}}"`)
	}
	if !found {
		t.Fatal("v3_op_attach does not launch a chunk-backed holder (--durable-impl walstore-chunk, --chunk-filer)")
	}
}

// l6Guard runs a scenario exec step's cmd under bash with its env.* params,
// each value replaced from vals (a key missing from vals keeps the env
// value of the same name with the {{ }} stripped); it answers the exit code.
func l6Guard(t *testing.T, a tr.Action, vals map[string]string) (int, string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	a = l6ExecShape(a, vals)
	cmd := exec.Command(bash, "-c", a.Params["cmd"])
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	} else if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

// l6ExecShape is the step as the exec action runs it (actions.prefixEnvVars,
// under the node's bash): its env values, vals overriding, as NAME=value
// prefixes on sh -c, so a name bash manages (GROUPS) loses its value here as
// it does on a host. The step's own map is not changed.
func l6ExecShape(a tr.Action, vals map[string]string) tr.Action {
	var names []string
	for k := range a.Params {
		if name, ok := strings.CutPrefix(k, "env."); ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var line []string
	for _, name := range names {
		v := a.Params["env."+name]
		if x, ok := vals[name]; ok {
			v = x
		}
		line = append(line, name+"="+shellQuote(v))
	}
	line = append(line, "sh", "-c", shellQuote(a.Params["cmd"]))
	a.Params = map[string]string{"cmd": strings.Join(line, " ")}
	return a
}

func l6Step(t *testing.T, s *tr.Scenario, idx map[string]int, phase, marker string) tr.Action {
	t.Helper()
	for _, a := range s.Phases[idx[phase]].Actions {
		if a.Action == "exec" && strings.Contains(a.Params["cmd"], marker) {
			return a
		}
	}
	t.Fatalf("no exec step in %s holding %q", phase, marker)
	return tr.Action{}
}

// The guards refuse before anything runs: steps spaced under 600 s from a
// heal to the next cut, a hold under 60 s, cut_groups other than 2, a pool
// that is not v001..v<count>; after the plan, no groups or no second relay;
// after the master starts, a format level other than 1 (control 7). The
// scenario's own values pass each.
func TestL6GuardsRefuse(t *testing.T) {
	s, idx := l6Parse(t)
	build := l6Step(t, s, idx, "build", "under 600 s")
	ok := map[string]string{"EXCL": "true", "COUNT": s.Env["count"], "POOL": s.Env["pool"], "NGROUPS": s.Env["cut_groups"],
		"PRE": s.Env["pre_seconds"], "HOLD": s.Env["hold_seconds"], "AFTER": s.Env["after_seconds"], "RH": s.Env["recovery_hold_seconds"]}
	if code, out := l6Guard(t, build, ok); code != 0 {
		t.Fatalf("the scenario's own values refused: %d %s", code, out)
	}
	for name, bad := range map[string]map[string]string{
		"spacing 599 s":    {"PRE": "179"},
		"hold 59 s":        {"HOLD": "59"},
		"one group":        {"NGROUPS": "1"},
		"no groups":        {"NGROUPS": ""},
		"pool not v001..":  {"POOL": "v001 v002"},
		"not exclusive":    {"EXCL": "false"},
		"spacing not a nr": {"AFTER": "5m"},
	} {
		vals := map[string]string{}
		for k, v := range ok {
			vals[k] = v
		}
		for k, v := range bad {
			vals[k] = v
		}
		if code, out := l6Guard(t, build, vals); code != 2 {
			t.Errorf("%s: exit %d, want 2 (refused): %s", name, code, out)
		}
	}
	topo := l6Step(t, s, idx, "build", "not two relays")
	good := map[string]string{"RA": "10.88.22.1", "GA": "v001 v002", "GB": "v003 v004", "RPA": "22004", "RPB": "22005"}
	if code, out := l6Guard(t, topo, good); code != 0 {
		t.Fatalf("a two-group topology refused: %d %s", code, out)
	}
	for name, bad := range map[string]map[string]string{
		"no topology": {"RA": ""}, "no group a": {"GA": ""}, "no group b": {"GB": ""}, "no relay b": {"RPB": ""}, "one relay twice": {"RPB": "22004"},
	} {
		vals := map[string]string{}
		for k, v := range good {
			vals[k] = v
		}
		for k, v := range bad {
			vals[k] = v
		}
		if code, out := l6Guard(t, topo, vals); code != 2 {
			t.Errorf("%s: exit %d, want 2 (refused): %s", name, code, out)
		}
	}
	// Control 7: the format level. A fake sw-block answers the line.
	format := l6Step(t, s, idx, "master", "format-level")
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		answer string
		want   int
	}{{"format level 1", 0}, {"format level 0", 2}, {"format level 2", 2}, {"", 2}} {
		fake := "#!/bin/sh\necho '" + c.answer + "'\n"
		if c.answer == "" {
			fake = "#!/bin/sh\nexit 1\n"
		}
		if err := os.WriteFile(filepath.Join(work, "bin", "sw-block"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		code, out := l6Guard(t, format, map[string]string{"WORK": filepath.ToSlash(work), "MP": "22003", "WANT": s.Env["format_level"]})
		if code != c.want {
			t.Errorf("format answer %q: exit %d, want %d: %s", c.answer, code, c.want, out)
		}
	}
	if code, _ := l6Guard(t, format, map[string]string{"WORK": filepath.ToSlash(work), "MP": "22003", "WANT": "0"}); code != 2 {
		t.Error("format_level 0 accepted")
	}
	// The format level is also recorded (v3_op_format_level) before the check.
	rec := -1
	for i, a := range s.Phases[idx["master"]].Actions {
		if a.Action == "v3_op_format_level" {
			rec = i
		}
	}
	if rec < 0 || !strings.Contains(s.Phases[idx["master"]].Actions[rec+1].Params["cmd"], "format-level") {
		t.Error("no v3_op_format_level record right before the format check")
	}
}

// H >= the re-grant barrier: a cut holder's last renewal is at or before the
// cut, so its lease deadline is at most cut + 30 s (core/authority/
// authority.go:270 workspaceTTL) and its barrier at most cut + 30 + 20 s
// (the skew bound, core/authority/workspace.go:485-489, cmd/blockmaster/
// main.go:141); checks.json net_cut's serving bound is 30 - 20/2 = 20 s of
// the same two numbers. 50 s < H = 60 s, and the judge's HOLD_MIN_S is the
// same 50. The cut's fail-safe exceeds the longest cut plus the barrier,
// the longest cut covers the hold and the load's stop, and regrant_seconds
// is checks.json recovery regrant.
func TestL6HoldPassesTheRegrantBarrier(t *testing.T) {
	s, _ := l6Parse(t)
	const ttl, skew = 30, 20
	raw, err := os.ReadFile("product/checks.json")
	if err != nil {
		t.Fatal(err)
	}
	var checks struct {
		NetCut struct {
			Bound int `json:"serving_bound_seconds"`
		} `json:"net_cut"`
	}
	if err := json.Unmarshal(raw, &checks); err != nil {
		t.Fatal(err)
	}
	if checks.NetCut.Bound != ttl-skew/2 {
		t.Fatalf("checks.json net_cut serving_bound_seconds %d, not TTL %d - skew %d / 2: the barrier's numbers moved", checks.NetCut.Bound, ttl, skew)
	}
	hold := l6Int(t, s, "hold_seconds")
	if barrier := ttl + skew; hold <= barrier {
		t.Errorf("hold %d s does not pass the re-grant barrier (cut + %d s at most)", hold, barrier)
	}
	src, err := os.ReadFile("../../checkers/overload_judge.py")
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?m)^HOLD_MIN_S = 30 \+ 20$`).Find(src); m == nil {
		t.Error("the judge's HOLD_MIN_S is not the lease 30 + the skew 20")
	}
	if l6Int(t, s, "cut_failsafe_seconds") <= l6Int(t, s, "cut_max_seconds")+l6Int(t, s, "regrant_seconds") {
		t.Errorf("the fail-safe does not exceed the longest cut plus the barrier")
	}
	if l6Int(t, s, "cut_max_seconds") < hold+30 {
		t.Errorf("cut_max_seconds %s does not cover the hold %d s plus the load's stop (30 s)", s.Env["cut_max_seconds"], hold)
	}
	regrant := -1
	var rec struct {
		Recovery []struct {
			Term    string `json:"term"`
			Seconds int    `json:"seconds"`
		} `json:"recovery"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	for _, r := range rec.Recovery {
		if r.Term == "regrant" {
			regrant = r.Seconds
		}
	}
	if regrant < 0 || l6Int(t, s, "regrant_seconds") != regrant {
		t.Errorf("regrant_seconds %s, checks.json recovery regrant %d", s.Env["regrant_seconds"], regrant)
	}
}

// R4, the unit's start limit (deploy/systemd/sw-blockvolume.service:10-11:
// 10 starts in 600 s): each cut volume starts once at attach and is
// relaunched once per cut (the judge's L2 fails a second), the cuts at
// least the step spacing apart (after_seconds + recovery_hold_seconds +
// pre_seconds, at least 600 s from a heal to the next cut, plus the hold).
// Over the schedule, the most starts of one volume in any 600 s window is at
// most 2 (group A: its attach and the 1x relaunch, then the 2x relaunch in a
// later window), well under 10.
func TestL6StartsPerWindowStayUnderTheUnitLimit(t *testing.T) {
	s, _ := l6Parse(t)
	const window, limit, restartSec = 600.0, 10, 5.0
	pre, hold := float64(l6Int(t, s, "pre_seconds")), float64(l6Int(t, s, "hold_seconds"))
	spacing := float64(l6Int(t, s, "after_seconds") + l6Int(t, s, "recovery_hold_seconds") + l6Int(t, s, "pre_seconds"))
	if spacing < window {
		t.Fatalf("steps spaced %.0f s from a heal to the next cut, under %.0f s", spacing, window)
	}
	// The earliest each start can come: group A's attach at 0 (the baseline
	// and the probe lead only push the cuts later, so they are left out),
	// its 1x relaunch at the fence (cut + 20 s) + RestartSec, its 2x
	// relaunch one hold and one spacing later.
	cut1 := pre
	starts := []float64{0, cut1 + 20 + restartSec, cut1 + hold + spacing + 20 + restartSec}
	most := 0
	for _, from := range starts {
		n := 0
		for _, at := range starts {
			if at >= from && at < from+window {
				n++
			}
		}
		most = max(most, n)
	}
	if most > 2 || most >= limit {
		t.Errorf("%d starts of one volume in a 600 s window (starts at %v), want at most 2 (limit %d)", most, starts, limit)
	}
	if math.Abs(starts[2]-starts[1]) < window {
		t.Errorf("the two relaunches %.0f s apart, inside one window", starts[2]-starts[1])
	}
}

// The default port_base keeps the whole port plan below 32768 (Linux's
// stock ip_local_port_range: the preflight refuses a listener there), relay
// B (P+5) included.
func TestL6PortPlanBelowTheStockEphemeralRange(t *testing.T) {
	s, _ := l6Parse(t)
	pb := l6Int(t, s, "port_base")
	if pb+10002 >= 32768 {
		t.Errorf("port_base %d puts the gRPC ports at %d..%d, inside the stock range", pb, pb+10000, pb+10002)
	}
	raw, err := os.ReadFile(l6Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`-env port_base=([0-9]+)`).FindSubmatch(raw); m == nil {
		t.Error("no example port_base in the header")
	} else if n, _ := strconv.Atoi(string(m[1])); n+10002 >= 32768 {
		t.Errorf("the example command's port_base %d is inside the stock range", n)
	}
	v, err := planVars(map[string]string{"port_base": s.Env["port_base"], "run_tag": "l6a", "volumes": s.Env["pool"], "cut_volumes": s.Env["cut_volumes"], "cut_groups": "2"})
	if err != nil {
		t.Fatalf("the scenario's own plan refused: %v", err)
	}
	if v["cut_relay_port_b"] != strconv.Itoa(pb+5) || v["cut_group_a"] != "v001 v002" || v["cut_group_b"] != "v003 v004" {
		t.Errorf("the scenario's plan: relay B %q, groups %q / %q", v["cut_relay_port_b"], v["cut_group_a"], v["cut_group_b"])
	}
}
