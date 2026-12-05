//go:build linux

package v3block

import (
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
)

// The soak's unmount script (scenarios/v3block/soak-umount.sh) with fake
// findmnt, umount and fuser first on PATH. STATE/findmnt is what findmnt
// prints for the session's mount point ("SOURCE MAJ:MIN"; absent: not
// mounted); STATE/holders the pids fuser reports (those alive);
// STATE/busy_always a mount that stays busy; STATE/stall an umount that
// hangs; STATE/replace_on_busy a device that takes the mount point at the
// first busy answer (a replacement mount). Every umount call is logged in
// STATE/umount.calls. The script signals nothing: the holders are real
// processes, left as they are. Every run of the script and every holder
// is bounded and joined.

const fakeFindmnt = `#!/bin/bash
# findmnt -n -o SOURCE,MAJ:MIN --mountpoint MNT
mnt=""
while [ $# -gt 0 ]; do [ "$1" = --mountpoint ] && { mnt=$2; shift; }; shift; done
[ "$mnt" = "$(cat "$STATE/mnt" 2>/dev/null)" ] && [ -s "$STATE/findmnt" ] || exit 1
cat "$STATE/findmnt"
`

const fakeUmountR1 = `#!/bin/bash
echo "$*" >> "$STATE/umount.calls"
[ -e "$STATE/stall" ] && exec sleep 300
if [ "$1" = -l ]; then echo lazy > "$STATE/lazy"; rm -f "$STATE/findmnt"; exit 0; fi
busy=0
[ -e "$STATE/busy_always" ] && busy=1
for p in $(cat "$STATE/holders" 2>/dev/null); do kill -0 "$p" 2>/dev/null && busy=1; done
if [ $busy = 1 ]; then
  [ -e "$STATE/replace_on_busy" ] && { cp "$STATE/replace_on_busy" "$STATE/findmnt"; rm -f "$STATE/replace_on_busy"; }
  echo "umount: $1: target is busy." >&2; exit 32
fi
rm -f "$STATE/findmnt"
`

const fakeFuserR1 = `#!/bin/bash
[ -e "$STATE/stall" ] && exec sleep 300
out=""
for p in $(cat "$STATE/holders" 2>/dev/null); do kill -0 "$p" 2>/dev/null && out="$out $p"; done
[ -n "$out" ] || exit 1
echo "$out"
`

const sessionDev = "/dev/nvme7n1 259:7"

type umountRig struct {
	work, state, bin, tok, mnt string
}

func newUmountRig(t *testing.T) umountRig {
	t.Helper()
	d := t.TempDir()
	r := umountRig{work: filepath.Join(d, "work"), state: filepath.Join(d, "state"), bin: filepath.Join(d, "bin"), tok: strings.Repeat("ab", 16)}
	r.mnt = r.work + "/mnt"
	for _, p := range []string{r.mnt, r.state, r.bin} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"findmnt": fakeFindmnt, "umount": fakeUmountR1, "fuser": fakeFuserR1} {
		if err := os.WriteFile(filepath.Join(r.bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.write(t, r.work+"/.owner", r.tok)
	r.write(t, r.work+"/session-mount.record", sessionDev+"\n")
	r.write(t, r.state+"/mnt", r.mnt)
	return r
}

func (r umountRig) write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (r umountRig) mounted(t *testing.T, dev string) { r.write(t, r.state+"/findmnt", dev+"\n") }

func (r umountRig) umountCalls() string {
	b, _ := os.ReadFile(r.state + "/umount.calls")
	return string(b)
}

// holder starts a process the fake fuser lists as a holder; it ends by
// itself after life (0: never). Its cleanup kills it and joins its wait,
// bounded.
func (r umountRig) holder(t *testing.T, life time.Duration) int {
	t.Helper()
	script := "exec sleep 300"
	if life > 0 {
		script = "exec sleep " + strconv.FormatFloat(life.Seconds(), 'f', 1, 64)
	}
	c := exec.Command("bash", "-c", script)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Errorf("holder %d not joined within 10 s", c.Process.Pid)
		}
	})
	f, err := os.OpenFile(r.state+"/holders", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(strconv.Itoa(c.Process.Pid) + " ")
	f.Close()
	return c.Process.Pid
}

