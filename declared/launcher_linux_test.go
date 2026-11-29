//go:build linux

package declared

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// fault is a real shell with one fault on a command matching match (not the
// killed process's identity read): fail
// answers exit 3 at once, stall holds the answer until the context ends
// (after running the command when late is set: a late answer).
type fault struct {
	shell
	match       string
	fail, stall bool
	late        bool
}

func (f fault) Run(ctx context.Context, cmd string) (string, string, int, error) {
	// The killed process's own identity read (pid 999999999) is not faulted.
	if !strings.Contains(cmd, f.match) || strings.Contains(cmd, "999999999") {
		return f.shell.Run(ctx, cmd)
	}
	switch {
	case f.fail:
		return "", "injected: unreadable", 3, nil
	case f.stall && f.late:
		o, e, c, err := f.shell.Run(context.Background(), cmd)
		<-ctx.Done()
		return o, e, c, err
	case f.stall:
		<-ctx.Done()
		return "", "", -1, ctx.Err()
	}
	return f.shell.Run(ctx, cmd)
}

// launcherRun starts a real process through the owning launcher
// (m0-own.sh spawn) under node, with the ownership budget bound; it returns
// the answer, the run's work directory, its owner token, the process's tag
// (its argv) and m0-own.sh's path.
func launcherRun(t *testing.T, node func(shell) Runner, bound time.Duration) (map[string]string, string, string, string, string) {
	t.Helper()
	for _, tool := range []string{"bash", "setsid", "ss", "pgrep"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not installed")
		}
	}
	own, err := filepath.Abs("../scenarios/v3block/m0-own.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	tokb, err := exec.Command("bash", own, "claim", work).Output()
	if err != nil {
		t.Fatal(err)
	}
	tok := strings.TrimSpace(string(tokb))
	_ = os.MkdirAll(filepath.Join(work, "log"), 0o755)
	bin := filepath.Join(dir, "bin")
	_ = os.MkdirAll(bin, 0o755)
	tag := strconv.Itoa(64000000 + os.Getpid()%1000000 + int(time.Now().UnixNano()%1000))
	if err := os.WriteFile(filepath.Join(bin, "svcd"), []byte("#!/bin/sh\nexec sleep "+tag+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	desc := strings.Replace(processDesc, `"log": "/logs/r.{{now_ns}}.log",`,
		`"log": "`+dir+`/r.{{now_ns}}.log", "launcher": {"command": ["bash", "`+own+`", "spawn", "`+work+`", "`+tok+`", "svcd", "--log", "{{launched.log}}", "--"], "exit_file": "`+work+`/log/svcd.{{launched.pid}}.exit", "cite": "x.go:9"},`, 1)
	sub := &subject{f: map[string]string{"pid": "999999999", "pid_start": "77", "killed_pid": "999999999", "killed_argv": `["` + filepath.Join(bin, "svcd") + `"]`, "addr": "127.0.0.1:1"}}
	defer func(b time.Duration) { OwnershipBound = b }(OwnershipBound)
	OwnershipBound = bound
	x, actx, _ := processSetupDesc(t, desc, node(shell{"bash"}), map[string]*subject{"s1": sub})
	out, err := x.Handler("p_restart")(context.Background(), actx, tr.Action{Params: map[string]string{"proc": "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	return out, work, tok, tag, own
}

// ownedAndStopped asserts the process tagged tag runs, is in WORK/owned,
// and that the owned teardown stops it.
func ownedAndStopped(t *testing.T, name, work, tok, tag, own string) {
	t.Helper()
	pid, err := exec.Command("pgrep", "-f", "^sleep "+tag+"$").Output()
	if err != nil {
		t.Fatalf("%s: the launched child is not running (the control needs it to)", name)
	}
	// The child's own command line, exactly: the launcher's shells carry
	// "sleep TAG" inside theirs and are not the child.
	pids := strings.Fields(string(pid))
	if len(pids) != 1 {
		t.Fatalf("%s: %d processes run the child's command line: %v", name, len(pids), pids)
	}
	p := pids[0]
	ledger, _ := os.ReadFile(filepath.Join(work, "owned"))
	if !strings.Contains(string(ledger), p+" ") {
		t.Fatalf("%s: the child %s is not in the ledger: %q", name, p, ledger)
	}
	sys := filepath.Join(filepath.Dir(work), "sys")
	_ = os.MkdirAll(sys, 0o755)
	td := exec.Command("bash", own, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-")
	td.Env = append(os.Environ(), "NVME_SYSFS="+sys)
	if b, err := td.CombinedOutput(); err != nil {
		t.Fatalf("%s: teardown: %v %s", name, err, b)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && exec.Command("pgrep", "-f", "^sleep "+tag+"$").Run() == nil; time.Sleep(100 * time.Millisecond) {
	}
	if exec.Command("pgrep", "-f", "^sleep "+tag+"$").Run() == nil {
		t.Fatalf("%s: the owned teardown left the child running", name)
	}
}

// Review P1 (re-read 6101291130), real processes: the launcher (m0-own.sh
// spawn, the child's parent) owns the child before it exposes its pid, so
// whatever happens on the runner's side the child is in WORK/owned and the
// teardown stops it: a failed identity read after a successful launch; the
// ownership budget expiring during the identity read; a launch call that
// times out while its answer comes late.
func TestLauncherOwnsTheChildWhateverTheRunnerSees(t *testing.T) {
	for name, c := range map[string]struct {
		node  func(shell) Runner
		bound time.Duration
	}{
		"a failed identity read": {func(s shell) Runner {
			return fault{shell: s, match: "/stat) || exit 3; s=${s##*) }; set -- $s; [ -n \"${20}\" ] || exit 3; echo \"start", fail: true}
		}, 30 * time.Second},
		"the ownership budget expiring during the identity read": {func(s shell) Runner {
			return fault{shell: s, match: "/stat) || exit 3; s=${s##*) }; set -- $s; [ -n \"${20}\" ] || exit 3; echo \"start", stall: true}
		}, 3 * time.Second},
		"a launch call timing out with a late answer": {func(s shell) Runner { return fault{shell: s, match: " spawn ", stall: true, late: true} }, 3 * time.Second},
	} {
		out, work, tok, tag, own := launcherRun(t, c.node, c.bound)
		if out["value"] != tr.OutcomeUnknown {
			t.Fatalf("%s: %v", name, out)
		}
		ownedAndStopped(t, name, work, tok, tag, own)
	}
}
