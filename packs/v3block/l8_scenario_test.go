package v3block

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const l8Scenario = "../../scenarios/v3block/l8-snapshot-storm.yaml"

// The L-8 snapshot storm skeleton loads (every var it reads is set, every
// action registered) and wires the overload judge's producers: the
// sampler and the probe series start in the background before the first
// step and stop after the last; each step (baseline, 1x, 2x) is its
// load_step start, the load, its load_step stop; after each stop every
// live volume's probe lbas are read (probe true, the probe's client: the
// typed read that settles an unknown probe write), observed (placement)
// and verified; the background series are stopped again in the teardown
// (if started); the judge phase closes the history and runs the overload
// judge once per step.
func TestL8ScenarioWiresTheOverloadJudgesProducers(t *testing.T) {
	s, err := tr.ParseFile(l8Scenario)
	if err != nil {
		t.Fatal(err)
	}
	s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
	full := tr.NewRegistry() // as swblock registers: the core actions and this pack
	actions.RegisterCore(full)
	RegisterPack(full)
	if p := tr.ValidateAgainstRegistry(s, full); len(p) != 0 {
		t.Fatalf("refused at load: %v", p)
	}
	idx := map[string]int{}
	for i, ph := range s.Phases {
		idx[ph.Name] = i
	}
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
	bg := func(ph string, mode string) map[string]tr.Action {
		out := map[string]tr.Action{}
		for _, a := range s.Phases[idx[ph]].Actions {
			if a.Action == "v3_background" && a.Params["mode"] == mode {
				out[a.Params["name"]] = a
			}
		}
		return out
	}
	starts := bg("series-start", "start")
	if starts["sampler"].Params["run"] != "v3_sample_resources" || starts["probes"].Params["run"] != "v3_probe_series" {
		t.Fatalf("series-start: %v", starts)
	}
	pr := starts["probes"].Params
	for k, want := range map[string]string{"lbas": "{{ probe_lbas }}", "load_blocks": "{{ load_blocks }}", "every_seconds": "{{ probe_every_seconds }}",
		"probe_client": "{{ probe_client }}", "volumes": "{{ pool }}"} {
		if pr[k] != want {
			t.Errorf("probe series %s = %q, want %q", k, pr[k], want)
		}
	}
	if s.Env["probe_every_seconds"] != "10" {
		t.Errorf("probe every %q, want the spec's 10 s", s.Env["probe_every_seconds"])
	}
	for _, ph := range []string{"series-stop", "teardown"} {
		stops := bg(ph, "stop")
		if len(stops) != 2 || stops["sampler"].Action == "" || stops["probes"].Action == "" {
			t.Fatalf("%s: stops %v", ph, stops)
		}
		if ph == "teardown" && (stops["probes"].Params["if_started"] != "true" || stops["sampler"].Params["if_started"] != "true") {
			t.Errorf("teardown stops must tolerate a series never started: %v", stops)
		}
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		// The step's phase: its start record, its window, its stop record,
		// then the drain (every volume's snapshot delete after the anchor,
		// L4's "no intent left") as the phase's last action, before the
		// step's end reads and hold.
		acts := s.Phases[idx["step-"+step]].Actions
		if len(acts) < 4 {
			t.Fatalf("step %s: %d actions", step, len(acts))
		}
		first, last, drain := acts[0], acts[len(acts)-2], acts[len(acts)-1]
		if first.Action != "v3_load_step" || first.Params["step"] != step || first.Params["edge"] != "start" ||
			last.Action != "v3_load_step" || last.Params["step"] != step || last.Params["edge"] != "stop" {
			t.Fatalf("step %s: first %+v stop %+v", step, first, last)
		}
		if drain.Action != "v3_snapshot_churn" || drain.Params["mode"] != "drain" || drain.Params["step"] != step || drain.Params["volumes"] != "{{ pool }}" {
			t.Fatalf("step %s: after the stop record %+v, want the drain of the step on the pool", step, drain)
		}
		acts = acts[:len(acts)-1]
		var loads []tr.Action
		var mid []string
		for _, a := range acts[1 : len(acts)-1] {
			if a.Action == "v3_snapshot_churn" {
				loads = append(loads, a)
			}
			mid = append(mid, a.Action)
		}
		if len(loads) != 1 {
			t.Fatalf("step %s: %d loads", step, len(loads))
		}
		// The load: the stepped-rate snapshot churn on the same N volumes at
		// every step for step_duration; baseline closed loop at inflight 1,
		// its achieved rate saved; 1x and 2x open loop at that rate times 1
		// and 2 (the action multiplies), under the in-flight cap.
		lp := loads[0].Params
		if lp["step"] != step || lp["volumes"] != "{{ pool }}" || lp["duration"] != "{{ step_duration }}" {
			t.Errorf("step %s load: %v", step, lp)
		}
		if step == "baseline" {
			if lp["inflight"] != "1" || lp["rate"] != "" || loads[0].SaveAs != "measured_rate" {
				t.Errorf("baseline load: %v save_as %q", lp, loads[0].SaveAs)
			}
		} else {
			// The base rate: the recorded baseline (Q3) when set, else this
			// run's measured one (the action says which in rate_source).
			factor := map[string]string{"1x": "1", "2x": "2"}[step]
			if lp["inflight"] != "" || lp["rate"] != "{{ recorded_rate }}" || lp["measured_rate"] != "{{ measured_rate }}" ||
				lp["rate_factor"] != factor || lp["max_inflight"] != "{{ churn_max_inflight }}" {
				t.Errorf("step %s load: %v", step, lp)
			}
		}
		// The crash declaration: none at baseline and 1x (nothing but the
		// load inside the window); at 2x the declared kill of the scenario's
		// holder after the load, its relaunch and a healthy point, all
		// inside the window, before the stop record.
		if step != "2x" {
			if first.Params["crash"] != "none" || len(mid) != 1 {
				t.Errorf("step %s: crash %q, window %v", step, first.Params["crash"], mid)
			}
		} else {
			if first.Params["crash"] != "kill {{ crash_process }}" || s.Env["crash_process"] != "blockvolume:0" {
				t.Errorf("step 2x: crash %q, crash_process %q", first.Params["crash"], s.Env["crash_process"])
			}
			if strings.Join(mid, " ") != "v3_snapshot_churn v3_op_kill v3_op_restart v3_op_healthy" {
				t.Fatalf("step 2x window: %v", mid)
			}
			k, r := acts[2], acts[3]
			if k.Params["process"] != "{{ crash_process }}" || r.Params["process"] != "{{ crash_process }}" {
				t.Errorf("step 2x: kill %v restart %v", k.Params, r.Params)
			}
		}
		end := s.Phases[idx["step-"+step+"-end"]].Actions
		got := map[string]tr.Action{}
		for _, a := range end {
			if v := a.Params["volume"]; v != "" {
				got[a.Action+" "+v] = a
			}
		}
		for k := 1; k <= 8; k++ {
			v := fmt.Sprintf("v00%d", k)
			rd, ob, vf := got["v3_op_read "+v], got["v3_op_observe "+v], got["v3_op_verify "+v]
			for _, a := range []tr.Action{rd, ob, vf} {
				if a.When == nil || a.When.Var != "count" || !slices.Equal(a.When.In, liveIn(k)) {
					t.Fatalf("step %s end, %s %s: when %+v, want count in %v", step, a.Action, v, a.When, liveIn(k))
				}
			}
			if rd.Params["probe"] != "true" || rd.Params["client"] != "{{ probe_client }}" || rd.Params["lbas"] != "{{ probe_lbas }}" {
				t.Errorf("step %s end, settle read %s: %v", step, v, rd.Params)
			}
		}
	}
	// The load exists now: nothing refuses to start for want of it, and no
	// declared loop stands in for it.
	raw, err := os.ReadFile(l8Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "NOT BUILT YET") || strings.Contains(string(raw), "load_loop_") || strings.Contains(string(raw), "v3_loop_run") {
		t.Error("the scenario still names the load it lacked (NOT BUILT YET, load_loop_*, v3_loop_run)")
	}
	if v, ok := s.Env["recorded_rate"]; !ok || v != "" {
		t.Errorf("env recorded_rate %q (set %v), want declared and empty by default", v, ok)
	}
	if !strings.Contains(string(raw), "lab only") {
		t.Error("the scenario no longer says it is lab only")
	}
	jacts := s.Phases[idx["judge"]].Actions
	if jacts[0].Action != "v3_history_end" {
		t.Fatal("the judge phase must close the history first")
	}
	judged := map[string]bool{}
	for _, a := range jacts {
		if c := a.Params["cmd"]; strings.HasSuffix(a.Params["env.JUDGE"], "/checkers/overload_judge.py") && strings.Contains(c, `"$JUDGE" "$HIST"`) {
			for _, step := range []string{"baseline", "1x", "2x"} {
				if strings.Contains(c, "--step "+step+" ") {
					judged[step] = true
				}
			}
		}
	}
	for _, a := range jacts {
		if a.Action == "exec" && a.Timeout != "{{ judge_timeout }}" {
			t.Errorf("judge step %v: timeout %q, want the judge_timeout param", a.Params["cmd"], a.Timeout)
		}
	}
	if len(judged) != 3 {
		t.Fatalf("the overload judge runs for steps %v, want baseline, 1x and 2x", judged)
	}
}
