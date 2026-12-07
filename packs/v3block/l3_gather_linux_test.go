//go:build linux

package v3block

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

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// gatherCmd is the scenario's judge-phase kernel and holder log gathering.
func gatherCmd(t *testing.T) string {
	t.Helper()
	for _, a := range l3ActionOrder(t) {
		if a.action == "exec" && strings.Contains(a.cmd, `journalctl -k --since "@$SINCE"`) {
			return a.cmd
		}
	}
	t.Fatal("no kernel and holder log gathering in the scenario")
	return ""
}

// fakeRecord is the first line of every fake: its pid, its process group
// and the group leader's start time (fields 5 and 22 of /proc/PID/stat; no
// comm here has a space), appended to WORK/fake.procs. GNU timeout starts
// each part in a group of its own, which the bash group's watchdog does not
// reach: these are the groups the test settles.
const fakeRecord = `pg=$(cut -d' ' -f5 /proc/$$/stat); echo "$$ $pg $(cut -d' ' -f22 /proc/$pg/stat)" >> "$WORK/fake.procs"`

const blockingJournalctl = `echo $$ > "$WORK/journalctl.pid"; exec sleep 1000`

// innerGroup is one recorded process group and its leader's start time.
type innerGroup struct {
	pgid  int
	start string
}

func innerGroups(procs string) ([]innerGroup, error) {
	raw, err := os.ReadFile(procs)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	var gs []innerGroup
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		pgid, err := strconv.Atoi(f[1])
		if err != nil || pgid <= 0 || seen[pgid] {
			continue
		}
		seen[pgid] = true
		gs = append(gs, innerGroup{pgid: pgid, start: f[2]})
	}
	return gs, nil
}

// leaderOwned reports whether the group's leader is the process recorded:
// live, still leading pgid, with the recorded start time. A group whose
// leader is gone or another process is never signalled from the record.
func leaderOwned(g innerGroup) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(g.pgid), "stat"))
	if err != nil {
		return false
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return false
	}
	f := strings.Fields(s[end+1:]) // f[0] is field 3 (state): field N is f[N-3]
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" || f[0] == "x" {
		return false
	}
	return f[2] == strconv.Itoa(g.pgid) && f[19] == g.start
}

// proveInnerSettled kills every recorded group whose leader is still the
// one recorded, then proves by procfs that no live member of any recorded
// group remains within grace. A group it may not signal (leader gone or
// not the recorded one) with a live member fails the proof.
func proveInnerSettled(t *testing.T, procs string, grace time.Duration) error {
	gs, err := innerGroups(procs)
	if err != nil {
		return err
	}
	for _, g := range gs {
		if leaderOwned(g) {
			if err := syscall.Kill(-g.pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return fmt.Errorf("kill group %d: %w", g.pgid, err)
			}
		}
	}
	ctx, cancel := testkit.Deadline(t, context.Background(), grace)
	defer cancel()
	return testkit.Poll(ctx, 10*time.Millisecond, func(context.Context) (bool, error) {
		for _, g := range gs {
			alive, err := testkit.GroupAlive(g.pgid)
			if err != nil || alive {
				return false, err
			}
		}
		return true, nil
	})
}

// ownInnerGroups registers, before any launch, the settlement of the
// recorded inner groups as an owned worker of f: at teardown (after the
// bash group's own Stop) it proves them settled; a failed proof leaves the
// worker unjoined, so the fixture is kept, its directory included.
func ownInnerGroups(t *testing.T, f *testkit.Fixture, grace time.Duration) {
	done := make(chan struct{})
	f.OwnWorker(func() {
		go func() {
			if err := proveInnerSettled(t, filepath.Join(f.Dir(), "fake.procs"), grace); err != nil {
				t.Logf("inner groups not proven settled: %v", err)
				return
			}
			close(done)
		}()
	}, done, grace+time.Second)
}

type gatherRun struct {
	work string
	out  string
	err  error // the child's Join: nil on a clean exit 0
}

