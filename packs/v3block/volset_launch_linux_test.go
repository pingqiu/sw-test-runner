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

// ownStartOf is field 22 of /proc/PID/stat (field 20 after the ") " that ends the command name), or "".
func ownStartOf(pid string) string {
	stat, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return ""
	}
	rest := strings.Fields(string(stat)[strings.LastIndex(string(stat), ") ")+2:])
	if len(rest) < 20 {
		return ""
	}
	return rest[19]
}

// The real launch command (sh, /proc): the process it starts reports its own pid and start time, and exec keeps
// both, so the reported pair is the running holder's. The receipt is published before exec, so the holder's command
// line is awaited (2 s), with the identity required unchanged throughout. Linux only.
func TestHolderLaunchReportsItsOwnIdentity(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "h.log")
	out, err := exec.Command("bash", "-c", holderLaunchCmd("/bin/sleep", []string{"30"}, logPath)).Output()
	if err != nil {
		t.Fatalf("launch: %v %s", err, out)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		t.Fatalf("the launch answered %q, want \"PID START\"", out)
	}
	pid, _ := strconv.Atoi(f[0])
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got := ownStartOf(f[0]); got != f[1] {
			t.Fatalf("reported start %s, the process's own %q (not running, or another process)", f[1], got)
		}
		cmd, _ := os.ReadFile("/proc/" + f[0] + "/cmdline")
		if strings.HasPrefix(string(cmd), "/bin/sleep\x0030") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the reported pid still runs %q after 2 s, not the holder (exec must keep the pid)", cmd)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A holder whose identity receipt cannot be published never starts: the launch fails, and the holder's command
// (here: create a marker file) never runs, so no unregistered process is left behind. Linux only.
func TestHolderLaunchWithoutAReceiptNeverStarts(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "h.log")
	marker := filepath.Join(dir, "started")
	// the receipt's temporary file is a directory: its write fails
	if err := os.Mkdir(logPath+".ident.tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "-c", holderLaunchCmd("/usr/bin/touch", []string{marker}, logPath)).Output()
	if err == nil {
		t.Fatalf("the launch succeeded without a receipt: %q", out)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the holder ran although its identity was never published")
	}
}
