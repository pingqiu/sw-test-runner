//go:build linux

package v3block

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pingqiu/sw-test-runner/declared"
	"github.com/pingqiu/sw-test-runner/infra"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// The controls of the placements (the reds are cgroup_outlive_linux_test.go
// and TestCgroupDetachedDeclaredCommandReachesItsEndOnTheKernel).

// opEnds captures the op_leaf_end records of the run (the start check's
// recorder, as v3_cgroup_start sets it with a history).
func opEnds(t *testing.T) func() []map[string]any {
	t.Helper()
	var mu sync.Mutex
	var got []map[string]any
	cgroupOps.Lock()
	prev := cgroupOps.record
	cgroupOps.record = func(r map[string]any) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
		return nil
	}
	cgroupOps.Unlock()
	t.Cleanup(func() {
		cgroupOps.Lock()
		cgroupOps.record = prev
		cgroupOps.Unlock()
	})
	return func() []map[string]any {
		if _, _, stops := cgroupOpsSettled(10 * time.Second); len(stops) > 0 {
			t.Fatalf("the operation leaves' ends: %v", stops)
		}
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), got...)
	}
}

// R1: the launch answers only after the waiter is in its operation leaf. A
// waiter whose move comes 2 s late (past the point where the launch used
// to return) still runs the command to its end; the launch took the delay.
// Its leaf is ended at rc, nothing killed, and no operation leaf is left.
func TestCgroupDetachedWaiterMovedLateStillReachesItsEndOnTheKernel(t *testing.T) {
	_, d, tmp := kernelRunStarted(t)
	t.Cleanup(func() { endLiveLeaves(t.Name(), d) })
	ends := opEnds(t)
	t.Setenv("SWT_TEST_OP_MOVE_DELAY", "2")
	node := &infra.Node{IsLocal: true}
	start := time.Now()
	out, errOut, code, err := declared.RunDetached(context.Background(), node, false, tmp+"/runner-io", "echo answered", 20*time.Second, 100*time.Millisecond)
	if err != nil || code != 0 || strings.TrimSpace(out) != "answered" {
		t.Fatalf("a waiter moved 2 s late: out %q, err %q, code %d, error %v", out, errOut, code, err)
	}
	if el := time.Since(start); el < 2*time.Second {
		t.Fatalf("the launch answered %v after its start, before the waiter's late move", el)
	}
	got := ends()
	if len(got) != 1 || got[0]["at"] != "rc" || got[0]["killed"] != 0 || got[0]["state"] != "settled" || got[0]["outcome"] != "ok" {
		t.Fatalf("the operation leaf's end: %v", got)
	}
	for _, l := range cgroupLiveBelow(d) {
		if cgroupIsOpLeaf(l) {
			t.Fatalf("an operation leaf left live: %s", l)
		}
	}
}

// Every successful operation's launch directory is gone with its answer:
// the in-leaf word too, so a long soak leaves no directory per operation.
// A failed move (rc OpMoveRC) leaves none either.
func TestCgroupDetachedOpsLeaveNoLaunchDirsOnTheKernel(t *testing.T) {
	_, d, tmp := kernelRunStarted(t)
	t.Cleanup(func() { endLiveLeaves(t.Name(), d) })
	ends := opEnds(t)
	node := &infra.Node{IsLocal: true}
	io := tmp + "/runner-io"
	const n = 8
	for i := 0; i < n; i++ {
		if out, _, code, err := declared.RunDetached(context.Background(), node, false, io, "echo ok", 20*time.Second, 20*time.Millisecond); err != nil || code != 0 || strings.TrimSpace(out) != "ok" {
			t.Fatalf("operation %d: out %q, code %d, error %v", i, out, code, err)
		}
	}
	if got := ends(); len(got) != n {
		t.Fatalf("%d op_leaf_end records for %d operations", len(got), n)
	}
	left, err := os.ReadDir(io)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		names := []string{}
		if es, err := os.ReadDir(filepath.Join(io, e.Name())); err == nil {
			for _, f := range es {
				names = append(names, f.Name())
			}
		}
		t.Errorf("a launch directory left after its operation's answer: %s %v", e.Name(), names)
	}
}

