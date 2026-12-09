package v3block

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/declared"
)

// fakeCgroups is an injected cgroup v2 filesystem for the tests that run
// on any OS: cgroups by path, each with its id (a new one at every mkdir,
// as the kernel's inode), its member pids, and the fake processes born in
// it. A held directory (cgroupDir) keeps the cgroup it was opened on, as a
// directory fd does: once that cgroup is removed, every openat through it
// fails and reaches nothing new. Writing "1" to cgroup.kill ends every
// fake process of the cgroup and its descendants (their context ends);
// cgroup.events reads "populated 1" while any member is left.
type fakeCgroups struct {
	mu      sync.Mutex
	root    string
	notV2   bool  // statfs of root is not cgroup2
	noKill  bool  // no cgroup.kill file (a kernel before 5.14)
	mkdirE  error // every mkdir fails (no delegated write)
	startE  error // every start fails (no CLONE_INTO_CGROUP)
	escape  bool  // a born process is not in its leaf (a wrong start)
	nextID  uint64
	nextPid int
	byPath  map[string]*fakeCG
	files   map[string][]byte
	readE   map[string]error // ReadFile errors by path
	holders map[string][]int // Holders answers by mount
	holdE   error
	self    int // the runner's pid
	// run is a born process's body: it ends when its context does (a kill)
	// unless it ignores it; its answer is the process's exit.
	run func(ctx context.Context, argv []string) (code int, stderr string, err error)
	// fault, when set, is asked at every start: the leaf's faults.
	fault func(leaf string, argv []string) leafFault
	// kills records every cgroup.kill write: the cgroup's path and id.
	kills []string
	// started records every start: the leaf's path and the argv's last word.
	started []string
	// readHold, when set, runs at the start of every ReadFile (outside the lock): a test holds a read there.
	readHold func(p string)
	// dirs are every held directory opened, in order.
	dirs []*fakeDir
	// adopted makes the leaf every later child of the runner is born in (Adopt).
	adopted func() (cgroupDir, func() error, error)
}

// tool starts argv the way the runner starts a child that is not a guest
// (through what Adopt was given) and answers the process, the leaf it was
// born in, and its end: what the runner does once that child's wait
// returns (nothing, when the runner does nothing then).
func (f *fakeCgroups) tool(argv []string) (cgroupProc, string, func() error, error) {
	f.mu.Lock()
	mk := f.adopted
	f.mu.Unlock()
	if mk == nil {
		return nil, "", nil, errors.New("nothing adopted")
	}
	dir, end, err := mk()
	if err != nil {
		return nil, "", nil, err
	}
	p, err := f.Start(dir, argv, "")
	if err != nil {
		return nil, "", nil, errors.Join(err, end())
	}
	return p, dir.(*fakeDir).c.path, end, nil
}

// migrate moves the fake process pid into the cgroup at to (a write of
// its pid to that cgroup's cgroup.procs by a privileged process).
func (f *fakeCgroups) migrate(pid int, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	dst := f.byPath[to]
	if dst == nil {
		return fs.ErrNotExist
	}
	for _, c := range f.byPath {
		if p := c.procs[pid]; p != nil {
			delete(c.procs, pid)
			dst.procs[pid] = p
			return nil
		}
	}
	return errors.New("no such process")
}

// cgroupLiveClear forgets every live leaf below d (a test's cleanup).
func cgroupLiveClear(d string) {
	cgroupLive.Lock()
	defer cgroupLive.Unlock()
	for p := range cgroupLive.m {
		if strings.HasPrefix(p, d+"/") {
			delete(cgroupLive.m, p)
		}
	}
}

// cgroupDaemonsForget drops a test run's daemon leaf (its held fd closed)
// and its name from the environment, so no later test's child is pointed
// at it. Registered before each cgroupStart of a test.
func cgroupDaemonsForget() {
	cgroupDaemons.Lock()
	if cgroupDaemons.l != nil {
		cgroupDaemons.l.dir.Close()
		cgroupLiveSet(cgroupDaemons.l.path, false)
		cgroupDaemons.l = nil
	}
	cgroupDaemons.Unlock()
	os.Unsetenv(cgroupDaemonEnv)
	// The operation leaves' maker and account are the run's too.
	declared.SetOpLeaves(nil)
	cgroupOps.Lock()
	cgroupOps.record, cgroupOps.stops = nil, nil
	cgroupOps.Unlock()
}

