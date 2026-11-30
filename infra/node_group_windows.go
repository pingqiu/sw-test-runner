//go:build windows

package infra

import (
	"os/exec"
	"time"
)

// stopGroupOnCancel on Windows: a local command runs through wsl.exe, whose Linux processes are not this process's
// group; cancel keeps exec's default (kill wsl.exe), and WaitDelay keeps a held pipe from blocking Run.
func stopGroupOnCancel(c *exec.Cmd, _ <-chan struct{}) {
	c.WaitDelay = 15 * time.Second
}
