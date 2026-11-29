package v3block

import (
	"encoding/json"
	"os/exec"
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
	if a, _ := att[0].(map[string]any); len(att) != 1 || a["continued"] != true || a["port_held"] != "false" || a["killed"] != true || a["pid"] != "88" {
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
	for _, want := range []string{"want=800", "same || {", "mode=exe", "/w/master/authority", "killstart1.mark", `readlink "/proc/$pid/exe"`, `kill -STOP "$pid"`} {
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
		cmd := killStartCatchCmd("88", "800", "/w/bin/x", "21003", "/w/store", "/w/log/x.mark", mode, "http://127.0.0.1:1/status?volume=v1", "1", 30)
		if out, err := exec.Command(dash, "-n", "-c", cmd).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", mode, err, out)
		}
	}
}
