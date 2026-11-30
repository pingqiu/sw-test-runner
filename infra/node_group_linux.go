//go:build linux

package infra

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// groupGrace is how long a cancelled local command's processes have, after SIGTERM, before SIGKILL.
var groupGrace = 10 * time.Second

// What a cancelled command's cleanup guarantees, and what it does not:
//   - At cancel, the command's tree is recorded by identity (pid and start time, from /proc): its process group and
//     every descendant, wherever its session (a command sudo runs on a pty included). Every scan afterwards adds the
//     descendants it finds to that record, and a recorded process stays an obligation until it is proven gone or
//     replaced: a /proc read or listing that fails is UNKNOWN custody, reported, never taken for absence.
//   - Not covered (a stated limit): a process that, between two scans, forks a child into a new session and exits
//     (the child is then reparented and was never seen). The runner's own commands (stage2io, sudo, the product's
//     binaries) do not do that. Containing every descendant (a cgroup per command, e.g. systemd-run --scope, killed
//     as a whole) is a follow-up, with two more: a check-then-signal by pid is a narrow race, not a held process
//     handle; and the pgid is rescanned after its leader exited.

// proc is one process by identity: its pid and its start time (field 22 of /proc/PID/stat), with its parent and
// process group.
type proc struct {
	pid, ppid, pgrp int
	start           string
}

// What a /proc read can say of a process.
const (
	procPresent = iota
	procAbsent  // no such process (ENOENT): it has exited
	procUnknown // the read failed otherwise, or the record is malformed: nothing may be concluded
)

// The /proc reads, replaceable in tests: one process's stat, and the pids listed.
var (
	readStat = func(pid int) ([]byte, error) { return os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") }
	listPIDs = func() ([]int, error) {
		es, err := os.ReadDir("/proc")
		if err != nil {
			return nil, err
		}
		var out []int
		for _, e := range es {
			if pid, err := strconv.Atoi(e.Name()); err == nil {
				out = append(out, pid)
			}
		}
		return out, nil
	}
)

// procState reads one process.
func procState(pid int) (proc, int) {
	b, err := readStat(pid)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return proc{}, procAbsent
		}
		return proc{}, procUnknown
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return proc{}, procUnknown
	}
	f := strings.Fields(s[i+1:]) // f[0] is field 3 (state)
	if len(f) < 20 {
		return proc{}, procUnknown
	}
	ppid, e1 := strconv.Atoi(f[1])
	pgrp, e2 := strconv.Atoi(f[2])
	if e1 != nil || e2 != nil {
		return proc{}, procUnknown
	}
	return proc{pid: pid, ppid: ppid, pgrp: pgrp, start: f[19]}, procPresent
}

// procTable reads every listed process: those read, and those whose read failed (unknown). A failed listing is an
// error: then no process outside the record can be found.
func procTable() (map[int]proc, map[int]bool, error) {
	pids, err := listPIDs()
	t, unknown := map[int]proc{}, map[int]bool{}
	for _, pid := range pids {
		switch p, st := procState(pid); st {
		case procPresent:
			t[pid] = p
		case procUnknown:
			unknown[pid] = true
		}
	}
	return t, unknown, err
}

// extend adds to record the processes of table t that belong to the command: its process group pgid, and every
// descendant of a recorded process that runs with its recorded start time. The record only grows.
func extend(record map[int]string, t map[int]proc, pgid int) {
	for _, p := range t {
		if pgid > 0 && p.pgrp == pgid {
			if _, in := record[p.pid]; !in {
				record[p.pid] = p.start
			}
		}
	}
	for grew := true; grew; { // the closure under "parent is recorded and still the same process"
		grew = false
		for _, p := range t {
			if _, in := record[p.pid]; in {
				continue
			}
			if ps, ok := record[p.ppid]; ok && t[p.ppid].start == ps {
				record[p.pid] = p.start
				grew = true
			}
		}
	}
}

// custody reads every recorded process: alive (same start time), or unknown (its read failed). One proven gone, or
// whose pid now names another process, is settled. A process recorded without an identity (start "": its first
// read failed) settles only when proven gone: a later read cannot prove it was replaced.
func custody(record map[int]string) (alive, unknown []int) {
	for pid, start := range record {
		switch p, st := procState(pid); {
		case st == procAbsent:
		case start == "" || st == procUnknown:
			unknown = append(unknown, pid)
		case p.start == start:
			alive = append(alive, pid)
		}
	}
	sort.Ints(alive)
	sort.Ints(unknown)
	return alive, unknown
}

