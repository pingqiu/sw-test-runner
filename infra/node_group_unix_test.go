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

// A cancelled local command leaves nothing behind: its background child, and a child in its own session whose
// parent relays SIGTERM (the shape of sudo running a command on a pty), are both gone soon after Run returns.
// Before the group stop, cancel killed only bash with SIGKILL and both children ran on, orphaned.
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
			f := filepath.Join(t.TempDir(), "child.pid")
			n := &Node{IsNative: true}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			_, _, _, err := n.Run(ctx, "F="+f+"; "+script)
			if err == nil {
				t.Fatal("the command was not cancelled")
			}
			if el := time.Since(start); el > groupGrace+10*time.Second {
				t.Fatalf("Run returned after %s", el)
			}
			b, rerr := os.ReadFile(f)
			pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
			if rerr != nil || perr != nil {
				t.Fatalf("no child pid recorded: %v %v", rerr, perr)
			}
			for end := time.Now().Add(groupGrace + 5*time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
				if syscall.Kill(pid, 0) != nil {
					return
				}
			}
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child %d still runs after the cancel: orphaned", pid)
		})
	}
}
