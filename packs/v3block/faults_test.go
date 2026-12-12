package v3block

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// Unit tests of the process faults against a fake node. Each action has a red
// control: a product (or process) behaviour that a wrong action would report
// as ok, and that the action must not.

var holderArgv = []string{"/w/bin/blockvolume", "--master", "127.0.0.1:21003", "--volume-id", "v1", "--status-addr", "127.0.0.1:21012"}
var masterArgv = []string{"/w/bin/blockmaster", "--listen", "127.0.0.1:21003", "--authority-store", "/w/master/authority"}

func cmdline(argv []string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(argv, "\x00") + "\x00"))
}

func statusAt(epoch uint64, healthy bool) string {
	return fmt.Sprintf(`{"VolumeID":"v1","Epoch":%d,"Healthy":%v,"AuthorityRole":"primary","FrontendPrimaryReady":true}`, epoch, healthy)
}

const masterLedger = "11 50 weed-master\n77 700 blockmaster\n4242 100 blockvolume-a-v1\n"

// faultSetup: one volume v1 (blockvolume:0) whose holder runs as pid 4242
// (start 100) at epoch 3, and a run configuration with a ledger at /w/owned.
func faultSetup(t *testing.T) (*tr.ActionContext, string, opEnv) {
	t.Helper()
	actx, p := genRunCtx(t)
	v, _, e := testVolume()
	v.PID, v.PIDStart, v.Epoch = "4242", "100", 3
	v.Extra = map[string]string{"intent": intentHeld}
	saveVolume(actx, v)
	actx.Vars[specOrderVar] = "v1"
	e.master, e.work, e.ownScript, e.owner, e.client = "127.0.0.1:21003", "/w", "/own.sh", "tok", "c1"
	pol, err := parseUnit(testUnit)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pol)
	actx.Vars[unitPolicyVar] = string(b)
	return actx, p, e
}

// testUnit has the [Service] lines of the product's shipped holder unit that
// the runner reads (a fixture: at run time the policy is read from the
// product tree, never from here).
const testUnit = "[Unit]\nStartLimitBurst=10\n\n[Service]\nType=simple\nExecStart=/usr/local/bin/blockvolume \\\n  --master=${SWB_MASTER_ADDR} \\\n  --restart-note=Restart=always \\\n  $SWB_VOLUME_EXTRA_ARGS\n# blockvolume drains and closes on SIGTERM\nKillSignal=SIGTERM\nTimeoutStopSec=30s\nRestart=on-failure\nRestartPreventExitStatus=78\nRestartSec=5s\n\n[Install]\nWantedBy=multi-user.target\n"

// closeRecords closes the history and returns its records but the end record.
func closeRecords(t *testing.T, actx *tr.ActionContext, p string) []tr.HistoryRecord {
	t.Helper()
	if err := actx.History.Close(); err != nil {
		t.Fatal(err)
	}
	var out []tr.HistoryRecord
	for _, r := range records(t, p) {
		// The end record, and the run's guest_connect record (the connect
		// read-back, tested on its own), are set aside.
		if r.Kind != tr.HistoryEnd && r.Verb != "guest_connect" {
			out = append(out, r)
		}
	}
	return out
}

func vol1(t *testing.T, actx *tr.ActionContext) *opVolume {
	t.Helper()
	v, err := loadVolume(actx, "v1")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// killed puts v1 in the state a successful kill leaves.
func killed(t *testing.T, actx *tr.ActionContext) {
	v := vol1(t, actx)
	b, _ := json.Marshal(holderArgv)
	v.Extra["killed_pid"], v.Extra["argv"] = "4242", string(b)
	saveVolume(actx, v)
}

func TestKillHolderRecordsAndConfirmsTheExit(t *testing.T) {
	actx, p, e := faultSetup(t)
	f := (&fakeNode{}).
		on("kill -KILL", ok("sent "+cmdline(holderArgv)+"\n")).
		on("/proc/4242", ok("absent\n"))
	out, err := e.kill(context.Background(), actx, f, "blockvolume:0", time.Second)
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	v := vol1(t, actx)
	var argv []string
	_ = json.Unmarshal([]byte(v.Extra["argv"]), &argv)
	if v.Extra["killed_pid"] != "4242" || !slices.Equal(argv, holderArgv) || v.PID != "4242" {
		t.Errorf("state after the kill: %+v", v)
	}
	recs := closeRecords(t, actx, p)
	if len(recs) != 2 || recs[0].Kind != tr.HistoryInvoke || recs[1].Outcome != tr.OutcomeOK {
		t.Fatalf("records %+v", recs)
	}
	in := recs[0]
	if in.Verb != "kill" || in.Op != "Env.Kill" || in.Volume != "" || in.Args["process"] != "blockvolume:0" || in.Args["pid"] != float64(4242) || in.Args["signal"] != "KILL" {
		t.Errorf("invoke %+v", in)
	}
	// The identity check and the signal are one shell, by pid and start time.
	if !f.issued("kill -KILL 4242") || !f.issued(`= 100 ]`) {
		t.Errorf("kill not by recorded identity: %v", f.calls)
	}
}

// Red control: a kill whose signal went out but whose process still runs (or
// whose state cannot be read) is unknown, never ok.
func TestKillIsUnknownWhileThePIDLives(t *testing.T) {
	for name, after := range map[string]fakeAnswer{
		"still running": ok("start 100\n"),
		"unreadable":    {errOut: "boom", code: 3},
	} {
		t.Run(name, func(t *testing.T) {
			actx, _, e := faultSetup(t)
			f := (&fakeNode{}).on("kill -KILL", ok("sent "+cmdline(holderArgv))).on("/proc/4242", after)
			out, err := e.kill(context.Background(), actx, f, "blockvolume:0", 600*time.Millisecond)
			if err != nil || out["value"] != tr.OutcomeUnknown {
				t.Fatalf("%v %v", out, err)
			}
			// The signal went out: the process is the killed one, a restart may follow.
			if vol1(t, actx).Extra["killed_pid"] != "4242" {
				t.Error("a sent kill was not recorded in the state")
			}
		})
	}
	// A recycled pid after the kill (another start time) is the killed process gone.
	actx, _, e := faultSetup(t)
	f := (&fakeNode{}).on("kill -KILL", ok("sent "+cmdline(holderArgv))).on("/proc/4242", ok("start 999\n"))
	if out, _ := e.kill(context.Background(), actx, f, "blockvolume:0", time.Second); out["value"] != tr.OutcomeOK {
		t.Errorf("a recycled pid: %v", out)
	}
}

// Refused changes nothing: a process that is not running, an identity that
// cannot be read, and a name the runner does not know.
func TestKillRefusesAndChangesNothing(t *testing.T) {
	for name, a := range map[string]fakeAnswer{
		"not running, or another process holds the pid": ok("gone\n"),
		"identity unreadable":                           {errOut: "cat: denied", code: 3},
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := faultSetup(t)
			f := (&fakeNode{}).on("kill -KILL", a)
			out, _ := e.kill(context.Background(), actx, f, "blockvolume:0", time.Second)
			if out["value"] != tr.OutcomeRefused || vol1(t, actx).Extra["killed_pid"] != "" {
				t.Fatalf("%v, state %+v", out, vol1(t, actx))
			}
			if recs := closeRecords(t, actx, p); len(recs) != 2 || recs[1].Outcome != tr.OutcomeRefused {
				t.Errorf("records %+v", recs)
			}
		})
	}
	for _, name := range []string{"", "nfs", "blockvolume", "blockvolume:1", "blockvolume:x", "blockvolume:-0", "blockvolume:+0", "blockvolume: 0", "weed-master"} {
		actx, p, e := faultSetup(t)
		f := &fakeNode{}
		out, err := e.kill(context.Background(), actx, f, name, time.Second)
		if err != nil || out["value"] != tr.OutcomeRefused || len(f.calls) != 0 {
			t.Errorf("%q: %v %v, commands %v", name, out, err, f.calls)
		}
		if recs := closeRecords(t, actx, p); len(recs) != 2 || recs[0].Args["process"] != name {
			t.Errorf("%q: records %+v", name, recs)
		}
	}
	// A volume without a holder (never attached, or stopped): nothing to kill.
	actx, _, e := faultSetup(t)
	v := vol1(t, actx)
	v.PID, v.PIDStart = "", ""
	saveVolume(actx, v)
	f := &fakeNode{}
	if out, _ := e.kill(context.Background(), actx, f, "blockvolume:0", time.Second); out["value"] != tr.OutcomeRefused || len(f.calls) != 0 {
		t.Errorf("no holder: %v %v", out, f.calls)
	}
}

func TestKillMasterByItsLedgerIdentity(t *testing.T) {
	actx, _, e := faultSetup(t)
	f := (&fakeNode{}).
		on("cat /w/owned", ok(masterLedger)).
		on("kill -KILL", ok("sent "+cmdline(masterArgv))).
		on("/proc/77", ok("absent\n"))
	if out, _ := e.kill(context.Background(), actx, f, "blockmaster", time.Second); out["value"] != tr.OutcomeOK {
		t.Fatalf("%v", out)
	}
	if !f.issued("kill -KILL 77") || !f.issued("= 700 ]") {
		t.Errorf("not by the ledger's identity: %v", f.calls)
	}
	var m faultProc
	_ = json.Unmarshal([]byte(actx.Vars[masterVar]), &m)
	if m.PID != "77" || m.KilledPID != "77" || !slices.Equal(m.Argv, masterArgv) {
		t.Errorf("master state %+v", m)
	}
	// An unreadable or malformed ledger is no blockmaster: refused, nothing sent.
	for _, a := range []fakeAnswer{{errOut: "no such file", code: 1}, ok("77 blockmaster\n"), ok("11 50 weed-master\n")} {
		actx, _, e := faultSetup(t)
		f := (&fakeNode{}).on("cat /w/owned", a)
		if out, _ := e.kill(context.Background(), actx, f, "blockmaster", time.Second); out["value"] != tr.OutcomeRefused || f.issued("kill") {
			t.Errorf("ledger %q: %v", a.out, out)
		}
	}
}

func restartHolderNode(status string, ctrls string) *fakeNode {
	own := "LISTEN 0 4096 127.0.0.1:21012 0.0.0.0:* users:((\"blockvolume\",pid=5555,fd=9))\nLISTEN 0 4096 127.0.0.1:21013 0.0.0.0:* users:((\"blockvolume\",pid=5555,fd=10))"
	return (&fakeNode{}).
		on("/proc/4242", ok("absent\n")).
		on("ss -Hltnp", ok(""), ok(own)).
		on("mkdir -p", ok("")).
		on("/own.sh spawn", ok("5555\n")).
		on("/proc/5555", ok("start 200\n")).
		on("/status?volume=v1", ok(status)).
		on("nvme-fabrics", ok("")).
		on("subsysnqn", ok(ctrls))
}

func TestRestartHolderWithItsOwnCommandLine(t *testing.T) {
	for name, c := range map[string]struct {
		ctrls   string
		connect bool
	}{
		"the kernel kept its controller": {"ctrl nvme3\nns nvme3c3n1\nend\n", false},
		"no controller left":             {"end\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := faultSetup(t)
			killed(t, actx)
			f := restartHolderNode(statusAt(3, true), c.ctrls)
			if c.connect { // after the connect, one device
				f.rules[len(f.rules)-1].answers = []fakeAnswer{ok("end\n"), ok("ctrl nvme3\nns nvme3c3n1\nend\n")}
			}
			out, err := e.restart(context.Background(), actx, f, "blockvolume:0", 2*time.Second)
			if err != nil || out["value"] != tr.OutcomeOK {
				t.Fatalf("%v %v", out, err)
			}
			if f.issued("nvme-fabrics") != c.connect {
				t.Errorf("connect issued %v, want %v", f.issued("nvme-fabrics"), c.connect)
			}
			// Started by the owning launcher (m0-own.sh spawn: the child in the
			// ledger before its pid is printed), with the killed command line.
			if !f.issued("/own.sh spawn /w tok blockvolume-a-v1 --log ") || !f.issued(" -- "+strings.Join(quoteAll(holderArgv), " ")) || f.issued("/own.sh record") {
				t.Errorf("not the owning launcher with the killed command line: %v", f.calls)
			}
			v := vol1(t, actx)
			if v.PID != "5555" || v.PIDStart != "200" || v.Extra["killed_pid"] != "" || v.Extra["argv"] != "" {
				t.Errorf("state %+v", v)
			}
			recs := closeRecords(t, actx, p)
			if len(recs) != 2 || recs[0].Verb != "restart" || recs[0].Op != "Env.Restart" || recs[0].Args["process"] != "blockvolume:0" {
				t.Errorf("records %+v", recs)
			}
		})
	}
}

// Red controls for the restart: a holder that serves BELOW the epoch it had
// (a stale status) or never serves is not ready; a killed process that still
// runs, or a holder the runner never killed (a planned stop), is refused and
// nothing is launched.
func TestRestartHolderIsNotOkUnlessItServesAgain(t *testing.T) {
	for name, st := range map[string]string{"below the recorded epoch": statusAt(2, true), "not healthy": statusAt(3, false)} {
		t.Run(name, func(t *testing.T) {
			actx, _, e := faultSetup(t)
			killed(t, actx)
			f := restartHolderNode(st, "ctrl nvme3\nns nvme3c3n1\nend\n")
			if out, _ := e.restart(context.Background(), actx, f, "blockvolume:0", 600*time.Millisecond); out["value"] != tr.OutcomeUnknown {
				t.Fatalf("%v", out)
			}
		})
	}
	actx, _, e := faultSetup(t)
	killed(t, actx)
	f := restartHolderNode(statusAt(3, true), "end\n")
	f.rules[0].answers = []fakeAnswer{ok("start 100\n")} // the killed pid still runs
	if out, _ := e.restart(context.Background(), actx, f, "blockvolume:0", time.Second); out["value"] != tr.OutcomeRefused || f.issued("setsid") {
		t.Errorf("still running: %v", out)
	}
	actx, _, e = faultSetup(t) // never killed
	f = restartHolderNode(statusAt(3, true), "end\n")
	if out, _ := e.restart(context.Background(), actx, f, "blockvolume:0", time.Second); out["value"] != tr.OutcomeRefused || f.issued("setsid") {
		t.Errorf("never killed: %v", out)
	}
	actx, _, e = faultSetup(t) // killed, then a planned stop cleared the holder
	killed(t, actx)
	v := vol1(t, actx)
	v.PID, v.PIDStart = "", ""
	saveVolume(actx, v)
	if out, _ := e.restart(context.Background(), actx, f, "blockvolume:0", time.Second); out["value"] != tr.OutcomeRefused || f.issued("setsid") {
		t.Errorf("stopped: %v", out)
	}
}

