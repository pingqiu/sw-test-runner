package v3block

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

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
