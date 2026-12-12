package v3block

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// The run's guest commands live in cgroup v2 leaves: the one mechanism by
// which the runner owns and ends them.
//
//   - The run owns a subtree D below the runner's own cgroup (found from
//     /proc/self/cgroup, delegated to the run's user, for example by
//     systemd-run --wait -p Delegate=yes -p User=<user>; as root also
//     systemd-run --scope -p Delegate=yes). It enables no controller: the
//     cgroups are used for membership and kill only. At its start the
//     runner moves itself into D/supervisor (v3_cgroup_start), so D holds
//     no process of its own.
//   - Each guest command gets a fresh leaf D/g<seq>-<token>. The runner
//     holds the leaf's directory open from its mkdir to its teardown and
//     records the leaf's path and cgroup id (the directory's inode, read
//     by fstat of the held fd) in the command's receipt before anything
//     starts. The command is born in the leaf (clone3 with
//     CLONE_INTO_CGROUP through the held fd): every descendant inherits
//     it, and a reparenting to init or a subreaper does not move it out.
//   - Teardown (the command's exit, or its context's end): the held leaf's
//     id is the recorded one and its path still names that cgroup; then 1
//     is written to cgroup.kill through the held fd (the kernel kills
//     every member, SIGKILL), cgroup.events is read through it until
//     "populated 0" within the bound measured from that write, and the
//     leaf is removed. A replaced directory leaves the fd on the removed
//     cgroup, where the write reaches nothing new; cgroup ids are 64-bit
//     and not reused.
//   - Nothing is signalled by number, by name or through a process table.
//     A pid is read only to name a process in a run stop.
//   - Ownership: a process is the run's if and only if it is a member of a
//     leaf this runner process created and still holds by fd (the fd and
//     the cgroup id read at mkdir), or the runner itself. Every other
//     child the runner starts while the run is live is born in a fresh
//     tool leaf of its own, D/t<seq>-<token> (childcg), held and ended as
//     a guest leaf is once its wait returns, so D/supervisor holds the
//     runner alone. A tool leaf is a run leaf: no leaf is exempt. The kill
//     path touches only a held leaf, never a path read back from a receipt:
//     a receipt is a diagnostic. Failed cleanup is a run stop: an
//     unreadable cgroup.events, a leaf missing or replaced, an unwritable
//     cgroup.kill, or a leaf not seen empty within the bound.
//   - The daemon leaf: a process a step starts to outlive the step (a
//     daemon of the ownership script, m0-own.sh spawn, or its claim
//     holder) cannot stay in the step's tool leaf, which ends with the
//     step. The start check makes one more leaf, D/daemons-<token>, held
//     and counted live as every leaf is, and names it to the runner's
//     children in SWT_DAEMON_CGROUP (never to a guest command). The
//     ownership script moves the shell that starts such a process into
//     it first, so the process is born there. It is ended after the
//     run's ownership teardown (v3_cgroup_daemons_end): seen empty within
//     the bound, else its members are named (a run stop) and the leaf's
//     cgroup.kill ends them; then it is removed. The variable is cleared
//     when the pack registers, before any step: a leaf named by the
//     runner's own parent is never used. A process a root guest moves
//     into the daemon leaf passes every census until that end, where it
//     is named: found, late.
//   - Leftovers (a receipt not marked ended, a live leaf at the run's end,
//     after a runner restart) are never opened for effects: a run stop
//     naming each, for a human.
//   - The escape census, after each teardown and at the run's end: a
//     process in D that is neither the runner (in D/supervisor) nor in a
//     live run leaf, or a holder of a run mount that is neither, is a run
//     stop naming it (a guest can hand a process to another manager that
//     cgroup.kill never reaches, or move it into D/supervisor). It is never
//     signalled. Mount presence comes from the mount table, read in full
//     and well formed; a holder is a process holding a file on the run
//     mount's filesystem (its st_dev), whatever mount or mount namespace it
//     reaches it through; a run mount that shares its filesystem with a
//     mount that is not the run's is refused (holders unknown).

// cgroupOS is the host the mechanism runs on: the cgroup v2 filesystem,
// the runner's own cgroup, a process born in a leaf, and the process table
// read only to name a process. Unit tests inject it (cgroupHost).
type cgroupOS interface {
	// Root is the cgroup v2 mount, /sys/fs/cgroup.
	Root() string
	// IsCgroup2 is nil when the filesystem at root is cgroup v2 (statfs
	// magic CGROUP2_SUPER_MAGIC), else the reason it is not.
	IsCgroup2(root string) error
	// SelfCgroup is the runner's cgroup, Root plus the path of the 0:: line of /proc/self/cgroup.
	SelfCgroup() (string, error)
	Mkdir(path string) error
	Rmdir(path string) error
	// OpenDir opens and holds the cgroup directory at path (an fd).
	OpenDir(path string) (cgroupDir, error)
	// StatID is the cgroup id (inode) the path names now.
	StatID(path string) (uint64, error)
	// Start starts argv born in dir (CLONE_INTO_CGROUP through its fd), its
	// input /dev/null, its output and error into the file out.
	Start(dir cgroupDir, argv []string, out string) (cgroupProc, error)
	// Procs are the pids of the cgroup at path (its cgroup.procs).
	Procs(path string) ([]int, error)
	// Children are the child cgroups of the cgroup at path.
	Children(path string) ([]string, error)
	// CgroupOf is pid's cgroup (Root plus its 0:: line): read to classify and name it only.
	CgroupOf(pid int) (string, error)
	// Describe names pid for a record (its command line), "" when gone.
	Describe(pid int) string
	// Holders are the processes that hold the filesystem mounted at mount
	// (a working directory, a root, an executable, an open file or a
	// mapping on its device), none when mount is not a mount point; an
	// error when any process's holdings cannot be read, and a refusal
	// (holderRefusal) when mount is not an absolute path or its filesystem
	// is not its own (mountHolders).
	Holders(mount string) ([]int, error)
	// WriteFile and ReadFile are the runner's receipts; Receipts lists the
	// receipts (*.leaf) in a directory, none when it does not exist.
	WriteFile(path string, data []byte) error
	ReadFile(path string) ([]byte, error)
	Receipts(dir string) ([]string, error)
	// Adopt makes every later child the runner starts (not a guest: those
	// are born in their own leaves) born in a fresh leaf from mk: the held
	// leaf it is born in, and that leaf's end, called once its wait returns.
	Adopt(mk func() (cgroupDir, func() error, error)) error
	// IsRoot says the runner runs as root (guests run through sudo -n otherwise).
	IsRoot() bool
	// Pid is the runner's own pid.
	Pid() int
}

