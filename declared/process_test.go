package declared

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const processDesc = head + `
 "actions": [
  {"action": "p_start", "verb": "start", "op": "Svc.Start", "kind": "process", "runs_on": "step_node",
   "params": [{"name": "svc", "kind": "subject", "vars": true}, {"name": "ready_seconds", "kind": "int", "default": "2"}],
   "runner_deadline_seconds": 30, "plus_param": {"name": "ready_seconds", "default": 2},
   "record": {"volume": "{{svc.name}}", "args": {"min_epoch": {"template": "{{svc.epoch}}", "type": "int"}}},
   "process": {"op": "start", "subject": "svc", "name": "svcd", "cite": "x.go:1",
     "before": [{"name": "free", "kind": "ports_free", "addresses": ["{{svc.addr}}"], "cite": "x.go:2"}],
     "argv": ["{{config.bin}}/svcd", "--addr", "{{svc.addr}}"],
     "log": "/logs/{{svc.name}}.{{now_ns}}.log",
     "ready": {"within_param": "ready_seconds", "every_ms": 10,
       "probes": [{"name": "status", "kind": "json", "command": ["curl", "http://{{svc.addr}}/s"], "schema": {"Name": "string", "Epoch": "uint"},
          "holds": [{"path": "Name", "equals": "{{svc.name}}"}, {"path": "Epoch", "above": "{{svc.epoch}}"}], "capture": {"epoch": "Epoch"}, "cite": "x.go:3"},
         {"name": "own", "kind": "listeners_held", "addresses": ["{{svc.addr}}"], "cite": "x.go:4"}],
       "not_ready": "not ready within {{ready.within}}", "not_ready_by_deadline": "not ready by the deadline"},
     "on_ready_set": {"svc.epoch": "{{ready.epoch}}"},
     "result_ready": {"epoch": {"template": "{{ready.epoch}}", "type": "int"}}},
   "on_outcome_set": {"ok": {"svc.state": "up"}, "unknown": {"svc.state": "unsure"}}},
  {"action": "p_kill", "verb": "kill", "op": "Env.Kill", "kind": "process", "runs_on": "step_node",
   "params": [{"name": "proc", "kind": "process"}, {"name": "kill_seconds", "kind": "int", "default": "0"}],
   "runner_deadline_seconds": 30,
   "record": {"volume": "", "args": {"proc": "{{proc}}", "pid": {"template": "{{proc.pid}}", "type": "int", "optional": true}}},
   "process": {"op": "kill", "subject": "proc", "name": "process", "within_param": "kill_seconds", "cite": "x.go:5"}},
  {"action": "p_restart", "verb": "restart", "op": "Env.Restart", "kind": "process", "runs_on": "step_node",
   "params": [{"name": "proc", "kind": "process"}, {"name": "ready_seconds", "kind": "int", "default": "1"}],
   "runner_deadline_seconds": 30,
   "record": {"volume": "", "args": {"proc": "{{proc}}"}},
   "process": {"op": "restart", "subject": "proc", "name": "svcd", "cite": "x.go:6",
     "log": "/logs/r.{{now_ns}}.log",
     "ready": {"within_param": "ready_seconds", "every_ms": 10,
       "probes": [{"name": "own", "kind": "listeners_held", "addresses": ["{{proc.addr}}"], "cite": "x.go:4"}],
       "not_ready": "not ready within {{ready.within}}", "not_ready_by_deadline": "not ready by the deadline"}}}
 ]}`

func processSetup(t *testing.T, n Runner, subs map[string]*subject) (*Executor, *tr.ActionContext, string) {
	t.Helper()
	return processSetupDesc(t, processDesc, n, subs)
}

func processSetupDesc(t *testing.T, desc string, n Runner, subs map[string]*subject) (*Executor, *tr.ActionContext, string) {
	t.Helper()
	x, actx, p := deviceSetupDesc(t, desc, n, nil)
	x.Subject = func(_ *tr.ActionContext, name string) (Subject, error) {
		s := subs[name]
		s.f["name"] = name
		return s, nil
	}
	x.Process = func(_ context.Context, _ *tr.ActionContext, _ tr.Action, _ Runner, name string) (Subject, string) {
		if s, ok := subs[name]; ok {
			return s, ""
		}
		return nil, "unknown process " + name
	}
	return x, actx, p
}

const held = "LISTEN 0 4096 127.0.0.1:9001 0.0.0.0:* users:((\"svcd\",pid=5555,fd=9))"

