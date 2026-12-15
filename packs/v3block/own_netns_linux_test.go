//go:build linux

package v3block

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// needNetns skips unless this process may build network namespaces (root,
// with ip): the T8 topology's controls run in a booked Linux window.
func needNetns(t *testing.T) {
	t.Helper()
	needLinux(t)
	if os.Geteuid() != 0 {
		t.Skip("network namespaces need root")
	}
	if _, err := exec.LookPath("ip"); err != nil {
		t.Skip("no ip")
	}
}

// freeNet is a 10.88.N.0/24 with no address or route in the root namespace.
func freeNet(t *testing.T) string {
	t.Helper()
	addrs, _ := exec.Command("ip", "-o", "addr", "show").Output()
	routes, _ := exec.Command("ip", "route").Output()
	for n := 250; n > 200; n-- {
		net := fmt.Sprintf("10.88.%d", n)
		if !strings.Contains(string(addrs), " "+net+".") && !strings.Contains(string(routes), net+".") {
			return net
		}
	}
	t.Skip("no free 10.88.N.0/24")
	return ""
}

func nsExists(name string) bool {
	out, _ := exec.Command("ip", "netns", "list").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == name {
			return true
		}
	}
	return false
}

// netns-up builds this run's namespace and veth pair and records them;
// it refuses (exit 2, nothing built) when the namespace, the link or the
// /24 is in use; the teardown removes exactly what was recorded, and not a
// namespace a process still runs in (it fails, keeping the claim).
func TestOwnNetnsUpAndTeardown(t *testing.T) {
	needNetns(t)
	env, dir := claimEnv(t), t.TempDir()
	net := freeNet(t)
	n := os.Getpid() % 100000
	ns, vr, vn := fmt.Sprintf("cut-tst%d", n), fmt.Sprintf("cvt%dr", n), fmt.Sprintf("cvt%dn", n)
	if nsExists(ns) || exec.Command("ip", "link", "show", vr).Run() == nil {
		t.Skipf("%s or %s exists before the test: not this test's", ns, vr)
	}
	w := filepath.Join(dir, "run")
	out, code := own(t, env, "claim", w, "250", "false")
	if code != 0 {
		t.Fatalf("claim: %d %s", code, out)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	teardown := func() (string, int) {
		return own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	}
	// The cleanup removes only what the run acquired (the teardown deletes
	// only recorded objects that keep their identity): after a refusal it
	// removes nothing.
	t.Cleanup(func() { teardown() })
	up := func() (string, int) { return own(t, env, "netns-up", w, tok, ns, net+".1", net+".2", vr, vn) }
	if out, code := up(); code != 0 || !nsExists(ns) {
		t.Fatalf("netns-up: exit %d %s", code, out)
	}
	if rec := readFile(t, filepath.Join(w, "netns")); !strings.Contains(rec, "netns "+ns+" ") || !strings.Contains(rec, " "+net+"\n") || !strings.Contains(rec, "veth "+vr+" ") {
		t.Fatalf("netns-up did not record what it created with its identity: %q", rec)
	}
	// The namespace reaches the root end of the veth.
	if out, err := exec.Command("ip", "netns", "exec", ns, "ping", "-c", "1", "-W", "2", net+".1").CombinedOutput(); err != nil {
		t.Fatalf("the namespace does not reach %s.1: %v %s", net, err, out)
	}
	// Red: a second netns-up of the same names is refused.
	if out, code := up(); code != 2 || !strings.Contains(out, "already exists") {
		t.Fatalf("a second netns-up: exit %d %s", code, out)
	}
	// Red: a process still in the namespace: not removed, the teardown fails.
	sleeper := exec.Command("ip", "netns", "exec", ns, "sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if out, code := teardown(); code == 0 || !strings.Contains(out, "still runs pids") || !nsExists(ns) {
		t.Fatalf("teardown with a process inside: exit %d %s", code, out)
	}
	_ = sleeper.Process.Kill()
	_ = sleeper.Wait()
	// Red (error origin): a namespace directory that cannot be listed is not
	// the namespace's absence: the teardown is not certified, nothing removed.
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir(), "OWN_NETNS_DIR="+filepath.Join(notDir, "netns")), "teardown", w, tok, "nqn.x:t-"); code == 0 || !strings.Contains(out, "cannot be read") || !nsExists(ns) {
		t.Fatalf("teardown with an unlistable namespace directory: exit %d %s", code, out)
	}
	// Green: removed, with its veth and the /24's routes.
	if out, code := teardown(); code != 0 || !strings.Contains(out, "removed network namespace "+ns) || nsExists(ns) {
		t.Fatalf("teardown: exit %d %s", code, out)
	}
	if exec.Command("ip", "link", "show", vr).Run() == nil {
		t.Fatalf("link %s remains", vr)
	}
	if routes, _ := exec.Command("ip", "route").Output(); strings.Contains(string(routes), net+".") {
		t.Fatalf("a route of %s.0/24 remains", net)
	}
}

