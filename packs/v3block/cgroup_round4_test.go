package v3block

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Review round 4, red controls (any OS, over the injected cgroup
// filesystem; the kernel ones are in cgroup_linux_test.go).

// A receipt is a diagnostic only: the end of the run never opens the leaf
// it names. A receipt from another run naming an existing foreign cgroup
// with its correct id gets no write (its process lives on), and a receipt
// with trailing data is refused; both, and every live leaf of this run,
// are a run stop naming them.
func TestCgroupEndNeverOpensAReceiptsLeaf(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	useFakeCgroups(t, f)
	t.Cleanup(func() { f.end(f.root) })
	foreign := fakeCgroupRoot + "/other.scope/app"
	for _, p := range []string{fakeCgroupRoot + "/other.scope", foreign} {
		if err := f.Mkdir(p); err != nil {
			t.Fatal(err)
		}
	}
	fdir, _ := f.OpenDir(foreign)
	sentinel, err := f.Start(fdir, []string{"sleep", "300"}, "")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := f.StatID(foreign)
	b, _ := json.Marshal(cgroupReceipt{Leaf: foreign, ID: id})
	f.files["/w/log/groups/0001-build.leaf"] = b
	leaf, err := cgroupNewLeaf(f, d, "g2-tok", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cgroupLiveSet(leaf.path, false) })
	guest, err := f.Start(leaf.dir, []string{"sleep", "300"}, "")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(cgroupReceipt{Leaf: leaf.path, ID: leaf.id})
	f.files["/w/log/groups/0002-test.leaf"] = append(b, []byte(` {"leaf":"/x"}`)...)
	act := tr.Action{Action: "v3_cgroup_end", Node: "host", Params: map[string]string{"log_dir": "/w/log", "mount": "/mnt/bench"}}
	_, err = v3CgroupEnd(context.Background(), &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, act)
	if k := f.killed(); len(k) != 0 || !f.alive(sentinel.Pid()) || !f.alive(guest.Pid()) {
		t.Fatalf("a receipt's leaf was opened for effects: kills %v, foreign sentinel alive %v, guest alive %v", k, f.alive(sentinel.Pid()), f.alive(guest.Pid()))
	}
	var stop *tr.RunStopError
	if !errors.As(err, &stop) {
		t.Fatalf("not a run stop: %v", err)
	}
	for _, want := range []string{foreign, "0002-test.leaf", leaf.path} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the stop does not name %s: %v", want, err)
		}
	}
}

// A run stop is latched (the session cancelled) as soon as a guest's
// teardown fails, before its output is read and its record written: a
// checkpoint sync already held answers ok while the failing guest's
// output read is held, and no checkpoint is sent.
func TestSessionStopIsLatchedBeforeItsDiagnostics(t *testing.T) {
	release, hold := make(chan struct{}), make(chan struct{})
	node := &sessionNode{block: map[string]chan struct{}{"clone": release}, syncHold: hold, syncIn: make(chan struct{}, 1)}
	node.cg = sessionFakeHost(node)
	node.cg.fault = func(leaf string, argv []string) leafFault { return leafFault{eventsUnreadable: stepIs(argv, "clone")} }
	readIn, readGo := make(chan struct{}, 1), make(chan struct{})
	node.cg.readHold = func(p string) {
		if strings.HasSuffix(p, "-clone.out") {
			readIn <- struct{}{}
			<-readGo
		}
	}
	var closedHold, closedGo bool
	t.Cleanup(func() {
		if !closedHold {
			close(hold)
		}
		if !closedGo {
			close(readGo)
		}
	})
	l := sessionStart(t, node, &sessionFakes{}, sessionParams(map[string]string{"checkpoint": "every", "interval_seconds": "10", "setup_steps": "clone", "rounds": "0"}))
	l.period()
	l.tick()
	l.expect("started 1")
	select {
	case <-node.syncIn:
	case <-time.After(10 * time.Second):
		t.Fatal("the checkpoint's sync never started")
	}
	close(release)
	select {
	case <-readIn:
	case <-time.After(10 * time.Second):
		t.Fatal("the failing guest's output was never read")
	}
	close(hold)
	closedHold = true
	for e := ""; e != "done cp1"; {
		e = l.recv("done cp1", l.events)
	}
	close(readGo)
	closedGo = true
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
	for _, s := range sessionTrace(r.recs, true) {
		if strings.HasPrefix(s, "+snapshot") || strings.HasPrefix(s, "+retain ") {
			t.Fatalf("a dispatch while the stop's diagnostics were held: %v", sessionTrace(r.recs, true))
		}
	}
}