// A start: endpoints free, the launch through the wrapper, the identity
// recorded, ready only from its own status above the recorded epoch AND
// its own listener; the outcome sets the subject's state.
func TestProcessStartCreditsOnlyItsOwnProcess(t *testing.T) {
	n := (&ruleNode{}).on("ss -Hltnp", answer{}, answer{out: held}).on("setsid sh -c", answer{out: "5555\n"}).
		on("/proc/5555", answer{out: "start 77\n"}).on("curl ", answer{out: `{"Name":"s1","Epoch":3}`})
	sub := &subject{f: map[string]string{"addr": "127.0.0.1:9001", "epoch": "2"}}
	x, actx, p := processSetup(t, n, map[string]*subject{"s1": sub})
	out, err := x.Handler("p_start")(context.Background(), actx, tr.Action{Params: map[string]string{"svc": "s1"}})
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if sub.f["pid"] != "5555" || sub.f["pid_start"] != "77" || sub.f["epoch"] != "3" || sub.f["state"] != "up" || !strings.HasSuffix(sub.f["exit_file"], ".log.exit") || sub.f["launch_argv"] != `["/b/svcd","--addr","127.0.0.1:9001"]` {
		t.Fatalf("subject %+v", sub.f)
	}
	rs := readRecords(t, p)
	if rs[0].Args["min_epoch"] != float64(2) || rs[1].Result["epoch"] != float64(3) || rs[1].Result["pid"] != "5555" {
		t.Fatalf("records %+v", rs)
	}
	// Red controls: another process holds the listener; the status is at the
	// recorded epoch; the process dies; an endpoint is taken before the launch.
	for name, n := range map[string]*ruleNode{
		"listener another's": (&ruleNode{}).on("ss -Hltnp", answer{}, answer{out: strings.ReplaceAll(held, "5555", "8")}).on("setsid sh -c", answer{out: "5555\n"}).
			on("/proc/5555", answer{out: "start 77\n"}).on("curl ", answer{out: `{"Name":"s1","Epoch":3}`}),
		"at the recorded epoch": (&ruleNode{}).on("ss -Hltnp", answer{}, answer{out: held}).on("setsid sh -c", answer{out: "5555\n"}).
			on("/proc/5555", answer{out: "start 77\n"}).on("curl ", answer{out: `{"Name":"s1","Epoch":2}`}),
		"died": (&ruleNode{}).on("ss -Hltnp", answer{}, answer{out: held}).on("setsid sh -c", answer{out: "5555\n"}).
			on("/proc/5555", answer{out: "start 77\n"}, answer{out: "absent\n"}).on("curl ", answer{out: `{"Name":"s1","Epoch":1}`}),
		"taken": (&ruleNode{}).on("ss -Hltnp", answer{out: held}),
	} {
		sub := &subject{f: map[string]string{"addr": "127.0.0.1:9001", "epoch": "2"}}
		x, actx, _ := processSetup(t, n, map[string]*subject{"s1": sub})
		out, _ := x.Handler("p_start")(context.Background(), actx, tr.Action{Params: map[string]string{"svc": "s1", "ready_seconds": "0"}})
		if out["value"] != tr.OutcomeUnknown || sub.f["state"] != "unsure" {
			t.Errorf("%s: %v, subject %+v", name, out, sub.f)
		}
		if name == "taken" && n.issued("setsid") != 0 {
			t.Errorf("taken: launched although the endpoint was held")
		}
	}
}

func argv64(argv ...string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(argv, "\x00") + "\x00"))
}

// A kill: by pid and start time in one shell, recorded as killed, ok only
// when a check finds it gone. Red controls: another process now holds the
// pid (refused, nothing recorded as killed); no identity; an unknown name.
func TestProcessKillByRecordedIdentity(t *testing.T) {
	sent := answer{out: "sent " + argv64("/b/svcd", "--addr", "x") + "\n"}
	n := (&ruleNode{}).on("kill -KILL", sent).on("/proc/5555", answer{out: "absent\n"})
	sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77"}}
	x, actx, p := processSetup(t, n, map[string]*subject{"s1": sub})
	if out, err := x.Handler("p_kill")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1"}}); err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if !strings.Contains(n.calls[0], `[ "${20}" = 77 ]`) || !strings.Contains(n.calls[0], "kill -KILL 5555") {
		t.Fatalf("not by identity: %q", n.calls[0])
	}
	if sub.f["killed_pid"] != "5555" || sub.f["killed_argv"] != `["/b/svcd","--addr","x"]` || !sub.saved {
		t.Fatalf("subject %+v", sub.f)
	}
	if rs := readRecords(t, p); rs[0].Args["pid"] != float64(5555) {
		t.Fatalf("records %+v", rs)
	}
	for name, c := range map[string]struct {
		n    *ruleNode
		sub  *subject
		proc string
		want string
	}{
		"another process holds the pid": {(&ruleNode{}).on("kill -KILL", answer{out: "gone\n"}), &subject{f: map[string]string{"pid": "5555", "pid_start": "77"}}, "s1", tr.OutcomeRefused},
		"no start time":                 {&ruleNode{}, &subject{f: map[string]string{"pid": "5555"}}, "s1", tr.OutcomeRefused},
		"unknown name":                  {&ruleNode{}, &subject{f: map[string]string{}}, "s9", tr.OutcomeRefused},
		"still alive":                   {(&ruleNode{}).on("kill -KILL", sent).on("/proc/5555", answer{out: "start 77\n"}), &subject{f: map[string]string{"pid": "5555", "pid_start": "77"}}, "s1", tr.OutcomeUnknown},
	} {
		x, actx, p := processSetup(t, c.n, map[string]*subject{"s1": c.sub})
		out, err := x.Handler("p_kill")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": c.proc}})
		if err != nil || out["value"] != c.want {
			t.Errorf("%s: %v %v", name, out, err)
		}
		if c.want == tr.OutcomeRefused && (c.sub.f["killed_pid"] != "" || c.n.issued("kill -KILL") > 1) {
			t.Errorf("%s: a refusal changed something: %+v", name, c.sub.f)
		}
		if rs := readRecords(t, p); len(rs) < 2 || rs[0].Args["proc"] != c.proc {
			t.Errorf("%s: records %+v", name, rs)
		}
	}
}

