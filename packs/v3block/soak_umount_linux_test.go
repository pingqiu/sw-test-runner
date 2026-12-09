//go:build linux

package v3block

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// The soak's unmount script (scenarios/v3block/soak-umount.sh) with a fake
// mount table (MOUNTINFO: STATE/mountinfo) and fake umount and fuser first
// on PATH. STATE/holders are the pids fuser reports (those alive);
// STATE/busy_always a mount that stays busy; STATE/umount_stall and
// STATE/fuser_stall a helper that hangs (each records its entry in
// STATE/<helper>.entered first); STATE/replace_on_busy a device ("SOURCE
// MAJ:MIN") that takes the mount point at the first busy answer (a
// replacement mount). Every umount call is logged in STATE/umount.calls.
// The script signals nothing: the holders are real processes, left as
// they are. Every run of the script is bounded by a context and its group
// killed (while its wait has not ended) and joined; a holder is born in a
// test leaf and ended by that leaf's cgroup.kill.

const fakeUmountR2 = `#!/bin/bash
echo "$*" >> "$STATE/umount.calls"
if [ -e "$STATE/umount_stall" ]; then : > "$STATE/umount.entered"; exec sleep 300; fi
mi() { printf '22 1 0:21 / /proc rw - proc proc rw\n'; [ -n "$1" ] && printf '100 30 %s / %s rw,relatime - ext4 %s rw\n' "${1#* }" "$MNTESC" "${1% *}"; }
if [ "$1" = -l ]; then echo lazy > "$STATE/lazy"; mi "" > "$STATE/mountinfo"; exit 0; fi
busy=0
[ -e "$STATE/busy_always" ] && busy=1
for p in $(cat "$STATE/holders" 2>/dev/null); do kill -0 "$p" 2>/dev/null && busy=1; done
if [ $busy = 1 ]; then
  if [ -e "$STATE/replace_on_busy" ]; then mi "$(cat "$STATE/replace_on_busy")" > "$STATE/mountinfo"; rm -f "$STATE/replace_on_busy"; fi
  echo "umount: $2: target is busy." >&2; exit 32
fi
mi "" > "$STATE/mountinfo"
exit 0
`

const fakeFuserR2 = `#!/bin/bash
if [ -e "$STATE/fuser_stall" ]; then : > "$STATE/fuser.entered"; exec sleep 300; fi
out=""
for p in $(cat "$STATE/holders" 2>/dev/null); do kill -0 "$p" 2>/dev/null && out="$out $p"; done
[ -n "$out" ] || exit 1
echo "$out"
`

const sessionDev = "/dev/nvme7n1 259:7"

type umountRig struct {
	work, state, bin, tok, mnt, mountinfo string
	env                                   []string // more of the script's environment (SOAK_UMOUNT_CHECK)
}

