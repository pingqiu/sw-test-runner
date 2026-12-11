package v3block

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// tableShell is a bash to run the unmount script with: bash on Linux, Git
// bash on Windows (never the WSL launcher); the test skips without one.
func tableShell(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		for _, p := range []string{"C:/Program Files/Git/bin/bash.exe", "C:/Program Files/Git/usr/bin/bash.exe"} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
		t.Skip("no Git bash")
	}
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	return p
}

// Review round 3, red control 9: the mount table's grammar. A row is read
// only when every mandatory field is there and well formed: the mount id
// and the parent id numeric, major:minor two numbers, the root and the
// mount point, the mount options, the "-" separator, then the fstype, the
// source and the super options. A truncated row and a malformed one (each
// beside a well-formed table that does not name the mount point, where
// absence would otherwise be read) are unknown: refused, never "not
// mounted", nothing unmounted, and said apart from an empty or unreadable
// table. A well-formed table without the mount point is genuine absence.
// (Each run is a few seconds under Git bash on Windows: the cases are the
// discriminating ones only.)
func TestSoakUmountRefusesATruncatedOrMalformedTable(t *testing.T) {
	bash := tableShell(t)
	script, err := filepath.Abs("../../scenarios/v3block/soak-umount.sh")
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	work, state, bin := filepath.Join(d, "work"), filepath.Join(d, "state"), filepath.Join(d, "bin")
	for _, p := range []string{work + "/mnt", state, bin} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tok := strings.Repeat("ab", 16)
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(work+"/.owner", tok)
	write(work+"/session-mount.record", "/dev/nvme7n1 259:7\n")
	write(bin+"/umount", "#!/bin/bash\necho \"$*\" >> \"$STATE/umount.calls\"\nexit 0\n")
	proc := "22 1 0:21 / /proc rw,nosuid - proc proc rw\n"
	run := func(table string, present bool) (int, string) {
		t.Helper()
		mi := filepath.Join(state, "mountinfo")
		if present {
			write(mi, table)
		} else {
			mi = filepath.Join(state, "no-such-table")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, bash, filepath.ToSlash(script), filepath.ToSlash(work), tok, filepath.ToSlash(work+"/mnt"), filepath.ToSlash(work+"/session-mount.record"), "30")
		c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STATE="+filepath.ToSlash(state), "MOUNTINFO="+filepath.ToSlash(mi))
		c.WaitDelay = 5 * time.Second
		out, err := c.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("the script did not end within 120 s: %s", out)
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), string(out)
		} else if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	calls := func() string {
		b, _ := os.ReadFile(state + "/umount.calls")
		return string(b)
	}
	for name, c := range map[string]struct {
		table   string
		present bool
		say     string
	}{
		"unreadable":            {"", false, "cannot be read"},
		"empty":                 {"", true, "empty"},
		"no super options":      {proc + "100 30 259:9 / /other rw,relatime - ext4 /dev/sdb1\n", true, "malformed"},
		"no source":             {proc + "100 30 259:9 / /other rw,relatime - ext4\n", true, "malformed"},
		"mount id not a number": {proc + "1x0 30 259:9 / /other rw,relatime - ext4 /dev/sdb1 rw\n", true, "malformed"},
		"major:minor malformed": {proc + "100 30 2599 / /other rw,relatime - ext4 /dev/sdb1 rw\n", true, "malformed"},
		"a name root on ext4":   {proc + "100 30 259:9 net:[4026532979] /other rw - ext4 /dev/sdb1 rw\n", true, "malformed"},
	} {
		code, out := run(c.table, c.present)
		if code == 0 || calls() != "" || strings.Contains(out, "not mounted") || !strings.Contains(out, c.say) {
			t.Errorf("%s: exit %d, umount calls %q, want a refusal saying %q: %s", name, code, calls(), c.say, out)
		}
	}
	code, out := run(proc+"100 30 259:9 / /other rw,relatime shared:1 - ext4 /dev/sdb1 rw\n", true)
	if code != 0 || !strings.Contains(out, "not mounted") {
		t.Fatalf("a whole table without the mount point: exit %d: %s", code, out)
	}
	// A namespace file bound by a container runtime (nsfs, root "net:[N]")
	// is a well-formed line.
	code, out = run(proc+"877 31 0:4 net:[4026532979] /run/docker/netns/d5d792931e3b rw shared:738 - nsfs nsfs rw\n", true)
	if code != 0 || !strings.Contains(out, "not mounted") {
		t.Fatalf("a table with a namespace file: exit %d: %s", code, out)
	}
}
