//go:build linux

package v3block

import (
	"errors"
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
// pid and its start time (/proc/PID/stat field 22). Its state is one of:
//   - procOwned: it runs with that start time; a signal goes through a pidfd
//     opened first and checked against the start time after, so it can only
//     reach that process;
//   - procGoneForSure: the pidfd shows it exited, or /proc/PID is absent:
//     the obligation is retired;
//   - procReplaced: the pid runs with another start time: retired, and
//     nothing is ever sent to it;
//   - procUnknown: the pidfd could not be opened or the stat not read: it
//     stays owned and is retried, never counted as settled.
type testProc struct {
	pid     int
	start   string
	settled bool
}

const (
	procOwned       = "owned"
	procGoneForSure = "gone"
	procReplaced    = "replaced"
	procUnknown     = "unknown"
)

// The pidfd open and the stat read (a test injects failures).
var (
	testPidfdOpen = func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) }
	testReadStat  = func(pid int) ([]byte, error) { return os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") }
)

// parseStat is a stat's state letter and start time, or false.
func parseStat(b []byte) (string, string, bool) {
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 > len(s) {
		return "", "", false
	}
	f := strings.Fields(s[i+2:])
	if len(f) < 20 {
		return "", "", false
	}
	return f[0], f[19], true
}

// procStartOf is pid's start time, or "" when it is gone or unreadable.
func procStartOf(pid int) string {
	b, err := testReadStat(pid)
	if err != nil {
		return ""
	}
	_, st, ok := parseStat(b)
	if !ok {
		return ""
	}
	return st
}

// ownTestProc records pid's identity now and arms an identity-aware SIGKILL
// for the end of the test, retried while the state is unknown.
func ownTestProc(t *testing.T, pid int) *testProc {
	t.Helper()
	p := &testProc{pid: pid, start: procStartOf(pid)}
	if p.start == "" {
		t.Fatalf("pid %d: no identity to own", pid)
	}
	t.Cleanup(func() {
		if !p.stop(5 * time.Second) {
			t.Errorf("pid %d (start %s): still owned at the end of the test, its state %s", p.pid, p.start, p.state(nil))
		}
	})
	return p
}

// state classifies the recorded process; with send not nil it also sends
// that signal when (and only when) the state is owned, through the pidfd.
func (p *testProc) state(send *syscall.Signal) string {
	if p.settled {
		return procGoneForSure
	}
	fd, err := testPidfdOpen(p.pid)
	if errors.Is(err, unix.ESRCH) {
		return procGoneForSure
	}
	if err != nil {
		return procUnknown
	}
	defer unix.Close(fd)
	b, err := testReadStat(p.pid)
	if errors.Is(err, os.ErrNotExist) {
		return procGoneForSure
	}
	if err != nil {
		return procUnknown
	}
	letter, start, ok := parseStat(b)
	switch {
	case !ok:
		return procUnknown
	case start != p.start:
		// Read after the pidfd's open: the recorded process is gone and
		// another holds the pid.
		return procReplaced
	case letter == "Z":
		return procGoneForSure
	}
	// The start time matches after the open, so the pidfd is the recorded
	// process; readable means it has exited.
	if n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0); err == nil && n > 0 {
		return procGoneForSure
	}
	if send != nil && unix.PidfdSendSignal(fd, *send, nil, 0) != nil {
		return procUnknown
	}
	return procOwned
}

// signal sends sig to the recorded process only: true when it was sent
// (owned). Confirmed gone or replaced retires the obligation; unknown
// keeps it.
func (p *testProc) signal(sig syscall.Signal) bool {
	switch p.state(&sig) {
	case procOwned:
		return true
	case procGoneForSure, procReplaced:
		p.settled = true
	}
	return false
}

// gone reports whether the obligation is settled: the process confirmed
// gone or replaced (then retired). Unknown is not gone.
func (p *testProc) gone() bool {
	switch p.state(nil) {
	case procGoneForSure, procReplaced:
		p.settled = true
		return true
	}
	return false
}

// waitGone waits up to bound for the obligation to settle.
func (p *testProc) waitGone(bound time.Duration) bool {
	for end := time.Now().Add(bound); ; time.Sleep(20 * time.Millisecond) {
		if p.gone() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// stop sends SIGKILL while owned and waits for it to settle, retrying an
// unknown state, up to bound.
func (p *testProc) stop(bound time.Duration) bool {
	for end := time.Now().Add(bound); ; time.Sleep(20 * time.Millisecond) {
		if p.gone() {
			return true
		}
		p.signal(syscall.SIGKILL)
		if time.Now().After(end) {
			return p.gone()
		}
	}
}

// Review P1 (own_script_test cleanup): a stale identity gets no signal. A
// live child recorded with another start time is never signalled (the pid
// is another process's: retired), the right identity is, and once the
// process is gone nothing is sent again.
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

// Review P1 (re-read): an unknown state is never settled. On a live,
// stopped child, a failed pidfd open and then a failed stat read each leave
// it owned (no signal, waitGone false, not retired); with the fault lifted
// the cleanup stops it.
func TestTestProcUnknownStaysOwned(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	defer func() { _ = cmd.Process.Kill(); <-done }()
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	p := &testProc{pid: cmd.Process.Pid, start: procStartOf(cmd.Process.Pid)}
	if p.start == "" {
		t.Fatal("no identity")
	}
	open, read := testPidfdOpen, testReadStat
	defer func() { testPidfdOpen, testReadStat = open, read }()
	faults := map[string]func(){
		"pidfd open": func() { testPidfdOpen = func(int) (int, error) { return -1, unix.EPERM } },
		"stat read":  func() { testReadStat = func(int) ([]byte, error) { return nil, unix.EACCES } },
	}
	for name, inject := range faults {
		inject()
		if p.signal(syscall.SIGKILL) || p.settled || p.waitGone(100*time.Millisecond) || p.state(nil) != procUnknown {
			t.Fatalf("%s failing: the live stopped child was retired or signalled", name)
		}
		select {
		case <-done:
			t.Fatalf("%s failing: the child was killed", name)
		default:
		}
		testPidfdOpen, testReadStat = open, read
		if p.state(nil) != procOwned {
			t.Fatalf("%s lifted: the child is not owned: %s", name, p.state(nil))
		}
	}
	if !p.stop(5 * time.Second) {
		t.Fatal("with the faults lifted, the cleanup did not stop the child")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stopped child did not exit")
	}
}
