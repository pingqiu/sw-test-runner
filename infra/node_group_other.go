//go:build !linux && !windows

package infra

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// groupGrace is how long a cancelled local command's process group has, after SIGTERM, before SIGKILL.
var groupGrace = 10 * time.Second

// groupGuard, off Linux (no /proc tree): the command runs in its own process group; cancel sends the group SIGTERM,
// and finish SIGKILLs the group after groupGrace. A process that left the group (its own session) is not reached
// here: only Linux guarantees the whole tree.
type groupGuard struct {
	mu        sync.Mutex
	cancelled bool
	pgid      int
}

func guardGroup(c *exec.Cmd) *groupGuard {
	g := &groupGuard{}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		g.mu.Lock()
		g.cancelled, g.pgid = true, c.Process.Pid
		g.mu.Unlock()
		return syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
	}
	c.WaitDelay = groupGrace + 5*time.Second
	return g
}

func (g *groupGuard) finish() error {
	g.mu.Lock()
	cancelled, pgid := g.cancelled, g.pgid
	g.mu.Unlock()
	if !cancelled {
		return nil
	}
	for end := time.Now().Add(groupGrace); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if syscall.Kill(-pgid, 0) != nil {
			return nil
		}
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	return nil
}
