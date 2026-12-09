//go:build linux

package v3block

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// pauseState is the state letter of /proc/<pid>/stat (T: stopped).
func pauseState(t *testing.T, pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	return strings.Fields(s[strings.LastIndex(s, ")")+2:])[0]
}

// m0-own.sh pause / continue: the store process found in the ownership
// ledger only, stopped, continued by the DETACHED bounded continue whatever
// the caller does, and by continue; their JSON answers carry the pid, the
// times and the bound. Red controls: a name not in the ledger, a bound out
// of range and a foreign token pause nothing and answer unknown (exit 1).
func TestOwnPauseIsBoundedAndFromTheLedger(t *testing.T) {
	needLinux(t)
	work := filepath.Join(t.TempDir(), "work")
	tok, code := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	if code != 0 {
		t.Fatalf("claim: %d %q", code, tok)
	}
	pid := sleeper(t)
	if out, code := own(t, nil, "record", work, tok, "weed-filer", strconv.Itoa(pid)); code != 0 {
		t.Fatalf("record: %d %q", code, out)
	}
	out, code := own(t, nil, "pause", work, tok, "weed-filer", "2")
	var ans map[string]any
	if code != 0 || json.Unmarshal([]byte(strings.TrimSpace(out)), &ans) != nil || ans["outcome"] != "ok" ||
		ans["pid"] != float64(pid) || ans["bound_seconds"] != float64(2) || ans["paused_ns"].(float64) == 0 {
		t.Fatalf("pause: %d %q", code, out)
	}
	if st := pauseState(t, pid); st != "T" {
		t.Fatalf("not stopped after pause: %s", st)
	}
	// The detached continue ends the pause by its bound, with no continue call.
	deadline := time.Now().Add(6 * time.Second)
	for pauseState(t, pid) == "T" && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if st := pauseState(t, pid); st == "T" {
		t.Fatal("the bounded continue did not resume the process")
	}
	out, code = own(t, nil, "pause", work, tok, "weed-filer", "60")
	if code != 0 || pauseState(t, pid) != "T" {
		t.Fatalf("second pause: %d %q", code, out)
	}
	out, code = own(t, nil, "continue", work, tok, "weed-filer")
	ans = nil
	if code != 0 || json.Unmarshal([]byte(strings.TrimSpace(out)), &ans) != nil || ans["outcome"] != "ok" || ans["continued_ns"].(float64) == 0 || pauseState(t, pid) == "T" {
		t.Fatalf("continue: %d %q", code, out)
	}
	for name, args := range map[string][]string{
		"not in the ledger": {"pause", work, tok, "weed-volume", "2"},
		"bound 0":           {"pause", work, tok, "weed-filer", "0"},
		"bound 601":         {"pause", work, tok, "weed-filer", "601"},
		"a foreign token":   {"pause", work, strings.Repeat("a", 32), "weed-filer", "2"},
	} {
		out, code := own(t, nil, args...)
		ans = nil
		if code != 1 || json.Unmarshal([]byte(strings.TrimSpace(out)), &ans) != nil || ans["outcome"] != "unknown" || pauseState(t, pid) == "T" {
			t.Errorf("%s: %d %q", name, code, out)
		}
	}
}