// A restart: only a process the runner killed and that no longer runs,
// relaunched with its recorded command line; the new identity clears the
// killed one.
func TestProcessRestartOnlyWhatTheRunnerKilled(t *testing.T) {
	n := (&ruleNode{}).on("/proc/5555", answer{out: "absent\n"}).on("setsid sh -c", answer{out: "6666\n"}).
		on("/proc/6666", answer{out: "start 88\n"}).on("ss -Hltnp", answer{out: strings.ReplaceAll(held, "5555", "6666")})
	sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/b/svcd","--x","a b"]`, "addr": "127.0.0.1:9001"}}
	x, actx, _ := processSetup(t, n, map[string]*subject{"s1": sub})
	if out, err := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1"}}); err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if n.issued("' sh /b/svcd --x 'a b' >/dev/null") != 1 || sub.f["pid"] != "6666" || sub.f["killed_pid"] != "" || sub.f["killed_argv"] != "" {
		t.Fatalf("calls %q subject %+v", n.calls, sub.f)
	}
	for name, sub := range map[string]*subject{
		"never killed":  {f: map[string]string{"pid": "5555", "pid_start": "77", "killed_argv": `["/b/svcd"]`}},
		"no argv":       {f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555"}},
		"still running": {f: map[string]string{"pid": "5555", "pid_start": "1", "killed_pid": "5555", "killed_argv": `["/b/svcd"]`}},
	} {
		n := (&ruleNode{}).on("/proc/5555", answer{out: "start 1\n"})
		if name != "still running" {
			n = (&ruleNode{}).on("/proc/5555", answer{out: "absent\n"})
		}
		x, actx, _ := processSetup(t, n, map[string]*subject{"s1": sub})
		if out, _ := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1"}}); out["value"] != tr.OutcomeRefused || n.issued("setsid") != 0 {
			t.Errorf("%s: %v %q", name, out, n.calls)
		}
	}
}

func TestProcessParseRefusals(t *testing.T) {
	if _, err := Parse([]byte(processDesc)); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"pid named before the launch":  {`"addresses": ["{{svc.addr}}"], "cite": "x.go:2"`, `"addresses": ["{{launched.pid}}"], "cite": "x.go:2"`},
		"capture named before ready":   {`"log": "/logs/{{svc.name}}.{{now_ns}}.log"`, `"log": "/logs/{{ready.epoch}}.log"`},
		"a refusal that changes state": {`"unknown": {"svc.state": "unsure"}`, `"refused": {"svc.state": "unsure"}`},
		"a restart with its own argv":  {`"op": "restart", "subject": "proc", "name": "svcd", "cite": "x.go:6",`, `"op": "restart", "subject": "proc", "name": "svcd", "cite": "x.go:6", "argv": ["x"],`},
		"ports_free as a ready probe":  {`{"name": "own", "kind": "listeners_held", "addresses": ["{{svc.addr}}"]`, `{"name": "own", "kind": "ports_free", "addresses": ["{{svc.addr}}"]`},
		"a kill without its bound":     {`"within_param": "kill_seconds"`, `"within_param": "nope"`},
	} {
		bad := strings.Replace(processDesc, c[0], c[1], 1)
		if bad == processDesc {
			t.Fatalf("%s: the seed did not apply", name)
		}
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// swapDesc is processDesc with a binary swap on the restart (param
// swap_bin_dir).
var swapDesc = strings.Replace(strings.Replace(processDesc,
	`"params": [{"name": "proc", "kind": "process"}, {"name": "ready_seconds", "kind": "int", "default": "1"}],`,
	`"params": [{"name": "proc", "kind": "process"}, {"name": "ready_seconds", "kind": "int", "default": "1"}, {"name": "swap_bin_dir"}],`, 1),
	`"process": {"op": "restart", "subject": "proc", "name": "svcd", "cite": "x.go:6",`,
	`"process": {"op": "restart", "subject": "proc", "name": "svcd", "cite": "x.go:6", "swap": {"param": "swap_bin_dir", "cite": "x.go:7"},`, 1)

// R2: a binary swap. A restart given swap_bin_dir relaunches the recorded
// command line with argv[0]'s file name from that directory, and the
// running process's executable must hash to that file's line in the
// directory's SHA256SUMS: checked by its hash, not its path. Red controls:
// a running binary whose hash is not the new one is unknown (not ok); a
// directory with no line for it is unknown; a restart without the param
// relaunches the old argv[0] and reads no hash.
func TestProcessRestartSwapsTheBinaryCheckedByItsHash(t *testing.T) {
	newHash := strings.Repeat("ab", 32)
	run := func(hashes string, params map[string]string) (*ruleNode, map[string]string, *subject) {
		n := (&ruleNode{}).on("sha256sum < /proc/6666/exe", answer{out: hashes}).on("/proc/5555", answer{out: "absent\n"}).on("setsid sh -c", answer{out: "6666\n"}).
			on("/proc/6666", answer{out: "start 88\n"}).on("ss -Hltnp", answer{out: strings.ReplaceAll(held, "5555", "6666")})
		sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/old/svcd","--x","a b"]`, "addr": "127.0.0.1:9001"}}
		x, actx, p := processSetupDesc(t, swapDesc, n, map[string]*subject{"s1": sub})
		out, err := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: params})
		if err != nil {
			t.Fatal(err)
		}
		actx.History.Close()
		for _, r := range readRecords(t, p) {
			if r.Kind == tr.HistoryComplete {
				out["detail"], _ = r.Result["detail"].(string)
				out["exe_sha256"], _ = r.Result["exe_sha256"].(string)
			}
		}
		return n, out, sub
	}
	// Green: relaunched from /new, the running executable is the new binary.
	n, out, sub := run(newHash+" "+newHash+"\n", map[string]string{"proc": "s1", "swap_bin_dir": "/new/"})
	if out["value"] != tr.OutcomeOK || out["exe_sha256"] != newHash || n.issued("' sh /new/svcd --x 'a b' >/dev/null") != 1 || n.issued(" /new/SHA256SUMS)") != 1 || sub.f["launch_argv"] != `["/new/svcd","--x","a b"]` {
		t.Fatalf("swap: %v calls %q subject %+v", out, n.calls, sub.f)
	}
	// Red: the running binary is not the new one (an old binary at the new path).
	if _, out, _ := run(strings.Repeat("cd", 32)+" "+newHash+"\n", map[string]string{"proc": "s1", "swap_bin_dir": "/new"}); out["value"] != tr.OutcomeUnknown ||
		!strings.Contains(out["detail"], "runs a binary of sha256 "+strings.Repeat("cd", 32)+", not /new/svcd") {
		t.Fatalf("wrong binary: %v", out)
	}
	// P1 (review): the wrong binary's child is still recorded and owned
	// before the answer: the subject names its pid, start time and argv, and
	// the ownership probe ran with that pid, so the owned teardown finds it.
	n, out, sub = runOwned(t, strings.Repeat("cd", 32)+" "+newHash+"\n")
	if out["value"] != tr.OutcomeUnknown || sub.f["pid"] != "6666" || sub.f["pid_start"] != "88" || sub.f["launch_argv"] != `["/new/svcd","--x","a b"]` ||
		n.issued("/own.sh record /w tok svcd 6666") != 1 {
		t.Fatalf("a hash mismatch left the child unrecorded or unowned: %v subject %+v calls %q", out, sub.f, n.calls)
	}
	// Red: no line for it in the directory's SHA256SUMS.
	if _, out, _ := run(newHash+"\n", map[string]string{"proc": "s1", "swap_bin_dir": "/new"}); out["value"] != tr.OutcomeUnknown || !strings.Contains(out["detail"], "has no line for svcd") {
		t.Fatalf("no line: %v", out)
	}
	// Without the param: the old argv[0], no hash read.
	n, out, _ = run("", map[string]string{"proc": "s1"})
	if out["value"] != tr.OutcomeOK || n.issued("' sh /old/svcd --x 'a b' >/dev/null") != 1 || n.issued("sha256sum") != 0 {
		t.Fatalf("no swap: %v %q", out, n.calls)
	}
	// A swap naming no declared string param does not load.
	if _, err := Parse([]byte(strings.Replace(swapDesc, `"swap": {"param": "swap_bin_dir"`, `"swap": {"param": "nope"`, 1))); err == nil {
		t.Fatal("a swap on an undeclared param loaded")
	}
}

