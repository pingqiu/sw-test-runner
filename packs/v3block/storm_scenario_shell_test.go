//go:build linux

package v3block

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// stormExec is the exec action of phase whose cmd holds marker.
func stormExec(t *testing.T, s *tr.Scenario, phase, marker string) tr.Action {
	t.Helper()
	for _, p := range s.Phases {
		if p.Name != phase {
			continue
		}
		for _, a := range p.Actions {
			if a.Action == "exec" && strings.Contains(a.Params["cmd"], marker) {
				return a
			}
		}
	}
	t.Fatalf("no exec holding %q in phase %s", marker, phase)
	return tr.Action{}
}

// runScript runs an exec action's cmd under bash with env, bounded (90 s).
func runScript(t *testing.T, a tr.Action, env map[string]string) (int, string) {
	t.Helper()
	code, out, timedOut := runScriptWithin(t, 90*time.Second, a.Params["cmd"], env)
	if timedOut {
		t.Fatalf("the script did not end within 90 s: %s", out)
	}
	return code, out
}

// runScriptWithin runs script under bash as its own process group. The
// group's cleanup is registered before anything can fail, so every exit of
// the test (an early assertion included) kills and joins it. Past within, the
// whole group is killed and the wait joined: a descendant still holding the
// output cannot outlive the helper. If the join is not proven within 10 s,
// the test binary stops (t.Fatal would let later tests run beside the group).
func runScriptWithin(t *testing.T, within time.Duration, script string, env map[string]string) (int, string, bool) {
	t.Helper()
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { killGroupJoined(t.Name(), pgid, done) })
	select {
	case err := <-done:
		done <- err // the cleanup's join sees the wait ended
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), buf.String(), false
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, buf.String(), false
	case <-time.After(within):
	}
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	select {
	case err := <-done:
		done <- err
	case <-time.After(10 * time.Second):
		failStop(t.Name(), "the script's wait did not end 10 s after its group was killed")
	}
	return -1, buf.String(), true
}

// killGroupJoined kills the process group pgid and proves it gone and its
// wait ended, or stops the test binary.
func killGroupJoined(name string, pgid int, done chan error) {
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	select {
	case err := <-done:
		done <- err
	case <-time.After(10 * time.Second):
		failStop(name, "the script's wait did not end 10 s after its group was killed")
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if syscall.Kill(-pgid, 0) != nil {
			return
		}
	}
	failStop(name, fmt.Sprintf("process group %d still alive 10 s after SIGKILL", pgid))
}

func failStop(name, why string) {
	fmt.Fprintf(os.Stderr, "FATAL %s: %s: stopping the test binary\n", name, why)
	os.Exit(3)
}

func linuxShell(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
}

func TestStormWorkClaimRejectsASecondClaimant(t *testing.T) {
	linuxShell(t)
	claim := stormExec(t, stormScenario(t), "claim-work", "mkdir")
	dir := t.TempDir()
	const concurrent = `
bash -c "$CLAIM" >"$RESULTS/a" 2>&1 & a=$!
bash -c "$CLAIM" >"$RESULTS/b" 2>&1 & b=$!
wait "$a"; ra=$?
wait "$b"; rb=$?
printf '%s %s\n' "$ra" "$rb"
cat "$RESULTS/a" "$RESULTS/b"
`
	_, out, timedOut := runScriptWithin(t, 5*time.Second, concurrent, map[string]string{
		"CLAIM": claim.Params["cmd"], "WORK": filepath.Join(dir, "nested", "storm"), "RESULTS": dir,
	})
	status, evidence, _ := strings.Cut(out, "\n")
	if timedOut || (status != "0 2" && status != "2 0") ||
		strings.Count(evidence, "claimed\n") != 1 || !strings.Contains(evidence, "cannot claim work directory") {
		t.Fatalf("want exactly one successful claim: %q", out)
	}
}

