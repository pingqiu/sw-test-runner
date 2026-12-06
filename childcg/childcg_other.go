//go:build !linux

package childcg

import "os/exec"

// earlyEnd: only Linux sees a leader's exit without reaping it; elsewhere
// a command is waited plainly, then its leaf (if any) is ended.
const earlyEnd = false

// apply does nothing: only Linux has cgroup v2 leaves (no maker is set
// there in a run).
func apply(c *exec.Cmd, fd int) {}

// exited is never called off Linux (earlyEnd false).
func exited(c *exec.Cmd) error { return nil }
