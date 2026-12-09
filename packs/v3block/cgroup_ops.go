package v3block

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// Operation leaves. A typed operation's command runs detached: its launch
// call returns at once and the runner polls the command's files. In a
// cgroup run that call is born in a tool leaf, ended when the call returns,
// so the command's waiter moves itself into a leaf of its own,
// D/o<seq>-<token>, made and held by the runner before the launch
// (declared.SetOpLeaves). The leaf's life is the operation's: it is ended
// at the command's rc (after a short wait for it to empty by itself: the
// waiter on its way out is no straggler) or at the deadline (after the
// session's kill). Each end is one op_leaf_end observe record: the leaf,
// its command's launch directory, at (rc, deadline, launch), killed (the processes its cgroup.kill found:
// after the wait at rc), end_ns (the end's own time, never inside a
// completion's), its state and outcome. An end at rc never delays the
// operation's answer: it runs after it, and v3_cgroup_end waits for every
// pending end before it reports the leaves left.

// cgroupOpSettle bounds the wait, at rc, for the leaf to empty by itself.
const cgroupOpSettle = time.Second

// cgroupOpSeq numbers the run's operation leaves (D/o<seq>-<token>).
var cgroupOpSeq atomic.Uint64

// cgroupOps is the run's account of its operation leaves.
var cgroupOps struct {
	sync.Mutex
	made, ended int
	stops       []error
	// record writes one op_leaf_end (set by the start check with the run's
	// history; nil without one).
	record  func(res map[string]any) error
	pending sync.WaitGroup
}

// cgroupOpLeaves is the maker of the operation leaves below d, made at the
// run's start: the account starts at zero (one cgroup run per process at a
// time). Each leaf's end names its command's launch directory, so a
// straggler can be followed to its operation.
func cgroupOpLeaves(h cgroupOS, d string, bound time.Duration) func(launch string, reconnectWindow time.Duration) (declared.OpLeaf, error) {
	cgroupOps.Lock()
	cgroupOps.made, cgroupOps.ended, cgroupOps.stops = 0, 0, nil
	cgroupOps.Unlock()
	return func(launch string, reconnectWindow time.Duration) (declared.OpLeaf, error) {
		l, err := cgroupNewLeaf(h, d, fmt.Sprintf("o%d-%s", cgroupOpSeq.Add(1), cgroupToken()), "")
		if err != nil {
			return declared.OpLeaf{}, cgroupStop("an operation's leaf: %v: nothing launched", err)
		}
		cgroupOps.Lock()
		cgroupOps.made++
		cgroupOps.Unlock()
		var once sync.Once
		return declared.OpLeaf{Dir: l.path, End: func(at string) {
			once.Do(func() {
				if at != "rc" {
					// A fault write without a settled rc can still be blocked
					// inside the kernel after cgroup.kill.
					cgroupOpEnd(l, launch, at, max(bound, reconnectWindow))
					return
				}
				cgroupOps.pending.Add(1)
				go func() {
					defer cgroupOps.pending.Done()
					cgroupOpEnd(l, launch, at, bound)
				}()
			})
		}}, nil
	}
}

// cgroupOpEnd ends one operation leaf and records it. At rc it first waits
// up to cgroupOpSettle for the leaf to be empty (populated 0); killed counts
// the members the leaf still holds when its cgroup.kill is written.
func cgroupOpEnd(l *cgroupLeaf, launch, at string, bound time.Duration) {
	t0 := time.Now()
	if at == "rc" {
		for end := t0.Add(cgroupOpSettle); ; time.Sleep(10 * time.Millisecond) {
			ev, err := l.dir.ReadAt("cgroup.events")
			if pop, ok := cgroupPopulated(ev); err == nil && ok && !pop {
				break
			}
			if time.Now().After(end) {
				break
			}
		}
	}
	res := map[string]any{"leaf": l.path, "launch": launch, "at": at, "kill_bound_ns": bound.Nanoseconds(), "outcome": tr.OutcomeOK}
	var stops []error
	pids, perr := l.h.Procs(l.path)
	if perr != nil {
		stops = append(stops, fmt.Errorf("the operation leaf %s: its members cannot be read before its end: %v", l.path, perr))
	} else {
		res["killed"] = len(pids)
		if len(pids) > 0 {
			var who []string
			for _, p := range pids {
				who = append(who, fmt.Sprintf("%d %s", p, l.h.Describe(p)))
			}
			res["killed_procs"] = who
		}
	}
	e, err := l.teardown(bound)
	res["state"], res["end_ns"] = e.State, time.Since(t0).Nanoseconds()
	if err != nil {
		stops = append(stops, err)
	}
	if len(stops) > 0 {
		res["outcome"], res["reason"] = tr.OutcomeUnknown, errors.Join(stops...).Error()
	}
	cgroupOps.Lock()
	cgroupOps.ended++
	rec := cgroupOps.record
	cgroupOps.stops = append(cgroupOps.stops, stops...)
	cgroupOps.Unlock()
	if rec != nil {
		if err := rec(res); err != nil {
			cgroupOps.Lock()
			cgroupOps.stops = append(cgroupOps.stops, fmt.Errorf("the op_leaf_end record of %s: %w", l.path, err))
			cgroupOps.Unlock()
		}
	}
}