// cgroupDir is a held cgroup directory: its identity and its files, each
// opened through the held fd (openat), never by path again.
type cgroupDir interface {
	ID() (uint64, error)
	WriteAt(name, data string) error
	ReadAt(name string) (string, error)
	Close() error
}

// cgroupProc is a process born in a leaf: its pid (to name it only) and its wait.
type cgroupProc interface {
	Pid() int
	Wait() (int, error)
}

// cgroupHost is the run's cgroup host (cgroup_linux.go; other systems refuse).
var cgroupHost cgroupOS = newCgroupHost()

// cgroupBeforeKill, when set (tests only), runs between a teardown's
// identity check and its cgroup.kill write.
var cgroupBeforeKill func(leaf string)

// cgroupKillBoundSeconds bounds a leaf's emptying after its cgroup.kill
// write: the kernel kills every member at once, so a leaf still populated
// past it holds a member the kill did not end (a run stop).
const cgroupKillBoundSeconds = 10

var cgroupKillBound = cgroupKillBoundSeconds * time.Second

// cgroupSupervisor is the runner's own cgroup below D.
const cgroupSupervisor = "supervisor"

// cgroupReceipt is a guest command's receipt: its leaf and the leaf's
// cgroup id, written before the command starts. Its end is a second file
// (cgroupEnded) written after the leaf is removed.
type cgroupReceipt struct {
	Leaf string `json:"leaf"`
	ID   uint64 `json:"id"`
}

// cgroupEnded is the end marker of the receipt at receipt (base.leaf: base.ended).
func cgroupEnded(receipt string) string {
	return strings.TrimSuffix(receipt, ".leaf") + ".ended"
}

// cgroupEnd is what one leaf's teardown found and did. State: settled
// (killed, seen empty within the bound, removed), none (no receipt: no
// leaf was created), ended (already settled), or the failure: left (a
// receipt not marked ended), receipt_unreadable, receipt_malformed,
// missing, replaced, kill_failed, events_unreadable, residue (populated at
// the bound), late (first seen empty after the bound), rmdir_failed,
// end_unrecorded.
type cgroupEnd struct {
	Leaf    string `json:"leaf"`
	ID      uint64 `json:"id"`
	Receipt string `json:"receipt"`
	State   string `json:"state"`
	// EmptyAfterMs: from the cgroup.kill write to populated 0.
	EmptyAfterMs *int64 `json:"empty_after_ms,omitempty"`
}

// cgroupLive are the run's live leaves (created, not yet removed), by path:
// the escape census's "run leaves".
var cgroupLive = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

func cgroupLiveSet(p string, on bool) {
	cgroupLive.Lock()
	defer cgroupLive.Unlock()
	if on {
		cgroupLive.m[p] = true
	} else {
		delete(cgroupLive.m, p)
	}
}

func cgroupIsLive(p string) bool {
	cgroupLive.Lock()
	defer cgroupLive.Unlock()
	return cgroupLive.m[p]
}

// cgroupDaemonEnv names the run's daemon leaf (its path) to the runner's
// children, which the ownership script reads (m0-own.sh daemon_leaf).
const cgroupDaemonEnv = "SWT_DAEMON_CGROUP"

// cgroupDaemons is the run's daemon leaf, held from the start check to
// v3_cgroup_daemons_end.
var cgroupDaemons struct {
	sync.Mutex
	l *cgroupLeaf
}

// cgroupDaemonPath is the daemon leaf's path, "" when the run holds none.
func cgroupDaemonPath() string {
	cgroupDaemons.Lock()
	defer cgroupDaemons.Unlock()
	if cgroupDaemons.l == nil {
		return ""
	}
	return cgroupDaemons.l.path
}

// cgroupGuestEnv is the environment a guest command starts with: the
// runner's, without the daemon leaf's name (a guest is ended with its own
// leaf; nothing points it at a leaf that outlives it).
func cgroupGuestEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, cgroupDaemonEnv+"=") {
			out = append(out, kv)
		}
	}
	return out
}

// cgroupToolSeq numbers the run's tool leaves (D/t<seq>-<token>).
var cgroupToolSeq atomic.Uint64

