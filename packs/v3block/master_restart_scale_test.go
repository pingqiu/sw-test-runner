package v3block

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The pieces the master-restart scale scenario
// (scenarios/v3block/master-restart-scale.yaml) needs beyond the existing
// actions: the holder's readiness as a light observation (v3_op_ready), an
// await that records the try where its field moved and, with back, the try
// where it came back (a fence and the holder serving again), a stop of the
// master followed by its restart in one step (so a parallel phase can run
// it beside the awaits and the writes), a run plan whose bind tests cover
// only the holders that will listen, and a cluster spec of 999 volumes
// written under the kernel's limit on one argument.

// readyRun runs v3_op_await with observe v3_op_ready over a fake
// observation that records status.ready = values[i] at its i-th try (verb
// ready), after one such observation before the step (before, if set).
func readyRun(t *testing.T, before string, values []string, params map[string]string) (map[string]string, error, []tr.HistoryRecord) {
	t.Helper()
	defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
	i := 0
	obs := func(actx *tr.ActionContext, v string) error {
		return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "ready", Volume: "v1",
			Result: map[string]any{"status": map[string]any{"answered": true, "ready": v == "true", "not_ready_reason": map[bool]string{true: "", false: "lease_not_held"}[v == "true"]}}})
	}
	awaitObserve = func(string) tr.ActionHandlerFunc {
		return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			v := values[min(i, len(values)-1)]
			i++
			return map[string]string{"value": "observed"}, obs(actx, v)
		}
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if before != "" {
		if err := obs(actx, before); err != nil {
			t.Fatal(err)
		}
	}
	ps := map[string]string{"volume": "v1", "observe": "v3_op_ready", "field": "status.ready", "within_seconds": "2", "every_seconds": "0"}
	for k, v := range params {
		ps[k] = v
	}
	out, rerr := v3OpAwait(context.Background(), actx, tr.Action{Params: ps})
	h.Close()
	return out, rerr, records(t, p)
}

func awaitRecord(t *testing.T, recs []tr.HistoryRecord) map[string]any {
	t.Helper()
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Verb == "await" {
			return recs[i].Result
		}
	}
	t.Fatalf("no await record: %+v", recs)
	return nil
}

// readySeqs are the seqs of the ready observations, in order.
func readySeqs(recs []tr.HistoryRecord) []float64 {
	var out []float64
	for _, r := range recs {
		if r.Verb == "ready" {
			out = append(out, float64(r.Seq))
		}
	}
	return out
}

// v3_op_await over the readiness observation: the move (a fence: ready true
// to false) names the observation that first read the new value and the
// last one that still read the start value, each by its seq and its clocks;
// with back, the step goes on to the observation that reads the start value
// again (serving again), named the same way. Red controls: a field that
// never comes back answers back unknown at its own bound, the move still
// ok; without back the step ends at the move and records no back; an
// unknown back mode is the runner's error.
func TestAwaitBackRecordsTheFenceAndTheReturn(t *testing.T) {
	out, err, recs := readyRun(t, "true", []string{"true", "false", "false", "true"}, map[string]string{"start": "last", "back": "true", "back_within_seconds": "2"})
	if err != nil || out["value"] != tr.OutcomeOK || out["from"] != "true" || out["to"] != "false" || out["back"] != tr.OutcomeOK {
		t.Fatalf("fence and return: %v %v", out, err)
	}
	seqs := readySeqs(recs) // before, try 1 (true), try 2 (false), try 3 (false), try 4 (true)
	rec := awaitRecord(t, recs)
	ch, _ := rec["change"].(map[string]any)
	first, _ := ch["first"].(map[string]any)
	lastBefore, _ := ch["last_before"].(map[string]any)
	if len(seqs) != 5 || first["seq"] != seqs[2] || lastBefore["seq"] != seqs[1] || first["mono_ns"] == nil || first["from_mono_ns"] == nil {
		t.Fatalf("change %v (ready seqs %v)", rec["change"], seqs)
	}
	back, _ := rec["back"].(map[string]any)
	bFirst, _ := back["first"].(map[string]any)
	bLast, _ := back["last_before"].(map[string]any)
	if back["outcome"] != tr.OutcomeOK || bFirst["seq"] != seqs[4] || bLast["seq"] != seqs[3] || back["tries"] != float64(2) || back["within_seconds"] != float64(2) {
		t.Fatalf("back %v (ready seqs %v)", rec["back"], seqs)
	}
	if rec["outcome"] != tr.OutcomeOK || rec["observe"] != "v3_op_ready" || rec["tries"] != float64(2) {
		t.Fatalf("await %v", rec)
	}
	// The move before the first try counts with start last: its last_before is
	// the observation recorded before the step.
	_, _, recs = readyRun(t, "true", []string{"false", "true"}, map[string]string{"start": "last", "back": "true", "back_within_seconds": "2"})
	seqs = readySeqs(recs)
	ch, _ = awaitRecord(t, recs)["change"].(map[string]any)
	if lb, _ := ch["last_before"].(map[string]any); lb["seq"] != seqs[0] {
		t.Fatalf("start last: last_before %v, ready seqs %v", ch, seqs)
	}
	// Red: it never comes back.
	out, err, recs = readyRun(t, "true", []string{"true", "false"}, map[string]string{"start": "last", "back": "true", "back_within_seconds": "1"})
	back, _ = awaitRecord(t, recs)["back"].(map[string]any)
	if err != nil || out["value"] != tr.OutcomeOK || out["back"] != tr.OutcomeUnknown || back["outcome"] != tr.OutcomeUnknown || back["first"] != nil || !strings.Contains(fmt.Sprint(back["why"]), "did not come back") {
		t.Fatalf("never back: %v %v %v", out, err, back)
	}
	// Red: without back, the step ends at the move.
	out, err, recs = readyRun(t, "true", []string{"false", "true"}, map[string]string{"start": "last"})
	if rec := awaitRecord(t, recs); err != nil || out["value"] != tr.OutcomeOK || rec["back"] != nil || len(readySeqs(recs)) != 2 {
		t.Fatalf("no back: %v %v %v", out, err, rec)
	}
	if _, err, _ := readyRun(t, "true", []string{"false"}, map[string]string{"back": "yes"}); err == nil {
		t.Fatal("back yes was taken")
	}
}

