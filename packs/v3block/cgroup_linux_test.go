//go:build linux

package v3block

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/childcg"
	"github.com/pingqiu/sw-test-runner/declared"
	"github.com/pingqiu/sw-test-runner/infra"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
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
// cgroup.kill, the leaf removed, tool leaves adopted (a child the runner
// starts after it is born in a leaf of its own, removed once its wait
// returns), the runner in D/supervisor and D holding no other process.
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
			cgroupLiveClear(d)
			endTree(t.Name(), d)
		}
	})
	t.Cleanup(cgroupDaemonsForget)
	d, err = cgroupStart(hh, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := h.SelfCgroup()
	kids, _ := h.Children(d)
	procs, _ := h.Procs(d)
	sort.Strings(kids)
	// D holds the supervisor (the runner alone) and the run's daemon leaf.
	if now != d+"/supervisor" || strings.Join(kids, " ") != cgroupDaemonPath()+" "+d+"/supervisor" || len(procs) != 0 {
		t.Fatalf("D %s: self %s, children %v, D's processes %v", d, now, kids, procs)
	}
	// A child the runner starts now is born in a tool leaf of its own,
	// never in D/supervisor, and that leaf is gone once its wait returns.
	out, err := childcg.Command("cat", "/proc/self/cgroup").Output()
	cg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "0::"))
	if err != nil || !strings.HasPrefix(path.Base(cg), "t") || h.Root()+path.Dir(cg) != d {
		t.Fatalf("a child of the runner is in %q (%v), not a tool leaf of D", out, err)
	}
	if kids, _ := h.Children(d); strings.Join(kids, " ") != cgroupDaemonPath()+" "+d+"/supervisor" {
		t.Fatalf("the tool leaf is left after its wait: D's children %v", kids)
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

// rootMounts gates a control that mounts (root): REQUIRE_ROOT_BIND=1 runs
// it, otherwise it skips with its reason.
func rootMounts(t *testing.T) {
	t.Helper()
	if os.Getenv("REQUIRE_ROOT_BIND") != "1" {
		t.Skip("needs root for mount: set REQUIRE_ROOT_BIND=1 to run it")
	}
	if os.Geteuid() != 0 {
		t.Fatal("REQUIRE_ROOT_BIND=1 but not root: mount needs root")
	}
}

// mountAt mounts (a tmpfs when src is "", else a bind of src) at p, made
// first; its cleanup unmounts it (lazily when still busy: it runs before
// the test tree's kill, cleanups run last registered first).
func mountAt(t *testing.T, src, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	var err error
	if src == "" {
		err = unix.Mount("tmpfs", p, "tmpfs", 0, "size=1m")
	} else {
		err = unix.Mount(src, p, "", unix.MS_BIND, "")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Unmount(p, 0); err != nil {
			_ = unix.Unmount(p, unix.MNT_DETACH)
		}
	})
}

// holderIn starts argv's holder born in a fresh cgroup outside the run's
// leaves (top/outside): it runs sh -c 'cd DIR && echo > READY && exec sleep
// 300', behind the prefix words (unshare ...) when given, and answers its
// pid once it is in DIR.
func holderIn(t *testing.T, c cgTree, dir string, prefix ...string) int {
	t.Helper()
	outside := c.top + "/outside"
	if _, err := os.Stat(outside); err != nil {
		if err := c.h.Mkdir(outside); err != nil {
			t.Fatal(err)
		}
	}
	ready := fmt.Sprintf("%s/ready-%d", c.tmp, time.Now().UnixNano())
	argv := append(append([]string{}, prefix...), "sh", "-c", `cd "$0" && echo ok > "$1" && exec sleep 300`, dir, ready)
	pid, _ := bornIn(t, outside, argv...)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			return pid
		}
		if time.Now().After(end) {
			t.Fatalf("the holder never entered %s", dir)
		}
	}
}