// The isolation proof stops at the first probe whose teardown fails: the
// second probe is never started.
func TestSessionIsolationStopsBeforeTheSecondProbe(t *testing.T) {
	node := &sessionNode{}
	node.cg = sessionFakeHost(node)
	node.cg.fault = func(leaf string, argv []string) leafFault {
		return leafFault{eventsUnreadable: stepIs(argv, "net-probe")}
	}
	_, _, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit", "checkpoint": "none"}))
	var stop *tr.RunStopError
	probes := 0
	for _, s := range node.cg.started {
		if strings.Contains(s, "STEP=net-probe ") {
			probes++
		}
	}
	if !errors.As(err, &stop) || probes != 1 {
		t.Fatalf("error %v, %d probes started", err, probes)
	}
}

// Mount presence comes from the mount table, never from device numbers: a
// bind mount of the same filesystem is mounted (its device is its
// parent's); since review round 5 its holders cannot be told apart from
// its parent filesystem's, so the census refuses it (never "no holders").
// A table that cannot be read or holds a malformed line is unknown (an
// error), never absence; a whole table without the mount point is genuine
// absence.
func TestCgroupHoldersOfASameDeviceBind(t *testing.T) {
	table := "22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw\n31 22 8:1 /srv/src /mnt/bench rw,relatime shared:1 - ext4 /dev/sda1 rw\n"
	scan := func(tab string, terr error) holderScan {
		return holderScan{
			Table: func() (string, error) { return tab, terr },
			Dev:   func(string) (uint64, error) { return 2049, nil },
			Procs: func() ([]procHold, error) {
				return []procHold{{Pid: 900, Devs: []uint64{2049}}, {Pid: 901, Devs: []uint64{2049}}}, nil
			},
		}
	}
	got, err := mountHolders(scan(table, nil), "/mnt/bench")
	var refused *holderRefusal
	if !errors.As(err, &refused) || len(got) != 0 {
		t.Fatalf("a same-device bind: holders %v, error %v; want a refusal", got, err)
	}
	for name, s := range map[string]holderScan{
		"unreadable":       scan("", errors.New("permission denied")),
		"empty":            scan("", nil),
		"no super options": scan("22 1 8:1 / / rw - ext4 /dev/sda1\n", nil),
		"mount id":         scan("2x 1 8:1 / / rw - ext4 /dev/sda1 rw\n", nil),
	} {
		if got, err := mountHolders(s, "/mnt/bench"); err == nil {
			t.Errorf("%s table: holders %v, no error", name, got)
		}
	}
	if got, err := mountHolders(scan("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n", nil), "/mnt/bench"); err != nil || len(got) != 0 {
		t.Fatalf("not mounted: holders %v, error %v", got, err)
	}
	// A namespace file bound by a container runtime (nsfs): its root is the
	// namespace's name (proc_pid_mountinfo(5) prints the dentry, "net:[N]"),
	// not a path. The table is well formed; a root that is not a path on any
	// other filesystem is still malformed.
	nsfs := "877 31 0:4 net:[4026532979] /run/docker/netns/d5d792931e3b rw shared:738 - nsfs nsfs rw\n"
	if got, err := mountHolders(scan("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n"+nsfs, nil), "/mnt/bench"); err != nil || len(got) != 0 {
		t.Fatalf("a table with a namespace file: holders %v, error %v; want not mounted", got, err)
	}
	for name, line := range map[string]string{
		"a name root on ext4":    "877 31 0:4 net:[4026532979] /run/x rw - ext4 /dev/sda1 rw\n",
		"nsfs with a name mount": "877 31 0:4 net:[4026532979] net:[1] rw - nsfs nsfs rw\n",
		"nsfs with a loose root": "877 31 0:4 net:4026532979 /run/x rw - nsfs nsfs rw\n",
	} {
		if got, err := mountHolders(scan("22 1 8:1 / / rw - ext4 /dev/sda1 rw\n"+line, nil), "/mnt/bench"); err == nil {
			t.Errorf("%s: holders %v, no error", name, got)
		}
	}
}

