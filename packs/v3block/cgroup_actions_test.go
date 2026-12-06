package v3block

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// v3_cgroup_end settles what the session left: a leaf whose receipt is not
// marked ended is ended by path and id (its survivor killed, the leaf
// removed, the receipt marked); a receipt already ended is left alone. Then
// the escape census: a process in D outside the run's leaves stops the run
// naming it, never signalled; so does a receipt that cannot be read.
func TestCgroupEndSettlesLeftoverLeavesAndCensus(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	useFakeCgroups(t, f)
	left, err := cgroupNewLeaf(f, d, "g1-tok", "/w/log/groups/0001-build.leaf")
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := v3CgroupEnd(context.Background(), actx, act); err != nil {
		t.Fatal(err)
	}
	if f.alive(p.Pid()) || len(f.killed()) != 2 {
		t.Fatalf("the leftover leaf's survivor alive %v, kills %v", f.alive(p.Pid()), f.killed())
	}
	if _, err := f.ReadFile("/w/log/groups/0001-build.ended"); err != nil {
		t.Fatal("the leftover receipt is not marked ended")
	}
	var stop *tr.RunStopError
	f.Mkdir(d + "/other")
	f.member(d+"/other", 4343)
	if _, err := v3CgroupEnd(context.Background(), actx, act); !errors.As(err, &stop) || !strings.Contains(err.Error(), "4343") || !f.alive(4343) || len(f.killed()) != 2 {
		t.Fatalf("an escaped process: %v, alive %v, kills %v", err, f.alive(4343), f.killed())
	}
	f.byPath[d+"/other"].pids = map[int]bool{}
	f.readE["/w/log/groups/0002-test.leaf"] = errors.New("input/output error")
	if _, err := v3CgroupEnd(context.Background(), actx, act); !errors.As(err, &stop) {
		t.Fatalf("an unreadable receipt: %v", err)
	}
}
