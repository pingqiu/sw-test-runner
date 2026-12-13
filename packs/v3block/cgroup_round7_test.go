package v3block

import (
	"errors"
	"path"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Review round 7: a start check that refuses after it created the run's
// subtree D (and moved the runner into D/supervisor) still names that D
// beside its refusal, so its caller can end and remove what was made; a
// refusal before anything was made names none. Here the caller is a
// test-style cleanup over the fake host: the runner moved back, D's
// processes ended, D's cgroups removed, leaving nothing below the
// runner's cgroup. Cleanup targets come from the answer, never from a scan.
func TestCgroupStartRefusalNamesTheSubtreeItMade(t *testing.T) {
	f := newFakeCgroups()
	t.Cleanup(func() { f.end(f.root) })
	f.holdE = errors.New("/proc/1/fd: permission denied") // the last step: after D is made and the runner moved
	t.Cleanup(cgroupDaemonsForget)
	d, err := cgroupStart(f, time.Second)
	var stop *tr.RunStopError
	if !errors.As(err, &stop) {
		t.Fatalf("not a refusal: D %q, error %v", d, err)
	}
	t.Cleanup(func() { cgroupLiveClear(d) })
	scope := fakeCgroupRoot + "/run.scope"
	if d == "" || path.Dir(d) != scope || !strings.HasPrefix(path.Base(d), "r-") {
		t.Fatalf("the refusal after D was made names D %q: its subtree is lost to its caller", d)
	}
	// The caller's cleanup, from the answer alone.
	sd, err := f.OpenDir(scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := sd.WriteAt("cgroup.procs", "100"); err != nil {
		t.Fatal(err)
	}
	f.end(d)
	kids, _ := f.Children(d)
	for _, k := range kids {
		if err := f.Rmdir(k); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Rmdir(d); err != nil {
		t.Fatal(err)
	}
	if left, _ := f.Children(scope); len(left) != 0 {
		t.Fatalf("left below the runner's cgroup: %v", left)
	}
	// A refusal before anything is made names no D.
	g := newFakeCgroups()
	g.notV2 = true
	t.Cleanup(cgroupDaemonsForget)
	if d, err := cgroupStart(g, time.Second); err == nil || d != "" {
		t.Fatalf("a refusal before any subtree: D %q, error %v", d, err)
	}
}