// v3_op_ready is a declared observation (verb ready) of the holder's GET
// /status alone, one step, its part status, and v3_op_await may repeat it.
// Red controls: an action with any other step (the master's workspace show
// or the HEAD read would block while the master does not answer) fails.
func TestReadyIsADeclaredHolderOnlyObservation(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	if !r.Has("v3_op_ready") {
		t.Fatal("v3_op_ready is not registered")
	}
	if awaitObserves["v3_op_ready"] != "ready" {
		t.Fatalf("v3_op_await does not repeat v3_op_ready: %v", awaitObserves)
	}
	for _, a := range blockActions.File.Actions {
		if a.Action != "v3_op_ready" {
			continue
		}
		if a.Verb != "ready" || a.Kind != "observe" || len(a.Steps) != 1 {
			t.Fatalf("v3_op_ready: verb %q kind %q, %d steps", a.Verb, a.Kind, len(a.Steps))
		}
		st := a.Steps[0]
		b, _ := json.Marshal(st.Command)
		if !strings.Contains(string(b), "packs/v3block/scripts/holder_ready.py") || !strings.Contains(string(b), "{{volume.status_addr}}") || strings.Contains(string(b), "sw-block") {
			t.Fatalf("v3_op_ready runs %s", b)
		}
		if _, ok := st.Read.Fields["status"]; !ok {
			t.Fatalf("v3_op_ready reads into %v, not status", st.Read.Fields)
		}
		return
	}
	t.Fatal("v3_op_ready is not declared in product/actions.json")
}