func newUmountRig(t *testing.T) umountRig {
	t.Helper()
	d := t.TempDir()
	r := umountRig{work: filepath.Join(d, "work"), state: filepath.Join(d, "state"), bin: filepath.Join(d, "bin"), tok: strings.Repeat("ab", 16)}
	r.mnt, r.mountinfo = r.work+"/mnt", r.state+"/mountinfo"
	for _, p := range []string{r.mnt, r.state, r.bin} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"umount": fakeUmountR2, "fuser": fakeFuserR2} {
		if err := os.WriteFile(filepath.Join(r.bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.write(t, r.work+"/.owner", r.tok)
	r.write(t, r.work+"/session-mount.record", sessionDev+"\n")
	r.write(t, r.mountinfo, "22 1 0:21 / /proc rw - proc proc rw\n")
	return r
}

func (r umountRig) write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mounted puts dev ("SOURCE MAJ:MIN") at the session's mount point in the
// fake table.
func (r umountRig) mounted(t *testing.T, dev string) {
	f := strings.Fields(dev)
	r.write(t, r.mountinfo, "22 1 0:21 / /proc rw - proc proc rw\n100 30 "+f[1]+" / "+r.mnt+" rw,relatime - ext4 "+f[0]+" rw\n")
}

func (r umountRig) umountCalls() []string {
	b, _ := os.ReadFile(r.state + "/umount.calls")
	return strings.FieldsFunc(string(b), func(c rune) bool { return c == '\n' })
}

func (r umountRig) exists(name string) bool {
	_, err := os.Stat(r.state + "/" + name)
	return err == nil
}

// holder starts a process the fake fuser lists as a holder; it ends by
// itself after life (0: never). It is born in a test leaf (cgroup v2, a
// delegated subtree; the control skips without one) and ended by that
// leaf's cgroup.kill and joined, never by a stored id, before any
// directory cleanup.
func (r umountRig) holder(t *testing.T, life time.Duration) int {
	t.Helper()
	c := cgroupTestTree(t)
	secs := "300"
	if life > 0 {
		secs = strconv.FormatFloat(life.Seconds(), 'f', 1, 64)
	}
	pid, _ := bornIn(t, c.top, "sleep", secs)
	f, err := os.OpenFile(r.state+"/holders", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(strconv.Itoa(pid) + " ")
	f.Close()
	return pid
}

// run runs the script for mnt with the table at mountinfo, bounded: past
// 60 s its group is killed (exec's Cancel, while its wait has not ended)
// and joined (WaitDelay), and the test fails.
func (r umountRig) run(t *testing.T, mnt, mountinfo, bound string) (int, string, time.Duration) {
	t.Helper()
	script, err := filepath.Abs("../../scenarios/v3block/soak-umount.sh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "bash", script, r.work, r.tok, mnt, r.work+"/session-mount.record", bound)
	c.Env = append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "STATE="+r.state, "MOUNTINFO="+mountinfo, "MNTESC="+r.mnt)
	c.Env = append(c.Env, r.env...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = 5 * time.Second
	start := time.Now()
	out, err := c.CombinedOutput()
	el := time.Since(start)
	if ctx.Err() != nil {
		t.Fatalf("the script did not end within 60 s: %s", out)
	}
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, string(out), el
}

func umAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(b)
	return !strings.HasPrefix(strings.TrimSpace(s[strings.LastIndex(s, ")")+1:]), "Z")
}

// A path outside WORK by traversal, or by a symlink below WORK, is refused
// before any unmount.
func TestSoakUmountRefusesAPathOutOfWork(t *testing.T) {
	r := newUmountRig(t)
	outside := filepath.Join(filepath.Dir(r.work), "foreign")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, r.work+"/link"); err != nil {
		t.Fatal(err)
	}
	r.mounted(t, sessionDev)
	for name, mnt := range map[string]string{"traversal": r.work + "/../foreign", "symlink": r.work + "/link"} {
		code, out, _ := r.run(t, mnt, r.mountinfo, "3")
		if code == 0 || len(r.umountCalls()) != 0 {
			t.Fatalf("%s: exit %d, umount calls %q: %s", name, code, r.umountCalls(), out)
		}
	}
}

// Another device at the session's mount point is not the session's: the
// source alone differing, or the major:minor alone, is refused before any
// unmount. A replacement after the first busy answer (source alone, or
// major:minor alone) is refused too: exactly the one initial umount call,
// none against the replacement, no lazy unmount.
func TestSoakUmountHoldsTheRecordedDevice(t *testing.T) {
	for name, dev := range map[string]string{"source": "/dev/sdb1 259:7", "majmin": "/dev/nvme7n1 8:17"} {
		r := newUmountRig(t)
		r.mounted(t, dev)
		code, out, _ := r.run(t, r.mnt, r.mountinfo, "3")
		if code == 0 || len(r.umountCalls()) != 0 || !strings.Contains(out, "not the session") {
			t.Fatalf("wrong %s: exit %d, umount calls %q: %s", name, code, r.umountCalls(), out)
		}
		r = newUmountRig(t)
		r.mounted(t, sessionDev)
		r.write(t, r.state+"/busy_always", "")
		r.write(t, r.state+"/replace_on_busy", dev)
		code, out, _ = r.run(t, r.mnt, r.mountinfo, "5")
		if calls := r.umountCalls(); code == 0 || len(calls) != 1 || calls[0] != "-- "+r.mnt || r.exists("lazy") || !strings.Contains(out, "not the session") {
			t.Fatalf("replacement (%s): exit %d, umount calls %q: %s", name, code, calls, out)
		}
	}
}

// "Not mounted" only from a table read in full and well formed: one that
// cannot be read, or holds a malformed line, is unknown (refused, no
// unmount, never exit 0); one that holds no line for the mount point is
// genuine absence (exit 0).
func TestSoakUmountAbsenceOnlyFromAWholeTable(t *testing.T) {
	r := newUmountRig(t)
	code, out, _ := r.run(t, r.mnt, r.state+"/no-such-table", "2")
	if code == 0 || len(r.umountCalls()) != 0 || !strings.Contains(out, "cannot be read") {
		t.Fatalf("unreadable table: exit %d: %s", code, out)
	}
	r.write(t, r.mountinfo, "22 1 0:21 / /proc rw - proc proc rw\n100 30 259:7 "+r.mnt+"\n")
	code, out, _ = r.run(t, r.mnt, r.mountinfo, "2")
	if code == 0 || len(r.umountCalls()) != 0 {
		t.Fatalf("malformed table: exit %d: %s", code, out)
	}
	r.write(t, r.mountinfo, "22 1 0:21 / /proc rw - proc proc rw\n")
	code, out, _ = r.run(t, r.mnt, r.mountinfo, "2")
	if code != 0 || !strings.Contains(out, "not mounted") {
		t.Fatalf("absent: exit %d: %s", code, out)
	}
}

// Busy throughout with a listed holder: nothing is signalled (the holder
// stays alive), the holders are listed with pid, start and command line,
// the lazy unmount is done (the identity still holds) and said, exit
// non-zero.
func TestSoakUmountListsHoldersAndSignalsNothing(t *testing.T) {
	r := newUmountRig(t)
	r.mounted(t, sessionDev)
	r.write(t, r.state+"/busy_always", "")
	pid := r.holder(t, 0)
	code, out, el := r.run(t, r.mnt, r.mountinfo, "2")
	if code == 0 || !umAlive(pid) {
		t.Fatalf("exit %d, holder alive %v: %s", code, umAlive(pid), out)
	}
	if !strings.Contains(out, "holder pid "+strconv.Itoa(pid)+" start ") || !strings.Contains(out, "sleep 300") || !strings.Contains(out, "lazy") || !r.exists("lazy") {
		t.Fatalf("the holders and the lazy unmount are not said: %s", out)
	}
	if el > 20*time.Second {
		t.Fatalf("took %v for a 2 s bound", el)
	}
}

// A holder that ends by itself frees the mount within the bound.
func TestSoakUmountFreedWithinTheBound(t *testing.T) {
	r := newUmountRig(t)
	r.mounted(t, sessionDev)
	r.holder(t, 1500*time.Millisecond)
	code, out, _ := r.run(t, r.mnt, r.mountinfo, "10")
	if code != 0 || !strings.Contains(out, "unmounted") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// A hanging umount, and (apart) a hanging fuser, are each entered and each
// bounded: the script ends near its bound, exit non-zero.
func TestSoakUmountStalledHelpersAreBounded(t *testing.T) {
	r := newUmountRig(t)
	r.mounted(t, sessionDev)
	r.write(t, r.state+"/umount_stall", "")
	code, out, el := r.run(t, r.mnt, r.mountinfo, "3")
	if code == 0 || !r.exists("umount.entered") || el > 20*time.Second {
		t.Fatalf("umount stall: exit %d, entered %v, after %v: %s", code, r.exists("umount.entered"), el, out)
	}
	r = newUmountRig(t)
	r.mounted(t, sessionDev)
	r.write(t, r.state+"/busy_always", "")
	r.write(t, r.state+"/fuser_stall", "")
	code, out, el = r.run(t, r.mnt, r.mountinfo, "2")
	if code == 0 || !r.exists("fuser.entered") || el > 20*time.Second {
		t.Fatalf("fuser stall: exit %d, entered %v, after %v: %s", code, r.exists("fuser.entered"), el, out)
	}
}

// Not this run's WORK: nothing touched. No mount record: no identity,
// nothing touched, exit non-zero.
func TestSoakUmountNotOwnedOrUnrecordedIsANoOp(t *testing.T) {
	r := newUmountRig(t)
	r.mounted(t, sessionDev)
	r.tok = strings.Repeat("cd", 16)
	code, out, _ := r.run(t, r.mnt, r.mountinfo, "2")
	if code != 0 || !strings.Contains(out, "nothing touched") || len(r.umountCalls()) != 0 {
		t.Fatalf("not owned: exit %d: %s", code, out)
	}
	r = newUmountRig(t)
	r.mounted(t, sessionDev)
	if err := os.Remove(r.work + "/session-mount.record"); err != nil {
		t.Fatal(err)
	}
	code, out, _ = r.run(t, r.mnt, r.mountinfo, "2")
	if code == 0 || len(r.umountCalls()) != 0 {
		t.Fatalf("no record: exit %d, umount calls %q: %s", code, r.umountCalls(), out)
	}
}

// The session's record as findmnt writes it without -r: its columns padded
// (a MAJ:MIN shorter than its header gets trailing blanks, "259:3" two), or
// a tab between them. The script compares the device, not the padding: it
// unmounts the recorded device (one umount call, exit 0). Seen on a box:
// a 1 h soak's teardown refused its own session mount, "holds /dev/nvme1n1
// 259:3, not the session's /dev/nvme1n1 259:3".
func TestSoakUmountReadsAPaddedRecord(t *testing.T) {
	for name, rec := range map[string]string{
		"two trailing blanks": sessionDev + "  \n",
		"one trailing blank":  sessionDev + " \n",
		"a tab and padding":   strings.Replace(sessionDev, " ", "\t", 1) + "  \n",
		"leading padding":     "  " + sessionDev + "\n",
	} {
		r := newUmountRig(t)
		r.write(t, r.work+"/session-mount.record", rec)
		r.mounted(t, sessionDev)
		code, out, _ := r.run(t, r.mnt, r.mountinfo, "5")
		if calls := r.umountCalls(); code != 0 || len(calls) != 1 || !strings.Contains(out, "unmounted") {
			t.Errorf("%s (%q): exit %d, umount calls %q: %s", name, rec, code, calls, out)
		}
	}
}

// runCheck runs the script check-only (its explicit --check argument), in
// a process group the test kit bounds and joins.
func (r umountRig) runCheck(t *testing.T) (int, string) {
	t.Helper()
	script, err := filepath.Abs("../../scenarios/v3block/soak-umount.sh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := testkit.Deadline(t, context.Background(), 60*time.Second)
	defer cancel()
	var out bytes.Buffer
	c, err := testkit.StartChild(testkit.NewFixture(t), ctx, time.Second, testkit.Command{
		Name: "bash", Args: []string{script, "--check", r.work, r.tok, r.mnt, r.work + "/session-mount.record"},
		Env:    append(append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "STATE="+r.state, "MOUNTINFO="+r.mountinfo, "MNTESC="+r.mnt), r.env...),
		Stdout: &out, Stderr: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = c.Join(ctx)
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("check-only run: %v: %s", err, out.String())
	}
	return code, out.String()
}

// Check-only mode (an explicit --check argument), run by the soak right
// after the session's mount record is written: the teardown's identity
// checks and its compare (the record against the mount table), and
// nothing unmounted, so a teardown that would refuse at hour 24 fails at
// minute 1. The recorded device, padded or not, passes (exit 0); another
// device, no mount at MNT, no record, or a WORK this run did not acquire
// fails (exit 2). No umount call in any case.
func TestSoakUmountCheckOnlyComparesAndTouchesNothing(t *testing.T) {
	check := func(prep func(r *umountRig)) (int, string, []string) {
		t.Helper()
		r := newUmountRig(t)
		prep(&r)
		code, out := r.runCheck(t)
		return code, out, r.umountCalls()
	}
	for name, c := range map[string]struct {
		prep func(r *umountRig)
		code int
		want string
	}{
		"the recorded device": {func(r *umountRig) { r.mounted(t, sessionDev) }, 0, "holds the session's"},
		"a padded record": {func(r *umountRig) {
			r.write(t, r.work+"/session-mount.record", sessionDev+"  \n")
			r.mounted(t, sessionDev)
		}, 0, "holds the session's"},
		"another device": {func(r *umountRig) { r.mounted(t, "/dev/nvme7n1 8:17") }, 2, "not the session"},
		"not mounted":    {func(r *umountRig) {}, 2, "not mounted"},
		"no record": {func(r *umountRig) {
			r.mounted(t, sessionDev)
			r.write(t, r.work+"/session-mount.record", "")
		}, 2, "no mount record"},
		"a WORK not acquired": {func(r *umountRig) { r.mounted(t, sessionDev); r.tok = strings.Repeat("cd", 16) }, 2, "acquired no WORK"},
	} {
		code, out, calls := check(c.prep)
		if code != c.code || len(calls) != 0 || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d (want %d), umount calls %q: %s", name, code, c.code, calls, out)
		}
	}
}

// Check-only is the argument alone: the teardown's run (no --check)
// unmounts whatever its environment holds, a SOAK_UMOUNT_CHECK=1 inherited
// from a parent included.
func TestSoakUmountTeardownIgnoresAnInheritedCheckMode(t *testing.T) {
	r := newUmountRig(t)
	r.env = []string{"SOAK_UMOUNT_CHECK=1", "CHECK=1"}
	r.mounted(t, sessionDev)
	code, out, _ := r.run(t, r.mnt, r.mountinfo, "3")
	if calls := r.umountCalls(); code != 0 || len(calls) != 1 || !strings.Contains(out, "unmounted") {
		t.Fatalf("a teardown under an inherited check mode: exit %d, umount calls %q: %s", code, calls, out)
	}
}
