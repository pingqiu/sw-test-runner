package v3block

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// killStartCase is a v3_op_kill_starting run on the blockmaster the runner
// stopped (pid 77), with the given rules.
func killStartCase(t *testing.T, killed bool, attempts string, rules []eqRule) eqRun {
	t.Helper()
	p := faultProc{Name: "blockmaster", PID: "77", Start: "700", Argv: masterArgv}
	if killed {
		p.KilledPID = "77"
	}
	mk, _ := json.Marshal(p)
	c := eqCase{name: "k1", params: map[string]string{"process": "blockmaster", "attempts": attempts},
		vars: faultVars(t, map[string]string{masterVar: string(mk), "own_script": "/own.sh", "owner": "tok", "master": "127.0.0.1:21003"}), vols: faultVols(false), rules: rules}
	return runEq(t, v3OpKillStarting, c, false)
}

func killStartComplete(t *testing.T, r eqRun) tr.HistoryRecord {
	t.Helper()
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryComplete && rec.Verb == "kill" {
			return rec
		}
	}
	t.Fatalf("no kill completion in %+v (err %v)", r.records, r.err)
	return tr.HistoryRecord{}
}

// seen is the catch script's answer: what it observed of the stopped process.
func seen(trigger, state, start, exe, held, fds, changed string) eqAnswer {
	return eqAnswer{out: "continued=1\ntrigger=" + trigger + "\nbinary=/w/bin/blockmaster\nstate=" + state + "\nstart=" + start + "\nexe=" + exe +
		"\nport_held=" + held + "\nstore_fds=" + fds + "\nstore_changed=" + changed + "\n"}
}

// masterRules: one attempt (pid 88, start 800) whose catch answers c.
func masterRules(c ...eqAnswer) []eqRule {
	return []eqRule{
		{"kill -CONT", c},
		{"state_at_start", []eqAnswer{{out: "T 800\n"}}},
		{"ss -Hltn", []eqAnswer{{}}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}, {out: "absent\n"}}},
	}
}

