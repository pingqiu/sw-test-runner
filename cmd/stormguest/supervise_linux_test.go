//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/packs/v3block/stormguest"
)

// The supervisor runs this test binary as its guest ("run-child"). With
// STORMGUEST_TEST_CHILD=hang the child never returns, as a guest whose first
// fsync never returns would (initialization included); otherwise it is the
// real guest.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "run-child" {
		if os.Getenv("STORMGUEST_TEST_CHILD") == "hang" {
			select {}
		}
		os.Exit(child(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "run" {
		os.Exit(supervise(os.Args[2:]))
	}
	os.Exit(m.Run())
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

// supervisor runs this binary as `run` with args and returns its exit code.
func supervisor(t *testing.T, env []string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"run"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

func runArgs(dir, ledger, duration, stuck string) []string {
	return []string{"--dir", dir, "--ledger", ledger, "--volume", "v1", "--duration", duration, "--stuck-after", stuck,
		"--block-iops", "200", "--file-ops", "50", "--block-mib", "1", "--dirs", "2", "--max-files", "8"}
}

// A ledger on the guest's own file system is refused before anything is
// written: no ledger, nothing in the directory.
func TestALedgerOnTheGuestsFileSystemIsRefused(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(t.TempDir(), "v1.jsonl") // the same file system
	code, out := supervisor(t, nil, runArgs(dir, ledger, "300ms", "5s")...)
	if code != exitRefused || !strings.Contains(out, "file system") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Fatalf("the refused run created its ledger: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("the refused run wrote %d entries", len(entries))
	}
	inside := filepath.Join(dir, "ledger.jsonl")
	if code, _ := supervisor(t, nil, runArgs(dir, inside, "300ms", "5s")...); code != exitRefused {
		t.Fatalf("a ledger inside the directory: exit %d", code)
	}
}

// A real short run finishes with a valid ledger.
func TestASupervisedRunFinishes(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	if code, out := supervisor(t, nil, runArgs(dir, ledger, "500ms", "10s")...); code != exitOK {
		t.Fatalf("exit %d: %s", code, out)
	}
	recs, err := stormguest.ReadLedger(ledger)
	if err != nil || len(recs) < 10 {
		t.Fatalf("ledger: %d records, %v", len(recs), err)
	}
	res, err := stormguest.Verify(dir, recs, nil)
	if err != nil || len(res.Findings) != 0 {
		t.Fatalf("verify: %+v %v", res, err)
	}
}

// A guest that never returns (here from its start: initialization is inside
// the bound) is killed past duration + stuck-after, reaped, and only then is
// the kill recorded; its process group is gone.
func TestAHungGuestIsKilledReapedAndRecorded(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	start := time.Now()
	code, out := supervisor(t, []string{"STORMGUEST_TEST_CHILD=hang"}, runArgs(dir, ledger, "200ms", "300ms")...)
	if code != exitKilled {
		t.Fatalf("exit %d: %s", code, out)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("the kill took %v", d)
	}
	b, err := os.ReadFile(ledger)
	if err != nil || !strings.Contains(string(b), `"k":"killed"`) {
		t.Fatalf("ledger %q %v: want the kill recorded (exit 5 is given only after the reap)", b, err)
	}
}

// SIGTERM to the supervisor ends the guest as interrupted, never as a
// finished run.
func TestASignalledRunIsInterrupted(t *testing.T) {
	dir, ledger := otherFS(t), filepath.Join(t.TempDir(), "v1.jsonl")
	cmd := exec.Command(os.Args[0], append([]string{"run"}, runArgs(dir, ledger, "60s", "10s")...)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	err := cmd.Wait()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != exitInterrupted {
		t.Fatalf("a signalled run: %v, want exit %d", err, exitInterrupted)
	}
	if _, err := stormguest.ReadLedger(ledger); err != nil {
		t.Fatalf("the interrupted run's ledger: %v", err)
	}
}