// The preflight refuses exactly what the driver's own spare predicate would
// (before any master or volume starts).
func TestStormScenarioPreflightMatchesTheDriversSparePredicate(t *testing.T) {
	s := stormScenario(t)
	linuxShell(t)
	pre := stormExec(t, s, "spec", "step_seconds")
	for _, c := range []struct{ storm, every int }{{3600, 60}, {600, 60}, {601, 60}, {600, 0}, {90, 45}} {
		need := stormSparesNeeded(c.storm, time.Duration(c.every)*time.Second)
		for _, spares := range []int{need - 1, need} {
			if spares < 0 {
				continue
			}
			code, out := runScript(t, pre, map[string]string{"WORK": t.TempDir(), "IDLE": "0", "STORM": strconv.Itoa(c.storm), "STEP": strconv.Itoa(c.storm),
				"SPARES": strconv.Itoa(spares), "RESTORE": strconv.Itoa(c.every), "BUDGETS": "{}"})
			if (code == 0) != (spares >= need) {
				t.Fatalf("%d s every %d s with %d spares (driver needs %d): exit %d %s", c.storm, c.every, spares, need, code, out)
			}
		}
	}
}

// ownedChild starts a copy of sleep under dir (its executable is the run's)
// and returns its pid and start time; it is killed at the test's end.
func ownedChild(t *testing.T, dir string) (string, string) {
	t.Helper()
	src, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin", "sleep")
	os.MkdirAll(filepath.Dir(bin), 0o755)
	if err := os.WriteFile(bin, b, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	go func() { _, _ = cmd.Process.Wait() }() // reaped as soon as it is killed: a zombie would still answer its pid
	pid := strconv.Itoa(cmd.Process.Pid)
	st, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(string(st)[strings.LastIndexByte(string(st), ')')+2:])
	return pid, f[19]
}

func gone(pid string) bool {
	for i := 0; i < 40; i++ {
		if _, err := os.Stat("/proc/" + pid); err != nil {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// The teardown script itself, under bash, with a real owned child: an absent
// identity stops nothing and is clean; a partial one is not signalled and
// makes the teardown fail, while the others are still stopped; an unowned
// process of the run's binaries is never signalled and is residue; an
// unreadable mount table is never an absence.
func TestStormTeardownStopsOnlyOwnedIdentitiesAndNeverReadsAFailureAsClean(t *testing.T) {
	linuxShell(t)
	s := stormScenario(t)
	td := stormExec(t, s, "teardown", "first-master")
	um := stormExec(t, s, "teardown", "umount")
	run := func(work string, env map[string]string) (int, string) {
		base := map[string]string{"WORK": work, "M1_PID": "", "M1_START": "", "M0_PID": "", "M0_START": "", "MOUNTINFO": filepath.Join(work, "mountinfo")}
		for k, v := range env {
			base[k] = v
		}
		return runScript(t, td, base)
	}
	t.Run("absent identity, owned child stopped: clean", func(t *testing.T) {
		work := t.TempDir()
		os.WriteFile(filepath.Join(work, "mountinfo"), []byte("36 35 98:0 / /elsewhere rw - ext4 /dev/x rw\n"), 0o644)
		pid, start := ownedChild(t, work)
		code, out := run(work, map[string]string{"M0_PID": pid, "M0_START": start})
		if code != 0 || !gone(pid) {
			t.Fatalf("exit %d, child gone %v: %s", code, gone(pid), out)
		}
	})
	t.Run("partial identity: not clean, the others still stopped", func(t *testing.T) {
		work := t.TempDir()
		os.WriteFile(filepath.Join(work, "mountinfo"), nil, 0o644)
		pid, start := ownedChild(t, work)
		code, out := run(work, map[string]string{"M1_PID": "4242", "M0_PID": pid, "M0_START": start})
		if code == 0 || !strings.Contains(out, "storm-master: pid '4242' start ''") || !gone(pid) {
			t.Fatalf("exit %d, child gone %v: %s", code, gone(pid), out)
		}
	})
	t.Run("an unowned process of the run: residue, not signalled", func(t *testing.T) {
		work := t.TempDir()
		os.WriteFile(filepath.Join(work, "mountinfo"), nil, 0o644)
		pid, _ := ownedChild(t, work)
		code, out := run(work, nil)
		if code == 0 || !strings.Contains(out, "processes of the run remain") || gone(pid) {
			t.Fatalf("exit %d, child gone %v: %s", code, gone(pid), out)
		}
	})
	t.Run("an unreadable mount table: never clean", func(t *testing.T) {
		work := t.TempDir()
		code, out := run(work, map[string]string{"MOUNTINFO": filepath.Join(work, "missing")})
		if code == 0 || !strings.Contains(out, "mount residue unknown") {
			t.Fatalf("exit %d: %s", code, out)
		}
		if code, out := runScript(t, um, map[string]string{"WORK": work, "MOUNTINFO": filepath.Join(work, "missing")}); code == 0 || !strings.Contains(out, "unmounts unknown") {
			t.Fatalf("unmount: exit %d: %s", code, out)
		}
	})
	t.Run("a mount left under the work directory", func(t *testing.T) {
		work := t.TempDir()
		os.WriteFile(filepath.Join(work, "mountinfo"), []byte("36 35 98:0 / "+work+"/mnt/v001 rw - ext4 /dev/x rw\n"), 0o644)
		code, out := run(work, nil)
		if code == 0 || !strings.Contains(out, "mounts remain") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
}

// The helper owns everything its script starts: a leader that exited while a
// descendant still holds the output is cut at the helper's bound, the whole
// group killed and joined; and a descendant that holds nothing is killed and
// joined when the test that ran it ends, assertion failure or not.
func TestStormScriptHelperOwnsItsProcessGroup(t *testing.T) {
	linuxShell(t)
	start := time.Now()
	_, out, timedOut := runScriptWithin(t, 2*time.Second, "sleep 300 & echo $!", nil)
	pid, _ := strconv.Atoi(strings.TrimSpace(out))
	if !timedOut || pid == 0 || time.Since(start) > 15*time.Second {
		t.Fatalf("timed out %v, pid %d, after %v: %q", timedOut, pid, time.Since(start), out)
	}
	if !gone(strconv.Itoa(pid)) {
		t.Fatalf("the output-holding descendant %d survived the helper", pid)
	}
	var child string
	t.Run("an early return", func(t *testing.T) {
		_, out, _ := runScriptWithin(t, 10*time.Second, "sleep 300 >/dev/null 2>&1 & echo $!", nil)
		child = strings.TrimSpace(out)
		// The subtest ends here, as an early assertion would end it.
	})
	if child == "" || !gone(child) {
		t.Fatalf("the background descendant %q survived the test that started it", child)
	}
}

// The residue sweep considers only processes of this run. An unreadable
// executable of an owned process is unknown, while an unrelated process of
// the same uid must not make an otherwise clean teardown fail.
// Known gap: if an owned process's exe, cwd and argv are all unreadable, this
// scan has no ownership evidence and cannot detect it. A run-owned cgroup or
// spawn ledger is needed to close that gap without counting unrelated processes.
func TestStormTeardownSweepNeverReadsAnUnreadProcessAsClean(t *testing.T) {
	linuxShell(t)
	td := stormExec(t, stormScenario(t), "teardown", "first-master")
	work, proc := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(work, "mountinfo"), nil, 0o644)
	mk := func(pid string, f func(d string)) { d := filepath.Join(proc, pid); os.MkdirAll(d, 0o755); f(d) }
	mk("1001", func(d string) {
		os.Symlink("/usr/bin/true", filepath.Join(d, "exe"))
		os.WriteFile(filepath.Join(d, "cmdline"), []byte("true\x00"), 0o644)
	})
	mk("1002", func(d string) { // no exe or cmdline; cwd proves it belongs to the run
		os.MkdirAll(filepath.Join(d, "cmdline"), 0o755)
		os.Symlink(work, filepath.Join(d, "cwd"))
	})
	mk("1003", func(d string) { os.WriteFile(filepath.Join(d, "cmdline"), nil, 0o644) }) // no exe link; read and empty
	mk("1008", func(d string) {                                                          // empty argv is not an exemption when cwd proves ownership
		os.WriteFile(filepath.Join(d, "cmdline"), nil, 0o644)
		os.Symlink(work, filepath.Join(d, "cwd"))
	})
	// Non-dumpable processes of the same uid are common in a logged-in systemd
	// user session. Neither these nor another user's process belongs to the run.
	status := func(uid int) []byte {
		return []byte(fmt.Sprintf("Name:\tx\nUid:\t%d\t%d\t%d\t%d\n", uid, uid, uid, uid))
	}
	mk("1005", func(d string) {
		os.MkdirAll(filepath.Join(d, "cmdline"), 0o755)
		os.WriteFile(filepath.Join(d, "status"), status(os.Getuid()+4242), 0o644)
	})
	mk("1006", func(d string) {
		os.MkdirAll(filepath.Join(d, "cmdline"), 0o755)
		os.WriteFile(filepath.Join(d, "status"), status(os.Getuid()), 0o644)
	})
	mk("1007", func(d string) { // readable argv under WORK also proves ownership
		os.WriteFile(filepath.Join(d, "cmdline"), []byte(filepath.Join(work, "bin", "weed")+"\x00"), 0o644)
	})
	env := map[string]string{"WORK": work, "M1_PID": "", "M1_START": "", "M0_PID": "", "M0_START": "", "MOUNTINFO": filepath.Join(work, "mountinfo"), "PROC_ROOT": proc}
	code, out := runScript(t, td, env)
	if code == 0 || !strings.Contains(out, "residue unknown): 1002 1007 1008") || strings.Contains(out, "1006") || strings.Contains(out, "1003") || strings.Contains(out, "1001") || strings.Contains(out, "1005") {
		t.Fatalf("exit %d: %s", code, out)
	}
	os.RemoveAll(filepath.Join(proc, "1002"))
	os.RemoveAll(filepath.Join(proc, "1007"))
	os.RemoveAll(filepath.Join(proc, "1008"))
	mk("1004", func(d string) { os.Symlink(filepath.Join(work, "bin", "blockvolume"), filepath.Join(d, "exe")) })
	if code, out := runScript(t, td, env); code == 0 || !strings.Contains(out, "processes of the run remain: 1004:") {
		t.Fatalf("a run's executable: exit %d: %s", code, out)
	}
	os.RemoveAll(filepath.Join(proc, "1004"))
	if code, out := runScript(t, td, env); code != 0 {
		t.Fatalf("an exempt and a foreign process only: exit %d: %s", code, out)
	}
	env["PROC_ROOT"] = filepath.Join(work, "missing-proc")
	if code, out := runScript(t, td, env); code == 0 || !strings.Contains(out, "process table could not be read: residue unknown") {
		t.Fatalf("an unreadable process table was called clean: exit %d: %s", code, out)
	}
}

func TestStormTeardownSweepRejectsNonsearchableProcRoot(t *testing.T) {
	linuxShell(t)
	if os.Geteuid() == 0 {
		t.Skip("root can search a 0400 directory")
	}
	td := stormExec(t, stormScenario(t), "teardown", "first-master")
	work, proc := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "mountinfo"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	mk := func(pid string, f func(d string)) { d := filepath.Join(proc, pid); os.MkdirAll(d, 0o755); f(d) }
	mk("1004", func(d string) { os.Symlink(filepath.Join(work, "bin", "blockvolume"), filepath.Join(d, "exe")) })
	env := map[string]string{"WORK": work, "M1_PID": "", "M1_START": "", "M0_PID": "", "M0_START": "", "MOUNTINFO": filepath.Join(work, "mountinfo"), "PROC_ROOT": proc}
	if err := os.Chmod(proc, 0o400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(proc, 0o700)
	if code, out := runScript(t, td, env); code == 0 || !strings.Contains(out, "process table could not be read: residue unknown") {
		t.Fatalf("a non-searchable process table was called clean: exit %d: %s", code, out)
	}
}
