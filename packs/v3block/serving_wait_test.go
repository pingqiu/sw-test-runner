package v3block

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// servingWaitScenarios are the scenarios whose master phase starts
// blockmaster with a plaintext loopback listener and then calls it: L-6,
// L-7, L-8 and the soaks.
var servingWaitScenarios = []string{"l6-failover-storm", "l7-capacity-storm", "l8-snapshot-storm", "soak", "soak-24h", "g5-soak"}

// servingWaitCmd is the master phase's serving wait (L-3's, without its
// mutual-TLS line: these scenarios' listener is plaintext on loopback).
// Listening is not serving: blockmaster accepts connections before it
// answers. v3ctl resolve of a volume not created yet answers refused
// (NotFound, exit 1) once it serves; a transport failure is unknown (exit 3)
// and is retried, each call clamped to the time left, an answer after the
// bound refused.
const servingWaitCmd = `set -u
end=$(( $(date +%s) + BOUND ))
while :; do
  left=$(( end - $(date +%s) ))
  [ "$left" -gt 0 ] || { echo "blockmaster did not answer within $BOUND s: $(tail -c 300 "$WORK/log/serve-wait.json" 2>/dev/null)" >&2; exit 1; }
  call=$left; [ "$call" -gt 10 ] && call=10
  "$WORK/bin/v3ctl" resolve --master 127.0.0.1:$MP --volume v001 --timeout "${call}s" > "$WORK/log/serve-wait.json" 2>&1; rc=$?
  [ "$(date +%s)" -lt "$end" ] || { echo "blockmaster answered (exit $rc) after the $BOUND s bound: refused" >&2; exit 1; }
  case $rc in 0|1) echo "blockmaster serves (v3ctl resolve exit $rc)"; exit 0 ;; esac
  left=$(( end - $(date +%s) )); pause=2; [ "$left" -lt "$pause" ] && pause=$left
  [ "$pause" -gt 0 ] && sleep "$pause"
done`

