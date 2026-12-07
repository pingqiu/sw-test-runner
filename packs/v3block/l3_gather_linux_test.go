//go:build linux

package v3block

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// Every child the gathering test starts, and where its ownership is
// recorded:
//
//   - bash running the step: a testkit child (StartChild): its own process
//     group, stopped and proven empty by the child's watchdog and Stop.
//   - every coreutils timeout the step runs (its single call site is part:
//     sudo probe, kernel, kernel_dmesg, holders, chown, inventory): GNU
//     timeout makes its pid a new process group; the timeout wrapper first
//     on PATH appends "group PID START" to WORK/fake.procs before it execs
//     the real timeout, at the group's ownership boundary. Everything a part
//     runs (sudo, journalctl, dmesg, sh, cp, ls, wc) is in that group.
//   - the fakes (journalctl, dmesg, sudo, cp) append "proc PID START": a
//     fake that leaves its group is still accounted for.
//   - commands bash runs itself (mkdir, cat, ls, wc, id): bash's group.
//   - the failed-proof control's helper: the test binary, a testkit child.
//
// The settlement (a fixture-owned worker, registered before launch) kills
// a recorded group only while its leader is still the recorded process,
// then proves by procfs every recorded group empty and every recorded
// process gone. A malformed record, a group it may not signal with a live
// member, or a live recorded process (one that left its group) fails the
// proof: the worker stays unjoined and the fixture, its directory
// included, is kept for inspection.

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

// procRecord appends "KIND PID START" for the running shell ($$); the start
// time is field 22 of /proc/PID/stat (no comm here has a space).
func procRecord(kind string) string {
	return `echo "` + kind + ` $$ $(cut -d' ' -f22 /proc/$$/stat)" >> "$WORK/fake.procs"`
}

const (
	blockingJournalctl = `echo $$ > "$WORK/journalctl.pid"; exec sleep 1000`
	blockingCp         = `echo $$ > "$WORK/cp.pid"; exec sleep 1000`
	promptJournalctl   = `echo "kernel: fake line"`
	// escapingJournalctl starts a grandchild that leaves the timeout group
	// (setsid) and records itself, then answers: neither the group kill nor
	// timeout's signal to its direct child reaches it, the real failed-proof
	// path.
	// It also records itself in ESCAPEE_FILE, the control's own fixture, so
	// the control settles it whatever the helper's fixture did.
	escapingJournalctl = `setsid sh -c 'r="proc $$ $(cut -d" " -f22 /proc/$$/stat)"; echo "$r" >> "$WORK/fake.procs"; [ -z "${ESCAPEE_FILE:-}" ] || echo "$r" >> "$ESCAPEE_FILE"; echo $$ > "$WORK/escapee.pid"; exec sleep 120' < /dev/null > /dev/null 2>&1 &
echo "kernel: fake line"`
)

// record is one row of WORK/fake.procs.
type procsRow struct {
	group bool // a timeout's process group (pgid = pid); else one process
	pid   int
	start string
}

var recordRe = regexp.MustCompile(`^(group|proc) ([1-9][0-9]*) ([0-9]+)$`)

// procsRows parses every row; any row that is not a record is an error: a
// launched child with no readable record is unproven, never skipped.
func procsRows(procs string) ([]procsRow, error) {
	raw, err := os.ReadFile(procs)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs []procsRow
	for i, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		m := recordRe.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("fake.procs row %d is not a record: %q", i+1, line)
		}
		pid, _ := strconv.Atoi(m[2])
		rs = append(rs, procsRow{group: m[1] == "group", pid: pid, start: m[3]})
	}
	return rs, nil
}

// procStat is pid's state, process group and start time from procfs
// (ok false: no such process).
func procStat(pid int) (state string, pgrp int, start string, ok bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", 0, "", false
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return "", 0, "", false
	}
	f := strings.Fields(s[end+1:]) // f[0] is field 3: field N is f[N-3]
	if len(f) < 20 {
		return "", 0, "", false
	}
	pgrp, _ = strconv.Atoi(f[2])
	return f[0], pgrp, f[19], true
}

func liveState(state string) bool { return state != "Z" && state != "X" && state != "x" }

// recordedAlive reports whether the recorded process itself still runs (a
// reused pid, with another start time, is not it).
func recordedAlive(r procsRow) bool {
	state, _, start, ok := procStat(r.pid)
	return ok && liveState(state) && start == r.start
}