// stopRestartCase is the graceful stop of the master (pid 77), then, with
// restart, its start again (pid 88) that answers.
func stopRestartCase(t *testing.T, params map[string]string, term string) eqCase {
	mk, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700"})
	return eqCase{name: "stop-restart", params: params,
		vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok"}), vols: faultVols(false),
		rules: []eqRule{
			{"kill -TERM 77", []eqAnswer{{out: term}}},
			{"/proc/77", []eqAnswer{{out: "absent\n"}}},
			{"cat /w/owned", []eqAnswer{{out: masterLedger}, {out: masterLedger}, {out: masterLedger + "88 800 blockmaster-restart1\n"}}},
			{"cat /w/log/blockmaster.77.exit", []eqAnswer{{out: "0 1800000000000000000\n"}}},
			{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
			{"stall_absent", []eqAnswer{{out: "stall_absent=1\n"}}},
			{"/proc/88", []eqAnswer{{out: "start 800\n"}}},
			{"v3ctl", []eqAnswer{{out: `{"outcome":"refused","volume":"v1","error":"not created"}`, code: 1}}},
		}}
}

// v3_op_stop_master with restart true: the graceful stop (verb kill), then
// in the same step the restart of the master it stopped (verb restart, the
// v3_op_restart of the blockmaster, with its ready bound), two operations
// recorded in that order; the step answers the stop's outcome as value and
// the restart's as restart. Red controls: without restart nothing is
// started; a stop that sent nothing (refused) starts nothing; restart
// anything but true or false is the runner's error.
func TestStopMasterThenRestartInOneStep(t *testing.T) {
	sent := "sent " + cmdline(masterArgv) + "\n"
	r := runEq(t, v3OpStopMaster, stopRestartCase(t, map[string]string{"stop_seconds": "2", "restart": "true", "restart_ready_seconds": "2"}, sent), false)
	var verbs []string
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryComplete {
			verbs = append(verbs, rec.Verb+":"+rec.Outcome)
			if rec.Outcome != tr.OutcomeOK {
				t.Logf("%s: %v", rec.Verb, rec.Result)
			}
		}
	}
	if r.err != nil || strings.Join(verbs, " ") != "kill:ok restart:ok" || r.ret["value"] != tr.OutcomeOK || r.ret["restart"] != tr.OutcomeOK {
		t.Fatalf("stop then restart: %v %v %v", r.err, r.ret, verbs)
	}
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryInvoke && rec.Verb == "restart" && (rec.Args["process"] != "blockmaster" || rec.Op != "Env.Restart") {
			t.Fatalf("restart recorded as %+v", rec)
		}
	}
	var p faultProc
	_ = json.Unmarshal([]byte(r.vars[masterVar]), &p)
	if p.PID != "88" || p.KilledPID != "" {
		t.Fatalf("master state %+v", p)
	}
	// Red: no restart asked.
	r = runEq(t, v3OpStopMaster, stopRestartCase(t, map[string]string{"stop_seconds": "2"}, sent), false)
	for _, c := range r.calls {
		if strings.Contains(c, "/own.sh spawn") {
			t.Fatalf("started without restart: %v", r.calls)
		}
	}
	// Red: the stop sent nothing (the master was gone).
	r = runEq(t, v3OpStopMaster, stopRestartCase(t, map[string]string{"stop_seconds": "2", "restart": "true", "restart_ready_seconds": "2"}, "gone\n"), false)
	for _, c := range r.calls {
		if strings.Contains(c, "/own.sh spawn") {
			t.Fatalf("started after a refused stop: %v", r.calls)
		}
	}
	if r.err != nil || r.ret["value"] != tr.OutcomeRefused || r.ret["restart"] != "not run" {
		t.Fatalf("refused stop: %v %v", r.err, r.ret)
	}
	if r := runEq(t, v3OpStopMaster, stopRestartCase(t, map[string]string{"restart": "yes"}, sent), false); r.err == nil {
		t.Fatal("restart yes was taken")
	}
}

// mrNames are n volume names v001.., as the scenario's names step prints them.
func mrNames(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("v%03d", i+1)
	}
	return out
}