// Review round 4, red control on the kernel, review round 5 (finding 2):
// a bind mount of the same filesystem as its parent (its device is its
// parent's) shares its filesystem with a mount that is not the run's: the
// holder census refuses it (typed), never "no holders", and the census is
// a run stop for unknown evidence. Gated on REQUIRE_ROOT_BIND=1 (and a
// delegated subtree); skipped with its reason otherwise.
func TestCgroupHoldersOfASameDeviceBindOnTheKernel(t *testing.T) {
	rootMounts(t)
	c := cgroupTestTree(t)
	src, mnt := c.tmp+"/src", c.tmp+"/mnt"
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	mountAt(t, src, mnt)
	var a, b unix.Stat_t
	if unix.Stat(mnt, &a) != nil || unix.Stat(c.tmp, &b) != nil || a.Dev != b.Dev {
		t.Fatal("the bind mount's device is not its parent's: not the case under test")
	}
	pid := holderIn(t, c, mnt)
	if got, err := c.h.Holders(mnt); err == nil || !strings.Contains(err.Error(), "refuse") {
		t.Fatalf("the holders of a same-device bind: %v, error %v; want a refusal", got, err)
	}
	err := cgroupEscapes(c.h, c.d, []string{mnt})
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || strings.Contains(err.Error(), fmt.Sprintf("pid %d holding", pid)) {
		t.Fatalf("not a run stop for unknown evidence: %v", err)
	}
}

// Review round 5 (finding 5), the bind control: a bind mount of a
// filesystem of its own (a tmpfs bound, its first mount gone) is mounted;
// the holder census first succeeds and lists its holder, then the census
// is the ownership stop naming it as a holder (not any stop with its pid).
func TestCgroupHoldersOfAnOwnFilesystemBindOnTheKernel(t *testing.T) {
	rootMounts(t)
	c := cgroupTestTree(t)
	src, mnt := c.tmp+"/src", c.tmp+"/mnt"
	mountAt(t, "", src)
	mountAt(t, src, mnt)
	if err := unix.Unmount(src, 0); err != nil {
		t.Fatal(err)
	}
	pid := holderIn(t, c, mnt)
	got, err := c.h.Holders(mnt)
	if err != nil || !slices.Contains(got, pid) {
		t.Fatalf("the holders of %s: %v, error %v; want them to list %d", mnt, got, err, pid)
	}
	err = cgroupEscapes(c.h, c.d, []string{mnt})
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), fmt.Sprintf("pid %d holding %s", pid, mnt)) {
		t.Fatalf("not the ownership stop naming the holder %d of %s: %v", pid, mnt, err)
	}
}

// Review round 5 (finding 2), red control on the kernel: a holder in a
// copied mount namespace (its copy of the run mount has another mount id)
// holds the run's filesystem: it is listed and named.
func TestCgroupHoldersInACopiedMountNamespaceOnTheKernel(t *testing.T) {
	rootMounts(t)
	c := cgroupTestTree(t)
	mnt := c.tmp + "/mnt"
	mountAt(t, "", mnt)
	pid := holderIn(t, c, mnt, "unshare", "-m", "--propagation", "private")
	got, err := c.h.Holders(mnt)
	if err != nil || !slices.Contains(got, pid) {
		t.Fatalf("a holder in a copied mount namespace: holders %v, error %v; want them to list %d", got, err, pid)
	}
	err = cgroupEscapes(c.h, c.d, []string{mnt})
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), fmt.Sprintf("pid %d holding", pid)) {
		t.Fatalf("not a run stop naming the holder %d: %v", pid, err)
	}
}

// Review round 5 (finding 2), red control on the kernel: a second bind
// alias of the run's filesystem in the mount table makes the census
// refuse (typed), never "no holders", for a holder through the alias.
func TestCgroupHoldersOfASecondBindAliasOnTheKernel(t *testing.T) {
	rootMounts(t)
	c := cgroupTestTree(t)
	mnt, alias := c.tmp+"/mnt", c.tmp+"/alias"
	mountAt(t, "", mnt)
	mountAt(t, mnt, alias)
	holderIn(t, c, alias)
	if got, err := c.h.Holders(mnt); err == nil || !strings.Contains(err.Error(), "refuse") {
		t.Fatalf("a holder through a second alias: holders %v, error %v; want a refusal", got, err)
	}
	var stop *tr.RunStopError
	if err := cgroupEscapes(c.h, c.d, []string{mnt}); !errors.As(err, &stop) {
		t.Fatalf("not a run stop: %v", err)
	}
}

