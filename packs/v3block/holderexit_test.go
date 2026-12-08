package v3block

import (
	"context"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// startedVolume is v1 after a restart of its holder: pid 5001, its exit
// file the launcher's.
func startedVolume() *opVolume {
	return &opVolume{Name: "v1", Epoch: 2, Cur: 0, PID: "5001", PIDStart: "77", Hosts: []vsHost{
		{Server: "a-v1", Data: "127.0.0.1:21010", Ctrl: "127.0.0.1:21011", Status: "127.0.0.1:21012", NVMe: "127.0.0.1:21013"}},
		Extra: map[string]string{"exit_file": "/w/log/blockvolume-a-v1.5001.exit"}}
}

// holderExitRecords runs v3_op_holder_exit after a restart of v1 whose
// record names the launch's log (log "": none recorded).
func holderExitRecords(t *testing.T, node *fakeNode, params map[string]string, log string) (map[string]string, error, []tr.HistoryRecord) {
	t.Helper()
	actx, p := deadlineCtx(t, node)
	saveVolume(actx, startedVolume())
	seq, err := actx.History.Invoke(tr.HistoryRecord{Client: "c1", Op: "Env.Restart", Verb: "restart", Args: map[string]any{"process": "blockvolume:0", "volume": "v1"}})
	if err != nil {
		t.Fatal(err)
	}
	res := map[string]any{"pid": "5001", "pid_start": "77", "exit_status": 75}
	if log != "" {
		res["log"] = log
	}
	if err := actx.History.Complete(seq, tr.OutcomeUnknown, res); err != nil {
		t.Fatal(err)
	}
	out, err := v3OpHolderExit(context.Background(), actx, tr.Action{Params: params})
	_ = actx.History.Close()
	var obs []tr.HistoryRecord
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryObserve && r.Verb == "holder_exit" {
			obs = append(obs, r)
		}
	}
	return out, err, obs
}

// The holder exited: its wait status from the exit file and its reason from
// the final exiting line of the log the restart's record names.
func TestHolderExitRecordsTheCodeAndTheProductsReason(t *testing.T) {
	node := (&fakeNode{}).
		on("/proc/5001/stat", ok("absent")).
		on("else echo none", ok("75 1700000000000000000\n1700000001000000000\n")).
		on("a-v1.9.log", ok("blockvolume: serving\nblockvolume: exiting status=75 reason=startup_probe_timeout\n"))
	out, err, obs := holderExitRecords(t, node, map[string]string{"volume": "v1", "wait_seconds": "1"}, "/w/vol/a-v1.9.log")
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if len(obs) != 1 {
		t.Fatalf("observes %+v", obs)
	}
	r := obs[0].Result
	if obs[0].Volume != "v1" || r["pid"] != "5001" || r["start"] != "77" || r["exit_status"] != float64(75) || r["reason"] != "startup_probe_timeout" ||
		r["log"] != "/w/vol/a-v1.9.log" || r["detail"] != nil || r["still_running"] != nil {
		t.Fatalf("record %+v", r)
	}
	for _, c := range []string{"kill", "setsid", " spawn "} {
		if node.issued(c) {
			t.Errorf("%q issued: the observation starts, stops and signals nothing", c)
		}
	}
}

// A final line that disagrees with the exit file keeps the file's status
// and names the disagreement.
func TestHolderExitNamesAStatusTheLineDisagreesWith(t *testing.T) {
	node := (&fakeNode{}).
		on("/proc/5001/stat", ok("absent")).
		on("else echo none", ok("1 1700000000000000000\n1700000001000000000\n")).
		on("tail -n 200", ok("blockvolume: exiting status=75 reason=startup_probe_timeout\n"))
	_, err, obs := holderExitRecords(t, node, map[string]string{"volume": "v1", "wait_seconds": "1"}, "/w/vol/a-v1.9.log")
	if err != nil || len(obs) != 1 {
		t.Fatalf("%v %+v", err, obs)
	}
	if r := obs[0].Result; r["exit_status"] != float64(1) || r["detail"] != "the exit file says 1, the final log line 75" {
		t.Fatalf("record %+v", r)
	}
}

// No log recorded for the launch: the exit status alone, and why there is
// no reason; nothing is searched for by name.
func TestHolderExitWithNoRecordedLogHasNoReason(t *testing.T) {
	node := (&fakeNode{}).
		on("/proc/5001/stat", ok("absent")).
		on("else echo none", ok("75 1700000000000000000\n1700000001000000000\n"))
	_, err, obs := holderExitRecords(t, node, map[string]string{"volume": "v1", "wait_seconds": "1"}, "")
	if err != nil || len(obs) != 1 {
		t.Fatalf("%v %+v", err, obs)
	}
	r := obs[0].Result
	if r["exit_status"] != float64(75) || r["reason"] != nil || r["log_detail"] == nil {
		t.Fatalf("record %+v", r)
	}
	if node.issued("tail ") || node.issued("ls ") || node.issued("find ") {
		t.Fatal("a log was looked for without the history naming it")
	}
}

// A holder still running at the bound: recorded with still_running, no
// exit; no exit file written: no exit_status field.
func TestHolderExitStillRunningAndNoExitStatus(t *testing.T) {
	node := (&fakeNode{}).on("/proc/5001/stat", ok("start 77"))
	out, err, obs := holderExitRecords(t, node, map[string]string{"volume": "v1", "wait_seconds": "0"}, "/w/vol/a-v1.9.log")
	if err != nil || out["value"] != tr.OutcomeOK || len(obs) != 1 {
		t.Fatalf("%v %v %+v", out, err, obs)
	}
	if r := obs[0].Result; r["still_running"] != true || r["exit_status"] != nil {
		t.Fatalf("record %+v", r)
	}
	node = (&fakeNode{}).
		on("/proc/5001/stat", ok("absent")).
		on("else echo none", ok("none\n1700000001000000000\n")).
		on("tail -n 200", ok(""))
	out, err, obs = holderExitRecords(t, node, map[string]string{"volume": "v1", "wait_seconds": "0"}, "/w/vol/a-v1.9.log")
	if err != nil || out["value"] != tr.OutcomeUnknown || len(obs) != 1 {
		t.Fatalf("%v %v %+v", out, err, obs)
	}
	if r := obs[0].Result; r["exit_status"] != nil || r["detail"] != "no exit status written" {
		t.Fatalf("record %+v", r)
	}
	if _, err := v3OpHolderExit(context.Background(), &tr.ActionContext{History: nil}, tr.Action{}); err == nil {
		t.Fatal("no history: not refused")
	}
}