// K1 (architect's ruling on #200): the cell counts only when, at the kill,
// the BINARY was running (/proc/PID/exe the product's), had begun its start
// work (a store file open or changed since the launch) and did not hold its
// port. The launch is a shell stopped before its exec, let go and stopped
// at the first observation of the binary. Red controls, each a miss and
// with every attempt a miss the cell NOT EXERCISED (unknown,
// not_exercised): the binary never ran (killed before its exec), it touched
// nothing, it held the port, it was not stopped; refused when nothing
// could start.
func TestKillStartingCatchesTheBinaryInItsStart(t *testing.T) {
	hit := seen("exe", "T", "800", "/w/bin/blockmaster", "false", "2", "1")
	r := killStartCase(t, true, "5", masterRules(hit))
	c := killStartComplete(t, r)
	if c.Outcome != tr.OutcomeOK || c.Result["pid"] != "88" || c.Result["port"] != "21003" || c.Result["port_held"] != false || c.Result["stopped_after_exec"] != true ||
		c.Result["exe"] != "/w/bin/blockmaster" || c.Result["store_fds"] != float64(2) || c.Result["store_changed"] != float64(1) || c.Result["attempt"] != float64(1) {
		t.Fatalf("hit: %+v", c)
	}
	// Per attempt, what C5 reads: let go, the port at the kill, the kill certain.
	att, _ := c.Result["attempts"].([]any)
	if a, _ := att[0].(map[string]any); len(att) != 1 || a["continued"] != true || a["port_held"] != "false" || a["killed"] != true || a["pid"] != "88" || a["start"] != "800" || a["stopped"] != true {
		t.Errorf("attempts %v", att)
	}
	var inv tr.HistoryRecord
	var spawn, catch string
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryInvoke {
			inv = rec
		}
	}
	for _, call := range r.calls {
		if strings.Contains(call, "/own.sh spawn") {
			spawn = call
		}
		if strings.Contains(call, "kill -CONT") {
			catch = call
		}
	}
	if inv.Op != "Env.Kill" || inv.Args["signal"] != "KILL" || inv.Args["during"] != "start" || inv.Args["process"] != "blockmaster" {
		t.Errorf("invoke %+v", inv)
	}
	if !strings.Contains(spawn, `blockmaster-killstart1 -- sh -c 'kill -STOP $$; exec "$@"' blockmaster-killstart1 `) {
		t.Errorf("the launch is not a shell stopped before its exec: %q", spawn)
	}
	// The catch: the master's mode (exe), its store from the command line,
	// a marker in WORK/log, and it never kills.
	for _, want := range []string{"want=800", "same || {", "mode=exe", "/w/master/authority", "killstart1.mark", `readlink "/proc/$pid/exe"`, `kill -STOP "$pid"`, "/w/log/catch-stops", `echo "begin catch=$$@$me target=$pid@$want"`, `echo "stop catch=$$@$me target=$pid@$want`} {
		if !strings.Contains(catch, want) {
			t.Errorf("the catch lacks %q: %q", want, catch)
		}
	}
	if strings.Contains(catch, "-KILL") {
		t.Errorf("the catch kills: %q", catch)
	}
	var after faultProc
	if err := json.Unmarshal([]byte(r.vars[masterVar]), &after); err != nil || after.PID != "88" || after.KilledPID != "88" || len(after.Argv) == 0 || after.Argv[0] != masterArgv[0] {
		t.Errorf("the master state after the kill: %+v %v", after, err)
	}
	// Red: each a miss; one attempt, so the cell not exercised.
	for name, c := range map[string]struct {
		ans  eqAnswer
		want string
	}{
		"before its exec":  {seen("bound", "T", "800", "/usr/bin/dash", "false", "0", "0"), "killed before its exec (stopped_before_exec)"},
		"touched nothing":  {seen("exe", "T", "800", "/w/bin/blockmaster", "false", "0", "0"), "it touched nothing"},
		"port held":        {seen("exe", "T", "800", "/w/bin/blockmaster", "true", "3", "2"), "it held port 21003"},
		"port unreadable":  {seen("exe", "T", "800", "/w/bin/blockmaster", "unreadable", "3", "2"), "were unreadable: not credited"},
		"identity changed": {seen("identity_changed", "S", "800", "/w/bin/blockmaster", "false", "3", "2"), "its identity changed or became unreadable at a signal: nothing sent"},
		"not stopped":      {seen("exe", "S", "800", "/w/bin/blockmaster", "false", "3", "2"), "not stopped at the observation"},
		"another process":  {seen("exe", "T", "801", "/w/bin/blockmaster", "false", "3", "2"), "another process"},
		"no answer":        {eqAnswer{out: "why=SIGCONT failed\n"}, "the observation failed"},
	} {
		done := killStartComplete(t, killStartCase(t, true, "1", masterRules(c.ans)))
		misses, _ := done.Result["misses"].([]any)
		if done.Outcome != tr.OutcomeUnknown || done.Result["not_exercised"] != true || len(misses) != 1 || !strings.Contains(misses[0].(string), c.want) ||
			!strings.Contains(done.Result["detail"].(string), "NOT EXERCISED") || len(done.Result["attempts"].([]any)) != 1 {
			t.Errorf("%s: %+v", name, done)
		}
	}
	// Review P1 (6102030002): continued is true only on continued=1, false
	// only on continued=0 from a complete run (a path that exits before the
	// SIGCONT), and otherwise unknown (null): a missing or failed catch
	// output may hide a SIGCONT, and C5 counts such a launch as able to
	// renew (start_without_effect).
	for name, c := range map[string]struct {
		ans  eqAnswer
		want any
	}{
		"missing output":             {eqAnswer{}, nil},
		"failed run":                 {eqAnswer{out: "continued=0\n", code: 1}, nil},
		"SIGCONT failed":             {eqAnswer{out: "why=SIGCONT failed\n"}, nil},
		"exits before the SIGCONT":   {eqAnswer{out: "continued=0\nwhy=the identity changed or is unreadable before the SIGCONT: nothing sent\n"}, false},
		"let go, output then failed": {eqAnswer{out: "continued=1\n", code: 1}, true},
	} {
		done := killStartComplete(t, killStartCase(t, true, "1", masterRules(c.ans)))
		att, _ := done.Result["attempts"].([]any)
		a, _ := att[0].(map[string]any)
		if got, ok := a["continued"]; len(att) != 1 || !ok || got != c.want {
			t.Errorf("%s: continued %v (present %v), want %v: %+v", name, got, ok, c.want, att)
		}
	}
	// A miss, then a hit.
	two := []eqRule{
		{"kill -CONT", []eqAnswer{seen("exe", "T", "800", "/w/bin/blockmaster", "false", "0", "0"), seen("exe", "T", "900", "/w/bin/blockmaster", "false", "1", "0")}},
		{"state_at_start", []eqAnswer{{out: "T 800\n"}, {out: "T 900\n"}}},
		{"ss -Hltn", []eqAnswer{{}}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}, {out: "89\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}, {out: "absent\n"}}},
		{"/proc/89", []eqAnswer{{out: "start 900\n"}, {out: "absent\n"}}},
	}
	c = killStartComplete(t, killStartCase(t, true, "5", two))
	if c.Outcome != tr.OutcomeOK || c.Result["pid"] != "89" || c.Result["attempt"] != float64(2) || !strings.Contains(c.Result["misses"].([]any)[0].(string), "touched nothing") {
		t.Fatalf("miss then hit: %+v", c)
	}
	// Red: not stopped by the runner; a port held before the start.
	if c := killStartComplete(t, killStartCase(t, false, "5", masterRules(hit))); c.Outcome != tr.OutcomeRefused {
		t.Fatalf("not stopped: %+v", c)
	}
	heldBefore := []eqRule{{"ss -Hltn", []eqAnswer{{out: "LISTEN 0 4096 127.0.0.1:21003 0.0.0.0:*\n"}}}}
	if c := killStartComplete(t, killStartCase(t, true, "5", heldBefore)); c.Outcome != tr.OutcomeRefused || !strings.Contains(c.Result["detail"].(string), "held before the start") {
		t.Fatalf("held before: %+v", c)
	}
}