const resolveRefused = `{"outcome":"refused","volume":"v1","error":"not created"}`

func masterKilled(actx *tr.ActionContext) {
	b, _ := json.Marshal(faultProc{Name: "blockmaster", PID: "77", Start: "700", KilledPID: "77", Argv: masterArgv})
	actx.Vars[masterVar] = string(b)
}

func TestRestartMasterThroughTheOwnershipScript(t *testing.T) {
	actx, p, e := faultSetup(t)
	masterKilled(actx)
	f := (&fakeNode{}).
		on("/proc/77", ok("absent\n")).
		on("cat /w/owned", ok(masterLedger), ok(masterLedger+"88 800 blockmaster-restart1\n")).
		on("/own.sh spawn", ok("88\n")).
		on("stall_absent", ok("stall_absent=1\n")).
		on("/proc/88", ok("start 800\n")).
		on("v3ctl resolve", fakeAnswer{out: resolveRefused, code: 1})
	out, err := e.restart(context.Background(), actx, f, "blockmaster", 2*time.Second)
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if !f.issued("bash /own.sh spawn /w tok blockmaster-restart1 --stall 5 21003 -- " + strings.Join(quoteAll(masterArgv), " ")) {
		t.Errorf("spawn: %v", f.calls)
	}
	var m faultProc
	_ = json.Unmarshal([]byte(actx.Vars[masterVar]), &m)
	if m.PID != "88" || m.Start != "800" || m.KilledPID != "" {
		t.Errorf("master state %+v", m)
	}
	recs := closeRecords(t, actx, p)
	if len(recs) != 3 || recs[1].Verb != "master_answering" || recs[1].Result["kill_seq"] != nil ||
		recs[2].Outcome != tr.OutcomeOK || recs[2].Result["pid"] != "88" {
		t.Errorf("want serving evidence without an outage when the kill was not recorded: %+v", recs)
	}
}

// Red control: the restarted master holds its port but does not answer (no
// answer, or one that does not name the request): unknown, not ok. A spawn
// that refused before starting anything is refused.
func TestRestartMasterIsNotOkUntilItAnswers(t *testing.T) {
	for name, a := range map[string]fakeAnswer{
		"transport failure": {out: `{"outcome":"unknown","volume":"v1"}`, code: 3},
		"garbage":           {out: "<html>", code: 0},
		"another volume":    {out: `{"outcome":"refused","volume":"v9"}`, code: 1},
	} {
		t.Run(name, func(t *testing.T) {
			actx, _, e := faultSetup(t)
			masterKilled(actx)
			f := (&fakeNode{}).
				on("/proc/77", ok("absent\n")).
				on("cat /w/owned", ok(masterLedger), ok(masterLedger+"88 800 blockmaster-restart1\n")).
				on("/own.sh spawn", ok("88\n")).
				on("/proc/88", ok("start 800\n")).
				on("v3ctl resolve", a)
			if out, _ := e.restart(context.Background(), actx, f, "blockmaster", 700*time.Millisecond); out["value"] != tr.OutcomeUnknown {
				t.Fatalf("%v", out)
			}
		})
	}
	actx, _, e := faultSetup(t)
	masterKilled(actx)
	f := (&fakeNode{}).
		on("/proc/77", ok("absent\n")).
		on("cat /w/owned", ok(masterLedger)).
		on("/own.sh spawn", fakeAnswer{errOut: "m0-own: port 21003 already listens (pids 99): blockmaster-restart1 not started", code: 1})
	if out, _ := e.restart(context.Background(), actx, f, "blockmaster", time.Second); out["value"] != tr.OutcomeRefused {
		t.Errorf("spawn refused: %v", out)
	}
}

// healthNode answers every look of a run whose master (pid 77) and holder
// (pid 4242) run and serve; each test spoils one answer.
func healthNode() *fakeNode {
	return (&fakeNode{}).
		on("cat /w/owned", ok(masterLedger)).
		on("/proc/77", ok("start 700\n")).
		on("/proc/4242", ok("start 100\n")).
		on("v3ctl resolve", fakeAnswer{out: resolveRefused, code: 1}).
		on("/status?volume=v1", ok(statusAt(3, true))).
		on("ss -Hltnp", ok(statusListener("4242")))
}

func statusListener(pid string) string {
	return "LISTEN 0 4096 127.0.0.1:21012 0.0.0.0:* users:((\"blockvolume\",pid=" + pid + ",fd=9))\n" +
		"LISTEN 0 4096 [::ffff:127.0.0.1]:21012 [::]:* users:((\"blockvolume\",pid=" + pid + ",fd=11))"
}

// The healthy record names, per holder, the process that holds the volume's
// status listener now, with its start time, read from the host. Red control:
// a holder restarted behind the runner's back (a supervisor, after a lost
// lease) must show its new pid and start time, not the runner's record.
func TestHealthyNamesTheLiveHolder(t *testing.T) {
	holder := func(f *fakeNode) map[string]any {
		actx, p, e := faultSetup(t)
		if _, err := e.healthy(context.Background(), actx, f, 0); err != nil {
			t.Fatal(err)
		}
		hs, _ := healthyRecord(t, actx, p)["holders"].(map[string]any)
		h, _ := hs["v1"].(map[string]any)
		if len(hs) != 1 || h == nil {
			t.Fatalf("holders %v", hs)
		}
		return h
	}
	if h := holder(healthNode()); h["pid"] != float64(4242) || h["start"] != "100" {
		t.Errorf("the recorded holder: %v", h)
	}
	f := healthNode()
	f.rules = append([]fakeRule{
		{match: "ss -Hltnp", answers: []fakeAnswer{ok(statusListener("6000"))}},
		{match: "/proc/6000", answers: []fakeAnswer{ok("start 900\n")}},
		{match: "/proc/4242", answers: []fakeAnswer{ok("absent\n")}},
	}, f.rules...)
	if h := holder(f); h["pid"] != float64(6000) || h["start"] != "900" {
		t.Errorf("restarted behind the runner's back: %v", h)
	}
	// Nobody, or two processes, on the status port: no pid is named.
	for _, ss := range []string{"", statusListener("6000") + "\n" + statusListener("6001")} {
		f := healthNode()
		f.rules = append([]fakeRule{{match: "ss -Hltnp", answers: []fakeAnswer{ok(ss)}}, {match: "/proc/600", answers: []fakeAnswer{ok("start 1\n")}}}, f.rules...)
		if h := holder(f); h["pid"] != nil || h["error"] == nil {
			t.Errorf("ss %q: %v", ss, h)
		}
	}
}

func healthyRecord(t *testing.T, actx *tr.ActionContext, p string) map[string]any {
	t.Helper()
	recs := closeRecords(t, actx, p)
	if len(recs) != 1 || recs[0].Kind != tr.HistoryObserve || recs[0].Verb != "healthy" || recs[0].Client != "runner" || recs[0].Volume != "" {
		t.Fatalf("records %+v", recs)
	}
	return recs[0].Result
}

func TestHealthyWhenEverythingRunsAnswersAndServes(t *testing.T) {
	actx, p, e := faultSetup(t)
	out, err := e.healthy(context.Background(), actx, healthNode(), 0)
	if err != nil || out["healthy"] != "true" {
		t.Fatalf("%v %v", out, err)
	}
	r := healthyRecord(t, actx, p)
	if r["healthy"] != true || len(r["down"].([]any)) != 0 || len(r["not_serving"].([]any)) != 0 {
		t.Errorf("result %v", r)
	}
}

// Red controls: each way of not being healthy must be seen.
func TestHealthyCatchesEachWayOfNotBeingHealthy(t *testing.T) {
	for name, c := range map[string]struct {
		rule        string
		a           fakeAnswer
		down, notSv []string
	}{
		"killed holder not restarted":  {"/proc/4242", ok("absent\n"), []string{"blockvolume:0"}, nil},
		"holder pid recycled":          {"/proc/4242", ok("start 1\n"), []string{"blockvolume:0"}, nil},
		"holder not serving":           {"/status?volume=v1", ok(statusAt(3, false)), nil, []string{"v1"}},
		"holder status no answer":      {"/status?volume=v1", fakeAnswer{code: 7}, nil, []string{"v1"}},
		"master killed":                {"/proc/77", ok("absent\n"), []string{"blockmaster"}, nil},
		"master runs, does not answer": {"v3ctl resolve", fakeAnswer{out: `{"outcome":"unknown","volume":"v1"}`, code: 3}, nil, nil},
		"ledger unreadable":            {"cat /w/owned", fakeAnswer{code: 1}, []string{"blockmaster"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := faultSetup(t)
			f := healthNode()
			f.rules = append([]fakeRule{{match: c.rule, answers: []fakeAnswer{c.a}}}, f.rules...)
			if out, _ := e.healthy(context.Background(), actx, f, 0); out["healthy"] != "false" {
				t.Fatalf("%v", out)
			}
			r := healthyRecord(t, actx, p)
			strs := func(k string) []string {
				var s []string
				for _, x := range r[k].([]any) {
					s = append(s, x.(string))
				}
				return s
			}
			if r["healthy"] != false || !slices.Equal(strs("down"), c.down) || !slices.Equal(strs("not_serving"), c.notSv) {
				t.Errorf("result %v", r)
			}
			if name == "master runs, does not answer" && r["master_answers"] != false {
				t.Errorf("result %v", r)
			}
		})
	}
}

// A volume without a holder (stopped, deleted, never attached) is not
// expected to serve; wait_seconds looks again until healthy.
func TestHealthySkipsVolumesWithoutAHolderAndWaits(t *testing.T) {
	actx, p, e := faultSetup(t)
	v := vol1(t, actx)
	v.PID, v.PIDStart, v.Extra["intent"] = "", "", intentNotHeld
	saveVolume(actx, v)
	f := healthNode()
	f.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{{code: 7}}}}, f.rules...)
	if out, _ := e.healthy(context.Background(), actx, f, 0); out["healthy"] != "true" {
		t.Errorf("a volume without a holder: %v", out)
	}
	_ = closeRecords(t, actx, p)

	actx, p, e = faultSetup(t)
	f = healthNode()
	f.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{ok(statusAt(3, false)), ok(statusAt(4, true))}}}, f.rules...)
	if out, _ := e.healthy(context.Background(), actx, f, 3*time.Second); out["healthy"] != "true" {
		t.Fatalf("%v", out)
	}
	if r := healthyRecord(t, actx, p); r["attempts"] != float64(2) {
		t.Errorf("result %v", r)
	}
}

// A holder fault names the volume it resolved to in its invoke args; the
// record's Volume stays "" and a master fault carries no volume key. Red
// control: two volumes, so a resolution to another index's name is seen.
func TestFaultArgsNameTheResolvedVolume(t *testing.T) {
	actx, p, e := faultSetup(t)
	vs, err := specVolumes([]string{"v1", "v2"}, 21000, "nqn.x:")
	if err != nil {
		t.Fatal(err)
	}
	v2 := vs[1]
	v2.PID, v2.PIDStart = "4343", "300"
	saveVolume(actx, v2)
	actx.Vars[specOrderVar] = "v1 v2"
	f := (&fakeNode{}).
		on("cat /w/owned", ok(masterLedger)).
		on("kill -KILL", ok("gone\n"))
	ctx := context.Background()
	_, _ = e.kill(ctx, actx, f, "blockvolume:1", time.Second)
	_, _ = e.restart(ctx, actx, f, "blockvolume:0", time.Second)
	_, _ = e.kill(ctx, actx, f, "blockmaster", time.Second)
	_, _ = e.kill(ctx, actx, f, "blockvolume:2", time.Second) // unknown: nothing resolved
	var invokes []tr.HistoryRecord
	for _, r := range closeRecords(t, actx, p) {
		if r.Kind == tr.HistoryInvoke {
			invokes = append(invokes, r)
		}
	}
	if len(invokes) != 4 {
		t.Fatalf("invokes %+v", invokes)
	}
	for i, want := range []any{"v2", "v1", nil, nil} {
		r := invokes[i]
		got, has := r.Args["volume"]
		if r.Volume != "" || (want == nil) == has || (has && got != want) {
			t.Errorf("%s %v: Volume %q, args volume %v (present %v), want %v", r.Verb, r.Args["process"], r.Volume, got, has, want)
		}
	}
	if invokes[0].Args["pid"] != float64(4343) {
		t.Errorf("blockvolume:1 resolved to pid %v, want v2's 4343", invokes[0].Args["pid"])
	}
}

func TestDecodeArgv(t *testing.T) {
	if a, err := decodeArgv(cmdline(holderArgv)); err != nil || !slices.Equal(a, holderArgv) {
		t.Errorf("%q %v", a, err)
	}
	for _, bad := range []string{"", "!!", base64.StdEncoding.EncodeToString([]byte("\x00"))} {
		if _, err := decodeArgv(bad); err == nil {
			t.Errorf("%q decoded", bad)
		}
	}
}

func TestFaultActionsRegisteredAndNeedAHistory(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	for _, n := range []string{"v3_op_kill", "v3_op_restart", "v3_op_healthy"} {
		if !r.Has(n) {
			t.Errorf("%s not registered", n)
		}
		if genHandlers[n] == nil {
			t.Errorf("%s not in genHandlers", n)
		}
	}
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	for _, h := range []tr.ActionHandlerFunc{blockActions.Handler("v3_op_kill"), v3OpRestart, v3OpHealthy} {
		if _, err := h(context.Background(), actx, tr.Action{Params: map[string]string{"process": "blockmaster"}}); err == nil || !strings.Contains(err.Error(), "no history") {
			t.Errorf("ran without a history: %v", err)
		}
	}
}

