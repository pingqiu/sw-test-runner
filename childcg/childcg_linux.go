//go:build linux

package childcg

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// earlyEnd: Linux sees the leader's exit without reaping it, so the leaf
// is ended before the reaping wait (which joins the output copies).
const earlyEnd = true

// apply makes c start born in the leaf held by fd (clone3 with
// CLONE_INTO_CGROUP).
func apply(c *exec.Cmd, fd int) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.UseCgroupFD, c.SysProcAttr.CgroupFD = true, fd
}

// exited blocks until the started command's leader has exited (or was
// killed by its context), without reaping it: waitid(P_PID, WEXITED |
// WNOWAIT). The pid cannot be reused before the reaping wait. Not
// started: nothing to see.
func exited(c *exec.Cmd) error {
	if c.Process == nil {
		return nil
	}
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, c.Process.Pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("its leader's exit could not be seen (waitid): %w", err)
		}
		return nil
	}
}
