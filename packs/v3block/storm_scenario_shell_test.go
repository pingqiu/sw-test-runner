package v3block

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// stormScenario is storm.yaml as the engine reads it.
func stormScenario(t *testing.T) *tr.Scenario {
	t.Helper()
	s, err := tr.ParseFile("../../scenarios/v3block/storm.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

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

// runScript runs an exec action's cmd under bash with env, bounded.
func runScript(t *testing.T, a tr.Action, env map[string]string) (int, string) {
	t.Helper()
	cmd := exec.Command("bash", "-c", a.Params["cmd"])
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	done := make(chan struct{})
	var out []byte
	var err error
	go func() { out, err = cmd.CombinedOutput(); close(done) }()
	select {
	case <-done:
	case <-time.After(90 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("the script did not end within 90 s")
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, string(out)
}

func linuxShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the scenario's scripts run on the Linux host")
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
}

// The scenario's defaults pass the driver's own spare predicate, and the
// preflight refuses exactly what the driver would (before any master or
// volume starts).
func TestStormScenarioSparesMatchTheDriversPredicate(t *testing.T) {
	s := stormScenario(t)
	storm, _ := strconv.Atoi(s.Env["storm_seconds"])
	every, _ := strconv.Atoi(s.Env["restore_every_seconds"])
	spares, _ := strconv.Atoi(s.Env["spares"])
	if need := stormSparesNeeded(storm, time.Duration(every)*time.Second); spares < need {
		t.Fatalf("default spares %d; the driver needs %d for %d s every %d s", spares, need, storm, every)
	}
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
