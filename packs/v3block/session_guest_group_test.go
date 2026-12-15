package v3block

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Review round 3, red controls: each guest command is born in a cgroup v2
// leaf of its own and ended by that leaf's cgroup.kill, the only kill.
// These run on any OS over an injected cgroup filesystem (fakeCgroups);
// the real-kernel controls are in cgroup_linux_test.go.

// The teardown path signals nothing by number: no kill(2), no
// Process.Signal or Process.Kill, no exec with a context (its kill is a
// numeric one), and no kill, pkill or pgrep command anywhere in the
// session step or the cgroup mechanism. The only kill is the write of 1 to
// a leaf's cgroup.kill, made through the held leaf.
func TestCgroupTeardownPathHasNoNumericKill(t *testing.T) {
	files := []string{"cgroup.go", "cgroup_linux.go", "cgroup_other.go", "session.go"}
	word := regexp.MustCompile(`(^|[^.\w])(kill\s+-|kill\s+\$|pkill|pgrep|killall)`)
	fset := token.NewFileSet()
	killWrite := false
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "Kill", "Signal", "Tgkill", "Tkill", "PidfdSendSignal", "CommandContext":
						t.Errorf("%s: a numeric kill path: %s", fset.Position(x.Pos()), sel.Sel.Name)
					}
				}
			case *ast.BasicLit:
				if x.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(x.Value)
				if err != nil {
					return true
				}
				if s == "cgroup.kill" {
					killWrite = true
				}
				if word.MatchString(s) {
					t.Errorf("%s: a kill command in %q", fset.Position(x.Pos()), s)
				}
			}
			return true
		})
	}
	if !killWrite {
		t.Error("no write to cgroup.kill: the teardown has no kill at all")
	}
}

// sessionFakeHost is the session's injected cgroup host with node's
// commands as its born processes' bodies (the command is the last word).
func sessionFakeHost(node *sessionNode) *fakeCgroups {
	f, _ := newFakeCgroupsStarted()
	f.run = func(ctx context.Context, argv []string) (int, string, error) {
		_, stderr, code, err := node.RunRoot(ctx, argv[len(argv)-1])
		return code, stderr, err
	}
	return f
}

// stepIs says argv runs the session step name.
func stepIs(argv []string, name string) bool {
	return strings.Contains(argv[len(argv)-1], "STEP="+name+" ")
}

func stepResult(recs []tr.HistoryRecord, name string) map[string]any {
	for _, r := range recs {
		if r.Verb == "session_step" && r.Result["name"] == name {
			return r.Result
		}
	}
	return nil
}

// Every guest command is born in a leaf of its own under the run's
// subtree (never the runner's): the leaf's path and cgroup id are in the
// command's receipt before it starts; after an ordinary exit the leaf is
// killed through its own cgroup.kill (descendants may outlive the
// command), found empty, removed, and the receipt marked ended. The step
// records the leaf with its settlement.
func TestSessionGuestIsBornInALeafAndEndedByItsKill(t *testing.T) {
	node := &sessionNode{}
	node.cg = sessionFakeHost(node)
	var receipts []string
	node.cg.fault = func(leaf string, argv []string) leafFault {
		node.cg.mu.Lock()
		defer node.cg.mu.Unlock()
		for p, b := range node.cg.files {
			var r cgroupReceipt
			if strings.HasSuffix(p, ".leaf") && json.Unmarshal(b, &r) == nil && r.Leaf == leaf && r.ID == node.cg.byPath[leaf].id {
				receipts = append(receipts, p)
			}
		}
		return leafFault{}
	}
	out, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit", "checkpoint": "none"}))
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("value %v, error %v", out, err)
	}
	d := fakeCgroupRoot + "/run.scope/r-test"
	started, kills := node.cg.started, node.cg.killed()
	if len(started) == 0 || len(receipts) != len(started) {
		t.Fatalf("%d commands started, %d with a receipt naming their leaf and its id before the start", len(started), len(receipts))
	}
	seen := map[string]bool{}
	for _, s := range started {
		leaf := strings.Fields(s)[0]
		if !strings.HasPrefix(leaf, d+"/g") || seen[leaf] {
			t.Fatalf("a command was not born in a fresh leaf of the run's subtree: %s", s)
		}
		seen[leaf] = true
	}
	if len(kills) != len(started) {
		t.Fatalf("%d leaves, %d cgroup.kill writes: %v", len(started), len(kills), kills)
	}
	for leaf := range seen {
		if _, err := node.cg.StatID(leaf); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the leaf %s was not removed", leaf)
		}
	}
	for _, p := range receipts {
		if _, err := node.cg.ReadFile(strings.TrimSuffix(p, ".leaf") + ".ended"); err != nil {
			t.Fatalf("the receipt %s is not marked ended: %v", p, err)
		}
	}
	g, _ := stepResult(recs, "edit")["group"].(map[string]any)
	if g == nil || g["state"] != "settled" || !strings.HasPrefix(fmt.Sprint(g["leaf"]), d+"/g") {
		t.Fatalf("the step's settlement is not recorded with its leaf: %v", stepResult(recs, "edit"))
	}
}

