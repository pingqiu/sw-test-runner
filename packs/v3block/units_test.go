package v3block

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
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

// The judge phase's gate (v3_judgeable), through the real reads and the
// real gate command (bash, on a WORK of real files) with a clean teardown:
// the run is judged only when every required unit read (v3_judgeable's
// unit_reads) left its completion record and WORK/teardown.certified holds
// this run's token. Then, and only then, WORK/judgeable is written;
// otherwise one observe not_judgeable names why, the action fails, and a
// stale WORK/judgeable is gone.
func TestJudgeableOnlyWithCompleteUnitEvidenceAndACertifiedTeardown(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	shortUnitSettle(t)
	good := ok(unitShow(0, "active", "4242", "i4242"))
	gap := ok(unitShow(1, "active", "4300", "i4300", "exit=4242 75 1990000000000"))
	for name, c := range map[string]struct {
		reads    []string // the reads run, in order; "-2x" one refused before its read
		answer2x fakeAnswer
		required []string
		cert     string // WORK/teardown.certified; "" none, "dir" a judgeable mark that cannot be removed
		want     string
	}{
		"complete":                      {[]string{"1x", "2x"}, good, []string{"1x", "2x"}, "tok", ""},
		"2x failed before its read":     {[]string{"1x", "-2x"}, good, []string{"1x", "2x"}, "tok", "unit read 2x"},
		"2x failed in its read":         {[]string{"1x", "2x"}, gap, []string{"1x", "2x"}, "tok", "unit read 2x"},
		"2x never reached":              {[]string{"1x"}, good, []string{"1x", "2x"}, "tok", "unit read 2x"},
		"no reads declared":             {[]string{"1x", "2x"}, good, nil, "tok", "no unit reads"},
		"teardown not certified":        {[]string{"1x", "2x"}, good, []string{"1x", "2x"}, "", "teardown"},
		"another run's certification":   {[]string{"1x", "2x"}, good, []string{"1x", "2x"}, "other", "teardown"},
		"the markers cannot be checked": {[]string{"1x", "2x"}, good, []string{"1x", "2x"}, "dir", "cannot be checked"},
	} {
		actx, p, e := faultSetup(t)
		e.work = filepath.ToSlash(t.TempDir())
		mark := filepath.Join(e.work, "judgeable")
		switch c.cert {
		case "":
		case "dir":
			if err := os.MkdirAll(filepath.Join(mark, "x"), 0o755); err != nil {
				t.Fatal(err)
			}
		default:
			if err := os.WriteFile(filepath.Join(e.work, "teardown.certified"), []byte(c.cert+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if c.cert != "dir" {
			if err := os.WriteFile(mark, []byte("stale\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		actx.Vars["holder_unit"] = "/w/sw-blockvolume.service"
		for _, rd := range c.reads {
			a := good
			if rd == "2x" || rd == "-2x" {
				a = c.answer2x
			}
			if rd[0] == '-' {
				rd = rd[1:]
				actx.Vars["holder_unit"] = ""
			}
			_, _ = e.unitRestarts(context.Background(), actx, (&fakeNode{}).on("systemctl show", a), rd)
			actx.Vars["holder_unit"] = "/w/sw-blockvolume.service"
		}
		_, err := e.judgeable(context.Background(), actx, bashNode{}, c.required)
		st, statErr := os.Stat(mark)
		marked := statErr == nil && !st.IsDir()
		recs := unitReads(t, actx, p, "not_judgeable")
		if c.want == "" {
			if err != nil || !marked || len(recs) != 0 {
				t.Errorf("%s: error %v, marked %v, records %+v: want judgeable", name, err, marked, recs)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one naming %q", name, err, c.want)
		}
		if marked {
			t.Errorf("%s: WORK/judgeable present", name)
		}
		if len(recs) != 1 || !strings.Contains(fmt.Sprint(recs[0].Result), c.want) {
			t.Errorf("%s: records %+v, want one not_judgeable naming %q", name, recs, c.want)
		}
	}
}

// v3_unit_restarts names its read (param read): a read that completes
// leaves its completion record; one refused before the read, or failing in
// it, leaves none; a read with no name is refused.
func TestUnitRestartsRecordsItsCompletion(t *testing.T) {
	shortUnitSettle(t)
	actx, _, e := faultSetup(t)
	actx.Vars["holder_unit"] = "/w/sw-blockvolume.service"
	if _, err := e.unitRestarts(context.Background(), actx, (&fakeNode{}).on("systemctl show", ok(unitShow(0, "active", "4242", "i4242"))), ""); err == nil {
		t.Error("a read with no name was not refused")
	}
	if _, err := e.unitRestarts(context.Background(), actx, (&fakeNode{}).on("systemctl show", ok(unitShow(0, "active", "4242", "i4242"))), "1x"); err != nil {
		t.Fatal(err)
	}
	if actx.Vars[unitReadVar("1x")] == "" {
		t.Error("a completed read left no completion record")
	}
	if _, err := e.unitRestarts(context.Background(), actx, (&fakeNode{}).on("systemctl show", ok(unitShow(1, "active", "4300", "i4300", "exit=4242 75 1990000000000"))), "2x"); err == nil {
		t.Fatal("the gap read did not fail")
	}
	if actx.Vars[unitReadVar("2x")] != "" {
		t.Error("a failed read left a completion record")
	}
}

// delayNode answers as its inner node, each command taking d.
type delayNode struct {
	t     *testing.T
	inner runner
	d     time.Duration
}

func (s delayNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	start := time.Now()
	wctx, cancel := testkit.Deadline(s.t, ctx, s.d+5*time.Second)
	defer cancel()
	if err := testkit.Poll(wctx, 5*time.Millisecond, func(context.Context) (bool, error) { return time.Since(start) >= s.d, nil }); err != nil {
		return "", "", -1, err
	}
	return s.inner.Run(ctx, cmd)
}

func (s delayNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return s.Run(ctx, cmd)
}

// The read maps the host's wall clock to the history's by one clock sample
// taken inside the read command: every exit_ts carries exit_ts_u, the
// read's duration on the history's clock (the bracket of History.Now
// before and after), and exit_ts sits mid-bracket.
func TestUnitRestartCarriesItsReadBracket(t *testing.T) {
	actx, p, e := faultSetup(t)
	f := (&fakeNode{}).on("systemctl show", ok(unitShow(1, "active", "4300", "i4300",
		"inc=4300 130", "exit=4242 75 1990000000000", "start=4300 1995000000000 i4300")))
	if n, err := e.readUnits(context.Background(), actx, delayNode{t, f, 60 * time.Millisecond}); err != nil || n != 1 {
		t.Fatalf("readUnits: %d %v", n, err)
	}
	got := unitReads(t, actx, p, "unit_restart")
	if len(got) != 1 {
		t.Fatalf("records %+v", got)
	}
	u, okU := got[0].Result["exit_ts_u"].(float64)
	if !okU || u < 60e6 {
		t.Errorf("exit_ts_u %v: want the read's duration (at least 60 ms)", got[0].Result["exit_ts_u"])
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
