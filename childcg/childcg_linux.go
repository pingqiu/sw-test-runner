//go:build linux

package childcg

import (
	"os/exec"
	"syscall"
)

// Apply makes c start born in the adopted leaf (clone3 with
// CLONE_INTO_CGROUP), when one is adopted.
func Apply(c *exec.Cmd) {
	f := current()
	if f < 0 {
		return
	}
	if c.SysProcAttr == nil {
		c.SysProcAttr = &syscall.SysProcAttr{}
	}
	c.SysProcAttr.UseCgroupFD, c.SysProcAttr.CgroupFD = true, f
}