// Review round 5 (finding 4), red control on the kernel: a mounted run
// mount named by a relative path is refused (typed), never "no holders".
func TestCgroupHoldersRefuseARelativeMountOnTheKernel(t *testing.T) {
	rootMounts(t)
	c := cgroupTestTree(t)
	mnt := c.tmp + "/mnt"
	mountAt(t, "", mnt)
	holderIn(t, c, mnt)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, mnt)
	if err != nil || filepath.IsAbs(rel) {
		t.Fatalf("no relative path to %s from %s: %q %v", mnt, wd, rel, err)
	}
	if got, err := c.h.Holders(rel); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("the holders of %s: %v, error %v; want a refusal", rel, got, err)
	}
}

// Review round 5 (finding 1), red control on the kernel: a child the
// runner starts (not a guest) is born in a leaf of the run; when its wait
// returns, that leaf is ended: the tool's own background child and a
// process migrated into the leaf both die, the leaf is removed, and the
// census after it is clean.
func TestCgroupToolLeafEndsWithItsToolOnTheKernel(t *testing.T) {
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
	tmp := t.TempDir()
	outside := self + "/o-" + cgroupToken()
	if err := h.Mkdir(outside); err != nil {
		t.Fatal(err)
	}
	d := ""
	t.Cleanup(func() {
		childcg.Clear()
		if err := os.WriteFile(self+"/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
			failStop(t.Name(), "moving the test binary back: "+err.Error())
		}
		if d != "" {
			cgroupLiveClear(d)
			endTree(t.Name(), d)
		}
		endTree(t.Name(), outside)
	})
	t.Cleanup(cgroupDaemonsForget)
	d, err = cgroupStart(hh, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	cgFile, childFile, goFile := tmp+"/tool.cgroup", tmp+"/child.pid", tmp+"/go"
	tool := childcg.Command("sh", "-c", `cat /proc/self/cgroup > "$0.tmp" && mv "$0.tmp" "$0"; sleep 300 & echo $! > "$1"; while [ ! -e "$2" ]; do sleep 0.05; done`, cgFile, childFile, goFile)
	if err := tool.Start(); err != nil {
		t.Fatal(err)
	}
	// The tool's owned cleanup, right after its start: release it, join its
	// waiter within a bound (else end its leaf through cgroup.kill and join
	// again), or stop the test binary before any directory cleanup.
	toolDone := make(chan error, 1)
	go func() { toolDone <- tool.Wait() }()
	var leaf string
	toolJoined := false
	t.Cleanup(func() {
		if toolJoined {
			return
		}
		_ = os.WriteFile(goFile, nil, 0o644)
		select {
		case <-toolDone:
			return
		case <-time.After(10 * time.Second):
		}
		if leaf != "" {
			if err := os.WriteFile(leaf+"/cgroup.kill", []byte("1"), 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
				failStop(t.Name(), "the tool leaf's cgroup.kill: "+err.Error())
			}
		}
		select {
		case <-toolDone:
		case <-time.After(10 * time.Second):
			failStop(t.Name(), "the tool's waiter did not return")
		}
	})
	for end := time.Now().Add(10 * time.Second); leaf == ""; time.Sleep(20 * time.Millisecond) {
		if s := strings.TrimSpace(cgReadFile(cgFile)); strings.HasPrefix(s, "0::/") {
			leaf = h.Root() + strings.TrimPrefix(s, "0::")
		}
		if time.Now().After(end) {
			t.Fatal("the tool never wrote its cgroup")
		}
	}
	if !strings.HasPrefix(leaf, d+"/") || leaf == d+"/"+cgroupSupervisor {
		t.Fatalf("the tool was born in %s, not a leaf of D %s", leaf, d)
	}
	child := readPid(t, childFile)
	cfd, err := unix.PidfdOpen(child, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(cfd)
	ofd, err := unix.Open(outside, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := exec.Command("sleep", "300")
	m.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: ofd}
	err = m.Start()
	unix.Close(ofd)
	if err != nil {
		t.Fatal(err)
	}
	// The migrant's owned cleanup, right after its start: its waiter's
	// completion receipt is joined within a bound, after the cgroup.kill
	// of each cgroup it may be in (outside, or the tool's leaf), or the
	// test binary stops before any directory cleanup.
	mDone := make(chan struct{})
	go func() { _ = m.Wait(); close(mDone) }()
	t.Cleanup(func() {
		select {
		case <-mDone:
			return
		default:
		}
		for _, cg := range []string{outside, leaf} {
			if cg == "" {
				continue
			}
			if err := os.WriteFile(cg+"/cgroup.kill", []byte("1"), 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
				failStop(t.Name(), "the migrant's cgroup.kill: "+err.Error())
			}
		}
		select {
		case <-mDone:
		case <-time.After(10 * time.Second):
			failStop(t.Name(), "the migrant's waiter did not return 10 s after its kill")
		}
	})
	mfd, err := unix.PidfdOpen(m.Process.Pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(mfd)
	if err := os.WriteFile(leaf+"/cgroup.procs", []byte(strconv.Itoa(m.Process.Pid)), 0); err != nil {
		t.Fatalf("migrating a process into the tool's leaf: %v", err)
	}
	if err := os.WriteFile(goFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-toolDone:
		toolJoined = true
		if err != nil {
			t.Fatalf("the tool's wait and end: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the tool's wait and end did not return within 30 s")
	}
	if !pidfdExited(cfd, 5*time.Second) {
		t.Fatal("the tool's own child survived the tool's end")
	}
	if !pidfdExited(mfd, 5*time.Second) {
		t.Fatal("the process migrated into the tool's leaf survived the tool's end")
	}
	if _, err := os.Stat(leaf); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the tool's leaf %s is still there: %v", leaf, err)
	}
	if err := cgroupEscapes(hh, d, nil); err != nil {
		t.Fatalf("the census after the tool's end: %v", err)
	}
}

// kernelRunStarted is a started run on the kernel for a control: the
// runner (the test binary) in D/supervisor and tool leaves adopted. Its
// cleanup clears the adoption, moves the test binary back, and ends D's
// tree. Without a delegated subtree it skips (fails under
// REQUIRE_CGROUP_DELEGATION=1).
func kernelRunStarted(t *testing.T) (cgroupOS, string, string) {
	t.Helper()
	tmp := t.TempDir() // first: removed after the tree's kill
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
			cgroupLiveClear(d)
			endTree(t.Name(), d)
		}
	})
	t.Cleanup(cgroupDaemonsForget)
	d, err = cgroupStart(hh, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return hh, d, tmp
}

// nodeRun is one node adapter call's answer.
type nodeRun struct {
	out, errOut string
	code        int
	err         error
}

// endLiveLeaves writes cgroup.kill in every live leaf of the run below d
// (the run's own record of the leaves it made, never a scan), or stops the
// test binary. The leaves' own ends then settle and remove them.
func endLiveLeaves(name, d string) {
	for _, l := range cgroupLiveBelow(d) {
		if err := os.WriteFile(l+"/cgroup.kill", []byte("1"), 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failStop(name, "a live leaf's cgroup.kill: "+err.Error())
		}
	}
}

// runNodeBounded calls the node's Run in a goroutine, under a context of
// its own, and fails the control when it does not return within the
// bound. The call is owned: its completion receipt and its cleanup are
// registered before it is launched. On the timeout (and in a cleanup that
// finds it unjoined) its context is cancelled, the run's live leaves below
// d are killed, and the call is joined within 10 s, or the test binary
// stops before any directory cleanup; only then does the control fail.
func runNodeBounded(t *testing.T, name string, n *infra.Node, ctx context.Context, d, cmd string, bound time.Duration) nodeRun {
	t.Helper()
	call, cancel := context.WithCancel(ctx)
	done := make(chan nodeRun, 1)
	joined := false
	join := func() {
		cancel()
		endLiveLeaves(t.Name(), d)
		select {
		case <-done:
			joined = true
		case <-time.After(10 * time.Second):
			failStop(t.Name(), name+": the node call did not return 10 s after its cancel and its leaves' kill")
		}
	}
	t.Cleanup(func() {
		if !joined {
			join()
		}
	})
	go func() {
		var r nodeRun
		r.out, r.errOut, r.code, r.err = n.Run(call, cmd)
		done <- r
	}()
	select {
	case r := <-done:
		joined = true
		cancel()
		return r
	case <-time.After(bound):
		join()
		t.Fatalf("%s: the call did not return within %v: an orphan holds its output pipes and the leaf's end is never reached", name, bound)
		return nodeRun{}
	}
}

// Review round 6 (finding 1), red control on the kernel: a command run
// through the native and the local node adapters (captured output) leaves
// a background orphan holding its output pipes and exits 0. The call
// returns within a bound, with its small output ("hi") as a witness that
// the copies were joined (not a proof that every byte of any output is
// kept): the leader's exit is seen without reaping it, the leaf is ended
// (the orphan killed, its pipe ends closed), then the wait reaps and joins
// the copies.
func TestCgroupToolOrphanHoldingPipesOnTheKernel(t *testing.T) {
	_, d, tmp := kernelRunStarted(t)
	for _, c := range []struct {
		name string
		node *infra.Node
	}{{"native", &infra.Node{IsNative: true}}, {"local", &infra.Node{IsLocal: true}}} {
		pidFile := tmp + "/" + c.name + ".orphan"
		r := runNodeBounded(t, c.name, c.node, context.Background(), d, `sleep 300 & echo $! > "`+pidFile+`"; echo hi; exit 0`, 30*time.Second)
		if r.err != nil || r.code != 0 || r.out != "hi\n" {
			t.Fatalf("%s: out %q, code %d, error %v", c.name, r.out, r.code, r.err)
		}
		orphan := readPid(t, pidFile)
		if ofd, err := unix.PidfdOpen(orphan, 0); err == nil {
			exited := pidfdExited(ofd, 5*time.Second)
			unix.Close(ofd)
			if !exited {
				t.Fatalf("%s: the orphan %d survived the command's end", c.name, orphan)
			}
		}
		if live := toolLeavesLive(d); len(live) != 0 {
			t.Fatalf("%s: leaves left live after the command: %v", c.name, live)
		}
	}
}

// Review round 6 (finding 1), the cancelled-caller twin on the kernel: the
// caller's context ends while the leader runs and an orphan holds the
// pipes. The leader is killed by the context, then the leaf is ended,
// then the wait: the call returns within a bound with the context's error.
func TestCgroupToolOrphanAfterCancelOnTheKernel(t *testing.T) {
	_, d, tmp := kernelRunStarted(t)
	for _, c := range []struct {
		name string
		node *infra.Node
	}{{"native", &infra.Node{IsNative: true}}, {"local", &infra.Node{IsLocal: true}}} {
		pidFile := tmp + "/" + c.name + ".orphan"
		ctx, cancel := context.WithCancel(context.Background())
		cancelled := make(chan struct{})
		go func() {
			defer close(cancelled)
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if b, err := os.ReadFile(pidFile); err == nil && len(strings.TrimSpace(string(b))) > 0 {
					break
				}
			}
			cancel()
		}()
		r := runNodeBounded(t, c.name, c.node, ctx, d, `sleep 300 & echo $! > "`+pidFile+`"; exec sleep 300`, 30*time.Second)
		cancel()
		<-cancelled // ends within its own 10 s bound
		if !errors.Is(r.err, context.Canceled) {
			t.Fatalf("%s: code %d, error %v; want the context's error", c.name, r.code, r.err)
		}
		orphan := readPid(t, pidFile)
		if ofd, err := unix.PidfdOpen(orphan, 0); err == nil {
			exited := pidfdExited(ofd, 5*time.Second)
			unix.Close(ofd)
			if !exited {
				t.Fatalf("%s: the orphan %d survived the cancelled command's end", c.name, orphan)
			}
		}
		if live := toolLeavesLive(d); len(live) != 0 {
			t.Fatalf("%s: leaves left live after the command: %v", c.name, live)
		}
	}
}