// leafFault is one leaf's injected fault.
type leafFault struct {
	eventsUnreadable bool          // cgroup.events cannot be read
	eventsDelay      time.Duration // every cgroup.events read answers this late
	stuck            bool          // populated stays 1 after a kill (past any bound)
	killE            error
	onStart          func() // runs right after the start
}

type fakeCG struct {
	path    string
	id      uint64
	removed bool
	pids    map[int]bool
	procs   map[int]*fakeProc
	fault   leafFault
}

type fakeProc struct {
	pid    int
	cancel context.CancelFunc
	done   chan struct{}
	code   int
	stderr string
	err    error
}

const fakeCgroupRoot = "/sys/fs/cgroup"

// newFakeCgroups is a cgroup v2 tree with the runner (pid 100) in
// ROOT/run.scope, delegated (mkdir works below it).
func newFakeCgroups() *fakeCgroups {
	f := &fakeCgroups{root: fakeCgroupRoot, nextID: 1000, nextPid: 1000, byPath: map[string]*fakeCG{}, files: map[string][]byte{},
		readE: map[string]error{}, holders: map[string][]int{}, self: 100}
	f.add(fakeCgroupRoot)
	f.add(fakeCgroupRoot + "/run.scope").pids[f.self] = true
	f.run = func(ctx context.Context, argv []string) (int, string, error) {
		<-ctx.Done()
		return -1, "", errors.New("signal: killed")
	}
	return f
}

// started in D: the runner already in D/supervisor (as v3_cgroup_start leaves it).
func newFakeCgroupsStarted() (*fakeCgroups, string) {
	f := newFakeCgroups()
	d := fakeCgroupRoot + "/run.scope/r-test"
	f.add(d)
	f.add(d + "/supervisor")
	f.byPath[fakeCgroupRoot+"/run.scope"].pids = map[int]bool{}
	f.byPath[d+"/supervisor"].pids[f.self] = true
	return f, d
}

func (f *fakeCgroups) add(p string) *fakeCG {
	f.nextID++
	c := &fakeCG{path: p, id: f.nextID, pids: map[int]bool{}, procs: map[int]*fakeProc{}}
	f.byPath[p] = c
	return c
}

func (f *fakeCgroups) Root() string { return f.root }

func (f *fakeCgroups) IsCgroup2(root string) error {
	if f.notV2 || root != f.root {
		return fmt.Errorf("statfs %s: magic 0x9123683e is not cgroup2 (0x63677270)", root)
	}
	return nil
}

func (f *fakeCgroups) SelfCgroup() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for p, c := range f.byPath {
		if c.pids[f.self] {
			return p, nil
		}
	}
	return "", errors.New("/proc/self/cgroup: no 0:: line")
}

func (f *fakeCgroups) Mkdir(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mkdirE != nil {
		return &fs.PathError{Op: "mkdir", Path: p, Err: f.mkdirE}
	}
	if f.byPath[p] != nil {
		return &fs.PathError{Op: "mkdir", Path: p, Err: fs.ErrExist}
	}
	if f.byPath[path.Dir(p)] == nil {
		return &fs.PathError{Op: "mkdir", Path: p, Err: fs.ErrNotExist}
	}
	f.add(p)
	return nil
}

func (f *fakeCgroups) Rmdir(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.byPath[p]
	if c == nil {
		return &fs.PathError{Op: "rmdir", Path: p, Err: fs.ErrNotExist}
	}
	if f.populatedLocked(c) || len(f.childrenLocked(p)) > 0 {
		return &fs.PathError{Op: "rmdir", Path: p, Err: errors.New("device or resource busy")}
	}
	c.removed = true
	delete(f.byPath, p)
	return nil
}

func (f *fakeCgroups) populatedLocked(c *fakeCG) bool {
	if c.fault.stuck {
		return true
	}
	if len(c.pids) > 0 || len(c.procs) > 0 {
		return true
	}
	for _, ch := range f.childrenLocked(c.path) {
		if f.populatedLocked(f.byPath[ch]) {
			return true
		}
	}
	return false
}

