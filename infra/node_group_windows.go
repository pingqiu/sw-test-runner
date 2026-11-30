//go:build windows

package infra

import (
	"os/exec"
	"time"
)

// groupGuard on Windows: a local command runs through wsl.exe, whose Linux processes are not this process's
// group; cancel keeps exec's default (kill wsl.exe), and WaitDelay keeps a held pipe from blocking Run.
type groupGuard struct{}

func guardGroup(c *exec.Cmd) *groupGuard {
	c.WaitDelay = 15 * time.Second
	return &groupGuard{}
}

func (*groupGuard) finish() error { return nil }
