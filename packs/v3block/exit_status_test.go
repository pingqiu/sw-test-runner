package v3block

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// A holder start (v3_op_attach, v3_op_restart_holder) that finds its
// process gone before it serves records the exit status the run's launcher
// wrote for that pid (m0-own.sh spawn: WORK/log/blockvolume-SERVER.PID.exit,
// "<wait status> <unix ns>") as result exit_status and exit_ns: the
// unit's question (a final status or a restart loop) is answered from the
// launcher's own record, never from a log. Two ways a start finds it gone:
// the launcher answered and the holder exited while the runner waited for
// it to serve ("exited before serving"), or the launcher failed because its
// child was already gone and printed that child's pid ("is not running as
// launched"). Red controls: no exit record is no field; a launcher refusal
// that names no pid reads nothing.

const exitNS = "1796165018725165295"

func completeOf(recs []tr.HistoryRecord) map[string]any {
	for _, r := range recs {
		if r.Kind == tr.HistoryComplete {
			return r.Result
		}
	}
	return nil
}

func goneSpawn(pid string) eqAnswer {
	return eqAnswer{out: pid + "\n", errOut: "m0-own: blockvolume-a-v1 (pid " + pid + ", start 200) is not running as launched: it exited at once or its pid is another process now (see /w/root/a-v1.1.log)", code: 1}
}

func TestAttachRecordsTheHoldersExitStatus(t *testing.T) {
	own := map[string]string{"own_script": "/own.sh", "owner": "tok", "guest_connect_variant": "csi_plain"}
	run := func(over map[string][]eqAnswer) (map[string]any, []string) {
		t.Helper()
		r := runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: "exit", params: map[string]string{"volume": "v1", "ready_seconds": "1"}, vars: own, rules: attachRules(over)}, false)
		return completeOf(r.records), r.calls
	}
	issued := func(calls []string, sub string) int {
		n := 0
		for _, c := range calls {
			if strings.Contains(c, sub) {
				n++
			}
		}
		return n
	}
	// Exited before serving (the old holder on a newer HEAD: exit 75).
	res, calls := run(map[string][]eqAnswer{"/own.sh spawn": {{out: "5555\n"}}, "/proc/5555": {{out: "start 200\n"}, {out: "absent\n"}},
		"exitrec=": {{out: "75 " + exitNS + "\n"}}})
	if res["detail"] != "blockvolume exited before serving" || res["exit_status"] != float64(75) || res["exit_ns"] != float64(1796165018725165295) ||
		issued(calls, "exitrec=/w/log/blockvolume-a-v1.5555.exit;") != 1 {
		t.Fatalf("exited before serving: %v %q", res, calls)
	}
	// The launcher's child gone before it answered: its printed pid's record.
	res, calls = run(map[string][]eqAnswer{"/own.sh spawn": {goneSpawn("5556")}, "exitrec=": {{out: "1 " + exitNS + "\n"}}})
	if res["pid"] != "5556" || res["exit_status"] != float64(1) || issued(calls, "exitrec=/w/log/blockvolume-a-v1.5556.exit;") != 1 ||
		!strings.Contains(fmt.Sprint(res["detail"]), "is not running as launched") {
		t.Fatalf("the launcher's gone child: %v %q", res, calls)
	}
	// Red: no record written: no field, never a guess.
	res, _ = run(map[string][]eqAnswer{"/own.sh spawn": {{out: "5555\n"}}, "/proc/5555": {{out: "start 200\n"}, {out: "absent\n"}}, "exitrec=": {{out: "absent\n"}}})
	if _, has := res["exit_status"]; has || res["detail"] != "blockvolume exited before serving" {
		t.Fatalf("no record: %v", res)
	}
	// Red: a launcher refusal that names no pid: nothing read.
	res, calls = run(map[string][]eqAnswer{"/own.sh spawn": {{errOut: "m0-own: blockvolume-a-v1 not started: not owned", code: 1}}, "exitrec=": {{out: "1 " + exitNS + "\n"}}})
	if _, has := res["exit_status"]; has || res["pid"] != nil || issued(calls, "exitrec=") != 0 {
		t.Fatalf("a refusal with no pid: %v %q", res, calls)
	}
	// Red: a holder that serves: no exit read.
	res, calls = run(map[string][]eqAnswer{"/own.sh spawn": {{out: "5555\n"}}, "exitrec=": {{out: "0 " + exitNS + "\n"}}})
	if _, has := res["exit_status"]; has || issued(calls, "exitrec=") != 0 {
		t.Fatalf("serving: %v %q", res, calls)
	}
}

func TestRestartHolderRecordsItsExitStatus(t *testing.T) {
	run := func(spawn, proc fakeAnswer, exit fakeAnswer, procAfter ...fakeAnswer) (map[string]any, *fakeNode) {
		t.Helper()
		actx, p, e := faultSetup(t)
		killed(t, actx)
		f := restartHolderNode(statusAt(3, true), "ctrl nvme3\nns nvme3c3n1\nend\n")
		f.rules = append([]fakeRule{{match: "exitrec=", answers: []fakeAnswer{exit}}}, f.rules...)
		for i := range f.rules {
			switch f.rules[i].match {
			case "/own.sh spawn":
				f.rules[i].answers = []fakeAnswer{spawn}
			case "/proc/5555":
				f.rules[i].answers = append([]fakeAnswer{proc}, procAfter...)
			}
		}
		out, err := e.restart(context.Background(), actx, f, "blockvolume:0", time.Second)
		if err != nil || out["value"] != tr.OutcomeUnknown {
			t.Fatalf("%v %v", out, err)
		}
		return completeOf(closeRecords(t, actx, p)), f
	}
	gone := goneSpawn("5555")
	// The old holder on a v1.1 local store: gone before the launcher
	// answered, exit 1 in the launcher's record for its pid.
	res, f := run(fakeAnswer{out: gone.out, errOut: gone.errOut, code: gone.code}, ok("start 200\n"), ok("1 "+exitNS+"\n"))
	if res["pid"] != "5555" || res["exit_status"] != float64(1) || res["exit_ns"] != float64(1796165018725165295) || !f.issued("exitrec=/w/log/blockvolume-a-v1.5555.exit;") {
		t.Fatalf("the launcher's gone child: %v %q", res, f.calls)
	}
	// Exited before serving: exit 75.
	res, f = run(ok("5555\n"), ok("start 200\n"), ok("75 "+exitNS+"\n"), ok("absent\n"))
	if res["detail"] != "blockvolume exited before serving" || res["exit_status"] != float64(75) || !f.issued("exitrec=/w/log/blockvolume-a-v1.5555.exit;") {
		t.Fatalf("exited before serving: %v %q", res, f.calls)
	}
	// Red: no record: no field.
	res, _ = run(ok("5555\n"), ok("start 200\n"), ok("absent\n"), ok("absent\n"))
	if _, has := res["exit_status"]; has {
		t.Fatalf("no record: %v", res)
	}
}
