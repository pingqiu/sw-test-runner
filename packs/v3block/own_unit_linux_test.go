//go:build linux

package v3block

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The product unit's restart and stop lines (deploy/systemd/
// sw-blockvolume.service at seaweedfs 8ac17a92), in both sections.
const ownTestUnit = "[Unit]\nStartLimitIntervalSec=600\nStartLimitBurst=10\nDescription=x\n\n[Service]\nType=simple\n" +
	"ExecStart=/usr/local/bin/blockvolume \\\n  --master=${SWB_MASTER_ADDR}\nKillSignal=SIGTERM\nTimeoutStopSec=30s\n" +
	"Restart=on-failure\nRestartPreventExitStatus=78 79\nRestartSec=5s\n"

// fakeSystemd writes stand-ins for systemd-run and systemctl, and returns
// the env that points m0-own.sh at them. systemd-run records its arguments
// and its --description (the unit's Description), and starts the command
// after -- in the background with INVOCATION_ID set; its pid is the unit's
// main pid. With FAKE_SD_RUN_FAIL it refuses, as for a unit name that
// exists. systemctl records each call; show answers the main pid,
// ActiveState, Description and LoadState (loaded while a Description is
// known) from files; stop kills the main pid, or fails with
// FAKE_SD_STOP_FAIL. With FAKE_SD_SHOW_FAIL_AFTER_STOP, show ActiveState
// prints its answer but exits 1 once a stop ran.
func fakeSystemd(t *testing.T) (string, []string) {
	t.Helper()
	d := t.TempDir()
	run := `#!/bin/bash
printf '%s\n' "$@" > "$FAKE_SD/run.args"
[ -n "${FAKE_SD_RUN_FAIL:-}" ] && { echo "Unit already exists" >&2; exit 1; }
for a in "$@"; do case "$a" in --description=*) printf '%s\n' "${a#--description=}" > "$FAKE_SD/desc" ;; esac; done
while [ $# -gt 0 ] && [ "$1" != -- ]; do shift; done; shift
INVOCATION_ID=fakeinv setsid "$@" > /dev/null 2>&1 < /dev/null &
echo $! > "$FAKE_SD/mainpid"
`
	ctl := `#!/bin/bash
echo "$*" >> "$FAKE_SD/calls"
case "$1 $3" in
  'show MainPID'|'show ExecMainPID') cat "$FAKE_SD/mainpid" 2> /dev/null || echo 0 ;;
  'show ActiveState') cat "$FAKE_SD/active" 2> /dev/null || echo inactive
    [ -n "${FAKE_SD_SHOW_FAIL_AFTER_STOP:-}" ] && [ -e "$FAKE_SD/stopped" ] && exit 1 ;;
  'show Description') cat "$FAKE_SD/desc" 2> /dev/null || echo ;;
  'show LoadState') if [ -e "$FAKE_SD/desc" ]; then echo loaded; else echo not-found; fi ;;
esac
if [ "$1" = stop ]; then
  [ -n "${FAKE_SD_STOP_FAIL:-}" ] && exit 1
  p=$(cat "$FAKE_SD/mainpid" 2> /dev/null)
  case "$p" in ''|0|*[!0-9]*) ;; *) kill "$p" && echo "stop killed $p" >> "$FAKE_SD/calls" ;; esac
  : > "$FAKE_SD/stopped"
fi
exit 0
`
	for name, body := range map[string]string{"systemd-run": run, "systemctl": ctl} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return d, []string{"FAKE_SD=" + d, "OWN_SYSTEMD_RUN=" + filepath.Join(d, "systemd-run"), "OWN_SYSTEMCTL=" + filepath.Join(d, "systemctl")}
}