// killOwnedGroups kills each recorded group whose leader is still the
// recorded process, leading its group. Nothing else is signalled: not a
// group whose leader is gone or another process, not a recorded process
// outside its group (an escapee is kept for inspection).
func killOwnedGroups(rs []procsRow) error {
	for _, r := range rs {
		if !r.group {
			continue
		}
		state, pgrp, start, ok := procStat(r.pid)
		if !ok || !liveState(state) || pgrp != r.pid || start != r.start {
			continue
		}
		if err := syscall.Kill(-r.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("kill group %d: %w", r.pid, err)
		}
	}
	return nil
}

// observeSettled proves, without signalling anything, that every recorded
// group has no live member and every recorded process is gone, within grace.
func observeSettled(t *testing.T, procs string, grace time.Duration) error {
	rs, err := procsRows(procs)
	if err != nil {
		return err
	}
	ctx, cancel := testkit.Deadline(t, context.Background(), grace)
	defer cancel()
	return testkit.Poll(ctx, 10*time.Millisecond, func(context.Context) (bool, error) {
		for _, r := range rs {
			if r.group {
				if alive, err := testkit.GroupAlive(r.pid); err != nil || alive {
					return false, err
				}
			} else if recordedAlive(r) {
				return false, nil
			}
		}
		return true, nil
	})
}

// settle kills the owned groups, then proves everything recorded gone.
func settle(t *testing.T, procs string, grace time.Duration) error {
	rs, err := procsRows(procs)
	if err != nil {
		return err
	}
	if err := killOwnedGroups(rs); err != nil {
		return err
	}
	return observeSettled(t, procs, grace)
}

// ownGathering registers, before any launch, the settlement as an owned
// worker of f: at teardown (after the bash child's own Stop) it settles the
// recorded groups; a failed proof leaves the worker unjoined, so the
// fixture and its directory are kept.
func ownGathering(t *testing.T, f *testkit.Fixture, grace time.Duration) {
	done := make(chan struct{})
	f.OwnWorker(func() {
		go func() {
			if err := settle(t, filepath.Join(f.Dir(), "fake.procs"), grace); err != nil {
				t.Logf("gathering not proven settled: %v", err)
				return
			}
			close(done)
		}()
	}, done, grace+time.Second)
}

type gatherFakes struct{ journalctl, cp string }

type gatherRun struct {
	work, out string
	err       error // the child's Join: nil on a clean exit 0
}