// A single look looks once and waits for nothing, even when the look is not
// healthy, and says so in its record.
func TestHealthySingleLookLooksOnceAndSaysSo(t *testing.T) {
	actx, p, e := faultSetup(t)
	f := healthNode()
	f.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{ok(statusAt(3, false)), ok(statusAt(4, true))}}}, f.rules...)
	out, err := e.singleLook(context.Background(), actx, f)
	if err != nil || out["healthy"] != "false" {
		t.Fatalf("%v %v", out, err)
	}
	r := healthyRecord(t, actx, p)
	if r["look"] != "single" || r["attempts"] != float64(1) || len(r["not_serving"].([]any)) != 1 || r["holders"] == nil {
		t.Errorf("result %v", r)
	}
	// A normal record carries no look.
	actx, p, e = faultSetup(t)
	if _, err := e.healthy(context.Background(), actx, healthNode(), 0); err != nil {
		t.Fatal(err)
	}
	if r := healthyRecord(t, actx, p); r["look"] != nil {
		t.Errorf("a normal healthy record says look %v", r["look"])
	}
	if _, err := v3OpHealthy(context.Background(), actx, tr.Action{Action: "v3_op_healthy", Params: map[string]string{"look": "twice"}}); err == nil {
		t.Error("look=twice accepted")
	}
}

// The block handlers keep the generic run's handler verb contract
// (randomrun/doc.go): a kill and a restart record invoke and complete with
// verb kill / restart; a healthy record has verb healthy and answers
// {"value": "ok", "healthy": "true"|"false"}; a single look says
// result.look "single".
func TestBlockHandlersKeepTheHandlerVerbContract(t *testing.T) {
	actx, p, e := faultSetup(t)
	f := (&fakeNode{}).on("kill -KILL", ok("sent "+cmdline(holderArgv)+"\n")).on("/proc/4242", ok("absent\n"))
	if _, err := e.kill(context.Background(), actx, f, "blockvolume:0", time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := e.restart(context.Background(), actx, (&fakeNode{}), "blockvolume:0", time.Second); err != nil {
		t.Fatal(err)
	}
	var verbs []string
	for _, r := range closeRecords(t, actx, p) {
		if r.Kind == tr.HistoryInvoke || r.Kind == tr.HistoryComplete {
			verbs = append(verbs, r.Kind+" "+r.Verb)
		}
	}
	want := []string{tr.HistoryInvoke + " " + randomrun.VerbKill, tr.HistoryComplete + " " + randomrun.VerbKill,
		tr.HistoryInvoke + " " + randomrun.VerbRestart, tr.HistoryComplete + " " + randomrun.VerbRestart}
	if !slices.Equal(verbs, want) {
		t.Fatalf("records %v, want %v", verbs, want)
	}
	for name, look := range map[string]func(*tr.ActionContext, opEnv) (map[string]string, error){
		"healthy": func(a *tr.ActionContext, e opEnv) (map[string]string, error) {
			return e.healthy(context.Background(), a, healthNode(), 0)
		},
		"single look": func(a *tr.ActionContext, e opEnv) (map[string]string, error) {
			return e.singleLook(context.Background(), a, healthNode())
		},
	} {
		actx, p, e := faultSetup(t)
		out, err := look(actx, e)
		if err != nil || out["value"] != tr.OutcomeOK || (out[randomrun.HealthyKey] != randomrun.HealthyTrue && out[randomrun.HealthyKey] != "false") ||
			(name == "healthy" && len(out) != 2) || (name == "single look" && (len(out) != 3 || out[randomrun.DownKey] != "")) {
			t.Fatalf("%s: answer %v %v", name, out, err)
		}
		recs := closeRecords(t, actx, p)
		if len(recs) != 1 || recs[0].Verb != randomrun.VerbHealthy {
			t.Fatalf("%s: records %+v", name, recs)
		}
		if l := recs[0].Result["look"]; (name == "single look") != (l == randomrun.LookSingle) {
			t.Fatalf("%s: look %v", name, l)
		}
	}
}

// --- the holder's unit (supervise) ---

const oldExit = "/r/a-v1.1.log.exit"

// exited puts v1 in the state of a holder launched through the wrapper.
func exited(t *testing.T, actx *tr.ActionContext) {
	v := vol1(t, actx)
	b, _ := json.Marshal(holderArgv)
	v.Extra["launch_argv"], v.Extra["exit_file"] = string(b), oldExit
	saveVolume(actx, v)
}

// exitAnswer is the exit file's content and the host's clock, ago before now.
func exitAnswer(status int, ago time.Duration) fakeAnswer {
	const now = int64(2_000_000_000_000_000_000)
	return ok(fmt.Sprintf("%d %d\n%d\n", status, now-int64(ago), now))
}

// unitNode: the holder 4242 is gone; its exit file answers exit; a relaunch
// starts 5555, which serves.
func unitNode(exit fakeAnswer) *fakeNode {
	own := "LISTEN 0 4096 127.0.0.1:21012 0.0.0.0:* users:((\"blockvolume\",pid=5555,fd=9))\nLISTEN 0 4096 127.0.0.1:21013 0.0.0.0:* users:((\"blockvolume\",pid=5555,fd=10))"
	return (&fakeNode{}).
		on("setsid", ok("5555\n")). // first: the launch names its own exit file
		on("/proc/4242", ok("absent\n")).
		on(oldExit, exit).
		on("a-v1.1.log", ok("blockvolume: exiting status=75 reason=lease_expired\n")).
		on("ss -Hltnp", ok(""), ok(own)).
		on("mkdir -p", ok("")).
		on("/proc/5555", ok("start 200\n")).
		on("/own.sh record", ok("")).
		on("/status?volume=v1", ok(statusAt(3, true))).
		on("subsysnqn", ok("ctrl nvme3\nns nvme3c3n1\nend\n"))
}

func unitRecords(recs []tr.HistoryRecord) []tr.HistoryRecord {
	var out []tr.HistoryRecord
	for _, r := range recs {
		if r.Verb == "unit_restart" {
			out = append(out, r)
		}
	}
	return out
}

func readsTheLog(f *fakeNode) bool {
	for _, c := range f.calls {
		if strings.Contains(c, "a-v1.1.log") && !strings.Contains(c, oldExit) {
			return true
		}
	}
	return false
}

// A held volume's holder that exited 75 (fenced: lease expired) is launched
// again with its recorded command line, and the relaunch is its own record.
func TestSuperviseRelaunchesAFencedHolder(t *testing.T) {
	actx, p, e := faultSetup(t)
	exited(t, actx)
	f := unitNode(exitAnswer(75, 10*time.Second))
	if err := e.supervise(context.Background(), actx, f); err != nil {
		t.Fatal(err)
	}
	v := vol1(t, actx)
	if v.PID != "5555" || v.PIDStart != "200" || v.Extra["exit_file"] == oldExit || !strings.HasSuffix(v.Extra["exit_file"], ".log.exit") {
		t.Errorf("state %+v", v)
	}
	if !f.issued("' sh " + strings.Join(quoteAll(holderArgv), " ") + " >/dev/null") {
		t.Error("not relaunched with its recorded command line")
	}
	if readsTheLog(f) {
		t.Error("the holder's log was read")
	}
	us := unitRecords(closeRecords(t, actx, p))
	if len(us) != 1 {
		t.Fatalf("unit records %+v", us)
	}
	r := us[0]
	if r.Kind != tr.HistoryObserve || r.Client != "runner" || r.Result["volume"] != "v1" || r.Result["exit_status"] != float64(75) ||
		r.Result["old_pid"] != "4242" || r.Result["old_start"] != "100" || r.Result["new_pid"] != "5555" || r.Result["new_start"] != "200" || r.Result["launch"] != tr.OutcomeOK {
		t.Errorf("unit_restart %+v", r.Result)
	}
}

// Red control: the relaunch waits RestartSec after the exit, not less.
func TestSuperviseWaitsRestartSecAfterTheExit(t *testing.T) {
	actx, _, e := faultSetup(t)
	exited(t, actx)
	f := unitNode(exitAnswer(75, 4500*time.Millisecond))
	start := time.Now()
	if err := e.supervise(context.Background(), actx, f); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 450*time.Millisecond || d > 3*time.Second {
		t.Errorf("relaunched %s after the look; the exit was 4.5 s before it, RestartSec 5 s", d)
	}
	if vol1(t, actx).PID != "5555" {
		t.Error("not relaunched")
	}
}

// slowLaunch is a fake node whose holder launch (the setsid line) takes
// delay, and that notes when each launch was issued.
type slowLaunch struct {
	*fakeNode
	delay time.Duration
	mu    sync.Mutex
	at    []time.Time
}

func (s *slowLaunch) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, "setsid") {
		s.mu.Lock()
		s.at = append(s.at, time.Now())
		s.mu.Unlock()
		time.Sleep(s.delay)
	}
	return s.fakeNode.Run(ctx, cmd)
}

// Red control: N holders that exited at once are each relaunched at their
// own exit + RestartSec, concurrently, as the unit does, not one after
// another (a serial relaunch makes the last one late by N launch times).
// Each unit_restart record carries the exit, due and launch times on the
// history's clock.
func TestSuperviseRelaunchesDueHoldersConcurrently(t *testing.T) {
	const n = 6
	const launch = 400 * time.Millisecond
	const allowance = 600 * time.Millisecond
	actx, p, e := faultSetup(t)
	exited(t, actx)
	base := vol1(t, actx)
	var names []string
	for i := 1; i <= n; i++ {
		v := *base
		v.Name = fmt.Sprintf("v%d", i)
		v.Extra = maps.Clone(base.Extra)
		saveVolume(actx, &v)
		names = append(names, v.Name)
	}
	actx.Vars[specOrderVar] = strings.Join(names, " ")
	// Every exit 4.6 s before the look, RestartSec 5 s: each is due 0.4 s
	// after the look. Each launch fails after its setsid (no listener ever
	// shows), so a launch costs about its setsid's delay.
	f := &slowLaunch{fakeNode: (&fakeNode{}).
		on("ss -Hltnp", ok("")).
		on("setsid", ok("5555\n")).
		on("/proc/4242", ok("absent\n")).
		on(oldExit, exitAnswer(75, 4600*time.Millisecond)).
		on("mkdir -p", ok("")).
		on("/proc/5555", ok("start 200\n")).
		on("/own.sh record", ok("")).
		on("/status?volume=", ok(statusAt(3, true))), delay: launch}
	start := time.Now()
	if err := e.supervise(context.Background(), actx, f); err != nil {
		t.Fatal(err)
	}
	if len(f.at) != n {
		t.Fatalf("%d launches, want %d", len(f.at), n)
	}
	due := start.Add(400 * time.Millisecond)
	for i, at := range f.at {
		if late := at.Sub(due); late > allowance {
			t.Errorf("launch %d issued %s after it was due (allowance %s): relaunched serially", i+1, late, allowance)
		}
		if at.Before(due.Add(-50 * time.Millisecond)) {
			t.Errorf("launch %d issued %s before it was due", i+1, due.Sub(at))
		}
	}
	us := unitRecords(closeRecords(t, actx, p))
	if len(us) != n {
		t.Fatalf("unit records %+v", us)
	}
	for _, r := range us {
		ex, ok1 := r.Result["exit_ts"].(float64)
		du, ok2 := r.Result["due_ts"].(float64)
		la, ok3 := r.Result["launch_ts"].(float64)
		if !ok1 || !ok2 || !ok3 {
			t.Errorf("unit_restart without exit_ts, due_ts, launch_ts: %+v", r.Result)
			continue
		}
		if d := time.Duration(du - ex); d != 5*time.Second {
			t.Errorf("due %s after the exit, want RestartSec 5 s: %+v", d, r.Result)
		}
		if d := time.Duration(la - du); d < -50*time.Millisecond || d > allowance {
			t.Errorf("launched %s after due: %+v", d, r.Result)
		}
		if r.Result["exited_ms_before"] == nil || r.Result["restart_sec"] == nil {
			t.Errorf("old fields dropped: %+v", r.Result)
		}
	}
}

// dispatchFake is a fake node whose commands holding a slow substring take
// that long (inside the session permit, as a slow remote command does), and
// that notes, on the history's clock, when each holder launch (the setsid
// line) reached it.
type dispatchFake struct {
	*fakeNode
	slow   map[string]time.Duration
	now    func() int64
	mu     sync.Mutex
	issued []int64
}

func (d *dispatchFake) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, "setsid") {
		d.mu.Lock()
		d.issued = append(d.issued, d.now())
		d.mu.Unlock()
	}
	for sub, delay := range d.slow {
		if strings.Contains(cmd, sub) {
			time.Sleep(delay)
		}
	}
	return d.fakeNode.Run(ctx, cmd)
}

func (d *dispatchFake) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return d.Run(ctx, cmd)
}

// dueHolders saves n held volumes v1..vn whose holders exited through the
// wrapper, and returns a fake node on which each is gone, its exit 4.6 s
// before the look (RestartSec 5 s: due 0.4 s after it), and its relaunch
// starts 5555, which never shows its listeners (the launch ends unknown).
func dueHolders(t *testing.T, actx *tr.ActionContext, n int, slow map[string]time.Duration) *dispatchFake {
	t.Helper()
	exited(t, actx)
	base := vol1(t, actx)
	var names []string
	for i := 1; i <= n; i++ {
		v := *base
		v.Name = fmt.Sprintf("v%d", i)
		v.Extra = maps.Clone(base.Extra)
		saveVolume(actx, &v)
		names = append(names, v.Name)
	}
	actx.Vars[specOrderVar] = strings.Join(names, " ")
	return &dispatchFake{fakeNode: (&fakeNode{}).
		on("ss -Hltnp", ok("")).
		on("setsid", ok("5555\n")).
		on("/proc/4242", ok("absent\n")).
		on(oldExit, exitAnswer(75, 4600*time.Millisecond)).
		on("mkdir -p", ok("")).
		on("/proc/5555", ok("start 200\n")).
		on("/own.sh record", ok("")).
		on("/status?volume=", ok(statusAt(3, true))), slow: slow, now: actx.History.Now}
}