// ownScriptAbs is the script's path as it names itself (readlink -f "$0").
func ownScriptAbs(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(ownScript)
	if err == nil {
		p, err = filepath.EvalSymlinks(p)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func unitRun(t *testing.T) (work, tok, unitFile string) {
	t.Helper()
	work = filepath.Join(t.TempDir(), "work")
	out, code := own(t, nil, "claim", work)
	if code != 0 {
		t.Fatalf("claim: %d %q", code, out)
	}
	if err := os.MkdirAll(filepath.Join(work, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	unitFile = filepath.Join(t.TempDir(), "sw-blockvolume.service")
	if err := os.WriteFile(unitFile, []byte(ownTestUnit), 0o644); err != nil {
		t.Fatal(err)
	}
	return work, strings.TrimSpace(out), unitFile
}

// callerNetnsProperty is the NetworkNamespacePath a unit spawned by this
// test process must get: "" when it runs in the root network namespace
// (/proc/self/ns/net is /proc/1/ns/net), else its named namespace's path
// (the name ip netns identify, which the script reads, finds).
func callerNetnsProperty(t *testing.T) string {
	t.Helper()
	self, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatalf("the caller's network namespace: %v", err)
	}
	root, err := os.Readlink("/proc/1/ns/net")
	if err == nil && root == self {
		return ""
	}
	// The name as ip netns identify finds it: the /var/run/netns entry with
	// the namespace's device and inode. None (unnamed, or /proc/1 not
	// readable and not named): the script passes none.
	var me syscall.Stat_t
	if err := syscall.Stat("/proc/self/ns/net", &me); err != nil {
		t.Fatalf("the caller's network namespace: %v", err)
	}
	entries, err := os.ReadDir("/var/run/netns")
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("/var/run/netns: %v", err)
	}
	for _, e := range entries {
		var st syscall.Stat_t
		if syscall.Stat(filepath.Join("/var/run/netns", e.Name()), &st) == nil && st.Dev == me.Dev && st.Ino == me.Ino {
			return "NetworkNamespacePath=/var/run/netns/" + e.Name()
		}
	}
	return ""
}

// checkUnitNetns: no namespace property when want is "", else exactly one,
// want.
func checkUnitNetns(t *testing.T, args, want string) {
	t.Helper()
	n := strings.Count(args, "NetworkNamespacePath")
	switch {
	case want == "" && n != 0:
		t.Errorf("a root-namespace caller got a namespace:\n%s", args)
	case want != "" && (n != 1 || !strings.Contains(args, "\n"+want+"\n")):
		t.Errorf("a caller in a named namespace: want exactly %q:\n%s", want, args)
	}
}

// The unit joins its caller's network namespace whatever namespace the
// test itself runs in: a caller in the root namespace (ip netns identify
// prints nothing) passes no NetworkNamespacePath, a caller in a named one
// exactly that namespace's path.
func TestOwnSpawnUnitJoinsTheCallersNamespace(t *testing.T) {
	needLinux(t)
	for name, c := range map[string]struct{ ns, want string }{
		"root namespace":  {"", ""},
		"named namespace": {"ns-t", "NetworkNamespacePath=/x/netns/ns-t"},
	} {
		work, tok, unitFile := unitRun(t)
		sd, env := fakeSystemd(t)
		bin := t.TempDir()
		if err := os.WriteFile(filepath.Join(bin, "ip"), []byte("#!/bin/bash\n[ \"$*\" = \"netns identify\" ] || exit 2\necho "+c.ns+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		env = append(env, "PATH="+bin+":"+os.Getenv("PATH"), "OWN_NETNS_DIR=/x/netns")
		out, code := own(t, env, "spawn", work, tok, "blockvolume-a-v001", "--log", filepath.Join(work, "log", "h.log"), "--unit", unitFile, "--", "sleep", "60")
		if code != 0 {
			t.Fatalf("%s: spawn --unit: %d %q", name, code, out)
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(sd, "mainpid")))); err == nil {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		}
		checkUnitNetns(t, readFile(t, filepath.Join(sd, "run.args")), c.want)
	}
}

// spawn --unit: the unit is recorded in WORK/units before systemd-run, runs
// with the unit file's restart and stop properties and appends to the log;
// the start records itself in the ledger (unit-exec, which execs the
// command: the ledger's pid is the unit's main pid) and spawn answers that
// pid. The teardown stops the unit before any process of the ledger.
func TestOwnSpawnUnitRunsTheProductRestartPolicy(t *testing.T) {
	needLinux(t)
	work, tok, unitFile := unitRun(t)
	sd, env := fakeSystemd(t)
	log := filepath.Join(work, "log", "h.log")
	out, code := own(t, env, "spawn", work, tok, "blockvolume-a-v001", "--log", log, "--unit", unitFile, "--", "sleep", "60")
	if code != 0 {
		t.Fatalf("spawn --unit: %d %q", code, out)
	}
	main := strings.TrimSpace(readFile(t, filepath.Join(sd, "mainpid")))
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if lines[len(lines)-1] != main {
		t.Fatalf("spawn answered %q, the unit's main pid is %s", out, main)
	}
	pid, _ := strconv.Atoi(main)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	unit := "swt-" + tok[:12] + "-blockvolume-a-v001.service"
	nl := string(rune(10))
	if got := readFile(t, filepath.Join(work, "units")); got != "intent "+unit+" blockvolume-a-v001"+nl+"started "+unit+" blockvolume-a-v001"+nl {
		t.Errorf("WORK/units %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(work, "owned")), main+" ") {
		t.Errorf("ledger %q: no line of the main pid %s", readFile(t, filepath.Join(work, "owned")), main)
	}
	if _, err := os.Stat(filepath.Join(work, "log", "blockvolume-a-v001."+main+".start")); err != nil {
		t.Errorf("no start record: %v", err)
	}
	args := readFile(t, filepath.Join(sd, "run.args"))
	for _, want := range []string{"--unit=" + unit, "--description=sw-test-runner " + tok + " blockvolume-a-v001", "Restart=on-failure", "RestartSec=5s", "RestartPreventExitStatus=78 79",
		"StartLimitIntervalSec=600", "StartLimitBurst=10", "KillSignal=SIGTERM", "TimeoutStopSec=30s",
		"StandardOutput=append:" + log, "StandardError=append:" + log,
		"ExecStopPost=/bin/bash " + ownScriptAbs(t) + " unit-exit " + work + " " + tok + " blockvolume-a-v001"} {
		if !strings.Contains(args, "\n"+want+"\n") && !strings.HasPrefix(args, want+"\n") {
			t.Errorf("systemd-run without %q:\n%s", want, args)
		}
	}
	// The unit joins the caller's own network namespace: none for a caller
	// in the root namespace, exactly its named namespace otherwise.
	checkUnitNetns(t, args, callerNetnsProperty(t))
	if strings.Contains(args, "ExecStart=") || strings.Contains(args, "MemoryMax") || strings.Contains(args, "User=") {
		t.Errorf("only the restart and stop properties are passed:\n%s", args)
	}
	// Teardown: the unit stopped (the fake's stop kills the main pid) before
	// the ledger's processes are looked at; certified by ActiveState.
	out, code = own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", work, tok, "nqn.x:t-")
	if code != 0 || !strings.Contains(out, "stopped unit "+unit) {
		t.Fatalf("teardown: %d %q", code, out)
	}
	calls := readFile(t, filepath.Join(sd, "calls"))
	if !strings.Contains(calls, "stop "+unit+"\nstop killed "+main+"\nreset-failed "+unit+"\nshow -p ActiveState --value "+unit+"\n") {
		t.Errorf("systemctl calls:\n%s", calls)
	}
}

// Red controls: a unit file without RestartSec starts nothing and records
// no unit; a unit the teardown cannot certify inactive fails it.
func TestOwnSpawnUnitRefusals(t *testing.T) {
	needLinux(t)
	work, tok, unitFile := unitRun(t)
	sd, env := fakeSystemd(t)
	if err := os.WriteFile(unitFile, []byte(strings.ReplaceAll(ownTestUnit, "RestartSec=5s\n", "")), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := own(t, env, "spawn", work, tok, "blockvolume-a-v001", "--unit", unitFile, "--", "sleep", "60")
	if code == 0 || !strings.Contains(out, "sets no Restart or RestartSec") {
		t.Fatalf("spawn with no RestartSec: %d %q", code, out)
	}
	for _, f := range []string{filepath.Join(work, "units"), filepath.Join(sd, "run.args")} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s exists after the refusal", f)
		}
	}
	// A unit of this run (its tag) that stays active after the stop.
	for f, body := range map[string]string{
		filepath.Join(work, "units"): "intent swt-x-blockvolume-a-v001.service blockvolume-a-v001\nstarted swt-x-blockvolume-a-v001.service blockvolume-a-v001\n",
		filepath.Join(sd, "desc"):    "sw-test-runner " + tok + " blockvolume-a-v001\n",
		filepath.Join(sd, "active"):  "active\n",
		filepath.Join(sd, "mainpid"): "0\n",
	} {
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, code = own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", work, tok, "nqn.x:t-")
	if code == 0 || !strings.Contains(out, "unit swt-x-blockvolume-a-v001.service not certified stopped") {
		t.Fatalf("teardown with an active unit: %d %q", code, out)
	}
}

// unit-exit writes the main process's exit as the spawn's waiter does: an
// exit code as is, a signal as 128 + its number. The pid is MAINPID, or,
// when systemd sets none (255 after the main process exited), the unit's
// ExecMainPID; only a pid the ledger names as NAME gets a record. An
// unreadable status, or a pid the ledger does not name, goes to
// NAME.exit.fail; a foreign token writes nothing; it always exits 0.
func TestOwnUnitExitRecordsTheWaitStatus(t *testing.T) {
	needLinux(t)
	work, tok, _ := unitRun(t)
	sd, env := fakeSystemd(t)
	ledger := ""
	for _, p := range []string{"101", "102", "103", "104", "105", "106", "107"} {
		ledger += p + " 1 h\n"
	}
	if err := os.WriteFile(filepath.Join(work, "owned"), []byte(ledger), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "mainpid"), []byte("107\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ mainpid, pid, code, status, want string }{
		{"101", "101", "exited", "75", "75"}, {"102", "102", "killed", "KILL", "137"}, {"103", "103", "killed", "TERM", "143"},
		{"104", "104", "dumped", "SEGV", "139"}, {"", "107", "exited", "75", "75"},
	} {
		e := append([]string{"EXIT_CODE=" + c.code, "EXIT_STATUS=" + c.status}, env...)
		if c.mainpid != "" {
			e = append(e, "MAINPID="+c.mainpid)
		}
		out, rc := own(t, e, "unit-exit", work, tok, "h")
		if rc != 0 {
			t.Fatalf("%s: %d %q", c.status, rc, out)
		}
		if f := strings.Fields(readFile(t, filepath.Join(work, "log", "h."+c.pid+".exit"))); len(f) != 2 || f[0] != c.want {
			t.Errorf("%s %s (MAINPID %q): exit file of %s %v, want %s", c.code, c.status, c.mainpid, c.pid, f, c.want)
		}
	}
	if !strings.Contains(readFile(t, filepath.Join(sd, "calls")), "show -p ExecMainPID --value swt-"+tok[:12]+"-h.service") {
		t.Errorf("no ExecMainPID read of the unit: %q", readFile(t, filepath.Join(sd, "calls")))
	}
	for _, c := range []struct{ mainpid, code, status, why string }{
		{"105", "odd", "x", "pid 105: EXIT_CODE=odd"}, {"999", "exited", "1", "pid 999 not in the ledger as h"},
	} {
		if _, rc := own(t, append([]string{"MAINPID=" + c.mainpid, "EXIT_CODE=" + c.code, "EXIT_STATUS=" + c.status}, env...), "unit-exit", work, tok, "h"); rc != 0 {
			t.Fatalf("unit-exit must exit 0: %d", rc)
		}
		if _, err := os.Stat(filepath.Join(work, "log", "h."+c.mainpid+".exit")); err == nil {
			t.Errorf("%s: an exit record was written", c.why)
		}
		if !strings.Contains(readFile(t, filepath.Join(work, "log", "h.exit.fail")), c.why) {
			t.Errorf("h.exit.fail %q: want %q", readFile(t, filepath.Join(work, "log", "h.exit.fail")), c.why)
		}
	}
	if _, rc := own(t, []string{"MAINPID=106", "EXIT_CODE=exited", "EXIT_STATUS=1"}, "unit-exit", work, strings.Repeat("0", 32), "h"); rc != 0 {
		t.Fatalf("unit-exit, foreign token: %d", rc)
	}
	if _, err := os.Stat(filepath.Join(work, "log", "h.106.exit")); err == nil {
		t.Error("a foreign token wrote an exit record")
	}
}

// C1: the product refuses --volume-lock-dir-test-only under systemd
// (INVOCATION_ID set: cmd/blockvolume/main.go:357-358 at seaweedfs
// 8ac17a92), so spawn --unit refuses a command carrying it, in either form,
// before anything is recorded or started.
func TestOwnSpawnUnitRefusesTheTestOnlyLockDir(t *testing.T) {
	needLinux(t)
	for _, flag := range [][]string{{"--volume-lock-dir-test-only", "/x"}, {"--volume-lock-dir-test-only=/x"}} {
		work, tok, unitFile := unitRun(t)
		sd, env := fakeSystemd(t)
		out, code := own(t, env, append([]string{"spawn", work, tok, "blockvolume-a-v001", "--unit", unitFile, "--", "sleep", "60"}, flag...)...)
		if code == 0 || !strings.Contains(out, "refused under systemd") {
			t.Fatalf("%v: %d %q", flag, code, out)
		}
		for _, f := range []string{filepath.Join(work, "units"), filepath.Join(sd, "run.args")} {
			if _, err := os.Stat(f); err == nil {
				t.Errorf("%v: %s exists after the refusal", flag, f)
			}
		}
	}
}

// C2, the admission barrier: once the teardown has begun, spawn --unit
// starts no unit and unit-exec (a unit's restart) starts nothing, records
// nothing.
func TestOwnUnitAdmissionClosesAtTeardown(t *testing.T) {
	needLinux(t)
	work, tok, unitFile := unitRun(t)
	sd, env := fakeSystemd(t)
	if out, code := own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", work, tok, "nqn.x:t-"); code != 0 {
		t.Fatalf("teardown: %d %q", code, out)
	}
	out, code := own(t, env, "spawn", work, tok, "blockvolume-a-v001", "--unit", unitFile, "--", "sleep", "60")
	if code == 0 || !strings.Contains(out, "teardown has begun") {
		t.Fatalf("spawn after the teardown began: %d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(sd, "run.args")); err == nil {
		t.Error("systemd-run ran after the teardown began")
	}
	before, _ := os.ReadFile(filepath.Join(work, "owned"))
	out, code = own(t, append(env, "INVOCATION_ID=x"), "unit-exec", work, tok, "blockvolume-a-v001", "--", "true")
	if code == 0 || !strings.Contains(out, "teardown has begun") {
		t.Fatalf("unit-exec after the teardown began: %d %q", code, out)
	}
	if after, _ := os.ReadFile(filepath.Join(work, "owned")); string(after) != string(before) {
		t.Errorf("unit-exec recorded a start after the teardown began: %q", after)
	}
}

// C2, positive ownership: a unit name this run asked for but did not
// create (systemd-run refused: the name is another's) is never stopped;
// the teardown stops only a unit whose Description is this run's tag.
func TestOwnTeardownStopsOnlyItsOwnUnits(t *testing.T) {
	needLinux(t)
	work, tok, unitFile := unitRun(t)
	sd, env := fakeSystemd(t)
	if err := os.WriteFile(filepath.Join(sd, "desc"), []byte("someone else's unit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := own(t, append(env, "FAKE_SD_RUN_FAIL=1"), "spawn", work, tok, "blockvolume-a-v001", "--unit", unitFile, "--", "sleep", "60")
	if code == 0 {
		t.Fatalf("spawn over an existing unit: %d %q", code, out)
	}
	out, code = own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", work, tok, "nqn.x:t-")
	calls, _ := os.ReadFile(filepath.Join(sd, "calls"))
	if strings.Contains(string(calls), "stop swt-") {
		t.Errorf("the teardown stopped a unit this run did not create:\n%s", calls)
	}
	if code != 0 {
		t.Errorf("teardown: %d %q (a refused start owns nothing)", code, out)
	}
}

// C2: a stop that fails is not a clean unit.
func TestOwnTeardownStopFailureIsNotCertified(t *testing.T) {
	needLinux(t)
	work, tok, unitFile := unitRun(t)
	sd, env := fakeSystemd(t)
	out, code := own(t, env, "spawn", work, tok, "blockvolume-a-v001", "--unit", unitFile, "--", "sleep", "60")
	if code != 0 {
		t.Fatalf("spawn: %d %q", code, out)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(sd, "mainpid"))))
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	out, code = own(t, append(env, "NVME_SYSFS="+t.TempDir(), "FAKE_SD_STOP_FAIL=1"), "teardown", work, tok, "nqn.x:t-")
	if code == 0 || !strings.Contains(out, "not certified") {
		t.Fatalf("teardown with a failing stop: %d %q", code, out)
	}
}

// A unit not certified stopped would start its holder again: the teardown
// never signals that holder and is not certified (exit 1 keeps the claim). Rows:
// the stop fails (the unit and its holder live on), and the stop succeeds
// but the show after it fails (its "inactive" on stdout is not evidence).
func TestOwnTeardownNeverSignalsAnUncertifiedUnitsHolder(t *testing.T) {
	needLinux(t)
	for _, c := range []struct {
		name, knob, want string
		alive            bool
	}{
		{"stop fails", "FAKE_SD_STOP_FAIL=1", "not signalled", true},
		{"show after the stop fails", "FAKE_SD_SHOW_FAIL_AFTER_STOP=1", "cannot be read", false},
	} {
		work, tok, unitFile := unitRun(t)
		sd, env := fakeSystemd(t)
		out, code := own(t, env, "spawn", work, tok, "blockvolume-a-v001", "--unit", unitFile, "--", "sleep", "60")
		if code != 0 {
			t.Fatalf("%s: spawn: %d %q", c.name, code, out)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(sd, "mainpid"))))
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		out, code = own(t, append(env, "NVME_SYSFS="+t.TempDir(), c.knob), "teardown", work, tok, "nqn.x:t-")
		if code == 0 || !strings.Contains(out, c.want) {
			t.Errorf("%s: teardown %d, want not certified (exit 1, which keeps the claim) naming %q:\n%s", c.name, code, c.want, out)
		}
		if alive := syscall.Kill(pid, 0) == nil; c.alive && !alive {
			t.Errorf("%s: the holder (pid %d) of a unit not certified stopped was signalled", c.name, pid)
		}
	}
}

// The teardown certifies its cleanup itself: WORK/teardown.certified holds
// this run's token, written only on exit 0 of the run's own teardown. A
// teardown that is not certified (a failing stop) writes none; one called
// with another token (the run acquired nothing: exit 0, nothing touched)
// writes none either.
func TestOwnTeardownCertifiesWithItsToken(t *testing.T) {
	needLinux(t)
	for _, c := range []struct {
		name, knob string
		wrongTok   bool
	}{
		{"clean", "", false},
		{"stop fails", "FAKE_SD_STOP_FAIL=1", false},
		{"another token", "", true},
	} {
		work, tok, unitFile := unitRun(t)
		sd, env := fakeSystemd(t)
		out, code := own(t, env, "spawn", work, tok, "blockvolume-a-v001", "--unit", unitFile, "--", "sleep", "60")
		if code != 0 {
			t.Fatalf("%s: spawn: %d %q", c.name, code, out)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(sd, "mainpid"))))
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		use := tok
		if c.wrongTok {
			use = "0123456789abcdef0123456789abcdef"
		}
		tenv := append(env, "NVME_SYSFS="+t.TempDir())
		if c.knob != "" {
			tenv = append(tenv, c.knob)
		}
		out, code = own(t, tenv, "teardown", work, use, "nqn.x:t-")
		got, err := os.ReadFile(filepath.Join(work, "teardown.certified"))
		want := c.name == "clean"
		if want && (code != 0 || err != nil || strings.TrimSpace(string(got)) != tok) {
			t.Errorf("%s: teardown %d, certification %q (%v): want this run's token (%s)", c.name, code, got, err, out)
		}
		if !want && err == nil {
			t.Errorf("%s: teardown %d wrote a certification %q (%s)", c.name, code, got, out)
		}
	}
}