// signalRecord signals each recorded process that still runs with its recorded start time.
func signalRecord(record map[int]string, sig syscall.Signal) {
	for pid, start := range record {
		if p, st := procState(pid); st == procPresent && p.start == start {
			_ = syscall.Kill(pid, sig)
		}
	}
}

// groupGuard stops a cancelled local command's whole tree and keeps Run from returning until it is gone.
type groupGuard struct {
	c         *exec.Cmd
	mu        sync.Mutex
	cancelled bool
	pgid      int
	record    map[int]string // the command's processes by identity, from cancel on
	unsure    map[int]bool   // pids whose record could not be read during a scan: latched until proven gone
	listErr   error          // the first failed /proc listing: latched, a later listing cannot undo what it missed
}

// guardGroup runs c in its own process group. On cancel it records the command's tree and sends each process
// SIGTERM: sudo relays it to its command, and a command in its own session gets it directly. finish then waits.
func guardGroup(c *exec.Cmd) *groupGuard {
	g := &groupGuard{c: c, record: map[int]string{}, unsure: map[int]bool{}}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		pid := c.Process.Pid
		g.mu.Lock()
		g.cancelled, g.pgid = true, pid
		if p, st := procState(pid); st == procPresent {
			g.record[pid] = p.start
		} else if st == procUnknown {
			g.record[pid] = "" // an identity that could not be read: never signalled, never settled until read
		}
		g.scan()
		record := copyRecord(g.record)
		g.mu.Unlock()
		signalRecord(record, syscall.SIGTERM)
		return nil
	}
	// a process that keeps the output pipes open cannot keep Run from returning
	c.WaitDelay = groupGrace + 5*time.Second
	return g
}

// scan adds the command's processes found in /proc to the record (g.mu held). Uncertainty latches: a pid that could
// not be read stays unsure until it reads absent (it may be the command's, unseen), and a failed listing stays
// reported for the guard's life.
func (g *groupGuard) scan() {
	if g.unsure == nil {
		g.unsure = map[int]bool{}
	}
	t, unknown, err := procTable()
	if err != nil && g.listErr == nil {
		g.listErr = err
	}
	for pid := range unknown {
		g.unsure[pid] = true
	}
	for pid := range g.unsure {
		if _, st := procState(pid); st == procAbsent {
			delete(g.unsure, pid)
		}
	}
	extend(g.record, t, g.pgid)
}

func copyRecord(r map[int]string) map[int]string {
	out := make(map[int]string, len(r))
	for k, v := range r {
		out[k] = v
	}
	return out
}

// status scans once more and reads every recorded process.
func (g *groupGuard) status() (alive, unknown []int, listErr error) {
	g.mu.Lock()
	g.scan()
	record, listErr := copyRecord(g.record), g.listErr
	var unsure []int
	for pid := range g.unsure {
		if _, in := record[pid]; !in {
			unsure = append(unsure, pid)
		}
	}
	g.mu.Unlock()
	alive, unknown = custody(record)
	unknown = append(unknown, unsure...)
	sort.Ints(unknown)
	return alive, unknown, listErr
}

// finish, after Run returned: for a cancelled command, wait for its recorded tree to exit; after groupGrace SIGKILL
// every recorded process that still runs; then report any that survives, any whose custody is unknown (an
// unreadable /proc record), and a failed listing. It returns nil only when every obligation is proven settled.
func (g *groupGuard) finish() error {
	g.mu.Lock()
	cancelled := g.cancelled
	g.mu.Unlock()
	if !cancelled {
		return nil
	}
	settled := func() bool {
		alive, unknown, listErr := g.status()
		return len(alive) == 0 && len(unknown) == 0 && listErr == nil
	}
	for end := time.Now().Add(groupGrace); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if settled() {
			return nil
		}
	}
	g.mu.Lock()
	record := copyRecord(g.record)
	g.mu.Unlock()
	signalRecord(record, syscall.SIGKILL)
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if settled() {
			return nil
		}
	}
	alive, unknown, listErr := g.status()
	var why []string
	if len(alive) > 0 {
		why = append(why, fmt.Sprintf("processes survive SIGKILL: %v", alive))
	}
	if len(unknown) > 0 {
		why = append(why, fmt.Sprintf("custody unknown (their /proc record cannot be read): %v", unknown))
	}
	if listErr != nil {
		why = append(why, fmt.Sprintf("the /proc listing failed (%v): processes outside the record cannot be found", listErr))
	}
	if len(why) == 0 {
		return nil
	}
	return fmt.Errorf("the cancelled command's cleanup is not proven: %s", strings.Join(why, "; "))
}