// cgroupToolLeaves is the maker of the tool leaves below d (cgroupOS.Adopt):
// each child of the runner that is not a guest gets a fresh leaf, made,
// held and counted live as a guest leaf is; its end is the leaf's
// teardown (cgroup.kill through the held fd, populated 0 within bound from
// that write, the leaf removed), once. A failed end is a run stop, and the
// leaf stays live: the run's end names it.
func cgroupToolLeaves(h cgroupOS, d string, bound time.Duration) func() (cgroupDir, func() error, error) {
	return func() (cgroupDir, func() error, error) {
		l, err := cgroupNewLeaf(h, d, fmt.Sprintf("t%d-%s", cgroupToolSeq.Add(1), cgroupToken()), "")
		if err != nil {
			return nil, nil, cgroupStop("a tool's leaf: %v: nothing started", err)
		}
		var once sync.Once
		var stop error
		return l.dir, func() error {
			once.Do(func() { _, stop = l.teardown(bound) })
			return stop
		}, nil
	}
}

// cgroupLiveBelow are the live leaves below d, guest and tool alike.
func cgroupLiveBelow(d string) []string {
	cgroupLive.Lock()
	defer cgroupLive.Unlock()
	var out []string
	for p := range cgroupLive.m {
		if strings.HasPrefix(p, d+"/") {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// cgroupToken is a fresh token for leaf names (16 hex digits).
func cgroupToken() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

func cgroupStop(format string, a ...any) error {
	return &tr.RunStopError{Err: fmt.Errorf(format, a...)}
}

// cgroupLeaf is one guest command's leaf, held from its mkdir to its teardown.
type cgroupLeaf struct {
	h       cgroupOS
	path    string
	receipt string
	id      uint64
	dir     cgroupDir
}

// cgroupNewLeaf makes the leaf d/name, holds it, reads its id through the
// held fd and writes the receipt (when receipt is not ""), then counts it
// among the run's live leaves. Nothing is started; on any failure the
// (empty) leaf is removed again.
func cgroupNewLeaf(h cgroupOS, d, name, receipt string) (*cgroupLeaf, error) {
	p := d + "/" + name
	if err := h.Mkdir(p); err != nil {
		return nil, fmt.Errorf("the leaf %s: %w", p, err)
	}
	dir, err := h.OpenDir(p)
	if err != nil {
		_ = h.Rmdir(p)
		return nil, fmt.Errorf("the leaf %s: %w", p, err)
	}
	id, err := dir.ID()
	if err == nil && id == 0 {
		err = errors.New("cgroup id 0")
	}
	if err != nil {
		dir.Close()
		_ = h.Rmdir(p)
		return nil, fmt.Errorf("the leaf %s: its id: %w", p, err)
	}
	if receipt != "" {
		b, _ := json.Marshal(cgroupReceipt{Leaf: p, ID: id})
		if err := h.WriteFile(receipt, append(b, '\n')); err != nil {
			dir.Close()
			_ = h.Rmdir(p)
			return nil, fmt.Errorf("the leaf %s: its receipt: %w", p, err)
		}
	}
	cgroupLiveSet(p, true)
	return &cgroupLeaf{h: h, path: p, receipt: receipt, id: id, dir: dir}, nil
}

// teardown ends the leaf (kill), then closes its held fd.
func (l *cgroupLeaf) teardown(bound time.Duration) (cgroupEnd, error) {
	defer l.dir.Close()
	return l.kill(bound)
}

// kill ends the leaf through its held fd, which it leaves open: its held
// fd's id and its path's id are the recorded one (else nothing is written:
// a run stop), then cgroupKill.
func (l *cgroupLeaf) kill(bound time.Duration) (cgroupEnd, error) {
	e := cgroupEnd{Leaf: l.path, ID: l.id, Receipt: l.receipt}
	if id, err := l.dir.ID(); err != nil || id != l.id {
		e.State = "replaced"
		return e, cgroupStop("the leaf %s: the held fd's cgroup id %d is not the recorded %d (%v): nothing written", l.path, id, l.id, err)
	}
	if id, err := l.h.StatID(l.path); err != nil || id != l.id {
		e.State = "replaced"
		if errors.Is(err, fs.ErrNotExist) {
			e.State = "missing"
		}
		return e, cgroupStop("the leaf %s: its path names cgroup id %d, not the recorded %d (%v): missing or replaced, nothing written", l.path, id, l.id, err)
	}
	return cgroupKill(l.h, l.dir, e, bound)
}

// cgroupKill writes 1 to the held leaf's cgroup.kill (the only kill), reads
// its cgroup.events through the held fd until populated 0 within bound
// from that write (a read that answers after the bound settles nothing,
// whatever it says), removes the leaf and marks the receipt ended. Any step
// that fails is a run stop.
func cgroupKill(h cgroupOS, dir cgroupDir, e cgroupEnd, bound time.Duration) (cgroupEnd, error) {
	if cgroupBeforeKill != nil {
		cgroupBeforeKill(e.Leaf)
	}
	if err := dir.WriteAt("cgroup.kill", "1"); err != nil {
		e.State = "kill_failed"
		return e, cgroupStop("the leaf %s (id %d): the cgroup.kill write: %v: its members may still run", e.Leaf, e.ID, err)
	}
	wrote := time.Now()
	pause := 5 * time.Millisecond
	for {
		ev, err := dir.ReadAt("cgroup.events")
		el := time.Since(wrote)
		populated, ok := cgroupPopulated(ev)
		if err != nil || !ok {
			e.State = "events_unreadable"
			return e, cgroupStop("the leaf %s (id %d): cgroup.events unreadable after its kill (%v %q): its members unknown", e.Leaf, e.ID, err, firstLine(ev))
		}
		if el > bound {
			e.State = "residue"
			if !populated {
				e.State = "late"
				return e, cgroupStop("the leaf %s (id %d): first seen empty %v after its cgroup.kill, past the bound %v", e.Leaf, e.ID, el, bound)
			}
			return e, cgroupStop("the leaf %s (id %d): still populated %v after its cgroup.kill", e.Leaf, e.ID, bound)
		}
		if !populated {
			ms := el.Milliseconds()
			e.EmptyAfterMs = &ms
			break
		}
		time.Sleep(pause)
		pause = min(2*pause, 100*time.Millisecond)
	}
	if id, err := h.StatID(e.Leaf); err != nil || id != e.ID {
		e.State = "replaced"
		return e, cgroupStop("the leaf %s: emptied, but its path now names cgroup id %d, not %d (%v): replaced, not removed", e.Leaf, id, e.ID, err)
	}
	if err := h.Rmdir(e.Leaf); err != nil {
		e.State = "rmdir_failed"
		return e, cgroupStop("the leaf %s (id %d): empty, but its removal failed: %v", e.Leaf, e.ID, err)
	}
	cgroupLiveSet(e.Leaf, false)
	if e.Receipt != "" {
		if err := h.WriteFile(cgroupEnded(e.Receipt), []byte("ended\n")); err != nil {
			e.State = "end_unrecorded"
			return e, cgroupStop("the leaf %s (id %d): ended and removed, but its receipt's end could not be written: %v", e.Leaf, e.ID, err)
		}
	}
	e.State = "settled"
	return e, nil
}

// cgroupPopulated reads cgroup.events: its populated line, 0 or 1; ok
// false when there is none or it is not one of those.
func cgroupPopulated(ev string) (populated, ok bool) {
	for _, l := range strings.Split(ev, "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && f[0] == "populated" {
			switch f[1] {
			case "0":
				return false, true
			case "1":
				return true, true
			}
			return false, false
		}
	}
	return false, false
}

// cgroupLeftover reads a receipt as a diagnostic: it never opens the leaf
// it names. No receipt: none (no leaf was created). A whole receipt
// (exactly one JSON object, no trailing data, an absolute clean leaf path
// and a cgroup id) with its end marker: ended. Anything else is a run stop
// naming it: a receipt that cannot be read or is malformed, and a leaf
// created and not marked ended (left for a human: a runner restart, or a
// teardown that failed).
func cgroupLeftover(h cgroupOS, receipt string) (cgroupEnd, error) {
	e := cgroupEnd{Receipt: receipt}
	b, err := h.ReadFile(receipt)
	if errors.Is(err, fs.ErrNotExist) {
		e.State = "none"
		return e, nil
	}
	if err != nil {
		e.State = "receipt_unreadable"
		return e, cgroupStop("the receipt %s cannot be read (%v): its leaf unknown, never opened", receipt, err)
	}
	var r cgroupReceipt
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	err = dec.Decode(&r)
	if err == nil {
		var more json.RawMessage
		if e2 := dec.Decode(&more); e2 != io.EOF {
			err = fmt.Errorf("trailing data after the receipt (%v)", e2)
		}
	}
	if err != nil || r.ID == 0 || !strings.HasPrefix(r.Leaf, "/") || path.Clean(r.Leaf) != r.Leaf {
		e.State = "receipt_malformed"
		return e, cgroupStop("the receipt %s is malformed (%q, %v): its leaf unknown, never opened", receipt, firstLine(string(b)), err)
	}
	e.Leaf, e.ID = r.Leaf, r.ID
	if _, err := h.ReadFile(cgroupEnded(receipt)); err == nil {
		e.State = "ended"
		return e, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		e.State = "receipt_unreadable"
		return e, cgroupStop("the receipt %s: its end marker cannot be read (%v): never opened", receipt, err)
	}
	e.State = "left"
	return e, cgroupStop("the leaf %s (id %d) of the receipt %s is not marked ended: left for a human, never opened by the run's end", r.Leaf, r.ID, receipt)
}

// cgroupEscapes is the escape census over D and the run's mounts: every
// process in D that is neither the runner itself (its pid, read to know
// itself only, in D/supervisor) nor in a live run leaf, and every holder of
// a mount that is neither, is named in a run stop. Nothing is signalled. A
// cgroup or holder census that cannot be read is unknown: a run stop.
func cgroupEscapes(h cgroupOS, d string, mounts []string) error {
	sup := d + "/" + cgroupSupervisor
	self := h.Pid()
	ours := func(cg string) bool {
		for p := cg; strings.HasPrefix(p, d+"/"); p = path.Dir(p) {
			if cgroupIsLive(p) {
				return true
			}
		}
		return false
	}
	var found []string
	var walk func(p string) error
	walk = func(p string) error {
		if ours(p) {
			return nil
		}
		pids, err := h.Procs(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed meanwhile (a leaf's teardown)
		}
		if err != nil {
			return fmt.Errorf("the processes of %s: %w", p, err)
		}
		if len(pids) > 0 && p != sup {
			// A run leaf is made (mkdir), then marked live, then given its
			// child: one made live between the check above and this read
			// holds the run's own child. Look again: live now is ours; gone
			// now was torn down (a leaf is removed only empty); still there
			// and not live is a cgroup the run does not hold.
			if ours(p) {
				return nil
			}
			again, err := h.Procs(p)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("the processes of %s: %w", p, err)
			}
			if ours(p) {
				return nil
			}
			pids = again
		}
		for _, pid := range pids {
			if p == sup && pid == self {
				continue // the runner
			}
			found = append(found, fmt.Sprintf("pid %d in %s (%s)", pid, p, h.Describe(pid)))
		}
		kids, err := h.Children(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("the cgroups below %s: %w", p, err)
		}
		for _, k := range kids {
			if err := walk(k); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(d); err != nil {
		return cgroupStop("the escape census of %s cannot be read: %v", d, err)
	}
	for _, m := range mounts {
		pids, err := h.Holders(m)
		var refused *holderRefusal
		if errors.As(err, &refused) {
			return cgroupStop("the holders of %s are unknown: %w", m, err)
		}
		if err != nil {
			return cgroupStop("the holders of %s cannot be read: %w", m, err)
		}
		for _, pid := range pids {
			if pid == self {
				continue // the runner
			}
			cg, err := h.CgroupOf(pid)
			if errors.Is(err, fs.ErrNotExist) {
				continue // ended since the holder census
			}
			if err != nil {
				return cgroupStop("the cgroup of pid %d, a holder of %s, cannot be read: %v", pid, m, err)
			}
			if !ours(cg) {
				found = append(found, fmt.Sprintf("pid %d holding %s, in %s (%s)", pid, m, cg, h.Describe(pid)))
			}
		}
	}
	if len(found) > 0 {
		sort.Strings(found)
		return cgroupStop("outside the run's leaves (never signalled): %s", strings.Join(found, "; "))
	}
	return nil
}

// cgroupPrecheck is the start check's first part: cgroup v2 at the root,
// the runner's cgroup read, and a delegated write there (a probe
// directory made and removed). It answers the runner's cgroup.
func cgroupPrecheck(h cgroupOS) (string, error) {
	if h == nil {
		return "", errors.New("no cgroup host")
	}
	if err := h.IsCgroup2(h.Root()); err != nil {
		return "", fmt.Errorf("not a cgroup2 unified hierarchy: %v", err)
	}
	self, err := h.SelfCgroup()
	if err != nil {
		return "", fmt.Errorf("the runner's cgroup (/proc/self/cgroup): %v", err)
	}
	if path.Base(self) == cgroupSupervisor {
		return self, nil // already started: D is its parent
	}
	p := self + "/w-" + cgroupToken()
	if err := h.Mkdir(p); err != nil {
		return "", fmt.Errorf("no delegated write in the runner's cgroup %s (launch it inside systemd-run --wait -p Delegate=yes -p User=<user>, or as root inside systemd-run --scope -p Delegate=yes; a --scope with --uid stays root-owned): %v", self, err)
	}
	if err := h.Rmdir(p); err != nil {
		return "", fmt.Errorf("the delegation probe %s could not be removed: %v", p, err)
	}
	return self, nil
}

// cgroupStart is the typed start check; it refuses the run (a run stop
// with its reason) unless every step holds, else answers D:
//
//   - cgroup v2 at the root, the runner's cgroup C, a delegated write in C;
//   - D = C/r-<token> and D/supervisor made (or, the runner already in
//     some D/supervisor, that D);
//   - a probe leaf D/probe-<token>: a probe child born in it (it must be
//     there: populated 1), its cgroup.kill, populated 0 within bound, the
//     leaf removed;
//   - the runner moved into D/supervisor and read back there;
//   - D holding no process of its own, and the holder census readable.
//
// A refusal after this call made D (its mkdir succeeded) answers that D
// beside the refusal, so that its caller can end and remove what was made
// (the runner may already be in D/supervisor); any other refusal answers
// no D.
func cgroupStart(h cgroupOS, bound time.Duration) (string, error) {
	made := ""
	refuse := func(format string, a ...any) (string, error) {
		return made, cgroupStop("the cgroup start check refuses the run: "+format, a...)
	}
	self, err := cgroupPrecheck(h)
	if err != nil {
		return refuse("%v", err)
	}
	var d string
	if path.Base(self) == cgroupSupervisor {
		d = path.Dir(self)
	} else {
		d = self + "/r-" + cgroupToken()
		if err := h.Mkdir(d); err != nil {
			return refuse("no delegated write: the run's subtree %s: %v", d, err)
		}
		made = d
		if err := h.Mkdir(d + "/" + cgroupSupervisor); err != nil {
			return refuse("no delegated write: %s/%s: %v", d, cgroupSupervisor, err)
		}
	}
	probe, err := cgroupNewLeaf(h, d, "probe-"+cgroupToken(), "")
	if err != nil {
		return refuse("the probe leaf: %v", err)
	}
	p, err := h.Start(probe.dir, []string{"sleep", "30"}, "")
	if err != nil {
		probe.dir.Close()
		_ = h.Rmdir(probe.path)
		cgroupLiveSet(probe.path, false)
		return refuse("the probe child could not be born in its leaf (clone3 CLONE_INTO_CGROUP, Linux 5.7): %v", err)
	}
	waited := make(chan struct{})
	go func() { _, _ = p.Wait(); close(waited) }()
	// Every refusal from here ends the probe first: its leaf's cgroup.kill
	// through the held fd, a bounded join, the fd closed, the leaf removed.
	refuseProbe := func(format string, a ...any) (string, error) {
		why := fmt.Sprintf(format, a...)
		if err := cgroupEndProbe(h, probe, waited, bound); err != nil {
			why += "; ending the probe: " + err.Error()
		}
		return refuse("%s", why)
	}
	ev, err := probe.dir.ReadAt("cgroup.events")
	if pop, ok := cgroupPopulated(ev); err != nil || !ok || !pop {
		return refuseProbe("the probe child (pid %d) was not born in its leaf %s (cgroup.events %q, %v)", p.Pid(), probe.path, firstLine(ev), err)
	}
	e, err := probe.kill(bound)
	if err != nil {
		if e.State == "kill_failed" {
			return refuseProbe("the probe leaf's cgroup.kill (Linux 5.14): %v", err)
		}
		return refuseProbe("the probe leaf's teardown: %v", err)
	}
	probe.dir.Close()
	select {
	case <-waited:
	case <-time.After(bound):
		return refuse("the probe child (pid %d) was not reaped within %v of its leaf's kill", p.Pid(), bound)
	}
	// Every later child of the runner that is not a guest is born in a
	// tool leaf of its own, ended once its wait returns, so D/supervisor
	// holds the runner alone.
	if err := h.Adopt(cgroupToolLeaves(h, d, bound)); err != nil {
		return refuse("the tool leaves: %v", err)
	}
	// A typed operation's detached waiter leaves its launch's tool leaf for
	// an operation leaf of its own (cgroup_ops.go).
	declared.SetOpLeaves(cgroupOpLeaves(h, d, bound))
	sup, err := h.OpenDir(d + "/" + cgroupSupervisor)
	if err != nil {
		return refuse("%s/%s: %v", d, cgroupSupervisor, err)
	}
	err = sup.WriteAt("cgroup.procs", strconv.Itoa(h.Pid()))
	sup.Close()
	if err != nil {
		return refuse("moving the runner into %s/%s: %v", d, cgroupSupervisor, err)
	}
	if now, err := h.SelfCgroup(); err != nil || now != d+"/"+cgroupSupervisor {
		return refuse("the runner is in %q, not %s/%s (%v)", now, d, cgroupSupervisor, err)
	}
	if pids, err := h.Procs(d); err != nil || len(pids) != 0 {
		return refuse("D %s holds processes of its own %v (%v)", d, pids, err)
	}
	if _, err := h.Holders(h.Root()); err != nil {
		return refuse("the holder census cannot read every process (run the runner as root): %v", err)
	}
	// One daemon leaf per run: a start check again in the same D keeps
	// the one it holds.
	cgroupDaemons.Lock()
	held := cgroupDaemons.l
	cgroupDaemons.Unlock()
	if held != nil && path.Dir(held.path) == d {
		return d, nil
	}
	dl, err := cgroupNewLeaf(h, d, "daemons-"+cgroupToken(), "")
	if err != nil {
		return refuse("the daemon leaf: %v", err)
	}
	if err := os.Setenv(cgroupDaemonEnv, dl.path); err != nil {
		dl.dir.Close()
		_ = h.Rmdir(dl.path)
		cgroupLiveSet(dl.path, false)
		return refuse("naming the daemon leaf to the runner's children: %v", err)
	}
	cgroupDaemons.Lock()
	cgroupDaemons.l = dl
	cgroupDaemons.Unlock()
	return d, nil
}

// cgroupDaemonsEnd ends the run's daemon leaf after the ownership
// teardown: it is seen empty (cgroup.events through the held fd) within
// bound, else its members are named, a run stop, and its cgroup.kill ends
// them; then the leaf is removed and no longer named to children. No
// daemon leaf (no start check in this process, or ended already) is a run
// stop: whatever it held is unknown.
func cgroupDaemonsEnd(bound time.Duration) (left []string, e cgroupEnd, err error) {
	cgroupDaemons.Lock()
	l := cgroupDaemons.l
	cgroupDaemons.l = nil
	cgroupDaemons.Unlock()
	if l == nil {
		return nil, e, cgroupStop("no daemon leaf: the run's cgroup start check made none, or it was ended already: what it held is unknown")
	}
	os.Unsetenv(cgroupDaemonEnv)
	declared.SetOpLeaves(nil)
	var stops []error
	empty := false
	for end := time.Now().Add(bound); ; time.Sleep(50 * time.Millisecond) {
		ev, rerr := l.dir.ReadAt("cgroup.events")
		if pop, ok := cgroupPopulated(ev); rerr == nil && ok && !pop {
			empty = true
			break
		}
		if time.Now().After(end) {
			break
		}
	}
	if !empty {
		pids, perr := l.h.Procs(l.path)
		if perr != nil {
			stops = append(stops, fmt.Errorf("the daemon leaf %s is not empty %v after the teardown and its members cannot be read: %v", l.path, bound, perr))
		}
		for _, p := range pids {
			left = append(left, fmt.Sprintf("%d %s", p, l.h.Describe(p)))
		}
		if perr == nil {
			stops = append(stops, fmt.Errorf("the daemon leaf %s still holds %d process(es) %v after the teardown: %s; its cgroup.kill ends them", l.path, len(pids), bound, strings.Join(left, ", ")))
		}
	}
	e, kerr := l.teardown(bound)
	if kerr != nil {
		stops = append(stops, kerr)
	}
	if len(stops) > 0 {
		return left, e, cgroupStop("%v", errors.Join(stops...))
	}
	return left, e, nil
}

// cgroupEndProbe ends the start check's probe on a refusal: its leaf's
// cgroup.kill through the held fd, the probe's wait joined within bound,
// the fd closed, the leaf removed.
func cgroupEndProbe(h cgroupOS, probe *cgroupLeaf, waited <-chan struct{}, bound time.Duration) error {
	var errs []error
	if err := probe.dir.WriteAt("cgroup.kill", "1"); err != nil {
		errs = append(errs, fmt.Errorf("its cgroup.kill: %w", err))
	}
	select {
	case <-waited:
	case <-time.After(bound):
		errs = append(errs, fmt.Errorf("its wait did not end within %v", bound))
	}
	probe.dir.Close()
	if err := h.Rmdir(probe.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("its leaf's removal: %w", err))
	} else {
		cgroupLiveSet(probe.path, false)
	}
	return errors.Join(errs...)
}

// cgroupRunD is the run's D from the runner's own cgroup, which must be
// D/supervisor (v3_cgroup_start put it there).
func cgroupRunD(h cgroupOS) (string, error) {
	if h == nil {
		return "", errors.New("no cgroup host: guest commands run only in cgroup v2 leaves (Linux)")
	}
	self, err := h.SelfCgroup()
	if err != nil {
		return "", fmt.Errorf("the runner's cgroup: %v", err)
	}
	if path.Base(self) != cgroupSupervisor {
		return "", fmt.Errorf("the runner is in %s, not in a run subtree's %s (v3_cgroup_start first): guest commands run only in the run's cgroup leaves", self, cgroupSupervisor)
	}
	return path.Dir(self), nil
}

// cgroupRun is one guest command's run in its leaf: its exit (Code, or
// Err when there is no exit status), its wall time, its leaf's end, and the
// run stop when its teardown or the census after it failed.
type cgroupRun struct {
	Code int
	Err  error
	Wall time.Duration
	// Ended says the command's exit came first (false: the context ended it).
	Ended bool
	End   cgroupEnd
	Stop  error
}

// cgroupRunGuest runs argv born in a fresh leaf d/name (its receipt first),
// until it exits or ctx ends; then the leaf's teardown (always: its
// descendants may outlive it), then the escape census over d and mounts.
// A leaf that cannot be made or a command that cannot be born starts
// nothing (Err; the leaf removed). A failed teardown or census is Stop.
func cgroupRunGuest(ctx context.Context, h cgroupOS, d, name, receipt string, argv []string, out string, bound time.Duration, mounts []string) cgroupRun {
	var r cgroupRun
	l, err := cgroupNewLeaf(h, d, name, receipt)
	if err != nil {
		r.Code, r.Err = -1, fmt.Errorf("nothing started: %w", err)
		return r
	}
	start := time.Now()
	p, err := h.Start(l.dir, argv, out)
	if err != nil {
		r.Code, r.Err = -1, fmt.Errorf("not started in %s: %w", l.path, err)
	}
	type exit struct {
		code int
		err  error
	}
	waited := make(chan exit, 1)
	if p != nil {
		go func() {
			c, e := p.Wait()
			waited <- exit{c, e}
		}()
		select {
		case x := <-waited:
			r.Code, r.Err, r.Ended = x.code, x.err, true
		case <-ctx.Done():
		}
	}
	r.Wall = time.Since(start)
	r.End, r.Stop = l.teardown(bound)
	if p != nil && !r.Ended {
		// The leaf is empty (or the run stops): the wait ends at once.
		select {
		case x := <-waited:
			r.Code, r.Err = x.code, x.err
			if r.Err == nil && ctx.Err() != nil && r.Code != 0 {
				r.Err = fmt.Errorf("ended by its leaf's kill (%v): exit %d", ctx.Err(), r.Code)
			}
		case <-time.After(bound):
			r.Code, r.Err = -1, fmt.Errorf("its wait did not end within %v of its leaf's kill", bound)
		}
	}
	if r.Stop == nil {
		r.Stop = cgroupEscapes(h, d, mounts)
	}
	return r
}

// holderScan is what the holder census reads: the mount table
// (/proc/self/mountinfo), a path's device (st_dev, by stat), and every
// live process's holdings. Unit tests inject it (mountHolders).
type holderScan struct {
	Table func() (string, error)
	Dev   func(path string) (uint64, error)
	Procs func() ([]procHold, error)
}

// procHold is one live process's holdings: the devices (st_dev) of its
// working directory, root, executable, open files and mapped files.
type procHold struct {
	Pid  int
	Devs []uint64
}

// holderRefusal is the holder census refusing to answer for a mount: its
// holders are unknown (a run stop, or the start check's refusal), never none.
type holderRefusal struct {
	Mount string
	Why   string
}

func (e *holderRefusal) Error() string {
	return fmt.Sprintf("the holder census refuses %s: %s", e.Mount, e.Why)
}

// mountHolders lists the processes that hold the filesystem mounted at
// mount (an absolute canonical path) or a mount below it. Mount presence
// comes from the mount table alone, read in full and well formed
// (mountTable): a table that cannot be read, is empty or holds a malformed
// line is unknown (an error), never absence; a whole table without the
// mount point is genuine absence (no holder). Holder identity is the
// filesystem: a holder is a process holding a file whose st_dev is the
// device of the mount or of a mount below it, whatever mount object or
// mount namespace it reaches it through. To keep that precise it refuses
// (holderRefusal) unless the mount is its own filesystem: the mount's
// st_dev must be its table row's device, and no mount of the table that
// is not the run's, nor /, may have one of the run's devices.
func mountHolders(s holderScan, mount string) ([]int, error) {
	if !strings.HasPrefix(mount, "/") {
		return nil, &holderRefusal{mount, "not an absolute path"}
	}
	table, err := s.Table()
	if err != nil {
		return nil, fmt.Errorf("the mount table cannot be read: %w", err)
	}
	rows, err := mountTable(table)
	if err != nil {
		return nil, err
	}
	run := map[int]bool{}
	for _, r := range rows {
		if r.point == mount {
			run[r.id] = true
		}
	}
	if len(run) == 0 {
		return nil, nil
	}
	for grown := true; grown; {
		grown = false
		for _, r := range rows {
			if run[r.parent] && !run[r.id] {
				run[r.id], grown = true, true
			}
		}
	}
	dev, err := s.Dev(mount)
	if err != nil {
		return nil, &holderRefusal{mount, fmt.Sprintf("its device cannot be read: %v", err)}
	}
	devs := map[uint64]bool{}
	for _, r := range rows {
		if !run[r.id] {
			continue
		}
		if r.point == mount && r.dev != dev {
			return nil, &holderRefusal{mount, fmt.Sprintf("its st_dev %d:%d is not its mount table device %d:%d: its filesystem's identity is unknown", devMajor(dev), devMinor(dev), devMajor(r.dev), devMinor(r.dev))}
		}
		devs[r.dev] = true
	}
	for _, r := range rows {
		if !run[r.id] && devs[r.dev] {
			return nil, &holderRefusal{mount, fmt.Sprintf("its filesystem (device %d:%d) is also mounted at %s, not a run mount: it shares its filesystem, its holders cannot be told apart", devMajor(r.dev), devMinor(r.dev), r.point)}
		}
	}
	root, err := s.Dev("/")
	if err != nil {
		return nil, &holderRefusal{mount, fmt.Sprintf("the device of / cannot be read: %v", err)}
	}
	if devs[root] {
		return nil, &holderRefusal{mount, fmt.Sprintf("it shares its filesystem (device %d:%d) with /", devMajor(root), devMinor(root))}
	}
	procs, err := s.Procs()
	if err != nil {
		return nil, err
	}
	var out []int
	for _, p := range procs {
		for _, d := range p.Devs {
			if devs[d] {
				out = append(out, p.Pid)
				break
			}
		}
	}
	return out, nil
}

// devMajor and devMinor split a Linux device number (the kernel's
// new_encode_dev); linuxMkdev joins them.
func devMajor(d uint64) uint64 { return ((d >> 8) & 0xfff) | ((d >> 32) &^ 0xfff) }
func devMinor(d uint64) uint64 { return (d & 0xff) | ((d >> 12) &^ 0xff) }
func linuxMkdev(major, minor uint64) uint64 {
	return (minor & 0xff) | ((major & 0xfff) << 8) | ((minor &^ 0xff) << 12) | ((major &^ 0xfff) << 32)
}

// mountRow is one row of the mount table: its mount id, its parent's, its
// device (major:minor) and its mount point (unescaped).
type mountRow struct {
	id, parent int
	dev        uint64
	point      string
}

// mountTable reads a mount table (proc_pid_mountinfo(5)) in full: every
// line must hold every mandatory field, well formed (the mount id and the
// parent id numbers, major:minor two numbers, the root and the mount point
// paths, the mount options, the "-" separator, then exactly the fstype,
// the source and the super options), as soak-umount.sh reads it.
func mountTable(table string) ([]mountRow, error) {
	if strings.TrimSpace(table) == "" {
		return nil, errors.New("the mount table is empty")
	}
	var rows []mountRow
	for i, l := range strings.Split(strings.TrimRight(table, "\n"), "\n") {
		f := strings.Fields(l)
		sep := -1
		for k, w := range f {
			if w == "-" {
				sep = k
				break
			}
		}
		bad := func(why string) ([]mountRow, error) {
			return nil, fmt.Errorf("the mount table is malformed: line %d %s: %q", i+1, why, l)
		}
		switch {
		case sep < 0:
			return bad("has no separator")
		case sep < 6:
			return bad("misses a mandatory field before the separator")
		case len(f) != sep+4:
			return bad("does not hold exactly the fstype, the source and the super options after the separator")
		}
		id, e1 := strconv.Atoi(f[0])
		parent, e2 := strconv.Atoi(f[1])
		if e1 != nil || e2 != nil || id < 0 || parent < 0 {
			return bad("has a mount id or a parent id that is not a number")
		}
		mm := strings.SplitN(f[2], ":", 2)
		if len(mm) != 2 || !cgroupDigits(mm[0]) || !cgroupDigits(mm[1]) {
			return bad("has a major:minor that is not two numbers")
		}
		major, e1 := strconv.ParseUint(mm[0], 10, 32)
		minor, e2 := strconv.ParseUint(mm[1], 10, 32)
		if e1 != nil || e2 != nil {
			return bad("has a major:minor out of range")
		}
		// A namespace file a container runtime binds (fstype nsfs) has the
		// namespace's name for its root ("net:[4026532979]"), not a path.
		if !(strings.HasPrefix(f[3], "/") || f[sep+1] == "nsfs" && nsfsRoot.MatchString(f[3])) || !strings.HasPrefix(f[4], "/") {
			return bad("has a root or a mount point that is not a path")
		}
		rows = append(rows, mountRow{id: id, parent: parent, dev: linuxMkdev(major, minor), point: mountUnescape(f[4])})
	}
	return rows, nil
}

// nsfsRoot is a namespace file's root in the mount table: its type and inode.
var nsfsRoot = regexp.MustCompile(`^[a-z_]+:\[[0-9]+\]$`)

func cgroupDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// mountUnescape undoes the mount table's octal escapes (\040 a space,
// \011 a tab, \012 a newline, \134 a backslash).
func mountUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
