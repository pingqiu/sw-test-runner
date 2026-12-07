package v3block

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// shellWords splits a shell command the way the scenario's bash reads it for
// this check: a backslash-newline joins lines, quotes group, whitespace splits.
// A literal backslash followed by "n" is NOT a continuation: it reaches the
// program as an argument (the defect this guards against).
func shellWords(cmd string) []string {
	cmd = strings.ReplaceAll(cmd, "\\\n", " ")
	var out []string
	var cur strings.Builder
	in, quote := false, byte(0)
	flush := func() {
		if in {
			out = append(out, cur.String())
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote, in = c, true
		case c == '\\' && i+1 < len(cmd):
			i++
			cur.WriteByte(cmd[i])
			in = true
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	flush()
	return out
}

// blockmasterArgv is the argv after the blockmaster binary in cmd, or nil.
func blockmasterArgv(cmd string) []string {
	w := shellWords(cmd)
	for i, x := range w {
		if strings.HasSuffix(x, "/bin/blockmaster") {
			end := len(w)
			for j := i + 1; j < len(w); j++ {
				if w[j] == "&&" || w[j] == ";" || w[j] == "|" {
					end = j
					break
				}
			}
			return w[i+1 : end]
		}
	}
	return nil
}

// checkBlockmasterArgv refuses the shapes the product refuses or silently
// ignores: a control listener off loopback without the four mutual-TLS flags
// (cmd/blockmaster/main.go: master.ValidateControlListen), and a stray
// positional argument (flag parsing stops there, so every flag after it, such
// as the chunk collection and replication, is never applied).
func checkBlockmasterArgv(argv []string, want ...string) error {
	if argv == nil {
		return fmt.Errorf("no blockmaster command")
	}
	val := map[string]string{}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if !strings.HasPrefix(a, "--") {
			return fmt.Errorf("argument %q at %d is not a flag: flag parsing stops there, the flags after it are not applied", a, i)
		}
		if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "--") {
			val[a] = argv[i+1]
			i++
		} else {
			val[a] = "true"
		}
	}
	listen := val["--listen"]
	host := listen
	if k := strings.LastIndex(listen, ":"); k >= 0 {
		host = listen[:k]
	}
	if host != "127.0.0.1" && host != "localhost" && host != "[::1]" {
		for _, f := range []string{"--tls-cert", "--tls-key", "--tls-client-ca", "--role-file"} {
			if val[f] == "" || val[f] == "true" {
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

func l3MasterCommand(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scenarios", "v3block", "l3-renewal-load.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var sc struct {
		Phases []struct {
			Name    string           `yaml:"name"`
			Actions []map[string]any `yaml:"actions"`
		} `yaml:"phases"`
	}
	if err := yaml.Unmarshal(raw, &sc); err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, p := range sc.Phases {
		for _, a := range p.Actions {
			if c, ok := a["cmd"].(string); ok && strings.Contains(c, "/bin/blockmaster") {
				cmds = append(cmds, c)
			}
		}
	}
	if len(cmds) != 1 {
		t.Fatalf("%d blockmaster commands in the scenario, one expected", len(cmds))
	}
	return cmds[0]
}

// L-3's blockmaster starts as the product accepts it: on the node network
// only under mutual TLS, with the chunk collection and replication reaching
// its argv. The same check refuses the shape the scenario had before (a
// plaintext listener on every address, and a literal backslash-n that left
// the collection and replication flags behind a stray argument).
func TestL3BlockmasterStartsAsTheProductAccepts(t *testing.T) {
	want := []string{"--chunk-collection", "--chunk-replication", "--chunk-path", "--chunk-filer", "--workspace-rpc", "--audit-log"}
	if err := checkBlockmasterArgv(blockmasterArgv(l3MasterCommand(t)), want...); err != nil {
		t.Fatalf("the scenario's blockmaster command: %v", err)
	}
	refusedListener := `bash "$OWN" spawn "$WORK" "$TOK" blockmaster $MP -- "$WORK/bin/blockmaster" --listen 0.0.0.0:$MP \` + "\n" +
		`  --workspace-rpc --chunk-filer 127.0.0.1:$FG --chunk-path "$CP" \` + "\n" + `  --chunk-collection "$CC" --chunk-replication "$CR"`
	if err := checkBlockmasterArgv(blockmasterArgv(refusedListener), want[:2]...); err == nil || !strings.Contains(err.Error(), "off loopback") {
		t.Fatalf("a plaintext listener on 0.0.0.0: %v; want refused (off loopback without TLS)", err)
	}
	strayN := `"$WORK/bin/blockmaster" --listen 127.0.0.1:$MP --chunk-path "$CP" \n            --chunk-collection "$CC" --chunk-replication "$CR"`
	if err := checkBlockmasterArgv(blockmasterArgv(strayN), want[:2]...); err == nil || !strings.Contains(err.Error(), "not a flag") {
		t.Fatalf("a literal backslash-n before the collection flags: %v; want refused (a stray argument stops flag parsing)", err)
	}
}

// l3ActionOrder is the scenario's actions in order, each as its action name
// and (for an exec) its cmd.
func l3ActionOrder(t *testing.T) []struct{ action, cmd string } {
	t.Helper()
	_, acts := l3Scenario(t)
	var out []struct{ action, cmd string }
	for _, a := range acts {
		name, _ := a["action"].(string)
		cmd, _ := a["cmd"].(string)
		out = append(out, struct{ action, cmd string }{name, cmd})
	}
	return out
}

// Listening is not serving: the first create must not race blockmaster's
// startup. Between the blockmaster spawn and the first v3_op_create there is
// a wait that retries until the master answers a call under the runner's
// certificate (v3ctl resolve: exit 0 or 1 answered, 3 a transport failure).
func TestL3WaitsForTheMasterToServeBeforeTheFirstCreate(t *testing.T) {
	order := l3ActionOrder(t)
	spawn, wait, create := -1, -1, -1
	for i, a := range order {
		switch {
		case a.action == "exec" && strings.Contains(a.cmd, "/bin/blockmaster") && spawn < 0:
			spawn = i
		case a.action == "exec" && strings.Contains(a.cmd, `/bin/v3ctl" resolve`) && strings.Contains(a.cmd, "SW_BLOCK_TLS_CERT") && strings.Contains(a.cmd, "0|1)") && wait < 0:
			wait = i
		case a.action == "v3_op_create" && create < 0:
			create = i
		}
	}
	if spawn < 0 || create < 0 {
		t.Fatalf("no blockmaster spawn (%d) or no create (%d) in the scenario", spawn, create)
	}
	if !(spawn < wait && wait < create) {
		t.Fatalf("blockmaster spawn at %d, serving wait at %d, first create at %d: the first create must wait until the master answers", spawn, wait, create)
	}
}

// serveWaitCmd is the scenario's serving-wait command.
func serveWaitCmd(t *testing.T) string {
	t.Helper()
	for _, a := range l3ActionOrder(t) {
		if a.action == "exec" && strings.Contains(a.cmd, `/bin/v3ctl" resolve`) {
			return a.cmd
		}
	}
	t.Fatal("no serving wait in the scenario")
	return ""
}

// serveWaitBash is the POSIX bash the serving-wait controls run under.
func serveWaitBash(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs a POSIX bash")
	}
	return bash
}

