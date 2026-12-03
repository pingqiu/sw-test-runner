package testrunner_test

import (
	"reflect"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// chunk-lifecycle-detach is chunk-lifecycle without the restored volume's
// restart and second read-back: its restore phase drops the target's
// restart, the sampled second read-back (the tgt.read2 sampler's start, the
// second verify, the sampler's stop), and its judge drops the step that
// reads that sampler's file. Everything else is the base's, action by
// action: the target's first full read-fill, the delete phase (both stops
// and deletes, the refused re-create, the leak check at the end), every
// other phase and the judge's checks. The expected list is derived from the
// base, so a change to either file that is not mirrored in the other fails.
func TestChunkLifecycleDetachIsTheBaseWithoutTheRestartAndSecondReadBack(t *testing.T) {
	base, err := tr.ParseFile("scenarios/public/chunk-lifecycle.yaml")
	if err != nil {
		t.Fatal(err)
	}
	v, err := tr.ParseFile("scenarios/public/chunk-lifecycle-detach.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if v.Name != "chunk-lifecycle-detach" {
		t.Errorf("name %q", v.Name)
	}

	mentionsRead2 := func(a tr.Action) bool {
		for k, x := range a.Params {
			if strings.Contains(k, "read2") || strings.Contains(x, "read2") {
				return true
			}
		}
		return false
	}

	// The base's actions the variant drops: in the restore phase, the run from
	// the target's restart through the stop of the tgt.read2 sampler (the
	// restart, the sampler's start, the second verify, the sampler's stop);
	// in the judge phase, the step that reads tgt.read2.jsonl.
	type at struct{ phase, action int }
	drop := map[at]bool{}
	restore, judge := -1, -1
	for i, p := range base.Phases {
		switch p.Name {
		case "restore":
			restore = i
		case "judge":
			judge = i
		}
	}
	if restore < 0 || judge < 0 {
		t.Fatalf("the base has no restore or no judge phase (restore %d, judge %d)", restore, judge)
	}
	start, end := -1, -1
	for j, a := range base.Phases[restore].Actions {
		if a.Action == "v3_op_restart" && a.Params["volume"] == "tgt" {
			if start >= 0 {
				t.Fatal("the base's restore phase restarts the target twice")
			}
			start = j
		}
		if a.Action == "v3_sample_cut" && a.Params["mode"] == "stop" && strings.Contains(a.Params["out"], "tgt.read2.jsonl") {
			end = j
		}
	}
	if start < 0 || end < 0 || end != start+3 {
		t.Fatalf("the base's restore phase no longer has the restart, sampler start, second verify, sampler stop run (restart at %d, stop at %d)", start, end)
	}
	want := []string{"v3_op_restart", "v3_sample_cut", "v3_op_load", "v3_sample_cut"}
	for k := 0; k < 4; k++ {
		a := base.Phases[restore].Actions[start+k]
		if a.Action != want[k] || a.Params["volume"] != "tgt" {
			t.Fatalf("the base's restore action %d is %s on %q, want %s on tgt", start+k, a.Action, a.Params["volume"], want[k])
		}
		drop[at{restore, start + k}] = true
	}
	if second := base.Phases[restore].Actions[start+2]; second.Params["mode"] != "verify" {
		t.Fatalf("the base's second read-back is not a verify: %v", second.Params)
	}
	for j, a := range base.Phases[judge].Actions {
		if a.Action == "exec" && strings.Contains(a.Params["env.IN"], "tgt.read2.jsonl") {
			drop[at{judge, j}] = true
		}
	}
	if len(drop) != 5 {
		t.Fatalf("the base has %d actions to drop, want 5 (4 in restore, 1 in judge)", len(drop))
	}
	// No other action of the base mentions read2: else dropping these would leave a dangling reference.
	for i, p := range base.Phases {
		for j, a := range p.Actions {
			if mentionsRead2(a) && !drop[at{i, j}] {
				t.Errorf("the base's %s action %d (%s) mentions read2 but is not dropped", p.Name, j, a.Action)
			}
		}
	}

	// The variant: the base's phases, in order, each with the base's actions less the dropped ones.
	if len(v.Phases) != len(base.Phases) {
		t.Fatalf("%d phases, the base has %d", len(v.Phases), len(base.Phases))
	}
	for i, bp := range base.Phases {
		vp := v.Phases[i]
		exp := bp
		exp.Actions = nil
		for j, a := range bp.Actions {
			if !drop[at{i, j}] {
				exp.Actions = append(exp.Actions, a)
			}
		}
		if !reflect.DeepEqual(vp, exp) {
			if vp.Name != exp.Name || len(vp.Actions) != len(exp.Actions) {
				t.Errorf("phase %d: %q with %d actions, want %q with %d", i, vp.Name, len(vp.Actions), exp.Name, len(exp.Actions))
				continue
			}
			for j := range exp.Actions {
				if !reflect.DeepEqual(vp.Actions[j], exp.Actions[j]) {
					t.Errorf("phase %s action %d: %+v, want %+v", vp.Name, j, vp.Actions[j], exp.Actions[j])
				}
			}
			if !reflect.DeepEqual(vp.Actions, exp.Actions) {
				continue
			}
			t.Errorf("phase %s: its settings differ from the base's", vp.Name)
		}
	}

	// The restored volume is still read in full once before its detach.
	verifies := 0
	for _, a := range v.Phases[restore].Actions {
		if a.Action == "v3_op_load" && a.Params["volume"] == "tgt" && a.Params["mode"] == "verify" {
			verifies++
		}
	}
	if verifies != 1 {
		t.Errorf("the variant's restore phase verifies the target %d times, want 1 (the full read-fill)", verifies)
	}

	// Every var, node, target, artifact rule and timeout of the base, with the same value.
	if !reflect.DeepEqual(v.Env, base.Env) {
		for k, x := range base.Env {
			if y, ok := v.Env[k]; !ok || y != x {
				t.Errorf("env %s: %q (present %v), the base has %q", k, y, ok, x)
			}
		}
		for k := range v.Env {
			if _, ok := base.Env[k]; !ok {
				t.Errorf("env %s is not the base's", k)
			}
		}
	}
	if !reflect.DeepEqual(v.Topology, base.Topology) {
		t.Errorf("topology %+v, the base has %+v", v.Topology, base.Topology)
	}
	if !reflect.DeepEqual(v.Targets, base.Targets) || !reflect.DeepEqual(v.Artifacts, base.Artifacts) ||
		!reflect.DeepEqual(v.Cluster, base.Cluster) || !reflect.DeepEqual(v.Metadata, base.Metadata) {
		t.Error("targets, artifacts, cluster or metadata differ from the base's")
	}
	if v.Timeout != base.Timeout || v.AlwaysTimeout != base.AlwaysTimeout {
		t.Errorf("timeouts %v / %v, the base has %v / %v", v.Timeout, v.AlwaysTimeout, base.Timeout, base.AlwaysTimeout)
	}

	// Nothing left in the variant refers to the dropped read-back.
	for _, p := range v.Phases {
		for j, a := range p.Actions {
			if mentionsRead2(a) {
				t.Errorf("the variant's %s action %d (%s) still mentions read2", p.Name, j, a.Action)
			}
		}
	}
}
