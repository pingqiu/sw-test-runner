//go:build linux

package v3block

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Controls of scenarios/v3block/m0-own.sh, the M0 run's ownership: a run that
// did not acquire its work directory changes nothing; teardown deletes only
// its own NQN prefix's controllers (a fake sysfs here); a recorded pid whose
// start time no longer matches is another process and is left alone.
// Real bash, /proc and sleep processes: Linux only (the runner CI).

const ownScript = "../../scenarios/v3block/m0-own.sh"

func needLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("m0-own.sh needs bash and /proc")
	}
}

func own(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{ownScript}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

// fakeController makes a fake sysfs controller with a subsystem NQN and a
// delete_controller file that records the write.
func fakeController(t *testing.T, sys, name, nqn string) string {
	t.Helper()
	d := filepath.Join(sys, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "subsysnqn"), []byte(nqn+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	del := filepath.Join(d, "delete_controller")
	if err := os.WriteFile(del, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return del
}

func deleted(t *testing.T, del string) bool {
	b, _ := os.ReadFile(del)
	return strings.TrimSpace(string(b)) == "1"
}

// sleeper starts a process the test owns and returns its pid.
func sleeper(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	go func() { _, _ = cmd.Process.Wait() }()
	return cmd.Process.Pid
}

func running(pid int) bool { return syscall.Kill(pid, 0) == nil }

func startOf(t *testing.T, pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	return strings.Fields(s[strings.LastIndex(s, ")")+2:])[19]
}

func TestOwnClaimRefusesAnExistingWorkAndItsTeardownTouchesNothing(t *testing.T) {
	needLinux(t)
	dir := t.TempDir()
	work, sys := filepath.Join(dir, "work"), filepath.Join(dir, "sys")
	if err := os.Mkdir(work, 0o755); err != nil { // another run's directory
		t.Fatal(err)
	}
	pid := sleeper(t)
	_ = os.WriteFile(filepath.Join(work, "owned"), []byte(strconv.Itoa(pid)+" "+startOf(t, pid)+" theirs\n"), 0o644)
	del := fakeController(t, sys, "nvme0", "nqn.2026-11.io.seaweedfs:op-run-1-v1")
	out, code := own(t, nil, "claim", work)
	if code == 0 || strings.TrimSpace(out) == "" {
		t.Fatalf("claim of an existing directory: exit %d %q", code, out)
	}
	// The claim failed, so this run has no token: its teardown changes nothing.
	out, code = own(t, []string{"NVME_SYSFS=" + sys}, "teardown", work, "", "nqn.2026-11.io.seaweedfs:op-run-1-")
	if code != 0 || !strings.Contains(out, "nothing touched") {
		t.Fatalf("teardown without a token: exit %d %q", code, out)
	}
	time.Sleep(200 * time.Millisecond)
	if !running(pid) || deleted(t, del) {
		t.Fatal("a run that acquired nothing stopped a process or deleted a controller")
	}
	// A token that is not this directory's is no better.
	out, _ = own(t, []string{"NVME_SYSFS=" + sys}, "teardown", work, strings.Repeat("a", 32), "nqn.2026-11.io.seaweedfs:op-run-1-")
	if !strings.Contains(out, "nothing touched") || !running(pid) || deleted(t, del) {
		t.Fatalf("a foreign token touched something: %q", out)
	}
}

func TestOwnTeardownDeletesOnlyItsOwnPrefixAndStopsOnlyItsOwnProcesses(t *testing.T) {
	needLinux(t)
	dir := t.TempDir()
	work, sys := filepath.Join(dir, "work"), filepath.Join(dir, "sys")
	tok, code := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	if code != 0 || len(tok) != 32 {
		t.Fatalf("claim: %d %q", code, tok)
	}
	ours := fakeController(t, sys, "nvme0", "nqn.2026-11.io.seaweedfs:op-run-1-v1")
	theirs := fakeController(t, sys, "nvme1", "nqn.2026-11.io.seaweedfs:op-run-2-v1") // the same volume name, another run
	mine := sleeper(t)
	if out, code := own(t, nil, "record", work, tok, "mine", strconv.Itoa(mine)); code != 0 {
		t.Fatalf("record: %q", out)
	}
	// A recycled pid: a live process recorded with another start time.
	recycled := sleeper(t)
	f, _ := os.OpenFile(filepath.Join(work, "owned"), os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString(strconv.Itoa(recycled) + " 1 an-earlier-process\n")
	_ = f.Close()
	// The controller of our prefix disappears once deleted, as the kernel
	// does: ONLY after its delete marker was observed. Without a delete it
	// stays, so a teardown that skips the delete cannot pass by the fixture
	// removing the evidence itself.
	sawDelete := make(chan bool, 1)
	go func() {
		for i := 0; i < 100; i++ {
			if deleted(t, ours) {
				_ = os.RemoveAll(filepath.Dir(ours))
				sawDelete <- true
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		sawDelete <- false
	}()
	out, code := own(t, []string{"NVME_SYSFS=" + sys}, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-")
	if !<-sawDelete {
		t.Fatalf("teardown never wrote the delete marker of this run's controller: %q", out)
	}
	if code != 0 {
		t.Fatalf("teardown: exit %d %q", code, out)
	}
	if deleted(t, theirs) {
		t.Error("another run's controller (same volume name) was deleted")
	}
	time.Sleep(300 * time.Millisecond)
	if running(mine) {
		t.Error("this run's own process still runs")
	}
	if !running(recycled) || !strings.Contains(out, "recycled: untouched") {
		t.Errorf("a recorded pid with another start time was stopped: %q", out)
	}
}

// An unreadable identity, or an unreadable ownership list, is not cleanup:
// teardown fails instead of reporting the process gone or stopped.
func TestOwnTeardownDoesNotCertifyWhatItCannotRead(t *testing.T) {
	needLinux(t)
	if os.Getuid() == 0 {
		t.Skip("root reads unreadable files")
	}
	dir := t.TempDir()
	work, proc := filepath.Join(dir, "work"), filepath.Join(dir, "proc")
	tok, _ := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	// A recorded process whose stat exists but cannot be read.
	if err := os.MkdirAll(filepath.Join(proc, "999999"), 0o755); err != nil {
		t.Fatal(err)
	}
	stat := filepath.Join(proc, "999999", "stat")
	_ = os.WriteFile(stat, []byte(statLine("999999", "x", "1", "42")), 0o644)
	_ = os.Chmod(stat, 0)
	_ = os.WriteFile(filepath.Join(work, "owned"), []byte("999999 42 unreadable-one\n"), 0o644)
	out, code := own(t, []string{"PROC=" + proc, "NVME_SYSFS=" + filepath.Join(dir, "sys")}, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-")
	if code == 0 || strings.Contains(out, "stopped") || strings.Contains(out, "already gone") {
		t.Fatalf("an unreadable identity was certified: exit %d %q", code, out)
	}
	// An ownership list that cannot be read.
	_ = os.Chmod(filepath.Join(work, "owned"), 0)
	out, code = own(t, []string{"PROC=" + proc, "NVME_SYSFS=" + filepath.Join(dir, "sys")}, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-")
	if code == 0 || !strings.Contains(out, "not certified") {
		t.Fatalf("an unreadable ownership list was certified: exit %d %q", code, out)
	}
}

// A port that already listens (a master of another run, a leftover) refuses
// the spawn: nothing is started, nothing recorded, and the existing process
// receives no signal.
func TestOwnSpawnRefusesAnOccupiedPortAndSignalsNothing(t *testing.T) {
	needLinux(t)
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss not installed")
	}
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tok, _ := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
	l, err := net.Listen("tcp", "127.0.0.1:0") // the existing master
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	marker := filepath.Join(dir, "started")
	out, code := own(t, nil, "spawn", work, tok, "blockmaster", port, "--", "sh", "-c", "touch "+marker+"; sleep 30")
	if code == 0 || !strings.Contains(out, "already listens") {
		t.Fatalf("spawn on an occupied port: exit %d %q", code, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the new process was started although its port was taken")
	}
	if b, _ := os.ReadFile(filepath.Join(work, "owned")); len(strings.TrimSpace(string(b))) != 0 {
		t.Errorf("something was recorded as owned: %q", b)
	}
	if c, err := net.Dial("tcp", l.Addr().String()); err != nil {
		t.Errorf("the existing listener is gone: %v", err)
	} else {
		c.Close()
	}
}

func TestOwnTeardownRefusesAPrefixThatIsNotRunScoped(t *testing.T) {
	needLinux(t)
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tok, _ := own(t, nil, "claim", work)
	if out, code := own(t, []string{"NVME_SYSFS=" + filepath.Join(dir, "sys")}, "teardown", work, strings.TrimSpace(tok), "nqn.2026-11.io.seaweedfs:op"); code == 0 {
		t.Fatalf("a prefix without the run's trailing separator was accepted: %q", out)
	}
}

// spawn keeps the process's exit status: the recorded pid is the process
// itself (the waiter's child), and once it exits WORK/log/NAME.PID.exit holds
// "<wait status> <ns>": 0 for a clean exit, 128+n for a signal. Red
// controls: a SIGTERM'd process that exits 0 on it records 0; a SIGKILL'd
// one records 137, never 0.
func TestOwnSpawnRecordsTheExitStatus(t *testing.T) {
	needLinux(t)
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("ss not installed")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tok, _ := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
	// A listener that exits 0 on SIGTERM, as blockmaster does.
	srv := `import signal, socket, sys
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1", int(sys.argv[1]))); s.listen()
signal.signal(signal.SIGTERM, lambda *a: sys.exit(0))
signal.pause()`
	for name, sig := range map[string]syscall.Signal{"term": syscall.SIGTERM, "kill": syscall.SIGKILL} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		l.Close()
		out, code := own(t, nil, "spawn", work, tok, name, port, "--", "python3", "-c", srv, port)
		if code != 0 {
			t.Fatalf("%s: spawn %d %q", name, code, out)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(out))
		if m, _ := filepath.Glob(filepath.Join(work, "log", name+".*.pid")); len(m) != 1 {
			t.Fatalf("%s: pid files %q, want one for the launch", name, m)
		} else if b, _ := os.ReadFile(m[0]); strings.Fields(string(b))[0] != strconv.Itoa(pid) || len(strings.Fields(string(b))) != 2 {
			t.Fatalf("%s: pid file %q, spawn answered %d", name, b, pid)
		}
		if !ownTestProc(t, pid).signal(sig) {
			t.Fatalf("%s: pid %d not signalled", name, pid)
		}
		want := map[string]string{"term": "0", "kill": "137"}[name]
		var got string
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if b, err := os.ReadFile(filepath.Join(work, "log", name+"."+strconv.Itoa(pid)+".exit")); err == nil {
				got = strings.Fields(string(b))[0]
				break
			}
		}
		if got != want {
			t.Fatalf("%s: exit status %q, want %s", name, got, want)
		}
	}
}

// Review P2-spawn: a name started again (the master upgrade's same-name
// restart) uses its own exchange: with the new launch's pid publication
// deliberately delayed, the spawn answers the NEW pid, never the earlier
// launch's, and the earlier launch's exit status is never the new
// process's (the new one has none while it runs). The waiter records the
// new process in the ledger before it publishes, so the teardown owns it
// whatever the exchange does.
func TestOwnSpawnSameNameUsesItsOwnExchange(t *testing.T) {
	needLinux(t)
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tok, _ := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
	// The first launch of "m": started, then killed, its exit recorded.
	out, code := own(t, nil, "spawn", work, tok, "m", "--", "sleep", "60")
	if code != 0 {
		t.Fatalf("first spawn %d %q", code, out)
	}
	first, _ := strconv.Atoi(strings.TrimSpace(out))
	firstProc := ownTestProc(t, first)
	if !firstProc.signal(syscall.SIGKILL) {
		t.Fatalf("the first launch (pid %d) was not signalled", first)
	}
	firstExit := filepath.Join(work, "log", "m."+strconv.Itoa(first)+".exit")
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(firstExit); err == nil {
			break
		}
	}
	if _, err := os.Stat(firstExit); err != nil {
		t.Fatalf("the first launch's exit status was not recorded: %v", err)
	}
	if !firstProc.waitGone(5 * time.Second) {
		t.Fatal("the first launch is still running")
	}
	// The second launch of "m", its publication delayed 1 s.
	out, code = own(t, []string{"OWN_TEST_PUBLISH_DELAY=1"}, "spawn", work, tok, "m", "--", "sleep", "60")
	if code != 0 {
		t.Fatalf("second spawn %d %q", code, out)
	}
	second, _ := strconv.Atoi(strings.TrimSpace(out))
	ownTestProc(t, second)
	if second == first || second == 0 {
		t.Fatalf("the same-name restart answered pid %d (the first launch was %d)", second, first)
	}
	if _, err := os.Stat(filepath.Join(work, "log", "m."+strconv.Itoa(second)+".exit")); err == nil {
		t.Fatal("the running second launch has an exit status")
	}
	ledger, _ := os.ReadFile(filepath.Join(work, "owned"))
	if n := strings.Count(string(ledger), strconv.Itoa(second)+" "); n != 1 {
		t.Fatalf("the second launch is in the ledger %d times: %q", n, ledger)
	}
}

// Review P1 (re-read, m0-own.sh waiter): a child the spawn cannot own is
// never left running. A failed identity read or a failed ledger append:
// the waiter kills and reaps its own child, the spawn fails, the ledger has
// no line for it and no such process runs. A failed exchange (the pid
// published too late for the parent): the child is in the ledger, so the
// teardown stops it and nothing is left.
func TestOwnSpawnNeverLeavesAnUnownedChild(t *testing.T) {
	needLinux(t)
	running := func(tag string) bool {
		return exec.Command("pgrep", "-f", "^sleep "+tag+"$").Run() == nil
	}
	for _, fail := range []string{"identity", "append"} {
		dir := t.TempDir()
		work := filepath.Join(dir, "work")
		tok, _ := own(t, nil, "claim", work)
		tok = strings.TrimSpace(tok)
		_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
		tag := "61" + strconv.Itoa(os.Getpid()) + map[string]string{"identity": "1", "append": "2"}[fail]
		out, code := own(t, []string{"OWN_TEST_FAIL=" + fail}, "spawn", work, tok, "m", "--", "sleep", tag)
		if code == 0 || !strings.Contains(out, "not started: not owned") {
			t.Fatalf("%s: spawn %d %q", fail, code, out)
		}
		time.Sleep(200 * time.Millisecond)
		if running(tag) {
			t.Fatalf("%s: the unowned child still runs", fail)
		}
		if b, _ := os.ReadFile(filepath.Join(work, "owned")); strings.Contains(string(b), " m\n") {
			t.Fatalf("%s: the ledger names the child: %q", fail, b)
		}
	}
	// A failed exchange: the publication 12 s late, past the parent's 10 s.
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tok, _ := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
	tag := "62" + strconv.Itoa(os.Getpid())
	out, code := own(t, []string{"OWN_TEST_PUBLISH_DELAY=12"}, "spawn", work, tok, "m", "--", "sleep", tag)
	if code == 0 || !strings.Contains(out, "no pid published") {
		t.Fatalf("exchange: spawn %d %q", code, out)
	}
	if !running(tag) {
		t.Fatal("exchange: the child is not running (the control needs it to)")
	}
	// The ledgered process is the child itself: the pid that runs exactly
	// "sleep TAG", with the start time the ledger names. (The waiter shell
	// carries "-- sleep TAG" in its own command line until its publication
	// delay ends; a loose match took it for the child, the run of
	// 2026-11-28.)
	pidOut, _ := exec.Command("pgrep", "-f", "^sleep "+tag+"$").Output()
	pids := strings.Fields(string(pidOut))
	ledger, _ := os.ReadFile(filepath.Join(work, "owned"))
	var line []string
	for _, l := range strings.Split(string(ledger), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[2] == "m" {
			line = f
		}
	}
	if len(pids) != 1 || line == nil || line[0] != pids[0] {
		t.Fatalf("exchange: the child %v is not the ledgered process %v", pids, line)
	}
	if stat, err := os.ReadFile("/proc/" + pids[0] + "/stat"); err != nil || strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))[19] != line[1] {
		t.Fatalf("exchange: the child's start time is not the ledger's %s: %v", line[1], err)
	}
	sys := filepath.Join(dir, "sys")
	_ = os.MkdirAll(sys, 0o755)
	if out, code := own(t, []string{"NVME_SYSFS=" + sys}, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-"); code != 0 {
		t.Fatalf("exchange: teardown %d %q", code, out)
	}
	if running(tag) {
		t.Fatal("exchange: the teardown left the child running")
	}
	if _, err := os.Stat("/proc/" + line[0]); err == nil {
		if stat, err := os.ReadFile("/proc/" + line[0] + "/stat"); err == nil && strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+2:]))[19] == line[1] {
			t.Fatal("exchange: the ledgered child still exists after the teardown")
		}
	}
}

// K1/K3, real processes: the launch v3_op_kill_starting makes (the spawn of
// a shell that stops itself before it execs the command line) is owned and
// stopped before its exec; the catch script lets it go and stops it at the
// first observation at which /proc/PID/exe is the binary, and reports what
// it sees. Here the binary is sleep: the catch reports trigger exe, exe the
// binary, state T with the ledger's start time, the port free, and no store
// file open or changed, which v3_op_kill_starting rules a miss ("it touched
// nothing"): a binary that did nothing of a start is never the cell. A
// SIGKILL then ends it. Red control: the same launch without the stop runs
// the command on its own (never stopped).
func TestKillStartingCatchSeesTheBinaryRealProcesses(t *testing.T) {
	needLinux(t)
	launch := func(stop bool) (string, string, string, string, *testProc) {
		dir := t.TempDir()
		work := filepath.Join(dir, "work")
		tok, _ := own(t, nil, "claim", work)
		tok = strings.TrimSpace(tok)
		_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
		tag := "63" + strconv.Itoa(os.Getpid())
		script := killStartStop
		if !stop {
			script = `exec "$@"`
		}
		out, code := own(t, nil, "spawn", work, tok, "ks", "--", "sh", "-c", script, "ks", "sleep", tag)
		if code != 0 {
			t.Fatalf("spawn %d %q", code, out)
		}
		pid := strings.TrimSpace(out)
		n, err := strconv.Atoi(pid)
		if err != nil {
			t.Fatalf("spawn answered %q", pid)
		}
		proc := ownTestProc(t, n)
		ledger, _ := os.ReadFile(filepath.Join(work, "owned"))
		return pid, tag, string(ledger), work, proc
	}
	stat := func(pid string) (string, string, string) {
		b, err := os.ReadFile("/proc/" + pid + "/stat")
		if err != nil {
			return "", "", ""
		}
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+2:]))
		cmd, _ := os.ReadFile("/proc/" + pid + "/cmdline")
		return f[0], f[19], strings.ReplaceAll(string(cmd), "\x00", " ")
	}
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	resolved, err := filepath.EvalSymlinks(sleepBin)
	if err != nil {
		t.Fatal(err)
	}
	pid, tag, ledger, work, proc := launch(true)
	var state, start, cmdline string
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if state, start, cmdline = stat(pid); state == "T" {
			break
		}
	}
	if state != "T" || !strings.Contains(ledger, pid+" "+start+" ks") || !strings.HasPrefix(cmdline, "sh -c ") {
		t.Fatalf("not stopped before its exec: state %q start %q cmdline %q ledger %q", state, start, cmdline, ledger)
	}
	store := filepath.Join(filepath.Dir(work), "store")
	_ = os.MkdirAll(store, 0o755)
	out, err := exec.Command("bash", "-c", killStartCatchCmd(pid, start, sleepBin, "1", store, filepath.Join(work, "log", "ks.mark"), "exe", "", "", "", 10)).Output()
	if err != nil {
		t.Fatalf("catch: %v %s", err, out)
	}
	f := killStartFacts(string(out))
	if f["trigger"] != "exe" || f["binary"] != resolved || f["exe"] != resolved || f["state"] != "T" || f["start"] != start ||
		f["port_held"] != "false" || f["store_fds"] != "0" || f["store_changed"] != "0" {
		t.Fatalf("the catch saw %v (binary %s, start %s)", f, resolved, start)
	}
	if _, _, c := stat(pid); !strings.HasPrefix(c, "sleep "+tag) {
		t.Fatalf("stopped after its exec, the command line is %q", c)
	}
	// Review P1: a failed listener read is unreadable, never free. The same
	// catch with an ss that fails reports port_held=unreadable (which
	// v3_op_kill_starting never credits).
	stub := t.TempDir()
	if err := os.WriteFile(filepath.Join(stub, "ss"), []byte("#!/bin/sh\necho 'ss: cannot open netlink socket' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	failing := exec.Command("bash", "-c", killStartCatchCmd(pid, start, sleepBin, "1", store, filepath.Join(work, "log", "ks2.mark"), "exe", "", "", "", 10))
	failing.Env = append(os.Environ(), "PATH="+stub+":"+os.Getenv("PATH"))
	out, err = failing.Output()
	if f := killStartFacts(string(out)); err != nil || f["port_held"] != "unreadable" || f["state"] != "T" {
		t.Fatalf("with a failing ss the catch saw %v (%v)", f, err)
	}
	if proc.start != start || !proc.signal(syscall.SIGKILL) {
		t.Fatalf("the stopped process (start %s, owned %s) was not signalled", start, proc.start)
	}
	if !proc.waitGone(5 * time.Second) {
		s, _, _ := stat(pid)
		t.Fatalf("the stopped process survived SIGKILL: state %q", s)
	}
	// Review P1: the catch checks the expected start time before every
	// signal and sends nothing on a changed identity.
	identity := func(name, mode, want string, stubCat bool) (map[string]string, *testProc) {
		p, _, _, w, pr := launch(true)
		var st string
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if st, _, _ = stat(p); st == "T" {
				break
			}
		}
		if st != "T" {
			t.Fatalf("%s: not stopped before its exec: %q", name, st)
		}
		if want == "" {
			want = pr.start
		}
		cmd := exec.Command("bash", "-c", killStartCatchCmd(p, want, sleepBin, "1", store, filepath.Join(w, "log", name+".mark"), mode, "http://127.0.0.1:1/status?volume=v1", "1", "", 1))
		if stubCat {
			// cat answers the TARGET's real stat once (the check before the
			// SIGCONT), then a stat with another start time: the pid recycled
			// mid-catch. Only reads of the target's stat are counted and
			// faked: the catch also reads its own stat (its start time, for
			// the catch ledger), which must stay real.
			realCat, err := exec.LookPath("cat")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			stub := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = /proc/%s/stat ] || exec %s \"$@\"\nc=%s/n; n=0; [ -f \"$c\" ] && read n < \"$c\"; n=$((n+1)); echo $n > \"$c\"\nif [ \"$n\" -le 1 ]; then exec %s \"$@\"; fi\necho '1 (x) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 999999 0 0'\n", p, realCat, dir, realCat)
			if err := os.WriteFile(filepath.Join(dir, "cat"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: catch %v %s", name, err, out)
		}
		return killStartFacts(string(out)), pr
	}
	// At the boundary: a wrong expected start time, so no SIGCONT; the
	// shell stays stopped before its exec.
	f, pr := identity("boundary", "exe", "1", false)
	extra := []*testProc{pr}
	if st, _, c := stat(strconv.Itoa(pr.pid)); !strings.Contains(f["why"], "before the SIGCONT: nothing sent") || st != "T" || !strings.HasPrefix(c, "sh -c ") {
		t.Fatalf("boundary: %v, state %q cmdline %q", f, st, c)
	}
	// Before the stop, and before the timeout signal: the identity changes
	// after the SIGCONT, so no SIGSTOP is sent and the process runs on.
	for _, c := range []struct{ name, mode string }{{"at-stop", "exe"}, {"at-bound", "status"}} {
		f, pr := identity(c.name, c.mode, "", true)
		extra = append(extra, pr)
		time.Sleep(100 * time.Millisecond)
		if st, _, _ := stat(strconv.Itoa(pr.pid)); f["trigger"] != "identity_changed" || st == "T" {
			t.Fatalf("%s: %v, state %q (a SIGSTOP was sent)", c.name, f, st)
		}
	}
	// Review P1: a foreign endpoint answering "starting" on the status
	// port does not qualify: its listener is not the launched pid.
	if py, err := exec.LookPath("python3"); err == nil {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		sp := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		l.Close()
		srv := exec.Command(py, "-c", `import http.server,sys
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        b=b'{"FrontendPrimaryReady":false,"NotReadyReason":"lease_not_held"}'
        self.send_response(200); self.send_header("Content-Length",str(len(b))); self.end_headers(); self.wfile.write(b)
    def log_message(self,*a): pass
http.server.HTTPServer(("127.0.0.1",int(sys.argv[1])),H).serve_forever()`, sp)
		if err := srv.Start(); err != nil {
			t.Fatal(err)
		}
		srvDone := make(chan struct{})
		go func() { _ = srv.Wait(); close(srvDone) }()
		defer func() { _ = srv.Process.Kill(); <-srvDone }()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if c, err := net.Dial("tcp", "127.0.0.1:"+sp); err == nil {
				c.Close()
				break
			}
		}
		p, _, _, w, pr := launch(true)
		extra = append(extra, pr)
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if st, _, _ := stat(p); st == "T" {
				break
			}
		}
		out, err := exec.Command("bash", "-c", killStartCatchCmd(p, pr.start, sleepBin, "1", store, filepath.Join(w, "log", "foreign.mark"), "status", "http://127.0.0.1:"+sp+"/status?volume=v1", sp, "", 5)).Output()
		if f := killStartFacts(string(out)); err != nil || f["trigger"] != "status_foreign" {
			t.Fatalf("a foreign status endpoint: %v (%v)", f, err)
		}
	}
	// These ran "sleep TAG" too: stopped and gone before the red control
	// looks for that command line.
	for _, p := range extra {
		_ = p.signal(syscall.SIGKILL)
		if !p.waitGone(5 * time.Second) {
			t.Fatalf("pid %d survived SIGKILL", p.pid)
		}
	}
	// Red control: without the stop, the command runs on its own.
	pid, tag, _, _, _ = launch(false)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if exec.Command("pgrep", "-f", "^sleep "+tag+"$").Run() == nil {
			break
		}
	}
	if state, _, _ := stat(pid); state == "T" || exec.Command("pgrep", "-f", "^sleep "+tag+"$").Run() != nil {
		t.Fatalf("red control: the launch without the stop did not run its command (state %q)", state)
	}
}