// run runs the script for mnt, bounded by a context: past it the script's
// process group is killed and the test fails.
func (r umountRig) run(t *testing.T, mnt, bound string) (int, string, time.Duration) {
	t.Helper()
	script, err := filepath.Abs("../../scenarios/v3block/soak-umount.sh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "bash", script, r.work, r.tok, mnt, r.work+"/session-mount.record", bound)
	c.Env = append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "STATE="+r.state)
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
	for name, mnt := range map[string]string{"traversal": r.work + "/../foreign", "symlink": r.work + "/link"} {
		r.write(t, r.state+"/mnt", mnt)
		r.mounted(t, sessionDev)
		code, out, _ := r.run(t, mnt, "3")
		if code == 0 || r.umountCalls() != "" {
			t.Fatalf("%s: exit %d, umount calls %q: %s", name, code, r.umountCalls(), out)
		}
	}
}

// A mount of another device at the session's mount point is not the
// session's: refused, no unmount. A replacement mount between tries
// (another device after a busy answer) is refused too, no lazy unmount.
func TestSoakUmountHoldsTheRecordedDevice(t *testing.T) {
	r := newUmountRig(t)
	r.mounted(t, "/dev/sdb1 8:17")
	code, out, _ := r.run(t, r.mnt, "3")
	if code == 0 || r.umountCalls() != "" || !strings.Contains(out, "not the session") {
		t.Fatalf("wrong device: exit %d, umount calls %q: %s", code, r.umountCalls(), out)
	}
	r = newUmountRig(t)
	r.mounted(t, sessionDev)
	r.write(t, r.state+"/busy_always", "")
	r.write(t, r.state+"/replace_on_busy", "/dev/sdb1 8:17\n")
	code, out, _ = r.run(t, r.mnt, "5")
	if code == 0 || strings.Contains(r.umountCalls(), "-l") || !strings.Contains(out, "not the session") {
		t.Fatalf("replacement: exit %d, umount calls %q: %s", code, r.umountCalls(), out)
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
	code, out, el := r.run(t, r.mnt, "2")
	if code == 0 || !umAlive(pid) {
		t.Fatalf("exit %d, holder alive %v: %s", code, umAlive(pid), out)
	}
	if !strings.Contains(out, "holder pid "+strconv.Itoa(pid)+" start ") || !strings.Contains(out, "sleep 300") || !strings.Contains(out, "lazy") {
		t.Fatalf("the holders and the lazy unmount are not said: %s", out)
	}
	if _, err := os.Stat(r.state + "/lazy"); err != nil {
		t.Fatalf("no lazy unmount: %s", out)
	}
	if el > 20*time.Second {
		t.Fatalf("took %v for a 2 s bound", el)
	}
}

// A holder that ends by itself frees the mount within the bound: unmounted,
// exit 0.
func TestSoakUmountFreedWithinTheBound(t *testing.T) {
	r := newUmountRig(t)
	r.mounted(t, sessionDev)
	r.holder(t, 1500*time.Millisecond)
	code, out, _ := r.run(t, r.mnt, "10")
	if code != 0 || !strings.Contains(out, "unmounted") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// An umount (and fuser) that hangs is bounded by the remaining budget: the
// script ends near its bound, exit non-zero.
func TestSoakUmountStalledCallsAreBounded(t *testing.T) {
	r := newUmountRig(t)
	r.mounted(t, sessionDev)
	r.write(t, r.state+"/stall", "")
	code, out, el := r.run(t, r.mnt, "3")
	if code == 0 || el > 20*time.Second {
		t.Fatalf("exit %d after %v: %s", code, el, out)
	}
}

// Not mounted: nothing to do, exit 0. Not this run's WORK: nothing touched.
// No mount record: no identity, nothing touched, exit non-zero.
func TestSoakUmountNotMountedNotOwnedOrUnrecordedIsANoOp(t *testing.T) {
	r := newUmountRig(t)
	code, out, _ := r.run(t, r.mnt, "2")
	if code != 0 || !strings.Contains(out, "not mounted") {
		t.Fatalf("not mounted: exit %d: %s", code, out)
	}
	r.mounted(t, sessionDev)
	r.tok = strings.Repeat("cd", 16)
	code, out, _ = r.run(t, r.mnt, "2")
	if code != 0 || !strings.Contains(out, "nothing touched") || r.umountCalls() != "" {
		t.Fatalf("not owned: exit %d: %s", code, out)
	}
	r = newUmountRig(t)
	r.mounted(t, sessionDev)
	if err := os.Remove(r.work + "/session-mount.record"); err != nil {
		t.Fatal(err)
	}
	code, out, _ = r.run(t, r.mnt, "2")
	if code == 0 || r.umountCalls() != "" {
		t.Fatalf("no record: exit %d, umount calls %q: %s", code, r.umountCalls(), out)
	}
}
