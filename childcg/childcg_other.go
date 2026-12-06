//go:build !linux

package childcg

import "os/exec"

// apply does nothing: only Linux has cgroup v2 leaves (no maker is set
// there).
func apply(c *exec.Cmd, fd int) {}
