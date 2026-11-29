//go:build linux

package v3block

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type cutAnswer struct {
	Outcome         string `json:"outcome"`
	Table           string `json:"table"`
	FailsafePID     int    `json:"failsafe_pid"`
	FailsafeSeconds int    `json:"failsafe_seconds"`
	Probe           string `json:"probe"`
	Error           string `json:"error"`
}

func lastJSON(t *testing.T, out string) cutAnswer {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var a cutAnswer
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &a); err != nil {
		t.Fatalf("no JSON answer in %q", out)
	}
	return a
}

// m0-own.sh cut and uncut on a real namespace: the fail-safe armed first and
// recorded; the cut proven by the table listed AND the probe timing out; the
// uncut proven by the table gone AND the probe answering; a second cut is
// refused; a fail-safe bound not above the longest cut plus the barrier is
// refused; a table that does not drop the probe's port is not proven
// (unknown); the fail-safe removes the table by itself at its bound.
func TestOwnNetCutAndUncut(t *testing.T) {
	needNetns(t)
	env, dir := claimEnv(t), t.TempDir()
	nt := freeNet(t)
	n := os.Getpid() % 100000
	ns, vr, vn, table := fmt.Sprintf("cut-tsc%d", n), fmt.Sprintf("cvs%dr", n), fmt.Sprintf("cvs%dn", n), fmt.Sprintf("cut-tsc%d", n)
	if nsExists(ns) || exec.Command("ip", "link", "show", vr).Run() == nil {
		t.Skipf("%s or %s exists before the test: not this test's", ns, vr)
	}
	w := filepath.Join(dir, "run")
	if out, code := own(t, env, "claim", w, "251", "false"); code != 0 {
		t.Fatalf("claim: %d %s", code, out)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	// Only what the run acquired: the teardown deletes recorded objects that
	// keep their identity, nothing by name.
	t.Cleanup(func() {
		own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	})
	if out, code := own(t, env, "netns-up", w, tok, ns, nt+".1", nt+".2", vr, vn); code != 0 {
		t.Fatalf("netns-up: %d %s", code, out)
	}
	// A server on the root end: what the cut must stop host 0 reaching.
	l, err := net.Listen("tcp", nt+".1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	// A second server on the root end on a port the cut does not name (as
	// host 0's NVMe is never named): the cut drops by port, so it stays
	// reachable through the cut.
	l2, err := net.Listen("tcp", nt+".1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	go func() {
		for {
			c, err := l2.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	other := fmt.Sprint(l2.Addr().(*net.TCPAddr).Port)
	reach := func(p string) bool {
		return exec.Command("ip", "netns", "exec", ns, "timeout", "3", "bash", "-c", "exec 3<>/dev/tcp/"+nt+".1/"+p).Run() == nil
	}
	listed := func() bool {
		return exec.Command("ip", "netns", "exec", ns, "nft", "list", "table", "inet", table).Run() == nil
	}
	cut := func(fsec, maxc, barrier, sports string) (cutAnswer, int) {
		out, code := own(t, env, "cut", w, tok, ns, table, nt+".1", fsec, maxc, barrier, port, sports, "")
		return lastJSON(t, out), code
	}
	uncut := func() (cutAnswer, int) {
		out, code := own(t, env, "uncut", w, tok, ns, table, nt+".1", port)
		return lastJSON(t, out), code
	}
	// Refused: a fail-safe that exits before it reports itself armed (it is
	// refused as not armed, or as not recorded when it is gone before its
	// identity is read); nothing added.
	if out, code := own(t, append(append([]string{}, env...), "OWN_TEST_FAILSAFE_FAIL=1"), "cut", w, tok, ns, table, nt+".1", "300", "120", "65", port, port, ""); code != 2 || lastJSON(t, out).Outcome != "refused" || listed() {
		t.Fatalf("a cut whose fail-safe failed to start: exit %d %s", code, out)
	}
	// Refused: a fail-safe not above the longest cut plus the barrier; nothing added.
	if a, code := cut("185", "120", "65", port); code != 2 || a.Outcome != "refused" || listed() {
		t.Fatalf("a short fail-safe: exit %d %+v", code, a)
	}
	// Green: cut, proven; the fail-safe recorded in the ledger.
	a, code := cut("300", "120", "65", port)
	if code != 0 || a.Outcome != "ok" || a.Probe != "timeout" || !listed() || a.FailsafePID <= 0 {
		t.Fatalf("cut: exit %d %+v", code, a)
	}
	if !strings.Contains(readFile(t, filepath.Join(w, "owned")), fmt.Sprintf("%d ", a.FailsafePID)) {
		t.Fatal("the fail-safe is not in the ledger")
	}
	if !reach(other) || reach(port) {
		t.Fatalf("during the cut: port %s (not cut) reachable %v, port %s (cut) reachable %v", other, reach(other), port, reach(port))
	}
	// Refused: a second cut while the table exists.
	if b, code := cut("300", "120", "65", port); code != 2 || b.Outcome != "refused" {
		t.Fatalf("a second cut: exit %d %+v", code, b)
	}
	// Red (error origin): a table read that fails (nft missing) is not the
	// table's absence: the uncut is refused as unreadable, nothing deleted.
	if out, code := own(t, append(append([]string{}, env...), "OWN_NFT=/nonexistent/nft"), "uncut", w, tok, ns, table, nt+".1", port); code != 2 || !strings.Contains(lastJSON(t, out).Error, "cannot be read") || !listed() {
		t.Fatalf("an uncut whose table read fails: exit %d %s", code, out)
	}
	// Green: uncut, proven; the fail-safe stopped.
	if b, code := uncut(); code != 0 || b.Outcome != "ok" || b.Probe != "open" || listed() {
		t.Fatalf("uncut: exit %d %+v", code, b)
	}
	if exec.Command("kill", "-0", fmt.Sprint(a.FailsafePID)).Run() == nil {
		t.Fatal("the fail-safe still runs after the uncut")
	}
	// Refused: an uncut with no table.
	if b, code := uncut(); code != 2 || b.Outcome != "refused" {
		t.Fatalf("an uncut with nothing cut: exit %d %+v", code, b)
	}
	// Red: a table that does not drop the probe's port: not proven, unknown.
	if b, code := cut("300", "120", "65", "1"); code != 1 || b.Outcome != "unknown" || !strings.Contains(b.Error, "not proven") {
		t.Fatalf("a cut that does not cut the probe: exit %d %+v", code, b)
	}
	if b, code := uncut(); code != 0 {
		t.Fatalf("uncut after the unproven cut: exit %d %+v", code, b)
	}
	// The fail-safe alone removes the table at its bound: a bound well above
	// the probe's 3 s timeout (the cut's proof waits for it), the table seen
	// right after the answer, then gone within the bound plus 5 s.
	b, code := cut("10", "0", "1", port)
	if code != 0 || !listed() {
		t.Fatalf("a cut with a 10 s fail-safe: exit %d %+v", code, b)
	}
	// Red (a failed delete): the uncut is not proven, answers unknown, and
	// leaves the fail-safe ARMED; the table stays until the fail-safe's bound.
	failed, fcode := own(t, append(append([]string{}, env...), "OWN_TEST_NFT_DELETE_FAIL=1"), "uncut", w, tok, ns, table, nt+".1", port)
	if a := lastJSON(t, failed); fcode != 1 || a.Outcome != "unknown" || !strings.Contains(a.Error, "stays armed") || !listed() {
		t.Fatalf("an uncut whose delete failed: exit %d %s", fcode, failed)
	}
	if exec.Command("kill", "-0", fmt.Sprint(b.FailsafePID)).Run() != nil {
		t.Fatal("a failed uncut stopped the fail-safe")
	}
	// Refused: no new cut while that fail-safe is armed.
	if c, code := cut("300", "120", "65", port); code != 2 || !strings.Contains(c.Error, "still armed") {
		t.Fatalf("a cut while an earlier fail-safe is armed: exit %d %+v", code, c)
	}
	for i := 0; i < 75 && listed(); i++ {
		time.Sleep(200 * time.Millisecond)
	}
	if listed() {
		t.Fatal("the fail-safe did not remove the table")
	}
}

// The fail-safe's delayed delete is bound to the namespace the run
// acquired, not to its name: the run's namespace is replaced under the
// same name (by the test, which plants the replacement with a table of the
// cut's name) while the fail-safe waits; at its bound the replacement's
// table is untouched, AND the acquired namespace's table is gone (read
// through a process the test keeps inside it): the delete did act, on the
// acquired namespace. The test removes only what it planted or started.
func TestOwnNetCutFailsafeBindsTheAcquiredNamespace(t *testing.T) {
	needNetns(t)
	if _, err := exec.LookPath("nsenter"); err != nil {
		t.Skip("no nsenter")
	}
	env, dir := claimEnv(t), t.TempDir()
	nt := freeNet(t)
	n := os.Getpid() % 100000
	ns, vr, vn, table := fmt.Sprintf("cut-tsb%d", n), fmt.Sprintf("cvb%dr", n), fmt.Sprintf("cvb%dn", n), fmt.Sprintf("cut-tsb%d", n)
	if nsExists(ns) || exec.Command("ip", "link", "show", vr).Run() == nil {
		t.Skipf("%s or %s exists before the test: not this test's", ns, vr)
	}
	w := filepath.Join(dir, "run")
	if out, code := own(t, env, "claim", w, "247", "false"); code != 0 {
		t.Fatalf("claim: %d %s", code, out)
	}
	tok := strings.TrimSpace(readFile(t, filepath.Join(w, ".owner")))
	planted := false
	var holder *exec.Cmd
	t.Cleanup(func() {
		if holder != nil {
			holder.Process.Kill()
			holder.Wait()
		}
		if planted {
			exec.Command("ip", "netns", "del", ns).Run()
		}
		own(t, append(append([]string{}, env...), "NVME_SYSFS="+t.TempDir()), "teardown", w, tok, "nqn.x:t-")
	})
	if out, code := own(t, env, "netns-up", w, tok, ns, nt+".1", nt+".2", vr, vn); code != 0 {
		t.Fatalf("netns-up: %d %s", code, out)
	}
	l, err := net.Listen("tcp", nt+".1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	out, code := own(t, env, "cut", w, tok, ns, table, nt+".1", "12", "0", "1", port, port, "")
	a := lastJSON(t, out)
	if code != 0 || a.Outcome != "ok" {
		t.Fatalf("cut: exit %d %s", code, out)
	}
	// A handle on the acquired namespace: a process the test keeps in it.
	holder = exec.Command("ip", "netns", "exec", ns, "sleep", "120")
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	acquired := fmt.Sprintf("--net=/proc/%d/ns/net", holder.Process.Pid)
	if b, err := exec.Command("nsenter", acquired, "nft", "list", "tables", "inet").Output(); err != nil || !strings.Contains(string(b), "table inet "+table) {
		t.Fatalf("the cut's table in the acquired namespace before the bound: %v %q", err, b)
	}
	// Replace the namespace under the same name, with a table of the cut's
	// name in the replacement.
	if err := exec.Command("ip", "netns", "del", ns).Run(); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("ip", "netns", "add", ns).Run(); err != nil {
		t.Fatal(err)
	}
	planted = true
	if b, err := exec.Command("ip", "netns", "exec", ns, "nft", "add", "table", "inet", table).CombinedOutput(); err != nil {
		t.Fatalf("plant the replacement's table: %v %s", err, b)
	}
	// Past the bound: the fail-safe has acted (it exits after its delete).
	for i := 0; i < 100 && exec.Command("kill", "-0", fmt.Sprint(a.FailsafePID)).Run() == nil; i++ {
		time.Sleep(200 * time.Millisecond)
	}
	if exec.Command("kill", "-0", fmt.Sprint(a.FailsafePID)).Run() == nil {
		t.Fatal("the fail-safe did not act within its bound plus 8 s")
	}
	if exec.Command("ip", "netns", "exec", ns, "nft", "list", "table", "inet", table).Run() != nil {
		t.Fatal("the fail-safe deleted the table of the namespace that replaced the run's")
	}
	b, err := exec.Command("nsenter", acquired, "nft", "list", "tables", "inet").Output()
	if err != nil || strings.Contains(string(b), "table inet "+table) {
		t.Fatalf("the acquired namespace's table after the bound (the fail-safe's delete did not act on it): %v %q", err, b)
	}
}
