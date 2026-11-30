//go:build linux

package infra

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// groupGrace is how long a cancelled local command's processes have, after SIGTERM, before SIGKILL.
var groupGrace = 10 * time.Second

// proc is one process by identity: its pid and its start time (field 22 of /proc/PID/stat), with its parent and
// process group.
type proc struct {
	pid, ppid, pgrp int
	start           string
}

// procTable reads every process of /proc; a process that exits while it is read is skipped.
func procTable() map[int]proc {
	out := map[int]proc{}
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, d := range dirs {
		if p, ok := readProc(d); ok {
			out[p.pid] = p
		}
	}
	return out
}

func readProc(dir string) (proc, bool) {
	b, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return proc{}, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return proc{}, false
	}
	f := strings.Fields(s[i+1:]) // f[0] is field 3 (state)
	if len(f) < 20 {
		return proc{}, false
	}
	pid, e1 := strconv.Atoi(filepath.Base(dir))
	ppid, e2 := strconv.Atoi(f[1])
	pgrp, e3 := strconv.Atoi(f[2])
	if e1 != nil || e2 != nil || e3 != nil {
		return proc{}, false
	}
	return proc{pid: pid, ppid: ppid, pgrp: pgrp, start: f[19]}, true
}

// tree is every process descended from one of roots (by identity), or in the process group pgid: the command's
// processes, including one sudo started in its own session and one a cancelled parent left orphaned.
func tree(t map[int]proc, roots map[int]string, pgid int) map[int]string {
	out := map[int]string{}
	for pid, start := range roots {
		if p, ok := t[pid]; ok && p.start == start {
			out[pid] = start
		}
	}
	for _, p := range t {
		if pgid > 0 && p.pgrp == pgid {
			out[p.pid] = p.start
		}
	}
	for grew := true; grew; { // the closure under "parent is in the tree"
		grew = false
		for _, p := range t {
			if _, in := out[p.pid]; in {
				continue
			}
			if ps, ok := out[p.ppid]; ok && t[p.ppid].start == ps {
				out[p.pid] = p.start
				grew = true
			}
		}
	}
	return out
}

// signalTree signals each process of want that still runs with its recorded start time; a pid now naming another
// process is never signalled.
func signalTree(want map[int]string, sig syscall.Signal) {
	for pid, start := range want {
		if p, ok := readProc("/proc/" + strconv.Itoa(pid)); ok && p.start == start {
			_ = syscall.Kill(pid, sig)
		}
	}
}

func treeAlive(want map[int]string) []int {
	var out []int
	for pid, start := range want {
		if p, ok := readProc("/proc/" + strconv.Itoa(pid)); ok && p.start == start {
			out = append(out, pid)
		}
	}
	sort.Ints(out)
	return out
}

// groupGuard stops a cancelled local command's whole tree and keeps Run from returning until it is gone.
type groupGuard struct {
	c         *exec.Cmd
	mu        sync.Mutex
	cancelled bool
	pgid      int
	known     map[int]string // the tree at cancel, by identity
}

// guardGroup runs c in its own process group. On cancel it records the command's tree by identity (the group, and
// every descendant, wherever its session) and sends each SIGTERM: sudo relays it to its command, and a command in
// its own session gets it directly. finish then waits for that tree.
func guardGroup(c *exec.Cmd) *groupGuard {
	g := &groupGuard{c: c}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		pid := c.Process.Pid
		t := procTable()
		root := map[int]string{}
		if p, ok := t[pid]; ok {
			root[pid] = p.start
		}
		known := tree(t, root, pid)
		g.mu.Lock()
		g.cancelled, g.pgid, g.known = true, pid, known
		g.mu.Unlock()
		signalTree(known, syscall.SIGTERM)
		return nil
	}
	// a process that keeps the output pipes open cannot keep Run from returning
	c.WaitDelay = groupGrace + 5*time.Second
	return g
}

// finish, after Run returned: for a cancelled command, wait for its tree to exit; after groupGrace SIGKILL every
// process of it that still runs (by identity, with descendants it started since), and report any that survives.
func (g *groupGuard) finish() error {
	g.mu.Lock()
	cancelled, pgid, known := g.cancelled, g.pgid, g.known
	g.mu.Unlock()
	if !cancelled {
		return nil
	}
	current := func() map[int]string { return tree(procTable(), known, pgid) }
	for end := time.Now().Add(groupGrace); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if len(treeAlive(current())) == 0 {
			return nil
		}
	}
	signalTree(current(), syscall.SIGKILL)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if len(treeAlive(current())) == 0 {
			return nil
		}
	}
	return fmt.Errorf("processes of the cancelled command survive SIGKILL: %v", treeAlive(current()))
}