// cgroupOpsSettled waits (bounded) for every pending end at rc, then
// answers the run's account: leaves made and ended, and every failure of
// an end so far.
func cgroupOpsSettled(bound time.Duration) (made, ended int, stops []error) {
	done := make(chan struct{})
	go func() { cgroupOps.pending.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(bound):
		stops = append(stops, fmt.Errorf("operation leaf ends still running %v after the run's end began", bound))
	}
	cgroupOps.Lock()
	defer cgroupOps.Unlock()
	return cgroupOps.made, cgroupOps.ended, append(stops, cgroupOps.stops...)
}

// cgroupIsOpLeaf reports whether p is an operation leaf (D/o<seq>-<token>).
func cgroupIsOpLeaf(p string) bool {
	b := path.Base(p)
	i := strings.IndexByte(b, '-')
	return len(b) > 1 && b[0] == 'o' && i > 1 && cgroupDigits(b[1:i])
}

// cgroupUnplaced are the actions whose children outlive their call with no
// place in a cgroup run (they would end with the call's tool leaf), and
// why.
var cgroupUnplaced = map[string]string{
	"v3_start_blockmaster": "its blockmaster (setsid -f) outlives the call",
	"v3_start_blockvolume": "its blockvolume (setsid -f) outlives the call",
	"v3_start_blockcsi":    "its CSI driver (setsid -f) outlives the call",
	"v3_vs_attach":         "the volume set's holder (setsid &) outlives the call",
	"v3_vs_restart":        "the volume set's holder (setsid &) outlives the call",
	"v3_vs_move":           "the volume set's holder (setsid &) outlives the call",
	"v3_vs_host":           "the volume set's host helper (setsid &) outlives the call",
}

// cgroupRunPlacesEveryChild refuses, at load, a scenario that starts a
// cgroup run (v3_cgroup_start) and uses an action of cgroupUnplaced: in the
// run its children would outlive their call with no place and end with
// the call's tool leaf. A whole-scenario rule (Registry.AddScenarioCheck).
func cgroupRunPlacesEveryChild(s *tr.Scenario) []error {
	cg := false
	for _, ph := range s.Phases {
		for _, act := range ph.Actions {
			if act.Action == "v3_cgroup_start" {
				cg = true
			}
		}
	}
	if !cg {
		return nil
	}
	var errs []error
	for _, ph := range s.Phases {
		for i, act := range ph.Actions {
			if why, ok := cgroupUnplaced[act.Action]; ok {
				errs = append(errs, fmt.Errorf("scenario %q: phase %q, action %d (%s) in a cgroup run: %s with no place, so its children would outlive their call only to end with the call's tool leaf (start daemons through the ownership script's spawn)",
					s.Name, ph.Name, i, act.Action, why))
			}
		}
	}
	return errs
}

// cgroupRunUsesHostLockDirs refuses, at load, a scenario that starts a
// cgroup run (v3_cgroup_start) with lock_dirs_test_only "true" in its env
// (an -env override is applied before load). A cgroup run is launched
// under a delegated systemd scope, so every process it starts carries
// INVOCATION_ID, and blockvolume refuses --volume-lock-dir-test-only under
// systemd: each holder start would exit 2 (invalid_arguments). The run's
// holders take the host's lock directory instead.
func cgroupRunUsesHostLockDirs(s *tr.Scenario) []error {
	if strings.TrimSpace(s.Env["lock_dirs_test_only"]) != "true" {
		return nil
	}
	for _, ph := range s.Phases {
		for i, act := range ph.Actions {
			if act.Action == "v3_cgroup_start" {
				return []error{fmt.Errorf("scenario %q: phase %q, action %d starts a cgroup run with lock_dirs_test_only \"true\": the run is launched under systemd (INVOCATION_ID is set), where blockvolume refuses --volume-lock-dir-test-only, so every holder start would exit 2; set lock_dirs_test_only \"false\" (the host's lock directory)",
					s.Name, ph.Name, i)}
			}
		}
	}
	return nil
}
