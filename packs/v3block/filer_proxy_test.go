package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// rawCommand is the declared command of an action's first step or variant
// as product/actions.json writes it (JSON).
func rawCommand(t *testing.T, name, place string) []byte {
	t.Helper()
	var d struct {
		Actions []map[string]json.RawMessage `json:"actions"`
	}
	if err := json.Unmarshal(actionsJSON, &d); err != nil {
		t.Fatal(err)
	}
	for _, a := range d.Actions {
		var n string
		_ = json.Unmarshal(a["action"], &n)
		if n != name {
			continue
		}
		var first []struct {
			Command json.RawMessage `json:"command"`
		}
		if err := json.Unmarshal(a[place], &first); err != nil || len(first) == 0 {
			t.Fatalf("%s: no %s: %v", name, place, err)
		}
		var c any
		_ = json.Unmarshal(first[0].Command, &c)
		b, _ := json.Marshal(c)
		return b
	}
	t.Fatalf("%s is not declared", name)
	return nil
}

func blockAction(t *testing.T, name string) declared.Action {
	t.Helper()
	for _, a := range blockActions.File.Actions {
		if a.Action == name {
			return a
		}
	}
	t.Fatalf("%s is not declared in product/actions.json", name)
	return declared.Action{}
}

// The filer fault proxy's actions are declared observations of the proxy
// alone (no product call): its start as a ledgered process through the
// run's ownership script, an arm (hold on one volume's HEAD for one caller,
// or strip every write condition), the disarm and the read of its record,
// each one step running scripts/filer_proxy.py whose one answer is the typed
// object proxy (an arm's outcome ok / refused / unknown inside it). Red
// controls: another script, a log read, a read into another field fail.
func TestFilerProxyActionsAreDeclaredProxyObservations(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	for name, c := range map[string]struct {
		verb   string
		words  []string
		volume string
	}{
		"v3_op_filer_proxy_start":     {"filer_proxy_start", []string{`"start"`, "{{config.own_script}}", "{{config.work}}", "{{config.owner}}", "{{config.bin_dir}}/filerproxy", "{{listen}}", "cli={{cli_listen}}", "{{control}}", "{{upstream}}", "{{config.work}}/log/filerproxy.jsonl"}, ""},
		"v3_op_filer_proxy_arm_hold":  {"filer_proxy_arm", []string{`"arm"`, "{{control}}", `"hold"`, `"UpdateEntry"`, "{{config.chunk_path}}/{{volume.name}}-{{volume.layout8}}", `"HEAD"`, "{{peer}}"}, "{{volume.name}}"},
		"v3_op_filer_proxy_arm_strip": {"filer_proxy_arm", []string{`"arm"`, "{{control}}", `"strip_condition"`, `"0"`}, ""},
		"v3_op_filer_proxy_disarm":    {"filer_proxy_disarm", []string{`"disarm"`, "{{control}}"}, ""},
		"v3_op_filer_proxy_record":    {"filer_proxy_record", []string{`"record"`, "{{config.work}}/log/filerproxy.jsonl"}, ""},
	} {
		if !r.Has(name) {
			t.Errorf("%s is not registered", name)
			continue
		}
		a := blockAction(t, name)
		if a.Verb != c.verb || a.Kind != "observe" || a.Op != "" || a.RunsOn != "step_node" || len(a.Steps) != 1 || a.Record.Volume != c.volume {
			t.Errorf("%s: verb %q kind %q op %q runs_on %q, %d steps, record volume %q", name, a.Verb, a.Kind, a.Op, a.RunsOn, len(a.Steps), a.Record.Volume)
			continue
		}
		st := a.Steps[0]
		b := rawCommand(t, name, "steps")
		for _, want := range append([]string{`"python3"`, `"-I"`, "packs/v3block/scripts/filer_proxy.py"}, c.words...) {
			if !strings.Contains(string(b), want) {
				t.Errorf("%s runs %s, without %s", name, b, want)
			}
		}
		for _, bad := range []string{"sw-block", "journalctl", "grep"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s runs %s", name, b)
			}
		}
		if st.Read.Kind != "json_object" || st.Read.Require != "proxy" {
			t.Errorf("%s read %+v", name, st.Read)
		}
		if _, ok := st.Read.Fields["proxy"]; !ok || len(st.Read.Fields) != 1 {
			t.Errorf("%s reads into %v, not proxy", name, st.Read.Fields)
		}
		if !strings.Contains(st.Cite, "packs/v3block/filerproxy/main.go") {
			t.Errorf("%s cites %q, not the proxy", name, st.Cite)
		}
	}
}