// runServeWait runs the scenario's serving wait under bash in a fresh work
// directory with the fake v3ctl script fake and bound seconds. The child runs
// in its own process group, owned by a watchdog: past watchdog its context
// kills the whole group (bash and whatever it started, a fake v3ctl in
// flight included; with wholeGroup false, bash only: the negative control),
// WaitDelay bounds the wait for the pipes, and Cleanup kills the group again
// before the work directory is removed. killed reports the watchdog firing.
func runServeWait(t *testing.T, bash, fake string, bound int, watchdog time.Duration, wholeGroup bool) (work string, out []byte, err error, took time.Duration, killed bool) {
	t.Helper()
	work = t.TempDir()
	for _, d := range []string{"bin", "log", "tls"} {
		if e := os.MkdirAll(filepath.Join(work, d), 0o755); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(work, "bin", "v3ctl"), []byte("#!/bin/sh\n"+fake+"\n"), 0o755); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), watchdog)
	defer cancel()
	run := exec.CommandContext(ctx, bash, "-c", serveWaitCmd(t))
	ownGroup(run)
	run.Cancel = func() error { return killGroup(run) }
	if !wholeGroup { // the negative control: the watchdog kills bash only
		run.Cancel = func() error { return run.Process.Kill() }
	}
	run.WaitDelay = 2 * time.Second
	run.Env = append(os.Environ(), "WORK="+work, "MP=1", fmt.Sprintf("BOUND=%d", bound))
	t.Cleanup(func() { killGroup(run) }) // registered after TempDir: runs before its removal
	start := time.Now()
	out, err = run.CombinedOutput()
	return work, out, err, time.Since(start), ctx.Err() != nil
}

