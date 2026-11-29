package v3block

import (
	"context"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

const hostReturnLog = "blockvolume: serving\nblockvolume: exiting status=75 reason=fenced\nblockvolume: refused: superseded\nblockvolume: exiting status=78 reason=moved\n"

func TestLastExitingLine(t *testing.T) {
	if n, r, ok := lastExitingLine(hostReturnLog); !ok || n != 78 || r != "moved" {
		t.Fatalf("%d %q %v", n, r, ok)
	}
	if n, r, ok := lastExitingLine("blockvolume: exiting status=78 reason=moved cure=\"x\""); !ok || n != 78 || r != "moved" {
		t.Fatalf("with cure: %d %q %v", n, r, ok)
	}
	if _, _, ok := lastExitingLine("blockvolume: serving\n"); ok {
		t.Fatal("no exiting line read as one")
	}
}

// movedVolume is v1 after v3_op_force_move moved it from host 0 (in its
// namespace) to host 1, with host 0's holder kept for its exit record.
func movedVolume() *opVolume {
	return &opVolume{Name: "v1", Epoch: 4, Cur: 1, Hosts: []vsHost{
		{Server: "a-v1", Data: "10.88.1.2:21010", Ctrl: "10.88.1.2:21011", Status: "127.0.0.1:21012", NVMe: "10.88.1.2:21013", Netns: "cut-t8a"},
		{Server: "b-v1", Data: "127.0.0.1:21014", Ctrl: "127.0.0.1:21015", Status: "127.0.0.1:21016", NVMe: "127.0.0.1:21017"}},
		Extra: map[string]string{"moved_from_pid": "4242", "moved_from_start": "999", "moved_from_host": "0",
			"moved_from_argv": `["/bin/blockvolume","--server-id","a-v1"]`, "moved_from_exit_file": "/r/a-v1.1.log.exit"}}
}

func hostReturnRecords(t *testing.T, node *fakeNode, params map[string]string, v *opVolume) (map[string]string, error, []tr.HistoryRecord) {
	t.Helper()
	actx, p := deadlineCtx(t, node)
	actx.Vars[cutSpecVar] = "v1"
	actx.Vars["own_script"], actx.Vars["owner"] = "/w/m0-own.sh", "tok"
	saveVolume(actx, v)
	out, err := v3OpHostReturn(context.Background(), actx, tr.Action{Params: params})
	_ = actx.History.Close()
	var obs []tr.HistoryRecord
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryObserve && r.Verb == "holder_exit" {
			obs = append(obs, r)
		}
	}
	return out, err, obs
}

// The no-kill draw: host 0's holder still runs after the move; the action
// waits for it, starts nothing, and records FM's exit observation.
func TestHostReturnWatchesTheWaitingHolder(t *testing.T) {
	node := (&fakeNode{}).
		on("/proc/4242/stat", ok("start 999"), ok("start 999"), ok("absent")).
		on("readlink /proc/4242/fd/1", ok("/w/root/a-v1.77.log\n")).
		on("else echo none", ok("78 1700000000000000000\n1700000001000000000\n")).
		on("/w/root/a-v1.77.log", ok(hostReturnLog))
	out, err, obs := hostReturnRecords(t, node, map[string]string{"volume": "v1"}, movedVolume())
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if node.issued("setsid") || node.issued(" spawn ") {
		t.Fatal("a running holder was relaunched")
	}
	if len(obs) != 1 {
		t.Fatalf("observes %+v", obs)
	}
	r := obs[0].Result
	if obs[0].Volume != "v1" || r["volume"] != "v1" || r["host"] != "host0" || r["pid"] != "4242" || r["start"] != "999" || r["launched"] != false || r["exit_status"] != float64(78) || r["reason"] != "moved" || r["detail"] != nil {
		t.Fatalf("record %+v", r)
	}
}

