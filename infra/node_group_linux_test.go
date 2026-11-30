//go:build linux

package infra

import (
	"os/exec"
	"testing"
	"time"
)

// On Linux a cancelled command's whole tree is gone when Run returns, even processes that do not cooperate: a
// background child that ignores SIGTERM and has sent its stdio elsewhere (so no pipe holds Run), and the same in its
// own session (where a group signal cannot reach it, as a command sudo runs on a pty). Run waits for them; it does
// not return while they run.
func TestCancelledCommandLeavesNoTermIgnoringOrphan(t *testing.T) {
	cases := map[string]string{
		"term-ignoring, redirected":  `(trap '' TERM; exec sleep 300) </dev/null >/dev/null 2>&1 & echo $! > "$F"; wait`,
		"term-ignoring, own session": `setsid bash -c "trap '' TERM; exec sleep 300" </dev/null >/dev/null 2>&1 & echo $! > "$F"; wait`,
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := exec.LookPath("setsid"); err != nil {
				t.Skip("no setsid")
			}
			pid, el := runCancelled(t, script)
			if el > 30*time.Second {
				t.Fatalf("Run returned after %s", el)
			}
			if !gone(pid, 500*time.Millisecond) {
				t.Fatalf("child %d still runs when Run returned: orphaned", pid)
			}
		})
	}
}
