//go:build linux

package v3block

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pingqiu/sw-test-runner/declared"
	"github.com/pingqiu/sw-test-runner/infra"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// The children a runner call starts that must outlive the call, each
// launched the way the run launches it: through a runner child, born in a
// tool leaf that ends when the call returns. (The declared detached launch
// of every typed operation is TestCgroupDetachedDeclaredCommandReachesItsEndOnTheKernel;
// the ownership script's spawn and claim holder are
// TestCgroupStepSpawnedDaemonOutlivesItsStepOnTheKernel and
// TestCgroupDaemonLeafEndsAfterTheTeardownOnTheKernel.)

// The unit wrapper (declared.WrapperLaunch): the process of a declared
// process step started without the ownership launcher, and the holder the
// runner's unit supervision restarts (launchHolder). The launch call prints
// the process's pid and returns; the process and its wrapper must run on.
func TestCgroupWrapperLaunchedProcessOutlivesItsCallOnTheKernel(t *testing.T) {
	h, d, tmp := kernelRunStarted(t)
	t.Cleanup(func() { endLiveLeaves(t.Name(), d) })
	node := &infra.Node{IsLocal: true}
	logPath := tmp + "/holder.log"
	r := runNodeBounded(t, "launch", node, context.Background(), d, declared.WrapperLaunch([]string{"sleep", "300"}, logPath), 30*time.Second)
	if r.err != nil || r.code != 0 {
		t.Fatalf("launch: code %d, error %v, %s", r.code, r.err, r.errOut)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(r.out))
	if err != nil {
		t.Fatalf("the launch printed %q, not a pid", r.out)
	}
	pfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("the launched process %d is gone once its launch call returned: %v", pid, err)
	}
	defer unix.Close(pfd)
	t.Cleanup(func() { _ = unix.PidfdSendSignal(pfd, unix.SIGKILL, nil, 0) })
	if pidfdExited(pfd, 2*time.Second) {
		t.Fatalf("the launched process %d died with its launch call's tool leaf (exit record %q)", pid, strings.TrimSpace(cgReadFile(logPath+".exit")))
	}
	if cg := h.Root() + procCgroup(pid); !cgroupIsLive(cg) {
		t.Fatalf("the launched process %d is in %q, not a live run leaf (live: %v)", pid, cg, cgroupLiveBelow(d))
	}
	if err := cgroupEscapes(h, d, nil); err != nil {
		t.Fatalf("the census with the launched process running: %v", err)
	}
}

// The ownership script's pause: ONE detached helper stops the process,
// acknowledges, sleeps the bound and continues it, whatever the caller
// does. Launched from a runner call, the helper must outlive the call: a
// pause whose helper dies leaves the process stopped for good.
func TestCgroupPauseHelperContinuesAfterItsCallOnTheKernel(t *testing.T) {
	h, d, tmp := kernelRunStarted(t)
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
	if s.err != nil || s.code != 0 {
		t.Fatalf("spawn: code %d, error %v, %s", s.code, s.err, s.errOut)
	}
	f := strings.Fields(s.out)
	if len(f) == 0 {
		t.Fatalf("spawn printed no pid: %q", s.out)
	}
	pid, err := strconv.Atoi(f[len(f)-1])
	if err != nil {
		t.Fatalf("spawn's last line %q: %v", f[len(f)-1], err)
	}
	p := runNodeBounded(t, "pause", node, context.Background(), d, "bash "+own+" pause "+work+" "+tok+" sleeper 2", 30*time.Second)
	if p.err != nil || p.code != 0 || !strings.Contains(p.out, `"outcome":"ok"`) {
		t.Fatalf("pause: code %d, error %v, %s %s", p.code, p.err, p.out, p.errOut)
	}
	{
		ctx, cancel := testkit.Deadline(t, context.Background(), 8*time.Second)
		_ = testkit.Poll(ctx, 100*time.Millisecond, func(context.Context) (bool, error) { return pauseState(t, pid) != "T", nil })
		cancel()
	}
	if st := pauseState(t, pid); st == "T" {
		_ = syscall.Kill(pid, syscall.SIGCONT)
		t.Fatalf("the pause helper died with its call: the process %d stayed stopped 6 s past its 2 s bound", pid)
	}
	if err := cgroupEscapes(h, d, nil); err != nil {
		t.Fatalf("the census after the pause: %v", err)
	}
}

