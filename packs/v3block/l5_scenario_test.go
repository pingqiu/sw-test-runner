package v3block

import (
	"reflect"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

func l5Scenario(t *testing.T) (*tr.Scenario, map[string]tr.Phase) {
	t.Helper()
	scenario, err := tr.ParseFile("../../scenarios/v3block/l5-restart-storm.yaml")
	if err != nil {
		t.Fatal(err)
	}
	scenario.Env["product_src"], scenario.Env["runner_src"], scenario.Env["weed"] = "/src", "/runner", "/weed"
	registry := tr.NewRegistry()
	actions.RegisterCore(registry)
	RegisterPack(registry)
	if problems := tr.ValidateAgainstRegistry(scenario, registry); len(problems) != 0 {
		t.Fatalf("scenario validation: %v", problems)
	}
	phases := make(map[string]tr.Phase)
	for _, phase := range scenario.Phases {
		phases[phase.Name] = phase
	}
	return scenario, phases
}

func TestL5ScenarioWiresRestartEvidence(t *testing.T) {
	scenario, phases := l5Scenario(t)
	if scenario.Env["hold_1x"] != "15s" || scenario.Env["hold_2x"] != "30s" ||
		scenario.Env["record_holder_exit"] != "true" {
		t.Fatal("missing measured outage sizes or exit evidence")
	}
	for _, step := range []string{"baseline", "1x", "2x"} {
		phase := phases["step-"+step]
		if len(phase.Actions) < 2 {
			t.Fatalf("missing load step %s", step)
		}
		var faultActions []string
		for _, action := range phase.Actions {
			switch action.Action {
			case "v3_op_stop_master":
				faultActions = append(faultActions, action.Action)
			case "v3_op_restart":
				faultActions = append(faultActions, action.Action+":"+action.Params["process"])
			}
		}
		first, last := phase.Actions[0], phase.Actions[len(phase.Actions)-1]
		if first.Action != "v3_load_step" || first.Params["step"] != step || first.Params["edge"] != "start" ||
			last.Action != "v3_load_step" || last.Params["step"] != step || last.Params["edge"] != "stop" {
			t.Fatalf("%s has no complete load window", step)
		}
		if step == "baseline" {
			if len(faultActions) != 0 {
				t.Fatalf("baseline injected faults: %v", faultActions)
			}
		} else if !reflect.DeepEqual(faultActions, []string{"v3_op_stop_master", "v3_op_restart:blockmaster"}) {
			t.Fatalf("%s fault actions: %v", step, faultActions)
		}
	}
	if !phases["teardown"].Always || !phases["judge"].Always {
		t.Fatal("teardown and judgment must run on failure")
	}
	for _, a := range phases["judge"].Actions {
		if a.Action == "exec" && strings.Contains(a.Params["cmd"], "--cell restart") {
			return
		}
	}
	t.Fatal("missing overload restart judge")
}
