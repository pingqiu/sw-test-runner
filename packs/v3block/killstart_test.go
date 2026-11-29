package v3block

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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

// K1: the blockmaster started again and SIGKILLed while its listen port is
// not yet held (so it cannot have answered): ok, with the pid, the port and
// the attempt; afterwards it is the runner's killed one (a restart starts
// it). A start that already holds the port is a miss, killed and started
// again. Red controls: every attempt a miss is unknown (the cell not
// exercised); a process the runner did not stop is refused, nothing
// started; a port held before the start is refused.
func TestKillStartingCatchesAStartBeforeItsPort(t *testing.T) {
	held := eqAnswer{out: "LISTEN 0 4096 127.0.0.1:21003 0.0.0.0:*\n"}
	hit := []eqRule{
		{"state_at_start", []eqAnswer{{out: "T 800\n"}}},
		{"ss -Hltn", []eqAnswer{{}, {}}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}, {out: "start 800\n"}, {out: "absent\n"}}},
	}
	r := killStartCase(t, true, "5", hit)
	c := killStartComplete(t, r)
	if c.Outcome != tr.OutcomeOK || c.Result["pid"] != "88" || c.Result["port"] != "21003" || c.Result["port_held"] != false || c.Result["stopped_before_exec"] != true || c.Result["attempt"] != float64(1) {
		t.Fatalf("hit: %+v", c)
	}
	// Launched as a shell that stops itself before it execs the recorded
	// command line, under the spawn's ownership.
	var spawn string
	for _, call := range r.calls {
		if strings.Contains(call, "/own.sh spawn") {
			spawn = call
		}
	}
	if !strings.Contains(spawn, `blockmaster-killstart1 -- sh -c 'kill -STOP $$; exec "$@"' blockmaster-killstart1 `) || !strings.Contains(spawn, masterArgv[0]) {
		t.Errorf("the launch does not stop itself before its exec: %q", spawn)
	}
	var inv tr.HistoryRecord
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryInvoke {
			inv = rec
		}
	}
	if inv.Op != "Env.Kill" || inv.Args["signal"] != "KILL" || inv.Args["during"] != "start" || inv.Args["process"] != "blockmaster" {
		t.Errorf("invoke %+v", inv)
	}
	var after faultProc
	if err := json.Unmarshal([]byte(r.vars[masterVar]), &after); err != nil || after.PID != "88" || after.KilledPID != "88" || len(after.Argv) == 0 {
		t.Errorf("the master state after the kill: %+v %v", after, err)
	}
	// A miss, then a hit.
	missThenHit := []eqRule{
		{"state_at_start", []eqAnswer{{out: "T 800\n"}, {out: "T 900\n"}}},
		{"ss -Hltn", []eqAnswer{{}, held, {}, {}}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}, {out: "89\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}, {out: "start 800\n"}, {out: "absent\n"}}},
		{"/proc/89", []eqAnswer{{out: "start 900\n"}, {out: "start 900\n"}, {out: "absent\n"}}},
	}
	c = killStartComplete(t, killStartCase(t, true, "5", missThenHit))
	if c.Outcome != tr.OutcomeOK || c.Result["pid"] != "89" || c.Result["attempt"] != float64(2) || !strings.Contains(c.Result["misses"].([]any)[0].(string), "already held port 21003") {
		t.Fatalf("miss then hit: %+v", c)
	}
	// Red: every attempt a miss.
	allMiss := []eqRule{
		{"state_at_start", []eqAnswer{{out: "T 800\n"}}},
		{"ss -Hltn", []eqAnswer{{}, held}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}, {out: "start 800\n"}, {out: "absent\n"}}},
	}
	if c := killStartComplete(t, killStartCase(t, true, "1", allMiss)); c.Outcome != tr.OutcomeUnknown || !strings.Contains(c.Result["detail"].(string), "no attempt of 1 caught") || c.Result["not_exercised"] != true {
		t.Fatalf("all miss: %+v", c)
	}
	// Red: a launch never seen stopped (state S: it went on to run the
	// binary) is a miss, never a hit, whatever the port shows.
	defer func(b time.Duration) { killStartStopBound = b }(killStartStopBound)
	killStartStopBound = 0
	running := append([]eqRule{{"state_at_start", []eqAnswer{{out: "S 800\n"}}}}, hit[1:]...)
	if c := killStartComplete(t, killStartCase(t, true, "1", running)); c.Outcome != tr.OutcomeUnknown || c.Result["not_exercised"] != true || !strings.Contains(c.Result["misses"].([]any)[0].(string), "not seen stopped before its exec") {
		t.Fatalf("not stopped: %+v", c)
	}
	// Red: the pid now another process (another start time) is a miss.
	other := append([]eqRule{{"state_at_start", []eqAnswer{{out: "T 801\n"}}}}, hit[1:]...)
	if c := killStartComplete(t, killStartCase(t, true, "1", other)); c.Outcome != tr.OutcomeUnknown || !strings.Contains(c.Result["misses"].([]any)[0].(string), "another process") {
		t.Fatalf("another process: %+v", c)
	}
	// Red: not stopped by the runner; a port held before the start.
	if c := killStartComplete(t, killStartCase(t, false, "5", hit)); c.Outcome != tr.OutcomeRefused {
		t.Fatalf("not stopped: %+v", c)
	}
	heldBefore := []eqRule{{"ss -Hltn", []eqAnswer{held}}}
	if c := killStartComplete(t, killStartCase(t, true, "5", heldBefore)); c.Outcome != tr.OutcomeRefused || !strings.Contains(c.Result["detail"].(string), "held before the start") {
		t.Fatalf("held before: %+v", c)
	}
}

