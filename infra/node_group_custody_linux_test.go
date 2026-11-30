//go:build linux

package infra

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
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