// runGather runs the gathering as written under bash, a testkit child of
// fixture f (its directory is WORK), with the timeout wrapper and the fakes
// first on PATH, a per-part budget of stepS seconds and a watchdog.
func runGather(t *testing.T, f *testkit.Fixture, fakes gatherFakes, stepS int, watchdog time.Duration) gatherRun {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	realTimeout, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("needs coreutils timeout")
	}
	work := f.Dir()
	ownGathering(t, f, 5*time.Second)
	for _, d := range []string{"fake", "vol", "log"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	scripts := map[string]string{
		"timeout":    procRecord("group") + "\nexec " + strconv.Quote(realTimeout) + ` "$@"`,
		"journalctl": procRecord("proc") + "\n" + fakes.journalctl,
		"dmesg":      procRecord("proc") + "\n" + `echo "[dmesg] nvme nvme3: fake line"`,
		"sudo":       procRecord("proc") + "\nexit 1", // no passwordless sudo: the gathering runs as the user
	}
	if fakes.cp != "" {
		scripts["cp"] = procRecord("proc") + "\n" + fakes.cp
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(work, "fake", name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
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

func pidFile(t *testing.T, work, name string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(work, name))
	if err != nil {
		t.Fatalf("%s: the fake never ran: %v", name, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("%s: %q", name, raw)
	}
	return pid
}

// The gathering is best effort under its own budget: a journalctl that never
// returns is ended at the per-part budget (by its timeout group), the dmesg
// fallback and the holder copies still run, log/evidence.txt says the
// kernel log timed out, and the step exits 0 well inside the action's 2m
// timeout. The check that the group ended only observes: it signals nothing.
// Every timeout invocation is recorded (six parts). The green twin: a
// prompt journalctl is ok and no fallback runs.
func TestL3GatheringIsBestEffortUnderItsOwnBudget(t *testing.T) {
	f := testkit.NewFixture(t)
	start := time.Now()
	r := runGather(t, f, gatherFakes{journalctl: blockingJournalctl}, 1, 60*time.Second)
	if took := time.Since(start); r.err != nil || took > 20*time.Second {
		t.Fatalf("a stalled journalctl: %v after %s (want exit 0 within the budget): %s", r.err, took, r.out)
	}
	ev := readEvidence(t, r.work)
	for _, want := range []string{"sudo: failed", "kernel: timeout", "kernel_dmesg: ok", "holders: ok", "inventory: ok", "holders: 2 of 2 copied"} {
		if !strings.Contains(ev, want) {
			t.Fatalf("evidence %q lacks %q (%s)", ev, want, r.out)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(r.work, "log", "kernel.log")); !strings.Contains(string(b), "[dmesg] nvme nvme3: fake line") {
		t.Fatalf("the dmesg fallback is not in the kernel log: %q", b)
	}
	rs, err := procsRows(filepath.Join(r.work, "fake.procs"))
	groups := 0
	for _, rec := range rs {
		if rec.group {
			groups++
		}
	}
	if err != nil || groups != 5 { // sudo, kernel, kernel_dmesg, holders, inventory (no chown without sudo)
		t.Fatalf("recorded timeout groups: %d, %v; want 5: %v", groups, err, rs)
	}
	if err := observeSettled(t, filepath.Join(r.work, "fake.procs"), 5*time.Second); err != nil {
		t.Fatalf("the stalled journalctl's group outlived its budget: %v", err)
	}

	g := testkit.NewFixture(t)
	r = runGather(t, g, gatherFakes{journalctl: promptJournalctl}, 1, 60*time.Second)
	ev = readEvidence(t, r.work)
	if r.err != nil || !strings.Contains(ev, "kernel: ok") || strings.Contains(ev, "kernel_dmesg") || !strings.Contains(ev, "holders: 2 of 2 copied") {
		t.Fatalf("a prompt journalctl: %v, evidence %q (%s)", r.err, ev, r.out)
	}
}

// The watchdog path, at an early and a late stage: with a part budget far
// past the watchdog, the watchdog fires while journalctl (kernel part) or
// cp (holders part) blocks inside its timeout group. The bash child's stop
// does not reach that group (the witness: the fake still alive after the
// child is joined); the group is recorded, and the settlement kills it and
// proves everything recorded gone.
func TestL3GatheringWatchdogPathSettlesTheInnerGroups(t *testing.T) {
	for _, c := range []struct {
		name  string
		fakes gatherFakes
		pid   string
	}{
		{"kernel part", gatherFakes{journalctl: blockingJournalctl}, "journalctl.pid"},
		{"holders part", gatherFakes{journalctl: promptJournalctl, cp: blockingCp}, "cp.pid"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := testkit.NewFixture(t)
			r := runGather(t, f, c.fakes, 1000, 2*time.Second)
			if !errors.Is(r.err, context.DeadlineExceeded) {
				t.Fatalf("a 1000 s part under a 2 s watchdog: the watchdog did not fire (%v): %s", r.err, r.out)
			}
			pid := pidFile(t, r.work, c.pid)
			_, pgrp, _, ok := procStat(pid)
			if alive, err := testkit.ProcessAlive(pid); err != nil || !alive || !ok {
				t.Fatalf("after the bash child's stop the blocked fake (pid %d) reads as %v, %v: no escaped group to settle, or a blind witness", pid, alive, err)
			}
			rs, err := procsRows(filepath.Join(r.work, "fake.procs"))
			recorded := false
			for _, rec := range rs {
				recorded = recorded || (rec.group && rec.pid == pgrp)
			}
			if err != nil || !recorded {
				t.Fatalf("the blocked fake's group %d is not recorded (%v): %v", pgrp, err, rs)
			}
			if err := settle(t, filepath.Join(r.work, "fake.procs"), 5*time.Second); err != nil {
				t.Fatalf("the settlement did not prove everything recorded gone: %v", err)
			}
			if alive, err := testkit.ProcessAlive(pid); err != nil || alive {
				t.Fatalf("the blocked fake (pid %d) survived the settlement: %v, %v", pid, alive, err)
			}
		})
	}
}

// A malformed record is unproven, never skipped.
func TestL3GatheringMalformedRecordIsUnproven(t *testing.T) {
	f := testkit.NewFixture(t)
	p := filepath.Join(f.Dir(), "fake.procs")
	if err := os.WriteFile(p, []byte("group 12x 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := observeSettled(t, p, 100*time.Millisecond); err == nil {
		t.Fatal("a malformed record was proven settled")
	}
}

const gatherHelperEnv = "L3_GATHER_ESCAPE_HELPER"

// TestL3GatheringEscapeHelper is not a test of its own: the failed-proof
// control runs it as a child. Its journalctl leaves its timeout group, so
// the group kill cannot reach it; the registered settlement must reject the
// proof (the recorded process lives) and keep the fixture. It fails, by
// design, through the fixture's own teardown.
func TestL3GatheringEscapeHelper(t *testing.T) {
	if os.Getenv(gatherHelperEnv) != "1" {
		t.Skip("run by TestL3GatheringFailedProofKeepsTheFixture")
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("needs setsid")
	}
	f := testkit.NewFixture(t)
	r := runGather(t, f, gatherFakes{journalctl: escapingJournalctl}, 1, 60*time.Second)
	escapee, _ := os.ReadFile(filepath.Join(r.work, "escapee.pid"))
	t.Logf("helper gathering: %v; escapee pid %s", r.err, strings.TrimSpace(string(escapee)))
}

// A failed proof keeps the fixture, through the real registered cleanup:
// the helper's gathering leaves a recorded journalctl outside its group;
// its fixture teardown must report the settlement unproven and keep the
// directory. This control then kills the escapee from the record it also
// wrote here (only while it is the recorded process; so also when the
// helper's fixture did not keep it) and removes the kept directory.
func TestL3GatheringFailedProofKeepsTheFixture(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("needs setsid")
	}
	f := testkit.NewFixture(t)
	outPath := filepath.Join(f.Dir(), "helper.out")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	var kept string
	escapees := filepath.Join(f.Dir(), "escapee.procs")
	t.Cleanup(func() { // after the helper is joined: settle the escapee (from this fixture's own record), then the kept directory
		rs, err := procsRows(escapees)
		if err != nil {
			t.Errorf("escapee record: %v", err)
		}
		for _, r := range rs {
			if !r.group && recordedAlive(r) {
				_ = syscall.Kill(r.pid, syscall.SIGKILL)
			}
		}
		if err := observeSettled(t, escapees, 5*time.Second); err != nil {
			t.Errorf("the helper's escapee outlived its kill: %v", err)
			return
		}
		if kept != "" {
			_ = os.RemoveAll(kept)
		}
	})
	ctx, cancel := testkit.Deadline(t, context.Background(), 90*time.Second)
	defer cancel()
	child, err := testkit.StartChild(f, ctx, 5*time.Second, testkit.Command{
		Name: os.Args[0], Args: []string{"-test.run=^TestL3GatheringEscapeHelper$", "-test.v", "-test.count=1"},
		Env: append(os.Environ(), gatherHelperEnv+"=1", "ESCAPEE_FILE="+escapees), Stdout: out, Stderr: out})
	if err != nil {
		t.Fatal(err)
	}
	join, stop := testkit.Deadline(t, context.Background(), 100*time.Second)
	defer stop()
	joinErr := child.Join(join)
	b, _ := os.ReadFile(outPath)
	text := string(b)
	if m := regexp.MustCompile(`stuck fixture preserved at (\S+)`).FindStringSubmatch(text); m != nil {
		kept = m[1]
	}
	var exit *exec.ExitError
	if !errors.As(joinErr, &exit) || exit.ExitCode() == 0 {
		t.Fatalf("the helper did not fail through its teardown (%v):\n%s", joinErr, text)
	}
	if !strings.Contains(text, "gathering not proven settled") || !strings.Contains(text, "settle fixture worker") || kept == "" {
		t.Fatalf("the helper's teardown did not reject the proof and keep the fixture:\n%s", text)
	}
	if _, err := os.Stat(filepath.Join(kept, "fake.procs")); err != nil {
		t.Fatalf("the kept fixture directory %s is gone after the failed proof: %v", kept, err)
	}
}
