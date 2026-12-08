package v3block

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// unitShow is one read of v1's unit (readUnitView's command): the host
// clock at 2000 s, the recorded holder 4242 (start 100) started at 1900 s
// in invocation i4242; inv is the unit's InvocationID now.
func unitShow(restarts int, active, main, inv string, rest ...string) string {
	return strings.Join(append([]string{"NRestarts=" + strconv.Itoa(restarts), "ActiveState=" + active, "MainPID=" + main, "InvocationID=" + inv, "now=2000000000000",
		"inc=4242 100", "start=4242 1900000000000 i4242"}, rest...), "\n") + "\n"
}

func unitReads(t *testing.T, actx *tr.ActionContext, p string, verb string) []tr.HistoryRecord {
	t.Helper()
	var out []tr.HistoryRecord
	for _, r := range closeRecords(t, actx, p) {
		if r.Verb == verb || (verb == "" && (r.Verb == "unit_restart" || r.Verb == "holder_exit")) {
			out = append(out, r)
		}
	}
	return out
}

// The 75 half of the control: the cut holder exits 75 (lease expired), the
// unit starts it again; one unit_restart with that status, the recorded
// holder moved to the new start, no holder_exit.
func TestUnitRestartIsReadFromTheUnit(t *testing.T) {
	actx, p, e := faultSetup(t)
	f := (&fakeNode{}).on("systemctl show", ok(unitShow(1, "active", "4300", "i4300",
		"inc=4300 130", "exit=4242 75 1990000000000", "start=4300 1995000000000 i4300")))
	n, err := e.readUnits(context.Background(), actx, f)
	if err != nil || n != 1 {
		t.Fatalf("readUnits: %d %v", n, err)
	}
	if !strings.Contains(f.calls[0], "swt-tok-blockvolume-a-v1.service") || !strings.Contains(f.calls[0], "; w=/w") {
		t.Errorf("read %q: want the run's unit of blockvolume-a-v1 and its ledger", f.calls[0])
	}
	v := vol1(t, actx)
	if v.PID != "4300" || v.PIDStart != "130" || v.Extra["exit_file"] != "/w/log/blockvolume-a-v1.4300.exit" {
		t.Errorf("recorded holder after the restart: %s %s %s", v.PID, v.PIDStart, v.Extra["exit_file"])
	}
	// A second read with nothing new records nothing.
	if n, err := e.readUnits(context.Background(), actx, f); err != nil || n != 0 {
		t.Fatalf("second read: %d %v", n, err)
	}
	got := unitReads(t, actx, p, "")
	if len(got) != 1 || got[0].Verb != "unit_restart" {
		t.Fatalf("records %+v: want one unit_restart, no holder_exit (the unit restarted it)", got)
	}
	r := got[0].Result
	if got[0].Volume != "v1" || r["volume"] != "v1" || r["exit_status"] != float64(75) || r["old_pid"] != "4242" || r["new_pid"] != "4300" ||
		r["source"] != "systemd" || r["n_restarts"] != float64(1) || r["restart_sec"] != float64(5) {
		t.Errorf("unit_restart %+v", r)
	}
	// On the history clock: the exit 10 s and the start 5 s before the read.
	ex, _ := r["exit_ts"].(float64)
	due, _ := r["due_ts"].(float64)
	launch, _ := r["launch_ts"].(float64)
	if due-ex != 5e9 || launch-ex != 5e9 || ex >= float64(got[0].MonoNs) {
		t.Errorf("exit_ts %v due_ts %v launch_ts %v at %d", ex, due, launch, got[0].MonoNs)
	}
}

// The 78 half: a prevented status is not restarted (the unit failed): one
// holder_exit with that status, once, and no unit_restart.
func TestUnitPreventedExitIsAHolderExit(t *testing.T) {
	actx, p, e := faultSetup(t)
	f := (&fakeNode{}).on("systemctl show", ok(unitShow(0, "failed", "0", "i4242", "exit=4242 78 1990000000000")))
	for i := 0; i < 2; i++ {
		if n, err := e.readUnits(context.Background(), actx, f); err != nil || n != 0 {
			t.Fatalf("read %d: %d %v", i, n, err)
		}
	}
	recs := closeRecords(t, actx, p)
	var exits, restarts int
	for _, r := range recs {
		switch r.Verb {
		case "holder_exit":
			exits++
			if r.Result["exit_status"] != float64(78) || r.Result["active_state"] != "failed" || r.Result["pid"] != "4242" {
				t.Errorf("holder_exit %+v", r.Result)
			}
		case "unit_restart":
			restarts++
		}
	}
	if exits != 1 || restarts != 0 {
		t.Errorf("%d holder_exit, %d unit_restart: want 1 and 0", exits, restarts)
	}
}