// A configuration key given as a step param overrides the run's var for
// that step only: how a step names another binaries' directory (the CLI
// after an upgrade's swap, a start from the new build) without a second
// definition of the command.
func TestAConfigKeyAsAStepParamOverridesItForThatStep(t *testing.T) {
	n := (&ruleNode{}).on("ss -Hltnp", answer{}, answer{out: held}).on("setsid sh -c", answer{out: "5555\n"}).
		on("/proc/5555", answer{out: "start 77\n"}).on("curl ", answer{out: `{"Name":"s1","Epoch":3}`})
	sub := &subject{f: map[string]string{"addr": "127.0.0.1:9001", "epoch": "2"}}
	x, actx, _ := processSetup(t, n, map[string]*subject{"s1": sub})
	if out, err := x.Handler("p_start")(context.Background(), actx, tr.Action{Params: map[string]string{"svc": "s1", "bin": "/new"}}); err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if sub.f["launch_argv"] != `["/new/svcd","--addr","127.0.0.1:9001"]` || actx.Vars["bin"] != "/b" {
		t.Fatalf("argv %s, var bin %q", sub.f["launch_argv"], actx.Vars["bin"])
	}
}

// buildDesc: the restart with a swap (relaunch from swap_bin_dir, or a
// rename checked against check_bin_dir) and the build lookup over the
// param builds.
var buildDesc = strings.Replace(strings.Replace(processDesc,
	`"params": [{"name": "proc", "kind": "process"}, {"name": "ready_seconds", "kind": "int", "default": "1"}],`,
	`"params": [{"name": "proc", "kind": "process"}, {"name": "ready_seconds", "kind": "int", "default": "1"}, {"name": "swap_bin_dir"}, {"name": "check_bin_dir"}, {"name": "builds"}],`, 1),
	`"process": {"op": "restart", "subject": "proc", "name": "svcd", "cite": "x.go:6",`,
	`"process": {"op": "restart", "subject": "proc", "name": "svcd", "cite": "x.go:6", "swap": {"param": "swap_bin_dir", "check_param": "check_bin_dir", "cite": "x.go:7"}, "build": {"dirs": "{{builds}}", "cite": "x.go:8"},`, 1)