// The pause is ONE detached helper (stop, acknowledge, sleep the bound,
// continue): deterministic controls of its answers.
//   - a helper that cannot launch: refused (exit 2), nothing stopped;
//   - a helper that launches but never acknowledges: unknown (exit 1),
//     "pause not acknowledged", never ok;
//   - a caller delayed past the bound before reading the acknowledgement:
//     ok (the pause happened), and the process is already continued by
//     the bound, whatever the caller did.
func TestOwnPauseIsOneAcknowledgedHelper(t *testing.T) {
	needLinux(t)
	work := filepath.Join(t.TempDir(), "work")
	tok, code := own(t, nil, "claim", work)
	tok = strings.TrimSpace(tok)
	if code != 0 {
		t.Fatalf("claim: %d %q", code, tok)
	}
	pid := sleeper(t)
	if out, code := own(t, nil, "record", work, tok, "weed-filer", strconv.Itoa(pid)); code != 0 {
		t.Fatalf("record: %d %q", code, out)
	}
	answer := func(out string) map[string]any {
		var a map[string]any
		_ = json.Unmarshal([]byte(strings.TrimSpace(out)), &a)
		return a
	}
	// Cannot launch.
	out, code := own(t, []string{"OWN_SETSID=/nonexistent/setsid"}, "pause", work, tok, "weed-filer", "2")
	if a := answer(out); code != 2 || a["outcome"] != "refused" || !strings.Contains(fmt.Sprint(a["error"]), "cannot launch") || pauseState(t, pid) == "T" {
		t.Fatalf("cannot launch: %d %q", code, out)
	}
	// Launches, never acknowledges ("true" runs nothing of the helper).
	out, code = own(t, []string{"OWN_SETSID=true", "OWN_ACK_WAIT=1"}, "pause", work, tok, "weed-filer", "2")
	if a := answer(out); code != 1 || a["outcome"] != "unknown" || !strings.Contains(fmt.Sprint(a["error"]), "pause not acknowledged") || pauseState(t, pid) == "T" {
		t.Fatalf("no acknowledgement: %d %q", code, out)
	}
	// The caller delayed 3 s past a 1 s bound: the helper stopped, then
	// continued it by the bound; the late caller answers ok.
	start := time.Now()
	out, code = own(t, []string{"OWN_ACK_DELAY=3"}, "pause", work, tok, "weed-filer", "1")
	a := answer(out)
	if code != 0 || a["outcome"] != "ok" || a["paused_ns"] == nil || a["paused_ns"].(float64) < float64(start.UnixNano()) || time.Since(start) < 3*time.Second {
		t.Fatalf("delayed caller: %d %q", code, out)
	}
	if st := pauseState(t, pid); st == "T" {
		t.Fatalf("still stopped after the bound with a delayed caller: %s", st)
	}
}

// selfExiter is a process that exits 75 by itself 0.2 s after it is
// continued (its SIGCONT trap), as a holder fences and drains first,
// recorded in the ledger as
// name; exited closes when it has been reaped, with its wait status.
func selfExiter(t *testing.T, work, tok, name string) (pid int, exited chan int) {
	t.Helper()
	cmd := exec.Command("bash", "-c", `trap "sleep 0.2; exit 75" CONT; while :; do sleep 0.05; done`)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	exited = make(chan int, 1)
	go func() { _ = cmd.Wait(); exited <- cmd.ProcessState.ExitCode() }()
	time.Sleep(200 * time.Millisecond) // the trap is set
	if out, code := own(t, nil, "record", work, tok, name, strconv.Itoa(cmd.Process.Pid)); code != 0 {
		t.Fatalf("record: %d %q", code, out)
	}
	return cmd.Process.Pid, exited
}