// The ownership script's cut: its fail-safe (one process, recorded in the
// ledger, armed before the table is added) deletes the table at its bound
// whatever happens to the run. Launched from a runner call, it must
// outlive the call: a cut whose fail-safe dies never heals by itself.
func TestCgroupCutFailsafeOutlivesItsCallOnTheKernel(t *testing.T) {
	needNetns(t)
	h, d, tmp := kernelRunStarted(t)
	t.Cleanup(func() { endLiveLeaves(t.Name(), d) })
	ownPath, err := filepath.Abs(ownScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	node := &infra.Node{IsLocal: true}
	env := claimEnv(t)
	nt := freeNet(t)
	n := os.Getpid() % 100000
	ns, vr, vn, table := fmt.Sprintf("cut-tco%d", n), fmt.Sprintf("cvo%dr", n), fmt.Sprintf("cvo%dn", n), fmt.Sprintf("cut-tco%d", n)
	if _, err := os.Stat("/sys/class/net/" + vr); nsExists(ns) || err == nil {
		t.Skipf("%s or %s exists before the test: not this test's", ns, vr)
	}
	run := func(name, args string) nodeRun {
		return runNodeBounded(t, name, node, context.Background(), d, strings.Join(env, " ")+" bash "+ownPath+" "+args, 60*time.Second)
	}
	w := tmp + "/run"
	if c := run("claim", "claim "+w+" 251 false"); c.err != nil || c.code != 0 {
		t.Fatalf("claim: code %d, error %v, %s %s", c.code, c.err, c.out, c.errOut)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	t.Cleanup(func() {
		own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	})
	if u := run("netns-up", "netns-up "+w+" "+tok+" "+ns+" "+nt+".1 "+nt+".2 "+vr+" "+vn); u.err != nil || u.code != 0 {
		t.Fatalf("netns-up: code %d, error %v, %s %s", u.code, u.err, u.out, u.errOut)
	}
	l, err := net.Listen("tcp", nt+".1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	nft := func(name, verb string) bool {
		r := runNodeBounded(t, name, node, context.Background(), d, "ip netns exec "+ns+" nft "+verb+" table inet "+table, 10*time.Second)
		return r.err == nil && r.code == 0
	}
	listed := func() bool { return nft("listed", "list") }
	// A fail-safe of 20 s above a 2 s cut and a 1 s barrier.
	c := run("cut", "cut "+w+" "+tok+" "+ns+" "+table+" "+nt+".1 20 2 1 "+port+" "+port+" ''")
	a := lastJSON(t, c.out)
	if c.err != nil || c.code != 0 || a.Outcome != "ok" || a.FailsafePID <= 0 || !listed() {
		t.Fatalf("cut: code %d, error %v, %+v %s", c.code, c.err, a, c.errOut)
	}
	if syscall.Kill(a.FailsafePID, 0) != nil {
		_ = nft("heal", "delete")
		t.Fatalf("the cut's fail-safe (pid %d) died with its call: the cut cannot heal by itself", a.FailsafePID)
	}
	{
		ctx, cancel := testkit.Deadline(t, context.Background(), 30*time.Second)
		_ = testkit.Poll(ctx, 200*time.Millisecond, func(context.Context) (bool, error) { return !listed(), nil })
		cancel()
	}
	if listed() {
		_ = nft("heal", "delete")
		t.Fatalf("the cut did not heal at its 20 s fail-safe bound")
	}
	if err := cgroupEscapes(h, d, nil); err != nil {
		t.Fatalf("the census after the healed cut: %v", err)
	}
}
