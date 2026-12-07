//go:build unix

package v3block

import (
	"os/exec"
	"syscall"
)

// ownGroup runs cmd in a process group of its own, so killGroup reaches every
// process it started (a fake v3ctl in flight, not only the bash running it).
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killGroup kills cmd's whole process group (nothing when it never started).
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// processAlive reports whether pid still names a running process.
func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
