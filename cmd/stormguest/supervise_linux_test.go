//go:build linux

package main

import (
	"context"
	"errors"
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
			holdIO = func(phase string) {
				if strings.Contains(phase, p) {
					blockInKernel(os.Getenv("STORMGUEST_TEST_FIFO"))
				}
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
// file (a guest left alive holds no pipe of the test's). A test guest it
// leaves behind is killed at the test's end.
func supervisor(t *testing.T, env []string, args ...string) run {
	t.Helper()
	tmp := t.TempDir()
	r := run{ready: filepath.Join(tmp, "ready")}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := os.Create(filepath.Join(tmp, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"run"}, args...)...)
	cmd.Env = append(append(os.Environ(), env...), "STORMGUEST_TEST_READY="+r.ready, "STORMGUEST_TEST_FIFO="+filepath.Join(tmp, "hold.fifo"))
	cmd.Stdout, cmd.Stderr = out, out
	t.Cleanup(func() { killLeftGuest(r.ready) })
	err = cmd.Run()
	b, _ := os.ReadFile(out.Name())
	r.out = string(b)
	if ctx.Err() != nil {
		t.Fatalf("the supervisor did not end within 60 s: %s", r.out)
	}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	return r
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

func killLeftGuest(ready string) {
	if pid := guestPID(ready); pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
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
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	time.Sleep(500 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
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
