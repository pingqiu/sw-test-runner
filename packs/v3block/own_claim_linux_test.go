//go:build linux

package v3block

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Controls of m0-own.sh's concurrency checks (DAG F5): the claim holds the
// run's slots, and the host shared or (an exclusive scenario) exclusively,
// for the run's life; the preflight refuses a run before any daemon starts
// when a listener cannot be bound, a port lies in the kernel's ephemeral
// range, a controller already carries the run's NQN prefix, or its network
// namespace exists; a daemon that cannot bind after a passed preflight is
// the environment's, never the product's. Real bash, flock, python3 and
// sockets: Linux only (the runner CI, WSL).

// claimEnv is a lock directory of this test only.
func claimEnv(t *testing.T) []string {
	return []string{"OWN_LOCK_DIR=" + filepath.Join(t.TempDir(), "locks")}
}

// claimed claims work with slots (exclusive or not) and returns the token,
// releasing the claim (the teardown) when the test ends.
func claimed(t *testing.T, env []string, work, slots, exclusive string) string {
	t.Helper()
	out, code := own(t, env, "claim", work, slots, exclusive)
	if code != 0 {
		t.Fatalf("claim %s %q: exit %d %s", work, slots, code, out)
	}
	lines := strings.Fields(out)
	tok := lines[len(lines)-1]
	t.Cleanup(func() { own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", work, tok, "nqn.x:t-") })
	return tok
}

func TestOwnClaimRefusesAHeldSlotNamingItsHolder(t *testing.T) {
	needLinux(t)
	env, dir := claimEnv(t), t.TempDir()
	w1, w2 := filepath.Join(dir, "run1"), filepath.Join(dir, "run2")
	tok := claimed(t, env, w1, "21 31", "false")
	out, code := own(t, env, "claim", w2, "31 40", "false")
	if code == 0 || !strings.Contains(out, "slot 31 is held by "+w1) {
		t.Fatalf("a held slot: exit %d %q", code, out)
	}
	if _, err := os.Stat(w2); !os.IsNotExist(err) {
		t.Fatal("a refused claim acquired its work directory")
	}
	// Disjoint slots run side by side.
	claimed(t, env, filepath.Join(dir, "run3"), "22 32", "false")
	// The teardown releases the claim: the slot can be claimed again.
	if out, code := own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", w1, tok, "nqn.x:t-"); code != 0 || !strings.Contains(out, "machine totals (information, not judged)") {
		t.Fatalf("teardown: exit %d %q", code, out)
	}
	claimed(t, env, w2, "31 40", "false")
}

func TestOwnExclusiveRunHasTheHostAlone(t *testing.T) {
	needLinux(t)
	env, dir := claimEnv(t), t.TempDir()
	w1, wx := filepath.Join(dir, "run1"), filepath.Join(dir, "exclusive")
	tok := claimed(t, env, w1, "21", "false")
	out, code := own(t, env, "claim", wx, "40", "true")
	if code == 0 || !strings.Contains(out, "an exclusive run needs the host alone") || !strings.Contains(out, w1) {
		t.Fatalf("an exclusive scenario with another claim present: exit %d %q", code, out)
	}
	own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", w1, tok, "nqn.x:t-")
	claimed(t, env, wx, "40", "true")
	out, code = own(t, env, "claim", filepath.Join(dir, "run2"), "50", "false")
	if code == 0 || !strings.Contains(out, "an exclusive run holds the host: "+wx) {
		t.Fatalf("a run while an exclusive one runs: exit %d %q", code, out)
	}
}

// preflightEnv is a fake ephemeral range (so the test's own ports are
// outside it), a fake sysfs and a fake netns directory.
func preflightEnv(t *testing.T, lo, hi int) (env []string, sys, netns string) {
	t.Helper()
	proc, sys, netns := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(proc, "sys/net/ipv4"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "sys/net/ipv4/ip_local_port_range"), []byte(strconv.Itoa(lo)+"\t"+strconv.Itoa(hi)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{"PROC=" + proc, "NVME_SYSFS=" + sys, "OWN_NETNS_DIR=" + netns}, sys, netns
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return p
}

func TestOwnPreflightRefusesWhatAnotherRunOrProcessHolds(t *testing.T) {
	needLinux(t)
	dir := t.TempDir()
	work := filepath.Join(dir, "run")
	tok := claimed(t, nil, work, "", "false")
	const prefix = "nqn.2026-11.io.seaweedfs:op-t1-"
	held, err := net.Listen("tcp", "127.0.0.1:0") // a process outside the runner holds a port
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	hp, fp := held.Addr().(*net.TCPAddr).Port, freePort(t)
	lst := func(p int) string { return "-/127.0.0.1/" + strconv.Itoa(p) }
	pre := func(env []string, ports ...int) (string, int) {
		args := []string{"preflight", work, tok, prefix, "cut-t1", "--"}
		for _, p := range ports {
			args = append(args, lst(p))
		}
		return own(t, env, args...)
	}
	env, sys, netns := preflightEnv(t, 1, 2)
	if out, code := pre(env, fp); code != 0 || !strings.Contains(out, "preflight ok") || !strings.Contains(out, "machine totals (information, not judged)") {
		t.Fatalf("free: exit %d %q", code, out)
	}
	// Red: a port held by an outside process.
	if out, code := pre(env, fp, hp); code != 2 || !strings.Contains(out, "listener -/127.0.0.1/"+strconv.Itoa(hp)+" cannot be bound") {
		t.Fatalf("a held port: exit %d %q", code, out)
	}
	// Red: a port inside the kernel's ephemeral range.
	envIn, _, _ := preflightEnv(t, fp-1, fp+1)
	if out, code := pre(envIn, fp); code != 2 || !strings.Contains(out, "inside the kernel's ip_local_port_range") {
		t.Fatalf("an ephemeral port: exit %d %q", code, out)
	}
	// Red: a controller with this run's prefix (planted); another run's prefix is not this run's.
	fakeController(t, sys, "nvme7", "nqn.2026-11.io.seaweedfs:op-t2-v1")
	if out, code := pre(env, fp); code != 0 {
		t.Fatalf("another run's controller refused this run: exit %d %q", code, out)
	}
	fakeController(t, sys, "nvme8", prefix+"v1")
	out, code := pre(env, fp)
	if code != 2 || !strings.Contains(out, "controller nvme8 already carries this run's NQN prefix") || !strings.Contains(out, "2 NVMe controllers") {
		t.Fatalf("a planted controller: exit %d %q", code, out)
	}
	// Red: the run's network namespace already exists.
	env2, _, netns2 := preflightEnv(t, 1, 2)
	_ = netns
	if err := os.WriteFile(filepath.Join(netns2, "cut-t1"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := pre(env2, fp); code != 2 || !strings.Contains(out, "network namespace cut-t1 already exists") {
		t.Fatalf("an existing namespace: exit %d %q", code, out)
	}
	// A run that did not acquire WORK checks nothing.
	if out, code := own(t, env, "preflight", work, strings.Repeat("a", 32), prefix, "", "--", lst(fp)); code == 0 {
		t.Fatalf("a foreign token: exit %d %q", code, out)
	}
}

// A daemon that cannot bind after a passed preflight lost its port to a
// process outside the run: spawn answers exit 3, unknown_environment, never
// the product's failure.
func TestOwnSpawnNamesABindLostAfterThePreflightAsTheEnvironment(t *testing.T) {
	needLinux(t)
	work := filepath.Join(t.TempDir(), "run")
	tok := claimed(t, nil, work, "", "false")
	if err := os.MkdirAll(filepath.Join(work, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := strconv.Itoa(freePort(t))
	lost := func(port string) []string {
		// Keep the fake daemon alive until spawn owns this exact identity.
		// An immediate exit races the launcher's /proc read and exercises
		// the earlier fail-closed ownership path instead of bind attribution.
		return []string{"bash", "-c", `
work=$1 port=$2
stat=$(cat /proc/$$/stat) || exit 125
start=$(printf '%s\n' "${stat##*) }" | awk '{print $20}')
for i in $(seq 1 200); do
  if awk -v pid="$$" -v start="$start" '$1 == pid && $2 == start {found=1} END {exit !found}' "$work/owned" 2>/dev/null; then
    echo "listen tcp 127.0.0.1:$port: bind: address already in use"
    exit 1
  fi
  sleep 0.01
done
echo 'bind fixture did not observe its ownership record' >&2
exit 125
`, "bind-failure-fixture", work, port}
	}
	// No longer held: the environment.
	out, code := own(t, nil, append([]string{"spawn", work, tok, "daemon", p, "--"}, lost(p)...)...)
	if code != 3 || !strings.Contains(out, "unknown_environment") || !strings.Contains(out, "no longer held: "+p) || !strings.Contains(out, "not a product failure") {
		t.Fatalf("a bind lost, the port no longer held: exit %d %q", code, out)
	}
	// Held by a process outside the run: the environment, the holder named.
	q := strconv.Itoa(freePort(t))
	outside := listenOn(t, q)
	out, code = own(t, nil, append([]string{"spawn", work, tok, "daemon2", p, "--"}, lost(q)...)...)
	if code != 3 || !strings.Contains(out, "held outside the run: "+q+" (pid "+strconv.Itoa(outside)+")") {
		t.Fatalf("a bind lost to a process outside the run: exit %d %q", code, out)
	}
	// Held by the run's own process: a fault of the run, named, never the environment.
	r := strconv.Itoa(freePort(t))
	mine := listenOn(t, r)
	if out, code := own(t, nil, "record", work, tok, "squatter", strconv.Itoa(mine)); code != 0 {
		t.Fatalf("record: exit %d %q", code, out)
	}
	out, code = own(t, nil, append([]string{"spawn", work, tok, "daemon3", p, "--"}, lost(r)...)...)
	if code != 1 || strings.Contains(out, "unknown_environment") || !strings.Contains(out, "held by this run's own squatter (pid "+strconv.Itoa(mine)+")") {
		t.Fatalf("a bind lost to the run's own process: exit %d %q", code, out)
	}
	// Attribution fails closed. An unreadable ledger: exit 1, never the environment.
	out, code = own(t, []string{"OWN_BIND_LEDGER=" + filepath.Join(t.TempDir(), "missing")},
		append([]string{"spawn", work, tok, "daemon5", p, "--"}, lost(q)...)...)
	if code != 1 || strings.Contains(out, "unknown_environment") || !strings.Contains(out, "attribution unavailable") || !strings.Contains(out, "ledger") {
		t.Fatalf("a bind lost, the ledger unreadable: exit %d %q", code, out)
	}
	// An unreadable identity for the ledger pid that matches the listener.
	fake := t.TempDir()
	if err := os.MkdirAll(filepath.Join(fake, strconv.Itoa(mine), "stat"), 0o755); err != nil { // stat a directory
		t.Fatal(err)
	}
	out, code = own(t, []string{"OWN_BIND_PROC=" + fake}, append([]string{"spawn", work, tok, "daemon6", p, "--"}, lost(r)...)...)
	if code != 1 || strings.Contains(out, "unknown_environment") || !strings.Contains(out, "attribution unavailable") ||
		!strings.Contains(out, "identity of pid "+strconv.Itoa(mine)) {
		t.Fatalf("a bind lost, the matching ledger pid's identity unreadable: exit %d %q", code, out)
	}
	// A recycled pid (the listener's pid in the ledger with another start
	// time) stays outside the run, named as recycled.
	f, err := os.OpenFile(filepath.Join(work, "owned"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(strconv.Itoa(outside) + " 1 ghost\n")
	f.Close()
	out, code = own(t, nil, append([]string{"spawn", work, tok, "daemon7", p, "--"}, lost(q)...)...)
	if code != 3 || !strings.Contains(out, "a recycled pid of this run's ghost") {
		t.Fatalf("a bind lost to a recycled pid: exit %d %q", code, out)
	}
	// Any other early exit stays the daemon's failure (exit 1).
	out, code = own(t, nil, "spawn", work, tok, "daemon4", p, "--", "bash", "-c", "echo 'boom'; exit 1")
	if code != 1 || strings.Contains(out, "unknown_environment") {
		t.Fatalf("another early exit: exit %d %q", code, out)
	}
}

// An actual daemon can lose its bind and exit before spawn reads /proc.
// Both sides of that race must be actionable: either attribution names
// the lost port, or ownership fails closed and points at the same log
// containing the address-in-use error. No successful launch is allowed.
func TestOwnSpawnImmediateBindExitNamesTheFailureOrItsLog(t *testing.T) {
	needLinux(t)
	work := filepath.Join(t.TempDir(), "run")
	tok := claimed(t, nil, work, "", "false")
	if err := os.MkdirAll(filepath.Join(work, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(freePort(t))
	message := "listen tcp 127.0.0.1:" + port + ": bind: address already in use"
	out, code := own(t, nil, "spawn", work, tok, "immediate", port, "--",
		"bash", "-c", "echo '"+message+"'; exit 1")
	log := filepath.Join(work, "log", "immediate.log")
	if got := readFile(t, log); !strings.Contains(got, message) {
		t.Fatalf("immediate bind error missing from %s: %q (exit %d, %q)", log, got, code, out)
	}
	attributed := code == 3 && strings.Contains(out, "unknown_environment") &&
		strings.Contains(out, "no longer held: "+port) && strings.Contains(out, "not a product failure")
	refused := code == 1 && strings.Contains(out, "not owned:") &&
		strings.Contains(out, "killed and reaped") && strings.Contains(out, "see "+log) &&
		!strings.Contains(out, "unknown_environment")
	if !attributed && !refused {
		t.Fatalf("immediate bind exit has neither attribution nor a fail-closed log reference: exit %d %q", code, out)
	}
}

// listenOn starts a process that listens on 127.0.0.1:PORT until the test
// ends, and returns its pid once the port listens.
func listenOn(t *testing.T, port string) int {
	t.Helper()
	cmd := exec.Command("python3", "-c", "import socket,time\ns=socket.socket()\ns.bind(('127.0.0.1',"+port+"))\ns.listen()\ntime.sleep(600)")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
			c.Close()
			return cmd.Process.Pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("nothing listens on %s", port)
	return 0
}

// The claim holder already holds the locks when the claim records it: a
// failed identity read, or a failed ledger append, must stop and reap that
// holder and fail the claim (no teardown could release an unrecorded
// holder). Each failure is followed by a fresh claim of the same slots,
// which succeeds only if the locks were released.
func TestOwnClaimAbandonsAHolderItCannotRecord(t *testing.T) {
	needLinux(t)
	env, dir := claimEnv(t), t.TempDir()
	for name, extra := range map[string][]string{
		"identity read fails": {"PROC=" + t.TempDir()},             // no /proc entry for the holder
		"ledger append fails": {"OWN_CLAIM_LEDGER=" + t.TempDir()}, // a directory: the append fails
	} {
		w := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		out, code := own(t, append(append([]string{}, env...), extra...), "claim", w, "21 31", "false")
		if code == 0 || !strings.Contains(out, "this run acquires nothing") {
			t.Fatalf("%s: exit %d %q", name, code, out)
		}
		if _, err := os.Stat(w); !os.IsNotExist(err) {
			t.Fatalf("%s: the failed claim kept its work directory", name)
		}
		// The locks were released: the same slots can be claimed at once.
		claimed(t, env, w+"-again", "21 31", "false")
		own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", w+"-again", strings.Fields(readFile(t, filepath.Join(w+"-again", ".owner")))[0], "nqn.x:t-")
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// holderOf is the claim holder's pid and start time from a run's ledger.
func holderOf(t *testing.T, work string) (string, string) {
	t.Helper()
	for _, l := range strings.Split(readFile(t, filepath.Join(work, "owned")), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[2] == "claim-holder" {
			return f[0], f[1]
		}
	}
	t.Fatalf("no claim holder in %s/owned", work)
	return "", ""
}

// The teardown keeps the claim until every other process and every
// controller of the run is certified gone: a competing exclusive claim in
// that window is refused. A delayed controller removal: refused while the
// teardown waits, granted after it. A failed process cleanup: the claim is
// kept with the recovery command named; granted after a clean teardown.
func TestOwnTeardownKeepsTheClaimUntilEverythingIsGone(t *testing.T) {
	needLinux(t)
	env, dir := claimEnv(t), t.TempDir()
	const prefix = "nqn.2026-11.io.seaweedfs:op-t3-"
	// A delayed controller removal.
	w := filepath.Join(dir, "run")
	tok := claimed(t, env, w, "21", "false")
	sys := t.TempDir()
	fakeController(t, sys, "nvme3", prefix+"v1")
	done := make(chan struct{})
	var tdOut string
	var tdCode int
	go func() {
		tdOut, tdCode = own(t, append(append([]string{}, env...), "NVME_SYSFS="+sys), "teardown", w, tok, prefix)
		close(done)
	}()
	time.Sleep(1500 * time.Millisecond) // the teardown waits for the controller
	if out, code := own(t, env, "claim", filepath.Join(dir, "excl1"), "40", "true"); code == 0 {
		t.Fatalf("an exclusive claim while the teardown waited for a controller: exit %d %q", code, out)
	}
	if err := os.RemoveAll(filepath.Join(sys, "nvme3")); err != nil { // the kernel removes it, late
		t.Fatal(err)
	}
	<-done
	if tdCode != 0 {
		t.Fatalf("teardown after the late removal: exit %d %q", tdCode, tdOut)
	}
	claimed(t, env, filepath.Join(dir, "excl1b"), "40", "true")
	own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", filepath.Join(dir, "excl1b"), strings.TrimSpace(readFile(t, filepath.Join(dir, "excl1b", ".owner"))), "nqn.x:t-")

	// A failed process cleanup: a recorded process whose identity cannot be read.
	w2 := filepath.Join(dir, "run2")
	tok2 := claimed(t, env, w2, "22", "false")
	hp, hst := holderOf(t, w2)
	proc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proc, hp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, hp, "stat"), []byte(readFile(t, "/proc/"+hp+"/stat")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(proc, "999999", "stat"), 0o755); err != nil { // stat a directory: unreadable
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(w2, "owned"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("999999 1 stuck\n")
	f.Close()
	out, code := own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir(), "PROC="+proc), "teardown", w2, tok2, prefix)
	if code == 0 || !strings.Contains(out, "the claim is kept (claim holder pid "+hp+")") || !strings.Contains(out, "m0-own.sh teardown "+w2+" "+tok2+" "+prefix) {
		t.Fatalf("a failed cleanup: exit %d %q", code, out)
	}
	if startOf(t, mustAtoi(t, hp)) != hst {
		t.Fatal("the claim holder was stopped after a failed cleanup")
	}
	if out, code := own(t, env, "claim", filepath.Join(dir, "excl2"), "40", "true"); code == 0 {
		t.Fatalf("an exclusive claim after a failed cleanup: exit %d %q", code, out)
	}
	// The recovery: a teardown that certifies everything releases the claim.
	if out, code := own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", w2, tok2, prefix); code != 0 {
		t.Fatalf("the recovery teardown: exit %d %q", code, out)
	}
	claimed(t, env, filepath.Join(dir, "excl2b"), "40", "true")
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// An exclusive refusal names only the runs whose slot locks are held now:
// a run that ended leaves its who file behind, and it is not named. Every
// refusal says that the teardown of the holder's work dir releases it.
func TestOwnRefusalNamesOnlyHeldClaims(t *testing.T) {
	needLinux(t)
	env, dir := claimEnv(t), t.TempDir()
	ended := filepath.Join(dir, "ended")
	tok := claimed(t, env, ended, "21", "false")
	if out, code := own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", ended, tok, "nqn.x:t-"); code != 0 {
		t.Fatalf("teardown of the ended run: exit %d %q", code, out)
	}
	live := filepath.Join(dir, "live")
	liveTok := claimed(t, env, live, "22", "false")
	out, code := own(t, env, "claim", filepath.Join(dir, "excl"), "40", "true")
	if code == 0 || !strings.Contains(out, live+" (pid") || strings.Contains(out, ended+" (pid") ||
		!strings.Contains(out, "m0-own.sh teardown WORK TOKEN PREFIX of that work dir releases it") {
		t.Fatalf("exclusive refusal: exit %d %q", code, out)
	}
	out, code = own(t, env, "claim", filepath.Join(dir, "same"), "22", "false")
	if code == 0 || !strings.Contains(out, "slot 22 is held by "+live) || !strings.Contains(out, "of that work dir releases it") {
		t.Fatalf("slot refusal: exit %d %q", code, out)
	}
	own(t, append(env, "NVME_SYSFS="+t.TempDir()), "teardown", live, liveTok, "nqn.x:t-")
}
