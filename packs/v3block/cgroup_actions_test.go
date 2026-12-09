package v3block

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

func TestCgroupFaultOperationDeadlineCleanupUsesReconnectWindow(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	makeLeaf := cgroupOpLeaves(f, d, cgroupKillBound)
	var got []int64
	cgroupOps.Lock()
	cgroupOps.record = func(res map[string]any) error {
		got = append(got, res["kill_bound_ns"].(int64))
		return nil
	}
	cgroupOps.Unlock()
	t.Cleanup(cgroupDaemonsForget)
	for _, tc := range []struct {
		at     string
		window time.Duration
	}{{"deadline", 180 * time.Second}, {"launch", 60 * time.Second}, {"deadline", 0}} {
		leaf, err := makeLeaf("/w/runner-io/fault", tc.window)
		if err != nil {
			t.Fatal(err)
		}
		leaf.End(tc.at)
		if cgroupIsLive(leaf.Dir) {
			t.Fatalf("cleanup returned with leaf %s live", leaf.Dir)
		}
	}
	want := []int64{180e9, 60e9, 10e9}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("cleanup bounds %v, want %v", got, want)
	}
}

// v3_cgroup_end opens nothing for effects: a leaf whose receipt is not
// marked ended, and a guest leaf still live in this runner, are a run stop
// naming them, their processes left as they are; a receipt marked ended is
// fine. Then the escape census: a process in D outside the run's leaves
// stops the run naming it, never signalled; so does a receipt that cannot
// be read.
func TestCgroupEndSettlesLeftoverLeavesAndCensus(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	useFakeCgroups(t, f)
	left, err := cgroupNewLeaf(f, d, "g1-tok", "/w/log/groups/0001-build.leaf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cgroupLiveSet(left.path, false) })
	p, err := f.Start(left.dir, []string{"sleep", "300"}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.end(f.root) })
	done, err := cgroupNewLeaf(f, d, "g2-tok", "/w/log/groups/0002-test.leaf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := done.teardown(time.Second); err != nil {
		t.Fatal(err)
	}
	act := tr.Action{Action: "v3_cgroup_end", Node: "host", Params: map[string]string{"log_dir": "/w/log", "mount": "/mnt/bench"}}
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	var stop *tr.RunStopError
	_, err = v3CgroupEnd(context.Background(), actx, act)
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), left.path) || strings.Contains(err.Error(), "0002-test") {
		t.Fatalf("the leftover leaf: %v", err)
	}
	if !f.alive(p.Pid()) || len(f.killed()) != 1 {
		t.Fatalf("the leftover leaf was opened: alive %v, kills %v", f.alive(p.Pid()), f.killed())
	}
	// The leftover gone (a human ended it): the end is clean.
	f.end(left.path)
	if _, err := left.teardown(time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := v3CgroupEnd(context.Background(), actx, act); err != nil {
		t.Fatal(err)
	}
	f.Mkdir(d + "/other")
	f.member(d+"/other", 4343)
	if _, err := v3CgroupEnd(context.Background(), actx, act); !errors.As(err, &stop) || !strings.Contains(err.Error(), "4343") || !f.alive(4343) {
		t.Fatalf("an escaped process: %v, alive %v", err, f.alive(4343))
	}
	f.byPath[d+"/other"].pids = map[int]bool{}
	f.readE["/w/log/groups/0002-test.leaf"] = errors.New("input/output error")
	if _, err := v3CgroupEnd(context.Background(), actx, act); !errors.As(err, &stop) {
		t.Fatalf("an unreadable receipt: %v", err)
	}
}

// The run's daemon leaf is live through v3_cgroup_end (the guest leaves'
// end, before the teardown): it is not a leftover there, and its members
// are not escapes. v3_cgroup_daemons_end ends it after the teardown (empty:
// ok, the leaf removed and no longer named); a second end finds none, a
// run stop. A guest command's environment never names it.
func TestCgroupDaemonLeafLivesThroughTheGuestLeavesEnd(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	useFakeCgroups(t, f)
	t.Cleanup(cgroupDaemonsForget)
	dl, err := cgroupNewLeaf(f, d, "daemons-tok", "")
	if err != nil {
		t.Fatal(err)
	}
	cgroupDaemons.Lock()
	cgroupDaemons.l = dl
	cgroupDaemons.Unlock()
	t.Setenv(cgroupDaemonEnv, dl.path)
	for _, kv := range cgroupGuestEnv() {
		if strings.HasPrefix(kv, cgroupDaemonEnv+"=") {
			t.Fatalf("a guest's environment names the daemon leaf: %s", kv)
		}
	}
	f.member(dl.path, 4242)
	act := tr.Action{Action: "v3_cgroup_end", Node: "host", Params: map[string]string{"log_dir": "/w/log", "mount": "/mnt/bench"}}
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, err := v3CgroupEnd(context.Background(), actx, act); err != nil {
		t.Fatalf("the guest leaves' end with the daemon leaf live and a daemon in it: %v", err)
	}
	f.byPath[dl.path].pids = map[int]bool{} // the ownership teardown stopped it
	end := tr.Action{Action: "v3_cgroup_daemons_end", Node: "host"}
	if _, err := v3CgroupDaemonsEnd(context.Background(), actx, end); err != nil {
		t.Fatalf("the daemon leaf's end, empty: %v", err)
	}
	if cgroupIsLive(dl.path) || cgroupDaemonPath() != "" || os.Getenv(cgroupDaemonEnv) != "" {
		t.Fatalf("the daemon leaf is still live or named after its end")
	}
	var stop *tr.RunStopError
	if _, err := v3CgroupDaemonsEnd(context.Background(), actx, end); !errors.As(err, &stop) || !strings.Contains(err.Error(), "no daemon leaf") {
		t.Fatalf("a second end: %v, want a run stop", err)
	}
}

// The start check's cgroup_start record names the run's daemon leaf: the
// soak verdict's V4 then requires that leaf's end (cgroup_daemons_end) ok,
// empty and of that leaf, and reads a history whose start names none as a
// runner before the daemon leaf.
func TestCgroupStartRecordNamesTheDaemonLeaf(t *testing.T) {
	f := newFakeCgroups()
	useFakeCgroups(t, f)
	t.Cleanup(cgroupDaemonsForget)
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, err := v3CgroupStart(context.Background(), actx, tr.Action{Action: "v3_cgroup_start", Node: "host"}); err != nil {
		t.Fatal(err)
	}
	h.Close()
	var named string
	for _, r := range records(t, p) {
		if r.Verb == "cgroup_start" {
			named, _ = r.Result["daemon_leaf"].(string)
		}
	}
	if dl := cgroupDaemonPath(); named == "" || named != dl {
		t.Fatalf("cgroup_start names the daemon leaf %q, the run holds %q", named, dl)
	}
}

// A runner started from an environment that already names a daemon leaf
// (a shell under another run, a stale export) trusts none of it: the pack's
// registration, before any step, clears the variable; only the run's own
// start check sets it.
func TestRegisterPackClearsAnInheritedDaemonLeaf(t *testing.T) {
	t.Setenv(cgroupDaemonEnv, "/sys/fs/cgroup/other.scope/r-x/daemons-0123456789abcdef")
	RegisterPack(tr.NewRegistry())
	if v, ok := os.LookupEnv(cgroupDaemonEnv); ok {
		t.Fatalf("an inherited %s survives the pack's registration: %q", cgroupDaemonEnv, v)
	}
}