// runGather runs the gathering as written under bash, a testkit child of
// fixture f (its directory is WORK), with fake journalctl, dmesg and sudo
// first on PATH, a per-part budget of stepS seconds and a watchdog.
func runGather(t *testing.T, f *testkit.Fixture, journalctl string, stepS int, watchdog time.Duration) gatherRun {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("needs coreutils timeout")
	}
	work := f.Dir()
	ownInnerGroups(t, f, 5*time.Second)
	for _, d := range []string{"fake", "vol", "log"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fakes := map[string]string{
		"journalctl": journalctl,
		"dmesg":      `echo "[dmesg] nvme nvme3: fake line"`,
		"sudo":       `exit 1`, // no passwordless sudo: the gathering runs as the user
	}
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(work, "fake", name), []byte("#!/bin/sh\n"+fakeRecord+"\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"srv1.1.log", "srv2.2.log"} {
		if err := os.WriteFile(filepath.Join(work, "vol", name), []byte("holder line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	outPath := filepath.Join(work, "gather.out")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	ctx, cancel := testkit.Deadline(t, context.Background(), watchdog)
	defer cancel()
	env := append(os.Environ(), "PATH="+filepath.Join(work, "fake")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"WORK="+work, "SINCE=1", fmt.Sprintf("STEP_S=%d", stepS))
	child, err := testkit.StartChild(f, ctx, 2*time.Second, testkit.Command{Name: bash, Args: []string{"-c", gatherCmd(t)}, Env: env, Stdout: out, Stderr: out})
	if err != nil {
		t.Fatal(err)
	}
	join, stop := testkit.Deadline(t, context.Background(), watchdog+5*time.Second)
	defer stop()
	r := gatherRun{work: work, err: child.Join(join)}
	b, _ := os.ReadFile(outPath)
	r.out = string(b)
	return r
}

func readEvidence(t *testing.T, work string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(work, "log", "evidence.txt"))
	if err != nil {
		t.Fatalf("no evidence file: %v", err)
	}
	return string(b)
}

func journalctlPid(t *testing.T, work string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(work, "journalctl.pid"))
	if err != nil {
		t.Fatalf("the fake journalctl never ran: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("journalctl pid %q", raw)
	}
	return pid
}

// The gathering is best effort under its own budget: a journalctl that never
// returns is ended at the per-part budget (with its timeout group), the
// dmesg fallback and the holder copies still run, log/evidence.txt says the
// kernel log timed out, and the step exits 0 well inside the action's 2m
// timeout. The green twin: a prompt journalctl is ok and no fallback runs.
func TestL3GatheringIsBestEffortUnderItsOwnBudget(t *testing.T) {
	f := testkit.NewFixture(t)
	start := time.Now()
	r := runGather(t, f, blockingJournalctl, 1, 60*time.Second)
	if took := time.Since(start); r.err != nil || took > 20*time.Second {
		t.Fatalf("a stalled journalctl: %v after %s (want exit 0 within the budget): %s", r.err, took, r.out)
	}
	ev := readEvidence(t, r.work)
	for _, want := range []string{"kernel: timeout", "kernel_dmesg: ok", "holders: ok", "holders: 2 of 2 copied"} {
		if !strings.Contains(ev, want) {
			t.Fatalf("evidence %q lacks %q (%s)", ev, want, r.out)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(r.work, "log", "kernel.log")); !strings.Contains(string(b), "[dmesg] nvme nvme3: fake line") {
		t.Fatalf("the dmesg fallback is not in the kernel log: %q", b)
	}
	// The part's own budget ended its timeout group: proven by procfs.
	if err := proveInnerSettled(t, filepath.Join(r.work, "fake.procs"), 5*time.Second); err != nil {
		t.Fatalf("the stalled journalctl's group outlived its budget: %v", err)
	}

	g := testkit.NewFixture(t)
	r = runGather(t, g, `echo "kernel: fake line"`, 1, 60*time.Second)
	ev = readEvidence(t, r.work)
	if r.err != nil || !strings.Contains(ev, "kernel: ok") || strings.Contains(ev, "kernel_dmesg") || !strings.Contains(ev, "holders: 2 of 2 copied") {
		t.Fatalf("a prompt journalctl: %v, evidence %q (%s)", r.err, ev, r.out)
	}
}

// The watchdog path: with a part budget far past the watchdog, the watchdog
// fires while journalctl blocks inside its timeout group. The bash group's
// stop does not reach that group (the witness: journalctl still alive after
// the child is joined); the settlement kills the recorded group and procfs
// shows no member left.
func TestL3GatheringWatchdogPathSettlesTheInnerGroups(t *testing.T) {
	f := testkit.NewFixture(t)
	r := runGather(t, f, blockingJournalctl, 1000, 2*time.Second)
	if !errors.Is(r.err, context.DeadlineExceeded) {
		t.Fatalf("a 1000 s part under a 2 s watchdog: the watchdog did not fire (%v): %s", r.err, r.out)
	}
	pid := journalctlPid(t, r.work)
	if alive, err := testkit.ProcessAlive(pid); err != nil || !alive {
		t.Fatalf("after the bash group's stop the inner journalctl (pid %d) reads as %v, %v: no escaped group to settle, or a blind witness", pid, alive, err)
	}
	if err := proveInnerSettled(t, filepath.Join(r.work, "fake.procs"), 5*time.Second); err != nil {
		t.Fatalf("the settlement did not prove the inner groups stopped: %v", err)
	}
	if alive, err := testkit.ProcessAlive(pid); err != nil || alive {
		t.Fatalf("the inner journalctl (pid %d) survived the settlement: %v, %v", pid, alive, err)
	}
}

// A failed proof keeps the fixture: a recorded group whose leader's start
// time is not the one recorded (a stale record: ownership not proven) is
// never signalled, its live member fails the proof, and the fixture
// directory survives teardown. The group is a sleeper owned by a separate
// fixture, whose own stop ends it.
func TestL3GatheringFailedProofKeepsTheFixture(t *testing.T) {
	var kept string
	t.Cleanup(func() { // registered first: runs after both fixtures' teardown
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("a failed proof did not keep the fixture directory %s: %v", kept, err)
		}
		_ = os.RemoveAll(kept)
	})
	owner := testkit.NewFixture(t)
	f := testkit.NewFixture(t)
	kept = f.Dir()
	ctx, cancel := testkit.Deadline(t, context.Background(), 30*time.Second)
	defer cancel()
	sleeper, err := testkit.StartChild(owner, ctx, 2*time.Second, testkit.Command{Name: "sh", Args: []string{"-c", "exec sleep 60"}})
	if err != nil {
		t.Fatal(err)
	}
	pgid := sleeper.Pgid()
	if alive, err := testkit.GroupAlive(pgid); err != nil || !alive {
		t.Fatalf("the sleeper's group %d reads as %v, %v", pgid, alive, err)
	}
	if err := os.WriteFile(filepath.Join(f.Dir(), "fake.procs"), []byte(fmt.Sprintf("%d %d 1\n", pgid, pgid)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := proveInnerSettled(t, filepath.Join(f.Dir(), "fake.procs"), 300*time.Millisecond); err == nil {
		t.Fatal("a live group of a stale record was proven settled")
	}
	if alive, err := testkit.GroupAlive(pgid); err != nil || !alive {
		t.Fatalf("a group whose ownership was not proven was signalled: alive %v, %v", alive, err)
	}
	// The failed proof keeps the fixture: a failed join marks it stuck.
	never := make(chan struct{})
	expired, stop := testkit.Deadline(t, context.Background(), time.Millisecond)
	defer stop()
	if err := f.Join(expired, never); err == nil || !f.Stuck() {
		t.Fatalf("the fixture is not kept after a failed proof: %v, stuck %v", err, f.Stuck())
	}
}
