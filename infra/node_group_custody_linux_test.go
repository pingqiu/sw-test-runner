//go:build linux

package infra

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A recorded process whose /proc record cannot be read is UNKNOWN custody: finish reports it (it still runs) and
// never takes it for gone; once the record reads again, the obligation settles (the process is stopped). A failed
// /proc listing is reported too.
func TestUnreadableIdentityIsUnknownCustody(t *testing.T) {
	saved, savedRead, savedList := groupGrace, readStat, listPIDs
	groupGrace = 300 * time.Millisecond
	t.Cleanup(func() { groupGrace, readStat, listPIDs = saved, savedRead, savedList })

	// a live child that ignores SIGTERM, in its own session, reaped as soon as it exits
	c := exec.Command("bash", "-c", "trap '' TERM; exec sleep 300")
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	pid := c.Process.Pid
	reaped := make(chan struct{})
	go func() { _ = c.Wait(); close(reaped) }()
	me, st := procState(pid)
	if st != procPresent {
		t.Fatalf("the child cannot be read: %d", st)
	}
	t.Cleanup(func() { // identity-safe, on every path
		readStat = savedRead
		if p, st := procState(pid); st == procPresent && p.start == me.start {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		<-reaped
	})

	readStat = func(p int) ([]byte, error) {
		if p == pid {
			return nil, syscall.EACCES
		}
		return savedRead(p)
	}
	g := &groupGuard{cancelled: true, record: map[int]string{pid: me.start}}
	err := g.finish()
	if err == nil || !strings.Contains(err.Error(), "custody unknown") || !strings.Contains(err.Error(), strconv.Itoa(pid)) {
		t.Fatalf("an unreadable live child was certified: %v", err)
	}
	readStat = savedRead
	if p, st := procState(pid); st != procPresent || p.start != me.start {
		t.Fatalf("the child should still run while its custody was unknown: %d", st)
	}

	// the fault lifted: the same obligation settles, the child is stopped
	if err := g.finish(); err != nil {
		t.Fatalf("the obligation did not settle once readable: %v", err)
	}
	select {
	case <-reaped:
	case <-time.After(5 * time.Second):
		t.Fatal("the child still runs after finish settled")
	}

	// a failed listing is reported, not a clean answer
	listPIDs = func() ([]int, error) { return nil, errors.New("injected listing failure") }
	g2 := &groupGuard{cancelled: true, record: map[int]string{}}
	if err := g2.finish(); err == nil || !strings.Contains(err.Error(), "listing failed") {
		t.Fatalf("a failed /proc listing was certified: %v", err)
	}
}

// failOnce makes the first read of the chosen pid (pid 0: the first read of any pid) fail with EACCES; later reads
// pass.
func failOnce(t *testing.T, pid func() int) {
	t.Helper()
	var mu sync.Mutex
	done := false
	real := readStat
	readStat = func(p int) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if !done && (pid() == 0 || p == pid()) {
			done = true
			return nil, syscall.EACCES
		}
		return real(p)
	}
}

// startGuarded starts script under guardGroup (as Run does) and reaps it as soon as it exits.
func startGuarded(t *testing.T, script string) (*exec.Cmd, *groupGuard, chan struct{}) {
	t.Helper()
	// as Run does: a command with a Cancel func must come from CommandContext; the test calls Cancel itself
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := exec.CommandContext(ctx, "bash", "-c", script)
	g := guardGroup(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	go func() { _ = c.Wait(); close(reaped) }()
	return c, g, reaped
}

// stopByIdentity SIGKILLs pid if it still runs with start (read without any injected fault).
func stopByIdentity(pid int, start string, read func(int) ([]byte, error)) {
	saved := readStat
	readStat = read
	if p, st := procState(pid); st == procPresent && p.start == start {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	readStat = saved
}

// Uncertainty from the first read latches: it is reported until the process is proven gone, never settled by a
// later read, and a process recorded without an identity is never signalled on a guess.
func TestFirstReadFailuresStayUnknown(t *testing.T) {
	saved, savedRead, savedList := groupGrace, readStat, listPIDs
	groupGrace = 300 * time.Millisecond
	t.Cleanup(func() { groupGrace, readStat, listPIDs = saved, savedRead, savedList })

	t.Run("the leader's first read fails", func(t *testing.T) {
		c, g, reaped := startGuarded(t, "trap '' TERM; exec sleep 300")
		pid := c.Process.Pid
		me, _ := procState(pid)
		t.Cleanup(func() { stopByIdentity(pid, me.start, savedRead); <-reaped })
		failOnce(t, func() int { return pid })
		_ = c.Cancel()
		readStat = savedRead
		err := g.finish()
		if err == nil || !strings.Contains(err.Error(), "custody unknown") {
			t.Fatalf("a leader whose first read failed was settled: %v", err)
		}
		if p, st := procState(pid); st != procPresent || p.start != me.start {
			t.Fatal("a process recorded without an identity was signalled")
		}
	})

	t.Run("the first listing fails", func(t *testing.T) {
		c, g, reaped := startGuarded(t, "trap '' TERM; exec sleep 300")
		pid := c.Process.Pid
		me, _ := procState(pid)
		t.Cleanup(func() { stopByIdentity(pid, me.start, savedRead); <-reaped })
		first := true
		listPIDs = func() ([]int, error) {
			if first {
				first = false
				return nil, errors.New("injected listing failure")
			}
			return savedList()
		}
		_ = c.Cancel()
		err := g.finish()
		listPIDs = savedList
		if err == nil || !strings.Contains(err.Error(), "listing failed") {
			t.Fatalf("a failed first listing was undone by later ones: %v", err)
		}
	})

	t.Run("an own-session child unreadable when first scanned, then reparented", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "child.pid")
		c, g, reaped := startGuarded(t, `setsid bash -c "trap '' TERM; exec sleep 300" </dev/null >/dev/null 2>&1 & echo $! > `+f+`; wait`)
		var child int
		for end := time.Now().Add(5 * time.Second); child == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if b, err := os.ReadFile(f); err == nil {
				child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			}
		}
		if child == 0 {
			t.Fatal("no child pid")
		}
		ch, _ := procState(child)
		t.Cleanup(func() { stopByIdentity(child, ch.start, savedRead) })
		failOnce(t, func() int { return child })
		_ = c.Cancel() // the leader exits on SIGTERM; the child is reparented, never seen as the leader's
		<-reaped
		err := g.finish()
		readStat = savedRead
		if err == nil || !strings.Contains(err.Error(), "custody unknown") || !strings.Contains(err.Error(), strconv.Itoa(child)) {
			t.Fatalf("an unreadable child missed at its first scan was certified: %v", err)
		}
	})
}