func (f *fakeCgroups) childrenLocked(p string) []string {
	var out []string
	for q := range f.byPath {
		if path.Dir(q) == p && q != p {
			out = append(out, q)
		}
	}
	sort.Strings(out)
	return out
}

// replace removes the cgroup at p (it must be empty) and makes a new one
// there: the same name, a new id.
func (f *fakeCgroups) replace(t *testing.T, p string) {
	t.Helper()
	if err := f.Rmdir(p); err != nil {
		t.Fatal(err)
	}
	if err := f.Mkdir(p); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeCgroups) OpenDir(p string) (cgroupDir, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.byPath[p]
	if c == nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	d := &fakeDir{f: f, c: c}
	f.dirs = append(f.dirs, d)
	return d, nil
}

func (f *fakeCgroups) StatID(p string) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.byPath[p]
	if c == nil {
		return 0, &fs.PathError{Op: "stat", Path: p, Err: fs.ErrNotExist}
	}
	return c.id, nil
}

func (f *fakeCgroups) Start(d cgroupDir, argv []string, out string) (cgroupProc, error) {
	fd := d.(*fakeDir)
	c := fd.c
	var lf leafFault
	if f.fault != nil {
		lf = f.fault(c.path, argv)
	}
	f.mu.Lock()
	if f.startE != nil {
		f.mu.Unlock()
		return nil, f.startE
	}
	if c.removed {
		f.mu.Unlock()
		return nil, &fs.PathError{Op: "clone3", Path: c.path, Err: fs.ErrNotExist}
	}
	if f.fault != nil {
		c.fault = lf
	}
	f.nextPid++
	ctx, cancel := context.WithCancel(context.Background())
	p := &fakeProc{pid: f.nextPid, cancel: cancel, done: make(chan struct{})}
	home := c
	if f.escape {
		home = f.byPath[f.root]
	}
	home.procs[p.pid] = p
	f.started = append(f.started, c.path+" "+argv[len(argv)-1])
	run, onStart := f.run, c.fault.onStart
	f.mu.Unlock()
	go func() {
		code, stderr, err := run(ctx, argv)
		f.mu.Lock()
		p.code, p.stderr, p.err = code, stderr, err
		for _, cg := range f.allLocked() {
			delete(cg.procs, p.pid)
		}
		if out != "" && stderr != "" {
			f.files[out] = []byte(stderr)
		}
		f.mu.Unlock()
		close(p.done)
	}()
	if onStart != nil {
		onStart()
	}
	return p, nil
}

func (f *fakeCgroups) allLocked() []*fakeCG {
	var out []*fakeCG
	for _, c := range f.byPath {
		out = append(out, c)
	}
	return out
}

func (f *fakeCgroups) Procs(p string) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.byPath[p]
	if c == nil {
		return nil, &fs.PathError{Op: "open", Path: p + "/cgroup.procs", Err: fs.ErrNotExist}
	}
	var out []int
	for pid := range c.pids {
		out = append(out, pid)
	}
	for pid := range c.procs {
		out = append(out, pid)
	}
	sort.Ints(out)
	return out, nil
}

func (f *fakeCgroups) Children(p string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byPath[p] == nil {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	return f.childrenLocked(p), nil
}

func (f *fakeCgroups) CgroupOf(pid int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for p, c := range f.byPath {
		if c.pids[pid] || c.procs[pid] != nil {
			return p, nil
		}
	}
	return "", &fs.PathError{Op: "open", Path: "/proc/" + strconv.Itoa(pid) + "/cgroup", Err: fs.ErrNotExist}
}

func (f *fakeCgroups) Describe(pid int) string { return "fake-" + strconv.Itoa(pid) }

func (f *fakeCgroups) Holders(mount string) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.holdE != nil {
		return nil, f.holdE
	}
	return append([]int{}, f.holders[mount]...), nil
}

func (f *fakeCgroups) WriteFile(p string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[p] = append([]byte{}, data...)
	return nil
}

