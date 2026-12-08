package v3block

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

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
	if scenario.Env["hold_1x"] != "15s" || scenario.Env["hold_2x"] != "30s" {
		t.Fatal("missing measured outage sizes")
	}
	if scenario.Name != "v3block-l5-two-restart-profile" {
		t.Fatalf("unexpected scenario name %q", scenario.Name)
	}
	observe, err := time.ParseDuration(scenario.Env["observe_after"])
	recovery, recoveryErr := strconv.Atoi(scenario.Env["recovery_deadline_seconds"])
	if err != nil || recoveryErr != nil || recovery != 180 || observe < time.Duration(recovery+10)*time.Second {
		t.Fatalf("observation %s must cover the %d s deadline and a probe interval", observe, recovery)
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
		} else if phase.Actions[1].Action != "v3_op_healthy" || phase.Actions[2].Action != "v3_op_stop_master" {
			t.Fatalf("%s must observe live holder incarnations before stopping the master", step)
		}
	}
	starts := map[string]string{}
	for _, action := range phases["series-start"].Actions {
		if action.Action == "v3_background" && action.Params["mode"] == "start" &&
			action.Params["volumes"] == "{{ live_volumes }}" {
			starts[action.Params["name"]] = action.Params["run"]
		}
	}
	if !reflect.DeepEqual(starts, map[string]string{"sampler": "v3_sample_resources", "probes": "v3_probe_series"}) {
		t.Fatalf("sampler and probe producers: %v", starts)
	}
	if !phases["teardown"].Always || !phases["collect"].Always {
		t.Fatal("teardown and collection must run on failure")
	}
	collect := phases["collect"].Actions
	if len(collect) == 0 || collect[0].Action != "v3_history_end" {
		t.Fatal("the bundle must close its typed history before collecting artifacts")
	}
	if report := collect[len(collect)-1].Params["cmd"]; !strings.Contains(report, "from soak_verdict import attribute_restarts, master_windows, read") {
		t.Fatal("the evidence report must use the shared soak reader and attribution")
	}
	built, recorded := false, false
	for _, action := range phases["build"].Actions {
		if action.Params["env.PINNED_PRODUCT_BUILD"] == "{{ runner_src }}/scenarios/v3block/build-product-clean.sh" {
			built = true
		}
		if action.Action == "v3_run_header" && action.Params["product_build_dir"] == "{{ work }}/bin" {
			recorded = built
		}
	}
	if !recorded {
		t.Fatal("build the pinned product before recording its binary digests")
	}
}