// K3: the new holder (v1's, the runner stopped it: pid 4242 with its
// command line) caught by its status: it answers FrontendPrimaryReady false
// (still starting) while its NVMe/TCP port is not held; stopped there,
// observed again unchanged, then SIGKILLed: ok, and the volume's state
// names the killed new pid with its command line, so v3_op_restart_holder
// starts it again. Red controls: ready before the stop, the port held
// first, are misses (the cell not exercised).
func TestKillStartingAHolderByItsStatus(t *testing.T) {
	argv := append(append([]string{}, holderArgv...), "--durable-root", "/w/vol/a-v1")
	run := func(c eqAnswer) (eqRun, string) {
		vols := faultVols(true)
		b, _ := json.Marshal(argv)
		vols[0].Extra["argv"] = string(b)
		nvme := portOf(vols[0].Hosts[vols[0].Cur].NVMe)
		rules := []eqRule{
			{"kill -CONT", []eqAnswer{c}},
			{"state_at_start", []eqAnswer{{out: "T 600\n"}}},
			{"ss -Hltn", []eqAnswer{{}}},
			{"/own.sh spawn", []eqAnswer{{out: "5151\n"}}},
			{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
			{"/proc/5151", []eqAnswer{{out: "start 600\n"}, {out: "absent\n"}}},
		}
		cs := eqCase{name: "k3", params: map[string]string{"process": "blockvolume:0", "attempts": "1"}, vars: faultVars(t, map[string]string{"own_script": "/own.sh", "owner": "tok"}), vols: vols, rules: rules}
		return runEq(t, v3OpKillStarting, cs, false), nvme
	}
	ans := func(trigger, held string) eqAnswer {
		return eqAnswer{out: "continued=1\ntrigger=" + trigger + "\nbinary=/w/bin/blockvolume\nstate=T\nstart=600\nexe=/w/bin/blockvolume\nport_held=" + held + "\nstore_fds=4\nstore_changed=0\n"}
	}
	r, nvme := run(ans("status", "false"))
	done := killStartComplete(t, r)
	if done.Outcome != tr.OutcomeOK || done.Result["pid"] != "5151" || done.Result["port"] != nvme || nvme == "" || done.Result["mode"] != "status" || done.Result["trigger"] != "status" {
		t.Fatalf("holder hit: %+v (nvme port %q)", done, nvme)
	}
	var spawned, catch string
	for _, call := range r.calls {
		if strings.Contains(call, "/own.sh spawn") {
			spawned = call
		}
		if strings.Contains(call, "kill -CONT") {
			catch = call
		}
	}
	if !strings.Contains(spawned, "blockvolume-v1-killstart1 -- sh -c ") || !strings.Contains(spawned, "--volume-id v1") {
		t.Errorf("the holder was not launched with its recorded command line: %q", spawned)
	}
	for _, want := range []string{"mode=status", "/w/vol/a-v1", "/status?volume=v1", "FrontendPrimaryReady", "ss -Hltnp", `*"pid=$pid,"*) echo ours`, "sport=" + portOf(faultVols(true)[0].Hosts[faultVols(true)[0].Cur].Status)} {
		if !strings.Contains(catch, want) {
			t.Errorf("the holder's catch lacks %q: %q", want, catch)
		}
	}
	v, err := loadVolume(&tr.ActionContext{Vars: r.vars}, "v1")
	if err != nil || v.PID != "5151" || v.Extra["killed_pid"] != "5151" || v.Extra["argv"] == "" {
		t.Errorf("v1 after the kill: %+v %v", v, err)
	}
	for _, c := range [][3]string{{"ready_first", "false", "its status did not show it starting"}, {"port_held_first", "true", "it held port"},
		{"status", "unreadable", "were unreadable: not credited"}, {"port_unreadable", "unreadable", "were unreadable: not credited"},
		{"status_foreign", "false", "a process other than the launched one answers on its status port"}, {"status_owner_unreadable", "false", "its status did not show it starting"}} {
		r, _ := run(ans(c[0], c[1]))
		done := killStartComplete(t, r)
		misses, _ := done.Result["misses"].([]any)
		if done.Outcome != tr.OutcomeUnknown || done.Result["not_exercised"] != true || len(misses) != 1 || !strings.Contains(misses[0].(string), c[2]) {
			t.Errorf("%s: %+v", c[0], done)
		}
	}
}

// The catch script parses under POSIX sh (dash), as node.Run may run it.
func TestKillStartingCatchParsesUnderSh(t *testing.T) {
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("no dash")
	}
	for _, mode := range []string{"exe", "status"} {
		cmd := killStartCatchCmd("88", "800", "/w/bin/x", "21003", "/w/store", "/w/log/x.mark", mode, "http://127.0.0.1:1/status?volume=v1", "1", "/w/log/catch-stops", 30)
		if out, err := exec.Command(dash, "-n", "-c", cmd).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", mode, err, out)
		}
	}
}

