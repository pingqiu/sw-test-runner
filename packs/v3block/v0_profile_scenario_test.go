package v3block

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

const v0ProfileScenario = "../../scenarios/v3block/v0-holder-profile.yaml"

// sharedWithV0Scale names what of the profile scenario differs from
// v0-scale's: its setup and end phases (each the same steps) and its first
// operations (create, attach, [fill], first cut: v0-scale's operations up to
// its first write).
func sharedWithV0Scale(scale, prof *tr.Scenario) []string {
	phase := func(s *tr.Scenario, name string) *tr.Phase {
		for i := range s.Phases {
			if s.Phases[i].Name == name {
				return &s.Phases[i]
			}
		}
		return nil
	}
	var out []string
	for _, n := range []string{"provenance", "build", "store", "master", "teardown", "judge"} {
		a, b := phase(scale, n), phase(prof, n)
		if a == nil || b == nil || !reflect.DeepEqual(*a, *b) {
			out = append(out, "phase "+n)
		}
	}
	a, b := phase(scale, "operations"), phase(prof, "operations")
	if a == nil || b == nil {
		return append(out, "no operations phase")
	}
	k := 0
	for k < len(a.Actions) && a.Actions[k].Action != "v3_op_write" {
		k++
	}
	if k == len(a.Actions) || len(b.Actions) < k || !reflect.DeepEqual(a.Actions[:k], b.Actions[:k]) {
		out = append(out, fmt.Sprintf("the first %d operations", k))
	}
	for _, s := range []*tr.Scenario{scale, prof} {
		for _, k := range []string{"holder_memory_limit_mib", "holder_cpu_profile_dir"} {
			if v, ok := s.Env[k]; !ok || v != "" {
				out = append(out, fmt.Sprintf("%s: env %s %q (declared, empty: the product default)", s.Name, k, v))
			}
		}
	}
	return out
}

// The profile scenario's setup, end and first operations are v0-scale's, step
// for step. Red control: one changed param in either is reported.
func TestV0HolderProfileSharesV0Scale(t *testing.T) {
	load := func() (*tr.Scenario, *tr.Scenario) {
		a, err := tr.ParseFile(v0Scenario)
		if err != nil {
			t.Fatal(err)
		}
		b, err := tr.ParseFile(v0ProfileScenario)
		if err != nil {
			t.Fatal(err)
		}
		return a, b
	}
	a, b := load()
	if d := sharedWithV0Scale(a, b); len(d) != 0 {
		t.Fatalf("differs from v0-scale: %v", d)
	}
	for name, mutate := range map[string]func(a, b *tr.Scenario){
		"a store step":         func(a, b *tr.Scenario) { b.Phases[2].Actions[0].Timeout = "6m" },
		"the builds of record": func(a, b *tr.Scenario) { b.Phases[0].Actions[1].Params["cmd"] = "echo 0123456" },
		"the attach":           func(a, b *tr.Scenario) { b.Phases[len(b.Phases)-3].Actions[3].Params["ready_seconds"] = "60" },
		"the judge":            func(a, b *tr.Scenario) { a.Phases[len(a.Phases)-1].Actions[0].Node = "other" },
		"a limit by default":   func(a, b *tr.Scenario) { a.Env["holder_memory_limit_mib"] = "2048" },
	} {
		a, b := load()
		mutate(a, b)
		if d := sharedWithV0Scale(a, b); len(d) == 0 {
			t.Errorf("%s changed: not reported", name)
		}
	}
}