// R2 addition: a launched process's records carry the BUILD it runs, the
// product.sha of the build directory its executable's hash matched, so a
// checker can tell which build answered in a mixed window. Red controls: a
// process swapped onto the new build carries the NEW sha (by its hash); a
// binary renamed in place is checked against the new build's SHA256SUMS
// with its argv unchanged, and a mismatch is unknown; an executable that
// matches no build is recorded as build "unknown".
func TestProcessRecordsCarryTheBuildItRuns(t *testing.T) {
	oldSha, newSha := strings.Repeat("0", 40), strings.Repeat("1", 40)
	hash := strings.Repeat("ab", 32)
	run := func(build, check string, params map[string]string) (*ruleNode, map[string]any, *subject, string) {
		n := (&ruleNode{}).on("for d in", answer{out: build}).on("sha256sum < /proc/6666/exe | cut -c1-64) || exit 3; w=", answer{out: check}).
			on("/proc/5555", answer{out: "absent\n"}).on("setsid sh -c", answer{out: "6666\n"}).
			on("/proc/6666", answer{out: "start 88\n"}).on("ss -Hltnp", answer{out: strings.ReplaceAll(held, "5555", "6666")})
		sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/host/svcd","--x","a b"]`, "addr": "127.0.0.1:9001"}}
		x, actx, p := processSetupDesc(t, buildDesc, n, map[string]*subject{"s1": sub})
		out, err := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: params})
		if err != nil {
			t.Fatal(err)
		}
		actx.History.Close()
		var res map[string]any
		for _, r := range readRecords(t, p) {
			if r.Kind == tr.HistoryComplete {
				res = r.Result
			}
		}
		return n, res, sub, out["value"]
	}
	// The binary renamed in place: argv unchanged, its hash the new build's.
	n, res, sub, v := run(hash+" "+newSha+" /new\n", hash+" "+hash+"\n", map[string]string{"proc": "s1", "check_bin_dir": "/new", "builds": "/old /new"})
	if v != tr.OutcomeOK || res["build"] != newSha || res["build_dir"] != "/new" || sub.f["build"] != newSha || n.issued("' sh /host/svcd --x 'a b' >/dev/null") != 1 {
		t.Fatalf("renamed in place: %v %v subject %+v calls %q", v, res, sub.f, n.calls)
	}
	// Red: the renamed binary is not the new build's bytes.
	if _, res, _, v := run(hash+" "+oldSha+" /old\n", hash+" "+strings.Repeat("cd", 32)+"\n", map[string]string{"proc": "s1", "check_bin_dir": "/new", "builds": "/old /new"}); v != tr.OutcomeUnknown ||
		!strings.Contains(fmt.Sprint(res["detail"]), "not /new/svcd") {
		t.Fatalf("old bytes at the new path: %v %v", v, res)
	}
	// Without a swap: the build it runs is recorded (here the old one).
	if _, res, sub, v := run(hash+" "+oldSha+" /old\n", "", map[string]string{"proc": "s1", "builds": "/old /new"}); v != tr.OutcomeOK || res["build"] != oldSha || sub.f["build"] != oldSha {
		t.Fatalf("old build: %v %v %+v", v, res, sub.f)
	}
	// An executable no build names: recorded unknown, the subject's build cleared.
	if _, res, sub, v := run(hash+"\n", "", map[string]string{"proc": "s1", "builds": "/old /new"}); v != tr.OutcomeOK || res["build"] != "unknown" || sub.f["build"] != "" {
		t.Fatalf("no build: %v %v %+v", v, res, sub.f)
	}
}

// stopDesc adds a graceful stop (op stop, SIGTERM) to processDesc.
var stopDesc = strings.Replace(processDesc, `  {"action": "p_restart",`, `  {"action": "p_stop", "verb": "kill", "op": "Env.Kill", "kind": "process", "runs_on": "step_node",
   "params": [{"name": "proc", "kind": "process"}, {"name": "stop_seconds", "kind": "int", "default": "1"}],
   "runner_deadline_seconds": 30,
   "record": {"volume": "", "args": {"proc": "{{proc}}", "signal": "TERM"}},
   "process": {"op": "stop", "subject": "proc", "name": "svcd", "within_param": "stop_seconds", "signal": "TERM", "cite": "x.go:9"}},
  {"action": "p_restart",`, 1)

// The graceful stop: SIGTERM by the recorded identity, its command line kept
// (killed_pid and killed_argv, so a restart relaunches it), a wait until it
// is gone, and the exit status from its exit file as the answer: ok on 0.
// Red controls: status 1 is unknown; no status recorded is unknown; a
// process already gone (nothing sent) is refused; one with no exit file is
// refused before any signal; a stop with no signal, or with KILL, does
// not load.
func TestProcessStopAnswersByTheExitStatus(t *testing.T) {
	argv := base64.StdEncoding.EncodeToString([]byte("/b/svcd\x00--x\x00"))
	run := func(term, exit answer, exitFile string) (*ruleNode, string, *subject) {
		n := (&ruleNode{}).on("kill -TERM 5555", term).on("/proc/5555", answer{out: "absent\n"}).on("cat /logs/s.exit", exit)
		sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "exit_file": exitFile, "addr": "127.0.0.1:9001"}}
		x, actx, _ := processSetupDesc(t, stopDesc, n, map[string]*subject{"s1": sub})
		out, err := x.Handler("p_stop")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1"}})
		if err != nil {
			t.Fatal(err)
		}
		return n, out["value"], sub
	}
	n, v, sub := run(answer{out: "sent " + argv + "\n"}, answer{out: "0 1800000000000000000\n"}, "/logs/s.exit")
	if v != tr.OutcomeOK || sub.f["killed_pid"] != "5555" || sub.f["killed_argv"] != `["/b/svcd","--x"]` || n.issued("kill -TERM 5555") != 1 || n.issued("kill -KILL") != 0 {
		t.Fatalf("green: %v %+v %q", v, sub.f, n.calls)
	}
	if _, v, _ := run(answer{out: "sent " + argv + "\n"}, answer{out: "1 1\n"}, "/logs/s.exit"); v != tr.OutcomeUnknown {
		t.Errorf("status 1: %v", v)
	}
	if _, v, _ := run(answer{out: "sent " + argv + "\n"}, answer{code: 1}, "/logs/s.exit"); v != tr.OutcomeUnknown {
		t.Errorf("no status: %v", v)
	}
	if _, v, _ := run(answer{out: "gone\n"}, answer{out: "0 1\n"}, "/logs/s.exit"); v != tr.OutcomeRefused {
		t.Errorf("already gone: %v", v)
	}
	if n, v, _ := run(answer{out: "sent " + argv + "\n"}, answer{out: "0 1\n"}, ""); v != tr.OutcomeRefused || n.issued("kill") != 0 {
		t.Errorf("no exit file: %v %q", v, n.calls)
	}
	for _, sig := range []string{`"signal": "TERM", `, `"signal": "KILL", `} {
		bad := strings.Replace(stopDesc, `"within_param": "stop_seconds", "signal": "TERM", `, `"within_param": "stop_seconds", `+strings.Replace(sig, "TERM", "", 1), 1)
		if sig == `"signal": "KILL", ` {
			bad = strings.Replace(stopDesc, `"signal": "TERM", "cite": "x.go:9"`, `"signal": "KILL", "cite": "x.go:9"`, 1)
		}
		if bad == stopDesc {
			t.Fatalf("the seed %s did not apply", sig)
		}
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("a stop with %s loaded", sig)
		}
	}
}

