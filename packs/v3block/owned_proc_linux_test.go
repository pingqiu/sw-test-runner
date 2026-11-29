//go:build linux

package v3block

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// testProc is a process a test started and must stop, by its identity: the
// pid and its start time (/proc/PID/stat field 22). A signal goes through a
// pidfd opened first and checked against the start time after, so it can
// only reach that process, never a later one with the same pid. Once the
// process is seen gone (or another process holds the pid) the obligation is
// retired and nothing is ever sent again.
type testProc struct {
	pid     int
	start   string
	settled bool
}

// procStartOf is pid's start time, or "" when it is gone or unreadable.
func procStartOf(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 > len(s) {
		return ""
	}
	f := strings.Fields(s[i+2:])
	if len(f) < 20 {
		return ""
	}
	return f[19]
}

// ownTestProc records pid's identity now and arms an identity-aware SIGKILL
// for the end of the test.
func ownTestProc(t *testing.T, pid int) *testProc {
	t.Helper()
	p := &testProc{pid: pid, start: procStartOf(pid)}
	if p.start == "" {
		t.Fatalf("pid %d: no identity to own", pid)
	}
	t.Cleanup(func() { p.signal(syscall.SIGKILL) })
	return p
}

// signal sends sig to the recorded process only: false when the obligation
// is retired, the pid is gone, or its start time is another process's (and
// then the obligation is retired).
func (p *testProc) signal(sig syscall.Signal) bool {
	if p.settled {
		return false
	}
	fd, err := unix.PidfdOpen(p.pid, 0)
	if err != nil {
		p.settled = true
		return false
	}
	defer unix.Close(fd)
	// The pidfd pins whichever process held the pid at the open: it is the
	// recorded one only if the start time still matches after the open.
	if procStartOf(p.pid) != p.start {
		p.settled = true
		return false
	}
	return unix.PidfdSendSignal(fd, sig, nil, 0) == nil
}

// gone reports whether the recorded process no longer runs (gone, a zombie,
// or the pid another process's) and then retires the obligation.
func (p *testProc) gone() bool {
	if p.settled {
		return true
	}
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(p.pid) + "/stat")
	s := string(b)
	if st := procStartOf(p.pid); st != p.start || (strings.LastIndexByte(s, ')') > 0 && strings.HasPrefix(s[strings.LastIndexByte(s, ')')+2:], "Z")) {
		p.settled = true
		return true
	}
	return false
}

// waitGone waits up to bound for the recorded process to be gone.
func (p *testProc) waitGone(bound time.Duration) bool {
	for end := time.Now().Add(bound); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if p.gone() {
			return true
		}
	}
	return p.gone()
}

// Review P1 (own_script_test cleanup): a stale identity gets no signal. A
// live child recorded with another start time is never signalled (and the
// obligation is retired), the right identity is, and once the process is
// gone nothing is sent again.
func TestTestProcSignalsOnlyItsIdentity(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	defer func() { _ = cmd.Process.Kill(); <-done }()
	pid := cmd.Process.Pid
	stale := &testProc{pid: pid, start: "1"}
	if stale.signal(syscall.SIGKILL) || !stale.settled {
		t.Fatal("a stale identity was signalled, or its obligation kept")
	}
	select {
	case <-done:
		t.Fatal("the process with a stale identity was killed")
	case <-time.After(100 * time.Millisecond):
	}
	p := &testProc{pid: pid, start: procStartOf(pid)}
	if p.start == "" || !p.signal(syscall.SIGKILL) {
		t.Fatalf("the recorded identity %q was not signalled", p.start)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the signalled process did not exit")
	}
	if !p.waitGone(time.Second) || p.signal(syscall.SIGKILL) {
		t.Fatal("a gone process's obligation was not retired")
	}
}
