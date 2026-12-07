//go:build unix

package v3block

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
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

// killPgid kills process group pgid (one the test recorded, not its own).
func killPgid(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGKILL) }

// processAlive reports whether pid still runs: its /proc/<pid>/stat exists
// and its state is neither Z (a zombie, dead but not reaped: a PID 1 that
// does not reap leaves one, and kill(pid, 0) still succeeds on it) nor X.
func processAlive(pid int) bool {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(raw)
	i := strings.LastIndexByte(s, ')') // the command name may hold spaces or parens
	if i < 0 || i+2 >= len(s) {
		return false
	}
	switch s[i+2] {
	case 'Z', 'X':
		return false
	}
	return true
}

// procAvailable reports whether /proc carries process states here.
func procAvailable() bool {
	_, err := os.Stat("/proc/self/stat")
	return err == nil
}
