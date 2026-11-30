//go:build !windows

package infra

import (
	"os/exec"
	"syscall"
	"time"
)

// groupGrace is how long a cancelled local command's process group has, after SIGTERM, before SIGKILL.
const groupGrace = 10 * time.Second

// stopGroupOnCancel runs c in its own process group, and on cancel stops the whole group: SIGTERM first (sudo
// relays it to the command it runs, even one in its own session, which a SIGKILL of sudo could not), then SIGKILL
// after groupGrace unless the command returned. Without it, cancelling kills only the direct child (bash or sudo)
// and its children run on, orphaned, holding the output pipes. done is closed by the caller once Run returns, so a
// pgid reused after the group exited is never signalled.
func stopGroupOnCancel(c *exec.Cmd, done <-chan struct{}) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error {
		pgid := c.Process.Pid
		err := syscall.Kill(-pgid, syscall.SIGTERM)
		go func() {
			select {
			case <-done:
			case <-time.After(groupGrace):
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		}()
		return err
	}
	// a child that keeps the output pipes open cannot keep Run from returning
	c.WaitDelay = groupGrace + 5*time.Second
}
