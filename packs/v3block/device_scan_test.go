package v3block

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pingqiu/sw-test-runner/declared"
)

// sysfsRunner runs the declared commands with bash against a fake
// /sys/class/nvme (dir): a real shell, a planted sysfs.
type sysfsRunner struct{ bash, dir string }

func (r sysfsRunner) Run(ctx context.Context, cmd string) (string, string, int, error) {
	c := exec.CommandContext(ctx, r.bash, "-c", strings.ReplaceAll(cmd, "/sys/class/nvme", filepath.ToSlash(r.dir)))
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

// The device scan (actions.json device_resolvers.nvme_namespace.scan) reads
// every controller of the machine, other runs' among them. A controller that
// vanishes during the scan (another run's disconnect: its subsysnqn is gone)
// is skipped, and the scan still finds this run's device; a controller whose
// subsysnqn exists but cannot be read still makes the scan unreadable; this
// run's own controller gone leaves no device of it (never a device found).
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
				if nqn == ours {
					if err := os.MkdirAll(filepath.Join(d, name+"c"+name[4:]+"n1"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		return dir
	}
	scan := func(dir string) (string, string, string) {
		return blockActions.DeviceScan(context.Background(), sysfsRunner{bash, dir}, "nvme_namespace", ours)
	}
	// A foreign controller vanished during the scan: ours is still found.
	if state, dev, why := scan(plant(t, map[string]string{"nvme3": ours, "nvme4": "", "nvme5": "nqn.x:other-v2"})); state != declared.DeviceOne || dev != "/dev/nvme3n1" {
		t.Fatalf("a foreign controller vanished: %s %q %s", state, dev, why)
	}
	// Red: a controller whose subsysnqn exists but cannot be read is no skip.
	if state, _, why := scan(plant(t, map[string]string{"nvme3": ours, "nvme4": "unreadable"})); state != declared.DeviceUnreadable || !strings.Contains(why, "sysfs scan exit 3") {
		t.Fatalf("an unreadable controller: %s %s", state, why)
	}
	// Red: our own controller gone is never a device found.
	if state, dev, why := scan(plant(t, map[string]string{"nvme3": "", "nvme5": "nqn.x:other-v2"})); state == declared.DeviceOne {
		t.Fatalf("our own controller vanished, and a device was found: %s %q %s", state, dev, why)
	}
}