// runOwned is the swap restart with an ownership probe (the run's ledger,
// as the block pack declares it) and the given hash answer.
func runOwned(t *testing.T, hashes string) (*ruleNode, map[string]string, *subject) {
	t.Helper()
	desc := strings.Replace(swapDesc, `"log": "/logs/r.{{now_ns}}.log",`,
		`"log": "/logs/r.{{now_ns}}.log", "owned": [{"name": "ledger", "kind": "command", "command": ["/own.sh", "record", "/w", "tok", "svcd", "{{launched.pid}}"], "failure": "recording ownership: {{stderr_first_line}}", "cite": "x.go:9"}],`, 1)
	n := (&ruleNode{}).on("sha256sum < /proc/6666/exe", answer{out: hashes}).on("/proc/5555", answer{out: "absent\n"}).on("setsid sh -c", answer{out: "6666\n"}).
		on("/proc/6666", answer{out: "start 88\n"}).on("/own.sh record", answer{}).on("ss -Hltnp", answer{out: strings.ReplaceAll(held, "5555", "6666")})
	sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/old/svcd","--x","a b"]`, "addr": "127.0.0.1:9001"}}
	x, actx, _ := processSetupDesc(t, desc, n, map[string]*subject{"s1": sub})
	out, err := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1", "swap_bin_dir": "/new"}})
	if err != nil {
		t.Fatal(err)
	}
	return n, out, sub
}

// ownedRun is the swap restart with an ownership probe, over node n, under
// the step context ctx.
func ownedRun(t *testing.T, ctx context.Context, n *ruleNode) (map[string]string, *subject) {
	t.Helper()
	desc := strings.Replace(swapDesc, `"log": "/logs/r.{{now_ns}}.log",`,
		`"log": "/logs/r.{{now_ns}}.log", "owned": [{"name": "ledger", "kind": "command", "command": ["/own.sh", "record", "/w", "tok", "svcd", "{{launched.pid}}"], "failure": "recording ownership: {{stderr_first_line}}", "cite": "x.go:9"}],`, 1)
	sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/old/svcd","--x","a b"]`, "addr": "127.0.0.1:9001"}}
	x, actx, _ := processSetupDesc(t, desc, n, map[string]*subject{"s1": sub})
	out, err := x.Handler("p_restart")(ctx, actx, tr.Action{Params: map[string]string{"proc": "s1", "swap_bin_dir": "/new"}})
	if err != nil {
		t.Fatal(err)
	}
	return out, sub
}

// Review P1 (re-read): ownership is registered FIRST, right after the
// identity, in a context of its own: a step deadline reached while the swap
// is hashed leaves the child owned (the ledger record ran, before any hash),
// and a failed registration stops and reaps the child and answers the
// failure, never a live unowned child.
func TestProcessOwnershipComesBeforeTheHash(t *testing.T) {
	n := (&ruleNode{}).on("/proc/5555", answer{out: "absent\n"}).on("setsid sh -c", answer{out: "6666\n"}).
		on("/proc/6666", answer{out: "start 88\n"}).on("/own.sh record", answer{}).stuck("sha256sum")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, sub := ownedRun(t, ctx, n)
	rec, hash := -1, -1
	for i, c := range n.calls {
		if strings.Contains(c, "/own.sh record /w tok svcd 6666") && rec < 0 {
			rec = i
		}
		if strings.Contains(c, "sha256sum") && hash < 0 {
			hash = i
		}
	}
	if out["value"] != tr.OutcomeUnknown || rec < 0 || hash < 0 || rec > hash || sub.f["pid"] != "6666" || sub.f["pid_start"] != "88" {
		t.Fatalf("the deadline during the hash: %v record at %d, hash at %d, subject %+v", out, rec, hash, sub.f)
	}
	// Red: the registration fails (a read-only ledger): the child is stopped
	// by its identity and reaped, and the answer says so.
	n = (&ruleNode{}).on("/proc/5555", answer{out: "absent\n"}).on("setsid sh -c", answer{out: "6666\n"}).
		on("kill -KILL", answer{out: "sent YQ==\n"}).on("/proc/6666", answer{out: "start 88\n"}, answer{out: "absent\n"}).
		on("/own.sh record", answer{code: 1, errOut: "ledger: read-only file system"})
	out, sub = ownedRun(t, context.Background(), n)
	if out["value"] != tr.OutcomeUnknown || n.issued("kill -KILL 6666") != 1 || n.issued("sha256sum") != 0 || sub.f["pid"] != "" {
		t.Fatalf("a failed registration: %v calls %q subject %+v", out, n.calls, sub.f)
	}
}

// cancelOn cancels the step's context as soon as a command containing match
// is run (the step's deadline reached right after the launch).
type cancelOn struct {
	*ruleNode
	match  string
	cancel context.CancelFunc
}

func (c cancelOn) Run(ctx context.Context, cmd string) (string, string, int, error) {
	o, e, code, err := c.ruleNode.Run(ctx, cmd)
	if strings.Contains(cmd, c.match) {
		c.cancel()
	}
	return o, e, code, err
}