// N1: at rc the leaf's end waits (up to cgroupOpSettle) for the leaf to
// empty by itself. A waiter held 0.5 s after writing rc is no straggler:
// killed 0. A process the command left behind that outlives the wait is
// one: killed 1, named, and the leaf still ends settled.
func TestCgroupOpLeafEndWaitsForTheWaiterAndCountsAStragglerOnTheKernel(t *testing.T) {
	_, d, tmp := kernelRunStarted(t)
	t.Cleanup(func() { endLiveLeaves(t.Name(), d) })
	ends := opEnds(t)
	node := &infra.Node{IsLocal: true}
	t.Setenv("SWT_TEST_OP_EXIT_DELAY", "0.5")
	if _, _, code, err := declared.RunDetached(context.Background(), node, false, tmp+"/runner-io", "true", 20*time.Second, 50*time.Millisecond); err != nil || code != 0 {
		t.Fatalf("the held waiter's command: code %d, %v", code, err)
	}
	t.Setenv("SWT_TEST_OP_EXIT_DELAY", "")
	if _, _, code, err := declared.RunDetached(context.Background(), node, false, tmp+"/runner-io", "sleep 60 >/dev/null 2>&1 & echo left", 20*time.Second, 50*time.Millisecond); err != nil || code != 0 {
		t.Fatalf("the straggler's command: code %d, %v", code, err)
	}
	got := ends()
	if len(got) != 2 {
		t.Fatalf("op_leaf_end records: %v", got)
	}
	if got[0]["killed"] != 0 || got[0]["state"] != "settled" || got[0]["outcome"] != "ok" {
		t.Fatalf("a waiter held after its rc was counted as a straggler: %v", got[0])
	}
	procs, _ := json.Marshal(got[1]["killed_procs"])
	if got[1]["killed"] != 1 || got[1]["state"] != "settled" || !strings.Contains(string(procs), "sleep") {
		t.Fatalf("a straggler that outlived its command: %v", got[1])
	}
	// The straggler's record leads to its operation: its launch directory.
	for _, g := range got {
		if l, _ := g["launch"].(string); !strings.HasPrefix(l, tmp+"/runner-io/") {
			t.Fatalf("an op_leaf_end that names no launch directory: %v", g)
		}
	}
}

// A waiter that cannot move into its operation leaf runs nothing: exit
// OpMoveRC with the move's error, the command's effect absent, the leaf
// ended at rc.
func TestDetachedWaiterThatCannotMoveRunsNothing(t *testing.T) {
	needLinux(t)
	tmp := t.TempDir()
	var at []string
	var mu sync.Mutex
	declared.SetOpLeaves(func(string, time.Duration) (declared.OpLeaf, error) {
		return declared.OpLeaf{Dir: tmp + "/not-a-cgroup", End: func(a string) { mu.Lock(); at = append(at, a); mu.Unlock() }}, nil
	})
	t.Cleanup(func() { declared.SetOpLeaves(nil) })
	marker := tmp + "/ran"
	out, errOut, code, err := declared.RunDetached(context.Background(), &infra.Node{IsLocal: true}, false, tmp+"/runner-io", "echo ran > "+marker, 15*time.Second, 50*time.Millisecond)
	if err != nil || code != declared.OpMoveRC || !strings.Contains(errOut, "cgroup.procs") {
		t.Fatalf("a waiter that cannot move: out %q, err %q, code %d, error %v", out, errOut, code, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command ran although its waiter was not in its leaf")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(at) != 1 || at[0] != "rc" {
		t.Fatalf("the leaf's ends: %v", at)
	}
}

// R1 for the unit wrapper: a move into the daemon leaf 1 s late still
// places the process before its launch answers; a move that fails starts
// nothing and names why.
func TestCgroupWrapperPlacedLateOrRefusedOnTheKernel(t *testing.T) {
	_, d, tmp := kernelRunStarted(t)
	t.Cleanup(func() { endLiveLeaves(t.Name(), d) })
	node := &infra.Node{IsLocal: true}
	t.Setenv("SWT_TEST_DAEMON_MOVE_DELAY", "1")
	r := runNodeBounded(t, "late", node, context.Background(), d, declared.WrapperLaunch([]string{"sleep", "300"}, tmp+"/late.log"), 30*time.Second)
	pid, err := strconv.Atoi(strings.TrimSpace(r.out))
	if r.err != nil || r.code != 0 || err != nil {
		t.Fatalf("a late move: code %d, error %v, %q %s", r.code, r.err, r.out, r.errOut)
	}
	pfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("the late-placed process %d is gone: %v", pid, err)
	}
	defer unix.Close(pfd)
	t.Cleanup(func() { _ = unix.PidfdSendSignal(pfd, unix.SIGKILL, nil, 0) })
	if pidfdExited(pfd, 2*time.Second) {
		t.Fatalf("the late-placed process %d died with its call", pid)
	}
	if got := procCgroup(pid); got != strings.TrimPrefix(cgroupDaemonPath(), "/sys/fs/cgroup") {
		t.Fatalf("the late-placed process %d is in %q, not the daemon leaf %s", pid, got, cgroupDaemonPath())
	}
	t.Setenv("SWT_TEST_DAEMON_MOVE_DELAY", "")
	t.Setenv(cgroupDaemonEnv, tmp+"/not-a-cgroup")
	r = runNodeBounded(t, "refused", node, context.Background(), d, declared.WrapperLaunch([]string{"sleep", "300"}, tmp+"/refused.log"), 30*time.Second)
	if r.code == 0 || !strings.Contains(r.errOut, "cannot be moved into the daemon leaf") {
		t.Fatalf("a refused move: code %d, %q %s", r.code, r.out, r.errOut)
	}
	if _, err := os.Stat(tmp + "/refused.log.pid"); err == nil {
		t.Fatal("a refused move started the process")
	}
}

