//go:build linux

package v3block

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// guestProcStart is a live process's start time (field 22 of its stat), "" when
// it is gone or a zombie.
func guestProcStart(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndex(s, ")")+1:])
	if len(f) < 20 || f[0] == "Z" {
		return ""
	}
	return f[19]
}

// endOwned ends a process the test started (pid with its recorded start),
// only while that identity lives, and proves it gone, or stops the test
// binary.
func endOwned(name string, pid int, start string) {
	if pid <= 1 || start == "" {
		return
	}
	if guestProcStart(pid) == start {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if guestProcStart(pid) != start {
			return
		}
	}
	failStop(name, fmt.Sprintf("pid %d (start %s) still alive 10 s after SIGKILL", pid, start))
}

// A session step cancelled while a guest command runs (the soak stopped by
// SIGINT) must not leave that command behind: its processes hold the
// session's mount, and the teardown's unmount then finds it busy. The
// guest command runs in a session of its own whose leader (the anchor,
// its pid and start time in the receipt) holds until the step settles it;
// when the step's context ends, the step ends the session's members by
// group id while the anchor is the recorded one, the anchor last, and
// joins it before it returns. Red control: the guest command (here a shell
// that records its pid, then sleeps) survived the cancelled step.
//
// The control's own cleanup is unconditional and bounded: the guest runs
// in a goroutine under a watchdog; on every path the guest's process and
// the anchor (each by its recorded pid and start) are ended and proved
// gone, and the goroutine joined, or the test binary stops.
func TestSessionGuestCancelledEndsItsGroupBeforeItReturns(t *testing.T) {
	d := t.TempDir()
	mount, logs := filepath.Join(d, "mnt"), filepath.Join(d, "log")
	for _, p := range []string{mount, logs} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h, err := tr.OpenHistory(filepath.Join(d, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s := &sessionRun{c: sessionConfig{volume: "sv", mount: mount, workspace: "repo", logDir: logs, client: "c1"},
		actx: &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, node: userNode{tr.NewLocalNode("host")}}
	pidFile := filepath.Join(d, "guest.pid")
	receipt := filepath.Join(logs, "groups", "0001-build.pgid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The identities the test started, read as soon as they exist.
	var guestPID, anchorPID int
	var guestStart, anchorStart string
	started := make(chan struct{})
	go func() {
		defer close(started)
		for i := 0; i < 200; i++ {
			if b, err := os.ReadFile(pidFile); err == nil {
				if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && p > 1 {
					guestPID, guestStart = p, guestProcStart(p)
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		if b, err := os.ReadFile(receipt); err == nil {
			if f := strings.Fields(strings.SplitN(string(b), "\n", 2)[0]); len(f) == 2 {
				anchorPID, _ = strconv.Atoi(f[0])
				anchorStart = f[1]
			}
		}
	}()

	var gerr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, gerr = s.guest(ctx, "round", "build", 1, []string{"sh", "-c", "echo $$ > " + shellQuote(pidFile) + "; exec sleep 300"}, 60*time.Second, nil)
	}()
	// Unconditional, bounded: cancel, join the guest, end what the test started.
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			failStop(t.Name(), "the guest step did not return 60 s after its cancel")
		}
		<-started
		endOwned(t.Name(), guestPID, guestStart)
		endOwned(t.Name(), anchorPID, anchorStart)
	})

	<-started
	if guestPID == 0 || guestStart == "" {
		t.Fatal("the guest command never started")
	}
	if anchorPID <= 1 || anchorStart == "" {
		t.Fatal("no receipt of the session's leader (pid and start time)")
	}
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		t.Fatalf("the cancelled step did not return within 45 s")
	}
	if el := time.Since(start); el > 45*time.Second {
		t.Fatalf("the cancelled step returned after %v", el)
	}
	if gerr != nil {
		t.Fatalf("the settlement failed: %v", gerr)
	}
	if guestProcStart(guestPID) == guestStart {
		t.Fatalf("the guest command (pid %d) is still running after the cancelled step returned", guestPID)
	}
	if guestProcStart(anchorPID) == anchorStart {
		t.Fatalf("the session's leader (pid %d) is still running after the step settled it", anchorPID)
	}
	if b, _ := os.ReadFile(receipt); !strings.Contains(string(b), "\nended") {
		t.Fatalf("the receipt records no end: %q", b)
	}
}

// userNode runs every command as the current user, RunRoot as Run: the
// control is the session's end and join, not root, and a pack runs it as
// a user without sudo (LocalNode's RunRoot would be "sudo -n", which fails
// there before the guest starts).
type userNode struct{ n *tr.LocalNode }

func (u userNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	return u.n.Run(ctx, cmd)
}
func (u userNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return u.n.Run(ctx, cmd)
}
