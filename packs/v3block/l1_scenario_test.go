package v3block

import (
	"path/filepath"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

func TestL1ScenarioJoinsBothLoadsBeforeRecovery(t *testing.T) {
	s, err := tr.ParseFile(filepath.Join("..", "..", "scenarios", "v3block", "l1-hot-volume.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
	r := tr.NewRegistry()
	actions.RegisterCore(r)
	RegisterPack(r)
	if problems := tr.ValidateAgainstRegistry(s, r); len(problems) != 0 {
		t.Fatal(problems)
	}
	phases := map[string]int{}
	for i, phase := range s.Phases {
		phases[phase.Name] = i + 1
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		start, load, stop := phases["step-"+step+"-start"], phases["step-"+step+"-load"], phases["step-"+step+"-recovery"]
		if start == 0 || !(start < load && load < stop) {
			t.Fatalf("%s must start, join both loads, then recover", step)
		}
		p := s.Phases[load-1]
		if !p.Parallel || len(p.Actions) != 2 {
			t.Fatalf("%s must schedule write/cut and snapshot churn together", step)
		}
		for i, want := range []string{"v3_capacity_load", "v3_snapshot_churn"} {
			a := p.Actions[i]
			if a.Action != want || a.Params["volumes"] != "v001" || a.Params["step"] != step {
				t.Fatalf("%s load %d: %+v", step, i, a)
			}
			if step != "baseline" {
				rate := []string{"{{ write_rate }}", "{{ snapshot_rate }}"}[i]
				if a.Params["rate"] != rate || a.Params["rate_factor"] != step[:1] || a.Params["measured_rate"] != "" || a.When == nil {
					t.Fatalf("%s needs the recorded rate for each workload: %+v", step, a)
				}
			}
		}
		recovery := s.Phases[stop-1].Actions
		if len(recovery) < 3 || recovery[0].Action != "v3_load_step" || recovery[0].Params["edge"] != "stop" ||
			recovery[1].Action != "v3_snapshot_churn" || recovery[1].Params["mode"] != "drain" ||
			recovery[2].Action != "v3_op_read" || recovery[2].Params["probe"] != "true" {
			t.Fatalf("%s needs the stop edge, intent drain and readout in order", step)
		}
	}
	for _, name := range []string{"teardown", "judge"} {
		if i := phases[name]; i == 0 || !s.Phases[i-1].Always {
			t.Fatalf("%s must run even on failure", name)
		}
	}
}