// Review P1 (6102030002), end to end from the action to C5: a kill while
// the master starts whose catch output is missing records continued
// unknown; inside a master outage (kill, that kill while starting, ok
// restart) it interrupts the outage, and C5 judges the lease that expired
// across it UNKNOWN "outage interrupted". Green control: the same history
// without the kill while starting, the expiry is explained (no baseline
// change).
func TestKillStartingUnknownCatchInterruptsC5(t *testing.T) {
	py := pythonFor(t)
	r := killStartCase(t, true, "1", masterRules(eqAnswer{}))
	var ksInv, ksComp tr.HistoryRecord
	for _, rec := range r.records {
		if rec.Verb == "kill" && rec.Kind == tr.HistoryInvoke {
			ksInv = rec
		}
		if rec.Verb == "kill" && rec.Kind == tr.HistoryComplete {
			ksComp = rec
		}
	}
	att, _ := ksComp.Result["attempts"].([]any)
	if a, _ := att[0].(map[string]any); len(att) != 1 || a["continued"] != nil {
		t.Fatalf("the action recorded %v", att)
	}
	const S = int64(1e9)
	off := int64(1795935819888250051) // wall - mono, as the K1 run
	text := func(state string, expiry, validity int64) []any {
		return []any{"volume: v1 (query snapshot, not authority to serve)", "replica: r1", "epoch: 1", "lease state: " + state,
			"holder: r1@1 (logical replica)", fmt.Sprintf("lease expiry_ns: %d; host validity_ns at query: %d", expiry, validity),
			"recorded ACK: none", "host: unknown (not recorded by the master); issued moves and bindings below are separate facts"}
	}
	obs := func(vol string, at int64, ws []any) tr.HistoryRecord {
		return tr.HistoryRecord{Kind: "observe", Client: "c1", Verb: "observe", Volume: vol, FromNs: at, FromWallNs: at + off, MonoNs: at + S/2,
			Result: map[string]any{"head": map[string]any{"gen": 1, "epoch": 1, "holder": "a/r1", "state": ""}, "files": []any{"HEAD", "VOLUME"},
				"dirs": []any{vol + "-0123abcd"}, "snapshots": []any{}, "workspace": map[string]any{"exit": 0, "text": ws}}}
	}
	op := func(kind, verb, vol string, at int64, args map[string]any, outcome string, res map[string]any) tr.HistoryRecord {
		return tr.HistoryRecord{Kind: kind, Client: "c1", Op: "X.Y", Verb: verb, Volume: vol, Args: args, MonoNs: at, Outcome: outcome, Result: res}
	}
	build := func(withStart bool) string {
		v0 := text("granted", 1795935999000000000, 18*S)
		recs := []tr.HistoryRecord{
			obs("v0", 1*S, v0),
			op("invoke", "release", "v0", 2*S, map[string]any{"expect": "refused"}, "", nil),
			op("complete", "release", "v0", 3*S, nil, "refused", map[string]any{}),
			obs("v0", 4*S, v0),
			obs("v1", 5*S, text("granted", 1795935897549891921, 18151319461)),
			op("invoke", "kill", "", 7*S, map[string]any{"process": "blockmaster", "signal": "TERM"}, "", nil),
			op("complete", "kill", "", 8*S, nil, "ok", map[string]any{}),
		}
		if withStart {
			inv, comp := ksInv, ksComp
			inv.MonoNs, comp.MonoNs = 9*S, 10*S
			recs = append(recs, inv, comp)
		}
		rc := 8*S + 37889*S/1000 // a 37.889 s outage
		recs = append(recs,
			op("invoke", "restart", "", 11*S, map[string]any{"process": "blockmaster"}, "", nil),
			op("complete", "restart", "", rc, nil, "ok", map[string]any{"started_wall_ns": rc + off - S}),
			// The later observation: the last renewal 16 s before the
			// restart's completion less the serving bound (20 s).
			obs("v1", rc+S, text("expired", rc+off-20*S-16*S+30*S, 0)),
			tr.HistoryRecord{Kind: "end", MonoNs: rc + 2*S})
		var b strings.Builder
		for i := range recs {
			recs[i].Seq = uint64(i + 1)
			if recs[i].Kind == "complete" {
				recs[i].Of = uint64(i)
			}
			line, _ := json.Marshal(recs[i])
			b.Write(line)
			b.WriteByte('\n')
		}
		p := filepath.Join(t.TempDir(), "history.jsonl")
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c5 := func(history string) (string, []any) {
		out := filepath.Join(filepath.Dir(history), "checks.json")
		end, err := checkerEnd(t)
		if err != nil {
			t.Fatal(err)
		}
		b, err := runBounded(end, py, "-I", filepath.Join("..", "..", "checkers", "history_check.py"), history, "--json", out,
			"--product", "product", "--checkers", "C5")
		if _, ok := err.(*exec.ExitError); err != nil && !ok {
			t.Fatalf("checker: %v\n%s", err, b)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("no checks.json: %v\n%s", err, b)
		}
		var all map[string]struct {
			Verdict  string `json:"verdict"`
			Findings []any  `json:"findings"`
		}
		if err := json.Unmarshal(raw, &all); err != nil {
			t.Fatal(err)
		}
		return all["C5"].Verdict, all["C5"].Findings
	}
	if v, f := c5(build(false)); v != "PASS" {
		t.Fatalf("green: the clean outage does not explain the expiry: %s %v", v, f)
	}
	v, f := c5(build(true))
	if v != "UNKNOWN" || len(f) == 0 || !strings.Contains(fmt.Sprint(f[0]), "outage interrupted: master start seq 8") {
		t.Fatalf("an unknown catch inside the outage: %s %v", v, f)
	}
}
