package v3block

import (
	"encoding/json"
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
		{"ss -Hltn", []eqAnswer{{}, {}}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}, {out: "start 800\n"}, {out: "absent\n"}}},
	}
	r := killStartCase(t, true, "5", hit)
	c := killStartComplete(t, r)
	if c.Outcome != tr.OutcomeOK || c.Result["pid"] != "88" || c.Result["port"] != "21003" || c.Result["port_held"] != false || c.Result["attempt"] != float64(1) {
		t.Fatalf("hit: %+v", c)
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
		{"ss -Hltn", []eqAnswer{{}, held}},
		{"/own.sh spawn", []eqAnswer{{out: "88\n"}}},
		{"kill -KILL", []eqAnswer{{out: "sent YQ==\n"}}},
		{"/proc/88", []eqAnswer{{out: "start 800\n"}, {out: "start 800\n"}, {out: "absent\n"}}},
	}
	if c := killStartComplete(t, killStartCase(t, true, "1", allMiss)); c.Outcome != tr.OutcomeUnknown || !strings.Contains(c.Result["detail"].(string), "no attempt of 1 caught") {
		t.Fatalf("all miss: %+v", c)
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
