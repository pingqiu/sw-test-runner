//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/packs/v3block/stormguest"
)

// The supervisor runs this test binary as its guest ("run-child"), and the
// tests run it as the supervisor ("run"). Environment, for the test children
// only:
//
//	STORMGUEST_TEST_CHILD=hang|torn  the guest writes its create record (torn:
//	    then a begin and half a record), writes its pid to
//	    STORMGUEST_TEST_READY, and blocks in the kernel opening a FIFO nobody
//	    writes: a live process stuck in a system call, as a guest whose fsync
//	    never returns.
//	STORMGUEST_TEST_HOLD=<phase>     the supervisor's file system work whose
//	    phase contains <phase> blocks the same way (STORMGUEST_TEST_FIFO).
//	STORMGUEST_TEST_NOKILL=1         the supervisor's kill does nothing.
//	STORMGUEST_TEST_IOWAIT, STORMGUEST_TEST_REAPWAIT  its bounds.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "run-child" {
		if mode := os.Getenv("STORMGUEST_TEST_CHILD"); mode != "" {
			os.Exit(testChild(mode, os.Args[2:]))
		}
		os.Exit(child(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "run" {
		if d, err := time.ParseDuration(os.Getenv("STORMGUEST_TEST_IOWAIT")); err == nil {
			ioWait = d
		}
		if d, err := time.ParseDuration(os.Getenv("STORMGUEST_TEST_REAPWAIT")); err == nil {
			reapWait = d
		}
		if p := os.Getenv("STORMGUEST_TEST_HOLD"); p != "" {
			holdFor, _ := time.ParseDuration(os.Getenv("STORMGUEST_TEST_HOLD_FOR")) // set: released after it
			holdIO = func(phase string) {
				if !strings.Contains(phase, p) {
					return
				}
				if holdFor > 0 {
					time.Sleep(holdFor)
					return
				}
				blockInKernel(os.Getenv("STORMGUEST_TEST_FIFO"))
			}
		}
		if os.Getenv("STORMGUEST_TEST_NOKILL") == "1" {
			killGroup = func(int) {}
		}
		os.Exit(supervise(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// blockInKernel opens a FIFO for reading that nobody opens for writing: the
// open(2) blocks until the process is killed.
func blockInKernel(fifo string) {
	if err := syscall.Mkfifo(fifo, 0o600); err != nil && !errors.Is(err, os.ErrExist) {
		os.Exit(97)
	}
	f, err := os.OpenFile(fifo, os.O_RDONLY, 0)
	if err == nil {
		f.Close()
	}
	os.Exit(98) // never reached while nobody writes
}

func testChild(mode string, args []string) int {
	f, err := parseRun("run-child", args)
	if err != nil {
		return exitRefused
	}
	led, err := stormguest.OpenLedger(f.ledger)
	if err != nil {
		return exitFailed
	}
	now := time.Now().UnixNano()
	_ = led.Append(stormguest.Record{Kind: stormguest.KindCreate, Path: stormguest.BlockFile, Len: f.cfg.BlockBytes, SHA: stormguest.ZeroFileSHA(f.cfg.BlockBytes), Start: now, Ack: now})
	if mode == "torn" {
		_ = led.Append(stormguest.Record{Kind: stormguest.KindBegin, ID: 1, Op: stormguest.KindBlock, Path: stormguest.BlockFile, SHA: stormguest.ZeroBlockSHA, Start: now + 1})
		lf, err := os.OpenFile(f.ledger, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return exitFailed
		}
		_, _ = lf.WriteString(`{"k":"block","id":1,"p":"block.d`) // killed mid-append
		lf.Close()
	}
	led.Close()
	ready := os.Getenv("STORMGUEST_TEST_READY")
	if err := os.WriteFile(ready+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil || os.Rename(ready+".tmp", ready) != nil {
		return exitFailed
	}
	blockInKernel(ready + ".fifo")
	return exitFailed
}

// otherFS is a directory on another file system than t.TempDir (the guest's
// directory: a tmpfs), or the test is skipped.
func otherFS(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/dev/shm", "stormguest-")
	if err != nil {
		t.Skip("no /dev/shm")
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	var a, b syscall.Stat_t
	if syscall.Stat(d, &a) != nil || syscall.Stat(t.TempDir(), &b) != nil || a.Dev == b.Dev {
		t.Skip("/dev/shm is not another file system here")
	}
	return d
}

// run is one supervisor run of this binary.
type run struct {
	code  int
	out   string
	ready string // the test guest's handshake file
}

// supervisor runs this binary as `run` with args, bounded (a supervisor whose
// kill or reap regressed fails the test, never hangs it), its output in a
// file (a guest left alive holds no pipe of the test's). Every guest it
// leaves behind, real or synthetic, is killed and joined at the test's end.
func supervisor(t *testing.T, env []string, args ...string) run {
	t.Helper()
	r, timedOut := supervisorWithin(t, 60*time.Second, env, args...)
	if timedOut {
		t.Fatalf("the supervisor did not end within 60 s: %s", r.out)
	}
	return r
}

// supervisorWithin is supervisor with its own bound; past it the supervisor
// is killed and timedOut is true (its guest is left to the cleanup).
func supervisorWithin(t *testing.T, within time.Duration, env []string, args ...string) (r run, timedOut bool) {
	t.Helper()
	tmp := t.TempDir()
	r.ready = filepath.Join(tmp, "ready")
	ledger := argAfter(args, "--ledger")
	t.Cleanup(func() { killGuestsOf(t, ledger, r.ready) })
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	out, err := os.Create(filepath.Join(tmp, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"run"}, args...)...)
	cmd.Env = append(append(os.Environ(), env...), "STORMGUEST_TEST_READY="+r.ready, "STORMGUEST_TEST_FIFO="+filepath.Join(tmp, "hold.fifo"))
	cmd.Stdout, cmd.Stderr = out, out
	err = cmd.Run()
	b, _ := os.ReadFile(out.Name())
	r.out = string(b)
	if ctx.Err() != nil {
		return r, true
	}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return r, false
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// guestsOf is every live guest process (its process group) of the ledger:
// a real or synthetic run-child whose command line names it.
func guestsOf(ledger string) []int {
	if ledger == "" {
		return nil
	}
	var pids []int
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil {
			continue
		}
		argv := strings.Split(string(b), "\x00")
		if len(argv) > 1 && argv[1] == "run-child" && argAfter(argv, "--ledger") == ledger {
			pids = append(pids, pid)
		}
	}
	return pids
}

// killGuestsOf kills every guest group of the ledger (and the synthetic
// guest's, by its handshake) and joins them: a guest that outlives the join
// bound stops the test binary (t.Fatal would let the next test run beside a
// guest still writing).
func killGuestsOf(t *testing.T, ledger, ready string) int {
	pids := guestsOf(ledger)
	if pid := guestPID(ready); pid > 0 {
		pids = append(pids, pid)
	}
	for _, pid := range pids {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if len(guestsOf(ledger)) == 0 && (guestPID(ready) == 0 || !alive(guestPID(ready))) {
			return len(pids)
		}
	}
	fmt.Fprintf(os.Stderr, "FATAL %s: guests of %s still alive 10 s after SIGKILL: stopping the test binary\n", t.Name(), ledger)
	os.Exit(3)
	return 0
}

// guestPID is the test guest's pid from its handshake, or 0.
func guestPID(ready string) int {
	b, err := os.ReadFile(ready)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(string(b))
	return pid
}

// alive is whether any process of the group pgid exists.
func alive(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }

func runArgs(dir, ledger, duration, stuck string) []string {
	return []string{"--dir", dir, "--ledger", ledger, "--volume", "v1", "--duration", duration, "--stuck-after", stuck,
		"--block-iops", "200", "--file-ops", "50", "--block-mib", "1", "--dirs", "2", "--max-files", "8"}
}

func lastRecord(t *testing.T, ledger string) stormguest.Record {
	t.Helper()
	recs, err := stormguest.ReadLedger(ledger)
	if err != nil || len(recs) == 0 {
		t.Fatalf("ledger: %d records, %v", len(recs), err)
	}
	return recs[len(recs)-1]
}

// finalVerify is `stormguest verify` without a window.
func finalVerify(dir, ledger string) int { return verify([]string{"--dir", dir, "--ledger", ledger}) }

// A ledger on the guest's own file system is refused before anything is
// written: no ledger, nothing in the directory.
func TestALedgerOnTheGuestsFileSystemIsRefused(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(t.TempDir(), "v1.jsonl") // the same file system
	r := supervisor(t, nil, runArgs(dir, ledger, "300ms", "5s")...)
	if r.code != exitRefused || !strings.Contains(r.out, "file system") {
		t.Fatalf("exit %d: %s", r.code, r.out)
	}
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Fatalf("the refused run created its ledger: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the refused run wrote %d entries", len(entries))
	}
	inside := filepath.Join(dir, "ledger.jsonl")
	if r := supervisor(t, nil, runArgs(dir, inside, "300ms", "5s")...); r.code != exitRefused {
		t.Fatalf("a ledger inside the directory: exit %d", r.code)
	}
}

// A real short run finishes, its ledger ends with the supervisor's end
// record, and the final verify judges it.
func TestASupervisedRunFinishesAndEnds(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	if r := supervisor(t, nil, runArgs(dir, ledger, "500ms", "10s")...); r.code != exitOK {
		t.Fatalf("exit %d: %s", r.code, r.out)
	}
	if end := lastRecord(t, ledger); end.Kind != stormguest.KindEnd || end.Op != stormguest.EndExited {
		t.Fatalf("the last record %+v, want the end record (exited)", end)
	}
	if code := finalVerify(dir, ledger); code != exitOK {
		t.Fatalf("final verify: exit %d", code)
	}
}

// A live guest blocked in a system call is killed past duration +
// stuck-after, reaped, and only then is the ledger ended (killed); its
// process group is gone.
func TestAHungGuestIsKilledReapedAndEnded(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	start := time.Now()
	r := supervisor(t, []string{"STORMGUEST_TEST_CHILD=hang"}, runArgs(dir, ledger, "200ms", "1s")...)
	if r.code != exitKilled {
		t.Fatalf("exit %d: %s", r.code, r.out)
	}
	pid := guestPID(r.ready)
	if pid == 0 {
		t.Fatal("the guest never reached its blocking call: the kill proves nothing")
	}
	if alive(pid) {
		t.Fatalf("the guest's group %d is still alive after exit %d", pid, r.code)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("the kill took %v", d)
	}
	if end := lastRecord(t, ledger); end.Kind != stormguest.KindEnd || end.Op != stormguest.EndKilled {
		t.Fatalf("the last record %+v, want the end record (killed)", end)
	}
}

// A guest killed mid-append leaves half a record: the supervisor cuts it off
// before the end record, so the complete records before it stay readable.
func TestAKillMidAppendKeepsTheCompleteRecords(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	r := supervisor(t, []string{"STORMGUEST_TEST_CHILD=torn"}, runArgs(dir, ledger, "200ms", "1s")...)
	if r.code != exitKilled || guestPID(r.ready) == 0 {
		t.Fatalf("exit %d, guest pid %d: %s", r.code, guestPID(r.ready), r.out)
	}
	recs, err := stormguest.ReadLedger(ledger)
	if err != nil {
		t.Fatalf("the ledger after a kill mid-append: %v", err)
	}
	var kinds []string
	for _, rec := range recs {
		kinds = append(kinds, rec.Kind)
	}
	if strings.Join(kinds, ",") != "create,begin,end" {
		t.Fatalf("records %v, want create,begin,end", kinds)
	}
}

// A guest that is not reaped leaves a ledger with no end record: the
// supervisor says not terminal, and the final verify judges nothing.
func TestAnUnreapedGuestIsNotTerminal(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	r := supervisor(t, []string{"STORMGUEST_TEST_CHILD=hang", "STORMGUEST_TEST_NOKILL=1", "STORMGUEST_TEST_REAPWAIT=300ms"}, runArgs(dir, ledger, "200ms", "1s")...)
	if r.code != exitNotTerminal {
		t.Fatalf("exit %d: %s", r.code, r.out)
	}
	if pid := guestPID(r.ready); pid == 0 || !alive(pid) {
		t.Fatalf("the control needs the guest alive past the supervisor (pid %d)", pid)
	}
	if end := lastRecord(t, ledger); end.Kind == stormguest.KindEnd {
		t.Fatalf("an end record while the guest lives: %+v", end)
	}
	if code := finalVerify(dir, ledger); code != exitFailed {
		t.Fatalf("final verify of an unended ledger: exit %d, want %d (nothing judged)", code, exitFailed)
	}
}

// The supervisor's own file system work is bounded: held checks end it not
// terminal before any guest starts; a held end record leaves the ledger
// unended and the run not terminal, whatever the guest's exit.
func TestHeldSupervisorWorkIsNotTerminal(t *testing.T) {
	t.Run("checks", func(t *testing.T) {
		dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
		r := supervisor(t, []string{"STORMGUEST_TEST_HOLD=checks", "STORMGUEST_TEST_IOWAIT=300ms", "STORMGUEST_TEST_CHILD=hang"}, runArgs(dir, ledger, "200ms", "5s")...)
		if r.code != exitNotTerminal || guestPID(r.ready) != 0 {
			t.Fatalf("exit %d, guest pid %d: %s", r.code, guestPID(r.ready), r.out)
		}
	})
	t.Run("end record", func(t *testing.T) {
		dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
		r := supervisor(t, []string{"STORMGUEST_TEST_HOLD=end record", "STORMGUEST_TEST_IOWAIT=300ms"}, runArgs(dir, ledger, "300ms", "10s")...)
		if r.code != exitNotTerminal {
			t.Fatalf("exit %d: %s", r.code, r.out)
		}
		if end := lastRecord(t, ledger); end.Kind == stormguest.KindEnd {
			t.Fatalf("an end record from held work: %+v", end)
		}
		if code := finalVerify(dir, ledger); code != exitFailed {
			t.Fatalf("final verify: exit %d, want %d", code, exitFailed)
		}
	})
}

// SIGTERM to the supervisor ends the guest as interrupted, never as a
// finished run; the ledger still ends.
func TestASignalledRunIsInterrupted(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	cmd := exec.Command(os.Args[0], append([]string{"run"}, runArgs(dir, ledger, "60s", "10s")...)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	waited := make(chan struct{}) // closed once the supervisor is reaped
	go func() { err := cmd.Wait(); close(waited); done <- err }()
	// The cleanup kills the supervisor and joins it before it looks for
	// guests: a launch still in flight in the supervisor cannot start a guest
	// after the census. A join it cannot prove stops the test binary.
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		select {
		case <-waited:
		case <-time.After(10 * time.Second):
			fmt.Fprintf(os.Stderr, "FATAL %s: the supervisor was not reaped 10 s after SIGKILL: stopping the test binary\n", t.Name())
			os.Exit(3)
		}
		killGuestsOf(t, ledger, "")
	})
	time.Sleep(500 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	var err error
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the signalled supervisor did not end within 30 s")
	}
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != exitInterrupted {
		t.Fatalf("a signalled run: %v, want exit %d", err, exitInterrupted)
	}
	if end := lastRecord(t, ledger); end.Kind != stormguest.KindEnd || end.Op != stormguest.EndExited {
		t.Fatalf("the last record %+v, want the end record", end)
	}
}

// The run's bound covers preparation: checks held past it (released before
// ioWait) end the supervisor not terminal within the bound, and no guest is
// launched and no ledger written.
func TestARunBoundSpentInPreparationLaunchesNothing(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	start := time.Now()
	r := supervisor(t, []string{"STORMGUEST_TEST_HOLD=checks", "STORMGUEST_TEST_HOLD_FOR=4s", "STORMGUEST_TEST_CHILD=hang"}, runArgs(dir, ledger, "200ms", "1s")...)
	if d := time.Since(start); r.code != exitNotTerminal || d >= 4*time.Second {
		t.Fatalf("exit %d after %v (the hold is 4 s, the bound 1.2 s): %s", r.code, d, r.out)
	}
	if guestPID(r.ready) != 0 || len(guestsOf(ledger)) != 0 {
		t.Fatalf("a guest was launched after the run's bound")
	}
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Fatalf("a ledger was written past the bound: %v", err)
	}
}

// The guest's launch is inside the bound: a start that has not returned by
// the deadline ends the supervisor not terminal, with no guest running.
func TestALaunchPastTheBoundIsNotTerminal(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	r := supervisor(t, []string{"STORMGUEST_TEST_HOLD=guest start", "STORMGUEST_TEST_CHILD=hang"}, runArgs(dir, ledger, "200ms", "1s")...)
	if r.code != exitNotTerminal || !strings.Contains(r.out, "start did not return") {
		t.Fatalf("exit %d: %s", r.code, r.out)
	}
	if guestPID(r.ready) != 0 || len(guestsOf(ledger)) != 0 {
		t.Fatal("a guest runs although its start was past the bound")
	}
	if st, err := os.Stat(ledger); err != nil || st.Size() != 0 {
		t.Fatalf("the ledger: %v, %v", st, err)
	}
}

// The test's own cleanup owns a real guest: a supervisor killed by the
// test's bound leaves its real guest running (its own group), and the
// cleanup finds it by its ledger, kills it and joins it.
func TestTheTestCleanupOwnsARealGuest(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	_, timedOut := supervisorWithin(t, 2*time.Second, nil, runArgs(dir, ledger, "60s", "10s")...)
	if !timedOut {
		t.Fatal("the control needs the supervisor killed by the test's bound")
	}
	if len(guestsOf(ledger)) == 0 {
		t.Fatal("the control needs the real guest alive after its supervisor")
	}
	if n := killGuestsOf(t, ledger, ""); n == 0 || len(guestsOf(ledger)) != 0 {
		t.Fatalf("killed %d, left %v", n, guestsOf(ledger))
	}
}
