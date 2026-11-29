//go:build linux

package declared

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// hashStuck is a real shell whose hash command (sha256sum) never answers:
// the step's deadline is reached while the swap is hashed.
type hashStuck struct{ shell }

func (h hashStuck) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, "sha256sum") {
		<-ctx.Done()
		return "", "", -1, ctx.Err()
	}
	return h.shell.Run(ctx, cmd)
}

// Review P1 (re-read), a real launch: the step's deadline is reached while
// the swapped binary is hashed. The child was owned first (the run's ledger,
// m0-own.sh record, before any hash), so the owned teardown still stops and
// joins it.
func TestProcessRealLaunchOwnedBeforeTheHash(t *testing.T) {
	for _, tool := range []string{"bash", "setsid", "ss"} {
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
	newDir := filepath.Join(dir, "new")
	_ = os.MkdirAll(newDir, 0o755)
	tag := "63" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(filepath.Join(newDir, "svcd"), []byte("#!/bin/sh\nexec sleep "+tag+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(dir, "logs")
	_ = os.MkdirAll(logs, 0o755)
	desc := strings.Replace(swapDesc, `"log": "/logs/r.{{now_ns}}.log",`,
		`"log": "`+logs+`/r.{{now_ns}}.log", "owned": [{"name": "ledger", "kind": "command", "command": ["bash", "`+own+`", "record", "`+work+`", "`+tok+`", "svcd", "{{launched.pid}}"], "failure": "recording ownership: {{stderr_first_line}}", "cite": "x.go:9"}],`, 1)
	sub := &subject{f: map[string]string{"pid": "999999999", "pid_start": "77", "killed_pid": "999999999", "killed_argv": `["/old/svcd"]`, "addr": "127.0.0.1:1"}}
	x, actx, _ := processSetupDesc(t, desc, hashStuck{shell{"bash"}}, map[string]*subject{"s1": sub})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := x.Handler("p_restart")(ctx, actx, tr.Action{Params: map[string]string{"proc": "s1", "swap_bin_dir": newDir}})
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(sub.f["pid"])
	if out["value"] != tr.OutcomeUnknown || pid == 0 || pid == 999999999 {
		t.Fatalf("the deadline during the hash: %v subject %+v", out, sub.f)
	}
	if syscall.Kill(pid, 0) != nil {
		t.Fatalf("the launched child %d is not running (the control needs it to)", pid)
	}
	ledger, _ := os.ReadFile(filepath.Join(work, "owned"))
	if !strings.Contains(string(ledger), strconv.Itoa(pid)+" ") {
		t.Fatalf("the child %d is not in the ledger: %q", pid, ledger)
	}
	sys := filepath.Join(dir, "sys")
	_ = os.MkdirAll(sys, 0o755)
	td := exec.Command("bash", own, "teardown", work, tok, "nqn.2026-11.io.seaweedfs:op-run-1-")
	td.Env = append(os.Environ(), "NVME_SYSFS="+sys)
	if b, err := td.CombinedOutput(); err != nil {
		t.Fatalf("teardown: %v %s", err, b)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && exec.Command("pgrep", "-f", "^sleep "+tag+"$").Run() == nil; time.Sleep(100 * time.Millisecond) {
	}
	if exec.Command("pgrep", "-f", "^sleep "+tag+"$").Run() == nil {
		t.Fatal("the owned teardown left the child running")
	}
}