// The step's deadline reached right after the launch: the identity read and
// the ledger record still run (their own context), so the child is owned;
// the hash after them finds the step expired and answers unknown.
func TestProcessOwnershipSurvivesTheStepDeadline(t *testing.T) {
	n := (&ruleNode{}).on("/proc/5555", answer{out: "absent\n"}).on("setsid sh -c", answer{out: "6666\n"}).
		on("/proc/6666", answer{out: "start 88\n"}).on("/own.sh record", answer{}).on("sha256sum", answer{out: "x x\n"})
	ctx, cancel := context.WithCancel(context.Background())
	desc := strings.Replace(swapDesc, `"log": "/logs/r.{{now_ns}}.log",`,
		`"log": "/logs/r.{{now_ns}}.log", "owned": [{"name": "ledger", "kind": "command", "command": ["/own.sh", "record", "/w", "tok", "svcd", "{{launched.pid}}"], "failure": "recording ownership: {{stderr_first_line}}", "cite": "x.go:9"}],`, 1)
	sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/old/svcd","--x","a b"]`, "addr": "127.0.0.1:9001"}}
	x, actx, _ := processSetupDesc(t, desc, cancelOn{n, "setsid sh -c", cancel}, map[string]*subject{"s1": sub})
	out, err := x.Handler("p_restart")(ctx, actx, tr.Action{Params: map[string]string{"proc": "s1", "swap_bin_dir": "/new"}})
	if err != nil {
		t.Fatal(err)
	}
	if out["value"] != tr.OutcomeUnknown || n.issued("/own.sh record /w tok svcd 6666") != 1 || sub.f["pid"] != "6666" || sub.f["pid_start"] != "88" {
		t.Fatalf("the step expired after the launch: %v calls %q subject %+v", out, n.calls, sub.f)
	}
}

// The owning launcher (every host): with a launcher declared, the process
// starts through it (argv after its words), its Owned probes are not run
// (the launcher owned the child before it answered), and its exit file is
// the launcher's. An identity read that fails after the launch kills
// nothing by a bare pid: the answer is unknown and says the launcher's
// ledger has the child.
func TestProcessOwningLauncher(t *testing.T) {
	desc := strings.Replace(processDesc, `"log": "/logs/r.{{now_ns}}.log",`,
		`"log": "/logs/r.{{now_ns}}.log", "launcher": {"command": ["/own.sh", "spawn", "/w", "tok", "svcd", "--log", "{{launched.log}}", "--"], "exit_file": "/w/log/svcd.{{launched.pid}}.exit", "cite": "x.go:9"}, "owned": [{"name": "ledger", "kind": "command", "command": ["/own.sh", "record", "/w", "tok", "svcd", "{{launched.pid}}"], "failure": "recording ownership: {{stderr_first_line}}", "cite": "x.go:9"}],`, 1)
	run := func(n *ruleNode) (map[string]string, *subject) {
		sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/old/svcd","--x","a b"]`, "addr": "127.0.0.1:9001"}}
		x, actx, _ := processSetupDesc(t, desc, n, map[string]*subject{"s1": sub})
		out, err := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1"}})
		if err != nil {
			t.Fatal(err)
		}
		return out, sub
	}
	n := (&ruleNode{}).on("/proc/5555", answer{out: "absent\n"}).on("/own.sh spawn", answer{out: "6666\n"}).
		on("/proc/6666", answer{out: "start 88\n"}).on("ss -Hltnp", answer{out: strings.ReplaceAll(held, "5555", "6666")})
	out, sub := run(n)
	if out["value"] != tr.OutcomeOK || n.issued("/own.sh spawn /w tok svcd --log /logs/r.") != 1 || n.issued(" -- /old/svcd --x 'a b'") != 1 ||
		n.issued("/own.sh record") != 0 || n.issued("setsid sh -c") != 0 || sub.f["exit_file"] != "/w/log/svcd.6666.exit" {
		t.Fatalf("the owned launch: %v calls %q subject %+v", out, n.calls, sub.f)
	}
	// Red: the identity read fails after the launch: nothing killed.
	n = (&ruleNode{}).on("/proc/5555", answer{out: "absent\n"}).on("/own.sh spawn", answer{out: "6666\n"}).
		on("/proc/6666", answer{code: 3})
	out, _ = run(n)
	if out["value"] != tr.OutcomeUnknown || n.issued("kill -") != 0 {
		t.Fatalf("a failed identity read: %v calls %q", out, n.calls)
	}
}