// v3_run_plan listen_volumes: the volumes whose holders will listen; the
// block and the slots stay sized by every declared volume, and listeners
// (the preflight's bind tests) holds the daemons' and those volumes' only,
// each at its index in volumes. 999 declared, 8 listening: 7 + 64 rows, not
// 7999 (about 144 KB, above the kernel's 128 KiB bound on one argument or
// environment string, so the preflight's command could not even start).
// Red controls: a listen volume that is not declared is refused; without
// listen_volumes every declared volume is listed, as before.
func TestRunPlanListensOnlyTheLiveVolumes(t *testing.T) {
	plan := func(vols, listen []string) (map[string]string, error) {
		actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		ps := map[string]string{"port_base": "23000", "volumes": strings.Join(vols, " "), "run_tag": "mr"}
		if listen != nil {
			ps["listen_volumes"] = strings.Join(listen, " ")
		}
		_, err := v3RunPlan(context.Background(), actx, tr.Action{Params: ps})
		return actx.Vars, err
	}
	all := mrNames(999)
	vars, err := plan(all, all[:8])
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Fields(vars["listeners"])
	want := runListeners(23000, 8)
	if strings.Join(rows, " ") != strings.Join(want, " ") || len(rows) != 71 {
		t.Fatalf("listeners %d rows, want the 71 of the daemons and v001..v008", len(rows))
	}
	if len(vars["listeners"]) > 64<<10 {
		t.Fatalf("listeners is %d bytes", len(vars["listeners"]))
	}
	if vars["slots"] != "23 24 25 26 27 28 29 30 31 32 33" {
		t.Fatalf("slots %q: the block of 999 volumes", vars["slots"])
	}
	// Not the first eight: each at its own index.
	vars, err = plan(all, []string{"v002", "v999"})
	if err != nil {
		t.Fatal(err)
	}
	full := runListeners(23000, 999)
	pick := append(append(append([]string{}, full[:7]...), full[7+8:7+16]...), full[7+998*8:]...)
	if vars["listeners"] != strings.Join(pick, " ") {
		t.Fatalf("v002 v999: %q", vars["listeners"])
	}
	if _, err := plan(all[:33], []string{"v034"}); err == nil {
		t.Fatal("an undeclared listen volume was taken")
	}
	vars, err = plan(all[:33], nil)
	if err != nil || len(strings.Fields(vars["listeners"])) != 7+33*8 {
		t.Fatalf("without listen_volumes: %v %d rows", err, len(strings.Fields(vars["listeners"])))
	}
	// With spares (the generator's fresh names), a spare's holder starts
	// during the run and listens too: listen_volumes is refused beside them.
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	_, err = v3RunPlan(context.Background(), actx, tr.Action{Params: map[string]string{"port_base": "23000",
		"volumes": strings.Join(all[:8], " "), "spares": "4", "run_tag": "mr", "listen_volumes": "v001"}})
	if err == nil || !strings.Contains(err.Error(), "listen_volumes with spares") {
		t.Fatalf("listen_volumes beside spares: %v", err)
	}
}

// argLimitNode refuses, as execve(2) does with E2BIG, a command longer than
// the kernel's bound on one argument (MAX_ARG_STRLEN, 128 KiB: bash -c CMD);
// on Linux it runs the others with bash.
type argLimitNode struct {
	calls []string
}

const maxArgStrlen = 128 << 10

func (n *argLimitNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.calls = append(n.calls, cmd)
	if len(cmd) >= maxArgStrlen {
		return "", "", -1, fmt.Errorf("fork/exec /bin/bash: argument list too long")
	}
	if runtime.GOOS != "linux" {
		return "", "", 0, nil
	}
	c := exec.CommandContext(ctx, "bash", "-c", cmd)
	out, err := c.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), string(ee.Stderr), ee.ExitCode(), nil
	}
	return string(out), "", 0, err
}
func (n *argLimitNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// v3_op_spec of 999 volumes: the spec (about 270 KB) is written by commands
// each under the kernel's bound on one argument, and (on Linux, run with
// bash) the file is exactly the spec text. Red control: the spec of 33
// volumes is written too, the same way.
func TestSpecOf999VolumesIsWrittenUnderTheArgumentLimit(t *testing.T) {
	for _, n := range []int{999, 33} {
		node := &argLimitNode{}
		old := opNode
		opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
		dir := t.TempDir()
		path := filepath.ToSlash(filepath.Join(dir, "spec", "cluster-spec.yaml"))
		actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		out, err := v3OpSpec(context.Background(), actx, tr.Action{Node: "host", Params: map[string]string{
			"volumes": strings.Join(mrNames(n), " "), "spec_path": path, "base_port": "23000", "nqn_prefix": "nqn.2026-11.io.seaweedfs:op-mr-"}})
		opNode = old
		if err != nil || out["value"] != strconv.Itoa(n) {
			t.Fatalf("%d volumes: %v %v", n, out, err)
		}
		for _, c := range node.calls {
			if len(c) >= maxArgStrlen {
				t.Fatalf("%d volumes: a command of %d bytes", n, len(c))
			}
		}
		vs, _ := specVolumes(mrNames(n), 23000, "nqn.2026-11.io.seaweedfs:op-mr-")
		if runtime.GOOS == "linux" {
			b, err := os.ReadFile(path)
			if err != nil || string(b) != specText(vs) {
				t.Fatalf("%d volumes: the file is not the spec (%d bytes, want %d): %v", n, len(b), len(specText(vs)), err)
			}
		}
		if n == 999 && (len(specText(vs)) < maxArgStrlen || len(node.calls) < 3) {
			t.Fatalf("the 999-volume spec is %d bytes in %d commands", len(specText(vs)), len(node.calls))
		}
	}
}