// netns-up never takes a name it did not create, and the teardown deletes
// only what this run created and still has the identity it recorded. The
// foreign objects here are planted by the test itself (fresh names, created
// only when absent) and removed only by it: a namespace or a link already
// there is refused by the checks and, with the checks skipped (a name taken
// between the checks and the create), by the create itself; the teardown
// leaves each untouched; a namespace replaced after netns-up is not this
// run's: untouched, and the claim kept until it is gone.
func TestOwnNetnsNeverTakesAForeignObject(t *testing.T) {
	needNetns(t)
	env, dir := claimEnv(t), t.TempDir()
	net := freeNet(t)
	n := os.Getpid() % 100000
	ns, vr, vn := fmt.Sprintf("cut-tsf%d", n), fmt.Sprintf("cvf%dr", n), fmt.Sprintf("cvf%dn", n)
	if nsExists(ns) || exec.Command("ip", "link", "show", vr).Run() == nil {
		t.Skipf("%s or %s exists before the test: not this test's to plant", ns, vr)
	}
	w := filepath.Join(dir, "run")
	if out, code := own(t, env, "claim", w, "248", "false"); code != 0 {
		t.Fatalf("claim: %d %s", code, out)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	teardown := func() (string, int) {
		return own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	}
	// The test's own planted objects, removed only while planted.
	plantedNS, plantedLink := false, false
	plantNS := func() {
		if err := exec.Command("ip", "netns", "add", ns).Run(); err != nil {
			t.Fatalf("plant namespace %s: %v", ns, err)
		}
		plantedNS = true
	}
	unplantNS := func() {
		if plantedNS {
			exec.Command("ip", "netns", "del", ns).Run()
			plantedNS = false
		}
	}
	plantLink := func() {
		if err := exec.Command("ip", "link", "add", vr, "type", "dummy").Run(); err != nil {
			t.Fatalf("plant link %s: %v", vr, err)
		}
		plantedLink = true
	}
	unplantLink := func() {
		if plantedLink {
			exec.Command("ip", "link", "del", vr).Run()
			plantedLink = false
		}
	}
	t.Cleanup(func() { unplantNS(); unplantLink(); teardown() })
	linkExists := func() bool { return exec.Command("ip", "link", "show", vr).Run() == nil }
	up := func(extra ...string) (string, int) {
		return own(t, append(append([]string{}, env...), extra...), "netns-up", w, tok, ns, net+".1", net+".2", vr, vn)
	}
	recorded := func() string { b, _ := os.ReadFile(filepath.Join(w, "netns")); return string(b) }
	// has: an identity record (the deletion authority) of kind for name.
	has := func(kind, name string) bool {
		for _, l := range strings.Split(recorded(), "\n") {
			if f := strings.Fields(l); len(f) >= 3 && f[0] == kind && f[1] == name {
				return true
			}
		}
		return false
	}
	// released: a release row (its own attempt id) of kind for name.
	released := func(kind, name string) bool {
		for _, l := range strings.Split(recorded(), "\n") {
			if f := strings.Fields(l); len(f) == 4 && f[0] == "released" && f[2] == kind && f[3] == name {
				return true
			}
		}
		return false
	}

	// A namespace already there: refused by the checks, then by the create.
	plantNS()
	if out, code := up(); code != 2 || !strings.Contains(out, "already exists") || recorded() != "" {
		t.Fatalf("netns-up over a namespace there before: exit %d %s (recorded %q)", code, out, recorded())
	}
	if out, code := up("OWN_TEST_SKIP_PRECHECK=1"); code != 2 || !strings.Contains(out, "could not be created") || has("netns", ns) || !released("netns", ns) {
		t.Fatalf("netns-up whose create meets a namespace taken after the checks: exit %d %s (recorded %q)", code, out, recorded())
	}
	if out, code := teardown(); code != 0 || !nsExists(ns) {
		t.Fatalf("teardown after the refusals: exit %d %s; the planted namespace exists: %v", code, out, nsExists(ns))
	}
	unplantNS()

	// A link already there: refused by the checks; with them skipped, the
	// namespace this run created is recorded and removed, the link is not.
	plantLink()
	if out, code := up(); code != 2 || !strings.Contains(out, "link "+vr+" already exists") || has("netns", ns) || has("veth", vr) {
		t.Fatalf("netns-up over a link there before: exit %d %s", code, out)
	}
	if out, code := up("OWN_TEST_SKIP_PRECHECK=1"); code != 1 || !strings.Contains(out, "could not be created") || !has("netns", ns) || has("veth", vr) || !released("veth", vr) {
		t.Fatalf("netns-up whose link create meets a link taken after the checks: exit %d %s (recorded %q)", code, out, recorded())
	}
	if out, code := teardown(); code != 0 || nsExists(ns) || !linkExists() {
		t.Fatalf("teardown: exit %d %s; namespace left %v, the planted link exists %v", code, out, nsExists(ns), linkExists())
	}
	unplantLink()

	// Replaced after netns-up: the name now holds another namespace; the
	// teardown leaves it and keeps the claim, then certifies once it is gone.
	if out, code := up(); code != 0 {
		t.Fatalf("netns-up: exit %d %s", code, out)
	}
	if err := exec.Command("ip", "netns", "del", ns).Run(); err != nil {
		t.Fatal(err)
	}
	plantNS()
	if out, code := teardown(); code == 0 || !strings.Contains(out, "is not this run's") || !nsExists(ns) || !strings.Contains(out, "the claim is kept") {
		t.Fatalf("teardown over a replaced namespace: exit %d %s; the planted namespace exists %v", code, out, nsExists(ns))
	}
	unplantNS()
	// The name is gone, and the recorded identity with it: certified.
	if out, code := teardown(); code != 0 {
		t.Fatalf("teardown once the replacement is gone: exit %d %s", code, out)
	}
}

// A namespace this run created whose identity could not be read stays in
// unresolved custody: never deleted by name, and the teardown keeps the
// claim while it exists, naming it. Custody is per attempt: in the same
// WORK and for the same name, attempt 1's create fails (a namespace the
// test planted holds the name: released), then attempt 2's create
// succeeds but its identity read is made to fail (OWN_TEST_NS_ID_FAIL);
// attempt 1's release must not resolve attempt 2. The test then removes
// the namespace itself (its name was absent before the test, and the
// run's create succeeded), after which the teardown certifies.
func TestOwnNetnsUnresolvedCustodyKeepsTheClaim(t *testing.T) {
	needNetns(t)
	env, dir := claimEnv(t), t.TempDir()
	net := freeNet(t)
	n := os.Getpid() % 100000
	ns, vr, vn := fmt.Sprintf("cut-tsu%d", n), fmt.Sprintf("cvu%dr", n), fmt.Sprintf("cvu%dn", n)
	if nsExists(ns) || exec.Command("ip", "link", "show", vr).Run() == nil {
		t.Skipf("%s or %s exists before the test: not this test's", ns, vr)
	}
	w := filepath.Join(dir, "run")
	if out, code := own(t, env, "claim", w, "246", "false"); code != 0 {
		t.Fatalf("claim: %d %s", code, out)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	teardown := func() (string, int) {
		return own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	}
	created, planted := false, false
	t.Cleanup(func() {
		if created || planted {
			exec.Command("ip", "netns", "del", ns).Run()
		}
		teardown()
	})
	// Attempt 1: the name is held (by the test's plant), the create fails.
	if err := exec.Command("ip", "netns", "add", ns).Run(); err != nil {
		t.Fatalf("plant %s: %v", ns, err)
	}
	planted = true
	if out, code := own(t, append(append([]string{}, env...), "OWN_TEST_SKIP_PRECHECK=1"), "netns-up", w, tok, ns, net+".1", net+".2", vr, vn); code != 2 || !strings.Contains(out, "could not be created") {
		t.Fatalf("attempt 1 over the planted namespace: exit %d %s", code, out)
	}
	if err := exec.Command("ip", "netns", "del", ns).Run(); err != nil {
		t.Fatal(err)
	}
	planted = false
	// Attempt 2: created, identity unread.
	out, code := own(t, append(append([]string{}, env...), "OWN_TEST_NS_ID_FAIL=1"), "netns-up", w, tok, ns, net+".1", net+".2", vr, vn)
	created = nsExists(ns)
	if code != 1 || !strings.Contains(out, "custody stays unresolved") || !created {
		t.Fatalf("netns-up with the identity read failing: exit %d %s (namespace exists %v)", code, out, created)
	}
	if out, code := teardown(); code == 0 || !strings.Contains(out, "custody unresolved") || !strings.Contains(out, ns) || !strings.Contains(out, "the claim is kept") || !nsExists(ns) {
		t.Fatalf("teardown with an unresolved namespace: exit %d %s (namespace exists %v)", code, out, nsExists(ns))
	}
	exec.Command("ip", "netns", "del", ns).Run()
	created = false
	if out, code := teardown(); code != 0 {
		t.Fatalf("teardown once it is gone: exit %d %s", code, out)
	}
}

// A network record the WORK listing shows but that cannot be read keeps
// the teardown uncertified and the claim held: it is never read as empty.
// Control: WORK/netns made a directory (cat fails even as root); once the
// test removes it, the teardown certifies.
func TestOwnTeardownUnreadableNetnsRecordKeepsTheClaim(t *testing.T) {
	needLinux(t)
	env, dir := claimEnv(t), t.TempDir()
	w := filepath.Join(dir, "run")
	if out, code := own(t, env, "claim", w, "245", "false"); code != 0 {
		t.Fatalf("claim: %d %s", code, out)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	teardown := func() (string, int) {
		return own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	}
	t.Cleanup(func() { os.Remove(filepath.Join(w, "netns")); teardown() })
	if err := os.Mkdir(filepath.Join(w, "netns"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out, code := teardown(); code == 0 || !strings.Contains(out, "cannot be read") || !strings.Contains(out, "the claim is kept") {
		t.Fatalf("teardown with an unreadable network record: exit %d %s", code, out)
	}
	if err := os.Remove(filepath.Join(w, "netns")); err != nil {
		t.Fatal(err)
	}
	if out, code := teardown(); code != 0 {
		t.Fatalf("teardown once the record is gone: exit %d %s", code, out)
	}
}
