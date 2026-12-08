package v3block

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const l7Scenario = "../../scenarios/v3block/l7-capacity-storm.yaml"

// l7Parse loads the L-7 scenario with the run's required env set, refused
// at load as swblock would refuse it, and indexes its phases by name.
func l7Parse(t *testing.T) (*tr.Scenario, map[string]int) {
	t.Helper()
	s, err := tr.ParseFile(l7Scenario)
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

func l7Seconds(t *testing.T, raw string) float64 {
	t.Helper()
	d, err := time.ParseDuration(raw)
	if err != nil {
		t.Fatalf("duration %q: %v", raw, err)
	}
	return d.Seconds()
}

// The L-7 capacity storm skeleton loads and wires the overload judge's
// producers as L-8 does (the sampler, with the store sample, and the probe
// series around every step; each step its load_step start, its window, its
// stop; each step's end reads every live volume's probe lbas, observes and
// verifies it), with L-7's load: the capacity write load on the same N
// volumes at every step. The baseline measures the rate (closed loop at
// inflight 1, saved as measured_rate); 1x and 2x run the open loop at the
// recorded rate (else the measured one) times 1 and 2, until the store is
// full, hold, then the capacity add (v3_op_weed_volume_add, its own name,
// ports and directory per step) and the load again for after_duration with
// each volume's cut first; the add and the after-load only when the fill
// answered full. The judge phase runs the overload judge on 1x and 2x with
// --cell capacity --recovery-from store_add.
func TestL7ScenarioWiresTheCapacityStorm(t *testing.T) {
	s, idx := l7Parse(t)
	need := []string{"series-start", "step-baseline", "step-baseline-end", "step-1x", "step-1x-end", "step-2x", "step-2x-end", "series-stop", "teardown", "judge"}
	for i, n := range need {
		if _, ok := idx[n]; !ok {
			t.Fatalf("no phase %s (phases %v)", n, idx)
		}
		if i > 0 && idx[n] <= idx[need[i-1]] {
			t.Fatalf("phase %s is not after %s", n, need[i-1])
		}
	}
	if !s.Phases[idx["teardown"]].Always || !s.Phases[idx["judge"]].Always {
		t.Fatal("teardown and judge must always run")
	}
	bg := func(ph, mode string) map[string]tr.Action {
		out := map[string]tr.Action{}
		for _, a := range s.Phases[idx[ph]].Actions {
			if a.Action == "v3_background" && a.Params["mode"] == mode {
				out[a.Params["name"]] = a
			}
		}
		return out
	}
	starts := bg("series-start", "start")
	sp, pr := starts["sampler"].Params, starts["probes"].Params
	// The store sample (writable volumes) is one of the two full answers:
	// the sampler needs the weed master and the store directory.
	if sp["run"] != "v3_sample_resources" || sp["weed_master"] != "127.0.0.1:{{ weed_master_port }}" || sp["store_dir"] != "{{ work }}/weed/v" {
		t.Fatalf("sampler: %v", sp)
	}
	if pr["run"] != "v3_probe_series" || pr["lbas"] != "{{ probe_lbas }}" || pr["load_blocks"] != "{{ load_blocks }}" ||
		pr["every_seconds"] != "{{ probe_every_seconds }}" || pr["volumes"] != "{{ pool }}" || pr["probe_client"] != "{{ probe_client }}" {
		t.Fatalf("probe series: %v", pr)
	}
	for _, ph := range []string{"series-stop", "teardown"} {
		if stops := bg(ph, "stop"); len(stops) != 2 {
			t.Fatalf("%s: stops %v", ph, stops)
		}
	}
	// The load's lbas lie below load_blocks, the probe lbas at or above it
	// (the probe series refuses otherwise, and the judge's L1 needs it).
	lb, err := strconv.Atoi(s.Env["load_blocks"])
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Fields(s.Env["load_lbas"]) {
		if n, err := strconv.Atoi(l); err != nil || n >= lb {
			t.Errorf("load lba %q not below load_blocks %d", l, lb)
		}
	}
	for _, l := range strings.Fields(s.Env["probe_lbas"]) {
		if n, err := strconv.Atoi(l); err != nil || n < lb {
			t.Errorf("probe lba %q inside the load's lbas (load_blocks %d)", l, lb)
		}
	}
	shared := func(step string, lp map[string]string) {
		t.Helper()
		for k, want := range map[string]string{"step": step, "volumes": "{{ pool }}", "lbas": "{{ load_lbas }}", "load_blocks": "{{ load_blocks }}",
			"cut_every": "{{ cut_every }}", "cut_timeout_seconds": "{{ cut_timeout_seconds }}"} {
			if lp[k] != want {
				t.Errorf("step %s load %s = %q, want %q", step, k, lp[k], want)
			}
		}
	}
	rated := func(step string, lp map[string]string) {
		t.Helper()
		factor := map[string]string{"1x": "1", "2x": "2"}[step]
		if lp["rate"] != "{{ recorded_rate }}" || lp["measured_rate"] != "{{ measured_rate }}" || lp["rate_factor"] != factor ||
			lp["max_inflight"] != "{{ load_max_inflight }}" || lp["inflight"] != "" {
			t.Errorf("step %s load: %v", step, lp)
		}
	}
	ports := map[string]bool{}
	for _, step := range []string{"baseline", "1x", "2x"} {
		acts := s.Phases[idx["step-"+step]].Actions
		if step == "2x" && len(acts) > 0 && acts[0].Action == "v3_op_weed_volume_add" {
			acts = acts[1:] // the room add, before the window (TestL7The2xStepStartsWithRoom)
		}
		first, last := acts[0], acts[len(acts)-1]
		if first.Action != "v3_load_step" || first.Params["step"] != step || first.Params["edge"] != "start" || first.Params["crash"] != "none" ||
			last.Action != "v3_load_step" || last.Params["step"] != step || last.Params["edge"] != "stop" {
			t.Fatalf("step %s: first %+v last %+v", step, first, last)
		}
		mid := acts[1 : len(acts)-1]
		var names []string
		for _, a := range mid {
			names = append(names, a.Action)
		}
		if step == "baseline" {
			if strings.Join(names, " ") != "v3_capacity_load" {
				t.Fatalf("step baseline window: %v", names)
			}
			lp := mid[0].Params
			shared(step, lp)
			if lp["inflight"] != "1" || lp["duration"] != "{{ baseline_duration }}" || lp["min_ok"] != "{{ baseline_min_ok }}" || lp["until"] != "" || lp["rate"] != "" || mid[0].SaveAs != "measured_rate" {
				t.Errorf("baseline load: %v save_as %q", lp, mid[0].SaveAs)
			}
			continue
		}
		if strings.Join(names, " ") != "v3_capacity_load v3_op_weed_volume_add v3_capacity_load" {
			t.Fatalf("step %s window: %v", step, names)
		}
		fill, add, after := mid[0], mid[1], mid[2]
		shared(step, fill.Params)
		rated(step, fill.Params)
		shared(step, after.Params)
		rated(step, after.Params)
		if fill.Params["until"] != "full" || fill.Params["hold"] != "{{ hold }}" || fill.Params["fill_max"] != "{{ fill_max }}" || fill.SaveAs != "full_"+step {
			t.Errorf("step %s fill: %v save_as %q", step, fill.Params, fill.SaveAs)
		}
		if after.Params["duration"] != "{{ after_duration }}" || after.Params["until"] != "" || after.Params["cut_first"] != "true" {
			t.Errorf("step %s after-load: %v", step, after.Params)
		}
		for _, a := range []tr.Action{add, after} {
			if a.When == nil || a.When.Var != "full_"+step || a.When.Equals != "full" {
				t.Errorf("step %s %s: when %+v, want full_%s equals full", step, a.Action, a.When, step)
			}
		}
		ap := add.Params
		wantName := map[string]string{"1x": "weed-volume-2", "2x": "weed-volume-3"}[step]
		if ap["name"] != wantName || ap["weed"] != "{{ weed }}" || ap["weed_master"] != "127.0.0.1:{{ weed_master_port }}" ||
			ap["dir"] != "{{ work }}/weed/v-add-"+step || ap["max"] != "{{ add_max }}" ||
			ap["port"] != "{{ add_port_"+step+" }}" || ap["grpc_port"] != "{{ add_grpc_port_"+step+" }}" {
			t.Errorf("step %s add: %v", step, ap)
		}
		ports[ap["port"]], ports[ap["grpc_port"]] = true, true
		if _, ok := s.Env["full_"+step]; !ok {
			t.Errorf("env does not declare full_%s (the fill's answer)", step)
		}
	}
	if len(ports) != 4 {
		t.Errorf("the adds' ports are not four different vars: %v", ports)
	}
	// The add ports: four free offsets of the run's port block (the
	// listeners take +0..+3, the volumes +10 on), each saved by its own exec.
	offs := map[string]bool{}
	for _, a := range s.Phases[idx["build"]].Actions {
		if !strings.HasPrefix(a.SaveAs, "add_") {
			continue
		}
		if a.Params["env.MP"] != "{{ weed_master_port }}" {
			t.Errorf("%s: env.MP %q", a.SaveAs, a.Params["env.MP"])
		}
		o, err := strconv.Atoi(a.Params["env.OFF"])
		if err != nil || o < 4 || o > 9 || offs[a.Params["env.OFF"]] {
			t.Errorf("%s: offset %q, want a distinct one of 4..9", a.SaveAs, a.Params["env.OFF"])
		}
		offs[a.Params["env.OFF"]] = true
		ports["{{ "+a.SaveAs+" }}"] = false
	}
	for p, unsaved := range ports {
		if unsaved {
			t.Errorf("%s is saved by no build step", p)
		}
	}
	// The load's cuts are every cut of its volumes after its start: no other
	// cut runs in a step or a step's end.
	for _, ph := range s.Phases {
		if strings.HasPrefix(ph.Name, "step-") {
			for _, a := range ph.Actions {
				if a.Action == "v3_op_cut" || a.Action == "v3_op_fill" {
					t.Errorf("phase %s runs %s beside the load", ph.Name, a.Action)
				}
			}
		}
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		got := map[string]tr.Action{}
		for _, a := range s.Phases[idx["step-"+step+"-end"]].Actions {
			if v := a.Params["volume"]; v != "" {
				got[a.Action+" "+v] = a
			}
		}
		for k := 1; k <= 8; k++ {
			v := fmt.Sprintf("v00%d", k)
			for _, n := range []string{"v3_op_read", "v3_op_observe", "v3_op_verify"} {
				a := got[n+" "+v]
				if a.When == nil || a.When.Var != "count" || !slices.Equal(a.When.In, liveIn(k)) {
					t.Fatalf("step %s end, %s %s: when %+v", step, n, v, a.When)
				}
			}
			if rd := got["v3_op_read "+v]; rd.Params["probe"] != "true" || rd.Params["client"] != "{{ probe_client }}" || rd.Params["lbas"] != "{{ probe_lbas }}" {
				t.Errorf("step %s end, settle read %s: %v", step, v, rd.Params)
			}
		}
	}
	if v, ok := s.Env["recorded_rate"]; !ok || v != "" {
		t.Errorf("env recorded_rate %q (set %v), want declared and empty", v, ok)
	}
	raw, err := os.ReadFile(l7Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "lab only") {
		t.Error("the scenario does not say it is lab only")
	}
	jacts := s.Phases[idx["judge"]].Actions
	first := 0
	for first < len(jacts) && jacts[first].Action == "v3_run_header" {
		first++ // the build's contents, recorded before the history closes
	}
	if first >= len(jacts) || jacts[first].Action != "v3_history_end" {
		t.Fatal("the judge phase must close the history first (after the run header)")
	}
	judged := map[string]bool{}
	for _, a := range jacts {
		c := a.Params["cmd"]
		if a.Action == "exec" && a.Timeout != "{{ judge_timeout }}" {
			t.Errorf("judge step %q: timeout %q", c, a.Timeout)
		}
		if !strings.HasSuffix(a.Params["env.JUDGE"], "/checkers/overload_judge.py") {
			continue
		}
		for _, step := range []string{"baseline", "1x", "2x"} {
			if strings.Contains(c, "--step "+step+" ") {
				if !strings.Contains(c, "--cell capacity") || !strings.Contains(c, "--recovery-from store_add") {
					t.Errorf("step %s judged without --cell capacity --recovery-from store_add: %s", step, c)
				}
				judged[step] = true
			}
		}
	}
	// The baseline too: L1-L3 apply to it (no unsafe state, no crash, the
	// typed classes); the judge prints L4 and U5 not applicable.
	if !judged["baseline"] || !judged["1x"] || !judged["2x"] {
		t.Fatalf("the overload judge runs for %v, want baseline, 1x and 2x", judged)
	}
}

// The store's version is read, not only stated: v3_weed_version reads the
// run's weed binary against the declared weed_version (4.56, the version
// U5 and the put-after-add were measured on) in the store phase, before
// any step, so the judge's VERSION line has its record.
func TestL7ReadsTheWeedVersion(t *testing.T) {
	s, _ := l7Parse(t)
	if s.Env["weed_version"] != "4.56" {
		t.Errorf("weed_version %q, want 4.56", s.Env["weed_version"])
	}
	idx := map[string]int{}
	for i, ph := range s.Phases {
		idx[ph.Name] = i
	}
	n := 0
	for i, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action != "v3_weed_version" {
				continue
			}
			n++
			if a.Params["weed"] != "{{ weed }}" || a.Params["declared"] != "{{ weed_version }}" {
				t.Errorf("v3_weed_version params %v", a.Params)
			}
			if i != idx["store"] {
				t.Errorf("v3_weed_version in phase %s, want store (before any step)", ph.Name)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d v3_weed_version steps, want 1", n)
	}
}

// The U5 window: after the first full answer, the hold, the add (at most
// its runner deadline) and the load after it fit in 15 min, so the judge's
// U5 line can be met. The add's cut-first after-load gives every volume a
// cut within L4's 60 s: each cut's own timeout is inside it.
func TestL7WindowFitsU5(t *testing.T) {
	s, _ := l7Parse(t)
	add, err := runnerDeadline("v3_op_weed_volume_add", nil)
	if err != nil {
		t.Fatal(err)
	}
	total := l7Seconds(t, s.Env["hold"]) + add.Seconds() + l7Seconds(t, s.Env["after_duration"])
	if total > 900 {
		t.Errorf("hold %s + the add's deadline %v + after %s = %.0f s, past the 900 s window", s.Env["hold"], add, s.Env["after_duration"], total)
	}
	if l7Seconds(t, s.Env["hold"]) != 300 || l7Seconds(t, s.Env["after_duration"]) != 300 {
		t.Errorf("hold %s after %s: the cell row's 300 s each", s.Env["hold"], s.Env["after_duration"])
	}
	if ct, err := strconv.Atoi(s.Env["cut_timeout_seconds"]); err != nil || ct >= 60 {
		t.Errorf("cut_timeout_seconds %q: a cut must answer inside L4's 60 s", s.Env["cut_timeout_seconds"])
	}
}

// The baseline is the 2x latency bound's reference: the judge's L3 needs
// MIN_BASELINE ok completions of each verb (write, cut) in the baseline
// step, else UNKNOWN. The baseline runs at inflight 1, volumes in turn,
// each volume cut_every writes then a cut, so of every cut_every+1
// operations one is a cut and cut_every are writes; it ends at
// baseline_min_ok ok completions of each verb, baseline_duration its cap.
// The arithmetic, with baseline_op_seconds the slowest operation the sizing
// allows (an assumption until the smoke measures it):
//
//	operations  = baseline_duration / baseline_op_seconds
//	cuts        = operations / (cut_every + 1)       >= MIN_BASELINE
//	writes      = operations x cut_every / (cut_every + 1) >= MIN_BASELINE
//
// i.e. duration x cut rate x N >= MIN_BASELINE, with the cut rate per
// volume 1 / (N x (cut_every + 1) x op_seconds). And the baseline must not
// fill the store before 1x: its uploads, at most (baseline_min_ok + N)
// cuts of cut_every 4 MiB chunks each, stay under half the store.
func TestL7BaselineSizedForTheLatencyReference(t *testing.T) {
	s, _ := l7Parse(t)
	src, err := os.ReadFile("../../checkers/overload_judge.py")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^MIN_BASELINE = (\d+)`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no MIN_BASELINE in the overload judge")
	}
	minBase, _ := strconv.Atoi(string(m[1]))
	num := func(k string) float64 {
		t.Helper()
		f, err := strconv.ParseFloat(s.Env[k], 64)
		if err != nil {
			t.Fatalf("env %s %q: %v", k, s.Env[k], err)
		}
		return f
	}
	minOk, every, n := num("baseline_min_ok"), num("cut_every"), num("count")
	if minOk < float64(minBase) {
		t.Errorf("baseline_min_ok %v below the judge's MIN_BASELINE %d", minOk, minBase)
	}
	opS := l7Seconds(t, s.Env["baseline_op_seconds"])
	ops := l7Seconds(t, s.Env["baseline_duration"]) / opS
	cutRate := 1 / (n * (every + 1) * opS) // per volume
	if cuts := l7Seconds(t, s.Env["baseline_duration"]) * cutRate * n; cuts < float64(minBase) {
		t.Errorf("baseline cuts: duration %s x cut rate %.4f/s x N %v = %.0f, below %d", s.Env["baseline_duration"], cutRate, n, cuts, minBase)
	}
	if writes := ops * every / (every + 1); writes < float64(minBase) {
		t.Errorf("baseline writes: %.0f, below %d", writes, minBase)
	}
	upload := (minOk + n) * every * 4
	store := num("weed_volume_size_mb") * num("weed_volume_max")
	if upload > store/2 {
		t.Errorf("the baseline uploads up to %.0f MiB, more than half the %.0f MiB store: 1x would start full", upload, store)
	}
}

// The L scenarios' default port_base keeps the run's whole port plan (the
// block from port_base, the gRPC ports at port_base+10000..+10002) below
// 32768, the start of Linux's stock ip_local_port_range: the ownership
// preflight refuses any listener inside that range, so a default above it
// refuses the run on a stock host before anything starts (first smoke,
// port_base 24000: gRPC port 34000 refused).
func TestLScenariosPortPlanBelowTheStockEphemeralRange(t *testing.T) {
	for _, path := range []string{l7Scenario, l8Scenario} {
		s, err := tr.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		pb, err := strconv.Atoi(s.Env["port_base"])
		if err != nil {
			t.Fatalf("%s: port_base %q", path, s.Env["port_base"])
		}
		if pb+10002 >= 32768 {
			t.Errorf("%s: port_base %d puts the gRPC ports at %d..%d, inside the stock ip_local_port_range 32768-60999", path, pb, pb+10000, pb+10002)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if m := regexp.MustCompile(`-env port_base=([0-9]+)`).FindSubmatch(raw); m != nil {
			if n, _ := strconv.Atoi(string(m[1])); n+10002 >= 32768 {
				t.Errorf("%s: the example command's port_base %d is inside the stock range too", path, n)
			}
		}
	}
}