// A refusal after the probe child started ends it: its leaf's cgroup.kill
// through the held fd, a bounded join, the fd closed, the leaf removed.
func TestCgroupStartCheckEndsItsProbeOnRefusal(t *testing.T) {
	f := newFakeCgroups()
	f.fault = func(leaf string, argv []string) leafFault {
		return leafFault{eventsUnreadable: strings.Contains(leaf, "/probe-")}
	}
	t.Cleanup(func() { f.end(f.root) })
	t.Cleanup(cgroupDaemonsForget)
	_, err := cgroupStart(f, time.Second)
	var stop *tr.RunStopError
	if !errors.As(err, &stop) || len(f.started) != 1 {
		t.Fatalf("error %v, started %v", err, f.started)
	}
	probe := strings.Fields(f.started[0])[0]
	time.Sleep(50 * time.Millisecond)
	if procs, _ := f.Procs(probe); len(procs) != 0 {
		t.Fatalf("the probe child %v was left running", procs)
	}
	if n := f.openDirs(probe); n != 0 {
		t.Fatalf("%d held fd(s) of the probe leaf left open", n)
	}
	if _, err := f.StatID(probe); err == nil {
		t.Fatal("the probe leaf was left")
	}
}

// Empty within the bound means first seen empty before the bound passed:
// a "populated 0" first read after the bound is a run stop, as is
// "populated 1" throughout (the control).
func TestCgroupLateEmptyIsNotSettled(t *testing.T) {
	for name, lf := range map[string]leafFault{"late zero": {eventsDelay: 300 * time.Millisecond}, "always populated": {stuck: true}} {
		f, d := newFakeCgroupsStarted()
		l, err := cgroupNewLeaf(f, d, "g1-tok", "")
		if err != nil {
			t.Fatal(err)
		}
		f.byPath[l.path].fault = lf
		e, err := l.teardown(100 * time.Millisecond)
		var stop *tr.RunStopError
		if !errors.As(err, &stop) || e.State == "settled" {
			t.Errorf("%s: state %q, error %v: not a run stop", name, e.State, err)
		}
		cgroupLiveSet(l.path, false)
	}
}

// D/supervisor holds the runner alone: any other process there (one that
// migrated in, or below it), and any holder of a run mount that is neither
// in a live run leaf nor the runner itself, is a run stop naming it,
// never signalled.
func TestCgroupSupervisorHoldsOnlyTheRunner(t *testing.T) {
	f, d := newFakeCgroupsStarted()
	sup := d + "/supervisor"
	f.holders["/mnt/bench"] = []int{f.self}
	if err := cgroupEscapes(f, d, []string{"/mnt/bench"}); err != nil {
		t.Fatalf("the runner alone: %v", err)
	}
	var stop *tr.RunStopError
	f.member(sup, 555)
	if err := cgroupEscapes(f, d, nil); !errors.As(err, &stop) || !strings.Contains(err.Error(), "555") || !f.alive(555) {
		t.Fatalf("a process migrated into %s: %v", sup, err)
	}
	f.byPath[sup].pids = map[int]bool{f.self: true}
	f.Mkdir(sup + "/x")
	f.member(sup+"/x", 556)
	if err := cgroupEscapes(f, d, nil); !errors.As(err, &stop) || !strings.Contains(err.Error(), "556") {
		t.Fatalf("a process below %s: %v", sup, err)
	}
	f.byPath[sup+"/x"].pids = map[int]bool{}
	f.member(fakeCgroupRoot+"/run.scope", 557)
	f.holders["/mnt/bench"] = []int{f.self, 557}
	if err := cgroupEscapes(f, d, []string{"/mnt/bench"}); !errors.As(err, &stop) || !strings.Contains(err.Error(), "557") || len(f.killed()) != 0 {
		t.Fatalf("a holder that is neither in a live leaf nor the runner: %v, kills %v", err, f.killed())
	}
}