// writeExit writes the exit record the spawn waiter or the unit's exit hook
// writes (WORK/log/NAME.PID.exit: STATUS NS).
func writeExit(t *testing.T, work, name string, pid, status int, ns int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(work, "log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "log", fmt.Sprintf("%s.%d.exit", name, pid)), []byte(fmt.Sprintf("%d %d\n", status, ns)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The restore of a pause whose process exited by itself after the continue
// (the X3 holder that finds its lease expired and exits 75) is ok with the
// exit recorded, ONLY when: (1) the pause record's pid and start time are one
// ledger line of the name and its exit record exists; (2) the pause's helper
// saw it running after its SIGCONT returned, so the exit lies after the
// continue's completion; (3) the status is recorded as read, not judged.
// Red controls, each unknown (exit 1) and never ok: no exit record; an exit
// record stamped before the continue; a process killed while stopped (no
// continue record yet, then the helper's "gone"); not seen running after the
// continue; another start time for the pid (another incarnation).
func TestOwnContinueAfterAnExitByItself(t *testing.T) {
	needLinux(t)
	answer := func(out string) map[string]any {
		var a map[string]any
		_ = json.Unmarshal([]byte(strings.TrimSpace(out)), &a)
		return a
	}
	claim := func() (string, string) {
		work := filepath.Join(t.TempDir(), "work")
		tok, code := own(t, nil, "claim", work)
		if code != 0 {
			t.Fatalf("claim: %d %q", code, tok)
		}
		return work, strings.TrimSpace(tok)
	}
	// paused: a self-exiter paused for 1 s and reaped after the helper's
	// continue; returns its pid, status and the pause's ack file.
	paused := func(work, tok, name string) (int, int, string) {
		pid, exited := selfExiter(t, work, tok, name)
		if out, code := own(t, nil, "pause", work, tok, name, "1"); code != 0 {
			t.Fatalf("pause: %d %q", code, out)
		}
		var st int
		select {
		case st = <-exited:
		case <-time.After(8 * time.Second):
			t.Fatal("the paused process did not exit after its continue")
		}
		b, err := os.ReadFile(filepath.Join(work, ".pause-"+name+".last"))
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(b))
		if len(f) != 3 || f[0] != strconv.Itoa(pid) {
			t.Fatalf("pause record %q", b)
		}
		for i := 0; i < 50; i++ {
			if _, err := os.Stat(f[2] + ".cont"); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		return pid, st, f[2]
	}
	contRecord := func(ack string) (string, int64) {
		b, err := os.ReadFile(ack + ".cont")
		if err != nil {
			t.Fatal(err)
		}
		f := strings.Fields(string(b))
		if len(f) != 3 || f[0] != "continued" {
			t.Fatalf("continue record %q", b)
		}
		c, _ := strconv.ParseInt(f[1], 10, 64)
		return f[2], c
	}

	// Green: exit 75 after the continue, seen running after it.
	work, tok := claim()
	pid, st, ack := paused(work, tok, "blockvolume-a-v001")
	if st != 75 {
		t.Fatalf("the self-exiter exited %d", st)
	}
	seen, c := contRecord(ack)
	if seen != "alive" {
		t.Fatalf("the helper did not see it running after its continue: %s", seen)
	}
	writeExit(t, work, "blockvolume-a-v001", pid, 75, time.Now().UnixNano())
	out, code := own(t, nil, "continue", work, tok, "blockvolume-a-v001")
	a := answer(out)
	if code != 0 || a["outcome"] != "ok" || a["exited"] != true || a["exit_status"] != float64(75) || a["pid"] != float64(pid) ||
		a["continued_ns"] != float64(c) || a["exit_ns"].(float64) < float64(c) || !strings.Contains(fmt.Sprint(a["reason"]), "after the continue") {
		t.Fatalf("exit by itself after the continue: %d %q", code, out)
	}
	// (3) the status is recorded as read: another status is still ok here
	// (the judge, not the restore, decides on it).
	writeExit(t, work, "blockvolume-a-v001", pid, 3, time.Now().UnixNano())
	if out, code := own(t, nil, "continue", work, tok, "blockvolume-a-v001"); code != 0 || answer(out)["exit_status"] != float64(3) {
		t.Fatalf("status 3 not recorded as read: %d %q", code, out)
	}

	unknown := func(what, want string, out string, code int) {
		t.Helper()
		a := answer(out)
		if code != 1 || a["outcome"] != "unknown" || !strings.Contains(fmt.Sprint(a["error"]), want) {
			t.Errorf("%s: want unknown naming %q, got %d %q", what, want, code, out)
		}
	}
	// No exit record.
	if err := os.Remove(filepath.Join(work, "log", fmt.Sprintf("blockvolume-a-v001.%d.exit", pid))); err != nil {
		t.Fatal(err)
	}
	out, code = own(t, nil, "continue", work, tok, "blockvolume-a-v001")
	unknown("no exit record", "no exit record", out, code)
	// An exit record stamped before the continue, or at it: the stamps do
	// not order it after the continue.
	writeExit(t, work, "blockvolume-a-v001", pid, 75, c-1)
	out, code = own(t, nil, "continue", work, tok, "blockvolume-a-v001")
	unknown("exit before the continue", "not after the continue", out, code)
	writeExit(t, work, "blockvolume-a-v001", pid, 75, c)
	out, code = own(t, nil, "continue", work, tok, "blockvolume-a-v001")
	unknown("exit stamped at the continue", "not after the continue", out, code)
	// Not seen running after the continue: the window holds the continue.
	writeExit(t, work, "blockvolume-a-v001", pid, 75, time.Now().UnixNano())
	if err := os.WriteFile(ack+".cont", []byte(fmt.Sprintf("continued %d unseen\n", c)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code = own(t, nil, "continue", work, tok, "blockvolume-a-v001")
	unknown("unseen after the continue", "holds the continue", out, code)
	if err := os.WriteFile(ack+".cont", []byte(fmt.Sprintf("continued %d alive\n", c)), 0o644); err != nil {
		t.Fatal(err)
	}
	// Another incarnation: the pause record's start time is not the
	// ledger's for that pid.
	last := filepath.Join(work, ".pause-blockvolume-a-v001.last")
	b, _ := os.ReadFile(last)
	f := strings.Fields(string(b))
	if err := os.WriteFile(last, []byte(f[0]+" 1"+f[1]+" "+f[2]+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code = own(t, nil, "continue", work, tok, "blockvolume-a-v001")
	unknown("another start time", "not one line of", out, code)
	if err := os.WriteFile(last, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// Restored, the green answer stands again.
	if out, code := own(t, nil, "continue", work, tok, "blockvolume-a-v001"); code != 0 || answer(out)["exited"] != true {
		t.Fatalf("restored records: %d %q", code, out)
	}

	// Killed while stopped: before the helper's bound there is no continue
	// record; at the bound the helper finds it gone.
	work, tok = claim()
	pid, _ = selfExiter(t, work, tok, "blockvolume-a-v002")
	if out, code := own(t, nil, "pause", work, tok, "blockvolume-a-v002", "2"); code != 0 {
		t.Fatalf("pause: %d %q", code, out)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && running(pid); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	writeExit(t, work, "blockvolume-a-v002", pid, 137, time.Now().UnixNano())
	out, code = own(t, nil, "continue", work, tok, "blockvolume-a-v002")
	unknown("killed while stopped, before the bound", "recorded no continue", out, code)
	time.Sleep(2500 * time.Millisecond)
	out, code = own(t, nil, "continue", work, tok, "blockvolume-a-v002")
	unknown("killed while stopped, after the bound", "found it gone", out, code)

	// A running process is continued as before (exited false).
	work, tok = claim()
	spid := sleeper(t)
	if out, code := own(t, nil, "record", work, tok, "weed-filer", strconv.Itoa(spid)); code != 0 {
		t.Fatalf("record: %d %q", code, out)
	}
	if out, code := own(t, nil, "pause", work, tok, "weed-filer", "30"); code != 0 {
		t.Fatalf("pause: %d %q", code, out)
	}
	out, code = own(t, nil, "continue", work, tok, "weed-filer")
	if a := answer(out); code != 0 || a["outcome"] != "ok" || a["exited"] != false || pauseState(t, spid) == "T" {
		t.Fatalf("running: %d %q", code, out)
	}
}

// The pause helper's "alive" after its continue is the witness that a later
// exit lies after the continue: a process read stopped or traced (T, t)
// after the SIGCONT is not running, so the record says "unseen" and a later
// gone restore is unknown, never ok. The process's /proc entry is a copy the
// test controls (PROC), read stopped once the pause is acknowledged.
func TestOwnPauseWitnessIsNotAStoppedProcess(t *testing.T) {
	needLinux(t)
	cmd := exec.Command("bash", "-c", `while :; do sleep 0.05; done`)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	pid := cmd.Process.Pid
	fake := t.TempDir()
	pdir := filepath.Join(fake, strconv.Itoa(pid))
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	setState := func(state string) {
		t.Helper()
		s := string(real)
		i := strings.LastIndex(s, ") ")
		f := strings.Fields(s[i+2:])
		f[0] = state
		if err := os.WriteFile(filepath.Join(pdir, "stat"), []byte(s[:i+2]+strings.Join(f, " ")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setState("S")
	env := []string{"PROC=" + fake}
	work := filepath.Join(t.TempDir(), "work")
	tok, code := own(t, env, "claim", work)
	if code != 0 {
		t.Fatalf("claim: %d %q", code, tok)
	}
	tok = strings.TrimSpace(tok)
	name := "blockvolume-a-v001"
	if out, code := own(t, env, "record", work, tok, name, strconv.Itoa(pid)); code != 0 {
		t.Fatalf("record: %d %q", code, out)
	}
	if out, code := own(t, env, "pause", work, tok, name, "1"); code != 0 {
		t.Fatalf("pause: %d %q", code, out)
	}
	setState("T") // read stopped after the helper's SIGCONT
	b, err := os.ReadFile(filepath.Join(work, ".pause-"+name+".last"))
	if err != nil {
		t.Fatal(err)
	}
	ack := strings.Fields(string(b))[2]
	var rec []byte
	for i := 0; i < 50; i++ {
		if rec, err = os.ReadFile(ack + ".cont"); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	f := strings.Fields(string(rec))
	if len(f) != 3 || f[0] != "continued" || f[2] != "unseen" {
		t.Fatalf("a process read stopped after the continue: continue record %q, want continued C unseen", rec)
	}
	// Gone afterwards with an exit record after C: still unknown.
	if err := os.RemoveAll(pdir); err != nil {
		t.Fatal(err)
	}
	c, _ := strconv.ParseInt(f[1], 10, 64)
	writeExit(t, work, name, pid, 75, c+1_000_000)
	out, code := own(t, env, "continue", work, tok, name)
	if code != 1 || !strings.Contains(out, "holds the continue") {
		t.Fatalf("gone after a stopped read: want unknown naming the continue window, got %d %q", code, out)
	}
}
