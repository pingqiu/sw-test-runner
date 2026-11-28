package v3block

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const t5Scenario = "../../scenarios/v3block/t5-upgrade.yaml"

// T5 R9: the upgrade row's skeleton is registered and phased as a run:
// build (two products), store, master, setup, upgrade, procedures, then
// teardown and the judge, always.
func TestT5ScenarioActionsRegisteredAndPhases(t *testing.T) {
	s, err := tr.ParseFile(t5Scenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", p.Name, a.Action)
			}
		}
	}
	want := []string{"build", "store", "master", "setup", "upgrade", "procedures", "teardown", "judge"}
	var got []string
	for _, p := range s.Phases {
		got = append(got, p.Name)
		if p.Always != (p.Name == "teardown" || p.Name == "judge") {
			t.Errorf("phase %s: always=%v", p.Name, p.Always)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("phases %v, want %v", got, want)
	}
}

// The order the row asks for, and the binaries each step uses. Run through
// the engine with every action stubbed, recording each step and the bin_dir
// it resolves:
//   - the two builds (build-pair.sh) before anything starts; the old master
//     spawned from bin/old;
//   - the setup on bin/old: v1 written, v2 with two snapshots, v3 a restore
//     of v2's first;
//   - upgrade step 1: the graceful stop, then the swap of the blockmaster to
//     bin/new, before any holder moves;
//   - step 2: each volume's return to its own host, then its holder from
//     bin/new, observed and read back before the next volume;
//   - step 3: the CLI's bin_dir switched to bin/new after the last holder;
//     every later typed operation resolves bin/new, every earlier one
//     bin/old;
//   - procedures 1, 2 and 5 after the switch; teardown and the judge last.
//
// Red controls: the same run with the product loop ON names the interval
// on the master's command line, and OFF names none.
func TestT5ScenarioOrderAndBinaries(t *testing.T) {
	for _, loop := range []string{"", "30s"} {
		t.Run("loop="+loop, func(t *testing.T) {
			s, err := tr.ParseFile(t5Scenario)
			if err != nil {
				t.Fatal(err)
			}
			s.Env["product_src_old"], s.Env["product_src_new"], s.Env["runner_src"], s.Env["weed"] = "/old", "/new", "/runner", "/bin/weed"
			s.Env["product_loop_interval"] = loop
			s.Env["bundle_dir"], s.Env["artifacts_dir"], s.Env["run_id"] = "/bundle", "/bundle/artifacts", "run-1"
			var mu sync.Mutex
			var steps, bad []string
			var masterCmd, loopEnv string
			handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
				mu.Lock()
				defer mu.Unlock()
				for k, v := range a.Params {
					if strings.Contains(v, "{{") {
						bad = append(bad, fmt.Sprintf("%s %s=%q", a.Action, k, v))
					}
				}
				bin := ""
				if strings.HasPrefix(a.Action, "v3_op_") && a.Action != "v3_op_spec" {
					bin = opParam(a, actx, "bin_dir")
				}
				steps = append(steps, strings.Join(strings.Fields(fmt.Sprintf("%s %s %s %s bin=%s", a.Action, a.Params["volume"], a.Params["process"], a.Params["swap_bin_dir"], bin)), " "))
				if a.Action == "exec" && strings.Contains(a.Params["cmd"], " spawn ") && strings.Contains(a.Params["cmd"], "blockmaster") {
					masterCmd, loopEnv = a.Params["cmd"], a.Params["env.LOOP"]
				}
				if a.Action == "exec" && a.SaveAs == "bin_dir" {
					return map[string]string{"value": a.Params["env.NEW"]}, nil
				}
				return map[string]string{"value": "ok"}, nil
			}
			r := tr.NewRegistry()
			for _, name := range []string{"exec", "collect_path", "v3_history_end", "v3_run_plan", "v3_op_spec", "v3_op_create", "v3_op_attach", "v3_op_write", "v3_op_read",
				"v3_op_snapshot", "v3_op_restore", "v3_op_move", "v3_op_move_same", "v3_op_observe", "v3_op_stop_master", "v3_op_swap", "v3_op_healthy"} {
				r.RegisterFunc(name, tr.TierCore, handler)
			}
			actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{"work": "/w", "master_port": "1", "weed_filer_grpc_port": "2", "nqn_prefix": "nqn.x-", "holder_base_port": "3",
				"weed_master_port": "4", "weed_master_grpc_port": "5", "weed_volume_port": "6", "weed_volume_grpc_port": "7", "weed_filer_port": "8"}, Log: func(string, ...interface{}) {}}
			res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
			if res.Status != tr.StatusPass {
				t.Fatalf("status %s error %q", res.Status, res.Error)
			}
			for _, b := range bad {
				t.Error(b)
			}
			idx := func(prefix string) int {
				for i, s := range steps {
					if strings.HasPrefix(s, prefix) {
						return i
					}
				}
				t.Fatalf("no step %q in\n%s", prefix, strings.Join(steps, "\n"))
				return -1
			}
			for _, o := range [][2]string{
				{"v3_op_snapshot v2", "v3_op_restore v2"},
				{"v3_op_restore v2", "v3_op_stop_master"},
				{"v3_op_stop_master", "v3_op_swap blockmaster /w/bin/new"},
				{"v3_op_swap blockmaster /w/bin/new", "v3_op_move_same v1"},
				{"v3_op_move_same v1", "v3_op_attach v1 /w/bin/new"},
				{"v3_op_attach v1 /w/bin/new", "v3_op_move_same v2"},
				{"v3_op_attach v2 /w/bin/new", "v3_op_move_same v3"},
				{"v3_op_attach v3 /w/bin/new", "v3_op_move v1"},
				{"v3_op_move v1", "v3_op_restore v2 bin=/w/bin/new"},
			} {
				if a, b := idx(o[0]), idx(o[1]); a >= b {
					t.Errorf("%q (step %d) is not before %q (step %d)", o[0], a, o[1], b)
				}
			}
			sw := -1
			for i, s := range steps {
				if s == "exec bin=" && i > idx("v3_op_attach v3 /w/bin/new") && sw < 0 {
					sw = i // the CLI switch: the first exec after the last holder's swap
				}
			}
			if sw < 0 || sw > idx("v3_op_move v1") {
				t.Fatalf("no CLI switch between the last holder's swap and the procedures:\n%s", strings.Join(steps, "\n"))
			}
			for i, s := range steps {
				if !strings.HasPrefix(s, "v3_op_") || strings.HasPrefix(s, "v3_op_spec") {
					continue
				}
				want := map[bool]string{true: "bin=/w/bin/old", false: "bin=/w/bin/new"}[i < sw]
				if !strings.HasSuffix(s, want) {
					t.Errorf("step %d %q: want %s", i, s, want)
				}
			}
			if loopEnv != loop {
				t.Errorf("the master's LOOP is %q, want %q", loopEnv, loop)
			}
			if !strings.Contains(masterCmd, `"$WORK/bin/old/blockmaster"`) {
				t.Errorf("the master does not start from bin/old: %q", masterCmd)
			}
			if !strings.Contains(masterCmd, `${LOOP:+--lifecycle-product-loop-interval "$LOOP"}`) {
				t.Errorf("the master's command line does not take the loop interval: %q", masterCmd)
			}
			n := len(steps)
			if !strings.HasPrefix(steps[n-5], "exec") || !strings.HasPrefix(steps[n-4], "v3_history_end") || !strings.HasPrefix(steps[n-1], "exec") {
				t.Errorf("the run does not end with teardown, log collection and the checkers: %q", steps[n-5:])
			}
		})
	}
}