// The stall watch (r2.562), real processes: spawn --stall 2 PORT runs a
// python fake whose log holds the reload line and no "listen=" line past
// the bound: spawn writes NAME.PID.stall (the owned pid and start time, its
// state, wchan, the time since the reload line) and sends SIGQUIT to the
// owned pid, so the fake (faulthandler on SIGQUIT, as a Go process dumps
// its goroutines) writes its stack into its log; it then listens, and spawn
// answers its pid. Red controls: a fake that logs "listen=" at once is never
// a stall; with the identity changed at the stall (OWN_TEST_STALL_IDENTITY)
// nothing is sent: the stall file says so and the log holds no stack.
func TestOwnSpawnStallWatch(t *testing.T) {
	needLinux(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	// mode: "stalls" (the reload line, past the bound, then listens; a
	// nonfatal SIGQUIT handler), "listens" (listen= at once), "dies" (a
	// Go-faithful SIGQUIT: the stack dump, then exit 2).
	run := func(name, mode string, env []string) (string, string, string, int) {
		dir := t.TempDir()
		work := filepath.Join(dir, "work")
		tok, _ := own(t, nil, "claim", work)
		tok = strings.TrimSpace(tok)
		_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
		// The teardown is armed before the spawn: every child the ledger
		// owns is stopped whatever the spawn answers.
		sys := filepath.Join(dir, "sys")
		_ = os.MkdirAll(sys, 0o755)
		t.Cleanup(func() {
			own(t, []string{"NVME_SYSFS=" + sys}, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-")
		})
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		l.Close()
		code := `import faulthandler,os,signal,socket,sys,time,traceback
port,mode=int(sys.argv[1]),sys.argv[2]
if mode=="dies":
    def quit(sig,frame):
        sys.stderr.write("SIGQUIT: quit\n"); traceback.print_stack(frame); sys.stderr.write("most recent call first (dump)\n"); sys.stderr.flush(); os._exit(2)
    signal.signal(signal.SIGQUIT, quit)
else:
    faulthandler.register(signal.SIGQUIT, chain=False)
print("durable authority reload: 1 records", flush=True)
if mode=="listens":
    print("blockmaster: listen=127.0.0.1:%d" % port, flush=True)
else:
    time.sleep(5)
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1); s.bind(("127.0.0.1",port)); s.listen()
time.sleep(60)`
		out, rc := own(t, env, "spawn", work, tok, name, "--stall", "2", port, "--", py, "-c", code, port, mode)
		stall := ""
		if m, _ := filepath.Glob(filepath.Join(work, "log", name+".*.stall")); len(m) == 1 {
			b, _ := os.ReadFile(m[0])
			stall = string(b)
		}
		logb, _ := os.ReadFile(filepath.Join(work, "log", name+".log"))
		return strings.TrimSpace(out), stall, string(logb), rc
	}
	pid, stall, logText, rc := run("stalls", "stalls", nil)
	f := killStartFacts(stall)
	if rc != 0 || f["pid"] != pid || f["start"] == "" || f["state"] == "" || f["wchan"] == "" || f["sigquit"] != "sent" || f["bound_s"] != "2" {
		t.Fatalf("a stall: rc %d out %s stall %q", rc, pid, stall)
	}
	if ms, _ := strconv.Atoi(f["since_reload_ms"]); ms < 2000 {
		t.Errorf("since_reload_ms %s, below the bound", f["since_reload_ms"])
	}
	if !strings.Contains(logText, "most recent call first") {
		t.Errorf("no stack in the fake's log after SIGQUIT: %q", logText)
	}
	if _, stall, _, rc := run("listens", "listens", nil); rc != 0 || stall != "" {
		t.Errorf("red control: a fake that listened at once was a stall: rc %d %q", rc, stall)
	}
	_, stall, logText, _ = run("changed", "stalls", []string{"OWN_TEST_STALL_IDENTITY=1"})
	if f := killStartFacts(stall); !strings.HasPrefix(f["sigquit"], "not sent") || strings.Contains(logText, "most recent call first") {
		t.Errorf("red control: a changed identity at the stall: %q, log %q", stall, logText)
	}
	// Review P2 (6102529045): a Go-faithful SIGQUIT (the stack dump, then
	// exit 2): the stall is recorded with the SIGQUIT sent, the stack is in
	// the log, and spawn fails "exited before it listened": the diagnostic
	// signal ended it (the restart answers unknown, the stall named).
	out, stall, logText, rc := run("dies", "dies", nil)
	if f := killStartFacts(stall); rc == 0 || !strings.Contains(out, "exited before it listened") || f["sigquit"] != "sent" ||
		!strings.Contains(logText, "most recent call first (dump)") {
		t.Errorf("a terminal SIGQUIT: rc %d %q stall %q log %q", rc, out, stall, logText)
	}
	// Review P1 (6102529045): the stall is recorded before the signal. A
	// failed recording sends nothing and ends the spawn ("stall not
	// recorded"); a failed update after the signal leaves sigquit=pending.
	out, stall, logText, rc = run("unrecorded", "stalls", []string{"OWN_TEST_STALL_WRITE_FAIL=1"})
	if rc == 0 || !strings.Contains(out, "stall not recorded") || stall != "" || strings.Contains(logText, "most recent call first") {
		t.Errorf("a stall not recorded: rc %d %q stall %q log %q", rc, out, stall, logText)
	}
	_, stall, logText, _ = run("pending", "stalls", []string{"OWN_TEST_STALL_FINAL_FAIL=1"})
	if f := killStartFacts(stall); f["sigquit"] != "pending" || !strings.Contains(logText, "most recent call first") {
		t.Errorf("a failed update after the signal: %q", stall)
	}
	// Review P1 (6102529045): the launch's identity is the waiter's recorded
	// tuple, not a fresh read: a recorded start time the running pid does
	// not have is refused at once, and nothing is read or signalled.
	out, stall, logText, rc = run("replaced", "stalls", []string{"OWN_TEST_PUBLISH_START=1"})
	if rc == 0 || !strings.Contains(out, "is not running as launched") || stall != "" || strings.Contains(logText, "most recent call first") {
		t.Errorf("a recorded identity the pid does not have: rc %d %q stall %q", rc, out, stall)
	}
}

// The run's catch ledger, real processes: a kill-start catch writes
// "begin", a "stop" right before its SIGSTOP and "end" to WORK/log/
// catch-stops; the stall watch reads it at a stall and records the catches
// alive (catch pid@start -> target) and those that recorded a STOP of the
// stalled pid at its start (catch_stop). Red control: a live catch whose
// ledger names another target records no catch_stop.
func TestCatchLedgerAndTheStallWatch(t *testing.T) {
	needLinux(t)
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	sleepBin, _ := exec.LookPath("sleep")
	// (a) a catch's own lines.
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tok, _ := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
	sys := filepath.Join(dir, "sys")
	_ = os.MkdirAll(sys, 0o755)
	t.Cleanup(func() {
		own(t, []string{"NVME_SYSFS=" + sys}, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-")
	})
	out, rc := own(t, nil, "spawn", work, tok, "ks", "--", "sh", "-c", killStartStop, "ks", "sleep", "64"+strconv.Itoa(os.Getpid()))
	if rc != 0 {
		t.Fatalf("spawn %d %q", rc, out)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(out))
	start := procStartOf(pid)
	launched := ownTestProc(t, pid)
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, _ := testReadStat(pid); len(b) > 0 {
			if st, _, ok := parseStat(b); ok && st == "T" {
				break
			}
		}
	}
	ledger := filepath.Join(work, "log", "catch-stops")
	catchCtx, catchCancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer catchCancel()
	catch := exec.CommandContext(catchCtx, "bash", "-c", killStartCatchCmd(strconv.Itoa(pid), start, sleepBin, "1", filepath.Join(dir, "store"), filepath.Join(work, "log", "ks.mark"), "exe", "", "", ledger, 5))
	catch.WaitDelay = 5 * time.Second
	if b, err := catch.Output(); err != nil {
		t.Fatalf("catch: %v %s", err, b)
	}
	lines, _ := os.ReadFile(ledger)
	target := fmt.Sprintf("target=%d@%s", pid, start)
	var kinds []string
	for _, l := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.HasPrefix(f[1], "catch=") {
			kinds = append(kinds, f[0])
		}
		if (f[0] == "begin" || f[0] == "stop" || f[0] == "stopped") && (len(f) < 3 || f[2] != target) {
			t.Errorf("ledger line %q does not name %s", l, target)
		}
	}
	if strings.Join(kinds, " ") != "begin stop stopped end" {
		t.Fatalf("the catch's ledger: %q", lines)
	}
	launched.stop(5 * time.Second) // stopped by the catch: SIGKILL, not the teardown's SIGTERM
	// (b) the stall watch reads it: a "catch" alive (this test process)
	// that recorded a STOP of the stalled pid at its start, and one alive
	// whose target is another process.
	me := fmt.Sprintf("%d@%s", os.Getpid(), procStartOf(os.Getpid()))
	// receipt: write the "stopped" receipt too (a STOP that went), or only
	// the "stop" intent (a STOP that did not). env: extra environment for the
	// spawn (a stub PATH).
	watch := func(name string, stopsIt, receipt bool, env ...string) map[string]string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		l.Close()
		code := `import faulthandler,signal,socket,sys,time
faulthandler.register(signal.SIGQUIT, chain=False)
print("durable authority reload: 1 records", flush=True)
time.sleep(5)
s=socket.socket(); s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1); s.bind(("127.0.0.1",int(sys.argv[1]))); s.listen()
time.sleep(60)`
		// Bounded and joined on every path, a failed publication included.
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		cmd := exec.CommandContext(ctx, "bash", ownScript, "spawn", work, tok, name, "--stall", "2", port, "--", py, "-c", code, port)
		cmd.WaitDelay = 5 * time.Second
		if len(env) > 0 {
			cmd.Env = append(os.Environ(), env...)
		}
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		waited := false
		defer func() {
			if !waited {
				cancel()
				_ = cmd.Wait()
			}
			cancel()
		}()
		var pub []string
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && len(pub) != 2; time.Sleep(20 * time.Millisecond) {
			if m, _ := filepath.Glob(filepath.Join(work, "log", name+".*.pid")); len(m) == 1 {
				b, _ := os.ReadFile(m[0])
				pub = strings.Fields(string(b))
			}
		}
		if len(pub) != 2 {
			t.Fatalf("%s: no published identity", name)
		}
		tgt := pub[0] + "@" + pub[1]
		if !stopsIt {
			tgt = "1@1"
		}
		lf, err := os.OpenFile(ledger, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(lf, "begin catch=%s target=%s\nstop catch=%s target=%s at=1\n", me, tgt, me, tgt)
		if receipt {
			fmt.Fprintf(lf, "stopped catch=%s target=%s at=2\n", me, tgt)
		}
		lf.Close()
		_ = cmd.Wait()
		waited = true
		b, _ := os.ReadFile(filepath.Join(work, "log", name+"."+pub[0]+".stall"))
		return killStartFacts(string(b))
	}
	if f := watch("stopped", true, true); !strings.Contains(f["catch_stop"], me) || !strings.Contains(f["catches_alive"], me+"->") {
		t.Errorf("a live catch that recorded the STOP: %v", f)
	}
	if f := watch("other", false, true); f["catch_stop"] != "" || !strings.Contains(f["catches_alive"], me+"->1@1") {
		t.Errorf("red control: a live catch of another target: %v", f)
	}
	// Review P2 (6102802374): the intent written before a STOP that did not
	// go (no "stopped" receipt) is no harness stop.
	if f := watch("intent", true, false); f["catch_stop"] != "" || !strings.Contains(f["catches_alive"], me+"->") {
		t.Errorf("red control: a STOP intent without its receipt: %v", f)
	}
	// Review P2 (6103229154): a log directory that cannot be listed (here an
	// ls stub that refuses WORK/log, as root cannot be denied for real) makes
	// the ledger unreadable, which proves nothing, even though the ledger
	// holds a receipt of a STOP of the stalled pid.
	realLs, err := exec.LookPath("ls")
	if err != nil {
		t.Fatal(err)
	}
	stub := t.TempDir()
	lsStub := fmt.Sprintf("#!/bin/sh\nfor a; do [ \"$a\" = %s ] && { echo \"ls: cannot open directory '$a': Permission denied\" >&2; exit 2; }; done\nexec %s \"$@\"\n",
		shellQuote(filepath.Join(work, "log")), realLs)
	if err := os.WriteFile(filepath.Join(stub, "ls"), []byte(lsStub), 0o755); err != nil {
		t.Fatal(err)
	}
	if f := watch("unlistable", true, true, "PATH="+stub+":"+os.Getenv("PATH")); f["catch_stop"] != "unreadable" || f["catches_alive"] != "unreadable" {
		t.Errorf("an unlistable log directory: %v", f)
	}
}

// A child that exits before spawn answers: spawn fails "is not running as
// launched" and prints the gone child's pid as its last line of output, so
// a caller reads its exit status from the waiter's own record
// (WORK/log/NAME.PID.exit), the status the child exited with. The order is
// a handshake, never a timing: the child waits on a gate file; the test sees
// the waiter's ledger record of the child (identity recorded), opens the
// gate, sees the child gone (its recorded identity no longer in /proc), and
// only then releases the held publication (OWN_TEST_PUBLISH_WAIT). A control
// delays the identity read (OWN_TEST_IDENTITY_DELAY): the child still waits,
// so the same owned-but-gone branch is reached.
func TestOwnSpawnNamesTheChildThatExitedAtOnce(t *testing.T) {
	needLinux(t)
	for _, idDelay := range []string{"", "0.5"} {
		t.Run("identity_delay="+idDelay, func(t *testing.T) { spawnGoneChild(t, idDelay) })
	}
}

func spawnGoneChild(t *testing.T, idDelay string) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tok, _ := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
	gate, pubGate := filepath.Join(dir, "gate"), filepath.Join(dir, "pubgate")
	// the child: wait for the gate (bounded: 2000 x 10 ms), then exit 75
	child := fmt.Sprintf(`i=0; while [ ! -e %q ] && [ $i -lt 2000 ]; do sleep 0.01; i=$((i+1)); done; exit 75`, gate)
	cmd := exec.Command("bash", ownScript, "spawn", work, tok, "gone", "--log", filepath.Join(work, "log", "gone.log"), "--", "sh", "-c", child)
	cmd.Env = append(os.Environ(), "OWN_TEST_PUBLISH_WAIT="+pubGate)
	if idDelay != "" {
		cmd.Env = append(cmd.Env, "OWN_TEST_IDENTITY_DELAY="+idDelay)
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = os.WriteFile(gate, nil, 0o644)
			_ = os.WriteFile(pubGate, nil, 0o644)
			_ = cmd.Wait()
		}
	}()
	poll := func(what string, ok func() bool) {
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s: stdout %q stderr %q", what, stdout.String(), stderr.String())
	}
	// 1. the waiter recorded the child's identity in the ledger: "PID START gone"
	var rec []string
	poll("the ledger record of the child", func() bool {
		b, _ := os.ReadFile(filepath.Join(work, "owned"))
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) == 3 && f[2] == "gone" {
				rec = f
				return true
			}
		}
		return false
	})
	// 2. the child exits, and its recorded identity is gone from /proc
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	poll("the child gone", func() bool {
		b, err := os.ReadFile("/proc/" + rec[0] + "/stat")
		if err != nil {
			return true
		}
		s := string(b)
		f := strings.Fields(s[strings.LastIndex(s, ")")+1:])
		return len(f) < 20 || f[19] != rec[1] || f[0] == "Z"
	})
	// 3. only now is the publication released
	if err := os.WriteFile(pubGate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	waited = true
	if err == nil || !strings.Contains(stderr.String(), "is not running as launched") {
		t.Fatalf("spawn of a child that exits at once: %v stdout %q stderr %q", err, stdout.String(), stderr.String())
	}
	lines := strings.Fields(stdout.String())
	if len(lines) == 0 {
		t.Fatalf("no pid printed: stderr %q", stderr.String())
	}
	pid := lines[len(lines)-1]
	if pid != rec[0] || !strings.Contains(stderr.String(), "(pid "+pid+", ") {
		t.Fatalf("printed pid %s (ledger %s), the refusal names another: %q", pid, rec[0], stderr.String())
	}
	var got string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(work, "log", "gone."+pid+".exit")); err == nil {
			got = strings.Fields(string(b))[0]
			break
		}
	}
	if got != "75" {
		t.Fatalf("exit record of pid %s: %q, want 75", pid, got)
	}
}
