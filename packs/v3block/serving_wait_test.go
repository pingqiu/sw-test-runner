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

// launchFlags are the flags each scenario's blockmaster must receive: every
// one of them reaches the product only if flag parsing has not stopped
// before it.
func launchFlags(name string) []string {
	want := []string{"--listen", "--authority-store", "--lifecycle-store", "--cluster-spec", "--expected-slots-per-volume", "--workspace-rpc", "--chunk-filer", "--chunk-path"}
	switch name {
	case "l6-failover-storm", "l7-capacity-storm", "l8-snapshot-storm":
		want = append(want, "--chunk-collection", "--chunk-replication")
	case "soak-24h":
		want = append(want, "--workspace-max-clock-skew")
	}
	return want
}

// blockmasterFlagKinds is the kind of each blockmaster flag a scenario may
// pass, as the product declares it (cmd/blockmaster/main.go and the chunk
// store's flags): true for a boolean, which takes no following token, false
// for a flag that takes a value. A flag missing here is refused: add it with
// its declared kind.
var blockmasterFlagKinds = map[string]bool{
	"workspace-rpc": true, "insecure-external-bind": true, "failback-runtime-rpc": true,
	"strict-journal-isolation": true, "frontend-publication-runtime-http": true, "version": true,
	"listen": false, "authority-store": false, "lifecycle-store": false, "cluster-spec": false,
	"tls-cert": false, "tls-key": false, "tls-client-ca": false, "role-file": false, "audit-log": false,
	"expected-slots-per-volume": false, "workspace-max-clock-skew": false, "status-listen": false,
	"log-level": false, "topology": false, "freshness-window": false, "pending-grace": false,
	"chunk-filer": false, "chunk-path": false, "chunk-collection": false, "chunk-replication": false,
}

// parseBlockmasterArgv parses argv as Go's flag package does: "-f" or "--f";
// a boolean takes no following token (only "=value"); any other flag takes
// "=value" or the next token, whatever it is; parsing stops at "--" or at the
// first token that is not a flag, and nothing may follow there.
func parseBlockmasterArgv(argv []string) (map[string]string, error) {
	val := map[string]string{}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" || len(a) < 2 || a[0] != '-' {
			if a == "--" {
				i++
			}
			if i < len(argv) {
				return nil, fmt.Errorf("argument %q at %d is not a flag: flag parsing stops there, the flags after it (%q) are not applied", argv[i], i, argv[i+1:])
			}
			break
		}
		name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		v, inline := "", false
		if k := strings.IndexByte(name, '='); k >= 0 {
			name, v, inline = name[:k], name[k+1:], true
		}
		isBool, known := blockmasterFlagKinds[name]
		switch {
		case !known:
			return nil, fmt.Errorf("flag %q at %d is not in the table of blockmaster's flags", a, i)
		case isBool && !inline:
			v = "true"
		case !isBool && !inline:
			if i+1 >= len(argv) {
				return nil, fmt.Errorf("flag %q at %d needs a value", a, i)
			}
			i++
			v = argv[i]
		}
		val["--"+name] = v
	}
	return val, nil
}

// checkLaunchedArgv judges blockmaster's argv as the product parses it: it
// parses whole (parseBlockmasterArgv), a listener off loopback carries the
// four mutual-TLS flags (the product refuses a plaintext one there), and
// every wanted flag reaches the product.
func checkLaunchedArgv(argv []string, want ...string) error {
	if argv == nil {
		return fmt.Errorf("no blockmaster command")
	}
	val, err := parseBlockmasterArgv(argv)
	if err != nil {
		return err
	}
	listen := val["--listen"]
	host := listen
	if k := strings.LastIndex(listen, ":"); k >= 0 {
		host = listen[:k]
	}
	if host != "127.0.0.1" && host != "localhost" && host != "[::1]" {
		for _, f := range []string{"--tls-cert", "--tls-key", "--tls-client-ca", "--role-file"} {
			if val[f] == "" {
				return fmt.Errorf("--listen %s is off loopback without %s: the product refuses a plaintext control listener there", listen, f)
			}
		}
	}
	for _, f := range want {
		if _, ok := val[f]; !ok {
			return fmt.Errorf("%s does not reach blockmaster's argv", f)
		}
	}
	return nil
}

// The stray-token negatives: a continuation lost to a literal backslash-n
// leaves the positional token n in the argv (bash drops the backslash), and
// Go's flag parsing stops there. Before and after a boolean flag alike.
var strayArgv = map[string]string{
	"before a value flag": `"$WORK/bin/blockmaster" --listen 127.0.0.1:$MP --authority-store a --lifecycle-store l --cluster-spec c \n --expected-slots-per-volume 1 --workspace-rpc --chunk-filer f --chunk-path p --chunk-collection "" --chunk-replication 000`,
	"after the boolean":   `"$WORK/bin/blockmaster" --listen 127.0.0.1:$MP --authority-store a --lifecycle-store l --cluster-spec c --expected-slots-per-volume 1 --workspace-rpc \n --chunk-filer f --chunk-path p --chunk-collection "" --chunk-replication 000`,
}

