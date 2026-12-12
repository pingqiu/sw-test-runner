package v3block

import (
	"strings"
	"testing"
)

// raceCgroups is the fake cgroup tree with one planted race: the first read
// of leaf's processes first makes leaf live and puts a child in it, as a
// tool leaf does when it is mkdir'd before the census reaches it, marked
// live after the census checked it, and given its child before the census
// reads its processes.
type raceCgroups struct {
	*fakeCgroups
	leaf string
	pid  int
	done bool
	// teardown: right after that read the leaf's tool also ends (kill,
	// empty, rmdir, not live), before the census looks again.
	teardown bool
}

func (r *raceCgroups) Procs(p string) ([]int, error) {
	if p == r.leaf && !r.done {
		r.done = true
		cgroupLiveSet(r.leaf, true)
		r.fakeCgroups.mu.Lock()
		r.fakeCgroups.byPath[r.leaf].pids[r.pid] = true
		r.fakeCgroups.mu.Unlock()
	}
	pids, err := r.fakeCgroups.Procs(p)
	if p == r.leaf && r.teardown && err == nil {
		r.fakeCgroups.mu.Lock()
		delete(r.fakeCgroups.byPath, r.leaf)
		r.fakeCgroups.mu.Unlock()
		cgroupLiveSet(r.leaf, false)
	}
	return pids, err
}

// The escape census names only a process in a cgroup that is not a run
// leaf when its processes are read: a child forked into a tool leaf that
// became live between the census's check of that leaf and its read of the
// leaf's processes is the run's own (seen in a 24 h soak: the census of a
// guest step's teardown named a tool leaf's child, before its exec, as an
// escape, and the run stopped). Red control: a child in a leaf that is
// never marked live is still named.
func TestCgroupEscapeCensusSparesALeafMadeLiveDuringTheCensus(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	t.Cleanup(func() { cgroupLiveClear(d) })
	leaf := d + "/t7-0123456789abcdef"
	f.add(leaf)
	r := &raceCgroups{fakeCgroups: f, leaf: leaf, pid: 4242}
	if err := cgroupEscapes(r, d, nil); err != nil {
		t.Fatalf("a child of a leaf made live during the census is named an escape: %v", err)
	}
	if !r.done {
		t.Fatal("the planted race did not run: the census never read the leaf's processes")
	}

	// The same, and the tool ends before the census looks again: its leaf
	// is gone, nothing escaped.
	f1, d1 := newFakeCgroupsStarted()
	t.Cleanup(func() { cgroupLiveClear(d1) })
	leaf1 := d1 + "/t9-0011223344556677"
	f1.add(leaf1)
	r1 := &raceCgroups{fakeCgroups: f1, leaf: leaf1, pid: 4244, teardown: true}
	if err := cgroupEscapes(r1, d1, nil); err != nil || !r1.done {
		t.Fatalf("a leaf made live and torn down during the census: named %v (race ran %v)", err, r1.done)
	}

	// Red control: a leaf never marked live, with a child, is an escape.
	f2, d2 := newFakeCgroupsStarted()
	t.Cleanup(func() { cgroupLiveClear(d2) })
	stray := d2 + "/t8-fedcba9876543210"
	f2.add(stray).pids[4343] = true
	err := cgroupEscapes(f2, d2, nil)
	if err == nil || !strings.Contains(err.Error(), "outside the run's leaves") || !strings.Contains(err.Error(), "pid 4343") {
		t.Fatalf("a child of a leaf never marked live is not named: %v", err)
	}
}
