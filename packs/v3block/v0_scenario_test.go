package v3block

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

const v0Scenario = "../../scenarios/v3block/v0-scale.yaml"

// The commits the recording handlers answer for the product's and the
// runner's checkouts (git rev-parse HEAD).
const v0ProductSHA, v0RunnerSHA = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"

// The V0 scale scenario through the real engine with recording handlers,
// for each pattern: it loads, every parameter resolves, its typed
// operations are the ruled list in order (the fill only in pattern
// perchunk), each ruled operation lies between an observation of its volume
// right before and right after it, the observations skip the store's file
// listing (except after a delete, which C7 reads), and the judge runs the
// checkers and then the table writer on the history, collecting no store.
// With loaded_cuts the run adds a third volume v3 (to the run plan and the
// cluster spec, through the loaded-plan phase) and, after the operations:
// v3's create, attach, fill and first cut, each between observations of v3,
// then three phases that each run one long write of v3 and one cut of v3 at
// once, each pair between observations of v3. Without it (the default) the
// steps are the ruled list above and nothing else: every step loaded_cuts
// adds is gated on it.
func TestV0ScenarioIsTheRuledList(t *testing.T) {
	for _, c := range []struct{ pattern, loaded string }{{"zero", "false"}, {"perchunk", "false"}, {"zero", "true"}, {"perchunk", "true"}} {
		pattern, loaded := c.pattern, c.loaded == "true"
		t.Run(pattern+"/loaded_cuts="+c.loaded, func(t *testing.T) {
			s, err := tr.ParseFile(v0Scenario)
			if err != nil {
				t.Fatal(err)
			}
			if s.Env["loaded_cuts"] != "false" || s.Env["loaded_cut_delay"] != "1s" || s.Env["spec_volumes"] != "v1 v2" {
				t.Fatalf("defaults: loaded_cuts %q, loaded_cut_delay %q, spec_volumes %q", s.Env["loaded_cuts"], s.Env["loaded_cut_delay"], s.Env["spec_volumes"])
			}
			defaultBlocks, err := strconv.Atoi(s.Env["durable_blocks"])
			if err != nil {
				t.Fatal(err)
			}
			bash := ""
			if loaded {
				if bash, err = exec.LookPath("bash"); err != nil {
					t.Skip("no bash: the loaded-plan step's command is run")
				}
			}
			// The delay of the loaded cuts is the engine's real sleep: none here.
			s.Env["loaded_cuts"], s.Env["loaded_cut_delay"] = c.loaded, "0s"
			s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
			s.Env["pattern"], s.Env["build_tags"], s.Env["verify_timeout_minutes"] = pattern, "swblock_lab_bigvol", "120"
			s.Env["delete_extra_deadline_seconds"] = "1800"
			s.Env["size_bytes"], s.Env["durable_blocks"], s.Env["chunks"] = "1099511627776", "268435456", "262144"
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
				if strings.HasPrefix(a.Action, "v3_op_") && a.Action != "v3_op_spec" {
					for k, w := range map[string]string{"bin_dir": "/w/bin", "master": "127.0.0.1:1", "filer": "127.0.0.1:2", "root": "/w/vol", "own_script": "/runner/scenarios/v3block/m0-own.sh"} {
						if got := opParam(a, actx, k); got != w {
							bad = append(bad, fmt.Sprintf("%s %s resolved to %q, want %q", a.Action, k, got, w))
						}
					}
				}
				p := map[string]string{}
				for k, v := range a.Params {
					p[k] = v
				}
				steps = append(steps, step{a.Action, p})
				if a.Action == "exec" && strings.Contains(a.Params["cmd"], "PB + 5") {
					return map[string]string{"value": "22005"}, nil
				}
				if a.Action == "exec" && a.SaveAs == "spec_volumes" {
					// The loaded-plan step: its own command, run.
					out, err := v0LoadedPlan(bash, a.Params["cmd"], a.Params["env.SV"])
					if err != nil {
						return nil, err
					}
					return map[string]string{"value": out}, nil
				}
				if a.Action == "exec" && strings.Contains(a.Params["cmd"], "rev-parse HEAD") {
					switch {
					case a.Params["env.SRC"] == "/src":
						return map[string]string{"value": v0ProductSHA}, nil
					case a.Params["env.RUNNER"] == "/runner":
						return map[string]string{"value": v0RunnerSHA}, nil
					}
				}
				if a.Action == "v3_op_observe" && opParam(a, actx, "filer_metrics") != "127.0.0.1:22005" {
					bad = append(bad, "the observation's filer_metrics is "+opParam(a, actx, "filer_metrics"))
				}
				return map[string]string{"value": "ok"}, nil
			}
			r := tr.NewRegistry()
			for _, name := range []string{"exec", "collect_path", "v3_history_end", "v3_run_plan", "v3_run_header", "v3_op_spec", "v3_op_create", "v3_op_attach",
				"v3_op_fill", "v3_op_write", "v3_op_cut", "v3_op_snapshot", "v3_op_kill_term", "v3_op_restart_holder", "v3_op_restore", "v3_op_verify",
				"v3_op_stop_master", "v3_op_restart", "v3_op_healthy", "v3_op_stop", "v3_op_delete", "v3_op_release", "v3_op_snapshot_delete", "v3_op_observe", "v3_op_await",
				"v3_op_await_maintenance", "v3_op_retain", "v3_op_retain_policy"} {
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

			// A loaded phase runs its write and its cut at once: which the
			// recording saw first is the scheduler's. Each such pair is put
			// in one order, the write then the cut, before the steps are read.
			loadedWrite := func(st step) bool {
				return st.action == "v3_op_write" && st.params["volume"] == "v3" && strings.HasPrefix(st.params["round"], "lc")
			}
			cutOf3 := func(st step) bool { return st.action == "v3_op_cut" && st.params["volume"] == "v3" }
			for i := 0; i+1 < len(steps); i++ {
				if cutOf3(steps[i]) && loadedWrite(steps[i+1]) {
					steps[i], steps[i+1] = steps[i+1], steps[i]
				}
			}
			// pairedCut: step i is the cut that ran beside the loaded write at i-1.
			pairedCut := func(i int) bool { return i > 0 && i < len(steps) && cutOf3(steps[i]) && loadedWrite(steps[i-1]) }

			// The typed operations, in order: the ruled list and the steps it needs.
			name := func(st step) string {
				return strings.Join(strings.Fields(st.action+" "+st.params["volume"]+" "+st.params["process"]+" "+st.params["target_volume"]), " ")
			}
			var ops []string
			for _, st := range steps {
				if strings.HasPrefix(st.action, "v3_op_") && st.action != "v3_op_spec" && st.action != "v3_op_observe" && st.action != "v3_op_healthy" {
					ops = append(ops, name(st))
				}
			}
			// create, attach, [fill], first cut, one-chunk cut, verify at N 0,
			// snapshot, restart then cut, cleaning at N 1, snapshots to N 10,
			// verify at N 10, restore and its attach, cleaning at N 10 and a
			// snapshot back to 10, master restart, delete at N 0 and N 10.
			want := []string{"v3_op_create v1", "v3_op_attach v1"}
			if pattern == "perchunk" {
				want = append(want, "v3_op_fill v1")
			}
			want = append(want, "v3_op_cut v1", "v3_op_write v1", "v3_op_cut v1", "v3_op_verify v1", "v3_op_snapshot v1",
				"v3_op_kill_term blockvolume:0", "v3_op_restart_holder blockvolume:0", "v3_op_cut v1",
				"v3_op_write v1", "v3_op_cut v1", "v3_op_snapshot_delete v1", "v3_op_await_maintenance v1", "v3_op_await v1")
			for k := 2; k <= 11; k++ {
				want = append(want, "v3_op_write v1", "v3_op_snapshot v1")
			}
			want = append(want, "v3_op_verify v1", "v3_op_restore v1 v2", "v3_op_attach v2",
				"v3_op_write v1", "v3_op_cut v1", "v3_op_snapshot_delete v1", "v3_op_await_maintenance v1", "v3_op_await v1", "v3_op_write v1", "v3_op_snapshot v1",
				// retention at the cap: the policy that drops two, the pass, the default policy back, and a snapshot back to N = 10
				"v3_op_retain_policy v1", "v3_op_retain v1", "v3_op_retain_policy v1", "v3_op_write v1", "v3_op_snapshot v1",
				"v3_op_stop_master", "v3_op_restart blockmaster", "v3_op_stop v2", "v3_op_delete v2", "v3_op_create v2",
				"v3_op_release v1 v2", "v3_op_stop v1", "v3_op_delete v1", "v3_op_create v1")
			if loaded {
				// v3: create, attach, fill, an idle first cut, then three
				// loaded phases of a write and a cut at once.
				want = append(want, "v3_op_create v3", "v3_op_attach v3", "v3_op_fill v3", "v3_op_cut v3")
				for k := 1; k <= 3; k++ {
					want = append(want, "v3_op_write v3", "v3_op_cut v3")
				}
			}
			if strings.Join(ops, "\n") != strings.Join(want, "\n") {
				t.Fatalf("operations:\n%s\nwant:\n%s", strings.Join(ops, "\n"), strings.Join(want, "\n"))
			}

			// Each ruled operation between an observation before and after it
			// (of its volume; the master restart's stop and start as one).
			observes := func(i int, vol string) bool {
				return i >= 0 && i < len(steps) && steps[i].action == "v3_op_observe" && steps[i].params["volume"] == vol
			}
			ruled := map[string]string{"v3_op_create": "", "v3_op_attach": "", "v3_op_fill": "", "v3_op_cut": "", "v3_op_snapshot": "v1",
				"v3_op_restart_holder": "v1", "v3_op_restore": "v2", "v3_op_verify": "v1", "v3_op_delete": "", "v3_op_await": "v1"}
			n := 0
			for i, st := range steps {
				vol, ok := ruled[st.action]
				if !ok {
					continue
				}
				if vol == "" {
					vol = st.params["volume"]
				}
				if st.action == "v3_op_restore" {
					vol = st.params["target_volume"]
				}
				n++
				before := i - 1
				if st.action == "v3_op_await" {
					// A cleaning: the snapshot delete that kicks the pass, then its wait (the first one with the
					// runner's probe of that pass between them).
					d := i - 1
					if steps[d].action == "v3_op_await_maintenance" {
						d--
					}
					if steps[d].action != "v3_op_snapshot_delete" || steps[d].params["volume"] != vol {
						t.Errorf("await %d does not follow a snapshot delete of %s", i, vol)
					}
					before = d - 1
				}
				if pairedCut(i) {
					before = i - 2 // the loaded write beside it comes first
				}
				if !observes(before, vol) || !observes(i+1, vol) {
					t.Errorf("%s is not between observations of %s", name(st), vol)
				}
			}
			// create x3 (two refused re-creates), attach x2, [fill], cut x5, snapshot x13 (s13 after the retention),
			// restart, restore, verify x2, delete x2, cleaning x2; loaded: v3's create, attach, fill and cut, and
			// three loaded cuts.
			wantN := map[string]int{"zero": 31, "perchunk": 32}[pattern]
			if loaded {
				wantN += 7
			}
			if n != wantN {
				t.Errorf("%d ruled operations, want %d", n, wantN)
			}
			// EVERY operation (and verify) lies between observations of its
			// own volume, right before and right after it, so the table's
			// window of each holds that operation alone; a cleaning's
			// snapshot delete is followed by its await instead.
			for i, st := range steps {
				if !strings.HasPrefix(st.action, "v3_op_") || st.action == "v3_op_spec" || st.action == "v3_op_observe" || st.action == "v3_op_healthy" || st.action == "v3_op_await" ||
					st.action == "v3_op_await_maintenance" {
					continue
				}
				vol := st.params["volume"]
				switch {
				case st.action == "v3_op_restore":
					vol = st.params["target_volume"]
				case vol == "":
					vol = "v1" // blockvolume:0 is v1's holder; a master step is observed through v1
				}
				before, after := i-1, i+1
				if st.action == "v3_op_snapshot_delete" {
					a := i + 1
					if steps[a].action == "v3_op_await_maintenance" {
						a++
					}
					if steps[a].action != "v3_op_await" {
						t.Errorf("snapshot delete %d is not followed by its await", i)
					}
					after = a + 1
				}
				// A loaded pair, the write and the cut that ran beside it, lies
				// between observations as one.
				if loadedWrite(st) {
					if !pairedCut(i + 1) {
						t.Errorf("loaded write %d has no cut beside it", i)
					}
					after = i + 2
				}
				if pairedCut(i) {
					before = i - 2
				}
				if !observes(before, vol) || !observes(after, vol) {
					t.Errorf("%s (step %d) is not between observations of %s", name(st), i, vol)
				}
			}

			// Parameters: the sizes, the bounds, the listing skipped.
			recreated := 0
			probes := 0                     // the maintenance probes, one after each snapshot delete
			retainPolicies, retains := 0, 0 // the retention steps, after s12
			for i, st := range steps {
				switch st.action {
				case "v3_op_create":
					if st.params["size_bytes"] != "1099511627776" {
						t.Errorf("create size %q", st.params["size_bytes"])
					}
					// C7: a create of a deleted name, declared refused at that
					// step only; the first create is not.
					afterDelete := false
					for _, p := range steps[:i] {
						afterDelete = afterDelete || (p.action == "v3_op_delete" && p.params["volume"] == st.params["volume"])
					}
					if (st.params["expect"] == "refused") != afterDelete {
						t.Errorf("create %d of %s: expect %q, after its delete %v", i, st.params["volume"], st.params["expect"], afterDelete)
					}
					if afterDelete {
						recreated++
					}
				case "v3_op_attach", "v3_op_restart_holder":
					if st.params["ready_seconds"] != "600" || (st.action == "v3_op_attach" && st.params["durable_blocks"] != "268435456") {
						t.Errorf("%s params %v", st.action, st.params)
					}
				case "v3_op_fill":
					if st.params["chunks"] != "262144" || st.params["round"] != "p2" || st.params["io_seconds"] != "7200" {
						t.Errorf("fill params %v", st.params)
					}
				case "v3_op_delete":
					if st.params["extra_deadline_seconds"] != "1800" {
						t.Errorf("delete params %v: the lab cohort's extra deadline not passed", st.params)
					}
				case "v3_op_cut":
					if st.params["timeout_seconds"] != "300" {
						t.Errorf("cut params %v", st.params)
					}
				case "v3_op_verify":
					if st.params["depth"] != "bindings" || st.params["timeout_minutes"] != "120" {
						t.Errorf("verify params %v", st.params)
					}
				case "v3_run_header":
					// The builds of record: the product checkout's and the runner's commits.
					if st.params["scale_pattern"] != pattern || st.params["build_tags"] != "swblock_lab_bigvol" || st.params["product_loop_interval"] != "" ||
						st.params["product_sha"] != v0ProductSHA || st.params["runner_sha"] != v0RunnerSHA {
						t.Errorf("run header %v", st.params)
					}
				case "v3_op_observe":
					afterDelete := i > 0 && steps[i-1].action == "v3_op_delete"
					if (st.params["files"] == "skipped") == afterDelete || st.params["peaks"] != "reset" {
						t.Errorf("observe %d of %s: files %q, peaks %q (after a delete: %v)", i, st.params["volume"], st.params["files"], st.params["peaks"], afterDelete)
					}
				case "v3_op_await_maintenance":
					// the runner-timed probe of the one pass each snapshot delete (s1, then s11: its own kick) starts:
					// right after it, 100 ms polls bounded by the cleaning wait, timed from the delete's invoke
					probes++
					want := map[int]string{1: "s1", 2: "s11"}[probes]
					if i < 1 || steps[i-1].action != "v3_op_snapshot_delete" || steps[i-1].params["name"] != want || st.params["volume"] != "v1" ||
						st.params["every_ms"] != "100" || st.params["within_seconds"] != s.Env["cleaning_wait"] || st.params["since"] != "" {
						t.Errorf("maintenance probe %d (#%d, want after the %s delete): %v (after %v)", i, probes, want, st.params, steps[i-1])
					}
				case "v3_op_await":
					if st.params["field"] != "holder.passes_ok" || st.params["start"] != "last" || st.params["observe_files"] != "skipped" || st.params["observe_peaks"] != "read" || st.params["every_seconds"] != "1" {
						t.Errorf("await params %v", st.params)
					}
				case "v3_op_snapshot_delete":
					if st.params["name"] != "s1" && st.params["name"] != "s11" {
						t.Errorf("snapshot delete %v", st.params)
					}
				case "v3_op_retain_policy":
					// first the policy that keeps the newest 8 with no age keep (the pass then drops two of the ten),
					// then the product's default back (newest 10, younger than 1 h), so the holder's own retention
					// keeps all ten for the deletes after
					retainPolicies++
					want := map[int][2]string{1: {"8", "0"}, 2: {"10", "3600"}}[retainPolicies]
					if st.params["volume"] != "v1" || st.params["keep_newest"] != want[0] || st.params["keep_younger_seconds"] != want[1] {
						t.Errorf("retention policy %d: %v, want keep_newest %s keep_younger_seconds %s", retainPolicies, st.params, want[0], want[1])
					}
				case "v3_op_retain":
					retains++
					if st.params["volume"] != "v1" || st.params["timeout_seconds"] != "300" || i < 2 || steps[i-2].action != "v3_op_retain_policy" {
						t.Errorf("retain %d: %v", i, st.params)
					}
				case "exec":
					if c := st.params["cmd"]; strings.Contains(c, " weed-filer ") && !strings.Contains(c, "weed-filer $FP $FG $FM -- ") || strings.Contains(c, " weed-filer ") && !strings.Contains(c, "-metricsPort=$FM") {
						t.Errorf("the filer is not started with its metrics port: %s", c)
					}
					if c := st.params["cmd"]; strings.Contains(c, " preflight ") && (!strings.HasSuffix(strings.TrimSpace(c), "-/127.0.0.1/$FM") || st.params["env.FM"] != "22005") {
						t.Errorf("preflight does not test the metrics port: %s %v", c, st.params)
					}
				case "collect_path":
					if p := st.params["path"]; p != "/w/log" {
						t.Errorf("collects %q: only the logs, never a store", p)
					}
				}
			}
			if probes != 2 {
				t.Errorf("%d maintenance probes, want 2 (after the s1 and the s11 snapshot deletes)", probes)
			}
			if retainPolicies != 2 || retains != 1 {
				t.Errorf("%d retention policies and %d retains, want 2 and 1", retainPolicies, retains)
			}
			// The volume list of the run plan and the cluster spec: v3 only
			// with loaded_cuts. The loaded writes: 128 blocks each (about 75 ms
			// a block, so the write outlasts the delayed cut beside it many
			// times over), distinct across the phases, each its own round, all
			// inside the default size's first chunk and none the fill's block.
			wantVolumes := map[bool]string{false: "v1 v2", true: "v1 v2 v3"}[loaded]
			seen, rounds, plans := map[string]bool{}, map[string]bool{}, 0
			for i, st := range steps {
				switch {
				case st.action == "v3_run_plan" || st.action == "v3_op_spec":
					plans++
					if st.params["volumes"] != wantVolumes {
						t.Errorf("%s volumes %q, want %q", st.action, st.params["volumes"], wantVolumes)
					}
				case loadedWrite(st):
					lbas := strings.Fields(st.params["lbas"])
					if len(lbas) != 128 || rounds[st.params["round"]] {
						t.Errorf("loaded write %d: %d blocks, round %q (seen before: %v)", i, len(lbas), st.params["round"], rounds[st.params["round"]])
					}
					rounds[st.params["round"]] = true
					for _, l := range lbas {
						n, err := strconv.Atoi(l)
						if err != nil || seen[l] || n%1024 == 0 || n >= 1024 || n >= defaultBlocks {
							t.Errorf("loaded write %d: block %q (written before: %v)", i, l, seen[l])
						}
						seen[l] = true
					}
				case pairedCut(i):
					if st.params["delay"] != "0s" || st.params["timeout_seconds"] != "300" {
						t.Errorf("loaded cut %d params %v: the run's loaded_cut_delay and cut_timeout", i, st.params)
					}
				case st.action == "v3_op_fill" && st.params["volume"] == "v3":
					if !loaded {
						t.Errorf("v3 filled without loaded_cuts")
					}
				}
			}
			if plans != 2 || len(rounds) != map[bool]int{false: 0, true: 3}[loaded] {
				t.Errorf("%d run plan and spec steps, loaded rounds %v", plans, rounds)
			}
			// Every step of a loaded phase runs only with loaded_cuts, and the
			// three loaded phases each run exactly a write and a cut of v3 at once.
			parallel := 0
			for _, ph := range s.Phases {
				if !strings.HasPrefix(ph.Name, "loaded") {
					if ph.Parallel {
						t.Errorf("phase %s runs in parallel", ph.Name)
					}
					for _, a := range ph.Actions {
						if a.When != nil && a.When.Var == "loaded_cuts" {
							t.Errorf("phase %s: a step gated on loaded_cuts outside the loaded phases", ph.Name)
						}
					}
					continue
				}
				for _, a := range ph.Actions {
					if a.When == nil || a.When.Var != "loaded_cuts" || a.When.Equals != "true" || a.When.In != nil {
						t.Errorf("phase %s: %s is not gated on loaded_cuts", ph.Name, a.Action)
					}
				}
				if ph.Parallel {
					parallel++
					if len(ph.Actions) != 2 || ph.Actions[0].Action != "v3_op_write" || ph.Actions[1].Action != "v3_op_cut" ||
						ph.Actions[0].Params["volume"] != "v3" || ph.Actions[1].Params["volume"] != "v3" || ph.Actions[1].Params["delay"] != "{{ loaded_cut_delay }}" {
						t.Errorf("parallel phase %s: %v", ph.Name, ph.Actions)
					}
				}
			}
			if parallel != 3 {
				t.Errorf("%d parallel loaded phases, want 3", parallel)
			}
			if recreated != 2 {
				t.Errorf("%d creates of a deleted name, want 2 (C7's reservation rule, gated)", recreated)
			}
			if !strings.Contains(s.Env["checkers"], "C7") {
				t.Errorf("checkers %q: C7 is not gated", s.Env["checkers"])
			}
			// The build passes the run's tags; the judge ends with the
			// checkers, then the table writer, on the history.
			var build, check, table string
			for _, st := range steps {
				if st.action != "exec" {
					continue
				}
				switch {
				case strings.Contains(st.params["cmd"], `bash "$BINS"`):
					build = st.params["env.TAGS"]
				case strings.Contains(st.params["cmd"], `"$CHECK"`):
					check = st.params["env.HIST"]
				case strings.Contains(st.params["cmd"], `"$TABLE"`):
					table = st.params["env.HIST"] + " " + st.params["env.TABLE"]
				}
			}
			if build != "swblock_lab_bigvol" || check != "/bundle/history.jsonl" || table != "/bundle/history.jsonl /runner/scenarios/v3block/v0-table.py" {
				t.Errorf("build tags %q, checkers on %q, table %q", build, check, table)
			}
			if last := steps[len(steps)-1]; last.action != "exec" || !strings.Contains(last.params["cmd"], `"$TABLE"`) {
				t.Errorf("the run does not end with the table: %v", last)
			}
		})
	}
}

