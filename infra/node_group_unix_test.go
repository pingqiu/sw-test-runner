//go:build !windows

package infra

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runCancelled runs script on a native node, cancels it after 2 s, and returns the pid the script recorded in $F
// and how long Run took.
func runCancelled(t *testing.T, script string) (int, time.Duration) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "child.pid")
	n := &Node{IsNative: true}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if _, _, _, err := n.Run(ctx, "F="+f+"; "+script); err == nil {
		t.Fatal("the command was not cancelled")
	}
	el := time.Since(start)
	b, rerr := os.ReadFile(f)
	pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
	if rerr != nil || perr != nil {
		t.Fatalf("no child pid recorded: %v %v", rerr, perr)
	}
	return pid, el
}

func gone(pid int, within time.Duration) bool {
	for end := time.Now().Add(within); ; time.Sleep(100 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		if time.Now().After(end) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			return false
		}
	}
}

// A cancelled local command's cooperative children are gone soon after Run returns: a background child, and a child
// in its own session whose parent relays SIGTERM (the shape of sudo running a command on a pty). Before the group
// stop, cancel killed only bash with SIGKILL and both ran on, orphaned.
func TestCancelledCommandLeavesNoOrphan(t *testing.T) {
	cases := map[string]string{
		"background child":           `sleep 300 & echo $! > "$F"; wait`,
		"relayed to its own session": `trap 'kill -TERM $c' TERM; setsid sleep 300 & c=$!; echo $c > "$F"; wait $c; wait $c`,
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(script, "setsid") {
				if _, err := exec.LookPath("setsid"); err != nil {
					t.Skip("no setsid")
				}
			}
			pid, el := runCancelled(t, script)
			if el > 30*time.Second {
				t.Fatalf("Run returned after %s", el)
			}
			if !gone(pid, 15*time.Second) {
				t.Fatalf("child %d still runs after the cancel: orphaned", pid)
			}
		})
	}
}