// launchStamps checks that each unit_restart record's launch_ts is the
// moment its launch command reached the node (within eps), and returns each
// record's launch_ts - due_ts. Records and launches pair in time order (on
// one line, the sorted pairing is the closest one).
func launchStamps(t *testing.T, recs []tr.HistoryRecord, issued []int64) []time.Duration {
	t.Helper()
	const eps = int64(60 * time.Millisecond)
	us := unitRecords(recs)
	if len(us) != len(issued) {
		t.Fatalf("%d unit records for %d launches: %+v", len(us), len(issued), us)
	}
	var la []int64
	late := map[int64]time.Duration{}
	for _, r := range us {
		l, ok1 := r.Result["launch_ts"].(float64)
		d, ok2 := r.Result["due_ts"].(float64)
		if !ok1 || !ok2 {
			t.Fatalf("unit_restart without due_ts, launch_ts: %+v", r.Result)
		}
		la = append(la, int64(l))
		late[int64(l)] = time.Duration(int64(l) - int64(d))
	}
	slices.Sort(la)
	is := slices.Clone(issued)
	slices.Sort(is)
	var out []time.Duration
	for i := range la {
		if diff := la[i] - is[i]; diff < -eps || diff > eps {
			t.Errorf("launch_ts %s, the launch reached the node at %s: the stamp is %s off the dispatch",
				time.Duration(la[i]), time.Duration(is[i]), time.Duration(diff))
		}
		out = append(out, late[la[i]])
	}
	return out
}

// Red control: launch_ts is the launch command's dispatch, after the launch's
// preparation (the listener check, the mkdir), not the entry into the launch:
// a slow preparation that delays the real launch past the allowance shows
// as the runner's lateness (launch_ts - due_ts), never as on time.
func TestSuperviseStampsTheLaunchAfterASlowPreparation(t *testing.T) {
	const prep = 2500 * time.Millisecond
	actx, p, e := faultSetup(t)
	f := dueHolders(t, actx, 1, map[string]time.Duration{"mkdir -p": prep})
	if err := e.supervise(context.Background(), actx, f); err != nil {
		t.Fatal(err)
	}
	for _, d := range launchStamps(t, closeRecords(t, actx, p), f.issued) {
		if d < prep-100*time.Millisecond {
			t.Errorf("launched %s after due by the record, but the preparation alone took %s", d, prep)
		}
	}
}

// Red control: with more due holders than session permits, a launch that
// waits for a permit is stamped when it is dispatched, after the permit:
// nine holders on six permits, each preparation 1 s, so at least three
// launches wait about a second for a permit and show it.
func TestSuperviseStampsTheLaunchAfterTheSessionPermit(t *testing.T) {
	const n = 9
	const prep = time.Second
	if n <= superviseSessions {
		t.Fatalf("%d holders do not saturate %d permits", n, superviseSessions)
	}
	actx, p, e := faultSetup(t)
	f := dueHolders(t, actx, n, map[string]time.Duration{"mkdir -p": prep})
	if err := e.supervise(context.Background(), actx, f); err != nil {
		t.Fatal(err)
	}
	waited := 0
	for _, d := range launchStamps(t, closeRecords(t, actx, p), f.issued) {
		if d >= 2*prep-200*time.Millisecond {
			waited++
		}
	}
	if waited < n-superviseSessions {
		t.Errorf("%d launches show the permit wait (preparation %s, then a permit), want at least %d", waited, prep, n-superviseSessions)
	}
}

// Red control: a malformed or missing volume later in the spec order is
// found before any holder is relaunched: no launch runs without its
// unit_restart record (and the replacement identity saved).
func TestSuperviseLaunchesNothingUnrecordedOnAnEnumerationError(t *testing.T) {
	for name, bad := range map[string]func(actx *tr.ActionContext){
		"malformed": func(actx *tr.ActionContext) { actx.Vars[volVar("v2")] = "{" },
		"missing":   func(actx *tr.ActionContext) { delete(actx.Vars, volVar("v2")) },
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := faultSetup(t)
			f := dueHolders(t, actx, 2, nil)
			f.fakeNode.rules[3] = fakeRule{match: oldExit, answers: []fakeAnswer{exitAnswer(75, 10*time.Second)}}
			bad(actx)
			if err := e.supervise(context.Background(), actx, f); err == nil {
				t.Fatal("no error for the bad volume v2")
			}
			us := unitRecords(closeRecords(t, actx, p))
			if len(f.issued) != len(us) {
				t.Errorf("%d launches, %d unit_restart records: a launch went unrecorded", len(f.issued), len(us))
			}
			if v := vol1(t, actx); len(f.issued) > 0 && v.PID != "5555" {
				t.Errorf("v1 relaunched but its new identity not saved: %+v", v)
			}
		})
	}
}

// Red controls: the unit does not relaunch after status 78 or 0, without a
// status from the process (whatever the log says), for a volume stopped ok,
// for a holder the runner killed (the schedule restarts it), or while the
// holder runs.
func TestSuperviseLeavesAloneWhatTheUnitWouldNotRestart(t *testing.T) {
	for name, c := range map[string]struct {
		exit  fakeAnswer
		setup func(v *opVolume)
		rule  *fakeRule
	}{
		"status 78 (no restart)":             {exit: exitAnswer(78, time.Minute)},
		"status 0 (a planned exit)":          {exit: exitAnswer(0, time.Minute)},
		"no status written, the log says 75": {exit: ok("none\n2000000000000000000\n")},
		"exit file unreadable":               {exit: fakeAnswer{errOut: "denied", code: 3}},
		"volume stopped ok":                  {exit: exitAnswer(75, time.Minute), setup: func(v *opVolume) { v.PID, v.PIDStart, v.Extra["intent"] = "", "", intentNotHeld }},
		"killed by the runner":               {exit: exitAnswer(137, time.Minute), setup: func(v *opVolume) { v.Extra["killed_pid"] = "4242" }},
		"holder still running":               {exit: exitAnswer(75, time.Minute), rule: &fakeRule{match: "/proc/4242", answers: []fakeAnswer{ok("start 100\n")}}},
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := faultSetup(t)
			exited(t, actx)
			if c.setup != nil {
				v := vol1(t, actx)
				c.setup(v)
				saveVolume(actx, v)
			}
			f := unitNode(c.exit)
			if c.rule != nil {
				f.rules = append([]fakeRule{*c.rule}, f.rules...)
			}
			if err := e.supervise(context.Background(), actx, f); err != nil {
				t.Fatal(err)
			}
			if f.issued("setsid") || readsTheLog(f) {
				t.Errorf("relaunched, or read the log: %v", f.calls)
			}
			if us := unitRecords(closeRecords(t, actx, p)); len(us) != 0 {
				t.Errorf("unit records %+v", us)
			}
		})
	}
}

// The supervision step runs before each healthy look, and after a master restart.
func TestHealthyAndMasterRestartSupervise(t *testing.T) {
	actx, p, e := faultSetup(t)
	exited(t, actx)
	f := unitNode(exitAnswer(75, time.Minute))
	f.on("cat /w/owned", ok(masterLedger)).on("/proc/77", ok("start 700\n")).on("v3ctl resolve", fakeAnswer{out: resolveRefused, code: 1})
	if out, err := e.healthy(context.Background(), actx, f, 0); err != nil || out["healthy"] != "true" {
		t.Fatalf("%v %v", out, err)
	}
	recs := closeRecords(t, actx, p)
	if len(recs) != 2 || recs[0].Verb != "unit_restart" || recs[1].Verb != "healthy" {
		t.Fatalf("records %+v", recs)
	}

	actx, p, e = faultSetup(t)
	exited(t, actx)
	masterKilled(actx)
	f = unitNode(exitAnswer(75, time.Minute))
	f.rules = append([]fakeRule{
		{match: "/proc/77", answers: []fakeAnswer{ok("absent\n")}},
		{match: "cat /w/owned", answers: []fakeAnswer{ok(masterLedger), ok(masterLedger + "88 800 blockmaster-restart1\n")}},
		{match: "/own.sh spawn", answers: []fakeAnswer{ok("88\n")}},
		{match: "stall_absent", answers: []fakeAnswer{ok("stall_absent=1\n")}},
		{match: "/proc/88", answers: []fakeAnswer{ok("start 800\n")}},
		{match: "v3ctl resolve", answers: []fakeAnswer{{out: resolveRefused, code: 1}}},
	}, f.rules...)
	if out, err := e.restart(context.Background(), actx, f, "blockmaster", 2*time.Second); err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	recs = closeRecords(t, actx, p)
	if len(recs) != 4 || recs[1].Verb != "master_answering" || recs[2].Kind != tr.HistoryComplete ||
		recs[3].Verb != "unit_restart" {
		t.Errorf("records %+v", recs)
	}
}

// --- the unit policy, read from the product's unit file ---