// A unit waiting out its RestartSec (activating) records nothing yet.
func TestUnitRestartPendingRecordsNothing(t *testing.T) {
	actx, p, e := faultSetup(t)
	f := (&fakeNode{}).on("systemctl show", ok(unitShow(0, "activating", "0", "i4242", "exit=4242 75 1999000000000")))
	if n, err := e.readUnits(context.Background(), actx, f); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	for _, r := range closeRecords(t, actx, p) {
		if r.Verb == "holder_exit" || r.Verb == "unit_restart" {
			t.Errorf("record %+v while the restart is pending", r)
		}
	}
}

// Refusals: a recorded holder the ledger does not name, an unreadable unit,
// a malformed answer.
func TestUnitReadRefusesWhatItCannotTie(t *testing.T) {
	for name, a := range map[string]fakeAnswer{
		"holder not in the ledger": ok("NRestarts=0\nActiveState=active\nMainPID=9\nnow=2000000000000\ninc=9 9\n"),
		"systemctl fails":          {errOut: "Failed to connect to bus", code: 3},
		"no NRestarts":             ok("ActiveState=active\nnow=2000000000000\ninc=4242 100\n"),
		"bad ledger line":          ok("NRestarts=0\nActiveState=active\nMainPID=1\nnow=2000000000000\ninc=4242\n"),
	} {
		actx, _, e := faultSetup(t)
		if _, err := e.readUnits(context.Background(), actx, (&fakeNode{}).on("systemctl show", a)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// The fail-closed rows: a read that cannot account for every start and
// every exit is a runner error naming why, never a silent record or a
// silent skip (a runner gap must not read as a product verdict).
// R1: the ledger's starts of a name must be NRestarts + 1 (a start that
// never recorded itself is a ledger gap; a gap that settles within the
// read's bound is read again, see TestUnitLedgerGapThatSettlesIsRead).
// R2: an exit the hook could not record (NAME.exit.fail), or a stopped unit
// whose last start has no exit record.
// R3: a malformed start or exit line, and a restart whose earlier start has
// no exit record.
// C3: the unit's snapshot is coherent with the ledger: its InvocationID is
// the one the last start recorded, a running unit's MainPID is the last
// start's pid, and every start has its start record.
func TestUnitReadFailsClosed(t *testing.T) {
	shortUnitSettle(t)
	for name, c := range map[string]struct {
		a    fakeAnswer
		want string
	}{
		"R1 ledger gap: one restart, one start": {ok(unitShow(1, "active", "4300", "i4300", "exit=4242 75 1990000000000")), "ledger gap"},
		"R1 ledger gap: no restart, two starts": {ok(unitShow(0, "active", "4300", "i4300", "inc=4300 130", "exit=4242 75 1990000000000")), "ledger gap"},
		"R2 exit.fail":                          {ok(unitShow(0, "active", "4242", "i4242", "fail=pid 4242: EXIT_CODE=odd EXIT_STATUS=x")), "exit.fail"},
		"R2 stopped, last start no exit record": {ok(unitShow(0, "failed", "0", "i4242")), "no exit record"},
		"R3 malformed start line":               {ok(unitShow(0, "active", "4242", "i4242", "start=4242 soon")), "malformed"},
		"R3 malformed exit line":                {ok(unitShow(0, "activating", "0", "i4242", "exit=4242 75")), "malformed"},
		"R3 restart, earlier start no exit":     {ok(unitShow(1, "active", "4300", "i4300", "inc=4300 130", "start=4300 1995000000000 i4300")), "no exit record"},
		"C3 invocation not the last start's":    {ok(unitShow(0, "active", "4242", "i9999")), "incoherent"},
		"C3 main pid not the last start":        {ok(unitShow(0, "active", "4300", "i4242")), "incoherent"},
		"C3 restarted start, no start record":   {ok(unitShow(1, "active", "4300", "i4300", "inc=4300 130", "exit=4242 75 1990000000000")), "start record"},
	} {
		actx, p, e := faultSetup(t)
		_, err := e.readUnits(context.Background(), actx, (&fakeNode{}).on("systemctl show", c.a))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one naming %q", name, err, c.want)
		}
		if actx.Vars[unitEvidenceVar] == "" {
			t.Errorf("%s: the failed read left no %s mark for the judge phase", name, unitEvidenceVar)
		}
		if got := unitReads(t, actx, p, ""); len(got) != 0 {
			t.Errorf("%s: records %+v written before the error", name, got)
		}
	}
}

// The judge phase's gate (v3_judgeable): the run is judged only when every
// unit read succeeded and the teardown certified its cleanup. Then, and
// only then, WORK/judgeable is written; otherwise one observe not_judgeable
// names why and the action fails. A stale WORK/judgeable is removed first.
func TestJudgeableOnlyWithCompleteUnitEvidenceAndACertifiedTeardown(t *testing.T) {
	shortUnitSettle(t)
	for name, c := range map[string]struct {
		failedRead bool
		check      fakeAnswer
		want       string
	}{
		"complete":                      {false, ok("teardown=certified\n"), ""},
		"a unit read failed":            {true, ok("teardown=certified\n"), "unit read failed"},
		"teardown not certified":        {false, ok(""), "teardown"},
		"the markers cannot be checked": {false, fakeAnswer{code: 3, errOut: "rm: cannot remove"}, "cannot be checked"},
	} {
		actx, p, e := faultSetup(t)
		if c.failedRead {
			if _, err := e.readUnits(context.Background(), actx, (&fakeNode{}).on("systemctl show", ok(unitShow(1, "active", "4300", "i4300", "exit=4242 75 1990000000000")))); err == nil {
				t.Fatalf("%s: the read did not fail", name)
			}
		}
		f := (&fakeNode{}).on("teardown.certified", c.check).on(": >", ok(""))
		_, err := e.judgeable(context.Background(), actx, f)
		if len(f.calls) == 0 || !strings.Contains(f.calls[0], `rm -f "$w/judgeable"`) {
			t.Errorf("%s: calls %q: the stale mark is not removed first", name, f.calls)
		}
		recs := unitReads(t, actx, p, "not_judgeable")
		if c.want == "" {
			if err != nil || !f.issued(": >") || len(recs) != 0 {
				t.Errorf("%s: error %v, marked %v, records %+v: want judgeable", name, err, f.issued(": >"), recs)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one naming %q", name, err, c.want)
		}
		if f.issued(": >") {
			t.Errorf("%s: WORK/judgeable written", name)
		}
		if len(recs) != 1 || !strings.Contains(fmt.Sprint(recs[0].Result), c.want) {
			t.Errorf("%s: records %+v, want one not_judgeable naming %q", name, recs, c.want)
		}
	}
}

// A restart's ledger line lands a moment after systemd counts the restart:
// a gap that closes within the read's bound is read again, and recorded.
func TestUnitLedgerGapThatSettlesIsRead(t *testing.T) {
	shortUnitSettle(t)
	actx, p, e := faultSetup(t)
	f := (&fakeNode{}).on("systemctl show",
		ok(unitShow(1, "active", "4300", "i4300", "exit=4242 75 1990000000000")),
		ok(unitShow(1, "active", "4300", "i4300", "inc=4300 130", "exit=4242 75 1990000000000", "start=4300 1995000000000 i4300")))
	if n, err := e.readUnits(context.Background(), actx, f); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if got := unitReads(t, actx, p, ""); len(got) != 1 || got[0].Verb != "unit_restart" {
		t.Errorf("records %+v", got)
	}
}

// shortUnitSettle shortens the reader's gap bound for a test.
func shortUnitSettle(t *testing.T) {
	t.Helper()
	settle, every := unitReadSettle, unitReadEvery
	unitReadSettle, unitReadEvery = 50*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { unitReadSettle, unitReadEvery = settle, every })
}

// With holder_unit set, supervise only reads: an exited holder is never
// launched by the runner (the unit starts it).
func TestSuperviseReadsUnitsInsteadOfRelaunching(t *testing.T) {
	actx, _, e := faultSetup(t)
	actx.Vars["holder_unit"] = "/w/sw-blockvolume.service"
	f := (&fakeNode{}).on("systemctl show", ok(unitShow(0, "activating", "0", "i4242", "exit=4242 75 1999000000000")))
	if err := e.supervise(context.Background(), actx, f); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || !strings.Contains(f.calls[0], "systemctl show") {
		t.Errorf("calls %q: want the unit read only", f.calls)
	}
}