// R1 for the ownership script's helpers: a pause whose helper is placed
// 1 s late still continues the process at its bound, and the helper is in
// the ledger as pause-helper; a pause whose helper cannot be placed is
// refused and stops nothing.
func TestCgroupPauseHelperPlacedLateOrRefusedOnTheKernel(t *testing.T) {
	_, d, tmp := kernelRunStarted(t)
	own, err := filepath.Abs(ownScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	node := &infra.Node{IsLocal: true}
	work := tmp + "/work"
	c := runNodeBounded(t, "claim", node, context.Background(), d, "bash "+own+" claim "+work, 30*time.Second)
	if c.err != nil || c.code != 0 {
		t.Fatalf("claim: code %d, error %v, %s", c.code, c.err, c.errOut)
	}
	tok := strings.TrimSpace(c.out)
	t.Cleanup(func() {
		_ = runNodeBounded(t, "teardown", node, context.Background(), d, "bash "+own+" teardown "+work+" "+tok+" nqn.test.none-", 90*time.Second)
		endLiveLeaves(t.Name(), d)
	})
	if err := os.MkdirAll(work+"/log", 0o755); err != nil {
		t.Fatal(err)
	}
	s := runNodeBounded(t, "spawn", node, context.Background(), d, "bash "+own+" spawn "+work+" "+tok+" sleeper -- sleep 300", 30*time.Second)
	f := strings.Fields(s.out)
	if s.code != 0 || len(f) == 0 {
		t.Fatalf("spawn: code %d, %q %s", s.code, s.out, s.errOut)
	}
	pid, _ := strconv.Atoi(f[len(f)-1])
	p := runNodeBounded(t, "pause", node, context.Background(), d, "OWN_TEST_LEAF_DELAY=1 bash "+own+" pause "+work+" "+tok+" sleeper 2", 30*time.Second)
	if p.code != 0 || !strings.Contains(p.out, `"outcome":"ok"`) {
		t.Fatalf("a late-placed pause: code %d, %s %s", p.code, p.out, p.errOut)
	}
	if !strings.Contains(readFile(t, work+"/owned"), " pause-helper") {
		t.Fatalf("the pause helper is not in the ledger:\n%s", readFile(t, work+"/owned"))
	}
	{
		ctx, cancel := testkit.Deadline(t, context.Background(), 8*time.Second)
		_ = testkit.Poll(ctx, 100*time.Millisecond, func(context.Context) (bool, error) { return pauseState(t, pid) != "T", nil })
		cancel()
	}
	if pauseState(t, pid) == "T" {
		t.Fatal("a late-placed pause helper did not continue the process at its bound")
	}
	r := runNodeBounded(t, "refused", node, context.Background(), d, "SWT_DAEMON_CGROUP=/sys/fs/cgroup/not-a-leaf-"+cgroupToken()+" bash "+own+" pause "+work+" "+tok+" sleeper 2", 30*time.Second)
	if r.code != 2 || !strings.Contains(r.out, `"outcome":"refused"`) || pauseState(t, pid) == "T" {
		t.Fatalf("a pause whose helper cannot be placed: code %d, %s %s (state %s)", r.code, r.out, r.errOut, pauseState(t, pid))
	}
}