func TestParseUnitReadsThePolicy(t *testing.T) {
	p, err := parseUnit(testUnit)
	if err != nil {
		t.Fatal(err)
	}
	// The continuation line naming "Restart=always" inside ExecStart is not a key.
	if p.Restart != "on-failure" || !slices.Equal(p.PreventStatus, []int{78}) || p.RestartSec != 5 || p.TimeoutStopSec != 30 || p.restartSec() != 5*time.Second {
		t.Errorf("policy %+v", p)
	}
	for status, want := range map[int]bool{75: true, 1: true, 137: true, 0: false, 78: false, 143: false, 129: false} {
		if p.restartable(status) != want {
			t.Errorf("status %d: restartable %v", status, !want)
		}
	}
	for _, s := range []string{"1min 30s", "500ms", "90"} {
		if _, err := systemdSeconds(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	// Red controls: what the runner cannot emulate is refused, never guessed.
	for name, text := range map[string]string{
		"no Restart":                "[Service]\nRestartSec=5s\n",
		"Restart only in [Unit]":    "[Unit]\nRestart=on-failure\n[Service]\nRestartSec=5s\n",
		"Restart=on-abnormal":       "[Service]\nRestart=on-abnormal\nRestartSec=5s\n",
		"prevent by signal name":    "[Service]\nRestart=on-failure\nRestartPreventExitStatus=78 SIGKILL\nRestartSec=5s\n",
		"no RestartSec":             "[Service]\nRestart=on-failure\n",
		"RestartSec=infinity":       "[Service]\nRestart=on-failure\nRestartSec=infinity\n",
		"TimeoutStopSec unreadable": "[Service]\nRestart=on-failure\nRestartSec=5s\nTimeoutStopSec=soon\n",
	} {
		if _, err := parseUnit(text); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

const productSHA = "14dff69b0f7cc139f9bde7849dec6ab34063c947"

// The policy is read from the product checkout at the commit the run built,
// once; unreadable, the runner refuses to emulate (and relaunches nothing).
func TestUnitPolicyReadFromTheProductTree(t *testing.T) {
	actx, _, e := faultSetup(t)
	delete(actx.Vars, unitPolicyVar)
	actx.Vars["product_src"] = "/src"
	f := (&fakeNode{}).
		on("cat /w/product.sha", ok(productSHA+"\n")).
		on("git -C /src show "+productSHA+":./deploy/systemd/sw-blockvolume.service", ok(testUnit))
	p, err := loadUnitPolicy(context.Background(), actx, f, e)
	if err != nil || p.File != "deploy/systemd/sw-blockvolume.service" || p.Commit != productSHA || p.RestartSec != 5 {
		t.Fatalf("%+v %v", p, err)
	}
	if actx.Vars[unitPolicyVar] == "" {
		t.Error("the policy was not kept for the run")
	}
	h := unitHeader(p)
	if h["emulated"] != true || h["note"] != "a unit-emulated run is not evidence for the unit's own behaviour" || h["cite"] != "deploy/systemd/sw-blockvolume.service at "+productSHA || h["policy"].(unitPolicy).Commit != productSHA {
		t.Errorf("header %v", h)
	}
	for name, f := range map[string]*fakeNode{
		"file missing at the commit": (&fakeNode{}).on("cat /w/product.sha", ok(productSHA)).on("git -C", fakeAnswer{errOut: "fatal: path does not exist", code: 128}),
		"commit unreadable":          (&fakeNode{}).on("cat /w/product.sha", fakeAnswer{code: 1}),
		"unit not emulable":          (&fakeNode{}).on("cat /w/product.sha", ok(productSHA)).on("git -C", ok("[Service]\nRestart=on-watchdog\nRestartSec=5s\n")),
	} {
		actx, _, e := faultSetup(t)
		delete(actx.Vars, unitPolicyVar)
		actx.Vars["product_src"] = "/src"
		exited(t, actx)
		if _, err := loadUnitPolicy(context.Background(), actx, f, e); err == nil || !strings.Contains(err.Error(), "refuses to emulate") {
			t.Errorf("%s: %v", name, err)
		}
		if err := e.supervise(context.Background(), actx, f); err == nil || f.issued("setsid") {
			t.Errorf("%s: supervised without a policy: %v", name, err)
		}
	}
}

// A run's header carries the pack's unit entry (randomrun.Runner.Header).
func TestGenRunHeaderSaysUnitEmulated(t *testing.T) {
	f := &fakeProduct{}
	f.install(t)
	actx, p := genRunCtx(t)
	cfg, err := genConfig(genAct("5"), actx)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pol, _ := parseUnit(testUnit)
	r := genRunner("v3_gen_run", "host", g.m)
	r.Header = withUnit(r.Header, pol)
	if _, err := r.Run(context.Background(), actx, g.Generator, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	h := records(t, p)[0]
	u, _ := h.Result["unit"].(map[string]any)
	if h.Verb != "gen_header" || u["emulated"] != true || u["note"] != unitNotEvidence {
		t.Errorf("header %+v", h.Result)
	}
}

// --- the intended state: held, not held, unsettled ---

// The answer sets the state: ok sets the operation's target, unknown leaves
// the volume UNSETTLED (an unknown stop is never "not held"), a refusal or a
// runner error changes nothing. Red control: an unknown taken for its target.
func TestIntentIsSetByTheAnswer(t *testing.T) {
	for _, c := range []struct {
		before, target, answer string
		err                    error
		want                   string
	}{
		{intentHeld, intentNotHeld, tr.OutcomeOK, nil, intentNotHeld},
		{intentHeld, intentNotHeld, tr.OutcomeUnknown, nil, intentUnsettled},
		{intentNotHeld, intentHeld, tr.OutcomeUnknown, nil, intentUnsettled},
		{intentNotHeld, intentHeld, tr.OutcomeOK, nil, intentHeld},
		{intentHeld, intentNotHeld, tr.OutcomeRefused, nil, intentHeld},
		{intentHeld, intentNotHeld, "", fmt.Errorf("no history"), intentHeld},
	} {
		v := &opVolume{Extra: map[string]string{"intent": c.before}}
		out, err := lifecycle(v, c.target)(map[string]string{"value": c.answer}, c.err)
		if v.Extra["intent"] != c.want || err != c.err || out["value"] != c.answer {
			t.Errorf("%s, %s answered %q: intent %q, want %q", c.before, c.target, c.answer, v.Extra["intent"], c.want)
		}
	}
	// The lifecycle operations (declared) record their answer through the
	// intended state: attach holds, stop and move release, unknown
	// unsettles, a refusal nothing.
	want := map[string]string{"v3_op_attach": intentHeld, "v3_op_stop": intentNotHeld, "v3_op_move": intentNotHeld}
	for _, a := range blockActions.File.Actions {
		target, ok := want[a.Action]
		if !ok {
			continue
		}
		delete(want, a.Action)
		set := a.OnOutcomeSet
		if len(set) != 2 || set[tr.OutcomeOK]["volume.intent"] != target || set[tr.OutcomeUnknown]["volume.intent"] != intentUnsettled {
			t.Errorf("%s does not set the intended state from its answer: %v", a.Action, set)
		}
	}
	if len(want) != 0 {
		t.Errorf("not declared: %v", want)
	}
}
func unsettledSetup(t *testing.T) (*tr.ActionContext, string, opEnv) {
	actx, p, e := faultSetup(t)
	v := vol1(t, actx)
	v.Extra["intent"] = intentUnsettled
	// Completed long ago: past its recovery deadline.
	v.Extra["unsettled_at"] = strconv.FormatInt(time.Now().Add(-time.Hour).UnixNano(), 10)
	saveVolume(actx, v)
	return actx, p, e
}

func wsShow(lease, ack string) fakeAnswer {
	return ok("volume: v1 (query snapshot, not authority to serve)\nreplica: r1\nepoch: 3\nlease state: " + lease + "\nholder: r1@3 (logical replica)\nrecorded ACK: " + ack + "\nhost: unknown\n")
}

// An UNSETTLED volume is placed by observation, and the placement is a
// "settled" record. Red controls: a holder alive but not serving, or gone
// while the workspace lease is still granted, is the third state (reported,
// not healthy), never placed.
func TestUnsettledIsPlacedByObservation(t *testing.T) {
	for name, c := range map[string]struct {
		rules  []fakeRule
		state  string // "" : third state
		pidSet bool
	}{
		"same pid still serving: held": {nil, intentHeld, true},
		"gone, lease expired: not held": {[]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{ok("absent\n")}},
			{match: "ops workspace show", answers: []fakeAnswer{wsShow("expired", "none")}}}, intentNotHeld, false},
		"gone, ACK recorded: not held": {[]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{ok("absent\n")}},
			{match: "ops workspace show", answers: []fakeAnswer{wsShow("granted", "r1@3 HEAD generation 4")}}}, intentNotHeld, false},
		"gone, lease revoking: not held": {[]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{ok("absent\n")}},
			{match: "ops workspace show", answers: []fakeAnswer{wsShow("revoking", "none")}}}, intentNotHeld, false},
		"alive, not serving: third state": {[]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{ok(statusAt(3, false))}}}, "", true},
		"alive, another pid serves: third state": {[]fakeRule{{match: "ss -Hltnp", answers: []fakeAnswer{ok(statusListener("6000"))}},
			{match: "/proc/6000", answers: []fakeAnswer{ok("start 900\n")}}}, "", true},
		"gone, lease granted, no ACK: third state": {[]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{ok("absent\n")}},
			{match: "ops workspace show", answers: []fakeAnswer{wsShow("granted", "none")}}}, "", true},
		"gone, workspace unreadable: third state": {[]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{ok("absent\n")}},
			{match: "ops workspace show", answers: []fakeAnswer{{code: 3}}}}, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := unsettledSetup(t)
			f := healthNode()
			f.rules = append(append(c.rules, fakeRule{match: "/status?volume=v1", answers: []fakeAnswer{ok(statusAt(3, true))}}), f.rules...)
			if c.state == intentNotHeld { // a released volume must not be served
				f.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{{code: 7}}}}, f.rules...)
			}
			out, err := e.healthy(context.Background(), actx, f, 0)
			if err != nil {
				t.Fatal(err)
			}
			v := vol1(t, actx)
			recs := closeRecords(t, actx, p)
			last := recs[len(recs)-1].Result
			var settled []tr.HistoryRecord
			for _, r := range recs {
				if r.Verb == "settled" {
					settled = append(settled, r)
				}
			}
			third, _ := last["third_state"].([]any)
			if c.state == "" {
				if out["healthy"] != "false" || len(third) != 1 || len(settled) != 0 || v.Extra["intent"] != intentUnsettled {
					t.Fatalf("third state not reported: %v, settled %+v, intent %q", last, settled, v.Extra["intent"])
				}
				if w := third[0].(map[string]any); w["volume"] != "v1" || w["why"] == "" {
					t.Errorf("third_state %v", third)
				}
				return
			}
			if out["healthy"] != "true" || len(third) != 0 || len(settled) != 1 || settled[0].Result["state"] != c.state || settled[0].Result["volume"] != "v1" || settled[0].Result["evidence"] == nil {
				t.Fatalf("not settled %s: %v, settled %+v", c.state, last, settled)
			}
			if v.Extra["intent"] != c.state || (v.PID != "") != c.pidSet {
				t.Errorf("state %+v", v)
			}
		})
	}
}

// Of a NOT HELD volume healthy demands only that no holder serves it. Red
// control: one that is served is reported and not healthy.
func TestNotHeldMustNotBeServed(t *testing.T) {
	for _, served := range []bool{false, true} {
		actx, p, e := faultSetup(t)
		v := vol1(t, actx)
		v.PID, v.PIDStart, v.Extra["intent"] = "", "", intentNotHeld
		saveVolume(actx, v)
		f := healthNode()
		a := fakeAnswer{code: 7}
		if served {
			a = ok(statusAt(4, true))
		}
		f.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{a}}}, f.rules...)
		out, _ := e.healthy(context.Background(), actx, f, 0)
		r := healthyRecord(t, actx, p)
		sn, _ := r["served_not_held"].([]any)
		if (out["healthy"] == "true") == served || (len(sn) == 1) != served {
			t.Errorf("served %v: %v", served, r)
		}
	}
}

// Red control: the unit relaunches only the holder of a HELD volume, not of
// an UNSETTLED or NOT HELD one (an unknown stop, then a fence: exit 75).
func TestSuperviseOnlyHeldVolumes(t *testing.T) {
	for _, intent := range []string{intentUnsettled, intentNotHeld, intentHeld} {
		actx, _, e := faultSetup(t)
		exited(t, actx)
		v := vol1(t, actx)
		v.Extra["intent"] = intent
		saveVolume(actx, v)
		f := unitNode(exitAnswer(75, time.Minute))
		if err := e.supervise(context.Background(), actx, f); err != nil {
			t.Fatal(err)
		}
		if f.issued("setsid") != (intent == intentHeld) {
			t.Errorf("intent %s: relaunched %v", intent, f.issued("setsid"))
		}
	}
}

// A fault loop's header carries the unit entry too; a loop without faults
// does not emulate the unit and says nothing.
func TestLoopRunHeaderSaysUnitEmulated(t *testing.T) {
	for _, faults := range []string{"", "0.3"} {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := loopAct("10")
		if faults != "" {
			act.Params["faults"], act.Params["fault_processes"], act.Params["fault_restart_within"] = faults, "blockvolume:0", "3"
		}
		if _, err := v3LoopRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		h := records(t, p)[0]
		u, has := h.Result["unit"].(map[string]any)
		if h.Verb != "loop_header" || has != (faults != "") || (has && (u["emulated"] != true || u["note"] != unitNotEvidence)) {
			t.Errorf("faults %q: header %+v", faults, h.Result)
		}
	}
}

// An UNSETTLED volume in neither consistent state is pending until its
// recovery deadline (product/checks.json: completion + regrant 65 s +
// start_wait 30 s; with a kill of its holder before, max(kill + regrant,
// completion) + start_wait), the third state only after it. Red control: a
// third state reported before the deadline.
func TestUnsettledIsPendingUntilTheRecoveryDeadline(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	old := nowFn
	nowFn = func() time.Time { return now }
	t.Cleanup(func() { nowFn = old })
	ago := func(s int) string { return strconv.FormatInt(now.Add(-time.Duration(s)*time.Second).UnixNano(), 10) }
	for name, c := range map[string]struct {
		end, kill string
		pending   bool
		left      float64
	}{
		"gone, lease granted, +10 s: pending":           {ago(10), "", true, 85},
		"gone, lease granted, +100 s: third state":      {ago(100), "", false, 0},
		"a kill 100 s before, op at -50 s: third state": {ago(50), ago(100), false, 0},
		"a kill 20 s before, op at -10 s: pending":      {ago(10), ago(20), true, 75},
		"a kill after the op does not count":            {ago(10), ago(5), true, 85},
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := faultSetup(t)
			v := vol1(t, actx)
			v.Extra["intent"], v.Extra["unsettled_at"] = intentUnsettled, c.end
			if c.kill != "" {
				v.Extra["killed_at"] = c.kill
			}
			saveVolume(actx, v)
			f := healthNode()
			f.rules = append([]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{ok("absent\n")}},
				{match: "ops workspace show", answers: []fakeAnswer{wsShow("granted", "none")}}}, f.rules...)
			if out, err := e.healthy(context.Background(), actx, f, 0); err != nil || out["healthy"] != "false" {
				t.Fatalf("%v %v", out, err)
			}
			r := healthyRecord(t, actx, p)
			third, _ := r["third_state"].([]any)
			pend, _ := r["unsettled_pending"].([]any)
			if c.pending {
				if len(third) != 0 || len(pend) != 1 {
					t.Fatalf("not pending: %v", r)
				}
				w := pend[0].(map[string]any)
				if w["volume"] != "v1" || w["why"] == "" || w["deadline_in_s"] != c.left {
					t.Errorf("pending %v, want deadline_in_s %v", w, c.left)
				}
			} else if len(third) != 1 || len(pend) != 0 {
				t.Errorf("not third state: %v", r)
			}
		})
	}
	// A kill of the holder records when it completed.
	actx, _, e := faultSetup(t)
	f := (&fakeNode{}).on("kill -KILL", ok("sent "+cmdline(holderArgv))).on("/proc/4242", ok("absent\n"))
	if out, _ := e.kill(context.Background(), actx, f, "blockvolume:0", time.Second); out["value"] != tr.OutcomeOK || vol1(t, actx).Extra["killed_at"] != strconv.FormatInt(now.UnixNano(), 10) {
		t.Errorf("kill completion not recorded: %v %+v", out, vol1(t, actx).Extra)
	}
	// An unknown lifecycle answer records its completion.
	v := &opVolume{Extra: map[string]string{}}
	_, _ = lifecycle(v, intentNotHeld)(map[string]string{"value": tr.OutcomeUnknown}, nil)
	if v.Extra["unsettled_at"] != strconv.FormatInt(now.UnixNano(), 10) {
		t.Errorf("completion not recorded: %+v", v.Extra)
	}
}

// In a run of two builds the unit is read from the build whose holder
// binary bin_dir holds now: the one a relaunch starts. The old build
// before its swap, the new one after, each policy once; never from the
// unset product_src (the first T5 run's defect).
func TestUnitPolicyIsReadFromTheBuildItStarts(t *testing.T) {
	const newSHA = "4bcf29c28f093a0aeebe94f4e4ee32d9b86fbd8b"
	for _, tc := range []struct{ build, src, sha string }{{"/w/bin/old", "/src/old", productSHA}, {"/w/bin/new", "/src/new", newSHA}} {
		actx, _, e := faultSetup(t)
		delete(actx.Vars, unitPolicyVar)
		delete(actx.Vars, "product_src")
		actx.Vars["builds"], actx.Vars["build_srcs"], actx.Vars["bin_dir"] = "/w/bin/old /w/bin/new", "/src/old /src/new", "/w/bin/host"
		f := (&fakeNode{}).
			on("/w/bin/host/blockvolume | cut -c1-64", ok(tc.build+"\n")).
			on("cat "+tc.build+"/product.sha", ok(tc.sha+"\n")).
			on("git -C "+tc.src+" show "+tc.sha+":./deploy/systemd/sw-blockvolume.service", ok(testUnit))
		p, err := loadUnitPolicy(context.Background(), actx, f, e)
		if err != nil || p.Commit != tc.sha || actx.Vars[unitPolicyVar+"@"+tc.build] == "" {
			t.Fatalf("%s: %+v %v", tc.build, p, err)
		}
		if f.issued("cat /w/product.sha") {
			t.Errorf("%s: read the run's single commit file", tc.build)
		}
	}
	// Red: a run of two builds whose checkouts are not named, or whose
	// holder binary is no build's, is refused, never read from product_src.
	for name, vars := range map[string]map[string]string{
		"no build_srcs":      {"builds": "/w/bin/old /w/bin/new", "build_srcs": "", "bin_dir": "/w/bin/host", "product_src": "/src"},
		"one checkout short": {"builds": "/w/bin/old /w/bin/new", "build_srcs": "/src/old", "bin_dir": "/w/bin/host"},
	} {
		actx, _, e := faultSetup(t)
		delete(actx.Vars, unitPolicyVar)
		for k, v := range vars {
			actx.Vars[k] = v
		}
		if _, err := loadUnitPolicy(context.Background(), actx, &fakeNode{}, e); err == nil || !strings.Contains(err.Error(), "build_srcs") {
			t.Errorf("%s: %v", name, err)
		}
	}
	actx, _, e := faultSetup(t)
	delete(actx.Vars, unitPolicyVar)
	actx.Vars["builds"], actx.Vars["build_srcs"], actx.Vars["bin_dir"] = "/w/bin/old /w/bin/new", "/src/old /src/new", "/w/bin/host"
	f := (&fakeNode{}).on("/w/bin/host/blockvolume | cut -c1-64", fakeAnswer{errOut: "no build lists sha256 ab", code: 4})
	if _, err := loadUnitPolicy(context.Background(), actx, f, e); err == nil || !strings.Contains(err.Error(), "is not known") {
		t.Errorf("a binary of no build: %v", err)
	}
}