// v0LoadedPlan runs the loaded-plan step's command (its spec_volumes) with
// bash, the env SV as the scenario passes it.
func v0LoadedPlan(bash, cmd, sv string) (string, error) {
	c := exec.Command(bash, "-c", cmd)
	c.Env = append(os.Environ(), "SV="+sv)
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("loaded plan: %v", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// The loaded-plan step names v3 only beside the run's own list. Red
// control: a spec_volumes set by hand is refused.
func TestV0LoadedPlanRefusesAHandSetList(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	s, err := tr.ParseFile(v0Scenario)
	if err != nil {
		t.Fatal(err)
	}
	cmd := ""
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "exec" && a.SaveAs == "spec_volumes" {
				cmd = a.Params["cmd"]
			}
		}
	}
	if cmd == "" {
		t.Fatal("no loaded-plan step")
	}
	if out, err := v0LoadedPlan(bash, cmd, "v1 v2"); err != nil || out != "v1 v2 v3" {
		t.Fatalf("green: %q %v", out, err)
	}
	for _, sv := range []string{"v1 v2 v3", "v1", ""} {
		if out, err := v0LoadedPlan(bash, cmd, sv); err == nil {
			t.Errorf("spec_volumes %q: not refused (%q)", sv, out)
		}
	}
}

