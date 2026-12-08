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

// fakeSystemd writes stand-ins for systemd-run (records its arguments,
// starts the command after -- in the background, its pid as the unit's
// main pid) and systemctl (records each call; show answers the main pid and
// ActiveState from files; stop kills the main pid), and returns the env
// that points m0-own.sh at them.
func fakeSystemd(t *testing.T) (string, []string) {
	t.Helper()
	d := t.TempDir()
	run := "#!/bin/bash\nprintf '%s\\n' \"$@\" > \"$FAKE_SD/run.args\"\nwhile [ $# -gt 0 ] && [ \"$1\" != -- ]; do shift; done; shift\n" +
		"setsid \"$@\" > /dev/null 2>&1 < /dev/null &\necho $! > \"$FAKE_SD/mainpid\"\n"
	ctl := "#!/bin/bash\necho \"$*\" >> \"$FAKE_SD/calls\"\ncase \"$1 $3\" in\n" +
		"  'show MainPID') cat \"$FAKE_SD/mainpid\" 2> /dev/null || echo 0 ;;\n" +
		"  'show ExecMainPID') cat \"$FAKE_SD/mainpid\" 2> /dev/null || echo 0 ;;\n" +
		"  'show ActiveState') cat \"$FAKE_SD/active\" 2> /dev/null || echo inactive ;;\nesac\n" +
		"[ \"$1\" = stop ] && kill \"$(cat \"$FAKE_SD/mainpid\")\" && echo \"stop killed $(cat \"$FAKE_SD/mainpid\")\" >> \"$FAKE_SD/calls\"\nexit 0\n"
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
	if got := readFile(t, filepath.Join(work, "units")); got != unit+" blockvolume-a-v001\n" {
		t.Errorf("WORK/units %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(work, "owned")), main+" ") {
		t.Errorf("ledger %q: no line of the main pid %s", readFile(t, filepath.Join(work, "owned")), main)
	}
	if _, err := os.Stat(filepath.Join(work, "log", "blockvolume-a-v001."+main+".start")); err != nil {
		t.Errorf("no start record: %v", err)
	}
	args := readFile(t, filepath.Join(sd, "run.args"))
	for _, want := range []string{"--unit=" + unit, "Restart=on-failure", "RestartSec=5s", "RestartPreventExitStatus=78 79",
		"StartLimitIntervalSec=600", "StartLimitBurst=10", "KillSignal=SIGTERM", "TimeoutStopSec=30s",
		"StandardOutput=append:" + log, "StandardError=append:" + log,
		"ExecStopPost=/bin/bash " + ownScriptAbs(t) + " unit-exit " + work + " " + tok + " blockvolume-a-v001"} {
		if !strings.Contains(args, "\n"+want+"\n") && !strings.HasPrefix(args, want+"\n") {
			t.Errorf("systemd-run without %q:\n%s", want, args)
		}
	}
	if strings.Contains(args, "NetworkNamespacePath") {
		t.Errorf("a root-namespace caller got a namespace:\n%s", args)
	}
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
	if err := os.WriteFile(filepath.Join(work, "units"), []byte("swt-x-blockvolume-a-v001.service blockvolume-a-v001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sd, "active"), []byte("active\n"), 0o644); err != nil {
		t.Fatal(err)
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