// The serving wait, run as written with a fake v3ctl and a 3 s bound: a
// prompt answer passes; an answer that arrives after the bound is refused; a
// master that never answers is refused at the bound, within it plus one
// clamped call, never at the exec's outer timeout.
func TestL3ServingWaitHonorsItsBound(t *testing.T) {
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
			_, out, err, took, killed := runServeWait(t, bash, c.fake, 3, 20*time.Second, true)
			if killed {
				t.Fatalf("the wait was killed by its 20 s watchdog after %s: it did not honor its 3 s bound: %s", took, out)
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

// blockingFake records its pid and blocks forever (exec keeps the pid).
const blockingFake = `echo $$ > "$WORK/fake.pid"; exec sleep 1000`

func fakePid(t *testing.T, work string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(work, "fake.pid"))
	if err != nil {
		t.Fatalf("the fake v3ctl never ran: %v", err)
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(raw)), "%d", &pid); err != nil || pid <= 0 {
		t.Fatalf("fake pid %q", raw)
	}
	return pid
}

// The watchdog reaches every process of the wait, not only bash: a fake
// v3ctl that blocks forever is killed with its group when the watchdog fires,
// before the work directory is removed. Dead means its /proc entry is gone or
// a zombie (state Z): an unreaped zombie is dead, though kill(pid, 0) still
// succeeds on it.
func TestL3ServingWaitWatchdogKillsAnInFlightCall(t *testing.T) {
	bash := serveWaitBash(t)
	if !procAvailable() {
		t.Skip("needs /proc process states")
	}
	work, out, _, took, killed := runServeWait(t, bash, blockingFake, 60, 2*time.Second, true)
	if !killed {
		t.Fatalf("a blocking v3ctl under a 60 s bound: the 2 s watchdog did not fire (took %s): %s", took, out)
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

// The negative control: a watchdog that kills bash only leaves the in-flight
// fake v3ctl running, and the witness sees it alive (the Cleanup's group
// kill then ends it). A witness that called every process dead would pass
// the test above vacuously.
func TestL3ServingWaitWitnessSeesASurvivorOfABashOnlyKill(t *testing.T) {
	bash := serveWaitBash(t)
	if !procAvailable() {
		t.Skip("needs /proc process states")
	}
	work, out, _, took, killed := runServeWait(t, bash, blockingFake, 60, 2*time.Second, false)
	if !killed {
		t.Fatalf("the 2 s watchdog did not fire (took %s): %s", took, out)
	}
	if pid := fakePid(t, work); !processAlive(pid) {
		t.Fatalf("after a bash-only kill the fake v3ctl (pid %d) reads as dead: the witness cannot see a survivor", pid)
	}
}

// A stalled read's cause must be in the bundle: before the judge phase
// collects the run's log directory, an exec writes the host's kernel log of
// the run (journalctl -k since the run's start, saved at build) and copies
// the holders' logs (written under the volumes' root) into it.
func TestL3BundleCarriesTheKernelLogAndTheHolderLogs(t *testing.T) {
	_, acts := l3Scenario(t)
	saved, gather, collect := -1, -1, -1
	for i, a := range acts {
		name, _ := a["action"].(string)
		cmd, _ := a["cmd"].(string)
		switch {
		case name == "exec" && a["save_as"] == "run_start_epoch" && saved < 0:
			saved = i
		case name == "exec" && strings.Contains(cmd, `journalctl -k --since "@$SINCE"`) && strings.Contains(cmd, `/vol/*.log`) && strings.Contains(cmd, `log/evidence.txt`) && gather < 0:
			if a["env.SINCE"] != "{{ run_start_epoch }}" {
				t.Fatalf("the kernel log's start is %v, want {{ run_start_epoch }}", a["env.SINCE"])
			}
			gather = i
		case name == "collect_path" && a["path"] == "{{ work }}/log" && collect < 0:
			collect = i
		}
	}
	if !(saved >= 0 && saved < gather && gather < collect) {
		t.Fatalf("run start saved at %d, kernel and holder logs gathered at %d, the log directory collected at %d: want saved < gathered < collected", saved, gather, collect)
	}
}

// gatherCmd is the scenario's judge-phase kernel and holder log gathering.
func gatherCmd(t *testing.T) string {
	t.Helper()
	for _, a := range l3ActionOrder(t) {
		if a.action == "exec" && strings.Contains(a.cmd, `journalctl -k --since "@$SINCE"`) {
			return a.cmd
		}
	}
	t.Fatal("no kernel and holder log gathering in the scenario")
	return ""
}

// fakeRecord is the first line of every fake: its pid and process group,
// appended to WORK/fake.procs (field 5 of /proc/PID/stat is the group; the
// comm field of a fake has no spaces). GNU timeout starts each part in a
// group of its own, which a kill of the bash group does not reach: the
// recorded groups are what the test settles.
const fakeRecord = `echo "$$ $(cut -d' ' -f5 /proc/$$/stat)" >> "$WORK/fake.procs"`

type gatherProc struct{ pid, pgid int }

func fakeProcs(t *testing.T, work string) []gatherProc {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(work, "fake.procs"))
	if err != nil && !os.IsNotExist(err) {
		t.Errorf("fake.procs: %v", err)
	}
	var ps []gatherProc
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var p gatherProc
		if _, e := fmt.Sscanf(line, "%d %d", &p.pid, &p.pgid); e == nil && p.pid > 0 && p.pgid > 0 {
			ps = append(ps, p)
		}
	}
	return ps
}

