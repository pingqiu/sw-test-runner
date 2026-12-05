//go:build linux

package v3block

import (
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
// mountpoint, umount and fuser first on PATH: STATE/mounted is the mount,
// STATE/holders the pids fuser reports (those alive), STATE/busy_always a
// mount that stays busy whatever runs; umount -l is recorded in
// STATE/lazy. The holders are real processes, stopped (or not) by the
// script's signals to their pids.

const fakeMountpoint = `#!/bin/bash
[ "$1" = -q ] && shift
[ -e "$STATE/mounted" ]
`

const fakeUmount = `#!/bin/bash
if [ "$1" = -l ]; then echo lazy > "$STATE/lazy"; rm -f "$STATE/mounted"; exit 0; fi
busy=0
[ -e "$STATE/busy_always" ] && busy=1
for p in $(cat "$STATE/holders" 2>/dev/null); do kill -0 "$p" 2>/dev/null && busy=1; done
if [ $busy = 1 ]; then echo "umount: $1: target is busy." >&2; exit 32; fi
rm -f "$STATE/mounted"
`

const fakeFuser = `#!/bin/bash
out=""
for p in $(cat "$STATE/holders" 2>/dev/null); do kill -0 "$p" 2>/dev/null && out="$out $p"; done
[ -n "$out" ] || exit 1
echo "$1$2:" >&2
echo $out
`

type umountRig struct {
	work, state, bin, tok string
}

func newUmountRig(t *testing.T) umountRig {
	t.Helper()
	d := t.TempDir()
	r := umountRig{work: filepath.Join(d, "work"), state: filepath.Join(d, "state"), bin: filepath.Join(d, "bin"), tok: strings.Repeat("ab", 16)}
	for _, p := range []string{r.work + "/mnt", r.state, r.bin} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"mountpoint": fakeMountpoint, "umount": fakeUmount, "fuser": fakeFuser} {
		if err := os.WriteFile(filepath.Join(r.bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(r.work+"/.owner", []byte(r.tok), 0o644); err != nil {
		t.Fatal(err)
	}
	return r
}

// holder starts a process the fake fuser reports as a holder (or, with
// listed false, one it does not); ignoreTerm makes it survive SIGTERM.
func (r umountRig) holder(t *testing.T, ignoreTerm, listed bool) *exec.Cmd {
	t.Helper()
	script := "exec sleep 300"
	if ignoreTerm {
		script = `trap "" TERM; while :; do sleep 0.2; done`
	}
	c := exec.Command("bash", "-c", script)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = c.Wait() }()
	t.Cleanup(func() { _ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL) })
	if listed {
		f, err := os.OpenFile(r.state+"/holders", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(strconv.Itoa(c.Process.Pid) + " ")
		f.Close()
	}
	time.Sleep(100 * time.Millisecond) // the trap is set before the script signals
	return c
}

func (r umountRig) run(t *testing.T, bound string) (int, string) {
	t.Helper()
	script, err := filepath.Abs("../../scenarios/v3block/soak-umount.sh")
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("bash", script, r.work, r.tok, r.work+"/mnt", bound)
	c.Env = append(os.Environ(), "PATH="+r.bin+":"+os.Getenv("PATH"), "STATE="+r.state)
	out, err := c.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, string(out)
}

func umAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// a zombie (the test's waiter has not reaped it yet) is gone
	s := string(b)
	return !strings.HasPrefix(strings.TrimSpace(s[strings.LastIndex(s, ")")+1:]), "Z")
}

func umWaitGone(pid int) bool {
	for i := 0; i < 50; i++ {
		if !umAlive(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

// Busy, then freed by the TERM to its holder: unmounted, exit 0, the
// holder named (pid and start time) and stopped; a process that is not a
// holder is left alone.
func TestSoakUmountFreedAfterTerm(t *testing.T) {
	r := newUmountRig(t)
	if err := os.WriteFile(r.state+"/mounted", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h := r.holder(t, false, true)
	bystander := r.holder(t, false, false)
	code, out := r.run(t, "5")
	if code != 0 || !strings.Contains(out, "unmounted") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if !strings.Contains(out, "holder pid "+strconv.Itoa(h.Process.Pid)+" start ") || !strings.Contains(out, "TERM") {
		t.Fatalf("the holder was not named and sent TERM: %s", out)
	}
	if _, err := os.Stat(r.state + "/mounted"); err == nil {
		t.Fatal("still mounted")
	}
	if !umWaitGone(h.Process.Pid) || !umAlive(bystander.Process.Pid) {
		t.Fatalf("holder gone %v, bystander alive %v", !umAlive(h.Process.Pid), umAlive(bystander.Process.Pid))
	}
	if _, err := os.Stat(r.state + "/lazy"); err == nil {
		t.Fatal("a lazy unmount where the plain one succeeded")
	}
}

// Busy throughout (a holder that ignores TERM, and a mount that stays busy
// after it is killed): at the bound the holder gets SIGKILL by its pid, one
// last try fails, the lazy unmount lets the teardown go on, the holders
// are printed and the script exits non-zero.
func TestSoakUmountBusyThroughoutIsLazyAndFails(t *testing.T) {
	r := newUmountRig(t)
	for _, f := range []string{"mounted", "busy_always"} {
		if err := os.WriteFile(r.state+"/"+f, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h := r.holder(t, true, true)
	start := time.Now()
	code, out := r.run(t, "2")
	if code == 0 {
		t.Fatalf("exit 0 on a mount busy throughout: %s", out)
	}
	if _, err := os.Stat(r.state + "/lazy"); err != nil {
		t.Fatalf("no lazy unmount: %s", out)
	}
	if !strings.Contains(out, "KILL") || !strings.Contains(out, "holder pid "+strconv.Itoa(h.Process.Pid)) || !strings.Contains(out, "lazy") {
		t.Fatalf("the holders and the KILL are not printed: %s", out)
	}
	if !umWaitGone(h.Process.Pid) {
		t.Fatal("the TERM-ignoring holder was not killed by its pid")
	}
	if el := time.Since(start); el < 2*time.Second || el > 20*time.Second {
		t.Fatalf("took %v for a 2 s bound", el)
	}
}

// Not mounted: nothing to do, exit 0, no unmount tried. Not this run's
// WORK (another owner token): nothing touched, exit 0, even when mounted.
func TestSoakUmountNotMountedOrNotOwnedIsANoOp(t *testing.T) {
	r := newUmountRig(t)
	code, out := r.run(t, "2")
	if code != 0 || !strings.Contains(out, "not mounted") {
		t.Fatalf("not mounted: exit %d: %s", code, out)
	}
	if err := os.WriteFile(r.state+"/mounted", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	h := r.holder(t, false, true)
	r.tok = strings.Repeat("cd", 16)
	code, out = r.run(t, "2")
	if code != 0 || !strings.Contains(out, "nothing touched") || !umAlive(h.Process.Pid) {
		t.Fatalf("not owned: exit %d, holder alive %v: %s", code, umAlive(h.Process.Pid), out)
	}
	if _, err := os.Stat(r.state + "/mounted"); err != nil {
		t.Fatal("unmounted a WORK this run does not own")
	}
}
