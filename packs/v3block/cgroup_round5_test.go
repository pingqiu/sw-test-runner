package v3block

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Review round 5, controls on any OS, over the injected cgroup filesystem
// and holder scan (the kernel twins are in cgroup_linux_test.go).

// toolFakes is a started run on the fake host whose tools (argv[0] "tool")
// exit 0 once release is closed; every other process runs until killed.
func toolFakes(t *testing.T) (*fakeCgroups, string, chan struct{}) {
	t.Helper()
	f := newFakeCgroups()
	release := make(chan struct{})
	f.run = func(ctx context.Context, argv []string) (int, string, error) {
		if argv[0] == "tool" {
			select {
			case <-release:
				return 0, "", nil
			case <-ctx.Done():
			}
		} else {
			<-ctx.Done()
		}
		return -1, "", errors.New("signal: killed")
	}
	t.Cleanup(cgroupDaemonsForget)
	d, err := cgroupStart(f, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		f.end(f.root)
		cgroupLiveClear(d)
	})
	return f, d, release
}

// waitTool joins a tool's wait (it exits once released).
func waitTool(t *testing.T, p cgroupProc) {
	t.Helper()
	done := make(chan struct{})
	go func() { _, _ = p.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the tool did not exit")
	}
}

// Finding 1 (a): a process migrated into a live tool leaf is the run's: it
// dies with that leaf's end, when the tool's wait returns.
func TestCgroupToolLeafEndsAMigratedProcess(t *testing.T) {
	f, d, release := toolFakes(t)
	p, leaf, end, err := f.tool([]string{"tool"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(leaf, d+"/") || leaf == d+"/"+cgroupSupervisor {
		t.Fatalf("the tool was born in %s, not a leaf of D %s", leaf, d)
	}
	other := fakeCgroupRoot + "/other.scope"
	if err := f.Mkdir(other); err != nil {
		t.Fatal(err)
	}
	od, _ := f.OpenDir(other)
	m, err := f.Start(od, []string{"sleep", "300"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.migrate(m.Pid(), leaf); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitTool(t, p)
	if err := end(); err != nil {
		t.Fatalf("the tool's end: %v", err)
	}
	if f.alive(m.Pid()) {
		cg, _ := f.CgroupOf(m.Pid())
		t.Fatalf("the process migrated into the tool's leaf %s survived the tool's end (in %s)", leaf, cg)
	}
	if _, err := f.StatID(leaf); err == nil {
		t.Fatalf("the tool's leaf %s is still there after its end", leaf)
	}
}

// Finding 1 (b), the legitimate twin: a tool's own child (born in the
// tool's leaf) is killed at the tool's end, the end settles, the leaf is
// removed and the census after it is clean: the run continues.
func TestCgroupToolLeafEndsItsToolsChild(t *testing.T) {
	f, d, release := toolFakes(t)
	p, leaf, end, err := f.tool([]string{"tool"})
	if err != nil {
		t.Fatal(err)
	}
	ld, err := f.OpenDir(leaf)
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.Start(ld, []string{"sleep", "300"}, "")
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	waitTool(t, p)
	if err := end(); err != nil {
		t.Fatalf("the tool's end: %v", err)
	}
	if f.alive(child.Pid()) {
		t.Fatalf("the tool's own child survived the tool's end")
	}
	if _, err := f.StatID(leaf); err == nil {
		t.Fatalf("the tool's leaf %s is still there after its end", leaf)
	}
	if err := cgroupEscapes(f, d, nil); err != nil {
		t.Fatalf("the census after the tool's end: %v", err)
	}
}

// Finding 1 (c): a tool leaf still live at the run's end is a run stop
// naming it, like any live leaf.
func TestCgroupToolLeafLiveAtTheEndIsAStop(t *testing.T) {
	f, _, release := toolFakes(t)
	useFakeCgroups(t, f)
	defer close(release)
	_, leaf, _, err := f.tool([]string{"tool"})
	if err != nil {
		t.Fatal(err)
	}
	act := tr.Action{Action: "v3_cgroup_end", Node: "host", Params: map[string]string{"log_dir": "/w/log", "mount": "/mnt/bench"}}
	_, err = v3CgroupEnd(context.Background(), &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, act)
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), leaf) {
		t.Fatalf("a tool leaf %s live at the run's end: %v, not a run stop naming it", leaf, err)
	}
}

// linuxDev is a device number as the kernel's makedev encodes it.
func linuxDev(major, minor uint64) uint64 {
	return (minor & 0xff) | ((major & 0xfff) << 8) | ((minor &^ 0xff) << 12) | ((major &^ 0xfff) << 32)
}

// Finding 2: holder identity is the filesystem (st_dev), not the mount
// object. A holder in a copied mount namespace (its mount id is not in
// this table) is named; a second alias of the run's filesystem in the
// table, a run mount that shares its filesystem with /, and a run mount
// whose st_dev is not its table row's device are refused, never "no
// holders".
func TestCgroupHoldersByFilesystem(t *testing.T) {
	root, bench := linuxDev(8, 1), linuxDev(259, 3)
	base := "22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n40 22 259:3 / /mnt/bench rw,relatime - xfs /dev/nvme0n1 rw\n"
	scan := func(table string, devs map[string]uint64, procs ...procHold) holderScan {
		return holderScan{
			Table: func() (string, error) { return table, nil },
			Dev: func(p string) (uint64, error) {
				if d, ok := devs[p]; ok {
					return d, nil
				}
				return 0, fmt.Errorf("stat %s: no such file or directory", p)
			},
			Procs: func() ([]procHold, error) { return procs, nil },
		}
	}
	devs := map[string]uint64{"/": root, "/mnt/bench": bench}
	got, err := mountHolders(scan(base, devs,
		holdOf(900, []int{77}, []uint64{bench}), // its copy of the mount, in another namespace
		holdOf(901, []int{22}, []uint64{root}),
		holdOf(902, []int{40}, []uint64{bench}),
	), "/mnt/bench")
	if err != nil || !slices.Equal(got, []int{900, 902}) {
		t.Errorf("a holder in a copied mount namespace: holders %v, error %v; want [900 902]", got, err)
	}
	for name, s := range map[string]holderScan{
		"a second alias in the table": scan(base+"41 22 259:3 / /srv/alias rw,relatime - xfs /dev/nvme0n1 rw\n", devs,
			holdOf(903, []int{41}, []uint64{bench})),
		"shared with /": scan("22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n31 22 8:1 /srv/src /mnt/bench rw,relatime shared:1 - ext4 /dev/sda1 rw\n",
			map[string]uint64{"/": root, "/mnt/bench": root}, holdOf(904, []int{22}, []uint64{root})),
		"st_dev not the table's": scan(base, map[string]uint64{"/": root, "/mnt/bench": linuxDev(0, 77)},
			holdOf(905, []int{40}, []uint64{bench})),
	} {
		got, err := mountHolders(s, "/mnt/bench")
		if err == nil || !strings.Contains(err.Error(), "refuse") {
			t.Errorf("%s: holders %v, error %v; want a refusal", name, got, err)
		}
	}
	if got, err := mountHolders(scan("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n", devs), "/mnt/bench"); err != nil || len(got) != 0 {
		t.Fatalf("not mounted: holders %v, error %v", got, err)
	}
}

// Finding 3: the run's end without its subtree (the runner's cgroup
// unreadable, or the runner outside a D/supervisor) skipped every census
// it owes: a run stop, never ok.
func TestCgroupEndStopsWithoutItsSubtree(t *testing.T) {
	act := tr.Action{Action: "v3_cgroup_end", Node: "host", Params: map[string]string{"log_dir": "/w/log", "mount": "/mnt/bench"}}
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	unreadable, d := newFakeCgroupsStarted()
	unreadable.byPath[d+"/supervisor"].pids = map[int]bool{}
	for name, f := range map[string]*fakeCgroups{"unreadable": unreadable, "outside D/supervisor": newFakeCgroups()} {
		useFakeCgroups(t, f)
		v, err := v3CgroupEnd(context.Background(), actx, act)
		var stop *tr.RunStopError
		if !errors.As(err, &stop) {
			t.Errorf("%s: value %v, error %v: not a run stop", name, v, err)
		}
	}
}

// Finding 4: a mount path that is not absolute is refused (typed), never
// read as "no mount there, no holder": in the run's end and in the holder
// census.
func TestCgroupEndRefusesARelativeMount(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	cgroupLiveClear(d) // live leaves another control left in the same fake D
	useFakeCgroups(t, f)
	act := tr.Action{Action: "v3_cgroup_end", Node: "host", Params: map[string]string{"log_dir": "/w/log", "mount": "./mnt/bench"}}
	v, err := v3CgroupEnd(context.Background(), &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, act)
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("the run's end with a relative mount: value %v, error %v", v, err)
	}
	s := holderScan{
		Table: func() (string, error) {
			return "22 1 8:1 / / rw - ext4 /dev/sda1 rw\n40 22 259:3 / /w/mnt/bench rw - xfs /dev/nvme0n1 rw\n", nil
		},
		Dev:   func(string) (uint64, error) { return linuxDev(259, 3), nil },
		Procs: func() ([]procHold, error) { return []procHold{holdOf(900, []int{40}, []uint64{linuxDev(259, 3)})}, nil },
	}
	if got, err := mountHolders(s, "mnt/bench"); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("the holders of a relative mount: %v, error %v", got, err)
	}
}

// Finding 5, the unreadable-holder twin: a holder census that cannot read
// a process (its error names the pid) stays unknown: a run stop for
// unknown evidence, never a positive detection of that pid.
func TestCgroupUnreadableHolderStaysUnknown(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	f.holdE = fmt.Errorf("pid 4242: open /proc/4242/fd: permission denied")
	err := cgroupEscapes(f, d, []string{"/mnt/bench"})
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "cannot be read") || strings.Contains(err.Error(), "outside the run's leaves") {
		t.Fatalf("an unreadable holder: %v; want a stop for unknown evidence", err)
	}
}

// holdOf is one process's holdings as the holder census reads them: the
// mount ids and the devices of its files.
func holdOf(pid int, mntIDs []int, devs []uint64) procHold {
	return procHold{Pid: pid, Devs: devs}
}
