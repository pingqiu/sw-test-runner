package v3block

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// The store-full cell (X5): the scenario parses and validates against the
// registry; its twin is a declared mode; every step of the cell from the
// fill on is its own parallel phase with a capacity sampler at one
// interval that ends once that step answered (until_complete: the step's
// operation verb, until: its observation verb), under the step's own
// condition; the fill rounds after the first run only under fault fill
// while the last fill cut answered ok; four cuts follow the fill; the
// start after the kill, its exit record and the unit's relaunches watched;
// the next cut only after a start that served.
func TestX5StoreFullScenario(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/x5-store-full.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	// A run gives the product checkout (the unit file is read from it).
	s.Env["product_src"] = "/src"
	if errs := tr.ValidateAgainstRegistry(s, r); len(errs) != 0 {
		t.Fatalf("validate: %v", errs)
	}
	if errs := tr.ValidateVars(s, r); len(errs) != 0 {
		t.Fatalf("vars: %v", errs)
	}
	if !slices.Equal(s.EnvEnums["fault"], []string{"fill", "none"}) || s.Env["fault"] != "fill" {
		t.Fatalf("fault %q of %v: the cell and its twin", s.Env["fault"], s.EnvEnums["fault"])
	}
	if s.Env["gen_pool"] != "v001" || s.Env["weed_volume_max"] != "2" || s.Env["sample_interval_seconds"] != "10" {
		t.Fatalf("pool %q, store slots %q, sample interval %q", s.Env["gen_pool"], s.Env["weed_volume_max"], s.Env["sample_interval_seconds"])
	}
	// The relaunches are watched for the shipped unit's whole
	// StartLimitIntervalSec (600 s), so a start limit reached is seen.
	if s.Env["supervise_seconds"] != "600" {
		t.Errorf("supervise_seconds %q: the watch covers the unit's 600 s interval", s.Env["supervise_seconds"])
	}
	// The builds of record: the run header carries the product's and the
	// runner's commits, saved by the provenance phase before the build.
	header, saved := false, map[string]bool{}
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if p.Name == "provenance" && a.SaveAs != "" {
				saved[a.SaveAs] = true
			}
			if a.Action == "v3_run_header" && a.Params["product_sha"] == "{{ product_sha }}" && a.Params["runner_sha"] == "{{ runner_sha }}" {
				header = true
			}
		}
	}
	if !header || !saved["product_sha"] || !saved["runner_sha"] {
		t.Errorf("run header with the builds of record: header %v, saved %v", header, saved)
	}
	// The verb each step's sampler waits for.
	verbOf := map[string][2]string{
		"v3_op_fill": {"until_complete", "fill"}, "v3_op_cut": {"until_complete", "cut"}, "v3_op_read": {"until_complete", "read"},
		"v3_op_kill": {"until_complete", "kill"}, "v3_op_restart": {"until_complete", "restart"}, "v3_op_verify": {"until", "verify"},
		"v3_op_holder_exit": {"until", "holder_exit"}, "v3_op_healthy": {"until", "healthy"},
	}
	cell, cutsAfterFill, sawFill, paced := false, 0, false, false
	// The product's cut handles (four per holder incarnation, each held to
	// its cut's end + timeout_seconds + 5 s): the pace covers that lifetime.
	pace, _ := strconv.Atoi(s.Env["cut_pace_seconds"])
	cutT, _ := strconv.Atoi(s.Env["cut_timeout_seconds"])
	if cutT <= 0 || pace < cutT+5 {
		t.Errorf("cut_pace_seconds %q, cut_timeout_seconds %q: the pace must be at least the cut's window + 5 s", s.Env["cut_pace_seconds"], s.Env["cut_timeout_seconds"])
	}
	var order []string
	for _, p := range s.Phases {
		if p.Name == "fill-r1" {
			cell = true
		}
		if p.Name == "teardown" {
			cell = false
		}
		if !cell {
			continue
		}
		if !p.Parallel {
			t.Errorf("phase %s: the cell's steps run beside their sampler (parallel)", p.Name)
			continue
		}
		var sampler *tr.Action
		var steps []tr.Action
		for i := range p.Actions {
			if p.Actions[i].Action == "v3_sample_resources" {
				if sampler != nil {
					t.Errorf("phase %s: two samplers", p.Name)
				}
				sampler = &p.Actions[i]
			} else {
				steps = append(steps, p.Actions[i])
			}
		}
		// The pace before cut-1: the sampler alone, for cut_pace_seconds.
		if p.Name == "cut-pace" {
			paced = true
			if sampler == nil || len(steps) != 0 || sampler.Params["duration_seconds"] != "{{ cut_pace_seconds }}" ||
				sampler.Params["until"] != "" || sampler.Params["until_complete"] != "" {
				t.Errorf("phase cut-pace: the sampler alone for cut_pace_seconds, got %v and %d steps", sampler, len(steps))
			}
			continue
		}
		if p.Name == "cut-1" && !paced {
			t.Errorf("cut-1 comes with no cut-pace phase before it: the earlier cuts' handles may all be held")
		}
		if sampler == nil || len(steps) == 0 {
			t.Errorf("phase %s: a sampler and its step", p.Name)
			continue
		}
		if sampler.Params["interval_seconds"] != "{{ sample_interval_seconds }}" || sampler.Params["weed_master"] == "" || sampler.Params["store_dir"] == "" {
			t.Errorf("phase %s: the sampler %v takes no store sample at the cell's interval", p.Name, sampler.Params)
		}
		for _, a := range steps {
			want, ok := verbOf[a.Action]
			if !ok {
				t.Errorf("phase %s: step %s has no known verb", p.Name, a.Action)
				continue
			}
			if sampler.Params[want[0]] != want[1] {
				t.Errorf("phase %s: the sampler waits for %s=%q, the step %s answers %s %s", p.Name, want[0], sampler.Params[want[0]], a.Action, want[0], want[1])
			}
			// A sampler under a condition shares its step's.
			if sampler.When != nil && (a.When == nil || a.When.Var != sampler.When.Var || a.When.Equals != sampler.When.Equals) {
				t.Errorf("phase %s: the sampler's condition %v is not its step's %v", p.Name, sampler.When, a.When)
			}
		}
		order = append(order, steps[0].Action)
		if strings.HasPrefix(p.Name, "fill-r") && p.Name != "fill-r1" || strings.HasPrefix(p.Name, "cut-r") && p.Name != "cut-r1" {
			for _, a := range p.Actions {
				if a.When == nil || a.When.Var != "fill_cut" || a.When.Equals != "ok" {
					t.Errorf("phase %s: a later fill round runs only while the last fill cut answered ok", p.Name)
				}
			}
		}
		if p.Name == "cut-r1" {
			for _, a := range steps {
				if (a.When.Equals == "fill") != (a.SaveAs == "fill_cut") {
					t.Errorf("phase cut-r1: only the fill mode's cut sets fill_cut (%s saves %q)", a.When.Equals, a.SaveAs)
				}
			}
		}
		if p.Name == "cut-r4" {
			sawFill = true
			continue
		}
		if sawFill && steps[0].Action == "v3_op_cut" && strings.HasPrefix(p.Name, "cut-") && len(p.Name) == len("cut-1") {
			cutsAfterFill++
		}
		if p.Name == "cut-after-start" && (steps[0].When == nil || steps[0].When.Var != "restarted" || steps[0].When.Equals != "ok") {
			t.Errorf("the cut after the start runs only after a start that served")
		}
		if p.Name == "kill" || p.Name == "restart" {
			if steps[0].Params["process"] != "blockvolume:0" {
				t.Errorf("phase %s: %s of %q, want v001's holder", p.Name, steps[0].Action, steps[0].Params["process"])
			}
		}
	}
	if cutsAfterFill != 4 {
		t.Errorf("%d cuts after the fill, the cell asks four", cutsAfterFill)
	}
	want := []string{"v3_op_fill", "v3_op_cut", "v3_op_fill", "v3_op_cut", "v3_op_fill", "v3_op_cut", "v3_op_fill", "v3_op_cut",
		"v3_op_cut", "v3_op_cut", "v3_op_cut", "v3_op_cut", "v3_op_read", "v3_op_verify", "v3_op_kill", "v3_op_restart",
		"v3_op_holder_exit", "v3_op_healthy", "v3_op_cut", "v3_op_read", "v3_op_verify"}
	if !slices.Equal(order, want) {
		t.Fatalf("the cell's steps %v, want %v", order, want)
	}
	// The judge reads the history and the checkers' DUR and VF.
	judge := s.Phases[len(s.Phases)-1]
	last := judge.Actions[len(judge.Actions)-1]
	if !strings.Contains(last.Params["cmd"], `"$JUDGE" "$HIST" --mode "$MODE" --checks "$CHECKS"`) || last.Params["env.JUDGE"] != "{{ runner_src }}/checkers/x5_judge.py" {
		t.Fatalf("the judge step: %v", last.Params)
	}
}