// settleFakes kills every group a fake recorded and waits, bounded, until
// every recorded fake is dead; it names the survivors.
func settleFakes(t *testing.T, work string) []gatherProc {
	t.Helper()
	ps := fakeProcs(t, work)
	for _, p := range ps {
		killPgid(p.pgid)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var alive []gatherProc
		for _, p := range ps {
			if processAlive(p.pid) {
				alive = append(alive, p)
			}
		}
		if len(alive) == 0 || time.Now().After(deadline) {
			return alive
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// runGather runs the gathering as written under bash, in its own process
// group, with fake journalctl, dmesg and sudo first on PATH (each records
// its pid and group), a per-part budget of stepS seconds, and a watchdog
// that kills the bash group. Before anything is launched, a Cleanup is
// registered (after TempDir's, so it runs before the removal) that kills the
// bash group and settles every recorded fake group, on every path: a
// watchdog expiry or a failed assertion included.
func runGather(t *testing.T, bash, journalctl string, stepS int, watchdog time.Duration) (work string, out []byte, err error, took time.Duration, killed bool) {
	t.Helper()
	if _, e := exec.LookPath("timeout"); e != nil {
		t.Skip("needs coreutils timeout")
	}
	work = t.TempDir()
	var run *exec.Cmd
	t.Cleanup(func() {
		if run != nil {
			killGroup(run)
		}
		if alive := settleFakes(t, work); len(alive) > 0 {
			t.Errorf("fake processes outlived the settlement before teardown: %v", alive)
		}
	})
	for _, d := range []string{"fake", "vol", "log"} {
		if e := os.MkdirAll(filepath.Join(work, d), 0o755); e != nil {
			t.Fatal(e)
		}
	}
	fakes := map[string]string{
		"journalctl": journalctl,
		"dmesg":      `echo "[dmesg] nvme nvme3: fake line"`,
		"sudo":       `exit 1`, // no passwordless sudo: the gathering runs as the user
	}
	for name, body := range fakes {
		if e := os.WriteFile(filepath.Join(work, "fake", name), []byte("#!/bin/sh\n"+fakeRecord+"\n"+body+"\n"), 0o755); e != nil {
			t.Fatal(e)
		}
	}
	for _, f := range []string{"srv1.1.log", "srv2.2.log"} {
		if e := os.WriteFile(filepath.Join(work, "vol", f), []byte("holder line\n"), 0o644); e != nil {
			t.Fatal(e)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), watchdog)
	defer cancel()
	run = exec.CommandContext(ctx, bash, "-c", gatherCmd(t))
	ownGroup(run)
	run.Cancel = func() error { return killGroup(run) }
	run.WaitDelay = 2 * time.Second
	run.Env = append(os.Environ(), "PATH="+filepath.Join(work, "fake")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"WORK="+work, "SINCE=1", fmt.Sprintf("STEP_S=%d", stepS))
	start := time.Now()
	out, err = run.CombinedOutput()
	return work, out, err, time.Since(start), ctx.Err() != nil
}

func readEvidence(t *testing.T, work string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(work, "log", "evidence.txt"))
	if err != nil {
		t.Fatalf("no evidence file: %v", err)
	}
	return string(b)
}

// journalctlPid is the recorded pid of the fake journalctl.
func journalctlPid(t *testing.T, work string) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(work, "journalctl.pid"))
	var pid int
	if err != nil {
		t.Fatalf("the fake journalctl never ran: %v", err)
	}
	if _, e := fmt.Sscanf(strings.TrimSpace(string(raw)), "%d", &pid); e != nil || pid <= 0 {
		t.Fatalf("journalctl pid %q", raw)
	}
	return pid
}

