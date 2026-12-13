//go:build linux

package v3block

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// The serving wait's controls and the launched-argv check run their bash as
// a testkit child of a testkit fixture: the child's process group is killed
// at its watchdog, at bash's exit or at Stop, and the fixture's dir is
// removed only after procfs proves the group stopped (an unreadable or
// malformed procfs fails the proof and keeps the fixture).

// childGrace bounds each child's group settlement after its kill.
const childGrace = 5 * time.Second

// serveRun is one run of servingWaitCmd under bash in its own fixture.
type serveRun struct {
	fx       *testkit.Fixture
	child    *testkit.Child
	out      string
	start    time.Time
	watchdog time.Duration
}

// startServingWait starts servingWaitCmd under bash with the fake v3ctl
// script fake and bound seconds, its watchdog after watchdog.
func startServingWait(t *testing.T, fake string, bound int, watchdog time.Duration) *serveRun {
	t.Helper()
	bash := serveWaitBash(t)
	fx := testkit.NewFixture(t)
	work := fx.Dir()
	for _, d := range []string{"bin", "log"} {
		if err := os.MkdirAll(filepath.Join(work, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "bin", "v3ctl"), []byte("#!/bin/sh\n"+fake+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(work, "out.txt")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	fx.Cleanup(func() { out.Close() })
	ctx, cancel := testkit.Deadline(t, context.Background(), watchdog)
	t.Cleanup(cancel)
	r := &serveRun{fx: fx, out: outPath, start: time.Now(), watchdog: watchdog}
	r.child, err = testkit.StartChild(fx, ctx, childGrace, testkit.Command{
		Name:   bash,
		Args:   []string{"-c", servingWaitCmd},
		Env:    append(os.Environ(), "WORK="+work, "MP=1", fmt.Sprintf("BOUND=%d", bound)),
		Stdout: out,
		Stderr: out,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// join waits (bounded: the watchdog plus the settlement) for the run and
// reports its output, its result, its duration and whether the watchdog
// ended it.
func (r *serveRun) join(t *testing.T) (out string, err error, took time.Duration, watchdog bool) {
	t.Helper()
	ctx, cancel := testkit.Deadline(t, context.Background(), r.watchdog+2*childGrace)
	defer cancel()
	err = r.child.Join(ctx)
	took = time.Since(r.start)
	raw, _ := os.ReadFile(r.out)
	return string(raw), err, took, err != nil && strings.Contains(err.Error(), "child watchdog")
}

// pidIn polls (bounded) until name in the run's dir holds a pid.
func (r *serveRun) pidIn(t *testing.T, name string) int {
	t.Helper()
	ctx, cancel := testkit.Deadline(t, context.Background(), 5*time.Second)
	defer cancel()
	var pid int
	err := testkit.Poll(ctx, 20*time.Millisecond, func(context.Context) (bool, error) {
		raw, err := os.ReadFile(filepath.Join(r.fx.Dir(), name))
		if err != nil {
			return false, nil
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pid > 0, nil
	})
	if err != nil {
		t.Fatalf("%s never held a pid: %v", name, err)
	}
	return pid
}

func mustAlive(t *testing.T, pid int) bool {
	t.Helper()
	alive, err := testkit.ProcessAlive(pid)
	if err != nil {
		t.Fatalf("procfs for pid %d: %v", pid, err)
	}
	return alive
}

// The wait, run as written with a fake v3ctl and a 3 s bound: a prompt
// answer passes; an answer after the bound is refused; a master that never
// answers is refused at the bound, never at the 20 s watchdog.
func TestServingWaitHonorsItsBound(t *testing.T) {
	for _, c := range []struct {
		name, fake string
		wantOK     bool
		within     time.Duration
	}{
		{"prompt answer", "exit 1", true, 3 * time.Second},
		{"late answer", "sleep 4; exit 1", false, 6 * time.Second},
		{"never answers", "exit 3", false, 6 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, err, took, watchdog := startServingWait(t, c.fake, 3, 20*time.Second).join(t)
			if watchdog {
				t.Fatalf("ended by its 20 s watchdog after %s: the 3 s bound was not honored: %s", took, out)
			}
			if (err == nil) != c.wantOK {
				t.Fatalf("result %v, want ok=%v: %s", err, c.wantOK, out)
			}
			if took > c.within {
				t.Fatalf("took %s, want within %s: %s", took, c.within, out)
			}
			if c.name == "late answer" && !strings.Contains(out, "after the 3 s bound") {
				t.Fatalf("a late answer must be refused for arriving after the bound: %s", out)
			}
		})
	}
}

// blockingFakeParent records its pid and its parent's (the bash running the
// wait), then blocks forever (exec keeps the pid).
const blockingFakeParent = `echo $PPID > "$WORK/bash.pid"; echo $$ > "$WORK/fake.pid"; exec sleep 1000`

// The watchdog reaches the in-flight call, not only bash. The witness first
// reads the blocked call as alive (it can see a live process: a witness that
// called every process dead would pass vacuously), then dead once the
// watchdog's group kill is proven.
func TestServingWaitWatchdogKillsAnInFlightCall(t *testing.T) {
	r := startServingWait(t, blockingFakeParent, 60, 2*time.Second)
	pid := r.pidIn(t, "fake.pid")
	if !mustAlive(t, pid) {
		t.Fatalf("the blocked fake v3ctl (pid %d) reads as dead before any kill: the witness cannot see a live call", pid)
	}
	out, _, took, watchdog := r.join(t)
	if !watchdog {
		t.Fatalf("the 2 s watchdog did not end a call blocked under a 60 s bound (took %s): %s", took, out)
	}
	if mustAlive(t, pid) {
		t.Fatalf("the in-flight fake v3ctl (pid %d) outlived the watchdog", pid)
	}
}

// The negative of a bash-only kill: bash dies alone (SIGKILL to its pid, not
// its group), and its in-flight call does not survive it: bash's exit ends
// the whole group, long before the 20 s watchdog.
func TestServingWaitBashOnlyKillLeavesNoSurvivor(t *testing.T) {
	r := startServingWait(t, blockingFakeParent, 60, 20*time.Second)
	pid, bash := r.pidIn(t, "fake.pid"), r.pidIn(t, "bash.pid")
	if !mustAlive(t, pid) || !mustAlive(t, bash) {
		t.Fatalf("before the kill: fake %d alive=%v, bash %d alive=%v", pid, mustAlive(t, pid), bash, mustAlive(t, bash))
	}
	if err := syscall.Kill(bash, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	out, err, took, watchdog := r.join(t)
	if watchdog || took > 10*time.Second {
		t.Fatalf("the group was ended by the watchdog (took %s), not by bash's exit: %v: %s", took, err, out)
	}
	if err == nil {
		t.Fatalf("a bash killed by SIGKILL reported success: %s", out)
	}
	if mustAlive(t, pid) {
		t.Fatalf("after a bash-only kill the in-flight fake v3ctl (pid %d) survived", pid)
	}
}

// fakeOwn stands in for m0-own.sh: each spawn of blockmaster records the
// argv bash built for it (after "--"), NUL-separated; every other call
// succeeds and does nothing.
const fakeOwn = `[ "$1" = spawn ] || exit 0
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
case "$1" in */bin/blockmaster) printf '%s\0' "$@" > "$WORK/blockmaster.argv" ;; esac
exit 0`

// launchedArgv runs a spawn exec's cmd under bash as a testkit child, with
// its env (template values given a placeholder) and m0-own.sh replaced by
// fakeOwn, and returns the argv bash built for blockmaster (without the
// binary).
func launchedArgv(t *testing.T, a tr.Action) []string {
	t.Helper()
	bash := serveWaitBash(t)
	fx := testkit.NewFixture(t)
	work := fx.Dir()
	own := filepath.Join(work, "own.sh")
	if err := os.WriteFile(own, []byte(fakeOwn+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(work, "out.txt")
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	fx.Cleanup(func() { out.Close() })
	env := os.Environ()
	for k, v := range a.Params {
		if !strings.HasPrefix(k, "env.") {
			continue
		}
		if strings.Contains(v, "{{") {
			v = "1"
		}
		env = append(env, strings.TrimPrefix(k, "env.")+"="+v)
	}
	ctx, cancel := testkit.Deadline(t, context.Background(), 20*time.Second)
	defer cancel()
	child, err := testkit.StartChild(fx, ctx, childGrace, testkit.Command{
		Name: bash, Args: []string{"-c", a.Params["cmd"]},
		Env:    append(env, "WORK="+work, "OWN="+own),
		Stdout: out, Stderr: out,
	})
	if err != nil {
		t.Fatal(err)
	}
	jctx, jcancel := testkit.Deadline(t, context.Background(), 20*time.Second+2*childGrace)
	defer jcancel()
	if err := child.Join(jctx); err != nil {
		raw, _ := os.ReadFile(outPath)
		t.Fatalf("the spawn exec under bash: %v: %s", err, raw)
	}
	raw, err := os.ReadFile(filepath.Join(work, "blockmaster.argv"))
	if errors.Is(err, os.ErrNotExist) {
		t.Fatal("no blockmaster spawn recorded")
	}
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(argv) == 0 || !strings.HasSuffix(argv[0], "/bin/blockmaster") {
		t.Fatalf("the recorded argv does not start with blockmaster: %q", argv)
	}
	return argv[1:]
}

// The launched argv as bash builds it: each scenario's spawn exec, run with
// a recording m0-own.sh, hands blockmaster an argv the product parses whole.
// The negatives run the same way: bash turns a literal backslash-n into the
// token n, after a value flag or after the boolean --workspace-rpc.
func TestMasterPhasesLaunchedArgvAsBashBuildsIt(t *testing.T) {
	for _, name := range servingWaitScenarios {
		s := servingWaitScenario(t, name)
		ph, i := masterSpawn(t, name, s)
		argv := launchedArgv(t, ph.Actions[i])
		if err := checkLaunchedArgv(argv, launchFlags(name)...); err != nil {
			t.Errorf("%s: the launched argv %q: %v", name, argv, err)
		}
	}
	for what, line := range strayArgv {
		a := tr.Action{Params: map[string]string{"cmd": `bash "$OWN" spawn "$WORK" t blockmaster 1 -- ` + line, "env.MP": "1"}}
		argv := launchedArgv(t, a)
		if err := checkLaunchedArgv(argv, launchFlags("l8-snapshot-storm")...); err == nil || !strings.Contains(err.Error(), "not a flag") {
			t.Errorf("a literal backslash-n %s, launched argv %q: %v; want refused", what, argv, err)
		}
	}
}
