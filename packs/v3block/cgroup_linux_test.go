//go:build linux

package v3block

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/childcg"
)

// Review round 3, red controls on the kernel: each needs a delegated
// cgroup v2 subtree (the test binary run inside, for example,
// systemd-run --wait -p Delegate=yes -p User=<user>; a --scope started
// with --uid stays root-owned). Without one each skips with the
// start check's typed reason, unless REQUIRE_CGROUP_DELEGATION=1, which
// makes it fail. Every process a control starts is born in a test leaf
// and ended by that leaf's (or the test tree's) cgroup.kill, never by a
// stored id; that cleanup runs before any directory cleanup.

// cgTree is one control's subtree: top (below the test binary's own
// cgroup), D = top/run with D/supervisor, and a temporary directory.
type cgTree struct {
	h        cgroupOS
	self     string
	top, d   string
	tmp      string
	children []string
}

func cgroupTestTree(t *testing.T) cgTree {
	t.Helper()
	tmp := t.TempDir() // first: its removal runs after the tree's kill (cleanups run last registered first)
	h := newCgroupHost()
	self, err := cgroupPrecheck(h)
	if err != nil {
		if os.Getenv("REQUIRE_CGROUP_DELEGATION") == "1" {
			t.Fatalf("no delegated cgroup v2 subtree (REQUIRE_CGROUP_DELEGATION=1): %v", err)
		}
		t.Skipf("no delegated cgroup v2 subtree: %v", err)
	}
	top := fmt.Sprintf("%s/t-%d-%d", self, os.Getpid(), time.Now().UnixNano())
	for _, p := range []string{top, top + "/run", top + "/run/supervisor"} {
		if err := h.Mkdir(p); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { endTree(t.Name(), top) })
	return cgTree{h: h, self: self, top: top, d: top + "/run", tmp: tmp}
}

// endTree ends every process below top by its cgroup.kill, proves it
// empty within 10 s, and removes its cgroups, or stops the test binary.
func endTree(name, top string) {
	if err := os.WriteFile(top+"/cgroup.kill", []byte("1"), 0); err != nil {
		failStop(name, "the test tree's cgroup.kill: "+err.Error())
	}
	if !waitEmpty(top, 10*time.Second) {
		failStop(name, "the test tree is still populated 10 s after its cgroup.kill")
	}
	var dirs []string
	_ = filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, p := range dirs {
		if err := syscall.Rmdir(p); err != nil {
			failStop(name, "rmdir "+p+": "+err.Error())
		}
	}
}

func waitEmpty(cg string, within time.Duration) bool {
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(cg + "/cgroup.events"); err == nil && strings.Contains(string(b), "populated 0") {
			return true
		}
	}
	return false
}

// bornIn starts argv born in the cgroup at cg (a test fixture); its
// cleanup writes that cgroup's cgroup.kill and joins it, or stops the test
// binary. It answers the pid and a pidfd on it.
func bornIn(t *testing.T, cg string, argv ...string) (int, int) {
	t.Helper()
	fd, err := unix.Open(cg, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	c := exec.Command(argv[0], argv[1:]...)
	c.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	pfd, err := unix.PidfdOpen(c.Process.Pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer unix.Close(pfd)
		select {
		case <-done:
			return
		default:
		}
		if err := os.WriteFile(cg+"/cgroup.kill", []byte("1"), 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failStop(t.Name(), "a fixture's cgroup.kill: "+err.Error())
		}
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			failStop(t.Name(), "a fixture's wait did not end 10 s after its cgroup.kill")
		}
	})
	return c.Process.Pid, pfd
}

// exited says the process behind pidfd has exited within d.
func pidfdExited(pidfd int, d time.Duration) bool {
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, int(d/time.Millisecond))
	return err == nil && n == 1
}

// readPid waits up to 10 s for a pid written to p.
func readPid(t *testing.T, p string) int {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(p); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 1 {
				return n
			}
		}
	}
	t.Fatalf("no pid in %s within 10 s", p)
	return 0
}

func procCgroup(pid int) string {
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	return strings.TrimSpace(strings.TrimPrefix(string(b), "0::"))
}

// sidPgrp is a process's session id and process group (fields 6 and 5 of its stat).
func sidPgrp(pid int) (string, string) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", ""
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndex(s, ")")+1:])
	if len(f) < 4 {
		return "", ""
	}
	return f[3], f[2]
}

