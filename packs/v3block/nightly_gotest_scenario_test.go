package v3block

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The nightly go test scenario through the real engine with recording
// handlers: header, the go test step with every parameter resolved (the two
// fencing round tests, K = 20, the CI's tags and its per-process bound), and
// a judge that runs even when the go test step fails, writes the report and
// gates on GT alone. It proves the wiring, not the product.
func TestNightlyGoTestScenarioWiring(t *testing.T) {
	for _, fail := range []string{"", "v3_go_test"} {
		t.Run("fail="+fail, func(t *testing.T) {
			s, err := tr.ParseFile("../../scenarios/v3block/nightly-gotest.yaml")
			if err != nil {
				t.Fatal(err)
			}
			s.Env["product_src"], s.Env["runner_src"] = "/src", "/runner"
			s.Env["bundle_dir"], s.Env["artifacts_dir"] = "/bundle", "/bundle/artifacts"
			var mu sync.Mutex
			var calls []tr.Action
			handler := func(_ context.Context, _ *tr.ActionContext, a tr.Action) (map[string]string, error) {
				mu.Lock()
				calls = append(calls, a)
				mu.Unlock()
				if a.Action == fail {
					return nil, fmt.Errorf("injected")
				}
				return map[string]string{"value": "ok"}, nil
			}
			r := tr.NewRegistry()
			for _, name := range []string{"exec", "v3_run_header", "v3_go_test", "v3_go_test_teardown", "v3_history_end"} {
				r.RegisterFunc(name, tr.TierCore, handler)
			}
			actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
			res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
			if (res.Status == tr.StatusPass) != (fail == "") {
				t.Fatalf("status %s error %q", res.Status, res.Error)
			}
			var seq []string
			judged := false
			for _, a := range calls {
				seq = append(seq, a.Action)
				for k, v := range a.Params {
					if strings.Contains(v, "{{") {
						t.Errorf("%s param %s unresolved: %q", a.Action, k, v)
					}
				}
				switch a.Action {
				case "v3_go_test":
					want := map[string]string{"product_src": "/src", "runner_src": "/runner", "pkg": "./cmd/blockvolume",
						"tests": "TestFencingRoundHealContinuesThePrimary TestFencingRoundSurvivorRejoins", "count": "20",
						"run_timeout_seconds": "900", "tags": "subprocess chunkstore_integration", "out_dir": "/bundle/artifacts/gotest"}
					for k, v := range want {
						if a.Params[k] != v {
							t.Errorf("v3_go_test %s = %q, want %q", k, a.Params[k], v)
						}
					}
					if _, err := readGoTestParams(a.Params); err != nil {
						t.Errorf("the step's params are refused: %v", err)
					}
				case "v3_go_test_teardown":
					if a.Params["out_dir"] != "/bundle/artifacts/gotest" {
						t.Errorf("teardown out_dir %q", a.Params["out_dir"])
					}
				case "exec":
					if c := a.Params["cmd"]; strings.Contains(c, `python3 -I "$CHECK"`) {
						judged = true
						if !strings.Contains(c, `--checkers "GT" --only`) || a.Params["env.HIST"] != "/bundle/history.jsonl" {
							t.Errorf("judge %q %v", c, a.Params)
						}
					}
				}
			}
			want := "v3_run_header exec v3_go_test v3_go_test_teardown v3_history_end exec exec"
			if got := strings.Join(seq, " "); got != want {
				t.Errorf("steps %q, want %q", got, want)
			}
			if !judged {
				t.Error("no judge step")
			}
		})
	}
}

// Every action the scenario names is registered by the pack (or the core).
func TestNightlyGoTestScenarioActionsAreRegistered(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/nightly-gotest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	RegisterPack(r)
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if strings.HasPrefix(a.Action, "v3_") && !r.Has(a.Action) {
				t.Errorf("%s: %s is not registered", ph.Name, a.Action)
			}
		}
	}
	if s.Env["checkers"] != "GT" {
		t.Errorf("checkers %q, want GT", s.Env["checkers"])
	}
}