// While a run is live, every process the runner starts is born in a leaf:
// a guest in its own, anything else in a tool leaf of its own (childcg),
// ended once its wait returns, so D/supervisor never holds a child of the
// runner. Source census over the packages a soak or bench run executes:
// every function that makes an exec.Cmd or starts a process also places
// it (a CgroupFD of its own; in package childcg, the exec.Cmd wrapped in a
// childcg.Cmd, whose Start, Run, Output and CombinedOutput place it in a
// fresh leaf and whose waits end it, with childcg's apply setting
// UseCgroupFD); and no one starts or waits the exec.Cmd inside a
// childcg.Cmd directly (X.Cmd.Start and the like: that skips the leaf or
// its end); UseCgroupFD is never set false. The one exception is the
// custody process's owned exec (custodian_linux.go), which runs only in a
// separate single-job process. This is a syntactic census of these
// sources: it reads call sites and literals, not data flow (an exec.Cmd
// reached through a variable, an alias or reflection escapes it), so it
// guards against the plain mistake and is not a proof that no path
// bypasses a leaf.
func TestRunnerChildrenAreBornInLeaves(t *testing.T) {
	root := "../.."
	exempt := map[string]string{"custodian_linux.go": "runs only in a separate single-job custody process"}
	var files []string
	for _, dir := range []string{".", "infra", "actions", "cli", "childcg", "packs/v3block"} {
		ents, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if n := e.Name(); strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") && exempt[n] == "" {
				files = append(files, filepath.Join(root, dir, n))
			}
		}
	}
	starts := map[string]bool{"Command": true, "CommandContext": true, "StartProcess": true, "ForkExec": true}
	direct := map[string]bool{"Start": true, "Run": true, "Output": true, "CombinedOutput": true, "Wait": true}
	fset := token.NewFileSet()
	sites, applies := 0, 0
	for _, p := range files {
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		inChildcg := strings.Contains(filepath.ToSlash(p), "/childcg/")
		check := func(body *ast.BlockStmt) {
			if body == nil {
				return
			}
			var made []token.Pos
			placed := false
			ast.Inspect(body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncLit:
					return x.Body == body
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok {
							if (id.Name == "exec" || id.Name == "os" || id.Name == "syscall") && starts[sel.Sel.Name] {
								made = append(made, x.Pos())
							}
							if id.Name == "childcg" && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
								sites++ // made and placed in one call
							}
						}
						if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "Cmd" && direct[sel.Sel.Name] && !inChildcg {
							t.Errorf("%s: the exec.Cmd inside a childcg.Cmd started or waited directly: outside its leaf, or its leaf never ended", fset.Position(x.Pos()))
						}
					}
				case *ast.CompositeLit:
					if id, ok := x.Type.(*ast.Ident); ok && id.Name == "Cmd" && inChildcg {
						placed = true // childcg.Command and CommandContext: a childcg.Cmd
					}
				case *ast.KeyValueExpr:
					if k, ok := x.Key.(*ast.Ident); ok && k.Name == "UseCgroupFD" {
						placed = true
						if v, ok := x.Value.(*ast.Ident); ok && v.Name == "false" {
							t.Errorf("%s: UseCgroupFD set false: a process started outside a leaf", fset.Position(x.Pos()))
						}
					}
				case *ast.AssignStmt:
					for i, l := range x.Lhs {
						sel, ok := l.(*ast.SelectorExpr)
						if !ok || sel.Sel.Name != "UseCgroupFD" {
							continue
						}
						if i < len(x.Rhs) {
							if v, ok := x.Rhs[i].(*ast.Ident); ok && v.Name == "false" {
								t.Errorf("%s: UseCgroupFD set false: a process started outside a leaf", fset.Position(x.Pos()))
							}
						}
						if inChildcg {
							applies++
						}
					}
				}
				return true
			})
			sites += len(made)
			if len(made) > 0 && !placed {
				for _, m := range made {
					t.Errorf("%s: a process started outside a leaf", fset.Position(m))
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				check(x.Body)
			case *ast.FuncLit:
				check(x.Body)
			}
			return true
		})
	}
	if sites < 10 {
		t.Fatalf("the census found only %d process starts: it reads the wrong sources", sites)
	}
	if applies == 0 {
		t.Fatal("package childcg never sets UseCgroupFD: its commands are not placed in their leaves")
	}
}