// The CLI snapshot delete of a chaos cell: the operator's sw-block ops chunk
// snapshot-delete, always (the holder alive or not), with the request id and
// the incarnation the step names and its own filer front, the same
// operation (SnapshotRemoval.DeleteSnap, verb snapshot_delete) as the other
// deletes. The guard line the CLI prints about itself ("metadata change
// guard: X") is a typed field of the record (metadata_guards), decoded where
// the answer is. Red controls: no --gen word, a fresh request id, the guard
// left to a log.
func TestCLISnapshotDeleteRecordsItsGuard(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	if !r.Has("v3_op_snapshot_delete_cli") {
		t.Fatal("v3_op_snapshot_delete_cli is not registered")
	}
	a := blockAction(t, "v3_op_snapshot_delete_cli")
	if a.Verb != "snapshot_delete" || a.Op != "SnapshotRemoval.DeleteSnap" || len(a.Variants) != 1 || a.Variants[0].When != nil {
		t.Fatalf("verb %q op %q, %d variants", a.Verb, a.Op, len(a.Variants))
	}
	v := a.Variants[0]
	b := rawCommand(t, "v3_op_snapshot_delete_cli", "variants")
	for _, want := range []string{"{{config.bin_dir}}/sw-block", `"ops","chunk","snapshot-delete"`, `"--request-id","{{request_id}}"`, `"--gen","{{gen}}"`, `"--chunk-filer","{{chunk_filer}}"`, `"--name","{{name}}"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("runs %s, without %s", b, want)
		}
	}
	if v.Decode.Kind != "error_body" || v.Decode.Path != "ops chunk snapshot-delete" || v.Decode.StderrMarks["metadata_guards"] != "metadata change guard: " {
		t.Errorf("decode %+v", v.Decode)
	}
	for _, arg := range []string{"name", "request_id", "gen", "chunk_filer", "via"} {
		if _, ok := a.Record.Args[arg]; !ok {
			t.Errorf("the record has no arg %s", arg)
		}
	}
	if !strings.Contains(v.Cite, "core/frontend/chunkstore/startup_head_probe.go") || !strings.Contains(v.Cite, "cmd/sw-block/chunk_b.go") {
		t.Errorf("cite %q", v.Cite)
	}
}

// cellSteps runs a chaos cell's scenario through the real engine with
// recording handlers: every step's parameters resolve, and the steps run in
// order. It proves the wiring, not the product.
func cellSteps(t *testing.T, path string, env map[string]string) ([]tr.Action, []string) {
	t.Helper()
	s, err := tr.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Env["product_src"], s.Env["runner_src"], s.Env["weed"] = "/src", "/runner", "/bin/weed"
	s.Env["bundle_dir"], s.Env["artifacts_dir"], s.Env["run_id"] = "/bundle", "/bundle/artifacts", "run-1"
	for k, v := range env {
		s.Env[k] = v
	}
	var mu sync.Mutex
	var steps []tr.Action
	var bad []string
	handler := func(_ context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		p := map[string]string{}
		for k, v := range a.Params {
			if strings.Contains(v, "{{") {
				bad = append(bad, fmt.Sprintf("%s %s=%q", a.Action, k, v))
			}
			p[k] = v
		}
		if strings.HasPrefix(a.Action, "v3_op_") && a.Action != "v3_op_spec" {
			for _, k := range []string{"bin_dir", "master", "filer", "root", "own_script", "work", "owner", "chunk_path"} {
				if got := opParam(a, actx, k); got == "" || strings.Contains(got, "{{") {
					bad = append(bad, fmt.Sprintf("%s %s resolved to %q", a.Action, k, got))
				}
			}
		}
		steps = append(steps, tr.Action{Action: a.Action, Params: p})
		if a.Action == "exec" && strings.Contains(a.Params["cmd"], "claim") {
			return map[string]string{"value": "tok"}, nil
		}
		if a.Action == "exec" && strings.Contains(a.Params["cmd"], `"Gen"`) {
			return map[string]string{"value": "7"}, nil
		}
		return map[string]string{"value": "ok"}, nil
	}
	r := tr.NewRegistry()
	for _, name := range []string{"exec", "collect_path", "v3_history_end", "v3_op_spec", "v3_op_create", "v3_op_attach", "v3_op_write", "v3_op_read",
		"v3_op_snapshot", "v3_op_snapshot_delete", "v3_op_snapshot_delete_cli", "v3_op_observe", "v3_op_format_level", "v3_op_verify", "v3_op_chunk_usage",
		"v3_op_filer_proxy_start", "v3_op_filer_proxy_arm_hold", "v3_op_filer_proxy_arm_strip", "v3_op_filer_proxy_disarm", "v3_op_filer_proxy_record"} {
		r.RegisterFunc(name, tr.TierCore, handler)
	}
	actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	res := tr.NewEngine(r, nil).Run(context.Background(), s, actx)
	if res.Status != tr.StatusPass {
		t.Fatalf("status %s error %q", res.Status, res.Error)
	}
	for _, b := range bad {
		t.Error(b)
	}
	names := make([]string, len(steps))
	for i, a := range steps {
		names[i] = a.Action
	}
	return steps, names
}

func indexOf(names []string, name string, from int) int {
	for i := from; i < len(names); i++ {
		if names[i] == name {
			return i
		}
	}
	return -1
}

func masterSpawn(steps []tr.Action) int {
	for i, a := range steps {
		if a.Action == "exec" && strings.Contains(a.Params["cmd"], "blockmaster") && strings.Contains(a.Params["cmd"], " spawn ") {
			return i
		}
	}
	return -1
}

// X2 (scenarios/v3block/x2-late-mutation.yaml): the proxy starts before the
// master, which (like the holder) reaches the filer through its shared
// front; with fault hold the hold is armed on v001 for the cli caller after
// s1 and s2 exist and before the first CLI delete, and disarmed after it;
// the repeat is the same request id and generation; the settle read and the
// holder's guard come between; the record is read before the teardown. The
// twin (fault none) runs the same steps unarmed.
func TestX2ScenarioWiring(t *testing.T) {
	for _, fault := range []string{"hold", "none"} {
		t.Run(fault, func(t *testing.T) {
			steps, names := cellSteps(t, "../../scenarios/v3block/x2-late-mutation.yaml", map[string]string{"fault": fault})
			start, ms := indexOf(names, "v3_op_filer_proxy_start", 0), masterSpawn(steps)
			if start < 0 || ms < 0 || start > ms {
				t.Fatalf("the proxy starts at %d, the master at %d: %q", start, ms, names)
			}
			if f := steps[start].Params; f["cli_listen"] != "127.0.0.1:19691" || f["upstream"] != "127.0.0.1:29788" || !strings.Contains(steps[ms].Params["env.PF"], ":19690") {
				t.Errorf("proxy %v, master's filer %q", f, steps[ms].Params["env.PF"])
			}
			d1 := indexOf(names, "v3_op_snapshot_delete_cli", 0)
			d2 := indexOf(names, "v3_op_snapshot_delete_cli", d1+1)
			if d1 < 0 || d2 < 0 || indexOf(names, "v3_op_snapshot_delete_cli", d2+1) >= 0 {
				t.Fatalf("want exactly two CLI deletes: %q", names)
			}
			p1, p2 := steps[d1].Params, steps[d2].Params
			if p1["request_id"] != "x2-run-1" || p1["gen"] != "7" || p1["name"] != "s1" || p1["chunk_filer"] != "127.0.0.1:19691" {
				t.Errorf("first delete %v", p1)
			}
			if p2["request_id"] != p1["request_id"] || p2["gen"] != p1["gen"] || p2["name"] != p1["name"] {
				t.Errorf("the repeat %v is not the first delete %v", p2, p1)
			}
			hold := indexOf(names, "v3_op_filer_proxy_arm_hold", 0)
			if fault == "hold" {
				snap2 := -1
				for i, a := range steps {
					if a.Action == "v3_op_snapshot" && a.Params["name"] == "s2" {
						snap2 = i
					}
				}
				if hold < 0 || hold < snap2 || hold > d1 || steps[hold].Params["peer"] != "cli" || steps[hold].Params["volume"] != "v001" {
					t.Errorf("the hold at %d (s2 at %d, the delete at %d): %v", hold, snap2, d1, steps[max(hold, 0)].Params)
				}
			} else if hold >= 0 {
				t.Errorf("the twin armed the proxy: %q", names)
			}
			dis := indexOf(names, "v3_op_filer_proxy_disarm", d1)
			obs := indexOf(names, "v3_op_observe", d1)
			chunk := indexOf(names, "v3_op_chunk_usage", d1)
			if dis < 0 || obs < 0 || chunk < 0 || dis > d2 || obs > d2 || chunk > d2 {
				t.Errorf("disarm %d, settle read %d, holder guard %d, not between %d and %d", dis, obs, chunk, d1, d2)
			}
			rec := indexOf(names, "v3_op_filer_proxy_record", d2)
			end := indexOf(names, "v3_history_end", 0)
			if rec < 0 || end < rec || indexOf(names, "v3_op_verify", d2) < 0 || indexOf(names, "v3_op_observe", d2) < 0 {
				t.Errorf("after the repeat: %q", names[d2:])
			}
			last := steps[len(steps)-1].Params["cmd"]
			if !strings.Contains(steps[len(steps)-1].Params["env.JUDGE"], "checkers/x2_judge.py") || !strings.Contains(last, "--mode") {
				t.Errorf("the run does not end with the X2 judge: %q", last)
			}
			if steps[len(steps)-1].Params["cmd"] == "" || !strings.Contains(strings.Join(names, " "), "v3_history_end collect_path") {
				t.Errorf("no judge phase: %q", names)
			}
		})
	}
}

// X8 (scenarios/v3block/x8-feature-skew.yaml): with fault strip every write
// condition is stripped before the master and the holder start; the
// holder's guard is read after its start and after the workload, the CLI
// delete records its own; the record is read before the teardown. The twin
// runs unarmed.
func TestX8ScenarioWiring(t *testing.T) {
	for _, fault := range []string{"strip", "none"} {
		t.Run(fault, func(t *testing.T) {
			steps, names := cellSteps(t, "../../scenarios/v3block/x8-feature-skew.yaml", map[string]string{"fault": fault})
			start, ms := indexOf(names, "v3_op_filer_proxy_start", 0), masterSpawn(steps)
			attach := indexOf(names, "v3_op_attach", 0)
			strip := indexOf(names, "v3_op_filer_proxy_arm_strip", 0)
			if start < 0 || ms < 0 || attach < 0 || start > ms {
				t.Fatalf("proxy %d, master %d, attach %d: %q", start, ms, attach, names)
			}
			if fault == "strip" && (strip < 0 || strip > ms || strip > attach) {
				t.Errorf("the strip at %d, after the master (%d) or the holder (%d)", strip, ms, attach)
			}
			if fault == "none" && strip >= 0 {
				t.Errorf("the twin armed the proxy: %q", names)
			}
			if indexOf(names, "v3_op_filer_proxy_arm_hold", 0) >= 0 {
				t.Errorf("X8 holds a write: %q", names)
			}
			c1 := indexOf(names, "v3_op_chunk_usage", attach)
			cli := indexOf(names, "v3_op_snapshot_delete_cli", 0)
			c2 := indexOf(names, "v3_op_chunk_usage", cli)
			if c1 < 0 || cli < 0 || c2 < 0 || steps[cli].Params["chunk_filer"] != "127.0.0.1:19791" || steps[cli].Params["gen"] != "" {
				t.Errorf("guard reads %d, %d; CLI delete %d %v", c1, c2, cli, steps[max(cli, 0)].Params)
			}
			if indexOf(names, "v3_op_snapshot_delete", 0) < 0 || indexOf(names, "v3_op_verify", cli) < 0 {
				t.Errorf("workload: %q", names)
			}
			rec := indexOf(names, "v3_op_filer_proxy_record", cli)
			if rec < 0 || indexOf(names, "v3_history_end", rec) < 0 {
				t.Errorf("record %d: %q", rec, names)
			}
			if last := steps[len(steps)-1].Params["env.JUDGE"]; !strings.Contains(last, "checkers/x8_judge.py") {
				t.Errorf("the run does not end with the X8 judge: %q", last)
			}
		})
	}
}