// A daemon a step starts through the ownership script (m0-own.sh spawn,
// the store and master steps of a cgroup run) outlives the step: the step
// runs in a tool leaf ended when its wait returns, and the daemon is not
// in that leaf. It is in a live run leaf (the escape census passes), and
// the always-run teardown still owns it by the ledger.
func TestCgroupStepSpawnedDaemonOutlivesItsStepOnTheKernel(t *testing.T) {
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
	if err := os.MkdirAll(work+"/log", 0o755); err != nil { // as the run's preflight makes it
		t.Fatal(err)
	}
	s := runNodeBounded(t, "spawn", node, context.Background(), d, "bash "+own+" spawn "+work+" "+tok+" sleeper -- sleep 300", 30*time.Second)
	if s.err != nil || s.code != 0 {
		t.Fatalf("spawn: code %d, error %v, %s", s.code, s.err, s.errOut)
	}
	lines := strings.Fields(s.out)
	if len(lines) == 0 {
		t.Fatalf("spawn printed no pid: %q", s.out)
	}
	pid, err := strconv.Atoi(lines[len(lines)-1])
	if err != nil {
		t.Fatalf("spawn's last line %q: %v", lines[len(lines)-1], err)
	}
	pfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("the spawned daemon %d is gone once its step returned: %v", pid, err)
	}
	defer unix.Close(pfd)
	t.Cleanup(func() {
		// The ledger's own end, as the run's teardown phase does.
		_ = exec.Command("bash", own, "teardown", work, tok, "nqn.test.none-").Run()
		endLiveLeaves(t.Name(), d)
	})
	if pidfdExited(pfd, 2*time.Second) {
		t.Fatalf("the spawned daemon %d died with its step's tool leaf", pid)
	}
	cg := h.Root() + procCgroup(pid)
	if !cgroupIsLive(cg) {
		t.Fatalf("the spawned daemon %d is in %q, not a live run leaf (live: %v)", pid, cg, cgroupLiveBelow(d))
	}
	if err := cgroupEscapes(h, d, nil); err != nil {
		t.Fatalf("the census with the daemon running: %v", err)
	}
}

