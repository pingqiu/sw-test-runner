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
	ns, vr, vn := fmt.Sprintf("cut-tst%d", os.Getpid()%100000), "cvtstr", "cvtstn"
	w := filepath.Join(dir, "run")
	out, code := own(t, env, "claim", w, "250", "false")
	if code != 0 {
		t.Fatalf("claim: %d %s", code, out)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	teardown := func() (string, int) {
		return own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	}
	t.Cleanup(func() { exec.Command("ip", "netns", "del", ns).Run(); exec.Command("ip", "link", "del", vr).Run() })
	up := func() (string, int) { return own(t, env, "netns-up", w, tok, ns, net+".1", net+".2", vr, vn) }
	if out, code := up(); code != 0 || !nsExists(ns) {
		t.Fatalf("netns-up: exit %d %s", code, out)
	}
	if !strings.Contains(readFile(t, filepath.Join(w, "netns")), ns+" "+vr+" "+net) {
		t.Fatal("netns-up recorded nothing")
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
