//go:build !linux

package childcg

import "os/exec"

// Apply does nothing: only Linux has cgroup v2 leaves.
func Apply(c *exec.Cmd) {}
