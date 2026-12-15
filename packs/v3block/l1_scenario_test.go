package v3block

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
			if (i == 1 && a.Params["source"] != "snapshot") || a.Action != want || a.Params["volumes"] != "v001" || a.Params["step"] != step {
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
			recovery[1].Action != "v3_snapshot_churn" || recovery[1].Params["mode"] != "drain" || recovery[1].Params["source"] != "snapshot" ||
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

func TestL1ScenarioRecordsHoldersInSamplerLedger(t *testing.T) {
	s, err := tr.ParseFile(filepath.Join("..", "..", "scenarios", "v3block", "l1-hot-volume.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const launcher = "{{ runner_src }}/scenarios/v3block/m0-own.sh"
	if got := s.Env["own_script"]; got != launcher {
		t.Fatalf("holder attach must use the resource sampler's ownership ledger: own_script = %q, want %q", got, launcher)
	}
}

func TestL1FinalizersRequireBothWorkersJoined(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		name := "joined"
		if stuck {
			name = "stuck"
		}
		t.Run(name, func(t *testing.T) {
			scenario, err := tr.ParseFile(filepath.Join("..", "..", "scenarios", "v3block", "l1-hot-volume.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			if scenario.AlwaysTimeout.Duration < 48*time.Minute {
				t.Fatal("cleanup budget must cover both joins, teardown, close, collection and four judges")
			}
			phases := []tr.Phase{{Name: "fixture", Actions: []tr.Action{{Action: "fixture"}}}}
			for _, phase := range scenario.Phases {
				if phase.Always {
					phases = append(phases, phase)
				}
			}
			phases[1].Actions[0].Params["wait_seconds"] = "1"
			scenario.Phases = phases
			actx, _ := deadlineCtx(t, &fakeNode{})
			defer actx.History.Close()
			actx.Vars["run_tag"] = "l1test"
			keys := []bgKey{{actx.History, "probes"}, {actx.History, "sampler"}}
			stopped := [2]bool{}
			for i, key := range keys {
				done := make(chan struct{})
				bgMu.Lock()
				bgRuns[key] = &bgRun{action: key.name, done: done, cancel: func() {
					stopped[i] = true
					if !stuck || i == 1 {
						close(done)
					}
				}}
				bgMu.Unlock()
				t.Cleanup(func() {
					bgMu.Lock()
					delete(bgRuns, key)
					bgMu.Unlock()
				})
			}
			registry := tr.NewRegistry()
			registry.RegisterFunc("fixture", tr.TierCore, func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
				return nil, nil
			})
			registry.RegisterFunc("v3_background", tr.TierBlock, v3Background)
			var finalized []string
			for _, action := range []string{"exec", "collect_path", "v3_history_end"} {
				registry.RegisterFunc(action, tr.TierCore, func(_ context.Context, _ *tr.ActionContext, act tr.Action) (map[string]string, error) {
					finalized = append(finalized, act.Action)
					return nil, nil
				})
			}
			result := tr.NewEngine(registry, nil).Run(context.Background(), scenario, actx)
			if !stopped[0] || !stopped[1] {
				t.Fatalf("both workers must be stopped, got %v", stopped)
			}
			if stuck {
				if result.Status != tr.StatusFail || !strings.Contains(result.Error, "preserving the fixture") || len(finalized) != 0 {
					t.Fatalf("stuck join must report failure and preserve fixture and history: %s %q %v", result.Status, result.Error, finalized)
				}
			} else if result.Status != tr.StatusPass || strings.Join(finalized, ",") != "exec,v3_history_end,collect_path,exec,exec,exec,exec" {
				t.Fatalf("joined workers allow teardown, seal and assessment: %s %q %v", result.Status, result.Error, finalized)
			}
		})
	}
}