// A start whose process exits before it serves records the exit status the
// launch wrapper (or the owning launcher) wrote for it: result exit_status
// (an int) and exit_ns, read from that launch's own exit file, never
// guessed: no record, or a malformed one, is no field. The three places a
// start finds its process gone: right after the launch (exited at once),
// while it waits for readiness (exited before serving), and an owning
// launcher that failed because its child was already gone and named it
// (its last line of output). Red controls: no record; a malformed record;
// an identity that cannot be read (the process may run: no exit read); a
// launcher that names no pid; a process that serves (no exit read).
func TestProcessStartRecordsTheExitStatus(t *testing.T) {
	const ns = "1796165018725165295"
	start := func(n *ruleNode) (map[string]any, string) {
		t.Helper()
		sub := &subject{f: map[string]string{"addr": "127.0.0.1:9001", "epoch": "2"}}
		x, actx, p := processSetup(t, n, map[string]*subject{"s1": sub})
		out, err := x.Handler("p_start")(context.Background(), actx, tr.Action{Params: map[string]string{"svc": "s1", "ready_seconds": "1"}})
		if err != nil {
			t.Fatal(err)
		}
		actx.History.Close()
		var res map[string]any
		for _, r := range readRecords(t, p) {
			if r.Kind == tr.HistoryComplete {
				res = r.Result
			}
		}
		return res, out["value"]
	}
	beforeServing := func(exit answer) *ruleNode {
		return (&ruleNode{}).on("exitrec=", exit).on("ss -Hltnp", answer{}).on("setsid sh -c", answer{out: "5555\n"}).
			on("/proc/5555", answer{out: "start 77\n"}, answer{out: "absent\n"})
	}
	n := beforeServing(answer{out: "75 " + ns + "\n"})
	res, v := start(n)
	if v != tr.OutcomeUnknown || res["detail"] != "svcd exited before serving" || res["exit_status"] != float64(75) || res["exit_ns"] != float64(1796165018725165295) || res["pid"] != "5555" {
		t.Fatalf("exited before serving: %v %v", v, res)
	}
	if n.issued("exitrec=/logs/s1.") != 1 || n.issued(".log.exit;") != 1 {
		t.Fatalf("the exit record is not the launch's own exit file: %q", n.calls)
	}
	for name, exit := range map[string]answer{"no record": {out: "absent\n"}, "malformed": {out: "75\n"}, "not numbers": {out: "x y\n"}, "unreadable": {errOut: "denied", code: 1}} {
		if res, v := start(beforeServing(exit)); v != tr.OutcomeUnknown || res["detail"] != "svcd exited before serving" {
			t.Errorf("%s: %v %v", name, v, res)
		} else if _, has := res["exit_status"]; has {
			t.Errorf("%s: an exit status recorded: %v", name, res)
		} else if _, has := res["exit_ns"]; has {
			t.Errorf("%s: an exit time recorded: %v", name, res)
		}
	}
	// Exited at once: gone at the first identity read.
	n = (&ruleNode{}).on("exitrec=", answer{out: "1 " + ns + "\n"}).on("ss -Hltnp", answer{}).on("setsid sh -c", answer{out: "5555\n"}).
		on("/proc/5555", answer{out: "absent\n"})
	if res, v := start(n); v != tr.OutcomeUnknown || res["exit_status"] != float64(1) {
		t.Fatalf("exited at once: %v %v", v, res)
	}
	// Red: the identity cannot be read: the process may run, no exit read.
	n = (&ruleNode{}).on("exitrec=", answer{out: "1 " + ns + "\n"}).on("ss -Hltnp", answer{}).on("setsid sh -c", answer{out: "5555\n"}).
		on("/proc/5555", answer{code: 3})
	if res, v := start(n); v != tr.OutcomeUnknown || res["exit_status"] != nil || n.issued("exitrec=") != 0 {
		t.Fatalf("identity unreadable: %v %v %q", v, res, n.calls)
	}
	// Red: a process that serves: no exit read.
	n = (&ruleNode{}).on("exitrec=", answer{out: "0 " + ns + "\n"}).on("ss -Hltnp", answer{}, answer{out: held}).on("setsid sh -c", answer{out: "5555\n"}).
		on("/proc/5555", answer{out: "start 77\n"}).on("curl ", answer{out: `{"Name":"s1","Epoch":3}`})
	if res, v := start(n); v != tr.OutcomeOK || res["exit_status"] != nil || n.issued("exitrec=") != 0 {
		t.Fatalf("serving: %v %v %q", v, res, n.calls)
	}

	// The owning launcher (a restart, as the block pack's holder restart
	// launches): it failed because its child was already gone, and named it.
	desc := strings.Replace(processDesc, `"log": "/logs/r.{{now_ns}}.log",`,
		`"log": "/logs/r.{{now_ns}}.log", "launcher": {"command": ["/own.sh", "spawn", "/w", "tok", "svcd", "--log", "{{launched.log}}", "--"], "exit_file": "/w/log/svcd.{{launched.pid}}.exit", "cite": "x.go:9"},`, 1)
	restart := func(n *ruleNode) (map[string]any, string) {
		t.Helper()
		sub := &subject{f: map[string]string{"pid": "5555", "pid_start": "77", "killed_pid": "5555", "killed_argv": `["/old/svcd","--x"]`, "addr": "127.0.0.1:9001"}}
		x, actx, p := processSetupDesc(t, desc, n, map[string]*subject{"s1": sub})
		out, err := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1"}})
		if err != nil {
			t.Fatal(err)
		}
		actx.History.Close()
		var res map[string]any
		for _, r := range readRecords(t, p) {
			if r.Kind == tr.HistoryComplete {
				res = r.Result
			}
		}
		return res, out["value"]
	}
	gone := "m0-own: svcd (pid 6666, start 88) is not running as launched: it exited at once or its pid is another process now (see /logs/r.1.log)"
	n = (&ruleNode{}).on("exitrec=", answer{out: "1 " + ns + "\n"}).on("/proc/5555", answer{out: "absent\n"}).on("/own.sh spawn", answer{out: "6666\n", errOut: gone, code: 1})
	res, v = restart(n)
	if v != tr.OutcomeUnknown || res["pid"] != "6666" || res["exit_status"] != float64(1) || res["exit_ns"] != float64(1796165018725165295) ||
		!strings.Contains(fmt.Sprint(res["detail"]), "is not running as launched") || n.issued("exitrec=/w/log/svcd.6666.exit;") != 1 {
		t.Fatalf("the launcher's gone child: %v %v %q", v, res, n.calls)
	}
	// Red: the launcher names no pid: nothing read, no pid recorded.
	n = (&ruleNode{}).on("exitrec=", answer{out: "1 " + ns + "\n"}).on("/proc/5555", answer{out: "absent\n"}).on("/own.sh spawn", answer{errOut: "m0-own: svcd not started: not owned", code: 1})
	if res, v := restart(n); v != tr.OutcomeUnknown || res["pid"] != nil || res["exit_status"] != nil || n.issued("exitrec=") != 0 {
		t.Fatalf("a launcher refusal with no pid: %v %v %q", v, res, n.calls)
	}
	// Red: the launcher named its gone child but wrote no exit record: the
	// pid, and no status.
	n = (&ruleNode{}).on("exitrec=", answer{out: "absent\n"}).on("/proc/5555", answer{out: "absent\n"}).on("/own.sh spawn", answer{out: "6666\n", errOut: gone, code: 1})
	if res, v := restart(n); v != tr.OutcomeUnknown || res["pid"] != "6666" || res["exit_status"] != nil {
		t.Fatalf("no exit record: %v %v", v, res)
	}
}
