//go:build linux

package childcg

import (
	"os/exec"
	"syscall"
)

// apply makes c start born in the leaf held by fd (clone3 with
// CLONE_INTO_CGROUP).
func apply(c *exec.Cmd, fd int) {
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.UseCgroupFD, c.SysProcAttr.CgroupFD = true, fd
}
