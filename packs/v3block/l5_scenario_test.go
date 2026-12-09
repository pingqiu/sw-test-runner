package v3block

import (
	"context"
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
	for _, action := range collect {
		if action.When == nil || action.When.Var != "workers_settled" || action.When.Equals != "settled" {
			t.Fatalf("collection %s must be gated on worker settlement", action.Action)
		}
	}
	if report := collect[len(collect)-1].Params["env.REPORT"]; !strings.HasSuffix(report, "/l5-restart-evidence.py") {
		t.Fatal("missing shared restart report")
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

func TestL5ScenarioRecordsHoldersInSamplerLedger(t *testing.T) {
	scenario, _ := l5Scenario(t)
	const launcher = "{{ runner_src }}/scenarios/v3block/m0-own.sh"
	if got := scenario.Env["own_script"]; got != launcher {
		t.Fatalf("holder attach and restart need the ownership ledger: own_script = %q, want %q", got, launcher)
	}
}

func TestL5PreservesEachExitSnapshotBeforeTheNextFault(t *testing.T) {
	scenario, phases := l5Scenario(t)
	positions := make(map[string]int)
	for i, phase := range scenario.Phases {
		positions[phase.Name] = i + 1
	}
	for _, tc := range []struct {
		step, before string
	}{
		{"baseline", "step-1x"},
		{"1x", "step-2x"},
		{"2x", "teardown"},
	} {
		name := "save-exits-" + tc.step
		pos := positions[name]
		if pos <= positions["step-"+tc.step] || pos >= positions[tc.before] {
			t.Errorf("%s must follow step-%s and precede %s", name, tc.step, tc.before)
			continue
		}
		actions := phases[name].Actions
		if len(actions) != 1 || actions[0].Action != "exec" || actions[0].Params["env.STEP"] != tc.step {
			t.Errorf("%s must preserve its own snapshot", name)
		}
	}
	for _, action := range phases["teardown"].Actions {
		if action.Action == "exec" && action.Params["env.OWN"] != "{{ runner_src }}/scenarios/v3block/m0-own.sh" {
			t.Errorf("teardown must expand the runner source in the action, got %q", action.Params["env.OWN"])
		}
	}
}

func TestL5ObservesHolderIncarnationsAfterEachStop(t *testing.T) {
	_, phases := l5Scenario(t)
	for _, step := range []string{"1x", "2x"} {
		actions := phases["step-"+step].Actions
		observed := false
		for i := 0; i+2 < len(actions); i++ {
			stop, sample, hold := actions[i], actions[i+1], actions[i+2]
			if stop.Action == "v3_op_stop_master" && sample.Action == "v3_op_holder_liveness" &&
				sample.Node == stop.Node && sample.Params["volumes"] == "{{ live_volumes }}" &&
				hold.Action == "sleep" && hold.Params["duration"] == "{{ hold_"+step+" }}" {
				observed = true
			}
		}
		if !observed {
			t.Errorf("%s must observe all live holders after stopping the master and before sleeping", step)
		}
	}
}

func TestL5EarlyHealthyCannotAdvanceTheNextFault(t *testing.T) {
	scenario, phases := l5Scenario(t)
	scenario.Phases = []tr.Phase{phases["step-1x"], phases["step-2x"]}
	registry := tr.NewRegistry()
	healthyCalls, stops := 0, 0
	var elapsed time.Duration
	// The fake never emits a write witness, and healthy always answers early.
	for _, name := range []string{"v3_load_step", "v3_op_healthy", "v3_op_stop_master", "v3_op_holder_liveness", "v3_op_restart", "sleep"} {
		registry.RegisterFunc(name, tr.TierBlock, func(_ context.Context, _ *tr.ActionContext, action tr.Action) (map[string]string, error) {
			switch action.Action {
			case "v3_op_healthy":
				healthyCalls++
			case "v3_op_stop_master":
				stops++
				if stops == 2 && elapsed < 190*time.Second {
					t.Errorf("second fault began after %s with no successful writes", elapsed)
				}
			case "sleep":
				wait, err := time.ParseDuration(action.Params["duration"])
				if err != nil {
					return nil, err
				}
				if wait >= 190*time.Second {
					elapsed += wait
				}
			}
			return nil, nil
		})
	}
	result := tr.NewEngine(registry, t.Logf).Run(t.Context(), scenario, &tr.ActionContext{Vars: scenario.Env})
	if result.Status != tr.StatusPass || healthyCalls != 4 || stops != 2 {
		t.Fatalf("early healthy control: status %s, healthy %d, stops %d", result.Status, healthyCalls, stops)
	}
}