// The kill draw: host 0's holder is gone; it is started again with its
// recorded command line through the run's ledger first (m0-own.sh spawn,
// never a bare wrapper launch), and that process's exit (spawn's exit file)
// and log are the ones recorded.
func TestHostReturnRelaunchesAKilledHolder(t *testing.T) {
	node := (&fakeNode{}).
		on("/proc/4242/stat", ok("absent")).
		on(" spawn ", ok("5151\n")).
		on("awk -v p=5151", ok("777\n")).
		on("/proc/5151/stat", ok("start 777"), ok("start 777"), ok("absent")).
		on("else echo none", ok("78 1700000000000000000\n1700000001000000000\n")).
		on("tail -n 200", ok(hostReturnLog))
	out, err, obs := hostReturnRecords(t, node, map[string]string{"volume": "v1"}, movedVolume())
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if !node.issued("bash /w/m0-own.sh spawn /w tok blockvolume-a-v1 --log /w/root/a-v1.") || !node.issued("-- /bin/blockvolume --server-id a-v1") || node.issued("setsid") {
		t.Fatalf("not relaunched through the ledger with the recorded command line: %v", node.calls)
	}
	if !node.issued("/w/log/blockvolume-a-v1.5151.exit") {
		t.Fatalf("did not read spawn's exit file: %v", node.calls)
	}
	r := obs[0].Result
	if len(obs) != 1 || r["pid"] != "5151" || r["start"] != "777" || r["launched"] != true || r["exit_status"] != float64(78) || r["reason"] != "moved" {
		t.Fatalf("record %+v", obs)
	}
	for _, c := range node.calls {
		if strings.Contains(c, "/r/a-v1.1.log") {
			t.Fatalf("read the killed holder's old files, not the relaunch's: %s", c)
		}
	}
}

// Host 0's holder state unreadable: nothing is started and nothing recorded.
func TestHostReturnUnreadableStartsNothing(t *testing.T) {
	node := (&fakeNode{}).on("/proc/4242/stat", fakeAnswer{code: 3}).on(" spawn ", ok("5151\n"))
	_, err, obs := hostReturnRecords(t, node, map[string]string{"volume": "v1"}, movedVolume())
	if err == nil || !strings.Contains(err.Error(), "no relaunch") || node.issued(" spawn ") || node.issued("setsid") || len(obs) != 0 {
		t.Fatalf("%v %v %v", err, node.calls, obs)
	}
}

// The relaunch's custody: a launch answer that fails or is lost starts no
// other process (the launcher owned or reaped its child: nothing bare is
// tried); a ledger tuple or identity that cannot be read is recorded
// unknown, named as ledger-owned; without the run's ledger nothing is
// started. The identity is the ledger's recorded tuple, never a fresh read:
// a child that exited before it was read (gone, or spawn's own "not running
// as launched" answer naming the tuple) has its exit file and log read at
// once, and a pid whose start changed after publication (a replacement) is
// never adopted or signalled.
func TestHostReturnRelaunchCustody(t *testing.T) {
	exit78 := ok("78 1700000000000000000\n1700000001000000000\n")
	for _, c := range []struct {
		name   string
		spawn  fakeAnswer
		tuple  fakeAnswer
		proc   []fakeAnswer
		ledger bool
		err    string
		value  string
		detail string
	}{
		{"launch refused", fakeAnswer{errOut: "ledger append failed", code: 1}, ok("777\n"), nil, true, "ledger append failed", "", ""},
		{"launch answer without a pid", ok(""), ok("777\n"), nil, true, "none is left unowned", "", ""},
		{"ledger tuple unreadable", ok("5151\n"), fakeAnswer{code: 2}, []fakeAnswer{ok("start 777")}, true, "", tr.OutcomeUnknown, "recorded identity"},
		{"identity unreadable", ok("5151\n"), ok("777\n"), []fakeAnswer{{code: 3}}, true, "", tr.OutcomeUnknown, "the teardown stops it"},
		{"no ledger", ok("5151\n"), ok("777\n"), nil, false, "no run ledger", "", ""},
		{"exited at once", ok("5151\n"), ok("777\n"), []fakeAnswer{ok("absent")}, true, "", tr.OutcomeOK, ""},
		{"spawn: not running as launched", fakeAnswer{errOut: "m0-own: blockvolume-a-v1 (pid 5151, start 777) is not running as launched: it exited at once (see /w/root/a-v1.1.log)", code: 1},
			ok("777\n"), []fakeAnswer{ok("absent")}, true, "", tr.OutcomeOK, ""},
		{"replaced after publication", ok("5151\n"), ok("777\n"), []fakeAnswer{ok("start 888")}, true, "", tr.OutcomeOK, ""},
	} {
		node := (&fakeNode{}).on("/proc/4242/stat", ok("absent")).on(" spawn ", c.spawn).on("awk -v p=5151", c.tuple).
			on("else echo none", exit78).on("tail -n 200", ok(hostReturnLog))
		if c.proc != nil {
			node.on("/proc/5151/stat", c.proc...)
		}
		actx, p := deadlineCtx(t, node)
		actx.Vars[cutSpecVar] = "v1"
		if c.ledger {
			actx.Vars["own_script"], actx.Vars["owner"] = "/w/m0-own.sh", "tok"
		}
		saveVolume(actx, movedVolume())
		out, err := v3OpHostReturn(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "wait_seconds": "1"}})
		_ = actx.History.Close()
		var obs []tr.HistoryRecord
		for _, r := range historyRecords(t, p) {
			if r.Kind == tr.HistoryObserve && r.Verb == "holder_exit" {
				obs = append(obs, r)
			}
		}
		if node.issued("setsid") {
			t.Errorf("%s: a bare wrapper launch was issued: %v", c.name, node.calls)
		}
		if node.issued("KILL") || node.issued("TERM") || node.issued("readlink /proc/5151") || node.issued("5151/status") {
			t.Errorf("%s: acted on the relaunched pid beyond reading its exit: %v", c.name, node.calls)
		}
		n := 0
		for _, call := range node.calls {
			if strings.Contains(call, " spawn ") {
				n++
			}
		}
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) || len(obs) != 0 || n > 1 || (!c.ledger && n != 0) {
				t.Errorf("%s: %v %v, %d launches, %v", c.name, out, err, n, obs)
			}
			continue
		}
		if err != nil || out["value"] != c.value || len(obs) != 1 || n != 1 {
			t.Errorf("%s: %v %v, %d launches, %+v", c.name, out, err, n, obs)
			continue
		}
		r := obs[0].Result
		if d, _ := r["detail"].(string); c.detail != "" && !strings.Contains(d, c.detail) {
			t.Errorf("%s: detail %q", c.name, d)
		}
		if c.value == tr.OutcomeOK && (r["exit_status"] != float64(78) || r["reason"] != "moved" || r["pid"] != "5151" || r["start"] != "777") {
			t.Errorf("%s: record %+v", c.name, r)
		}
	}
}