func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// Red control 1: a reparented grandchild (setsid, its parent exits 0) is
// still a member of the leaf: the teardown after the command's ordinary
// exit kills it (a pidfd the test holds on it turns readable), the leaf
// reads populated 0 and is removed.
func TestCgroupTeardownKillsAReparentedGrandchild(t *testing.T) {
	c := cgroupTestTree(t)
	pidFile := c.tmp + "/grandchild.pid"
	guest := script(t, c.tmp, "guest.sh", `#!/bin/bash
setsid sh -c 'echo $$ > "$0"; exec sleep 300' "`+pidFile+`" </dev/null >/dev/null 2>&1 &
for i in $(seq 200); do [ -s "`+pidFile+`" ] && exit 0; sleep 0.05; done
exit 3
`)
	pidfd := -1
	prev := cgroupBeforeKill
	t.Cleanup(func() { cgroupBeforeKill = prev })
	cgroupBeforeKill = func(string) {
		p, err := strconv.Atoi(strings.TrimSpace(cgReadFile(pidFile)))
		if err == nil {
			pidfd, _ = unix.PidfdOpen(p, 0)
		}
	}
	r := cgroupRunGuest(context.Background(), c.h, c.d, "g1-tok", c.tmp+"/0001-gc.leaf", []string{"bash", guest}, c.tmp+"/0001-gc.out", 30*time.Second, nil)
	if pidfd < 0 {
		t.Fatalf("the grandchild was not running at the teardown (exit %d, %v, %v)", r.Code, r.Err, r.Stop)
	}
	defer unix.Close(pidfd)
	if r.Code != 0 || r.Err != nil || r.Stop != nil || r.End.State != "settled" {
		t.Fatalf("exit %d, error %v, stop %v, state %q", r.Code, r.Err, r.Stop, r.End.State)
	}
	if !pidfdExited(pidfd, 5*time.Second) {
		t.Fatal("the reparented grandchild survived its leaf's teardown")
	}
	if _, err := os.Stat(c.d + "/g1-tok"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the leaf is still there: %v", err)
	}
}

