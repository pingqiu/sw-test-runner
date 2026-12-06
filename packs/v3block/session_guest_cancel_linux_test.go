//go:build linux

package v3block

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	tr "github.com/pingqiu/sw-test-runner"
)

// userHost runs the guests as the current user (no sudo): the control is
// the leaf's end and the step's join, not root, and a pack runs it as a
// user without sudo.
type userHost struct{ cgroupOS }

func (userHost) IsRoot() bool { return true }

// A session step cancelled while a guest command runs (the soak stopped by
// SIGINT) must not leave that command behind: its processes hold the
// session's mount, and the teardown's unmount then finds it busy. The
// guest command is born in a leaf of its own; when the step's context
// ends, the step writes the leaf's cgroup.kill, finds it empty within the
// bound, removes it and marks its receipt ended, before it returns. Red
// control: the guest command (a shell that records its pid, then sleeps)
// survived the cancelled step. Needs a delegated cgroup v2 subtree (see
// cgroup_linux_test.go); the test binary is moved into D/supervisor for
// the step and back before its tree is ended.
func TestSessionGuestCancelledEndsItsLeafBeforeItReturns(t *testing.T) {
	c := cgroupTestTree(t)
	t.Cleanup(func() {
		if err := os.WriteFile(c.self+"/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
			failStop(t.Name(), "moving the test binary back: "+err.Error())
		}
	})
	if err := os.WriteFile(c.d+"/supervisor/cgroup.procs", []byte(strconv.Itoa(os.Getpid())), 0); err != nil {
		t.Fatal(err)
	}
	mount, logs := filepath.Join(c.tmp, "mnt"), filepath.Join(c.tmp, "log")
	for _, p := range []string{mount, logs + "/groups"} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h, err := tr.OpenHistory(filepath.Join(c.tmp, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s := &sessionRun{c: sessionConfig{volume: "sv", mount: mount, workspace: "repo", logDir: logs, client: "c1"},
		actx: &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, cg: userHost{c.h}, d: c.d, token: "tok"}
	pidFile := filepath.Join(c.tmp, "guest.pid")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var gerr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, gerr = s.guest(ctx, "round", "build", 1, []string{"sh", "-c", "echo $$ > " + shellQuote(pidFile) + "; exec sleep 300"}, 60*time.Second, nil)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			failStop(t.Name(), "the guest step did not return 60 s after its cancel")
		}
	})
	pid := readPid(t, pidFile)
	pfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pfd)
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		t.Fatal("the cancelled step did not return within 45 s")
	}
	if el := time.Since(start); el > 45*time.Second {
		t.Fatalf("the cancelled step returned after %v", el)
	}
	if gerr != nil {
		t.Fatalf("the settlement failed: %v", gerr)
	}
	if !pidfdExited(pfd, time.Second) {
		t.Fatalf("the guest command (pid %d) is still running after the cancelled step returned", pid)
	}
	if _, err := os.Stat(c.d + "/g1-tok"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the guest's leaf is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(logs, "groups", "0001-build.ended")); err != nil {
		t.Fatalf("the receipt is not marked ended: %v", err)
	}
}