// The profile scenario through the real engine with recording handlers: it
// loads and validates, every parameter resolves, its operations are create,
// attach, [fill], first cut, profile start, write, cut, profile stop,
// [heap profile] and snapshot, each between observations of v1, and the
// attach runs with the run's memory limit and the resolved profile
// directory in its vars. The heap profile runs only with heap_profile on:
// off (the default) the operations are the ones without it. Red control: a
// heap_profile value it does not know is refused at load.
func TestV0HolderProfileScenario(t *testing.T) {
	reg := tr.NewRegistry()
	RegisterPack(reg)
	{
		s, err := tr.ParseFile(v0ProfileScenario)
		if err != nil {
			t.Fatal(err)
		}
		if s.Env["heap_profile"] != "" {
			t.Errorf("heap_profile defaults to %q, want off", s.Env["heap_profile"])
		}
		s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
		for _, v := range []string{"true", "yes", "1"} {
			s.Env["heap_profile"] = v
			if p := tr.ValidateVars(s, reg); len(p) == 0 {
				t.Errorf("heap_profile=%q: not refused at load", v)
			}
		}
	}
	for _, c := range []struct{ pattern, heap string }{{"zero", ""}, {"perchunk", ""}, {"perchunk", "on"}} {
		pattern := c.pattern
		t.Run(pattern+"/heap="+c.heap, func(t *testing.T) {
			s, err := tr.ParseFile(v0ProfileScenario)
			if err != nil {
				t.Fatal(err)
			}
			s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
			if p := tr.ValidateVars(s, reg); len(p) != 0 {
				t.Fatalf("does not validate: %v", p)
			}
			s.Env["pattern"], s.Env["holder_memory_limit_mib"], s.Env["heap_profile"] = pattern, "2048", c.heap
			s.Env["bundle_dir"], s.Env["artifacts_dir"], s.Env["run_id"] = "/bundle", "/bundle/artifacts", "run-1"
			var mu sync.Mutex
			type step struct {
				action string
				params map[string]string
			}
			var steps []step
			var bad []string
			handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
				mu.Lock()
				defer mu.Unlock()
				for k, v := range a.Params {
					if strings.Contains(v, "{{") {
						bad = append(bad, fmt.Sprintf("%s %s=%q", a.Action, k, v))
					}
				}
				steps = append(steps, step{a.Action, a.Params})
				switch {
				case a.Action == "exec" && strings.Contains(a.Params["cmd"], "PB + 5"):
					return map[string]string{"value": "22005"}, nil
				case a.Action == "exec" && a.Params["env.D"] == "" && strings.Contains(a.Params["cmd"], "cpu-profile"):
					return map[string]string{"value": a.Params["env.WORK"] + "/log/cpu-profile"}, nil
				case a.Action == "v3_op_attach":
					if actx.Vars["holder_memory_limit_mib"] != "2048" || actx.Vars["holder_cpu_profile_dir"] != "/w/log/cpu-profile" {
						bad = append(bad, fmt.Sprintf("attach vars: limit %q dir %q", actx.Vars["holder_memory_limit_mib"], actx.Vars["holder_cpu_profile_dir"]))
					}
				}
				return map[string]string{"value": "ok"}, nil
			}
			r := tr.NewRegistry()
			for _, name := range []string{"exec", "collect_path", "v3_history_end", "v3_run_plan", "v3_run_header", "v3_op_spec", "v3_op_create", "v3_op_attach",
				"v3_op_fill", "v3_op_write", "v3_op_cut", "v3_op_snapshot", "v3_op_observe", "v3_op_cpu_profile", "v3_op_heap_profile"} {
				r.RegisterFunc(name, tr.TierCore, handler)
			}
			actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{"work": "/w", "master_port": "1", "weed_filer_grpc_port": "2", "nqn_prefix": "nqn.x-", "holder_base_port": "3",
				"weed_master_port": "4", "weed_master_grpc_port": "5", "weed_volume_port": "6", "weed_volume_grpc_port": "7", "weed_filer_port": "8",
				"slots": "21 31", "listeners": "-/127.0.0.1/1", "netns_name": "v0-x"}, Log: func(string, ...interface{}) {}}
			res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
			if res.Status != tr.StatusPass {
				t.Fatalf("status %s error %q", res.Status, res.Error)
			}
			for _, b := range bad {
				t.Error(b)
			}
			var ops []string
			for i, st := range steps {
				if !strings.HasPrefix(st.action, "v3_op_") || st.action == "v3_op_spec" || st.action == "v3_op_observe" {
					continue
				}
				ops = append(ops, strings.TrimSpace(st.action+" "+st.params["phase"]))
				if i == 0 || i+1 >= len(steps) || steps[i-1].action != "v3_op_observe" || steps[i+1].action != "v3_op_observe" ||
					steps[i-1].params["volume"] != "v1" || steps[i+1].params["volume"] != "v1" {
					t.Errorf("%s (step %d) is not between observations of v1", st.action, i)
				}
			}
			want := []string{"v3_op_create", "v3_op_attach"}
			if pattern == "perchunk" {
				want = append(want, "v3_op_fill")
			}
			want = append(want, "v3_op_cut", "v3_op_cpu_profile start", "v3_op_write", "v3_op_cut", "v3_op_cpu_profile stop")
			if c.heap == "on" {
				want = append(want, "v3_op_heap_profile")
			}
			want = append(want, "v3_op_snapshot")
			if strings.Join(ops, ", ") != strings.Join(want, ", ") {
				t.Errorf("operations %v, want %v", ops, want)
			}
		})
	}
}