// The launched argv, read from the scenario text: each scenario's
// blockmaster command parses as the product parses it (no stray positional
// argument that stops flag parsing, no plaintext listener off loopback), and
// carries the flags the run needs.
func TestMasterPhasesLaunchBlockmasterAsTheProductAccepts(t *testing.T) {
	for _, name := range servingWaitScenarios {
		s := servingWaitScenario(t, name)
		ph, i := masterSpawn(t, name, s)
		if err := checkLaunchedArgv(blockmasterArgv(spawnLine(ph.Actions[i].Params["cmd"])), launchFlags(name)...); err != nil {
			t.Errorf("%s: the blockmaster command: %v", name, err)
		}
	}
	for what, cmd := range strayArgv {
		if err := checkLaunchedArgv(blockmasterArgv(spawnLine(cmd)), launchFlags("l8-snapshot-storm")...); err == nil || !strings.Contains(err.Error(), "not a flag") {
			t.Errorf("a literal backslash-n %s: %v; want refused", what, err)
		}
	}
}

// fakeOwn stands in for m0-own.sh: each spawn of blockmaster records the
// argv bash built for it (after "--"), NUL-separated; every other call
// succeeds and does nothing.
const fakeOwn = `[ "$1" = spawn ] || exit 0
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
case "$1" in */bin/blockmaster) printf '%s\0' "$@" > "$WORK/blockmaster.argv" ;; esac
exit 0`