// K3: the new holder (v1's, the runner stopped it: pid 4242 with its
// command line) started again and SIGKILLed while its NVMe/TCP port is not
// yet held, before it serves: ok, and the volume's state names the killed
// new pid with its command line, so v3_op_restart_holder starts it again.
func TestKillStartingAHolderByItsNVMePort(t *testing.T) {
	vols := faultVols(true)
	nvme := portOf(vols[0].Hosts[vols[0].Cur].NVMe)
	rules := []eqRule{
		{"state_at_start", []eqAnswer{{out: "T 600\n"}}},
		{"ss -Hltn", []eqAnswer{{}, {}}},
		{"/own.sh spawn", []eqAnswer{{out: "5151\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/5151", []eqAnswer{{out: "start 600\n"}, {out: "start 600\n"}, {out: "absent\n"}}},
	}
	c := eqCase{name: "k3", params: map[string]string{"process": "blockvolume:0"}, vars: faultVars(t, map[string]string{"own_script": "/own.sh", "owner": "tok"}), vols: vols, rules: rules}
	r := runEq(t, v3OpKillStarting, c, false)
	done := killStartComplete(t, r)
	if done.Outcome != tr.OutcomeOK || done.Result["pid"] != "5151" || done.Result["port"] != nvme || nvme == "" {
		t.Fatalf("holder hit: %+v (nvme port %q)", done, nvme)
	}
	var spawned bool
	for _, call := range r.calls {
		if strings.Contains(call, "/own.sh spawn") {
			spawned = strings.Contains(call, "blockvolume-v1-killstart1 -- ") && strings.Contains(call, "--volume-id v1")
		}
	}
	if !spawned {
		t.Errorf("the holder was not started with its recorded command line and no port: %q", r.calls)
	}
	v, err := loadVolume(&tr.ActionContext{Vars: r.vars}, "v1")
	if err != nil || v.PID != "5151" || v.Extra["killed_pid"] != "5151" || v.Extra["argv"] == "" {
		t.Errorf("v1 after the kill: %+v %v", v, err)
	}
}