const blockingJournalctl = `echo $$ > "$WORK/journalctl.pid"; exec sleep 1000`

// The gathering is best effort under its own budget: a journalctl that never
// returns is ended at the per-part budget (with the process it started), the
// dmesg fallback and the holder copies still run, log/evidence.txt says the
// kernel log timed out, and the step exits 0 well inside the action's 2m
// timeout. The green twin: a prompt journalctl is ok and no fallback runs.
func TestL3GatheringIsBestEffortUnderItsOwnBudget(t *testing.T) {
	bash := serveWaitBash(t)
	if !procAvailable() {
		t.Skip("needs /proc process states")
	}
	work, out, err, took, _ := runGather(t, bash, blockingJournalctl, 1, 60*time.Second)
	if err != nil || took > 20*time.Second {
		t.Fatalf("a stalled journalctl: exit %v after %s (want 0 within the budget): %s", err, took, out)
	}
	ev := readEvidence(t, work)
	for _, want := range []string{"kernel: timeout", "kernel_dmesg: ok", "holders: ok", "holders: 2 of 2 copied"} {
		if !strings.Contains(ev, want) {
			t.Fatalf("evidence %q lacks %q (%s)", ev, want, out)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(work, "log", "kernel.log")); !strings.Contains(string(b), "[dmesg] nvme nvme3: fake line") {
		t.Fatalf("the dmesg fallback is not in the kernel log: %q", b)
	}
	pid := journalctlPid(t, work)
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("the stalled journalctl (pid %d) outlived its budget", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}

	work, out, err, _, _ = runGather(t, bash, `echo "kernel: fake line"`, 1, 60*time.Second)
	ev = readEvidence(t, work)
	if err != nil || !strings.Contains(ev, "kernel: ok") || strings.Contains(ev, "kernel_dmesg") || !strings.Contains(ev, "holders: 2 of 2 copied") {
		t.Fatalf("a prompt journalctl: exit %v, evidence %q (%s)", err, ev, out)
	}
}

// The watchdog path: with a part budget far past the watchdog, the watchdog
// fires while journalctl blocks inside its timeout group. Killing the bash
// group does not reach that group (the witness: journalctl still alive
// after bash is gone); the test's settlement kills the recorded group and
// sees every fake dead, as the Cleanup does before the work directory is
// removed.
func TestL3GatheringWatchdogPathSettlesTheInnerGroups(t *testing.T) {
	bash := serveWaitBash(t)
	if !procAvailable() {
		t.Skip("needs /proc process states")
	}
	work, out, _, took, killed := runGather(t, bash, blockingJournalctl, 1000, 2*time.Second)
	if !killed {
		t.Fatalf("a 1000 s part under a 2 s watchdog: the watchdog did not fire (took %s): %s", took, out)
	}
	pid := journalctlPid(t, work)
	if !processAlive(pid) {
		t.Fatalf("after the bash-group kill the inner journalctl (pid %d) reads as dead: no escaped group to settle, or a blind witness", pid)
	}
	if alive := settleFakes(t, work); len(alive) > 0 {
		t.Fatalf("the settlement left fakes alive: %v", alive)
	}
	if processAlive(pid) {
		t.Fatalf("the inner journalctl (pid %d) survived the settlement", pid)
	}
}