// The daemon leaf's whole life on the kernel: the claim's holder (a slot
// taken) and a spawned daemon are born in it and outlive their steps; the
// ownership teardown stops them; v3_cgroup_daemons_end's end then sees the
// leaf empty, removes it and stops naming it to children; a second end
// finds none, a run stop.
func TestCgroupDaemonLeafEndsAfterTheTeardownOnTheKernel(t *testing.T) {
	h, d, tmp := kernelRunStarted(t)
	own, err := filepath.Abs(ownScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	dl := cgroupDaemonPath()
	if dl == "" || os.Getenv(cgroupDaemonEnv) != dl || !cgroupIsLive(dl) {
		t.Fatalf("the start check made no live daemon leaf named to children: %q, env %q", dl, os.Getenv(cgroupDaemonEnv))
	}
	node := &infra.Node{IsLocal: true}
	work := tmp + "/work"
	c := runNodeBounded(t, "claim", node, context.Background(), d, "OWN_LOCK_DIR="+tmp+"/locks bash "+own+" claim "+work+" 7 false", 30*time.Second)
	if c.err != nil || c.code != 0 {
		t.Fatalf("claim: code %d, error %v, %s", c.code, c.err, c.errOut)
	}
	tok := strings.TrimSpace(c.out)
	torn := false
	t.Cleanup(func() {
		if !torn {
			_ = exec.Command("bash", own, "teardown", work, tok, "nqn.test.none-").Run()
		}
	})
	if pids, err := h.Procs(dl); err != nil || len(pids) != 1 {
		t.Fatalf("the claim's holder is not alone in the daemon leaf after its step: %v %v", pids, err)
	}
	if err := os.MkdirAll(work+"/log", 0o755); err != nil {
		t.Fatal(err)
	}
	s := runNodeBounded(t, "spawn", node, context.Background(), d, "bash "+own+" spawn "+work+" "+tok+" sleeper -- sleep 300", 30*time.Second)
	if s.err != nil || s.code != 0 {
		t.Fatalf("spawn: code %d, error %v, %s", s.code, s.err, s.errOut)
	}
	if err := cgroupEscapes(h, d, nil); err != nil {
		t.Fatalf("the census with the daemons running: %v", err)
	}
	// A guest command (born in its own leaf) is never told the daemon leaf.
	g, err := cgroupNewLeaf(h, d, "g-env-"+cgroupToken(), "")
	if err != nil {
		t.Fatal(err)
	}
	gp, err := h.Start(g.dir, []string{"sh", "-c", `echo "${` + cgroupDaemonEnv + `:-none}"`}, tmp+"/guest.env")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = gp.Wait()
	if _, err := g.teardown(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(cgReadFile(tmp + "/guest.env")); got != "none" {
		t.Fatalf("a guest's environment names the daemon leaf: %q", got)
	}
	td := runNodeBounded(t, "teardown", node, context.Background(), d, "bash "+own+" teardown "+work+" "+tok+" nqn.test.none-", 60*time.Second)
	torn = true
	if td.err != nil || td.code != 0 {
		t.Fatalf("teardown: code %d, error %v, %s", td.code, td.err, td.errOut)
	}
	left, e, err := cgroupDaemonsEnd(10 * time.Second)
	if err != nil || len(left) != 0 {
		t.Fatalf("the daemon leaf's end after the teardown: left %v, %+v, %v", left, e, err)
	}
	if _, err := os.Stat(dl); !errors.Is(err, fs.ErrNotExist) || cgroupIsLive(dl) || os.Getenv(cgroupDaemonEnv) != "" {
		t.Fatalf("the daemon leaf %s is still there, live or named: %v", dl, err)
	}
	if _, _, err := cgroupDaemonsEnd(time.Second); !isStop(err) {
		t.Fatalf("a second end: %v, want a run stop", err)
	}
}

// Control: a process the teardown left in the daemon leaf is named (a run
// stop) and ended by the leaf's cgroup.kill; the leaf is removed.
func TestCgroupDaemonLeafLeftoverIsNamedAndEndedOnTheKernel(t *testing.T) {
	_, _, _ = kernelRunStarted(t)
	dl := cgroupDaemonPath()
	fd, err := unix.Open(dl, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := exec.Command("sleep", "300")
	m.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
	err = m.Start()
	unix.Close(fd)
	if err != nil {
		t.Fatal(err)
	}
	mDone := make(chan struct{})
	go func() { _ = m.Wait(); close(mDone) }()
	t.Cleanup(func() {
		select {
		case <-mDone:
		case <-time.After(10 * time.Second):
			failStop(t.Name(), "the leftover's waiter did not return")
		}
	})
	left, _, err := cgroupDaemonsEnd(time.Second)
	if !isStop(err) || len(left) != 1 || !strings.HasPrefix(left[0], strconv.Itoa(m.Process.Pid)+" ") || !strings.Contains(err.Error(), "still holds 1 process") {
		t.Fatalf("a leftover in the daemon leaf: left %v, %v; want it named in a run stop", left, err)
	}
	select {
	case <-mDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the leftover survived the daemon leaf's end")
	}
	if _, err := os.Stat(dl); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the daemon leaf %s is still there: %v", dl, err)
	}
}

func isStop(err error) bool {
	var stop *tr.RunStopError
	return errors.As(err, &stop)
}

// toolLeavesLive are the live leaves below d but the run's daemon leaf,
// which lives from the start check to v3_cgroup_daemons_end.
func toolLeavesLive(d string) []string {
	var out []string
	for _, l := range cgroupLiveBelow(d) {
		if l != cgroupDaemonPath() {
			out = append(out, l)
		}
	}
	return out
}

// The ownership script's refusals of the daemon leaf (no cgroup run
// needed): a named leaf that is not below /sys/fs/cgroup, or one the shell
// cannot be moved into, starts nothing. A refused claim leaves nothing in
// WORK (it is removed, so the same WORK is claimed again); a refused spawn
// records nothing in the ledger.
func TestOwnDaemonLeafRefusalsStartNothing(t *testing.T) {
	own, err := filepath.Abs(ownScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	locks := tmp + "/locks"
	run := func(env []string, args ...string) (string, string, error) {
		c := exec.Command("bash", append([]string{own}, args...)...)
		c.Env = append(append(cgroupGuestEnv(), "OWN_LOCK_DIR="+locks), env...)
		var o, e strings.Builder
		c.Stdout, c.Stderr = &o, &e
		err := c.Run()
		return o.String(), e.String(), err
	}
	gone := "/sys/fs/cgroup/claude-test-none-" + cgroupToken() // never made: the move fails
	for _, c := range []struct{ leaf, why string }{{"/tmp/not-a-cgroup", "not below /sys/fs/cgroup"}, {gone, "cannot be moved into the daemon leaf"}} {
		work := tmp + "/w-" + cgroupToken()
		_, errOut, err := run([]string{cgroupDaemonEnv + "=" + c.leaf}, "claim", work, "7", "false")
		if err == nil || !strings.Contains(errOut, c.why) {
			t.Fatalf("claim with the daemon leaf %s: %v, %q; want refused (%s)", c.leaf, err, errOut, c.why)
		}
		if _, err := os.Stat(work); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a refused claim left %s: %v", work, err)
		}
		out, errOut, err := run(nil, "claim", work, "7", "false")
		if err != nil {
			t.Fatalf("the same WORK claimed again: %v, %s", err, errOut)
		}
		tok := strings.TrimSpace(out)
		// The claim's owned cleanup, before any assertion: its teardown,
		// bounded, whatever the assertions below do.
		torn := false
		teardown := func() error {
			if torn {
				return nil
			}
			torn = true
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			c := exec.CommandContext(ctx, "bash", own, "teardown", work, tok, "nqn.test.none-")
			c.Env = append(cgroupGuestEnv(), "OWN_LOCK_DIR="+locks)
			if b, err := c.CombinedOutput(); err != nil {
				return fmt.Errorf("%v: %s", err, b)
			}
			return nil
		}
		t.Cleanup(func() {
			if err := teardown(); err != nil {
				t.Errorf("the claim's teardown: %v", err)
			}
		})
		if err := os.MkdirAll(work+"/log", 0o755); err != nil {
			t.Fatal(err)
		}
		_, errOut, err = run([]string{cgroupDaemonEnv + "=" + c.leaf}, "spawn", work, tok, "sleeper", "--", "sleep", "300")
		if err == nil || !strings.Contains(errOut, c.why) {
			t.Fatalf("spawn with the daemon leaf %s: %v, %q; want not started (%s)", c.leaf, err, errOut, c.why)
		}
		if b, _ := os.ReadFile(work + "/owned"); strings.Contains(string(b), "sleeper") {
			t.Fatalf("a refused spawn recorded a process: %q", b)
		}
		if err := teardown(); err != nil {
			t.Fatalf("teardown: %v", err)
		}
	}
}

// A declared (typed) operation runs DETACHED: its launch call returns at
// once and the runner polls the command's files under runner_io_dir
// (declared.RunDetached, the path of every declared action). Inside a
// cgroup run the launch call is a runner child, born in a tool leaf that
// ends when the call returns; the waiter it starts must still run the
// command to its end and write rc. Seen on a box: the launch dirs stayed
// empty and every typed operation ended 'timeout after <n>s'.
func TestCgroupDetachedDeclaredCommandReachesItsEndOnTheKernel(t *testing.T) {
	h, d, tmp := kernelRunStarted(t)
	t.Cleanup(func() { endLiveLeaves(t.Name(), d) })
	node := &infra.Node{IsLocal: true}
	marker := tmp + "/ran"
	cmd := "sleep 1; echo ran > " + marker + "; echo answered; exit 7"
	ctx, cancel := testkit.Deadline(t, context.Background(), 60*time.Second)
	defer cancel()
	out, errOut, code, err := declared.RunDetached(ctx, node, false, tmp+"/runner-io", cmd, 15*time.Second, 100*time.Millisecond)
	if err != nil || code != 7 || strings.TrimSpace(out) != "answered" {
		t.Fatalf("a detached declared command in a cgroup run did not reach its end: out %q, err %q, code %d, error %v; ran: %q; live leaves %v",
			out, errOut, code, err, strings.TrimSpace(cgReadFile(marker)), cgroupLiveBelow(d))
	}
	if got := strings.TrimSpace(cgReadFile(marker)); got != "ran" {
		t.Fatalf("the command answered but its own effect is missing: %q", got)
	}
	if err := cgroupEscapes(h, d, nil); err != nil {
		t.Fatalf("the census after the detached command: %v", err)
	}
}
