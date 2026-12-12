package v3block

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

func TestStormControllerSweepDisconnectsConnectingControllers(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	for _, tc := range []struct {
		name      string
		mode      string
		wantClean bool
	}{
		{"cut short without the sweep", "", false},
		{"cut short with the sweep", "disconnect", true},
		{"kernel leaves a controller", "disconnect", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := testkit.NewFixture(t)
			root := fx.Dir()
			prefix := vsControllerPrefix(root + "/vol")
			set := vsSet{
				Volumes: []vsVolume{{NQN: prefix + "v001"}},
				Spares:  []vsVolume{{NQN: prefix + "vr001"}}, // no PID
			}
			other := prefix + "nested-prefix-spare"
			for name, nqn := range map[string]string{
				"nvme1": set.Volumes[0].NQN,
				"nvme2": set.Spares[0].NQN,
				"nvme3": other,
			} {
				dir := filepath.Join(root, name)
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				for file, content := range map[string]string{"subsysnqn": nqn + "\n", "state": "connecting\n", "delete_controller": ""} {
					if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			// Emulate only what sysfs does on a write. There are no holders, saved
			// PIDs or namespace files. The production scan and prefix match still run.
			const fixture = `import glob,os,sys,time
fake_root,removal=sys.argv[1:3]
del sys.argv[1:3]
real_open,real_write,real_listdir=os.open,os.write,os.listdir
os.listdir=lambda p: [] if p=="/proc" else real_listdir(p)
glob.glob=lambda p: [os.path.join(fake_root,n,"subsysnqn") for n in real_listdir(fake_root) if n.startswith("nvme")]
def open_attr(p,*a,**k):
    return real_open(fake_root if p=="/sys/class/nvme" else p,*a,**k)
def write_attr(fd,data):
    n=real_write(fd,data)
    path=os.readlink("/proc/self/fd/%s" % fd)
    if removal=="remove" and path.startswith(fake_root+"/") and path.endswith("/delete_controller"):
        directory=os.path.dirname(path)
        for leaf in real_listdir(directory): os.unlink(os.path.join(directory,leaf))
        os.rmdir(directory)
    return n
os.open,os.write=open_attr,write_attr
ticks=iter((0,5))
time.monotonic=lambda: next(ticks)
`
			removal := "keep"
			if tc.wantClean {
				removal = "remove"
			}
			args := []string{"-I", "-c", fixture + hostAbsenceSweep, root, removal, "/owned/blockvolume", prefix}
			if tc.mode != "" {
				args = append(args, tc.mode)
				args = append(args, set.controllerNQNs()...)
			}
			out, err := runChildErr(t, fx, py, args, nil)
			var census struct {
				NQNs         []string
				Disconnected []struct{ Controller, NQN string }
				Errors       []string
			}
			if jsonErr := json.Unmarshal([]byte(out), &census); jsonErr != nil {
				t.Fatalf("invalid census, run error %v: %v: %s", err, jsonErr, out)
			}
			if (err == nil) != tc.wantClean || (len(census.NQNs) == 0) != tc.wantClean || len(census.Errors) != 0 {
				t.Fatalf("clean=%v: %v: %s", tc.wantClean, err, out)
			}
			if tc.mode != "" && len(census.Disconnected) != 2 {
				t.Fatalf("want two disconnect writes: %s", out)
			}
			if got, err := os.ReadFile(filepath.Join(root, "nvme3", "delete_controller")); err != nil || len(got) != 0 {
				t.Fatalf("another run's controller was touched: %q, %v", got, err)
			}
		})
	}
}