// The scenario validates at load against the pack's registry (its env
// values and the run vars its actions read); red controls: a pattern or a
// verify depth it does not know, and no product checkout (the master
// restart's unit is read from it), are each refused.
func TestV0ScenarioValidatesAtLoad(t *testing.T) {
	reg := tr.NewRegistry()
	RegisterPack(reg)
	load := func(k, v string) []error {
		s, err := tr.ParseFile(v0Scenario)
		if err != nil {
			t.Fatal(err)
		}
		s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
		if k != "" {
			s.Env[k] = v
		}
		return tr.ValidateVars(s, reg)
	}
	if p := load("", ""); len(p) != 0 {
		t.Fatalf("green: %v", p)
	}
	for k, v := range map[string]string{"pattern": "random", "verify_depth": "full", "product_src": ""} {
		if p := load(k, v); len(p) == 0 {
			t.Errorf("%s=%q: not refused", k, v)
		}
	}
}

// build-bins.sh TAGS (V0's lab build): the run's go build tags travel with
// the binaries as OUT/build.tags, and a prebuilt directory is taken only
// with the run's tags. Red controls: tags the prebuilt directory does not
// carry, a tagged directory for an untagged run, and tags that are not a
// tag list are each refused, nothing published.
func TestV0BuildTags(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	for _, tool := range []string{"git", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	src := filepath.Join(t.TempDir(), "src")
	head := fixtureCheckout(t, src, "module x\n")
	runner := filepath.Join(t.TempDir(), "runner")
	b, err := os.ReadFile(filepath.Join("..", "..", "scenarios", "v3block", "build-bins.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(runner, "scenarios", "v3block", "build-bins.sh")
	v := filepath.Join(runner, "packs", "v3block", "v3ctl")
	for _, d := range []string{filepath.Dir(script), v} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(script, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v, "main.go"), []byte("//\npackage main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(preTags, tags string) (string, string, error) {
		pre := prebuiltDir(t, head, "")
		if preTags != "" {
			if err := os.WriteFile(filepath.Join(pre, "build.tags"), []byte(preTags+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(t.TempDir(), "bin")
		cmd := exec.Command(bash, script, src, runner, out, pre, tags)
		// A lab build must say its store format; these stand-ins report
		// no format marker, so v1.0.
		cmd.Env = append(os.Environ(), "STORE_FORMAT=v1.0")
		o, err := cmd.CombinedOutput()
		return out, string(o), err
	}
	const lab = "swblock_lab_bigvol"
	out, o, err := run(lab, lab)
	if err != nil {
		t.Fatalf("green, tagged: %v %s", err, o)
	}
	if got, err := os.ReadFile(filepath.Join(out, "build.tags")); err != nil || strings.TrimSpace(string(got)) != lab {
		t.Fatalf("build.tags %q %v", got, err)
	}
	out, o, err = run("", "")
	if err != nil {
		t.Fatalf("green, untagged: %v %s", err, o)
	}
	if _, err := os.Stat(filepath.Join(out, "build.tags")); err == nil {
		t.Fatal("an untagged build wrote build.tags")
	}
	for name, c := range map[string][2]string{
		"the prebuilt directory has no tags":     {"", lab},
		"a tagged directory for an untagged run": {lab, ""},
		"other tags":                             {"kzhold", lab},
		"not a tag list":                         {"", "a b;rm"},
	} {
		out, o, err := run(c[0], c[1])
		if err == nil {
			t.Errorf("%s: not refused: %s", name, o)
		}
		if _, err := os.Stat(filepath.Join(out, "product.sha")); err == nil {
			t.Errorf("%s: published", name)
		}
	}
}