// The stall watch (r2.562): the restart runs spawn with --stall 5, and a
// stall file spawn wrote makes the restart unknown with the stall named and
// recorded as an observation (verb stall, its facts), whatever spawn
// answered; a stopped process is named harness. Red controls: no stall
// file is the restart as before (ok); an unreadable stall file is unknown.
func TestMasterRestartNamesAStall(t *testing.T) {
	stallFile := "pid=88\nstart=800\nstate=S\nwchan=futex_wait_queue\nstack=unreadable\nsince_reload_ms=5012\nbound_s=5\nsigquit=sent\nlog=/w/log/blockmaster-restart1.log\n"
	run := func(stall fakeAnswer, spawn fakeAnswer) (map[string]string, []tr.HistoryRecord) {
		actx, p, e := faultSetup(t)
		masterKilled(actx)
		f := (&fakeNode{}).
			on("/proc/77", ok("absent\n")).
			on("cat /w/owned", ok(masterLedger), ok(masterLedger+"88 800 blockmaster-restart1\n")).
			on("/own.sh spawn", spawn).
			on("stall_absent", stall).
			on("/proc/88", ok("start 800\n")).
			on("v3ctl resolve", fakeAnswer{out: resolveRefused, code: 1})
		out, err := e.restart(context.Background(), actx, f, "blockmaster", 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if !f.issued("blockmaster-restart1 --stall 5 21003 -- ") {
			t.Errorf("spawn without the stall watch: %v", f.calls)
		}
		return out, closeRecords(t, actx, p)
	}
	find := func(recs []tr.HistoryRecord, verb string) *tr.HistoryRecord {
		for i := range recs {
			if recs[i].Verb == verb && (verb != "restart" || recs[i].Kind == tr.HistoryComplete) {
				return &recs[i]
			}
		}
		return nil
	}
	// A stall, the master then listening (spawn exit 0): unknown, named.
	out, recs := run(ok(stallFile), ok("88\n"))
	c, s := find(recs, "restart"), find(recs, "stall")
	if out["value"] != tr.OutcomeUnknown || c == nil || c.Outcome != tr.OutcomeUnknown || s == nil {
		t.Fatalf("a stall: %v %+v", out, recs)
	}
	if d := fmt.Sprint(c.Result["detail"]); !strings.Contains(d, `stall: blockmaster pid 88 logged "durable authority reload" and no "listen=" for 5012 ms (bound 5 s)`) ||
		!strings.Contains(d, "SIGQUIT sent") || !strings.Contains(d, "/w/log/blockmaster-restart1.log") {
		t.Errorf("detail %q", d)
	}
	if s.Result["pid"] != "88" || s.Result["start"] != "800" || s.Result["wchan"] != "futex_wait_queue" || s.Result["name"] != "blockmaster-restart1" {
		t.Errorf("stall observation %+v", s.Result)
	}
	// A stall after which the master died of its SIGQUIT (spawn failed).
	out, recs = run(ok(stallFile), fakeAnswer{code: 1, errOut: "m0-own: blockmaster-restart1 (pid 88) exited before it listened"})
	if c := find(recs, "restart"); out["value"] != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(c.Result["detail"]), "stall: ") ||
		!strings.Contains(fmt.Sprint(c.Result["detail"]), "spawn exit 1") {
		t.Errorf("a stall, then the spawn failed: %v %+v", out, c)
	}
	// A stopped process: the state recorded, no attribution (the class is
	// the checker's alone, the architect's P2-4 ruling); a catch's recorded
	// STOP of it is named as a fact.
	out, recs = run(ok(strings.Replace(stallFile, "state=S", "state=T\ncatch_stop=4321@555", 1)), ok("88\n"))
	if c := find(recs, "restart"); !strings.Contains(fmt.Sprint(c.Result["detail"]), "state T, wchan futex_wait_queue; SIGQUIT sent") ||
		!strings.Contains(fmt.Sprint(c.Result["detail"]), "a STOP of it recorded by this run's catch 4321@555") || strings.Contains(fmt.Sprint(c.Result["detail"]), "harness") {
		t.Errorf("a stopped process: %+v", c)
	}
	if s := find(recs, "stall"); s == nil || s.Result["harness"] != nil {
		t.Errorf("the stall observation carries an attribution: %+v", s)
	}
	// Review P1 (6102529045): recorded before the signal. A stall file
	// still pending (the update after the signal failed) is unknown and says
	// the signal may have gone; a stall spawn could not record (no signal)
	// is unknown, "stall not recorded".
	out, recs = run(ok(strings.Replace(stallFile, "sigquit=sent", "sigquit=pending", 1)), ok("88\n"))
	if c := find(recs, "restart"); out["value"] != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(c.Result["detail"]), "the SIGQUIT's result was not recorded") {
		t.Errorf("a pending stall: %v %+v", out, c)
	}
	out, recs = run(ok("stall_absent=1\n"), fakeAnswer{code: 1, errOut: "m0-own: blockmaster-restart1 (pid 88): stall not recorded (/w/log/blockmaster-restart1.88.stall): no SIGQUIT sent"})
	if c := find(recs, "restart"); out["value"] != tr.OutcomeUnknown || !strings.HasPrefix(fmt.Sprint(c.Result["detail"]), "stall not recorded: spawn exit 1") {
		t.Errorf("a stall not recorded: %v %+v", out, c)
	}
	// Review P1 (6102529045): an inaccessible lookup (the log directory
	// not listable, the file unreadable) is unknown, never "no stall".
	out, recs = run(ok("stall_lookup=unreadable\n"), ok("88\n"))
	if c := find(recs, "restart"); out["value"] != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(c.Result["detail"]), "the stall lookup is unreadable") {
		t.Errorf("an inaccessible lookup: %v %+v", out, c)
	}
	// Red: no stall file: the restart as before.
	if out, _ := run(ok("stall_absent=1\n"), ok("88\n")); out["value"] != tr.OutcomeOK {
		t.Errorf("no stall: %v", out)
	}
	// Red: the stall file unreadable: unknown, never ok.
	out, recs = run(fakeAnswer{code: 1, errOut: "cat: permission denied"}, ok("88\n"))
	if c := find(recs, "restart"); out["value"] != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(c.Result["detail"]), "is unreadable") {
		t.Errorf("an unreadable stall file: %v %+v", out, c)
	}
}

// The stall lookup in a real shell: absent only when the directory lists
// and the file is not in it; the file's content when it is; a directory
// that cannot be listed (here: missing, as an unsearchable parent is) is
// unreadable, never absent (a plain [ -e ] answered absent there).
func TestStallLookupCertifiesAbsenceOnlyFromAListing(t *testing.T) {
	sh, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	// Each lookup is bounded: a hung shell is killed at 30 s (and its pipes
	// closed 5 s after), never hanging the test.
	look := func(d, b string) map[string]string {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, sh, "-c", stallLookupCmd(filepath.ToSlash(d), b))
		cmd.WaitDelay = 5 * time.Second
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("lookup: %v %s", err, out)
		}
		return killStartFacts(string(out))
	}
	if f := look(dir, "m.1.stall"); f["stall_absent"] != "1" || len(f) != 1 {
		t.Errorf("absent: %v", f)
	}
	if err := os.WriteFile(filepath.Join(dir, "m.1.stall"), []byte("pid=1\nsigquit=sent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f := look(dir, "m.1.stall"); f["pid"] != "1" || f["sigquit"] != "sent" {
		t.Errorf("present: %v", f)
	}
	if f := look(filepath.Join(dir, "no-such-dir"), "m.1.stall"); f["stall_lookup"] != "unreadable" {
		t.Errorf("an unlistable directory: %v", f)
	}
}

