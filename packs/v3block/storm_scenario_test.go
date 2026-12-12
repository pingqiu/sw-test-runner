package v3block

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// The storm scenario through the real engine with recording handlers: every
// parameter the actions get is resolved, the guests, the driver and the
// sampler run in one parallel phase over one span (the guests' and the
// sampler's duration is the idle baseline plus the storm, the driver starts
// after the baseline), the driver gets the first master's pid, the checker
// gets the final check's count, and teardown runs when a phase fails. It
// proves the wiring, not the product.
func TestStormScenarioWiring(t *testing.T) {
	for _, fail := range []string{"", "claim-work", "cancel-before-claim", "v3_vs_attach", "v3_vs_guest", "v3_vs_storm"} {
		t.Run("fail="+fail, func(t *testing.T) {
			s, err := tr.ParseFile("../../scenarios/v3block/storm.yaml")
			if err != nil {
				t.Fatal(err)
			}
			s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if fail == "claim-work" || fail == "cancel-before-claim" {
				s.Env["storm_work_claim"] = "claimed"
				s.Env["__run_storm_work_claim"] = "claimed"
			}
			if fail == "cancel-before-claim" {
				cancel()
			}
			var mu sync.Mutex
			var calls []tr.Action
			handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
				mu.Lock()
				calls = append(calls, a)
				n := len(calls)
				mu.Unlock()
				if a.SaveAs == "__run_storm_work_claim" {
					if fail == "claim-work" {
						return map[string]string{"value": "claimed"}, fmt.Errorf("work already claimed")
					}
					return map[string]string{"value": "claimed"}, nil
				}
				if a.Action == fail && a.Params["mode"] != "verify" {
					if fail == "v3_vs_storm" {
						cancel() // interrupt the active storm, as Ctrl-C does
					}
					return nil, fmt.Errorf("injected")
				}
				switch {
				case a.Action == "v3_vs_stop":
					if a.Params["disconnect_run_controllers"] != "true" {
						t.Error("always teardown does not sweep run-owned connecting controllers")
					}
				case a.Action == "v3_start_blockmaster" && a.SaveAs != "":
					actx.Vars[a.SaveAs+"_pid"] = fmt.Sprint(100 + n)
				case a.Action == "v3_vs_mount":
					actx.Vars["mount_failed"] = "0"
				case a.Action == "v3_vs_guest" && a.Params["mode"] == "verify":
					actx.Vars["final_refused"], actx.Vars["final_unknown"], actx.Vars["final_volumes"] = "0", "0", "4"
				case a.Action == "v3_vs_storm":
					actx.Vars["storm_master_pid"] = "777"
				}
				return map[string]string{"value": "ok"}, nil
			}
			r := tr.NewRegistry()
			for _, name := range []string{"exec", "v3_start_blockmaster", "v3_vs_spec", "v3_vs_create", "v3_vs_attach", "v3_vs_mount",
				"v3_vs_guest", "v3_vs_storm", "v3_vs_sample", "v3_vs_stop"} {
				r.RegisterFunc(name, tr.TierCore, handler)
			}
			actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
			res := tr.NewEngine(r, nil).Run(ctx, s, actx)
			if (res.Status == tr.StatusPass) != (fail == "") {
				t.Fatalf("status %s error %q", res.Status, res.Error)
			}
			if fail == "claim-work" {
				if len(calls) != 1 || calls[0].SaveAs != "__run_storm_work_claim" {
					t.Fatalf("a losing claimant dispatched %d actions, want only the claim", len(calls))
				}
				return
			}
			if fail == "cancel-before-claim" {
				if len(calls) != 0 {
					t.Fatalf("a cancelled claimant dispatched %d actions, want none", len(calls))
				}
				return
			}
			seen := map[string]int{}
			var guestRun, storm, sample, check, verify tr.Action
			for _, a := range calls {
				seen[a.Action]++
				for k, v := range a.Params {
					if strings.Contains(v, "{{") {
						t.Errorf("%s param %s unresolved: %q", a.Action, k, v)
					}
				}
				switch {
				case a.Action == "v3_vs_guest" && a.Params["mode"] == "run":
					guestRun = a
				case a.Action == "v3_vs_guest" && a.Params["mode"] == "verify":
					verify = a
				case a.Action == "v3_vs_storm":
					storm = a
				case a.Action == "v3_vs_sample":
					sample = a
				case a.Action == "exec" && strings.Contains(a.Params["cmd"], "storm_check.py"):
					check = a
				}
			}
			if seen["v3_vs_stop"] != 1 {
				t.Errorf("teardown: stop %d", seen["v3_vs_stop"])
			}
			switch fail {
			case "v3_vs_storm":
				return // the cut-short run goes straight to always teardown
			case "v3_vs_attach": // nothing was mounted: no coverage is claimed
				if check.Action != "" || verify.Action != "" {
					t.Errorf("verify %v, checker %v ran although no volume was mounted", verify.Action != "", check.Action != "")
				}
				return
			case "v3_vs_guest": // the guests may have acknowledged writes: they are still checked
				if check.Action == "" {
					t.Errorf("a failed guest run skipped the integrity check")
				}
				return
			}
			if guestRun.Params["duration_seconds"] != "4500" || sample.Params["duration_seconds"] != "4500" ||
				storm.Params["start_after_seconds"] != "900" || storm.Params["duration_seconds"] != "3600" {
				t.Errorf("spans: guests %s, sampler %s, storm after %s for %s", guestRun.Params["duration_seconds"], sample.Params["duration_seconds"],
					storm.Params["start_after_seconds"], storm.Params["duration_seconds"])
			}
			if storm.Params["master_pid"] == "" || storm.Params["master_start"] == "" || storm.Params["master_bin"] == "" || storm.Params["events"] == "" {
				t.Errorf("storm params %v", storm.Params)
			}
			if check.Params["env.REFUSED"] != "0" || check.Params["env.UNKNOWN"] != "0" || check.Params["env.VOLS"] != "4" {
				t.Errorf("checker env %v", check.Params)
			}
		})
	}
}

// The storm's three actions share one parallel phase, and only the driver
// may write the volume set (two writers would conflict at the phase's end).
func TestStormScenarioRunsItsLoadInOneParallelPhase(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/storm.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.Phases {
		if p.Name != "storm" {
			continue
		}
		var names []string
		for _, a := range p.Actions {
			names = append(names, a.Action)
		}
		if !p.Parallel || strings.Join(names, " ") != "v3_vs_guest v3_vs_storm v3_vs_sample" {
			t.Fatalf("storm phase parallel=%v actions %v", p.Parallel, names)
		}
		return
	}
	t.Fatal("no storm phase")
}

// stormScenario is storm.yaml as the engine reads it.
func stormScenario(t *testing.T) *tr.Scenario {
	t.Helper()
	s, err := tr.ParseFile("../../scenarios/v3block/storm.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The scenario's defaults pass the driver's own spare predicate.
func TestStormScenarioSparesMatchTheDriversPredicate(t *testing.T) {
	s := stormScenario(t)
	storm, _ := strconv.Atoi(s.Env["storm_seconds"])
	every, _ := strconv.Atoi(s.Env["restore_every_seconds"])
	spares, _ := strconv.Atoi(s.Env["spares"])
	if need := stormSparesNeeded(storm, time.Duration(every)*time.Second); spares < need {
		t.Fatalf("default spares %d; the driver needs %d for %d s every %d s", spares, need, storm, every)
	}
}
