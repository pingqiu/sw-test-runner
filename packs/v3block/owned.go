package v3block

// Owned processes for the storm: a pid is only the process the run started
// while the process holding it started at the recorded start time. This is
// the pack's own ownership mechanism (declared/process.go: ProcStart,
// ProcState, SignalCmd, which checks the start time and signals in one
// command); a pid is never signalled on its number alone.

import (
	"context"
	"fmt"
	"time"

	"github.com/pingqiu/sw-test-runner/declared"
)

// ownedStart is pid's start time now, or "" when it does not run or cannot be read.
func ownedStart(ctx context.Context, node setRunner, pid string) string {
	start, state := declared.ProcStart(ctx, node, pid)
	if state != declared.ProcRunning {
		return ""
	}
	return start
}

// stopOwned stops the process pid started at start: TERM, then KILL, each
// bounded, each signal sent only while the pid still names that process. It
// returns "" once the owned process is gone (including when it was gone
// before, or the pid now names another process, which is never signalled),
// else why not.
func stopOwned(ctx context.Context, node setRunner, pid, start string, term time.Duration) string {
	if start == "" {
		return "no owned identity recorded for pid " + pid
	}
	for _, sig := range []struct {
		name  string
		bound time.Duration
	}{{"TERM", term}, {"KILL", 10 * time.Second}} {
		switch declared.ProcState(ctx, node, pid, start) {
		case declared.ProcGone:
			return ""
		case declared.ProcUnreadable:
			return fmt.Sprintf("pid %s: its identity cannot be read", pid)
		}
		if _, _, code, err := node.RunRoot(ctx, declared.SignalCmd("/proc", pid, start, sig.name)); err != nil || code != 0 {
			return fmt.Sprintf("pid %s: %s not sent (code %d %v)", pid, sig.name, code, err)
		}
		for end := time.Now().Add(sig.bound); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if declared.ProcState(ctx, node, pid, start) == declared.ProcGone {
				return ""
			}
		}
	}
	return fmt.Sprintf("pid %s (start %s) still running after TERM and KILL", pid, start)
}

// cleanupCtx is a context for cleanup that the operation's own (possibly
// cancelled) context does not end.
func cleanupCtx(bound time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), bound)
}