func servingWaitScenario(t *testing.T, name string) *tr.Scenario {
	t.Helper()
	s, err := tr.ParseFile(filepath.Join("..", "..", "scenarios", "v3block", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// masterSpawn is the master phase and the index of its blockmaster spawn.
func masterSpawn(t *testing.T, name string, s *tr.Scenario) (tr.Phase, int) {
	t.Helper()
	for _, ph := range s.Phases {
		if ph.Name != "master" {
			continue
		}
		for i, a := range ph.Actions {
			if strings.Contains(a.Params["cmd"], `"$WORK/bin/blockmaster"`) {
				return ph, i
			}
		}
		t.Fatalf("%s: the master phase starts no blockmaster", name)
	}
	t.Fatalf("%s: no master phase", name)
	return tr.Phase{}, -1
}

// Listening is not serving: in each of these scenarios the action right
// after blockmaster's spawn is the serving wait, before anything calls the
// master (a create, the format level). One command for all of them.
func TestMasterPhasesWaitUntilBlockmasterServes(t *testing.T) {
	for _, name := range servingWaitScenarios {
		s := servingWaitScenario(t, name)
		ph, i := masterSpawn(t, name, s)
		if i+1 >= len(ph.Actions) {
			t.Errorf("%s: nothing after the blockmaster spawn: no serving wait", name)
			continue
		}
		w := ph.Actions[i+1]
		if w.Action != "exec" || strings.TrimSpace(w.Params["cmd"]) != servingWaitCmd {
			t.Errorf("%s: the action after the blockmaster spawn is %s %q, want the serving wait", name, w.Action, firstLine(w.Params["cmd"]))
			continue
		}
		for k, want := range map[string]string{"timeout": "4m", "env.WORK": "{{ work }}", "env.MP": "{{ master_port }}", "env.BOUND": "180"} {
			got := w.Params[k]
			if k == "timeout" {
				got = w.Timeout
			}
			if got != want {
				t.Errorf("%s: serving wait %s = %q, want %q", name, k, got, want)
			}
		}
	}
}

// spawnLine is the blockmaster command of a spawn exec: from the binary to
// the end of its line, continuations joined (a later line, such as L-6's
// relays, is another command).
func spawnLine(cmd string) string {
	i := strings.Index(cmd, `"$WORK/bin/blockmaster"`)
	if i < 0 {
		return ""
	}
	rest := cmd[i:]
	for j := 0; j < len(rest); j++ {
		if rest[j] == '\n' && (j == 0 || rest[j-1] != '\\') {
			return rest[:j]
		}
	}
	return rest
}

// The launched argv: each scenario's blockmaster command parses as the
// product parses it (no stray positional argument that stops flag parsing,
// no plaintext listener off loopback), and carries the flags the run needs.
func TestMasterPhasesLaunchBlockmasterAsTheProductAccepts(t *testing.T) {
	want := []string{"--listen", "--authority-store", "--lifecycle-store", "--cluster-spec", "--workspace-rpc", "--chunk-filer", "--chunk-path"}
	for _, name := range servingWaitScenarios {
		s := servingWaitScenario(t, name)
		ph, i := masterSpawn(t, name, s)
		if err := checkBlockmasterArgv(blockmasterArgv(spawnLine(ph.Actions[i].Params["cmd"])), want...); err != nil {
			t.Errorf("%s: the blockmaster command: %v", name, err)
		}
	}
	// The check refuses a continuation lost to a literal backslash-n.
	stray := `"$WORK/bin/blockmaster" --listen 127.0.0.1:$MP --authority-store a --lifecycle-store l --cluster-spec c \n --workspace-rpc --chunk-filer f --chunk-path p`
	if err := checkBlockmasterArgv(blockmasterArgv(spawnLine(stray)), want...); err == nil || !strings.Contains(err.Error(), "not a flag") {
		t.Errorf("a literal backslash-n in the command: %v; want refused", err)
	}
}

// runServingWait runs servingWaitCmd under bash in a fresh work directory
// with the fake v3ctl script fake and bound seconds. The child runs in its
// own process group, owned by a watchdog: past watchdog its context kills
// the whole group (with wholeGroup false, bash only: the negative control);
// WaitDelay bounds the wait for the pipes, and a Cleanup registered after
// the temp dir kills the group again before the dir is removed.
func runServingWait(t *testing.T, bash, fake string, bound int, watchdog time.Duration, wholeGroup bool) (work string, out []byte, err error, took time.Duration, killed bool) {
	t.Helper()
	work = t.TempDir()
	for _, d := range []string{"bin", "log"} {
		if e := os.MkdirAll(filepath.Join(work, d), 0o755); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(work, "bin", "v3ctl"), []byte("#!/bin/sh\n"+fake+"\n"), 0o755); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), watchdog)
	defer cancel()
	run := exec.CommandContext(ctx, bash, "-c", servingWaitCmd)
	ownGroup(run)
	run.Cancel = func() error { return killGroup(run) }
	if !wholeGroup {
		run.Cancel = func() error { return run.Process.Kill() }
	}
	run.WaitDelay = 2 * time.Second
	run.Env = append(os.Environ(), "WORK="+work, "MP=1", fmt.Sprintf("BOUND=%d", bound))
	t.Cleanup(func() { killGroup(run) })
	start := time.Now()
	out, err = run.CombinedOutput()
	return work, out, err, time.Since(start), ctx.Err() != nil
}

// The wait, run as written with a fake v3ctl and a 3 s bound: a prompt
// answer passes; an answer after the bound is refused; a master that never
// answers is refused at the bound, never at the exec's outer timeout.
func TestServingWaitHonorsItsBound(t *testing.T) {
	bash := serveWaitBash(t)
	for _, c := range []struct {
		name, fake string
		wantOK     bool
		within     time.Duration
	}{
		{"prompt answer", "exit 1", true, 3 * time.Second},
		{"late answer", "sleep 4; exit 1", false, 6 * time.Second},
		{"never answers", "exit 3", false, 6 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, out, err, took, killed := runServingWait(t, bash, c.fake, 3, 20*time.Second, true)
			if killed {
				t.Fatalf("killed by its 20 s watchdog after %s: the 3 s bound was not honored: %s", took, out)
			}
			if (err == nil) != c.wantOK {
				t.Fatalf("exit %v, want ok=%v: %s", err, c.wantOK, out)
			}
			if took > c.within {
				t.Fatalf("took %s, want within %s: %s", took, c.within, out)
			}
			if c.name == "late answer" && !strings.Contains(string(out), "after the 3 s bound") {
				t.Fatalf("a late answer must be refused for arriving after the bound: %s", out)
			}
		})
	}
}

// The watchdog reaches the in-flight call, not only bash.
func TestServingWaitWatchdogKillsAnInFlightCall(t *testing.T) {
	bash := serveWaitBash(t)
	if !procAvailable() {
		t.Skip("needs /proc process states")
	}
	work, out, _, took, killed := runServingWait(t, bash, blockingFake, 60, 2*time.Second, true)
	if !killed {
		t.Fatalf("the 2 s watchdog did not fire (took %s): %s", took, out)
	}
	pid := fakePid(t, work)
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("the in-flight fake v3ctl (pid %d) outlived the watchdog: only bash was killed", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The negative control: a bash-only kill leaves the in-flight call alive and
// the witness sees it (the Cleanup's group kill then ends it).
func TestServingWaitWitnessSeesASurvivorOfABashOnlyKill(t *testing.T) {
	bash := serveWaitBash(t)
	if !procAvailable() {
		t.Skip("needs /proc process states")
	}
	work, out, _, took, killed := runServingWait(t, bash, blockingFake, 60, 2*time.Second, false)
	if !killed {
		t.Fatalf("the 2 s watchdog did not fire (took %s): %s", took, out)
	}
	if pid := fakePid(t, work); !processAlive(pid) {
		t.Fatalf("after a bash-only kill the fake v3ctl (pid %d) reads as dead: the witness cannot see a survivor", pid)
	}
}
