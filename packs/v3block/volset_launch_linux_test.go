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
)

// The real launch command (sh, /proc): the process it starts reports its own pid and start time (field 22 of its
// /proc stat), and exec keeps both, so the reported pair is the running process's. Linux only.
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
	stat, err := os.ReadFile("/proc/" + f[0] + "/stat")
	if err != nil {
		t.Fatalf("the reported pid %s is not running: %v", f[0], err)
	}
	rest := string(stat)[strings.LastIndex(string(stat), ") ")+2:]
	if got := strings.Fields(rest)[19]; got != f[1] {
		t.Fatalf("reported start %s, the process's own %s", f[1], got)
	}
	if cmd, _ := os.ReadFile("/proc/" + f[0] + "/cmdline"); !strings.HasPrefix(string(cmd), "/bin/sleep") {
		t.Fatalf("the reported pid runs %q, not the holder (exec must keep the pid)", cmd)
	}
}