// Still running at the bound: recorded without an exit, outcome unknown,
// with still_running and its /status there (what FM names); a holder whose
// state cannot be read is state_unreadable, with no status.
func TestHostReturnStillRunningIsNoExit(t *testing.T) {
	node := (&fakeNode{}).on("/proc/4242/stat", ok("start 999")).
		on("127.0.0.1:21012/status?volume=v1", ok(`{"VolumeID":"v1","Epoch":3,"Healthy":true,"AuthorityRole":"primary","FrontendPrimaryReady":false,"NotReadyReason":"lease_not_held","MasterWait":{"Reason":"unreachable","SinceMs":17}}`))
	out, err, obs := hostReturnRecords(t, node, map[string]string{"volume": "v1", "wait_seconds": "1"}, movedVolume())
	if err != nil || out["value"] != tr.OutcomeUnknown || len(obs) != 1 {
		t.Fatalf("%v %v %+v", out, err, obs)
	}
	r := obs[0].Result
	st, _ := r["status"].(map[string]any)
	mw, _ := st["master_wait"].(map[string]any)
	if _, has := r["exit_status"]; has || r["still_running"] != true || !strings.Contains(r["detail"].(string), "still running") ||
		st["read"] != true || st["serving"] != false || st["not_ready_reason"] != "lease_not_held" || mw["reason"] != "unreachable" || mw["since_ms"] != float64(17) {
		t.Fatalf("record %+v", r)
	}
	node = (&fakeNode{}).on("/proc/4242/stat", ok("start 999"), fakeAnswer{code: 3})
	_, _, obs = hostReturnRecords(t, node, map[string]string{"volume": "v1", "wait_seconds": "1"}, movedVolume())
	if len(obs) != 1 || obs[0].Result["state_unreadable"] != true || obs[0].Result["status"] != nil || obs[0].Result["still_running"] != nil {
		t.Fatalf("unreadable: %+v", obs)
	}
}

// A volume the force move did not move is refused with no command.
func TestHostReturnRefusesAnUnmovedVolume(t *testing.T) {
	node := &fakeNode{}
	v := movedVolume()
	delete(v.Extra, "moved_from_host")
	if _, err, _ := hostReturnRecords(t, node, map[string]string{"volume": "v1"}, v); err == nil || len(node.calls) != 0 {
		t.Fatalf("%v %v", err, node.calls)
	}
}