// The session refuses to start a guest unless the runner is in the run's
// D/supervisor (v3_cgroup_start moved it there): its guests would
// otherwise share no subtree the census can read.
func TestSessionRefusesWithoutTheRunsSubtree(t *testing.T) {
	node := &sessionNode{}
	node.cg = newFakeCgroups()
	node.cg.run = sessionFakeHost(node).run
	_, _, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit", "checkpoint": "none"}))
	if err == nil || !strings.Contains(err.Error(), "v3_cgroup_start") || len(node.cg.started) != 0 {
		t.Fatalf("error %v, started %v", err, node.cg.started)
	}
}

// A leaf still populated past the bound after its cgroup.kill is a run
// stop: the step is unknown, its settlement recorded as residue, and no
// later step runs.
func TestSessionLeafPopulatedPastTheBoundStopsTheRun(t *testing.T) {
	defer func(b time.Duration) { cgroupKillBound = b }(cgroupKillBound)
	cgroupKillBound = 300 * time.Millisecond
	node := &sessionNode{}
	node.cg = sessionFakeHost(node)
	node.cg.fault = func(leaf string, argv []string) leafFault { return leafFault{stuck: stepIs(argv, "build")} }
	_, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit build test", "checkpoint": "none"}))
	var stop *tr.RunStopError
	if !errors.As(err, &stop) {
		t.Fatalf("not a run stop: %v", err)
	}
	b := stepResult(recs, "build")
	g, _ := b["group"].(map[string]any)
	if b["outcome"] != tr.OutcomeUnknown || g == nil || g["state"] != "residue" {
		t.Fatalf("the build step: %v", b)
	}
	if stepResult(recs, "test") != nil {
		t.Fatal("a step ran after the run stop")
	}
}

