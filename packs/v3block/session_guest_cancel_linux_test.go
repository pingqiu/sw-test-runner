//go:build linux

package v3block

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// A session step cancelled while a guest command runs (the soak stopped by
// SIGINT) must not leave that command behind: its processes hold the
// session's mount, and the teardown's unmount then finds it busy. The
// guest command is its own process group, its id recorded (the .pgid
// receipt) before it starts; when the step's context ends, the step ends
// that group by its recorded id, checked by session and group, and joins
// it before it returns. Red control: the guest command (here a shell that
// records its pid, then sleeps) survived the cancelled step.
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
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 100; i++ {
			if _, err := os.Stat(pidFile); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	if _, err := s.guest(ctx, "round", "build", 1, []string{"sh", "-c", "echo $$ > " + shellQuote(pidFile) + "; exec sleep 300"}, 60*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 45*time.Second {
		t.Fatalf("the cancelled step returned after %v", el)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the guest command never started: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 1 {
		t.Fatalf("pid file %q", b)
	}
	if st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		s := string(st)
		if !strings.HasPrefix(strings.TrimSpace(s[strings.LastIndex(s, ")")+1:]), "Z") {
			_ = killPID(pid)
			t.Fatalf("the guest command (pid %d) is still running after the cancelled step returned", pid)
		}
	}
}

// userNode runs every command as the current user, RunRoot as Run: the
// control is the group's end and join, not root, and a pack runs it as a
// user without sudo (LocalNode's RunRoot would be "sudo -n", which fails
// there before the guest starts).
type userNode struct{ n *tr.LocalNode }

func (u userNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	return u.n.Run(ctx, cmd)
}
func (u userNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return u.n.Run(ctx, cmd)
}

// killPID ends a process the red control left behind, so the test leaks
// nothing.
func killPID(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}
