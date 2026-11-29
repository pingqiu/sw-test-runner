package v3block

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pingqiu/sw-test-runner/declared"
)

// sysfsRunner runs the declared commands with bash against a fake
// /sys/class/nvme (dir): a real shell, a planted sysfs. prelude runs first
// (a stub of cat, for a failure root cannot plant).
type sysfsRunner struct{ bash, dir, prelude string }

func (r sysfsRunner) Run(ctx context.Context, cmd string) (string, string, int, error) {
	c := exec.CommandContext(ctx, r.bash, "-c", r.prelude+strings.ReplaceAll(cmd, "/sys/class/nvme", filepath.ToSlash(r.dir)))
	var out, errb strings.Builder
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), errb.String(), ee.ExitCode(), nil
	}
	return out.String(), errb.String(), 0, err
}

func (r sysfsRunner) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return r.Run(ctx, cmd)
}

// inaccessible is a cat stub: reading NAME's subsysnqn fails as a lookup
// under an unsearchable parent does (EACCES), which a test run as root
// cannot plant; every other read is the real cat.
func inaccessible(name string) string {
	return `cat() { case "$1" in */` + name + `/subsysnqn) echo "cat: $1: Permission denied" >&2; return 1 ;; esac; command cat "$@"; }; `
}

// resolverCommand is one of the nvme_namespace resolver's commands
// (actions.json), its words joined as the executor joins them: a raw word as
// is, any other word expanded and shell-quoted.
func resolverCommand(t *testing.T, which string, vals map[string]string) string {
	t.Helper()
	var d struct {
		Resolvers map[string]map[string]json.RawMessage `json:"device_resolvers"`
	}
	var c struct {
		Command []json.RawMessage `json:"command"`
	}
	if err := json.Unmarshal(actionsJSON, &d); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(d.Resolvers["nvme_namespace"][which], &c); err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, w := range c.Command {
		var raw struct {
			Raw string `json:"raw"`
		}
		var s string
		if json.Unmarshal(w, &s) == nil {
			for k, v := range vals {
				s = strings.ReplaceAll(s, "{{"+k+"}}", v)
			}
			parts = append(parts, shellQuote(s))
		} else if json.Unmarshal(w, &raw) == nil {
			parts = append(parts, raw.Raw)
		}
	}
	return strings.Join(parts, " ")
}

// The resolver's commands (actions.json device_resolvers.nvme_namespace:
// scan, disconnect, readback) read every controller of the machine, other
// runs' among them. A controller is skipped only on POSITIVE absence (its
// subsysnqn read fails with ENOENT: another run's disconnect during the
// scan); any other failed read (permission, I/O) fails the command (exit 3,
// unreadable), never a skip, so absence can never be read from an error.
// This run's own controller gone leaves no device of it (absent).
func TestDeviceScanToleratesAForeignControllerThatVanished(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	const ours = "nqn.2026-11.io.seaweedfs:op-r1-v1"
	plant := func(t *testing.T, ctrls map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for name, nqn := range ctrls {
			d := filepath.Join(dir, name)
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			switch nqn {
			case "": // vanished mid-scan: the entry is listed, its files are gone
			case "unreadable": // present but not readable as a file
				if err := os.MkdirAll(filepath.Join(d, "subsysnqn"), 0o755); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(filepath.Join(d, "subsysnqn"), []byte(nqn+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(d, "ctrl_loss_tmo"), []byte("180\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if nqn == ours {
					if err := os.MkdirAll(filepath.Join(d, name+"c"+name[4:]+"n1"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		return dir
	}
	scan := func(dir, prelude string) (string, string, string) {
		return blockActions.DeviceScan(context.Background(), sysfsRunner{bash, dir, prelude}, "nvme_namespace", ours)
	}
	run := func(dir, prelude, which string) (string, string, int) {
		out, errOut, code, err := sysfsRunner{bash, dir, prelude}.Run(context.Background(), resolverCommand(t, which, map[string]string{"subsystem": ours, "files": "ctrl_loss_tmo"}))
		if err != nil {
			t.Fatal(err)
		}
		return out, errOut, code
	}
	foreignGone := map[string]string{"nvme3": ours, "nvme4": "", "nvme5": "nqn.x:other-v2"}

	// scan: a foreign controller vanished during the scan: ours is still found.
	if state, dev, why := scan(plant(t, foreignGone), ""); state != declared.DeviceOne || dev != "/dev/nvme3n1" {
		t.Fatalf("scan, a foreign controller vanished: %s %q %s", state, dev, why)
	}
	// disconnect: ours deleted, the vanished one skipped, the other run's untouched.
	dir := plant(t, foreignGone)
	if out, errOut, code := run(dir, "", "disconnect"); code != 0 || strings.TrimSpace(out) != "deleted 1" {
		t.Fatalf("disconnect, a foreign controller vanished: exit %d %q %q", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "nvme5", "delete_controller")); !os.IsNotExist(err) {
		t.Fatal("disconnect touched another run's controller")
	}
	// readback: ours read, the vanished one skipped.
	if out, errOut, code := run(plant(t, foreignGone), "", "readback"); code != 0 || out != "ctrl nvme3\nctrl_loss_tmo 180\nend\n" {
		t.Fatalf("readback, a foreign controller vanished: exit %d %q %q", code, out, errOut)
	}

	// Reds, each command: a subsysnqn that exists but cannot be read, and one
	// whose lookup is refused (EACCES), fail the command; never a skip.
	for name, c := range map[string]struct {
		ctrls   map[string]string
		prelude string
	}{
		"unreadable": {map[string]string{"nvme3": ours, "nvme4": "unreadable"}, ""},
		// The lookup refused: stat fails too (so [ -e ] is false, as for an
		// absent file) and cat answers EACCES.
		"inaccessible": {map[string]string{"nvme3": ours, "nvme4": ""}, inaccessible("nvme4")},
	} {
		if state, _, why := scan(plant(t, c.ctrls), c.prelude); state != declared.DeviceUnreadable || !strings.Contains(why, "sysfs scan exit 3") {
			t.Errorf("scan, %s: %s %s", name, state, why)
		}
		for _, which := range []string{"disconnect", "readback"} {
			if out, _, code := run(plant(t, c.ctrls), c.prelude, which); code != 3 {
				t.Errorf("%s, %s: exit %d %q, want 3", which, name, code, out)
			}
		}
	}
	// Our own controller unreadable for a lookup failure: unreadable too, never absent.
	if state, _, _ := scan(plant(t, map[string]string{"nvme3": ""}), inaccessible("nvme3")); state != declared.DeviceUnreadable {
		t.Errorf("scan, our own controller inaccessible: %s, want unreadable", state)
	}
	// Our own controller gone: absent, no device.
	if state, dev, why := scan(plant(t, map[string]string{"nvme3": "", "nvme5": "nqn.x:other-v2"}), ""); state != declared.DeviceAbsent || dev != "" {
		t.Fatalf("scan, our own controller vanished: %s %q %s, want absent", state, dev, why)
	}
}