// A receipt is a diagnostic, read without ever opening its leaf: unknown
// evidence is a run stop, never "nothing to do" (a receipt that cannot be
// read, a malformed one, one with trailing data), and so is a whole
// receipt not marked ended (a leaf left for a human). Only a receipt that
// does not exist settles as none, and one marked ended as ended. Nothing
// is ever written; the guest alive in the leaf is left as it is. An
// unreadable cgroup.events is a run stop where a held leaf is ended
// (TestSessionHeldSyncDispatchesNoCheckpointAfterAStop).
func TestCgroupUnknownEvidenceIsARunStop(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	leaf := d + "/g1-tok"
	if err := f.Mkdir(leaf); err != nil {
		t.Fatal(err)
	}
	dir, _ := f.OpenDir(leaf)
	p, err := f.Start(dir, []string{"sleep", "300"}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.end(f.root) })
	receipt := "/w/log/groups/0001-build.leaf"
	whole, _ := json.Marshal(cgroupReceipt{Leaf: leaf, ID: f.byPath[leaf].id})
	for name, c := range map[string]struct {
		body  string
		readE error
		ended bool
		state string
	}{
		"unreadable":    {string(whole), errors.New("input/output error"), false, "receipt_unreadable"},
		"no id":         {`{"leaf":"` + leaf + `"}`, nil, false, "receipt_malformed"},
		"no leaf":       {`{"id":7}`, nil, false, "receipt_malformed"},
		"not json":      {"12 34", nil, false, "receipt_malformed"},
		"cut":           {"{", nil, false, "receipt_malformed"},
		"trailing data": {string(whole) + " {}", nil, false, "receipt_malformed"},
		"not ended":     {string(whole), nil, false, "left"},
		"wrong id":      {`{"leaf":"` + leaf + `","id":1}`, nil, false, "left"},
	} {
		f.files[receipt] = []byte(c.body)
		delete(f.readE, receipt)
		if c.readE != nil {
			f.readE[receipt] = c.readE
		}
		e, err := cgroupLeftover(f, receipt)
		var stop *tr.RunStopError
		if !errors.As(err, &stop) || e.State != c.state {
			t.Errorf("%s: state %q, error %v: want a run stop, %s", name, e.State, err, c.state)
		}
	}
	delete(f.readE, receipt)
	f.files[receipt] = whole
	f.files[cgroupEnded(receipt)] = []byte("ended\n")
	if e, err := cgroupLeftover(f, receipt); err != nil || e.State != "ended" {
		t.Fatalf("ended: state %q, error %v", e.State, err)
	}
	if e, err := cgroupLeftover(f, "/w/log/groups/0002-test.leaf"); err != nil || e.State != "none" {
		t.Fatalf("no receipt: state %q, error %v", e.State, err)
	}
	if len(f.killed()) != 0 || !f.alive(p.Pid()) || f.openDirs(leaf) != 1 {
		t.Fatalf("a receipt's leaf was opened: kills %v, alive %v, open fds %d", f.killed(), f.alive(p.Pid()), f.openDirs(leaf))
	}
}

// A failed settlement and a failed history write together: the run stop
// is kept (wrapped first), the history error joined to it as context.
func TestSessionFailedHistoryWriteKeepsTheStop(t *testing.T) {
	node := &sessionNode{}
	node.cg = sessionFakeHost(node)
	node.cg.fault = func(leaf string, argv []string) leafFault {
		if !stepIs(argv, "build") {
			return leafFault{}
		}
		return leafFault{eventsUnreadable: true, onStart: func() { node.hist.Close() }}
	}
	_, _, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit build test", "checkpoint": "none"}))
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "history") || !strings.Contains(err.Error(), "cgroup.events") {
		t.Fatalf("not the run stop with the history error joined: %v", err)
	}
}

// Mode every: a checkpoint's guest sync is held while a round step's
// settlement fails (a run stop); the sync is then released and answers ok.
// No checkpoint is dispatched: the stop cancels the session and the
// dispatch checks the latched stop right before it sends.
func TestSessionHeldSyncDispatchesNoCheckpointAfterAStop(t *testing.T) {
	release, hold := make(chan struct{}), make(chan struct{})
	node := &sessionNode{block: map[string]chan struct{}{"clone": release}, syncHold: hold, syncIn: make(chan struct{}, 1)}
	node.cg = sessionFakeHost(node)
	node.cg.fault = func(leaf string, argv []string) leafFault { return leafFault{eventsUnreadable: stepIs(argv, "clone")} }
	closed := false
	t.Cleanup(func() {
		if !closed {
			close(hold)
		}
	})
	f := &sessionFakes{}
	l := sessionStart(t, node, f, sessionParams(map[string]string{"checkpoint": "every", "interval_seconds": "10", "setup_steps": "clone", "rounds": "0"}))
	l.period()
	l.tick()
	l.expect("started 1")
	select {
	case <-node.syncIn:
	case <-time.After(10 * time.Second):
		t.Fatal("the checkpoint's sync never started")
	}
	close(release)
	l.expect("stop clone")
	close(hold)
	closed = true
	l.expect("done cp1")
	var r sessionResult
	select {
	case r = <-l.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the step did not end")
	}
	var stop *tr.RunStopError
	if !errors.As(r.err, &stop) {
		t.Fatalf("not a run stop: %v", r.err)
	}
	for _, l := range sessionTrace(r.recs, true) {
		if strings.HasPrefix(l, "+snapshot") || strings.HasPrefix(l, "+retain ") {
			t.Fatalf("a dispatch after the run stop: %v", sessionTrace(r.recs, true))
		}
	}
	if s := stepResult(r.recs, "sync"); s == nil || s["outcome"] != tr.OutcomeOK {
		t.Fatalf("the held sync did not answer ok (the control would not discriminate): %v", s)
	}
}

