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
		on("else echo none", ok("78 1700000000000000000\n1700000001000000000\n")).
		on("/r/a-v1.1.log", ok(hostReturnLog))
	out, err, obs := hostReturnRecords(t, node, map[string]string{"volume": "v1"}, movedVolume())
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if node.issued("setsid") {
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
// recorded command line through the wrapper, and that process's exit is
// the one recorded.
func TestHostReturnRelaunchesAKilledHolder(t *testing.T) {
	node := (&fakeNode{}).
		on("/proc/4242/stat", ok("absent")).
		on("setsid", ok("5151\n")).
		on("/proc/5151/stat", ok("start 777"), ok("start 777"), ok("absent")).
		on("else echo none", ok("78 1700000000000000000\n1700000001000000000\n")).
		on("tail -n 200", ok(hostReturnLog))
	out, err, obs := hostReturnRecords(t, node, map[string]string{"volume": "v1"}, movedVolume())
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if !node.issued("'/bin/blockvolume' '--server-id' 'a-v1'") && !node.issued("/bin/blockvolume --server-id a-v1") {
		t.Fatalf("not relaunched with the recorded command line: %v", node.calls)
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
	node := (&fakeNode{}).on("/proc/4242/stat", fakeAnswer{code: 3}).on("setsid", ok("5151\n"))
	_, err, obs := hostReturnRecords(t, node, map[string]string{"volume": "v1"}, movedVolume())
	if err == nil || !strings.Contains(err.Error(), "no relaunch") || node.issued("setsid") || len(obs) != 0 {
		t.Fatalf("%v %v %v", err, node.calls, obs)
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