// The stall observation carries goroutine 1's header and top frames from
// the master's SIGQUIT dump (the architect's ruling: a product finding
// candidate names them, so a reader starts from the stack). The dump block
// is the LAST "goroutine 1 [" block of the log; the frames are "function
// at file:line" without the +0x offsets.
func TestStallRecordsTheMainGoroutinesTopFrames(t *testing.T) {
	dump := "SIGQUIT: quit\nPC=0x46e2a1 m=0 sigcode=0\n\ngoroutine 7 [running]:\nruntime.x()\n\t/go/src/runtime/x.go:1 +0x1\n\n" +
		"goroutine 1 [select, 2 minutes]:\nmain.main()\n\t/src/cmd/blockmaster/main.go:212 +0x5a5\n" +
		"github.com/x/core/host/master.(*Host).Start(0xc000123456)\n\t/src/core/host/master/host.go:380 +0x1f\n" +
		"created by main.init\n\t/src/cmd/blockmaster/init.go:9 +0x2\n\ngoroutine 9 [IO wait]:\nnet.x()\n\t/go/src/net/x.go:2 +0x3\n"
	header, frames := parseGoroutineOne("goroutine 1 [select, 2 minutes]:\nmain.main()\n\t/src/cmd/blockmaster/main.go:212 +0x5a5\n" +
		"github.com/x/core/host/master.(*Host).Start(0xc000123456)\n\t/src/core/host/master/host.go:380 +0x1f\n" +
		"created by main.init\n\t/src/cmd/blockmaster/init.go:9 +0x2\n\n")
	want := []string{"main.main() at /src/cmd/blockmaster/main.go:212", "github.com/x/core/host/master.(*Host).Start(0xc000123456) at /src/core/host/master/host.go:380"}
	if header != "goroutine 1 [select, 2 minutes]" || !slices.Equal(frames, want) {
		t.Fatalf("parsed %q %q", header, frames)
	}
	if h, f := parseGoroutineOne("no dump here\n"); h != "" || len(f) != 0 {
		t.Errorf("no dump: %q %q", h, f)
	}
	// Review P2 (6102802374): the runtime's system traceback header form.
	if h, f := parseGoroutineOne("goroutine 1 gp=0xc000002380 m=nil [select]:\nmain.main()\n\t/src/cmd/blockmaster/main.go:212 +0x5a5\n\n"); h != "goroutine 1 gp=0xc000002380 m=nil [select]" || len(f) != 1 || f[0] != want[0] {
		t.Errorf("the gp= header: %q %q", h, f)
	}
	// The block extracted from a real log by the shell: the last dump's.
	if sh, err := exec.LookPath("bash"); err == nil {
		lg := filepath.Join(t.TempDir(), "m.log")
		if err := os.WriteFile(lg, []byte("durable authority reload: 1 records\n"+strings.Replace(dump, "select, 2 minutes", "select, 1 minutes", 1)+"later\n"+dump), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, sh, "-c", goroutineOneCmd(filepath.ToSlash(lg)))
		cmd.WaitDelay = 5 * time.Second
		out, err := cmd.Output()
		if h, f := parseGoroutineOne(string(out)); err != nil || h != "goroutine 1 [select, 2 minutes]" || !slices.Equal(f, want) {
			t.Errorf("from the log: %q %q (%v)\n%s", h, f, err, out)
		}
	}
	// Review 6102839348 (follow-up): the REAL command with a reader that
	// fails after the -r test answers dump_error=read_failed, not frames.
	if sh, err := exec.LookPath("bash"); err == nil {
		stub := t.TempDir()
		if err := os.WriteFile(filepath.Join(stub, "awk"), []byte("#!/bin/sh\nprintf 'goroutine 1 [select]:\\nmain.main()\\n'\nexit 2\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		lg := filepath.Join(t.TempDir(), "m.log")
		_ = os.WriteFile(lg, []byte(dump), 0o644)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, sh, "-c", goroutineOneCmd(filepath.ToSlash(lg)))
		cmd.Env = append(os.Environ(), "PATH="+filepath.ToSlash(stub)+":"+os.Getenv("PATH"))
		cmd.WaitDelay = 5 * time.Second
		out, err := cmd.Output()
		if h, f := parseGoroutineOne(string(out)); err != nil || !strings.Contains(string(out), "dump_error=read_failed") || h != "" || len(f) != 0 {
			t.Errorf("a failing reader: %q %q %q (%v)", out, h, f, err)
		}
	}
	// Through the restart: the stall observation holds them.
	actx, p, e := faultSetup(t)
	masterKilled(actx)
	stall := "pid=88\nstart=800\nstate=S\nwchan=futex\nstack=unreadable\nsince_reload_ms=5012\nbound_s=5\nsigquit=sent\nlog=/w/log/blockmaster-restart1.log\n"
	f := (&fakeNode{}).
		on("/proc/77", ok("absent\n")).
		on("cat /w/owned", ok(masterLedger), ok(masterLedger+"88 800 blockmaster-restart1\n")).
		on("/own.sh spawn", ok("88\n")).
		on("stall_absent", ok(stall)).
		on("goroutine 1", ok(dump[strings.Index(dump, "goroutine 1 ["):strings.Index(dump, "goroutine 9")])).
		on("/proc/88", ok("start 800\n")).
		on("v3ctl resolve", fakeAnswer{out: resolveRefused, code: 1})
	if out, err := e.restart(context.Background(), actx, f, "blockmaster", 2*time.Second); err != nil || out["value"] != tr.OutcomeUnknown {
		t.Fatalf("%v %v", out, err)
	}
	var seen bool
	for _, r := range closeRecords(t, actx, p) {
		if r.Verb == "stall" {
			got, _ := r.Result["dump_frames"].([]any)
			if r.Result["dump_header"] != "goroutine 1 [select, 2 minutes]" || len(got) != 2 || got[0] != want[0] || r.Result["dump_error"] != nil {
				t.Errorf("stall observation %+v", r.Result)
			}
			seen = true
		}
	}
	if !seen {
		t.Fatal("no stall observation")
	}
	// Review P2 (6102802374): a failed or cut extraction, and an unreadable
	// log, are recorded as dump_error, never as an empty dump.
	for name, c := range map[string]struct {
		ans  fakeAnswer
		want string
	}{
		"failed":      {fakeAnswer{code: 124, errOut: "timeout"}, "the extraction failed (exit 124)"},
		"unreadable":  {ok("dump_error=unreadable\n"), "is unreadable"},
		"read failed": {ok("dump_error=read_failed\n"), "reading the log /w/log/blockmaster-restart1.log failed"},
		"no dump":     {ok(""), "no goroutine 1 in the log"},
	} {
		actx, p, e := faultSetup(t)
		masterKilled(actx)
		f := (&fakeNode{}).
			on("/proc/77", ok("absent\n")).
			on("cat /w/owned", ok(masterLedger), ok(masterLedger+"88 800 blockmaster-restart1\n")).
			on("/own.sh spawn", ok("88\n")).
			on("stall_absent", ok(stall)).
			on("goroutine 1", c.ans).
			on("/proc/88", ok("start 800\n")).
			on("v3ctl resolve", fakeAnswer{out: resolveRefused, code: 1})
		if _, err := e.restart(context.Background(), actx, f, "blockmaster", 2*time.Second); err != nil {
			t.Fatal(err)
		}
		for _, r := range closeRecords(t, actx, p) {
			if r.Verb == "stall" && !strings.Contains(fmt.Sprint(r.Result["dump_error"]), c.want) {
				t.Errorf("%s: dump_error %v", name, r.Result["dump_error"])
			}
		}
	}
}

// In a run with the T8 topology the healthy look also records, after its
// healthy record, one serving observation per held volume from the same
// look: verb serving on the volume, {host, serving, pid, start, look} (the
// shape of v3_op_observe's serving part), host the current host's label
// (host0 in the cut namespace, host1 in the root one), pid and start the
// process on its status listener. A holder restarted behind the runner's
// back is named by its new identity; with no single process on the
// listener, serving false and no pid; a status that does not serve,
// serving false with the pid. A single look records them too. Without the
// topology nothing but the healthy record is written (the tests above).
// The look is typed (result.look), one value per case through the fake
// product: named (a bracketed identity, the status read answered, serving
// or not); nothing_listening (both listener reads succeed and list nothing
// on the port); could_not_look (two processes, the owner replaced across
// the read, the listener read failing, a listener ss names no process for,
// the status read failing under a named owner). Only could_not_look
// carries serving_error.
func TestHealthyLookRecordsTheServingObservations(t *testing.T) {
	look := func(f *fakeNode, netns string, single bool) map[string]any {
		t.Helper()
		actx, p, e := faultSetup(t)
		actx.Vars[cutSpecVar] = "cut-x"
		v, err := loadVolume(actx, "v1")
		if err != nil {
			t.Fatal(err)
		}
		v.Hosts[v.Cur].Netns = netns
		saveVolume(actx, v)
		if single {
			_, err = e.singleLook(context.Background(), actx, f)
		} else {
			_, err = e.healthy(context.Background(), actx, f, 0)
		}
		if err != nil {
			t.Fatal(err)
		}
		recs := closeRecords(t, actx, p)
		if len(recs) != 2 || recs[0].Verb != "healthy" || recs[1].Kind != tr.HistoryObserve || recs[1].Verb != servingVerb ||
			recs[1].Volume != "v1" || recs[1].Client != "runner" || recs[1].FromNs > recs[1].MonoNs {
			t.Fatalf("records %+v", recs)
		}
		_, why := recs[1].Result["serving_error"]
		_, reason := recs[1].Result[servingLookReasonField]
		cnl := recs[1].Result[servingLookField] == lookCouldNotLook
		if why != cnl || reason != cnl || len(recs[1].Result) != 5 && !(cnl && len(recs[1].Result) == 7 && recs[1].Result["serving"] == false) {
			t.Fatalf("the serving observation's fields %v (host, serving, pid, start, look; look_reason and serving_error only beside could_not_look)", recs[1].Result)
		}
		return recs[1].Result
	}
	want := func(name string, got map[string]any, host string, serving bool, pid any, start any, reason ...string) {
		t.Helper()
		look, why := lookNamed, any(nil)
		if pid == nil {
			look, why = lookCouldNotLook, reason[0]
		}
		if got["host"] != host || got["serving"] != serving || got["pid"] != pid || got["start"] != start || got[servingLookField] != look ||
			got[servingLookReasonField] != why {
			t.Errorf("%s: %v, want host %s serving %v pid %v start %v look %s look_reason %v", name, got, host, serving, pid, start, look, why)
		}
	}
	want("root namespace", look(healthNode(), "", false), "host1", true, float64(4242), "100")
	want("cut namespace", look(healthNode(), "cut-x", false), "host0", true, float64(4242), "100")
	want("single look", look(healthNode(), "cut-x", true), "host0", true, float64(4242), "100")
	f := healthNode()
	f.rules = append([]fakeRule{
		{match: "ss -Hltnp", answers: []fakeAnswer{ok(statusListener("6000"))}},
		{match: "/proc/6000", answers: []fakeAnswer{ok("start 900\n")}},
	}, f.rules...)
	want("restarted holder", look(f, "cut-x", false), "host0", true, float64(6000), "900")
	f = healthNode()
	f.rules = append([]fakeRule{{match: "ss -Hltnp", answers: []fakeAnswer{ok(statusListener("6000") + "\n" + statusListener("6001"))}}}, f.rules...)
	got := look(f, "cut-x", false)
	want("two processes on the listener", got, "host0", false, nil, nil, reasonOwnerMultiple)
	if why, _ := got["serving_error"].(string); !strings.Contains(why, "owner before the status read") {
		t.Errorf("two processes: serving_error %q", why)
	}
	// The identity is bracketed: the holder replaced between the owner
	// read before the status read and the one after it gives serving false
	// with no identity, naming why (never serving true under the new one).
	f = healthNode()
	f.rules = append([]fakeRule{
		{match: "ss -Hltnp", answers: []fakeAnswer{ok(statusListener("4242")), ok(statusListener("6000"))}},
		{match: "/proc/6000", answers: []fakeAnswer{ok("start 900\n")}},
	}, f.rules...)
	got = look(f, "cut-x", false)
	want("replaced across the status read", got, "host0", false, nil, nil, reasonOwnerChanged)
	if why, _ := got["serving_error"].(string); !strings.Contains(why, "changed owner across the status read: pid 4242 start 100 before, pid 6000 start 900 after") {
		t.Errorf("replaced: serving_error %q", why)
	}
	f = healthNode()
	f.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{ok(statusAt(3, false))}}}, f.rules...)
	want("not serving", look(f, "cut-x", false), "host0", false, float64(4242), "100")
	// Nothing on the port, both listener reads answering: nothing_listening,
	// no serving_error (a fact, not a failure to look).
	f = healthNode()
	f.rules = append([]fakeRule{{match: "ss -Hltnp", answers: []fakeAnswer{ok("")}}}, f.rules...)
	got = look(f, "cut-x", false)
	if got["serving"] != false || got["pid"] != nil || got["start"] != nil || got[servingLookField] != lookNothingListening || got["serving_error"] != nil {
		t.Errorf("nothing listening: %v", got)
	}
	// Nothing before, a process after (it started across the read): could_not_look.
	f = healthNode()
	f.rules = append([]fakeRule{{match: "ss -Hltnp", answers: []fakeAnswer{ok(""), ok(statusListener("4242"))}}}, f.rules...)
	want("a listener appearing across the read", look(f, "cut-x", false), "host0", false, nil, nil, reasonOwnerChanged)
	// The listener read failing, a listener ss names no process for, the
	// status read failing under the named owner: could_not_look.
	f = healthNode()
	f.rules = append([]fakeRule{{match: "ss -Hltnp", answers: []fakeAnswer{{errOut: "ss: permission denied", code: 1}}}}, f.rules...)
	want("the listener read failing", look(f, "cut-x", false), "host0", false, nil, nil, reasonOwnerReadFailed)
	f = healthNode()
	f.rules = append([]fakeRule{{match: "ss -Hltnp", answers: []fakeAnswer{ok("LISTEN 0 4096 127.0.0.1:21012 0.0.0.0:*")}}}, f.rules...)
	want("an owner ss cannot name", look(f, "cut-x", false), "host0", false, nil, nil, reasonOwnerUnnamed)
	f = healthNode()
	f.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{{errOut: "curl: (7) refused", code: 7}}}}, f.rules...)
	got = look(f, "cut-x", false)
	want("the status read failing under its owner", got, "host0", false, nil, nil, reasonStatusFailed)
	if why, _ := got["serving_error"].(string); !strings.Contains(why, "the status read failed under pid 4242 start 100") {
		t.Errorf("status read failing: serving_error %q", why)
	}
	// The owner's /proc entry: unreadable is the runner's (owner_read_failed);
	// the listed owner gone before its start time was read is the owner
	// changing (owner_changed).
	f = healthNode()
	f.rules = append([]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{{errOut: "cat: permission denied", code: 3}}}}, f.rules...)
	want("the owner's /proc entry unreadable", look(f, "cut-x", false), "host0", false, nil, nil, reasonOwnerReadFailed)
	f = healthNode()
	f.rules = append([]fakeRule{{match: "/proc/4242", answers: []fakeAnswer{ok("start 100\n"), ok("absent\n")}}}, f.rules...)
	want("the owner gone at its start-time read", look(f, "cut-x", false), "host0", false, nil, nil, reasonOwnerChanged)
}