// The start check refuses the run, with its reason, on a host without
// cgroup v2, without cgroup.kill, without a delegated write, and where the
// probe child is not born in its leaf; on a delegated cgroup v2 host it
// makes the tools leaf every later child of the runner is born in, moves
// the runner into D/supervisor, leaves D holding no process and no probe
// leaf behind, and answers D.
func TestCgroupStartCheckRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*fakeCgroups)
		want string
	}{
		"no cgroup2":         {func(f *fakeCgroups) { f.notV2 = true }, "cgroup2"},
		"no cgroup.kill":     {func(f *fakeCgroups) { f.noKill = true }, "cgroup.kill"},
		"no delegation":      {func(f *fakeCgroups) { f.mkdirE = fs.ErrPermission }, "delegat"},
		"no CLONE_INTO":      {func(f *fakeCgroups) { f.startE = errors.New("clone3: invalid argument") }, "born"},
		"born elsewhere":     {func(f *fakeCgroups) { f.escape = true }, "born"},
		"holders unreadable": {func(f *fakeCgroups) { f.holdE = errors.New("/proc/1/fd: permission denied") }, "holder"},
	} {
		f := newFakeCgroups()
		c.set(f)
		t.Cleanup(cgroupDaemonsForget)
		d, err := cgroupStart(f, time.Second)
		var stop *tr.RunStopError
		if !errors.As(err, &stop) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: D %q, error %v: want a refusal naming %q", name, d, err, c.want)
		}
		if self, _ := f.SelfCgroup(); strings.HasSuffix(self, "/supervisor") && name != "holders unreadable" {
			t.Errorf("%s: refused but the runner was moved to %s", name, self)
		}
		f.end(f.root)
	}
	f := newFakeCgroups()
	t.Cleanup(cgroupDaemonsForget)
	d, err := cgroupStart(f, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	self, _ := f.SelfCgroup()
	kids, _ := f.Children(d)
	procs, _ := f.Procs(d)
	if self != d+"/supervisor" || len(procs) != 0 || strings.Join(kids, " ") != cgroupDaemonPath()+" "+d+"/supervisor" || len(f.killed()) != 1 || f.adopted == nil {
		t.Fatalf("D %s, self %s, D's children %v, D's procs %v, kills %v, the runner's children placed %v", d, self, kids, procs, f.killed(), f.adopted != nil)
	}
	// Again (the runner already there): the same D, nothing moved.
	t.Cleanup(cgroupDaemonsForget)
	dl := cgroupDaemonPath()
	if d2, err := cgroupStart(f, time.Second); err != nil || d2 != d {
		t.Fatalf("again: D %q, error %v", d2, err)
	}
	// One daemon leaf per run: the one held is kept.
	if kids, _ := f.Children(d); cgroupDaemonPath() != dl || strings.Join(kids, " ") != dl+" "+d+"/supervisor" {
		t.Fatalf("again: the daemon leaf %q (was %q), D's children %v", cgroupDaemonPath(), dl, kids)
	}
}