// launchedArgv runs a spawn exec's cmd under bash, with its env (template
// values given a placeholder) and m0-own.sh replaced by fakeOwn, and returns
// the argv bash built for blockmaster (without the binary). The bash runs in
// its own process group, killed whole at its watchdog and in its Cleanup.
func launchedArgv(t *testing.T, bash string, a tr.Action) []string {
	t.Helper()
	work := t.TempDir()
	own := filepath.Join(work, "own.sh")
	if err := os.WriteFile(own, []byte(fakeOwn+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, bash, "-c", a.Params["cmd"])
	ownGroup(run)
	run.Cancel = func() error { return killGroup(run) }
	run.WaitDelay = 2 * time.Second
	env := os.Environ()
	for k, v := range a.Params {
		if !strings.HasPrefix(k, "env.") {
			continue
		}
		if strings.Contains(v, "{{") {
			v = "1"
		}
		env = append(env, strings.TrimPrefix(k, "env.")+"="+v)
	}
	run.Env = append(env, "WORK="+work, "OWN="+own)
	t.Cleanup(func() { killGroup(run) })
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("the spawn exec under bash: %v: %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(work, "blockmaster.argv"))
	if err != nil {
		t.Fatalf("no blockmaster spawn recorded: %v", err)
	}
	argv := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(argv) == 0 || !strings.HasSuffix(argv[0], "/bin/blockmaster") {
		t.Fatalf("the recorded argv does not start with blockmaster: %q", argv)
	}
	return argv[1:]
}

// The launched argv as bash builds it: each scenario's spawn exec, run with
// a recording m0-own.sh, hands blockmaster an argv the product parses whole.
// The negatives run the same way: bash turns a literal backslash-n into the
// token n, after a value flag or after the boolean --workspace-rpc.
func TestMasterPhasesLaunchedArgvAsBashBuildsIt(t *testing.T) {
	bash := serveWaitBash(t)
	for _, name := range servingWaitScenarios {
		s := servingWaitScenario(t, name)
		ph, i := masterSpawn(t, name, s)
		argv := launchedArgv(t, bash, ph.Actions[i])
		if err := checkLaunchedArgv(argv, launchFlags(name)...); err != nil {
			t.Errorf("%s: the launched argv %q: %v", name, argv, err)
		}
	}
	for what, line := range strayArgv {
		a := tr.Action{Params: map[string]string{"cmd": `bash "$OWN" spawn "$WORK" t blockmaster 1 -- ` + line, "env.MP": "1"}}
		argv := launchedArgv(t, bash, a)
		if err := checkLaunchedArgv(argv, launchFlags("l8-snapshot-storm")...); err == nil || !strings.Contains(err.Error(), "not a flag") {
			t.Errorf("a literal backslash-n %s, launched argv %q: %v; want refused", what, argv, err)
		}
	}
}

// serveFixture owns one run of the wait: its work dir and its process
// group. The teardown removes the dir only once the group is proven gone.
type serveFixture struct {
	tb      cleanupTB
	work    string
	members func(pgid int) []int // the group's live processes (procfs)
	settle  time.Duration
}

func newServeFixture(tb cleanupTB, fake string) *serveFixture {
	tb.Helper()
	work, err := os.MkdirTemp("", "serve-wait-")
	if err != nil {
		tb.Errorf("%v", err)
		return nil
	}
	for _, d := range []string{"bin", "log"} {
		if e := os.MkdirAll(filepath.Join(work, d), 0o755); e != nil {
			tb.Errorf("%v", e)
		}
	}
	if e := os.WriteFile(filepath.Join(work, "bin", "v3ctl"), []byte("#!/bin/sh\n"+fake+"\n"), 0o755); e != nil {
		tb.Errorf("%v", e)
	}
	return &serveFixture{tb: tb, work: work, members: liveGroupMembers, settle: 5 * time.Second}
}

// teardown kills the run's process group and waits, bounded by settle,
// until procfs shows none of its processes alive (a zombie is dead); only
// then is the work dir removed. A group that does not settle fails the
// fixture and keeps the dir, logged: nothing is removed under a live process.
func (fx *serveFixture) teardown(run *exec.Cmd) {
	if run.Process == nil {
		os.RemoveAll(fx.work)
		return
	}
	pgid := run.Process.Pid
	killGroup(run)
	deadline := time.Now().Add(fx.settle)
	for {
		live := fx.members(pgid)
		if len(live) == 0 {
			os.RemoveAll(fx.work)
			return
		}
		if time.Now().After(deadline) {
			fx.tb.Errorf("the wait's process group %d did not settle within %s of its kill (alive: %v): left %s in place", pgid, fx.settle, live, fx.work)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// run runs servingWaitCmd under bash in the fixture's work dir with bound
// seconds. The child runs in its own process group, owned by a watchdog:
// past watchdog its context kills the whole group (with wholeGroup false,
// bash only: the negative control); WaitDelay bounds the wait for the pipes;
// the teardown, registered before the start, runs on every exit path.
func (fx *serveFixture) run(bash string, bound int, watchdog time.Duration, wholeGroup bool) (out []byte, err error, took time.Duration, killed bool) {
	ctx, cancel := context.WithTimeout(context.Background(), watchdog)
	defer cancel()
	run := exec.CommandContext(ctx, bash, "-c", servingWaitCmd)
	ownGroup(run)
	run.Cancel = func() error { return killGroup(run) }
	if !wholeGroup {
		run.Cancel = func() error { return run.Process.Kill() }
	}
	run.WaitDelay = 2 * time.Second
	run.Env = append(os.Environ(), "WORK="+fx.work, "MP=1", fmt.Sprintf("BOUND=%d", bound))
	fx.tb.Cleanup(func() { fx.teardown(run) })
	start := time.Now()
	out, err = run.CombinedOutput()
	return out, err, time.Since(start), ctx.Err() != nil
}

func runServingWait(t *testing.T, bash, fake string, bound int, watchdog time.Duration, wholeGroup bool) (work string, out []byte, err error, took time.Duration, killed bool) {
	t.Helper()
	fx := newServeFixture(t, fake)
	if fx == nil {
		t.FailNow()
	}
	out, err, took, killed = fx.run(bash, bound, watchdog, wholeGroup)
	return fx.work, out, err, took, killed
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
// the witness sees it; the teardown then ends it and proves the group
// settled before the dir goes.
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

// The teardown's two branches, driven through a recorder. A bash-only kill
// leaves a live survivor in the group: the teardown kills the group, proves
// on procfs that it settled, and removes the dir. A group that does not
// settle within the bound (members reads a survivor that never ends) fails
// the fixture and leaves the dir in place, logged.
func TestServingWaitTeardownProvesSettlementBeforeTheDirGoes(t *testing.T) {
	bash := serveWaitBash(t)
	if !procAvailable() {
		t.Skip("needs /proc process states")
	}
	t.Run("settles", func(t *testing.T) {
		r := &recorder{}
		fx := newServeFixture(r, blockingFake)
		t.Cleanup(func() { os.RemoveAll(fx.work) })
		_, _, took, killed := fx.run(bash, 60, 2*time.Second, false)
		if !killed {
			t.Fatalf("the 2 s watchdog did not fire (took %s)", took)
		}
		pid := fakePid(t, fx.work)
		if !processAlive(pid) {
			t.Fatalf("no survivor to settle: the fake v3ctl (pid %d) is already dead", pid)
		}
		r.runCleanups()
		if len(r.errs) != 0 {
			t.Fatalf("a group that settles failed the fixture: %v", r.errs)
		}
		if processAlive(pid) {
			t.Fatalf("the teardown returned with the survivor (pid %d) alive", pid)
		}
		if _, err := os.Stat(fx.work); !os.IsNotExist(err) {
			t.Fatalf("the work dir %s was not removed after a proven settlement: %v", fx.work, err)
		}
	})
	t.Run("does not settle", func(t *testing.T) {
		r := &recorder{}
		fx := newServeFixture(r, "exit 1")
		t.Cleanup(func() { os.RemoveAll(fx.work) })
		fx.members = func(int) []int { return []int{1 << 22} }
		fx.settle = 200 * time.Millisecond
		if _, err, _, _ := fx.run(bash, 3, 20*time.Second, true); err != nil {
			t.Fatalf("the wait: %v", err)
		}
		r.runCleanups()
		if len(r.errs) != 1 || !strings.Contains(r.errs[0], "did not settle") {
			t.Fatalf("an unsettled group: errors %q, want one naming it", r.errs)
		}
		if _, err := os.Stat(fx.work); err != nil {
			t.Fatalf("the work dir of an unsettled group was removed: %v", err)
		}
	})
}