// The serving observation is the shape v3_op_observe's serving part
// declares (product/actions.json: its read's schema and fields), under
// the names checks.json net_cut gives NH (host_field, serving_field): one
// shape for the scenario's look and the healthy look's.
func TestServingObservationIsTheObservePartsShape(t *testing.T) {
	var d struct {
		Actions []struct {
			Action string `json:"action"`
			Steps  []struct {
				Name string `json:"name"`
				Read struct {
					Schema map[string]any `json:"schema"`
				} `json:"read"`
			} `json:"steps"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(actionsJSON, &d); err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	for _, a := range d.Actions {
		for _, s := range a.Steps {
			if a.Action == "v3_op_observe" && s.Name == "serving" {
				schema = s.Read.Schema
			}
		}
	}
	if schema == nil {
		t.Fatal("v3_op_observe declares no serving part")
	}
	var c struct {
		NetCut struct {
			Host0        string   `json:"host0"`
			Host1        string   `json:"host1"`
			HostField    string   `json:"host_field"`
			ServingField string   `json:"serving_field"`
			LookField    string   `json:"look_field"`
			LookExercise []string `json:"look_exercises"`
			LookCouldNot string   `json:"look_could_not"`
			ReasonField  string   `json:"look_reason_field"`
			RunnerBlind  []string `json:"look_runner_blind"`
		} `json:"net_cut"`
	}
	if err := json.Unmarshal(checksJSON, &c); err != nil {
		t.Fatal(err)
	}
	got := servingObservation("host0", true, map[string]any{"pid": 7, "start": "9"})
	keys := []string{}
	for k := range got {
		keys = append(keys, k)
		if _, ok := schema[k]; !ok {
			t.Errorf("field %q is not in the observe part's schema %v", k, schema)
		}
	}
	// look_reason is set only beside could_not_look: the schema is the
	// named observation's fields and it.
	if _, ok := schema[servingLookReasonField]; !ok || len(keys)+1 != len(schema) {
		t.Errorf("fields %v and %s, the observe part's %v", keys, servingLookReasonField, schema)
	}
	// The unnamed observation's why is the observe part's error field.
	if !strings.Contains(string(actionsJSON), `"serving_error": "serving: `) {
		t.Error("the observe part names no serving_error")
	}
	if _, ok := got[c.NetCut.HostField]; !ok || c.NetCut.HostField != "host" {
		t.Errorf("checks.json host_field %q", c.NetCut.HostField)
	}
	if _, ok := got[c.NetCut.ServingField]; !ok || c.NetCut.ServingField != "serving" {
		t.Errorf("checks.json serving_field %q", c.NetCut.ServingField)
	}
	// The typed look: one field and one vocabulary for the runner's looks,
	// the observe part (its schema above) and NH (checks.json look_field and
	// look_exercises: named and nothing_listening, never could_not_look), each
	// value documented in actions.json.
	if c.NetCut.LookField != servingLookField || !slices.Equal(c.NetCut.LookExercise, []string{lookNamed, lookNothingListening}) {
		t.Errorf("checks.json look_field %q, look_exercises %v", c.NetCut.LookField, c.NetCut.LookExercise)
	}
	for _, v := range []string{lookNamed, lookNothingListening, lookCouldNotLook} {
		if !strings.Contains(string(actionsJSON), v+" (") {
			t.Errorf("actions.json does not document the look %q", v)
		}
	}
	// The could_not_look causes (look_reason): five values, each documented
	// in actions.json; checks.json names the field, could_not_look, and the
	// two that mean the runner did not see (V2 coverage: owner_read_failed,
	// owner_unnamed), never owner_multiple (two named processes: seen, the
	// product's, V2's strict failure with owner_changed and status_failed).
	if c.NetCut.LookCouldNot != lookCouldNotLook || c.NetCut.ReasonField != servingLookReasonField ||
		!slices.Equal(c.NetCut.RunnerBlind, []string{reasonOwnerReadFailed, reasonOwnerUnnamed}) {
		t.Errorf("checks.json look_could_not %q, look_reason_field %q, look_runner_blind %v", c.NetCut.LookCouldNot, c.NetCut.ReasonField, c.NetCut.RunnerBlind)
	}
	for _, v := range []string{reasonOwnerChanged, reasonStatusFailed, reasonOwnerReadFailed, reasonOwnerUnnamed, reasonOwnerMultiple} {
		if !strings.Contains(string(actionsJSON), v+" (") {
			t.Errorf("actions.json does not document the look_reason %q", v)
		}
	}
	if c.NetCut.Host0 != "host0" || c.NetCut.Host1 != "host1" {
		t.Errorf("checks.json hosts %q %q: hostLabel's names", c.NetCut.Host0, c.NetCut.Host1)
	}
}

// The look inside a cut's fence hold records the serving observation of
// each held volume on a host the cut leaves (host 1, the root namespace)
// from its status answer and its listener alone: no supervision (the
// owned ledger, the master), no healthy look, no restart; nothing is ever
// sent to the cut host (host 0, the namespace). A held volume whose holder
// is cut off is asked of host 1 at its status address there (NH V3, the
// one-holder rule), recorded with host host1; with no address there,
// nothing is asked and a note says why.
func TestCutLookReadsOnlyTheHostsTheCutLeaves(t *testing.T) {
	look := func(netns string, rules ...fakeRule) ([]tr.HistoryRecord, []string) {
		t.Helper()
		actx, p, _ := faultSetup(t)
		actx.Vars[cutSpecVar] = "cut-x"
		v, err := loadVolume(actx, "v1")
		if err != nil {
			t.Fatal(err)
		}
		v.Hosts[v.Cur].Netns = netns
		saveVolume(actx, v)
		f := healthNode()
		f.rules = append(rules, f.rules...)
		if err := cutLook(context.Background(), actx, f, "host0"); err != nil {
			t.Fatal(err)
		}
		return closeRecords(t, actx, p), f.calls
	}
	recs, calls := look("")
	if len(recs) != 1 || recs[0].Verb != servingVerb || recs[0].Volume != "v1" || recs[0].Result["host"] != "host1" ||
		recs[0].Result["serving"] != true || recs[0].Result["pid"] != float64(4242) {
		t.Fatalf("host 1's look: %+v", recs)
	}
	for _, c := range calls {
		if strings.Contains(c, "/w/owned") || strings.Contains(c, "v3ctl") || strings.Contains(c, "/proc/77") || strings.Contains(c, "spawn") {
			t.Errorf("the cut look ran %q (only the status answer and the listener)", c)
		}
	}
	// A volume on the cut host with no address on host 1 (one host only):
	// nothing is read anywhere, a note names the pair not asked. (Before
	// the one-holder rule this case recorded nothing at all.)
	recs, calls = look("cut-x")
	if len(calls) != 0 || len(recs) != 1 || recs[0].Verb != cutLookNoteVerb || recs[0].Volume != "v1" ||
		recs[0].Result["asked_host"] != "host1" || recs[0].Result["holder_host"] != "host0" || recs[0].Result["host"] != nil ||
		!strings.Contains(fmt.Sprint(recs[0].Result["why"]), "no status address on host1") {
		t.Fatalf("a cut-off volume with no address on host 1: %+v %q", recs, calls)
	}
	// Its identity is bracketed too (servingLook): replaced across the
	// status read, serving false and no pid.
	recs, _ = look("", fakeRule{match: "ss -Hltnp", answers: []fakeAnswer{ok(statusListener("4242")), ok(statusListener("6000"))}},
		fakeRule{match: "/proc/6000", answers: []fakeAnswer{ok("start 900\n")}})
	if len(recs) != 1 || recs[0].Result["serving"] != false || recs[0].Result["pid"] != nil || recs[0].Result["serving_error"] == nil {
		t.Fatalf("replaced across the status read: %+v", recs)
	}
}

// The one-holder look (NH V3): a held volume whose holder is cut off (its
// current host 0, in the namespace) is asked of host 1 at its own status
// address there (its move target's, 127.0.0.1:21016) through the same
// bracketed serving look, recorded with host host1; every command runs on
// host 1 (none in the namespace, none on host 0's status address). With
// no process on that listener (both listener reads answering with nothing
// on the port) the answer is look nothing_listening: serving false, no
// identity, no serving_error (V3 counts it as exercised). A second holder
// there serving v1 is recorded as host 1 serving, look named, with its pid
// and start: the record V3 FAILS. Replaced across the status read: look
// could_not_look (V3 counts it as nothing).
func TestCutLookAsksTheHostsTheCutLeavesOfACutOffVolume(t *testing.T) {
	intent := intentHeld
	look := func(rules ...fakeRule) ([]tr.HistoryRecord, []string) {
		t.Helper()
		actx, p, _ := faultSetup(t)
		actx.Vars[cutSpecVar] = "cut-x"
		v := vol1(t, actx)
		v.Hosts[0].Netns = "cut-x"
		v.Extra["intent"] = intent
		v.Hosts = append(v.Hosts, vsHost{Server: "b-v1", Data: "127.0.0.1:21014", Ctrl: "127.0.0.1:21015", Status: "127.0.0.1:21016", NVMe: "127.0.0.1:21017"})
		saveVolume(actx, v)
		f := healthNode()
		f.rules = append(rules, f.rules...)
		if err := cutLook(context.Background(), actx, f, "host0"); err != nil {
			t.Fatal(err)
		}
		return closeRecords(t, actx, p), f.calls
	}
	recs, calls := look()
	if len(recs) != 1 || recs[0].Verb != servingVerb || recs[0].Volume != "v1" || recs[0].Result["host"] != "host1" ||
		recs[0].Result["serving"] != false || recs[0].Result["pid"] != nil || recs[0].Result[servingLookField] != lookNothingListening || recs[0].Result["serving_error"] != nil {
		t.Fatalf("host 1 asked of the cut-off v1, no process there: %+v", recs)
	}
	asked := false
	for _, c := range calls {
		if strings.Contains(c, "cut-x") || strings.Contains(c, "netns") || strings.Contains(c, "21012") {
			t.Errorf("the cut look reached the cut host: %q", c)
		}
		if strings.Contains(c, "/w/owned") || strings.Contains(c, "v3ctl") || strings.Contains(c, "spawn") {
			t.Errorf("the cut look ran %q (only the status answer and the listener)", c)
		}
		asked = asked || strings.Contains(c, "127.0.0.1:21016/status?volume=v1")
	}
	if !asked {
		t.Fatalf("host 1's status address for v1 not read: %q", calls)
	}
	second := "LISTEN 0 4096 127.0.0.1:21016 0.0.0.0:* users:((\"blockvolume\",pid=5151,fd=9))"
	start800 := fakeRule{match: "/proc/5151", answers: []fakeAnswer{ok("start 800\n")}}
	recs, _ = look(fakeRule{match: "ss -Hltnp", answers: []fakeAnswer{ok(second)}}, start800)
	if len(recs) != 1 || recs[0].Result["host"] != "host1" || recs[0].Result["serving"] != true || recs[0].Result["pid"] != float64(5151) || recs[0].Result["start"] != "800" ||
		recs[0].Result[servingLookField] != lookNamed {
		t.Fatalf("a second holder on host 1 serving v1: %+v", recs)
	}
	// Bracketed: replaced across the status read, unnamed.
	recs, _ = look(fakeRule{match: "ss -Hltnp", answers: []fakeAnswer{ok(second), ok(statusListener("6000"))}}, start800)
	if len(recs) != 1 || recs[0].Result["serving"] != false || recs[0].Result["pid"] != nil || recs[0].Result["serving_error"] == nil ||
		recs[0].Result[servingLookField] != lookCouldNotLook || recs[0].Result[servingLookReasonField] != reasonOwnerChanged {
		t.Fatalf("replaced across the status read: %+v", recs)
	}
	// An unsettled volume on the cut host (its holder not known): not
	// asked, no command run; a note says so (NH counts it). A not-held one:
	// nothing at all.
	intent = intentUnsettled
	recs, calls = look()
	if len(calls) != 0 || len(recs) != 1 || recs[0].Verb != cutLookNoteVerb || recs[0].Volume != "v1" ||
		recs[0].Result["intent"] != intentUnsettled || recs[0].Result["holder_host"] != "host0" || recs[0].Result["host"] != nil {
		t.Fatalf("an unsettled volume on the cut host: %+v %q", recs, calls)
	}
	intent = intentNotHeld
	if recs, calls = look(); len(calls) != 0 || len(recs) != 0 {
		t.Fatalf("a not-held volume on the cut host: %+v %q", recs, calls)
	}
}

func TestSuperviseDoesNotReadAnUnconfiguredLastExitFile(t *testing.T) {
	argv := append(slices.Clone(holderArgv), "--durable-root", "/r/root/a-v1")
	file := lastExitFile(argv)
	if want := "/r/root/a-v1/.last-exit-"; !strings.HasPrefix(file, want) || len(file) != len(want)+32+len(".json") {
		t.Fatalf("lastExitFile %q, want %s<32 hex>.json (the product's sha256(volume id)[:16])", file, want)
	}
	// No durable root: the product writes no record file, and none is read.
	actx, p, e := faultSetup(t)
	exited(t, actx)
	f := unitNode(exitAnswer(75, 10*time.Second))
	if err := e.supervise(context.Background(), actx, f); err != nil {
		t.Fatal(err)
	}
	if f.issued(".last-exit-") {
		t.Error("a record file was read for a holder with no durable root")
	}
	us := unitRecords(closeRecords(t, actx, p))
	if len(us) != 1 || us[0].Result["reason"] != nil || us[0].Result["reason_state"] != "unproven" {
		t.Fatalf("unit records %+v", us)
	}
}

// With the holder on a slot node, supervise reads its exit and relaunches
// it on that node, never on the step's node.
func TestSuperviseRelaunchesOnTheSlotsNode(t *testing.T) {
	actx, _, e := faultSetup(t)
	exited(t, actx)
	v := vol1(t, actx)
	v.Hosts[v.Cur].Node = "h2"
	saveVolume(actx, v)
	slot := unitNode(exitAnswer(75, 10*time.Second))
	step := &fakeNode{}
	old := opNode
	opNode = func(_ *tr.ActionContext, name string) (runner, error) {
		if name == "h2" {
			return slot, nil
		}
		return nil, fmt.Errorf("node %q", name)
	}
	defer func() { opNode = old }()
	if err := e.supervise(context.Background(), actx, step); err != nil {
		t.Fatal(err)
	}
	if v := vol1(t, actx); v.PID != "5555" || !slot.issued("' sh "+strings.Join(quoteAll(holderArgv), " ")+" >/dev/null") {
		t.Fatalf("not relaunched on the slot's node: pid %q", v.PID)
	}
	for _, c := range step.calls {
		if strings.Contains(c, "4242") || strings.Contains(c, oldExit) || strings.Contains(c, "setsid") {
			t.Fatalf("the step's node read or launched the holder: %q", c)
		}
	}
}

// Holders that are units are read on the step's node: with a slot node the
// supervision refuses instead of reading another host's units.
func TestSuperviseRefusesUnitsOnSlotNodes(t *testing.T) {
	actx, _, e := faultSetup(t)
	v := vol1(t, actx)
	v.Hosts[0].Node = "h2"
	saveVolume(actx, v)
	actx.Vars["holder_unit"] = "true"
	step := &fakeNode{}
	if err := e.supervise(context.Background(), actx, step); err == nil || !strings.Contains(err.Error(), "slot_nodes") || len(step.calls) != 0 {
		t.Fatalf("err %v, step calls %q", err, step.calls)
	}
}

// settle reads the holder's pid and its status on the same node, the
// holder's slot node: a holder alive and serving on slot b is HELD even
// when the step's node has no such pid and the workspace shows the lease
// revoking (which, read on the step's node, would place it NOT HELD).
func TestSettleReadsTheHolderOnItsSlotNode(t *testing.T) {
	actx, _, e := unsettledSetup(t)
	v := vol1(t, actx)
	v.Hosts[v.Cur].Node = "h2"
	saveVolume(actx, v)
	slot := healthNode()
	slot.rules = append([]fakeRule{{match: "/status?volume=v1", answers: []fakeAnswer{ok(statusAt(3, true))}}}, slot.rules...)
	step := (&fakeNode{}).on("/proc/4242", ok("absent\n")).on("ops workspace show", wsShow("revoking", "none"))
	old := opNode
	opNode = func(_ *tr.ActionContext, name string) (runner, error) {
		if name == "h2" {
			return slot, nil
		}
		return nil, fmt.Errorf("node %q", name)
	}
	defer func() { opNode = old }()
	state, _, why := e.settle(context.Background(), actx, step, vol1(t, actx))
	if state != intentHeld {
		t.Fatalf("settle: %q (%s), want held: the holder serves on its slot node", state, why)
	}
	for _, c := range step.calls {
		if strings.Contains(c, "/proc/4242") {
			t.Fatalf("the holder's pid was read on the step's node: %q", c)
		}
	}
}

// Go-side holder readers that are not routed, and the random and loop runs,
// refuse with slot_nodes rather than read another host; without slot nodes
// they run.
func TestUnroutedReadersRefuseOnSlotNodes(t *testing.T) {
	r := tr.NewRegistry()
	r.AllowMutating = true
	RegisterPack(r)
	handler := func(name string) tr.ActionHandler {
		h, err := r.Get(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return h
	}
	actx, _, _ := faultSetup(t)
	v := vol1(t, actx)
	v.Hosts[0].Node = "h2"
	saveVolume(actx, v)
	for _, name := range []string{"v3_op_kill_cut", "v3_op_heap_profile", "v3_op_cpu_profile", "v3_op_kill_starting",
		"v3_op_holder_liveness", "v3_op_identity_probe", "v3_op_guest_disconnect", "v3_gen_run", "v3_gen_replay", "v3_loop_run", "v3_loop_replay"} {
		if _, err := handler(name).Execute(context.Background(), actx, tr.Action{Action: name, Params: map[string]string{"volume": "v1"}}); err == nil || !strings.Contains(err.Error(), "slot_nodes") {
			t.Errorf("%s with slot nodes: %v, want a slot_nodes refusal", name, err)
		}
	}
	v.Hosts[0].Node = ""
	saveVolume(actx, v)
	if _, err := handler("v3_op_heap_profile").Execute(context.Background(), actx, tr.Action{Action: "v3_op_heap_profile", Params: map[string]string{"volume": "v1"}}); err != nil && strings.Contains(err.Error(), "slot_nodes") {
		t.Errorf("without slot nodes: %v", err)
	}
}