func (f *fakeCgroups) ReadFile(p string) ([]byte, error) {
	if f.readHold != nil {
		f.readHold(p)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.readE[p]; e != nil {
		return nil, e
	}
	b, ok := f.files[p]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	return append([]byte{}, b...), nil
}

func (f *fakeCgroups) Receipts(dir string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e := f.readE[dir]; e != nil {
		return nil, e
	}
	var out []string
	for p := range f.files {
		if path.Dir(p) == dir && strings.HasSuffix(p, ".leaf") {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeCgroups) Adopt(mk func() (cgroupDir, func() error, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adopted = mk
	return nil
}

func (f *fakeCgroups) IsRoot() bool { return true }
func (f *fakeCgroups) Pid() int     { return f.self }

// member puts a static pid (a process the test does not run) in the cgroup at p.
func (f *fakeCgroups) member(p string, pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byPath[p].pids[pid] = true
}

func (f *fakeCgroups) killed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.kills...)
}

func (f *fakeCgroups) alive(pid int) bool {
	_, err := f.CgroupOf(pid)
	return err == nil
}

type fakeDir struct {
	f      *fakeCgroups
	c      *fakeCG
	closed bool
}

func (d *fakeDir) ID() (uint64, error) { return d.c.id, nil }

func (d *fakeDir) WriteAt(name, data string) error {
	f := d.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if d.c.removed {
		return &fs.PathError{Op: "openat", Path: d.c.path + "/" + name, Err: fs.ErrNotExist}
	}
	switch name {
	case "cgroup.kill":
		if f.noKill {
			return &fs.PathError{Op: "openat", Path: d.c.path + "/" + name, Err: fs.ErrNotExist}
		}
		if d.c.fault.killE != nil {
			return d.c.fault.killE
		}
		if strings.TrimSpace(data) != "1" {
			return errors.New("invalid argument")
		}
		f.kills = append(f.kills, fmt.Sprintf("%s %d", d.c.path, d.c.id))
		f.killLocked(d.c.path)
		return nil
	case "cgroup.procs":
		pid, err := strconv.Atoi(strings.TrimSpace(data))
		if err != nil {
			return errors.New("invalid argument")
		}
		for _, c := range f.byPath {
			if c.pids[pid] {
				delete(c.pids, pid)
				d.c.pids[pid] = true
				return nil
			}
		}
		return errors.New("no such process")
	}
	return &fs.PathError{Op: "openat", Path: d.c.path + "/" + name, Err: fs.ErrPermission}
}

// end ends every fake process of the cgroup at p and below (a test's cleanup).
func (f *fakeCgroups) end(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killLocked(p)
}

func (f *fakeCgroups) killLocked(p string) {
	for q, c := range f.byPath {
		if q == p || strings.HasPrefix(q, p+"/") {
			for _, pr := range c.procs {
				pr.cancel()
			}
		}
	}
}

func (d *fakeDir) ReadAt(name string) (string, error) {
	f := d.f
	f.mu.Lock()
	delay := d.c.fault.eventsDelay
	f.mu.Unlock()
	if delay > 0 && name == "cgroup.events" {
		time.Sleep(delay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if d.c.removed {
		return "", &fs.PathError{Op: "openat", Path: d.c.path + "/" + name, Err: fs.ErrNotExist}
	}
	if name != "cgroup.events" {
		return "", &fs.PathError{Op: "openat", Path: d.c.path + "/" + name, Err: fs.ErrNotExist}
	}
	if d.c.fault.eventsUnreadable {
		return "", &fs.PathError{Op: "read", Path: d.c.path + "/cgroup.events", Err: errors.New("input/output error")}
	}
	n := 0
	if f.populatedLocked(d.c) {
		n = 1
	}
	return fmt.Sprintf("populated %d\nfrozen 0\n", n), nil
}

func (d *fakeDir) Close() error {
	d.f.mu.Lock()
	defer d.f.mu.Unlock()
	d.closed = true
	return nil
}

// openDirs are the held directories of the cgroup path p not closed.
func (f *fakeCgroups) openDirs(p string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, d := range f.dirs {
		if d.c.path == p && !d.closed {
			n++
		}
	}
	return n
}

func (p *fakeProc) Pid() int { return p.pid }

func (p *fakeProc) Wait() (int, error) {
	<-p.done
	return p.code, p.err
}

// useFakeCgroups installs f as the run's cgroup host for the test.
func useFakeCgroups(t *testing.T, f *fakeCgroups) {
	t.Helper()
	prev := cgroupHost
	cgroupHost = f
	t.Cleanup(func() { cgroupHost = prev })
}