func cgReadFile(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

// Red control 2: a foreign process of the same user, in the guest's
// session and process group, that moved itself into another cgroup
// before anything else, is never signalled: the guest dies at the
// teardown, the sentinel lives on in its own cgroup.
func TestCgroupTeardownNeverSignalsAForeignSentinel(t *testing.T) {
	c := cgroupTestTree(t)
	foreign := c.top + "/foreign"
	if err := c.h.Mkdir(foreign); err != nil {
		t.Fatal(err)
	}
	sFile, gFile := c.tmp+"/sentinel.pid", c.tmp+"/guest.pid"
	guest := script(t, c.tmp, "guest.sh", `#!/bin/bash
sh -c 'echo $$ > "$0/cgroup.procs" || exit 9; echo $$ > "$1"; exec sleep 300' "`+foreign+`" "`+sFile+`" </dev/null >/dev/null 2>&1 &
echo $$ > "`+gFile+`"
exec sleep 300
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan cgroupRun, 1)
	go func() {
		done <- cgroupRunGuest(ctx, c.h, c.d, "g1-tok", c.tmp+"/0001-s.leaf", []string{"bash", guest}, c.tmp+"/0001-s.out", 60*time.Second, nil)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			failStop(t.Name(), "the guest did not return 30 s after its cancel")
		}
	})
	s, g := readPid(t, sFile), readPid(t, gFile)
	sfd, err := unix.PidfdOpen(s, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(sfd)
	gfd, err := unix.PidfdOpen(g, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(gfd)
	ssid, spg := sidPgrp(s)
	gsid, gpg := sidPgrp(g)
	if ssid == "" || ssid != gsid || spg != gpg || !strings.HasSuffix(procCgroup(s), "/foreign") {
		t.Fatalf("the sentinel is not in the guest's session and group in another cgroup: sid %s/%s pgrp %s/%s cgroup %s", ssid, gsid, spg, gpg, procCgroup(s))
	}
	cancel()
	var r cgroupRun
	select {
	case r = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the cancelled guest did not return within 30 s")
	}
	done <- r
	if r.Stop != nil || r.End.State != "settled" {
		t.Fatalf("stop %v, state %q", r.Stop, r.End.State)
	}
	if !pidfdExited(gfd, 5*time.Second) {
		t.Fatal("the guest survived its leaf's teardown")
	}
	if pidfdExited(sfd, 500*time.Millisecond) {
		t.Fatal("the foreign sentinel was signalled")
	}
}

// Red control 3: a leaf replaced (removed and made again: a new cgroup
// id) gets no write and the run stops: replaced before the teardown (the
// path's id is not the recorded one), and between the check and the write
// (the held fd is on the removed cgroup; the write reaches nothing new).
// A process born in the new leaf survives.
func TestCgroupReplacedLeafOnTheKernelGetsNoWrite(t *testing.T) {
	for _, between := range []bool{false, true} {
		c := cgroupTestTree(t)
		l, err := cgroupNewLeaf(c.h, c.d, "g1-tok", c.tmp+"/0001-r.leaf")
		if err != nil {
			t.Fatal(err)
		}
		var nfd int
		swap := func() {
			if err := syscall.Rmdir(l.path); err != nil {
				t.Fatal(err)
			}
			if err := c.h.Mkdir(l.path); err != nil {
				t.Fatal(err)
			}
			_, nfd = bornIn(t, l.path, "sleep", "300")
		}
		prev := cgroupBeforeKill
		if between {
			cgroupBeforeKill = func(string) { swap() }
		} else {
			swap()
		}
		e, err := l.teardown(2 * time.Second)
		cgroupBeforeKill = prev
		var stop *tr.RunStopError
		if !errors.As(err, &stop) {
			t.Fatalf("between %v: state %q, error %v: not a run stop", between, e.State, err)
		}
		if pidfdExited(nfd, 500*time.Millisecond) {
			t.Fatalf("between %v: the process in the new leaf was killed", between)
		}
		if !strings.Contains(cgReadFile(l.path+"/cgroup.events"), "populated 1") {
			t.Fatalf("between %v: the new leaf is not populated", between)
		}
	}
}

// Red control 10: a guest that starts a detached process in a second
// cgroup of the run's subtree (D/other) stops the run, naming it; nothing
// is killed: the process lives on where it went.
func TestCgroupDetachedEscapeStopsAndKillsNothing(t *testing.T) {
	c := cgroupTestTree(t)
	other := c.d + "/other"
	if err := c.h.Mkdir(other); err != nil {
		t.Fatal(err)
	}
	pFile := c.tmp + "/escaped.pid"
	guest := script(t, c.tmp, "guest.sh", `#!/bin/bash
setsid sh -c 'echo $$ > "$0/cgroup.procs" || exit 9; echo $$ > "$1"; exec sleep 300' "`+other+`" "`+pFile+`" </dev/null >/dev/null 2>&1 &
for i in $(seq 200); do [ -s "`+pFile+`" ] && exit 0; sleep 0.05; done
exit 3
`)
	r := cgroupRunGuest(context.Background(), c.h, c.d, "g1-tok", c.tmp+"/0001-e.leaf", []string{"bash", guest}, c.tmp+"/0001-e.out", 30*time.Second, nil)
	p := readPid(t, pFile)
	pfd, err := unix.PidfdOpen(p, 0)
	if err != nil {
		t.Fatalf("the escaped process is gone: %v", err)
	}
	defer unix.Close(pfd)
	var stop *tr.RunStopError
	if !errors.As(r.Stop, &stop) || !strings.Contains(r.Stop.Error(), strconv.Itoa(p)) {
		t.Fatalf("not a run stop naming pid %d: %v (exit %d)", p, r.Stop, r.Code)
	}
	if pidfdExited(pfd, 500*time.Millisecond) || !strings.HasSuffix(procCgroup(p), "/other") {
		t.Fatalf("the escaped process was signalled or moved: cgroup %q", procCgroup(p))
	}
}

// holdersReadable answers no holder (the holder census reads every
// process only as root; a pack runs the control as a user): the start
// check's other steps run on the kernel.
type holdersReadable struct{ cgroupOS }

func (holdersReadable) Holders(string) ([]int, error) { return nil, nil }

// The start check on the kernel: cgroup v2 at /sys/fs/cgroup, D made below
// the runner's cgroup, a probe child born in a probe leaf and ended by its
// cgroup.kill, the leaf removed, the tools leaf made and adopted (a child
// the runner starts after it is born there), the runner in D/supervisor
// and D holding no other process.
func TestCgroupStartCheckOnTheKernel(t *testing.T) {
	h := newCgroupHost()
	self, err := cgroupPrecheck(h)
	if err != nil {
		if os.Getenv("REQUIRE_CGROUP_DELEGATION") == "1" {
			t.Fatalf("no delegated cgroup v2 subtree (REQUIRE_CGROUP_DELEGATION=1): %v", err)
		}
		t.Skipf("no delegated cgroup v2 subtree: %v", err)
	}
	var hh cgroupOS = h
	if !h.IsRoot() {
		hh = holdersReadable{h}
	}
	d := ""
	t.Cleanup(func() {
		childcg.Clear()
		if err := os.WriteFile(self+"/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
			failStop(t.Name(), "moving the test binary back: "+err.Error())
		}
		if d != "" {
			cgroupLiveSet(d+"/tools", false)
			endTree(t.Name(), d)
		}
	})
	d, err = cgroupStart(hh, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := h.SelfCgroup()
	kids, _ := h.Children(d)
	procs, _ := h.Procs(d)
	sort.Strings(kids)
	if now != d+"/supervisor" || strings.Join(kids, " ") != d+"/supervisor "+d+"/tools" || len(procs) != 0 {
		t.Fatalf("D %s: self %s, children %v, D's processes %v", d, now, kids, procs)
	}
	// A child the runner starts now is born in the tools leaf, never in D/supervisor.
	out, err := childcg.Command("cat", "/proc/self/cgroup").Output()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "/tools") {
		t.Fatalf("a child of the runner is in %q (%v), not the tools leaf", out, err)
	}
	if err := cgroupEscapes(hh, d, nil); err != nil {
		t.Fatalf("the census after the start check: %v", err)
	}
}

// Review round 4, red control on the kernel: a receipt naming an existing
// foreign cgroup (outside the run's subtree) with its correct cgroup id is
// never opened for effects by the run's end: no write, the foreign
// sentinel lives on, and the run stops naming the receipt's leaf.
func TestCgroupEndNeverOpensAForeignCgroupOnTheKernel(t *testing.T) {
	c := cgroupTestTree(t)
	foreign := c.top + "/foreign"
	if err := c.h.Mkdir(foreign); err != nil {
		t.Fatal(err)
	}
	_, sfd := bornIn(t, foreign, "sleep", "300")
	id, err := c.h.StatID(foreign)
	if err != nil {
		t.Fatal(err)
	}
	logs := c.tmp + "/log"
	if err := os.MkdirAll(logs+"/groups", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logs+"/groups/0001-build.leaf", []byte(fmt.Sprintf(`{"leaf":%q,"id":%d}`+"\n", foreign, id)), 0o644); err != nil {
		t.Fatal(err)
	}
	prev := cgroupHost
	cgroupHost = c.h
	t.Cleanup(func() { cgroupHost = prev })
	act := tr.Action{Action: "v3_cgroup_end", Node: "host", Params: map[string]string{"log_dir": logs, "mount": c.tmp + "/mnt"}}
	_, err = v3CgroupEnd(context.Background(), &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, act)
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), foreign) {
		t.Fatalf("not a run stop naming %s: %v", foreign, err)
	}
	if pidfdExited(sfd, 500*time.Millisecond) || !strings.Contains(cgReadFile(foreign+"/cgroup.events"), "populated 1") {
		t.Fatal("the foreign cgroup named by a receipt was killed")
	}
}

// Review round 4, red control on the kernel: D/supervisor holds the runner
// alone. Another process there is a run stop naming it, never signalled.
func TestCgroupSupervisorHoldsOnlyTheRunnerOnTheKernel(t *testing.T) {
	c := cgroupTestTree(t)
	pid, pfd := bornIn(t, c.d+"/supervisor", "sleep", "300")
	err := cgroupEscapes(c.h, c.d, nil)
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), strconv.Itoa(pid)) {
		t.Fatalf("not a run stop naming pid %d in D/supervisor: %v", pid, err)
	}
	if pidfdExited(pfd, 500*time.Millisecond) {
		t.Fatal("the process in D/supervisor was signalled")
	}
}

// Review round 4, red control on the kernel (root: a bind mount): a bind
// mount of the same filesystem (its device is its parent's) is mounted, and
// a process holding it from outside every run leaf is a run stop naming
// it. Gated on REQUIRE_ROOT_BIND=1 (and a delegated subtree); skipped with
// its reason otherwise.
func TestCgroupHoldersOfASameDeviceBindOnTheKernel(t *testing.T) {
	if os.Getenv("REQUIRE_ROOT_BIND") != "1" {
		t.Skip("needs root for mount --bind: set REQUIRE_ROOT_BIND=1 to run it")
	}
	if os.Geteuid() != 0 {
		t.Fatal("REQUIRE_ROOT_BIND=1 but not root: mount --bind needs root")
	}
	c := cgroupTestTree(t)
	src, mnt := c.tmp+"/src", c.tmp+"/mnt"
	for _, p := range []string{src, mnt} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount(src, mnt, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	// Runs after the holder's kill (cleanups run last registered first).
	t.Cleanup(func() {
		if err := unix.Unmount(mnt, 0); err != nil {
			_ = unix.Unmount(mnt, unix.MNT_DETACH)
		}
	})
	var a, b unix.Stat_t
	if unix.Stat(mnt, &a) != nil || unix.Stat(c.tmp, &b) != nil || a.Dev != b.Dev {
		t.Fatal("the bind mount's device is not its parent's: not the case under test")
	}
	outside := c.top + "/outside"
	if err := c.h.Mkdir(outside); err != nil {
		t.Fatal(err)
	}
	pid, _ := bornIn(t, outside, "sh", "-c", `cd "$0" && exec sleep 300`, mnt)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if cwd, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd"); cwd == mnt {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the holder never entered the bind mount")
		}
	}
	err := cgroupEscapes(c.h, c.d, []string{mnt})
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), strconv.Itoa(pid)) {
		t.Fatalf("not a run stop naming the holder %d of the same-device bind: %v", pid, err)
	}
}