// A leaf replaced (removed and made again: the same path, a new id) gets
// no write and the run stops: before the check (the path's id is not the
// receipt's), and between the check and the write (the held leaf is the
// removed one; the write through it reaches nothing new). A process in
// the new leaf survives.
func TestCgroupReplacedLeafGetsNoWrite(t *testing.T) {
	for _, between := range []bool{false, true} {
		f, d := newFakeCgroupsStarted()
		l, err := cgroupNewLeaf(f, d, "g1-tok", "/w/log/groups/0001-build.leaf")
		if err != nil {
			t.Fatal(err)
		}
		if id, err := f.StatID(l.path); err != nil || id != l.id {
			t.Fatalf("no leaf %s with the recorded id %d: %d %v", l.path, l.id, id, err)
		}
		var newcomer int
		swap := func() {
			f.replace(t, l.path)
			dir, _ := f.OpenDir(l.path)
			p, err := f.Start(dir, []string{"sleep", "300"}, "")
			if err != nil {
				t.Fatal(err)
			}
			newcomer = p.Pid()
		}
		if between {
			prev := cgroupBeforeKill
			cgroupBeforeKill = func(string) { swap() }
			t.Cleanup(func() { cgroupBeforeKill = prev })
		} else {
			swap()
		}
		e, err := l.teardown(time.Second)
		var stop *tr.RunStopError
		newID, _ := f.StatID(l.path)
		for _, k := range f.killed() {
			if k == fmt.Sprintf("%s %d", l.path, newID) {
				t.Fatalf("between %v: the new leaf got the write", between)
			}
		}
		if !errors.As(err, &stop) || !f.alive(newcomer) {
			t.Fatalf("between %v: state %q, error %v, newcomer alive %v", between, e.State, err, f.alive(newcomer))
		}
		cgroupBeforeKill = nil
		f.end(l.path)
	}
}

// The escape census: after a teardown, a process in D outside D/supervisor
// and every live run leaf, or a holder of a run mount outside them, is a
// run stop naming it; it is never signalled. The runner itself (alone in
// D/supervisor) and a live leaf's members are the run's. A holder census
// that cannot be read is unknown: a run stop.
func TestCgroupEscapeCensusNamesAndSignalsNothing(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	l, err := cgroupNewLeaf(f, d, "g1-tok", "/w/log/groups/0001-build.leaf")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := f.StatID(l.path); err != nil || id != l.id {
		t.Fatalf("no leaf %s with the recorded id %d: %d %v", l.path, l.id, id, err)
	}
	defer l.teardown(time.Second)
	f.member(l.path, 501)
	f.holders["/mnt/bench"] = []int{501, f.self}
	if err := cgroupEscapes(f, d, []string{"/mnt/bench"}); err != nil {
		t.Fatalf("the run's own processes: %v", err)
	}
	var stop *tr.RunStopError
	f.Mkdir(d + "/other")
	f.member(d+"/other", 777)
	err = cgroupEscapes(f, d, []string{"/mnt/bench"})
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "777") || !f.alive(777) || len(f.killed()) != 0 {
		t.Fatalf("a process in D outside the leaves: %v, alive %v, kills %v", err, f.alive(777), f.killed())
	}
	f.byPath[d+"/other"].pids = map[int]bool{}
	f.member(fakeCgroupRoot, 888)
	f.holders["/mnt/bench"] = append(f.holders["/mnt/bench"], 888)
	err = cgroupEscapes(f, d, []string{"/mnt/bench"})
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "888") || len(f.killed()) != 0 {
		t.Fatalf("a holder outside the leaves: %v, kills %v", err, f.killed())
	}
	f.holdE = errors.New("/proc/1/fd: permission denied")
	if err := cgroupEscapes(f, d, []string{"/mnt/bench"}); !errors.As(err, &stop) {
		t.Fatalf("an unreadable holder census: %v", err)
	}
}

// A guest that hands a process to a second cgroup (here D/other) leaves it
// out of its leaf's kill: the step's census stops the run naming it, and
// the process is not signalled.
func TestSessionGuestEscapeStopsTheRunAndKillsNothing(t *testing.T) {
	node := &sessionNode{}
	node.cg = sessionFakeHost(node)
	d := fakeCgroupRoot + "/run.scope/r-test"
	node.cg.fault = func(leaf string, argv []string) leafFault {
		if !stepIs(argv, "edit") {
			return leafFault{}
		}
		return leafFault{onStart: func() {
			node.cg.Mkdir(d + "/other")
			node.cg.member(d+"/other", 4242)
		}}
	}
	_, _, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit build", "checkpoint": "none"}))
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || !strings.Contains(err.Error(), "4242") || !node.cg.alive(4242) {
		t.Fatalf("error %v, alive %v", err, node.cg.alive(4242))
	}
	for _, k := range node.cg.killed() {
		if strings.HasPrefix(k, d+"/other") {
			t.Fatalf("the escaped process's cgroup was killed: %v", node.cg.killed())
		}
	}
}
