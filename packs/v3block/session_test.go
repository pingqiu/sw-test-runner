package v3block

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// sessionNode is the guest of v3_op_session's tests: each step's exit
// status by name (0 when not set), a transport failure by name, a step that
// blocks until its channel closes, the tree listing, each guest sync's
// answer in order (syncs: ok, refused or unknown; ok when not given), and
// the network probe: inside the step's network namespace it does not
// connect (exit 1) unless probeConnects, outside it connects unless
// probeUnreachable.
type sessionNode struct {
	mu               sync.Mutex
	cmds             []string
	exits            map[string]int
	broken           map[string]bool
	block            map[string]chan struct{}
	listing          string
	syncs            []string
	nsync            int
	probeConnects    bool
	probeUnreachable bool
	// delay is each step's run time by name (it answers after it, or when its context ends).
	delay map[string]time.Duration
	// caches are the npm cache listings, one per read, in order (the last repeats).
	caches []string
	ncache int
	// dropFails makes the page cache drop fail (exit 1, permission denied).
	dropFails bool
	// syncHold, when set, holds every guest sync until it closes, whatever
	// its context (a sync whose exit is ok after its release); syncIn hears
	// each held sync's entry.
	syncHold chan struct{}
	syncIn   chan struct{}
	// cg is the injected cgroup host the session's guests are born in
	// (sessionFakeHost when nil); hist is the run's history.
	cg   *fakeCgroups
	hist *tr.History
}

var sessionStepEnv = regexp.MustCompile(`STEP=([a-z0-9-]+)`)

// sessionCacheUnreadable, as one of a sessionNode's caches, makes that read fail.
const sessionCacheUnreadable = "(unreadable)"

// sessionNull says m holds key with a null value (not measured), not a default.
func sessionNull(m map[string]any, key string) bool {
	v, ok := m[key]
	return ok && v == nil
}

func (n *sessionNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	switch {
	case strings.HasPrefix(cmd, "mkdir -p "):
		return "", "", 0, nil
	case strings.Contains(cmd, "/proc/sys/vm/drop_caches"):
		if n.dropFails {
			return "", "sh: 1: cannot create /proc/sys/vm/drop_caches: Permission denied", 1, nil
		}
		return "", "", 0, nil
	case strings.Contains(cmd, "/_cacache && "):
		n.mu.Lock()
		defer n.mu.Unlock()
		if len(n.caches) == 0 {
			return "", "no cache", 1, nil
		}
		l := n.caches[min(n.ncache, len(n.caches)-1)]
		n.ncache++
		if l == sessionCacheUnreadable {
			return "", "find: 'index-v5': Input/output error", 1, nil
		}
		return l, "", 0, nil
	case strings.Contains(cmd, " find . -mindepth 1 "):
		return n.listing, "", 0, nil
	case strings.Contains(cmd, " sync -f "):
		if n.syncHold != nil {
			if n.syncIn != nil {
				n.syncIn <- struct{}{}
			}
			<-n.syncHold
		}
		n.mu.Lock()
		a := tr.OutcomeOK
		if n.nsync < len(n.syncs) {
			a = n.syncs[n.nsync]
		}
		n.nsync++
		n.mu.Unlock()
		switch a {
		case tr.OutcomeRefused:
			return "", "", 1, nil
		case tr.OutcomeUnknown:
			return "", "", -1, errors.New("transport: connection lost")
		}
		return "", "", 0, nil
	}
	m := sessionStepEnv.FindStringSubmatch(cmd)
	if m == nil {
		return "", "unexpected command", 2, nil
	}
	if m[1] == "net-probe" {
		inside := strings.Contains(cmd, " unshare --net bash ")
		if (inside && !n.probeConnects) || (!inside && n.probeUnreachable) {
			return "", "", 1, nil
		}
		return "", "", 0, nil
	}
	if ch := n.block[m[1]]; ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return "", "", -1, ctx.Err()
		}
	}
	if d := n.delay[m[1]]; d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return "", "", -1, ctx.Err()
		}
	}
	if n.broken[m[1]] {
		return "", "", -1, errors.New("transport: connection lost")
	}
	return "", "", n.exits[m[1]], nil
}

func (n *sessionNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// sessionFakes are the child operations' fakes over a fake HEAD (the
// volume's snapshots, oldest first): each records an invoke and a complete
// as the declared one does, with the outcome given per call (ok when not
// set; the last repeats). A snapshot that answers ok joins HEAD; a delete
// that answers ok leaves it; a retention pass that answers ok keeps the
// newest keep_newest (of the stored policy) and answers its decisions and
// deletions, unless its mode for the call is "noop" (it deletes nothing) or
// "bare" (no decisions in its answer), or "drop:A,B" (it deletes those
// alone). A snapshot answering "late" answers
// unknown and joins HEAD only after the next retention pass has read HEAD
// (it published after that inventory); "landed" answers unknown and joins
// HEAD at once. maxHead is the most snapshots HEAD ever held. A snapshot
// name in hold blocks until its channel closes, after telling called.
// initial is HEAD before the session (the observation the step reads);
// noObservation leaves it out.
type sessionFakes struct {
	snap, retire  map[string][]string // name -> outcomes, one per call
	retain        []string            // per pass: ok, refused, unknown, noop or bare
	policy        string              // the policy's outcome (ok when "")
	initial       []string
	noObservation bool
	observe       []string // per re-read: ok (HEAD's listing) or unreadable
	// passRetires: names the holder's own maintenance pass retires just
	// before the nth re-read (behind the session's back). A delete outcome
	// "raced" is the holder's pass retiring the name while the delete is in
	// flight: the name leaves HEAD and the delete answers unknown (the
	// holder's not_found).
	passRetires map[int][]string
	// HEAD's generation advances with each change to its snapshots; a
	// re-read sees gen plus regen (a later transition the test stands in,
	// such as a cleaning pass) and activity (its open activity kind, idle
	// when ""). preObserve: the driver's observation before each snapshot
	// is sent, recording the generation then.
	gen, regen int
	activity   string
	preObserve bool
	hold       map[string]chan struct{}
	called     chan string

	mu    sync.Mutex
	calls map[string]int
	// The snapshot requests' identity, as the declared command carries it
	// (its --request-id): ids, each request's id in order by name; seen,
	// the ids the product has admitted (a seen id replays, never publishes
	// again); published, each name's publications (dups: names published
	// more than once). changeID, when set, alters the id of a name's nth
	// request (the negative control).
	ids        map[string][]string
	seen       map[string]bool
	published  map[string]int
	dups       int
	changeID   func(name string, nth int, id string) string
	head       []string
	late       []string
	maxHead    int
	keepNewest int
	policyArgs map[string]string
}

func (f *sessionFakes) nth(k string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.calls[k]
	f.calls[k]++
	return i
}

func (f *sessionFakes) record(actx *tr.ActionContext, verb string, act tr.Action, args map[string]any, do func() (string, map[string]any)) (map[string]string, error) {
	seq, err := actx.History.Invoke(tr.HistoryRecord{Client: "c1", Op: opIDs[verb], Verb: verb, Volume: act.Params["volume"], Args: args})
	if err != nil {
		return nil, err
	}
	o, res := do()
	return map[string]string{"value": o}, actx.History.Complete(seq, o, res)
}

// publish counts a publication of name in HEAD (f.mu held): a name
// published twice is a double create.
func (f *sessionFakes) publish(name string) {
	if f.published[name] > 0 {
		f.dups++
	}
	f.published[name]++
}

// sessionRequestID is the request id the declared v3_op_snapshot command
// carries for act: the word after --request-id in its command, its
// template rendered with the act's volume and name.
func sessionRequestID(t *testing.T, act tr.Action) string {
	for _, a := range blockActions.File.Actions {
		if a.Action != "v3_op_snapshot" || len(a.Variants) == 0 {
			continue
		}
		words := a.Variants[0].Command
		for i, w := range words {
			if w.Text == "--request-id" && i+1 < len(words) {
				id := strings.NewReplacer("{{volume.name}}", act.Params["volume"], "{{name}}", act.Params["name"]).Replace(words[i+1].Text)
				if strings.Contains(id, "{{") {
					t.Fatalf("the request id template %q names more than the volume and the name", words[i+1].Text)
				}
				return id
			}
		}
	}
	t.Fatal("the declared v3_op_snapshot command carries no --request-id")
	return ""
}

func sessionPick(l []string, i int) string {
	if len(l) == 0 {
		return tr.OutcomeOK
	}
	return l[min(i, len(l)-1)]
}

func (f *sessionFakes) install(t *testing.T) {
	t.Helper()
	f.calls, f.head = map[string]int{}, append([]string{}, f.initial...)
	f.ids, f.seen, f.published = map[string][]string{}, map[string]bool{}, map[string]int{}
	prev := []tr.ActionHandlerFunc{sessionCheckpoint, sessionRetire, sessionPolicy, sessionRetain, sessionObserve}
	t.Cleanup(func() {
		sessionCheckpoint, sessionRetire, sessionPolicy, sessionRetain, sessionObserve = prev[0], prev[1], prev[2], prev[3], prev[4]
	})
	// The re-read: an observation of the volume recording HEAD's snapshots,
	// or its listing unreadable.
	sessionObserve = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		res := map[string]any{"snapshots_error": "chunk show: HEAD unreadable"}
		k := f.nth("observe")
		f.mu.Lock()
		for _, gone := range f.passRetires[k] {
			f.head = slices.DeleteFunc(f.head, func(n string) bool { return n == gone })
		}
		f.mu.Unlock()
		if sessionPick(f.observe, k) != "unreadable" {
			f.mu.Lock()
			snaps := []any{}
			for _, n := range f.head {
				snaps = append(snaps, n)
			}
			f.mu.Unlock()
			kind := f.activity
			if kind == "" {
				kind = "idle"
			}
			f.mu.Lock()
			g := f.gen + f.regen
			f.mu.Unlock()
			res = map[string]any{"snapshots": snaps, "head": map[string]any{"gen": g}, "head_diag": map[string]any{"activity": map[string]any{"kind": kind}}}
		}
		return map[string]string{"value": tr.OutcomeOK}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: act.Params["volume"], Result: res})
	}
	sessionCheckpoint = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		name := act.Params["name"]
		if f.preObserve {
			f.mu.Lock()
			g := f.gen
			f.mu.Unlock()
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: act.Params["volume"],
				Result: map[string]any{"head": map[string]any{"gen": g}}}); err != nil {
				return nil, err
			}
		}
		return f.record(actx, "snapshot", act, map[string]any{"name": name}, func() (string, map[string]any) {
			if f.called != nil {
				f.called <- name
			}
			if ch := f.hold[name]; ch != nil {
				<-ch
			}
			o := sessionPick(f.snap[name], f.nth("snapshot "+name))
			f.mu.Lock()
			defer f.mu.Unlock()
			// The product admits a request id once: a seen id replays (its
			// answer, no new publication); an unseen id is a new create.
			id := sessionRequestID(t, act)
			if f.changeID != nil {
				id = f.changeID(name, len(f.ids[name]), id)
			}
			f.ids[name] = append(f.ids[name], id)
			replay := f.seen[id]
			f.seen[id] = true
			switch {
			case replay:
			case o == tr.OutcomeOK || o == "landed":
				f.head = append(f.head, name)
				f.publish(name)
				f.gen++
			case o == "late":
				f.late = append(f.late, name)
			}
			f.maxHead = max(f.maxHead, len(f.head))
			if o == "late" || o == "landed" {
				o = tr.OutcomeUnknown
			}
			return o, nil
		})
	}
	sessionRetire = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		name := act.Params["name"]
		return f.record(actx, "snapshot_delete", act, map[string]any{"name": name}, func() (string, map[string]any) {
			o := sessionPick(f.retire[name], f.nth("delete "+name))
			if o == "raced" {
				f.mu.Lock()
				f.head = slices.DeleteFunc(f.head, func(n string) bool { return n == name })
				f.mu.Unlock()
				return tr.OutcomeUnknown, nil
			}
			if o == tr.OutcomeOK {
				f.mu.Lock()
				for i, n := range f.head {
					if n == name {
						f.head = append(f.head[:i:i], f.head[i+1:]...)
						break
					}
				}
				f.mu.Unlock()
			}
			return o, nil
		})
	}
	sessionPolicy = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return f.record(actx, "retain_policy", act, map[string]any{"keep_newest": act.Params["keep_newest"]}, func() (string, map[string]any) {
			f.mu.Lock()
			f.policyArgs = act.Params
			f.keepNewest, _ = strconv.Atoi(act.Params["keep_newest"])
			f.mu.Unlock()
			if f.policy != "" {
				return f.policy, nil
			}
			return tr.OutcomeOK, nil
		})
	}
	sessionRetain = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return f.record(actx, "retain", act, map[string]any{}, func() (string, map[string]any) {
			mode := sessionPick(f.retain, f.nth("retain"))
			if mode == tr.OutcomeRefused || mode == tr.OutcomeUnknown {
				f.mu.Lock()
				if len(f.late) > 0 {
					f.gen++
				}
				for _, n := range f.late {
					f.publish(n)
				}
				f.head = append(f.head, f.late...)
				f.late = nil
				f.maxHead = max(f.maxHead, len(f.head))
				f.mu.Unlock()
				return mode, nil
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if mode == "bare" {
				return tr.OutcomeOK, map[string]any{"deleted": []any{}}
			}
			var decisions, deleted []any
			var kept []string
			drop, dropOnly := strings.CutPrefix(mode, "drop:")
			for i, n := range f.head {
				keep := mode == "noop" || i >= len(f.head)-f.keepNewest
				if dropOnly {
					keep = !slices.Contains(strings.Split(drop, ","), n)
				}
				decisions = append(decisions, map[string]any{"name": n, "keep": keep})
				if keep {
					kept = append(kept, n)
				} else {
					deleted = append(deleted, n)
				}
			}
			if len(deleted) > 0 || len(f.late) > 0 {
				f.gen++
			}
			for _, n := range f.late {
				f.publish(n)
			}
			f.head = append(kept, f.late...) // published after this inventory
			f.late = nil
			f.maxHead = max(f.maxHead, len(f.head))
			if deleted == nil {
				deleted = []any{}
			}
			return tr.OutcomeOK, map[string]any{"decisions": decisions, "deleted": deleted}
		})
	}
}

const sessionCommit = "0123456789abcdef0123456789abcdef01234567"

func sessionParams(over map[string]string) map[string]string {
	p := map[string]string{"volume": "v1", "mount": "/mnt/bench", "workspace": "repo", "script": "/r/scenarios/v3block/bench-coding-session.sh",
		"log_dir": "/w/io/session", "setup_steps": "clone npm-ci", "round_steps": "edit build test", "rounds": "2", "checkpoint": "per_step",
		"tree_exclude": "node_modules/.cache", "env.MIRROR": "/srv/mirror.git", "commit": sessionCommit, "isolation_probe": "127.0.0.1:19600",
		"npm_cache": "/srv/npm-cache", "env.HUSKY": "0"}
	for k, v := range over {
		if v == "-" {
			delete(p, k)
		} else {
			p[k] = v
		}
	}
	return p
}

// sessionRunWith runs v3_op_session over node and the fakes; ticks, when
// set, is the every mode's clock and interval receives its period.
func sessionRunWith(t *testing.T, node *sessionNode, f *sessionFakes, ticks chan time.Time, interval chan time.Duration, params map[string]string) (map[string]string, []tr.HistoryRecord, error) {
	t.Helper()
	defer func(n func(*tr.ActionContext, string) (runner, error)) { opNode = n }(opNode)
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	if f == nil {
		f = &sessionFakes{}
	}
	f.install(t)
	defer func(tk func(time.Duration) (<-chan time.Time, func())) { sessionTicks = tk }(sessionTicks)
	sessionTicks = func(d time.Duration) (<-chan time.Time, func()) {
		if interval != nil {
			interval <- d
		}
		if ticks == nil {
			return make(chan time.Time), func() {}
		}
		return ticks, func() {}
	}
	if node.caches == nil {
		node.caches = []string{sessionCacheListing(sessionCacheBase, nil)}
	}
	if node.listing == "" {
		node.listing = sessionListing(map[string][3]string{"src": {"d", "755", ""}, "src/a.js": {"f", "644", "1"}})
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	node.hist = h
	if node.cg == nil {
		node.cg = sessionFakeHost(node)
	}
	useFakeCgroups(t, node.cg)
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if !f.noObservation {
		snaps := []any{}
		for _, n := range f.initial {
			snaps = append(snaps, n)
		}
		if err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: "v1", Result: map[string]any{"snapshots": snaps}}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := v3OpSession(context.Background(), actx, tr.Action{Action: "v3_op_session", Node: "host", Params: params})
	h.Close()
	return out, records(t, p), err
}

// sessionListing is a sessionTreeCommand listing of entries (path -> type,
// mode, content: a file's content seed or a symlink's target), in the
// order of the map's sorted keys reversed (find's order is not sorted).
func sessionListing(entries map[string][3]string) string {
	var paths []string
	for p := range entries {
		paths = append(paths, p)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(paths)))
	var b strings.Builder
	for _, p := range paths {
		e := entries[p]
		target := ""
		if e[0] == "l" {
			target = e[2]
		}
		b.WriteString(e[0] + "\x00" + e[1] + "\x00" + target + "\x00" + p + "\x00")
	}
	b.WriteString("END-ENTRIES\x00")
	for _, p := range paths {
		if e := entries[p]; e[0] == "f" {
			fmt.Fprintf(&b, "%064x  ./%s\x00", []byte(e[2]), p)
		}
	}
	b.WriteString("END-FILES\x00")
	return b.String()
}

// sessionTrace is the history as the test reads it: each session step as
// "step <name>" or "sync <checkpoint>", each operation as "<verb> <name>
// <outcome>" at its completion (and "+<verb> <name>" at its invocation),
// each skipped tick as "skip <tick> <in flight>".
func sessionTrace(recs []tr.HistoryRecord, invokes bool) []string {
	inv := map[uint64]tr.HistoryRecord{}
	var out []string
	for _, r := range recs {
		switch {
		case r.Kind == "invoke":
			inv[r.Seq] = r
			if invokes {
				out = append(out, fmt.Sprintf("+%s %s", r.Verb, sessionArgName(r)))
			}
		case r.Kind == "complete":
			i := inv[r.Of]
			out = append(out, fmt.Sprintf("%s %s %s", i.Verb, sessionArgName(i), r.Outcome))
		case r.Verb == "session_step" && r.Result["kind"] == "sync":
			out = append(out, fmt.Sprintf("sync %v", r.Result["checkpoint"]))
		case r.Verb == "session_step":
			out = append(out, fmt.Sprintf("step %v", r.Result["name"]))
		case r.Verb == "checkpoint_skipped":
			at := r.Result["tick"]
			if at == nil {
				at = r.Result["step"]
			}
			l := fmt.Sprintf("skip %v %v", at, r.Result["reason"])
			if f, ok := r.Result["in_flight"]; ok {
				l += fmt.Sprint(" ", f)
			}
			out = append(out, l)
		case r.Verb == "checkpoint_cycle" && r.Result["outcome"] == "incomplete":
			out = append(out, fmt.Sprintf("incomplete %v sync %v", r.Result["name"], r.Result["sync"]))
		case r.Verb == "checkpoint_retire":
			out = append(out, fmt.Sprintf("retired %v %v live %v", r.Result["retirement_path"], r.Result["outcome"], r.Result["live_after"]))
		}
	}
	return out
}

func sessionArgName(r tr.HistoryRecord) string {
	if n, ok := r.Args["name"]; ok {
		return fmt.Sprint(n)
	}
	return "-"
}

func sessionLast(t *testing.T, recs []tr.HistoryRecord, verb string) map[string]any {
	t.Helper()
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Verb == verb {
			return recs[i].Result
		}
	}
	t.Fatalf("no %s record", verb)
	return nil
}

func sessionWant(t *testing.T, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("history:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// Mode per_step: exactly one checkpoint after each step, in the session
// (the next step waits): the guest sync, then the snapshot, named cp1, cp2,
// ... in order. Each step's command is bash SCRIPT STEP from the mount
// under timeout(1), with the step's environment and its log.
func TestSessionPerStepCheckpointsOnceAfterEachStep(t *testing.T) {
	node := &sessionNode{}
	out, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"retain_policy - ok"}
	for i, s := range []string{"clone", "npm-ci", "edit", "build", "test", "edit", "build", "test"} {
		cp := fmt.Sprintf("cp%d", i+1)
		want = append(want, "step "+s, "sync "+cp, "snapshot "+cp+" ok")
	}
	sessionWant(t, sessionTrace(recs, false), want)
	end := sessionLast(t, recs, "session_end")
	if out["value"] != tr.OutcomeOK || end["outcome"] != tr.OutcomeOK || end["checkpoints_ok"] != float64(8) || end["steps_run"] != float64(8) {
		t.Fatalf("value %v end %v", out, end)
	}
	var step string
	for _, c := range node.cmds {
		if strings.Contains(c, "STEP=clone") {
			step = c
		}
	}
	for _, w := range []string{"cd /mnt/bench && env ", "MIRROR=/srv/mirror.git", "COMMIT=" + sessionCommit, "MOUNT=/mnt/bench", "ROUND=0", "WORKSPACE=repo",
		" timeout -k 10s 1800s unshare --net bash /r/scenarios/v3block/bench-coding-session.sh clone > /w/io/session/0003-clone.log 2>&1"} {
		if !strings.Contains(step, w) {
			t.Errorf("the clone's command %q lacks %q", step, w)
		}
	}
	// Red control: mode none takes no checkpoint, and the steps are the same.
	_, recs, err = sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none"}))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, sessionTrace(recs, false), []string{"step clone", "step npm-ci", "step edit", "step build", "step test", "step edit", "step build", "step test"})
}

// sessionLive runs v3_op_session in the every mode beside the test, which
// drives its clock: every wait ends with the step's own end (or a guard),
// so a step that ends early fails the test instead of hanging it.
type sessionLive struct {
	t        *testing.T
	ticks    chan time.Time
	interval chan time.Duration
	events   chan string
	called   chan string
	done     chan sessionResult
}

type sessionResult struct {
	out  map[string]string
	recs []tr.HistoryRecord
	err  error
}

func sessionStart(t *testing.T, node *sessionNode, f *sessionFakes, params map[string]string) *sessionLive {
	l := &sessionLive{t: t, ticks: make(chan time.Time), interval: make(chan time.Duration, 1), events: make(chan string, 16), done: make(chan sessionResult, 1)}
	if f == nil {
		f = &sessionFakes{}
	}
	f.called = make(chan string, 16)
	l.called = f.called
	prev := sessionEvent
	t.Cleanup(func() { sessionEvent = prev })
	sessionEvent = func(kind, what string) { l.events <- kind + " " + what }
	go func() {
		out, recs, err := sessionRunWith(t, node, f, l.ticks, l.interval, params)
		l.done <- sessionResult{out, recs, err}
	}()
	return l
}

// ended fails the test: the step ended (or the guard passed) while the test still waited for what.
func (l *sessionLive) ended(what string, r sessionResult, ok bool) {
	l.t.Helper()
	if !ok {
		l.t.Fatalf("waiting for %s: no answer in 10 s", what)
	}
	l.t.Fatalf("waiting for %s: the step ended: value %v, error %v", what, r.out, r.err)
}

func (l *sessionLive) recv(what string, ch <-chan string) string {
	l.t.Helper()
	select {
	case v := <-ch:
		return v
	case r := <-l.done:
		l.ended(what, r, true)
	case <-time.After(10 * time.Second):
		l.ended(what, sessionResult{}, false)
	}
	return ""
}

func (l *sessionLive) tick() {
	l.t.Helper()
	select {
	case l.ticks <- time.Now():
	case r := <-l.done:
		l.ended("a tick taken", r, true)
	case <-time.After(10 * time.Second):
		l.ended("a tick taken", sessionResult{}, false)
	}
}

func (l *sessionLive) expect(want string) {
	l.t.Helper()
	if e := l.recv(want, l.events); e != want {
		l.t.Fatalf("event %q, want %q", e, want)
	}
}

func (l *sessionLive) period() time.Duration {
	l.t.Helper()
	select {
	case d := <-l.interval:
		return d
	case r := <-l.done:
		l.ended("the clock", r, true)
	case <-time.After(10 * time.Second):
		l.ended("the clock", sessionResult{}, false)
	}
	return 0
}

func (l *sessionLive) wait() sessionResult {
	l.t.Helper()
	select {
	case r := <-l.done:
		if r.err != nil {
			l.t.Fatal(r.err)
		}
		return r
	case <-time.After(10 * time.Second):
		l.ended("the step's end", sessionResult{}, false)
	}
	return sessionResult{}
}

// Mode every: each tick of interval_seconds starts one checkpoint beside
// the session, in tick order, never two at once.
func TestSessionEveryTicksCheckpointInOrder(t *testing.T) {
	release := make(chan struct{})
	node := &sessionNode{block: map[string]chan struct{}{"clone": release}}
	l := sessionStart(t, node, nil, sessionParams(map[string]string{"checkpoint": "every", "interval_seconds": "10", "setup_steps": "clone", "rounds": "0"}))
	if d := l.period(); d != 10*time.Second {
		t.Fatalf("interval %v", d)
	}
	for i := 1; i <= 3; i++ {
		l.tick()
		l.expect(fmt.Sprintf("started %d", i))
		l.expect(fmt.Sprintf("done cp%d", i))
	}
	close(release)
	r := l.wait()
	sessionWant(t, sessionTrace(r.recs, true), []string{"+retain_policy -", "retain_policy - ok", "sync cp1", "+snapshot cp1", "snapshot cp1 ok",
		"sync cp2", "+snapshot cp2", "snapshot cp2 ok", "sync cp3", "+snapshot cp3", "snapshot cp3 ok", "step clone"})
	if end := sessionLast(t, r.recs, "session_end"); end["checkpoints_ok"] != float64(3) || end["skipped"] != float64(0) || r.out["value"] != tr.OutcomeOK {
		t.Fatalf("end %v", end)
	}
}

// A tick while a checkpoint is in flight starts nothing: it is recorded as
// checkpoint_skipped, naming the one in flight, never queued (the next
// checkpoint starts only at a later tick) and never overlapped.
func TestSessionEveryTickInFlightIsSkipped(t *testing.T) {
	release, hold := make(chan struct{}), make(chan struct{})
	node := &sessionNode{block: map[string]chan struct{}{"clone": release}}
	f := &sessionFakes{hold: map[string]chan struct{}{"cp1": hold}}
	l := sessionStart(t, node, f, sessionParams(map[string]string{"checkpoint": "every", "interval_seconds": "30", "setup_steps": "clone", "rounds": "0"}))
	l.period()
	l.tick()
	l.expect("started 1")
	if n := l.recv("cp1 called", l.called); n != "cp1" {
		t.Fatalf("called %s", n)
	}
	l.tick()
	l.expect("skipped 2")
	l.tick()
	l.expect("skipped 3")
	close(hold)
	l.expect("done cp1")
	l.tick()
	l.expect("started 4")
	l.recv("cp2 called", l.called)
	l.expect("done cp2")
	close(release)
	r := l.wait()
	sessionWant(t, sessionTrace(r.recs, true), []string{"+retain_policy -", "retain_policy - ok", "sync cp1", "+snapshot cp1", "skip 2 in flight cp1",
		"skip 3 in flight cp1", "snapshot cp1 ok", "sync cp2", "+snapshot cp2", "snapshot cp2 ok", "step clone"})
	if end := sessionLast(t, r.recs, "session_end"); end["checkpoints_ok"] != float64(2) || end["skipped"] != float64(2) {
		t.Fatalf("end %v", end)
	}
}

// A refused or unknown checkpoint is recorded as such (its own operation)
// and the driver goes on: every step runs, each later step has its
// checkpoint; an unknown one counts as live (it may hold a slot) until a
// typed reading, and only an ok one leads to a retirement.
func TestSessionNotOKCheckpointIsRecordedAndTheDriverGoesOn(t *testing.T) {
	f := &sessionFakes{snap: map[string][]string{"cp2": {tr.OutcomeRefused}, "cp3": {tr.OutcomeUnknown}}}
	out, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit build", "keep_last": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, sessionTrace(recs, false), []string{"retain_policy - ok", "step clone", "sync cp1", "snapshot cp1 ok", "step npm-ci", "sync cp2",
		"snapshot cp2 refused", "step edit", "sync cp3", "snapshot cp3 unknown", "step build", "sync cp4", "snapshot cp4 ok", "retain - ok",
		"retired retention ok live 2"})
	end := sessionLast(t, recs, "session_end")
	if out["value"] != tr.OutcomeOK || end["checkpoints_ok"] != float64(2) || end["checkpoints_refused"] != float64(1) || end["checkpoints_unknown"] != float64(1) {
		t.Fatalf("value %v end %v", out, end)
	}
	// cp3 stays reserved: the retention inventory did not name it.
	if fmt.Sprint(end["own_live"]) != "[cp4]" || end["live"] != float64(2) || end["live_exact"] != false || fmt.Sprint(end["pending"]) != "map[cp3:not named by any inventory]" {
		t.Fatalf("end %v", end)
	}
	// The live count after each checkpoint: cp3 unknown counts (a bound).
	var lives []string
	for _, r := range recs {
		if r.Verb == "checkpoint_cycle" {
			lives = append(lives, fmt.Sprint(r.Result["name"], "=", r.Result["live_after"], "/", r.Result["live_exact"]))
		}
	}
	sessionWant(t, lives, []string{"cp1=1/true", "cp2=1/true", "cp3=2/false", "cp4=2/false"})
}

// Retirement: the product's retention first, under the policy the step
// stores once (keep_newest = keep_last, no age rule), its live count read
// from its answer; the delete of the oldest own checkpoint only as the
// fallback (retention refused or unknown, its answer without decisions, or
// more than keep_last left), each recorded with its path and reason. A
// fallback delete that is not ok ends the cycle's retirements: never
// retried silently.
func TestSessionRetirementIsRetentionThenTheDeleteFallback(t *testing.T) {
	f := &sessionFakes{retain: []string{tr.OutcomeOK, tr.OutcomeRefused, "noop", "bare", tr.OutcomeOK}, retire: map[string][]string{"cp4": {tr.OutcomeRefused}}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e f g", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	if f.policyArgs["keep_newest"] != "2" || f.policyArgs["keep_younger_seconds"] != "0" {
		t.Fatalf("policy %v", f.policyArgs)
	}
	var ops []string
	for _, l := range sessionTrace(recs, false) {
		if !strings.HasPrefix(l, "step ") && !strings.HasPrefix(l, "sync ") {
			ops = append(ops, l)
		}
	}
	sessionWant(t, ops, []string{"retain_policy - ok",
		"snapshot cp1 ok", "snapshot cp2 ok",
		"snapshot cp3 ok", "retain - ok", "retired retention ok live 2", // retention deleted cp1
		"snapshot cp4 ok", "retain - refused", "retired retention refused live 3", "snapshot_delete cp2 ok", "retired delete-fallback ok live 2",
		"snapshot cp5 ok", "retain - ok", "retired retention ok live 3", "snapshot_delete cp3 ok", "retired delete-fallback ok live 2", // noop: left 3
		"snapshot cp6 ok", "retain - ok", "retired retention ok live 3", "snapshot_delete cp4 refused", "retired delete-fallback refused live 3", // bare
		"snapshot cp7 ok", "retain - ok", "retired retention ok live 2"})
	var reasons []string
	for _, r := range recs {
		if r.Verb == "checkpoint_retire" && r.Result["retirement_path"] == "delete-fallback" {
			reasons = append(reasons, fmt.Sprint(r.Result["reason"]))
		}
	}
	sessionWant(t, reasons, []string{"retention answered refused", "retention left more than keep_last", "the retain answer has no decisions"})
	if end := sessionLast(t, recs, "session_end"); fmt.Sprint(end["own_live"]) != "[cp6 cp7]" || end["live"] != float64(2) || end["retention_policy"] != tr.OutcomeOK {
		t.Fatalf("end %v", end)
	}
	// A policy not stored: every retirement is the fallback, saying so.
	_, recs, err = sessionRunWith(t, &sessionNode{}, &sessionFakes{policy: tr.OutcomeUnknown}, nil, nil,
		sessionParams(map[string]string{"setup_steps": "a b c", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	if r := sessionLast(t, recs, "checkpoint_retire"); r["retirement_path"] != "delete-fallback" || r["name"] != "cp1" ||
		r["reason"] != "the retention policy was not stored (v3_op_retain_policy unknown)" {
		t.Fatalf("retire %v", r)
	}
	for _, r := range recs {
		if r.Verb == "retain" {
			t.Fatal("retention ran without its policy")
		}
	}
}

// No checkpoint starts that could pass the product's 10 snapshots: by the
// count from the observation before the session and every typed answer
// since; a delete that answered unknown frees no slot. The checkpoint not
// taken is recorded, reason "snapshot cap". keep_last 0 stores no policy
// and retires nothing.
func TestSessionSnapshotCapIsNeverPassed(t *testing.T) {
	f := &sessionFakes{initial: []string{"old1", "old2"}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j", "rounds": "0", "keep_last": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	var snaps, skips []string
	for _, l := range sessionTrace(recs, false) {
		switch {
		case strings.HasPrefix(l, "snapshot"), strings.HasPrefix(l, "retain"):
			snaps = append(snaps, l)
		case strings.HasPrefix(l, "skip"):
			skips = append(skips, l)
		}
	}
	if len(snaps) != 8 || snaps[7] != "snapshot cp8 ok" {
		t.Fatalf("operations %v", snaps)
	}
	sessionWant(t, skips, []string{"skip 9 snapshot cap", "skip 10 snapshot cap"})
	// An unknown retention and an unknown fallback delete free nothing.
	f = &sessionFakes{retain: []string{tr.OutcomeUnknown}, retire: map[string][]string{"cp1": {tr.OutcomeUnknown}}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l", "rounds": "0", "keep_last": "9"}))
	if err != nil {
		t.Fatal(err)
	}
	skips = nil
	for _, l := range sessionTrace(recs, false) {
		if strings.HasPrefix(l, "skip") || strings.HasPrefix(l, "retired") {
			skips = append(skips, l)
		}
	}
	// At the cap the step looks again once a re-read period (the second
	// pair, before skip 11): retention still unknown, the delete unknown,
	// nothing freed; skip 12 falls inside the period.
	sessionWant(t, skips, []string{"retired retention unknown live 10", "retired delete-fallback unknown live 10",
		"retired retention unknown live 10", "retired delete-fallback unknown live 10", "skip 11 snapshot cap", "skip 12 snapshot cap"})
	if end := sessionLast(t, recs, "session_end"); end["checkpoints_ok"] != float64(10) || end["skipped_snapshot_cap"] != float64(2) {
		t.Fatalf("end %v", end)
	}
	// A refused retention and a refused fallback delete at 10 live, and
	// again at the look at the cap: the next checkpoint is not taken.
	f = &sessionFakes{retain: []string{tr.OutcomeRefused}, retire: map[string][]string{"cp1": {tr.OutcomeRefused}}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k", "rounds": "0", "keep_last": "9"}))
	if err != nil {
		t.Fatal(err)
	}
	skips = nil
	for _, l := range sessionTrace(recs, false) {
		if strings.HasPrefix(l, "skip") || strings.HasPrefix(l, "retired") || strings.HasPrefix(l, "snapshot cp11") {
			skips = append(skips, l)
		}
	}
	sessionWant(t, skips, []string{"retired retention refused live 10", "retired delete-fallback refused live 10",
		"retired retention refused live 10", "retired delete-fallback refused live 10", "skip 11 snapshot cap"})
}

// A guest command is typed by its exit status alone: 0 ok, any other
// status refused (the command answered), timeout's 124 or 137 at or after
// the bound unknown, no exit status unknown.
func TestSessionStepExitStatusTyped(t *testing.T) {
	bound := 30 * time.Second
	for _, c := range []struct {
		code int
		err  error
		wall time.Duration
		want string
	}{
		{0, nil, time.Second, tr.OutcomeOK},
		{1, nil, time.Second, tr.OutcomeRefused},
		{2, nil, time.Second, tr.OutcomeRefused},
		{127, nil, time.Second, tr.OutcomeRefused},
		{124, nil, time.Second, tr.OutcomeRefused}, // the command's own 124, before the bound
		{124, nil, bound, tr.OutcomeUnknown},
		{137, nil, bound + time.Second, tr.OutcomeUnknown},
		{-1, errors.New("transport"), time.Second, tr.OutcomeUnknown},
		{0, context.DeadlineExceeded, bound, tr.OutcomeUnknown},
	} {
		if got, _ := sessionOutcome(c.code, c.err, c.wall, bound); got != c.want {
			t.Errorf("exit %d err %v wall %v: %s, want %s", c.code, c.err, c.wall, got, c.want)
		}
	}
	// A step that answers non-zero ends the session refused after its
	// checkpoint; the steps after it do not run and are listed.
	out, recs, err := sessionRunWith(t, &sessionNode{exits: map[string]int{"npm-ci": 1}}, nil, nil, nil, sessionParams(nil))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, sessionTrace(recs, false), []string{"retain_policy - ok", "step clone", "sync cp1", "snapshot cp1 ok", "step npm-ci", "sync cp2", "snapshot cp2 ok"})
	var failed map[string]any
	for _, r := range recs {
		if r.Verb == "session_step" && r.Result["name"] == "npm-ci" {
			failed = r.Result
		}
	}
	end := sessionLast(t, recs, "session_end")
	if out["value"] != tr.OutcomeRefused || failed["outcome"] != tr.OutcomeRefused || failed["exit"] != float64(1) || end["steps_run"] != float64(2) ||
		fmt.Sprint(end["not_run"]) != "[edit:1 build:1 test:1 edit:2 build:2 test:2]" {
		t.Fatalf("value %v step %v end %v", out, failed, end)
	}
	// No exit status: unknown.
	out, recs, err = sessionRunWith(t, &sessionNode{broken: map[string]bool{"clone": true}}, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none"}))
	if err != nil {
		t.Fatal(err)
	}
	if st := sessionLast(t, recs, "session_step"); out["value"] != tr.OutcomeUnknown || st["outcome"] != tr.OutcomeUnknown || st["exit"] != nil {
		t.Fatalf("value %v step %v", out, st)
	}
}

// The tree hash is a function of the paths, types, mode bits, symlink
// targets and file contents alone: the same listing in another order hashes
// the same; a content, a mode or a target changed hashes otherwise. A
// listing whose files and hashes do not match has none.
func TestSessionTreeHash(t *testing.T) {
	base := map[string][3]string{"src": {"d", "755", ""}, "src/a.js": {"f", "644", "one"}, "bin": {"d", "755", ""},
		"bin/run": {"f", "755", "two"}, "link": {"l", "777", "src/a.js"}, "node_modules": {"d", "755", ""}}
	hash := func(m map[string][3]string) string {
		t.Helper()
		got, err := sessionTreeHash(sessionListing(m))
		if err != nil {
			t.Fatal(err)
		}
		return got.Hash
	}
	with := func(p string, e [3]string) map[string][3]string {
		m := map[string][3]string{}
		for k, v := range base {
			m[k] = v
		}
		m[p] = e
		return m
	}
	h := hash(base)
	got, _ := sessionTreeHash(sessionListing(base))
	if h == "" || hash(base) != h || got.Entries != 6 || got.Files != 2 || got.Dirs != 3 || got.Links != 1 {
		t.Fatalf("hash %q, again %q, %+v", h, hash(base), got)
	}
	// The same entries in find's other order.
	var b strings.Builder
	for _, p := range []string{"link", "node_modules", "bin", "bin/run", "src", "src/a.js"} {
		e := base[p]
		tg := ""
		if e[0] == "l" {
			tg = e[2]
		}
		b.WriteString(e[0] + "\x00" + e[1] + "\x00" + tg + "\x00" + p + "\x00")
	}
	b.WriteString("END-ENTRIES\x00")
	fmt.Fprintf(&b, "%064x *./bin/run\x00%064x  ./src/a.js\x00END-FILES\x00", []byte("two"), []byte("one"))
	if o, err := sessionTreeHash(b.String()); err != nil || o.Hash != h {
		t.Fatalf("another order: %+v %v, want %s", o, err, h)
	}
	for what, m := range map[string]map[string][3]string{
		"content": with("src/a.js", [3]string{"f", "644", "ONE"}),
		"mode":    with("src/a.js", [3]string{"f", "755", "one"}),
		"target":  with("link", [3]string{"l", "777", "bin/run"}),
		"a file":  with("src/b.js", [3]string{"f", "644", "one"}),
	} {
		if hash(m) == h {
			t.Errorf("%s changed, the hash did not", what)
		}
	}
	for what, l := range map[string]string{
		"a file with no hash": strings.Replace(sessionListing(base), fmt.Sprintf("%064x  ./src/a.js\x00", []byte("one")), "", 1),
		"a hash of no file":   strings.Replace(sessionListing(base), "END-FILES", fmt.Sprintf("%064x  ./gone\x00END-FILES", []byte("x")), 1),
		"no end":              strings.TrimSuffix(sessionListing(base), "END-FILES\x00"),
		"a bad entry":         "f\x00rw\x00\x00a\x00END-ENTRIES\x00END-FILES\x00",
	} {
		if o, err := sessionTreeHash(l); err == nil {
			t.Errorf("%s: hashed %+v", what, o)
		}
	}
	// The command prunes each declared exclusion whole, and only those.
	cmd := sessionTreeCommand("/mnt/bench/repo", []string{"node_modules/.cache", "dist"})
	if !strings.Contains(cmd, `cd /mnt/bench/repo && find . -mindepth 1 \( -path ./node_modules/.cache -o -path ./dist \) -prune -o -printf`) ||
		strings.Count(cmd, "-prune") != 2 || strings.Contains(sessionTreeCommand("/w", []string{}), "-prune") {
		t.Fatalf("command %s", cmd)
	}
}

// The tree hash over a real listing (bash, GNU find and sha256sum): stable
// across runs, changed by a file's content or mode, unchanged by anything
// under an exclusion.
func TestSessionTreeHashOfARealTree(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("mode bits and GNU find: Linux only")
	}
	for _, tool := range []string{"bash", "find", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH: %v", tool, err)
		}
	}
	ws := t.TempDir()
	for p, c := range map[string]string{"src/a.js": "one\n", "src/b.js": "two\n", "node_modules/.cache/x": "c\n", "node_modules/m/i.js": "m\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("src/a.js", filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	hash := func() sessionTree {
		t.Helper()
		out, stderr, code, err := bashNode{}.Run(context.Background(), sessionTreeCommand(ws, []string{"node_modules/.cache"}))
		if err != nil || code != 0 {
			t.Fatalf("listing: exit %d %v %s", code, err, stderr)
		}
		h, err := sessionTreeHash(out)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := hash()
	if h.Files != 3 || h.Links != 1 || hash().Hash != h.Hash {
		t.Fatalf("%+v, again %+v", h, hash())
	}
	if err := os.WriteFile(filepath.Join(ws, "node_modules/.cache/x"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hash().Hash != h.Hash {
		t.Fatal("a change under the exclusion changed the hash")
	}
	if err := os.Chmod(filepath.Join(ws, "src/b.js"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := hash()
	if m.Hash == h.Hash {
		t.Fatal("a mode change did not change the hash")
	}
	if err := os.WriteFile(filepath.Join(ws, "src/a.js"), []byte("ONE\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := hash(); c.Hash == m.Hash || c.Hash == h.Hash {
		t.Fatal("a content change did not change the hash")
	}
}

// The step refuses what it cannot run as declared: no tree_exclude (an
// exclusion is never implied), an unknown mode, every without an interval,
// keep_last above 9, an env name the step sets itself.
func TestSessionParamsRefused(t *testing.T) {
	if _, _, err := sessionRunWith(t, &sessionNode{}, &sessionFakes{noObservation: true}, nil, nil, sessionParams(nil)); err == nil {
		t.Error("no observation before the session: not refused")
	}
	for what, over := range map[string]map[string]string{
		"no tree_exclude":      {"tree_exclude": "-"},
		"a mode":               {"checkpoint": "sometimes"},
		"every, no interval":   {"checkpoint": "every"},
		"keep_last 10":         {"keep_last": "10"},
		"env.ROUND":            {"env.ROUND": "1"},
		"an exclusion outside": {"tree_exclude": "../x"},
		"no step":              {"setup_steps": "", "rounds": "0"},
	} {
		if _, _, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(over)); err == nil {
			t.Errorf("%s: not refused", what)
		}
	}
	// tree_exclude none is a declaration: nothing left out, recorded so.
	_, recs, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"tree_exclude": "none", "checkpoint": "none"}))
	if err != nil {
		t.Fatal(err)
	}
	if tree := sessionLast(t, recs, "session_tree"); tree["outcome"] != tr.OutcomeOK || fmt.Sprint(tree["exclude"]) != "[]" || tree["tree_hash"] == nil {
		t.Fatalf("tree %v", tree)
	}
}

// The benchmark scenario at load: keep_last above 9 is refused (the
// product's 10 snapshots per volume), and the attach turns the holder's
// periodic cut, its scheduled snapshots and its maintenance pass off
// explicitly. The build phase refuses a host whose sha256sum has no -z
// (the tree hash needs it) before anything starts, by name.
func TestBenchSessionScenarioAtLoad(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/bench-coding-session.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	RegisterPack(r)
	// [P2-3] the commit is a full 40-hex id, refused at load otherwise (the
	// scenario's default "" included: it must be given).
	for _, c := range []string{"", "main", "0123456", strings.ToUpper(sessionCommit)} {
		s.Env["commit"] = c
		if p := tr.ValidateVars(s, r); len(p) != 1 || !strings.Contains(p[0].Error(), "commit") {
			t.Errorf("commit %q: %v", c, p)
		}
	}
	s.Env["commit"] = sessionCommit
	if p := tr.ValidateVars(s, r); len(p) != 0 {
		t.Fatalf("as written with a commit: %v", p)
	}
	// The step lists are space separated: the session splits them on any
	// whitespace, the build phase's script check by the shell's words; a
	// list in any other form (a tab, a newline, a doubled or edge space) is
	// refused at load, before anything is provisioned, so the check never
	// sees other tokens than the session runs.
	for _, k := range []string{"round_steps", "setup_steps"} {
		def := s.Env[k]
		for _, v := range []string{"edit\tbuild\ttest", "edit\nbuild\ntest", "edit  build test", " edit build", "edit\u00a0build"} {
			s.Env[k] = v
			if p := tr.ValidateVars(s, r); len(p) != 1 || !strings.Contains(p[0].Error(), k) {
				t.Errorf("%s %q: %v", k, v, p)
			}
		}
		s.Env[k] = def
	}
	s.Env["round_steps"] = "edit build test"
	if p := tr.ValidateVars(s, r); len(p) != 0 {
		t.Fatalf("round_steps space separated: %v", p)
	}
	s.Env["keep_last"] = "10"
	if p := tr.ValidateVars(s, r); len(p) != 1 || !strings.Contains(p[0].Error(), "keep_last") {
		t.Fatalf("keep_last 10: %v", p)
	}
	attaches := 0
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_op_attach" {
				attaches++
				if a.Params["chunk_capture_interval"] != "0" || a.Params["chunk_snapshot_schedule"] != "off" || a.Params["chunk_maintenance_interval"] != "0" {
					t.Errorf("attach %v: the holder's periodic cut, scheduled snapshots or maintenance pass not off", a.Params)
				}
			}
		}
	}
	if attaches != 1 {
		t.Fatalf("%d attaches", attaches)
	}
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_op_session" && (a.Params["env.HUSKY"] != "0" || a.Params["npm_cache"] != "{{ npm_cache }}" || a.Params["env.NPM_CACHE"] != "") {
				t.Errorf("session step %v: HUSKY=0 and npm_cache (not env.NPM_CACHE)", a.Params)
			}
		}
	}
	var build tr.Phase
	for _, ph := range s.Phases {
		if ph.Name == "build" {
			build = ph
		}
	}
	probe := -1
	for i, a := range build.Actions {
		if a.Action == "exec" && strings.Contains(a.Params["cmd"], "sha256sum -z") && strings.Contains(a.Params["cmd"], "does not support -z") {
			probe = i
		}
	}
	if probe < 0 {
		t.Fatal("the build phase has no named sha256sum -z check")
	}
	// [P2-4] the repository at commit must have the build and test scripts
	// the round steps name; [P2-5] the isolation's tools are checked.
	cmd := build.Actions[probe].Params["cmd"]
	for _, w := range []string{"scripts.build", "scripts.test", "unshare ip;", "for st in $ROUND_STEPS; do", `case "$st" in`} {
		if !strings.Contains(cmd, w) {
			t.Errorf("the build phase's input check lacks %q", w)
		}
	}
	for i, a := range build.Actions[:probe] {
		if a.Action == "v3_op_session" || strings.Contains(a.Params["cmd"], "build-bins.sh") {
			t.Fatalf("step %d runs before the sha256sum -z check", i)
		}
	}
}

// The attach accepts chunk_maintenance_interval 0 (the product's flag: 0
// disables the whole maintenance pass), passes it to the holder and
// records it in its invocation like the periodic cut and the schedule.
func TestAttachMaintenanceIntervalZero(t *testing.T) {
	p := map[string]string{"volume": "v1", "guest_connect_variant": "csi_plain", "chunk_maintenance_interval": "0"}
	r := runEq(t, blockActions.Handler("v3_op_attach"), eqCase{name: "maintenance off", params: p, vars: map[string]string{"guest_connect_variant": "csi_plain"}, rules: attachRules(nil)}, false)
	var maint any = "(no invoke)"
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryInvoke && rec.Verb == "attach" {
			maint = rec.Args["chunk_maintenance_interval"]
		}
	}
	launched := false
	for _, c := range r.calls {
		if strings.Contains(c, "--chunk-maintenance-interval 0 ") || strings.Contains(c, "'--chunk-maintenance-interval' '0'") || strings.Contains(c, `"--chunk-maintenance-interval","0"`) {
			launched = true
		}
	}
	if r.err != nil || maint != "0" || !launched {
		t.Fatalf("err %v, recorded %v, launched with 0: %v", r.err, maint, launched)
	}
}

// [P1-1] A checkpoint is taken only after its guest sync answered ok: a
// sync refused or unknown invokes no snapshot; its cycle is recorded
// incomplete (checkpoint_cycle outcome incomplete, the sync's answer),
// counted apart from the checkpoints, and the driver goes on. The step's
// value is the worst of the steps' and the incomplete syncs' outcomes.
func TestSessionSyncNotOKTakesNoCheckpoint(t *testing.T) {
	node := &sessionNode{syncs: []string{tr.OutcomeOK, tr.OutcomeRefused, tr.OutcomeUnknown, tr.OutcomeOK}}
	out, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d", "rounds": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, sessionTrace(recs, false), []string{"retain_policy - ok", "step a", "sync cp1", "snapshot cp1 ok", "step b", "sync cp2", "incomplete cp2 sync refused",
		"step c", "sync cp3", "incomplete cp3 sync unknown", "step d", "sync cp4", "snapshot cp4 ok"})
	end := sessionLast(t, recs, "session_end")
	if out["value"] != tr.OutcomeUnknown || end["outcome"] != tr.OutcomeUnknown || end["checkpoints_ok"] != float64(2) || end["checkpoints_incomplete"] != float64(2) ||
		end["steps_run"] != float64(4) {
		t.Fatalf("value %v end %v", out, end)
	}
	// A refused sync alone: refused.
	out, _, err = sessionRunWith(t, &sessionNode{syncs: []string{tr.OutcomeRefused}}, nil, nil, nil, sessionParams(map[string]string{"setup_steps": "a b", "rounds": "0"}))
	if err != nil || out["value"] != tr.OutcomeRefused {
		t.Fatalf("value %v %v", out, err)
	}
}

// [P1-2] An unknown checkpoint keeps its slot until a typed reading names
// it: a retention inventory that does not list it does not free it (it
// may publish after that inventory), so the count stays a bound and no
// checkpoint is admitted that could pass 10. One that a later inventory
// names is settled: counted from it, the count exact again.
func TestSessionUnknownCheckpointStaysReservedUntilNamed(t *testing.T) {
	f := &sessionFakes{snap: map[string][]string{"cp9": {"late"}}, retain: []string{tr.OutcomeOK, tr.OutcomeRefused},
		retire: map[string][]string{"cp2": {tr.OutcomeRefused}}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l", "rounds": "0", "keep_last": "8"}))
	if err != nil {
		t.Fatal(err)
	}
	if f.maxHead > 10 {
		t.Fatalf("HEAD held %d snapshots", f.maxHead)
	}
	var lines []string
	for _, l := range sessionTrace(recs, false) {
		if strings.HasPrefix(l, "retired") || strings.HasPrefix(l, "skip") || strings.HasPrefix(l, "snapshot cp9") || strings.HasPrefix(l, "snapshot cp1") {
			lines = append(lines, l)
		}
	}
	// cp9 lands behind cp11's refused retention; the observation before
	// cp11's fallback delete lists it, which settles it live (a pending name
	// a listing shows is settled). At step 12 the cap is met with nothing
	// pending but more own checkpoints than keep_last: the look at the cap
	// retries the retirements (retention refused, the delete refused
	// again), still 10, the checkpoint not taken.
	sessionWant(t, lines, []string{"snapshot cp1 ok", "snapshot cp9 unknown", "snapshot cp10 ok", "retired retention ok live 9",
		"snapshot cp11 ok", "retired retention refused live 10", "retired delete-fallback refused live 10",
		"retired retention refused live 10", "retired delete-fallback refused live 10", "skip 12 snapshot cap"})
	cycles := func(recs []tr.HistoryRecord) []string {
		var lives []string
		for _, r := range recs {
			if r.Verb == "checkpoint_cycle" {
				lives = append(lives, fmt.Sprint(r.Result["name"], "=", r.Result["live_after"], "/", r.Result["live_exact"]))
			}
		}
		return lives
	}
	// Named by a later inventory and KEPT: settled (it landed; a name lands
	// once), exact again.
	f = &sessionFakes{snap: map[string][]string{"cp3": {"landed"}}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, cycles(recs), []string{"cp1=1/true", "cp2=2/true", "cp3=3/false", "cp4=2/true"})
	// Named and DELETED by that pass: not settled (a request still in flight
	// could make it again), reserved for the rest of the session, and the
	// cap counts it. cp3's pass deletes cp1 (and old1): 8 known, cp1
	// reserved, 9; cp4 makes 10; its retirements fail; the fifth checkpoint
	// is not taken. (Settled on that inventory, the count would be 9 and
	// the fifth admitted.)
	f = &sessionFakes{snap: map[string][]string{"cp1": {"landed"}}, retain: []string{"drop:cp1,old1", tr.OutcomeRefused},
		retire: map[string][]string{"cp2": {tr.OutcomeRefused}}, initial: []string{"old1", "old2", "old3", "old4", "old5", "old6", "old7"}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e", "rounds": "0", "keep_last": "8"}))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, cycles(recs), []string{"cp1=8/false", "cp2=9/false", "cp3=9/false", "cp4=10/false"})
	var tail []string
	for _, l := range sessionTrace(recs, false) {
		if strings.HasPrefix(l, "retired") || strings.HasPrefix(l, "skip") {
			tail = append(tail, l)
		}
	}
	// At step 5 the re-read's listing does not name cp1, but a retention pass
	// deleted it: it stays reserved; the 9 known live are over keep_last and
	// the retirements the re-read tries are refused: the checkpoint is not
	// taken.
	sessionWant(t, tail, []string{"retired retention ok live 9", "retired retention refused live 10", "retired delete-fallback refused live 10",
		"retired retention refused live 10", "retired delete-fallback refused live 10", "skip 5 snapshot cap"})
	if end := sessionLast(t, recs, "session_end"); fmt.Sprint(end["pending"]) != "map[cp1:deleted while unknown]" || end["live_exact"] != false {
		t.Fatalf("end %v", end)
	}
}

// [P2-3] The session pins its workspace at commit, a full 40-hex commit
// id: exported as COMMIT, recorded in session_end; anything else refused.
func TestSessionCommitIsAFullID(t *testing.T) {
	for _, c := range []string{"", "main", "HEAD", "0123456", strings.ToUpper(sessionCommit)} {
		if _, _, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"commit": c})); err == nil {
			t.Errorf("commit %q: not refused", c)
		}
	}
	if _, _, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"env.COMMIT": sessionCommit})); err == nil {
		t.Error("env.COMMIT beside commit: not refused")
	}
	_, recs, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none"}))
	if err != nil {
		t.Fatal(err)
	}
	if end := sessionLast(t, recs, "session_end"); end["commit"] != sessionCommit || fmt.Sprint(end["round_steps"]) != "[edit build test]" {
		t.Fatalf("end %v", end)
	}
}

// [P2-5] Every session step runs in a network namespace of its own
// (unshare --net): before the first step, the probe (the script's
// net-probe, to isolation_probe) must connect from the host and must not
// from inside, recorded as session_isolation (inside refused = isolated);
// otherwise the session does not start. Each step records network
// isolated.
func TestSessionStepsRunWithoutNetwork(t *testing.T) {
	node := &sessionNode{}
	_, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	iso := sessionLast(t, recs, "session_isolation")
	if iso["outcome"] != "isolated" || iso["inside"] != tr.OutcomeRefused || iso["outside"] != tr.OutcomeOK || iso["probe"] != "127.0.0.1:19600" {
		t.Fatalf("isolation %v", iso)
	}
	if st := sessionLast(t, recs, "session_step"); st["network"] != "isolated" {
		t.Fatalf("step %v", st)
	}
	for _, c := range node.cmds {
		if strings.Contains(c, "STEP=a") && !strings.Contains(c, " unshare --net bash ") {
			t.Fatalf("step outside a network namespace: %s", c)
		}
	}
	for what, n := range map[string]*sessionNode{"connects inside": {probeConnects: true}, "unreachable from the host": {probeUnreachable: true}} {
		_, recs, err := sessionRunWith(t, n, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
		if err == nil {
			t.Errorf("%s: the session started", what)
		}
		for _, r := range recs {
			if r.Verb == "session_step" {
				t.Errorf("%s: a step ran", what)
			}
		}
	}
	if _, _, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"isolation_probe": "-"})); err == nil {
		t.Error("no isolation_probe: not refused")
	}
}

// [P2-3, P2-4, P2-5] The step script pins and verifies the commit, builds
// with the repository's own build script (no --if-present: a missing one
// fails), and raises loopback in the step's network namespace.
func TestBenchSessionScript(t *testing.T) {
	b, err := os.ReadFile("../../scenarios/v3block/bench-coding-session.sh")
	if err != nil {
		t.Fatal(err)
	}
	sh := string(b)
	for _, w := range []string{`git -C "$ws" checkout --detach "$COMMIT"`, `[ "$(git -C "$ws" rev-parse HEAD)" = "$COMMIT" ]`, "npm run build\n", "ip link set lo up", "net-probe)"} {
		if !strings.Contains(sh, w) {
			t.Errorf("the script lacks %q", w)
		}
	}
	if strings.Contains(sh, "--if-present") {
		t.Error("the script builds with --if-present: a repository with no build script would pass as built")
	}
}

// sessionCacheBase is a staged npm cache's content files (path under
// _cacache -> content seed) and index lines (key -> integrity, in order;
// an empty integrity is cacache's deletion line).
var sessionCacheBase = map[string]string{
	"content-v2/sha512/aa/bb/ccdd": "left-pad tarball",
	"content-v2/sha512/11/22/3344": "prismjs deps tarball",
}

type sessionIndexLine struct{ key, integrity, time string }

var sessionIndexBase = []sessionIndexLine{
	{"make-fetch-happen:request-cache:https://registry.npmjs.org/left-pad/-/left-pad-1.3.0.tgz", "sha512-aabbccdd", "1"},
	{"make-fetch-happen:request-cache:https://registry.npmjs.org/gulp/-/gulp-4.0.2.tgz", "sha512-11223344", "2"},
}

// sessionCacheListing is a sessionCacheCommand listing of content (path ->
// seed) and index lines (nil: sessionIndexBase), content in reverse order.
func sessionCacheListing(content map[string]string, index []sessionIndexLine) string {
	if index == nil {
		index = sessionIndexBase
	}
	var paths []string
	for p := range content {
		paths = append(paths, p)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(paths)))
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "%064x  %s\x00", []byte(content[p]), p)
	}
	b.WriteString("END-CONTENT\x00")
	for _, l := range index {
		integ := `null`
		if l.integrity != "" {
			integ = `"` + l.integrity + `"`
		}
		fmt.Fprintf(&b, "0123abcd\t{\"key\":%q,\"integrity\":%s,\"time\":%s,\"size\":1}\n", l.key, integ, l.time)
	}
	b.WriteString("\x00END-INDEX\x00")
	return b.String()
}

// The npm cache's content hash: the sha256 of each content file (by its
// path under _cacache/content-v2) and each index key with the integrity it
// resolves to (the bucket's last line for the key; a deletion line drops
// it). Stable across reads and listing orders; a rewritten index line that
// changes only its time (npm touching an entry) leaves it; an added entry
// changes it. Access times are not in the listing at all.
func TestSessionNpmCacheHash(t *testing.T) {
	hash := func(l string) string {
		t.Helper()
		h, err := sessionCacheHash(l)
		if err != nil {
			t.Fatal(err)
		}
		return h.Hash
	}
	base := hash(sessionCacheListing(sessionCacheBase, nil))
	if base == "" || hash(sessionCacheListing(sessionCacheBase, nil)) != base {
		t.Fatal("not stable across two reads")
	}
	retimed := []sessionIndexLine{sessionIndexBase[0], sessionIndexBase[1], {sessionIndexBase[0].key, sessionIndexBase[0].integrity, "99"}}
	if hash(sessionCacheListing(sessionCacheBase, retimed)) != base {
		t.Error("an index line rewritten with a new time changed the hash")
	}
	added := map[string]string{"content-v2/sha512/ee/ff/0011": "new tarball"}
	for k, v := range sessionCacheBase {
		added[k] = v
	}
	if hash(sessionCacheListing(added, nil)) == base {
		t.Error("an added content entry did not change the hash")
	}
	if hash(sessionCacheListing(sessionCacheBase, append(append([]sessionIndexLine{}, sessionIndexBase...), sessionIndexLine{"k:new", "sha512-ee", "3"}))) == base {
		t.Error("an added index key did not change the hash")
	}
	changed := map[string]string{"content-v2/sha512/aa/bb/ccdd": "left-pad tarball, altered", "content-v2/sha512/11/22/3344": "prismjs deps tarball"}
	if hash(sessionCacheListing(changed, nil)) == base {
		t.Error("altered content did not change the hash")
	}
	// A deletion line drops its key: the same as never having it.
	withDel := append(append([]sessionIndexLine{}, sessionIndexBase...), sessionIndexLine{"k:gone", "sha512-99", "4"}, sessionIndexLine{"k:gone", "", "5"})
	if hash(sessionCacheListing(sessionCacheBase, withDel)) != base {
		t.Error("a key deleted in its bucket still counts")
	}
	for what, l := range map[string]string{"no end": strings.TrimSuffix(sessionCacheListing(sessionCacheBase, nil), "END-INDEX\x00"),
		"a bad index line": strings.Replace(sessionCacheListing(sessionCacheBase, nil), "0123abcd\t{", "0123abcd\t{x", 1)} {
		if _, err := sessionCacheHash(l); err == nil {
			t.Errorf("%s: hashed", what)
		}
	}
	if c := sessionCacheCommand("/srv/npm-cache"); !strings.HasPrefix(c, "cd /srv/npm-cache/_cacache && ") {
		t.Fatalf("command %s", c)
	}
}

// The same over a real cache directory (bash, find, sha256sum): an access
// time changed (touch -a) leaves the hash; a content file added changes it.
func TestSessionNpmCacheHashOfARealCache(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("GNU find and sha256sum: Linux only")
	}
	for _, tool := range []string{"bash", "find", "sha256sum", "touch"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH: %v", tool, err)
		}
	}
	dir := t.TempDir()
	files := map[string]string{"_cacache/content-v2/sha512/aa/bb/ccdd": "tarball", "_cacache/index-v5/12/34/5678": "0123abcd\t{\"key\":\"k:a\",\"integrity\":\"sha512-aa\",\"time\":1}\n",
		"_logs/2026-12-03-debug.log": "npm log"}
	for p, c := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		out, stderr, code, err := bashNode{}.Run(context.Background(), sessionCacheCommand(dir))
		if err != nil || code != 0 {
			t.Fatalf("listing: exit %d %v %s", code, err, stderr)
		}
		h, err := sessionCacheHash(out)
		if err != nil {
			t.Fatal(err)
		}
		return h.Hash
	}
	h := read()
	if out, err := exec.Command("touch", "-a", "-d", "2001-01-01", filepath.Join(dir, "_cacache/content-v2/sha512/aa/bb/ccdd")).CombinedOutput(); err != nil {
		t.Fatalf("touch: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "_logs/2026-12-03-debug.log"), []byte("another log"), 0o644); err != nil {
		t.Fatal(err)
	}
	if read() != h {
		t.Fatal("an access time or npm's own log changed the hash")
	}
	if err := os.WriteFile(filepath.Join(dir, "_cacache/content-v2/sha512/aa/bb/eeff"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if read() == h {
		t.Fatal("an added content file did not change the hash")
	}
}

// The staged npm cache (npm_cache, exported as NPM_CACHE) is hashed once
// before the first step and again after the session: session_inputs
// records each, session_end the hash beside the commit. A cache whose
// content changed during the session is recorded changed and the session
// is refused; a cache that cannot be read before the session stops it.
// Every step's environment is recorded in session_end (HUSKY=0 among it).
func TestSessionNpmCacheCheckedBeforeAndAfter(t *testing.T) {
	same := sessionCacheListing(sessionCacheBase, nil)
	node := &sessionNode{caches: []string{same, same}}
	out, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	var inputs []map[string]any
	for _, r := range recs {
		if r.Verb == "session_inputs" {
			inputs = append(inputs, r.Result)
		}
	}
	end := sessionLast(t, recs, "session_end")
	if len(inputs) != 2 || inputs[0]["when"] != "before" || inputs[1]["when"] != "after" || inputs[1]["changed"] != false ||
		inputs[0]["npm_cache_hash"] == nil || end["npm_cache_hash"] != inputs[0]["npm_cache_hash"] || end["npm_cache_changed"] != false || out["value"] != tr.OutcomeOK {
		t.Fatalf("value %v inputs %v end %v", out, inputs, end)
	}
	if fmt.Sprint(end["env"]) != "[HUSKY=0 MIRROR=/srv/mirror.git]" {
		t.Fatalf("env %v", end["env"])
	}
	for _, c := range node.cmds {
		if strings.Contains(c, "STEP=a ") && (!strings.Contains(c, " HUSKY=0 ") || !strings.Contains(c, " NPM_CACHE=/srv/npm-cache ")) {
			t.Fatalf("the step's environment: %s", c)
		}
	}
	// Changed during the session: recorded, refused.
	added := map[string]string{"content-v2/sha512/ee/ff/0011": "fetched"}
	for k, v := range sessionCacheBase {
		added[k] = v
	}
	out, recs, err = sessionRunWith(t, &sessionNode{caches: []string{same, sessionCacheListing(added, nil)}}, nil, nil, nil,
		sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	if after := sessionLast(t, recs, "session_inputs"); after["changed"] != true || out["value"] != tr.OutcomeRefused || sessionLast(t, recs, "session_end")["npm_cache_changed"] != true {
		t.Fatalf("value %v after %v", out, after)
	}
	// Unreadable before the session: no step runs.
	_, recs, err = sessionRunWith(t, &sessionNode{caches: []string{}}, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
	if err == nil {
		t.Fatal("an unreadable cache: the session started")
	}
	for _, r := range recs {
		if r.Verb == "session_step" {
			t.Fatal("a step ran")
		}
	}
	if _, _, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"env.NPM_CACHE": "/x"})); err == nil {
		t.Fatal("env.NPM_CACHE beside npm_cache: not refused")
	}
}

// The before-hash reads every cache file, so npm ci would run warm: after
// it and before the first step, the node's page cache is dropped (sync,
// then 3 into /proc/sys/vm/drop_caches) and the run says cache_state cold
// (session_inputs before, session_end). A drop that fails is not hidden:
// cache_state warm with its reason, and the session goes on.
func TestSessionCacheDroppedAfterTheHash(t *testing.T) {
	node := &sessionNode{}
	out, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	hash, drop, step := -1, -1, -1
	for i, c := range node.cmds {
		switch {
		case strings.Contains(c, "/_cacache && ") && hash < 0:
			hash = i
		case strings.Contains(c, "/proc/sys/vm/drop_caches"):
			drop = i
			if !strings.Contains(c, "sync && echo 3 > /proc/sys/vm/drop_caches") {
				t.Errorf("the drop: %s", c)
			}
		case strings.Contains(c, "STEP=a ") && step < 0:
			step = i
		}
	}
	if !(hash >= 0 && hash < drop && drop < step) {
		t.Fatalf("hash at %d, drop at %d, first step at %d: %v", hash, drop, step, node.cmds)
	}
	var before map[string]any
	for _, r := range recs {
		if r.Verb == "session_inputs" && r.Result["when"] == "before" {
			before = r.Result
		}
	}
	if before["cache_state"] != "cold" || sessionLast(t, recs, "session_end")["cache_state"] != "cold" || out["value"] != tr.OutcomeOK {
		t.Fatalf("value %v before %v", out, before)
	}
	// A failed drop: warm, with its reason; the session still runs.
	out, recs, err = sessionRunWith(t, &sessionNode{dropFails: true}, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Verb == "session_inputs" && r.Result["when"] == "before" {
			before = r.Result
		}
	}
	end := sessionLast(t, recs, "session_end")
	reason, _ := before["cache_state_reason"].(string)
	if before["cache_state"] != "warm" || !strings.Contains(reason, "Permission denied") || end["cache_state"] != "warm" || end["cache_state_reason"] != reason ||
		out["value"] != tr.OutcomeOK || end["steps_run"] != float64(1) {
		t.Fatalf("value %v before %v end %v", out, before, end)
	}
}

// A value the session did not measure is null, with why, never a default
// (false, 0, ""): an npm cache that cannot be read after the session
// leaves changed and the after-hash null in session_inputs and session_end
// (the session unknown); with no checkpoint driver, the live count and its
// exactness, the step's live and pending checkpoints and the retention
// policy are null; interval_seconds is null outside the every mode. Each
// null field is named in unmeasured with its why.
func TestSessionUnmeasuredIsNullNotADefault(t *testing.T) {
	same := sessionCacheListing(sessionCacheBase, nil)
	out, recs, err := sessionRunWith(t, &sessionNode{caches: []string{same, sessionCacheUnreadable}}, nil, nil, nil,
		sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a", "rounds": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	after := sessionLast(t, recs, "session_inputs")
	if after["when"] != "after" || !sessionNull(after, "changed") || !sessionNull(after, "npm_cache_hash") || after["why"] == nil || out["value"] != tr.OutcomeUnknown {
		t.Fatalf("value %v after %v", out, after)
	}
	end := sessionLast(t, recs, "session_end")
	un, _ := end["unmeasured"].(map[string]any)
	if !sessionNull(end, "npm_cache_changed") || !sessionNull(end, "npm_cache_hash_after") || un["npm_cache_changed"] == nil || un["npm_cache_hash_after"] == nil {
		t.Fatalf("end %v", end)
	}
	for _, k := range []string{"live", "live_exact", "own_live", "pending", "retention_policy", "interval_seconds"} {
		if !sessionNull(end, k) || un[k] == nil {
			t.Errorf("checkpoint none: %s is %v (unmeasured %v), want null with why", k, end[k], un[k])
		}
	}
	// per_step: the live count is measured; the interval is not.
	_, recs, err = sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"setup_steps": "a", "rounds": "0", "keep_last": "0"}))
	if err != nil {
		t.Fatal(err)
	}
	end = sessionLast(t, recs, "session_end")
	un, _ = end["unmeasured"].(map[string]any)
	if end["live"] != float64(1) || end["live_exact"] != true || !sessionNull(end, "interval_seconds") || un["interval_seconds"] == nil ||
		!sessionNull(end, "retention_policy") || un["retention_policy"] == nil {
		t.Fatalf("per_step end %v", end)
	}
}

// plan_seconds, the session's planned duration: no new round starts once
// it has passed since the session began (the round in progress finishes);
// the session then ends ok, stopped_by "planned duration", with the rounds
// run and how many steps were not run. session_seconds stays the hard
// bound (its expiry is still unknown); plan_seconds must be below it.
func TestSessionPlannedDurationStop(t *testing.T) {
	defer func(f func() time.Time) { sessionNow = f }(sessionNow)
	base, calls := time.Now(), 0
	// The clock as the step reads it: the session's start, then each new
	// round's check, 45 s apart.
	sessionNow = func() time.Time { calls++; return base.Add(time.Duration(calls-1) * 45 * time.Second) }
	out, recs, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "setup_steps": "a",
		"round_steps": "e b", "rounds": "10", "plan_seconds": "100", "session_seconds": "3800"}))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, sessionTrace(recs, false), []string{"step a", "step e", "step b", "step e", "step b"})
	end := sessionLast(t, recs, "session_end")
	if out["value"] != tr.OutcomeOK || end["outcome"] != tr.OutcomeOK || end["stopped_by"] != "planned duration" || end["rounds_run"] != float64(2) ||
		end["not_run_count"] != float64(16) || end["plan_seconds"] != float64(100) {
		t.Fatalf("value %v end %v", out, end)
	}
	// Every step run: stopped_by says so.
	sessionNow = time.Now
	_, recs, err = sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"checkpoint": "none", "plan_seconds": "100", "session_seconds": "6000"}))
	if err != nil {
		t.Fatal(err)
	}
	if end := sessionLast(t, recs, "session_end"); end["stopped_by"] != "all steps" || end["not_run_count"] != float64(0) {
		t.Fatalf("end %v", end)
	}
	// plan_seconds at or above the hard bound: refused.
	if _, _, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(map[string]string{"plan_seconds": "3600", "session_seconds": "3600"})); err == nil {
		t.Fatal("plan_seconds not below session_seconds: not refused")
	}
}

// The planned duration's slack is derived, not guessed: a round that
// starts just before plan_seconds may run every one of its steps to its
// bound (and, per step, its kill and the runner's wait), with the
// checkpoint in flight and its retirements; session_seconds must cover
// plan_seconds plus that, else the step is refused. Scaled: one "second"
// is 10 ms here.
func TestSessionPlanSlackIsDerived(t *testing.T) {
	defer func(d time.Duration) { sessionSecond = d }(sessionSecond)
	sessionSecond = 10 * time.Millisecond
	// One round of three steps, each bounded at 30, and its kill and wait
	// (10 + 30): 210 of slack; with no checkpoint, nothing more.
	params := map[string]string{"checkpoint": "none", "setup_steps": "a", "round_steps": "e b t", "rounds": "50", "step_timeout_seconds": "30",
		"plan_seconds": "50"}
	refused := map[string]string{"session_seconds": "259"}
	for k, v := range params {
		refused[k] = v
	}
	if _, _, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(refused)); err == nil || !strings.Contains(err.Error(), "slack") {
		t.Fatalf("session_seconds below plan_seconds and the derived slack: %v", err)
	}
	// A round that starts just before the plan and crosses it, every step
	// on time (200 ms each): a planned stop, ok, within the bound.
	ok := map[string]string{"session_seconds": "260"}
	for k, v := range params {
		ok[k] = v
	}
	node := &sessionNode{delay: map[string]time.Duration{"a": 300 * time.Millisecond, "e": 200 * time.Millisecond, "b": 200 * time.Millisecond, "t": 200 * time.Millisecond}}
	out, recs, err := sessionRunWith(t, node, nil, nil, nil, sessionParams(ok))
	if err != nil {
		t.Fatal(err)
	}
	end := sessionLast(t, recs, "session_end")
	if out["value"] != tr.OutcomeOK || end["stopped_by"] != "planned duration" || end["rounds_run"] != float64(1) || end["plan_slack_seconds"] != float64(210) {
		t.Fatalf("value %v end %v: the round crossing the plan finishes, a planned stop", out, end)
	}
	// The hard bound still ends a session that overruns it: unknown, never a planned stop.
	block := make(chan struct{})
	defer close(block)
	out, recs, err = sessionRunWith(t, &sessionNode{block: map[string]chan struct{}{"b": block}}, nil, nil, nil, sessionParams(ok))
	if err != nil {
		t.Fatal(err)
	}
	if end := sessionLast(t, recs, "session_end"); out["value"] != tr.OutcomeUnknown || end["stopped_by"] == "planned duration" {
		t.Fatalf("value %v end %v: the hard bound's expiry is unknown", out, end)
	}
}

// The soak's planned session fits its bounds: session_seconds covers
// plan_seconds and the slack the step derives from its own settings, the
// session step's timeout covers session_seconds and the step's own runner
// deadline, and the scenario's timeout covers the step's.
func TestSoak24hSessionBoundsFit(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/soak-24h.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var ses tr.Action
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_op_session" {
				ses = a
			}
		}
	}
	params := map[string]string{}
	for k, v := range ses.Params {
		if m := varRef.FindStringSubmatch(v); m != nil && m[0] == v {
			v = s.Env[m[1]]
		}
		params[k] = v
	}
	// The run's own values (set by its plan, or given at the run) stand in.
	actx := &tr.ActionContext{Vars: map[string]string{"work": "/root/soak24-run-t", "runner_src": "/r", "master_port": "21003"}}
	params["npm_cache"], params["env.MIRROR"] = "/srv/npm-cache", "/srv/prism.git"
	c, err := sessionParse(tr.Action{Action: "v3_op_session", Params: params}, actx)
	if err != nil {
		t.Fatalf("the soak's session settings refused: %v", err)
	}
	slack, err := sessionPlanSlack(c)
	if err != nil {
		t.Fatal(err)
	}
	if c.sessionBound < c.plan+slack {
		t.Fatalf("session_seconds %v below plan %v + slack %v", c.sessionBound, c.plan, slack)
	}
	deadline, err := runnerDeadline("v3_op_session", params)
	if err != nil {
		t.Fatal(err)
	}
	stepTimeout, err := time.ParseDuration(ses.Timeout)
	if err != nil || stepTimeout < deadline {
		t.Fatalf("the session step's timeout %q below its runner deadline %v", ses.Timeout, deadline)
	}
	if s.Timeout.Duration < stepTimeout+time.Hour {
		t.Fatalf("the scenario's timeout %v leaves under an hour beside the session step's %v", s.Timeout.Duration, stepTimeout)
	}
}

// Snapshots that answered unknown hold their slots only until a typed
// reading names them: at the cap with names pending, the session re-reads
// the volume's snapshot listing (at most once a minute) before it skips.
// A pending name the complete listing shows is known live (and keep_last
// may retire it); one a complete listing does not show frees its slot; an
// unreadable listing changes nothing. Each re-read is one observe record
// checkpoint_pending_reread. Two unknown snapshots at the cap no longer
// stop checkpointing for good.
func TestSessionPendingSnapshotsAreReread(t *testing.T) {
	steps := sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l m n", "rounds": "0", "keep_last": "8"})
	run := func(f *sessionFakes) ([]string, []tr.HistoryRecord) {
		_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, steps)
		if err != nil {
			t.Fatal(err)
		}
		return sessionTrace(recs, false), recs
	}
	rereads := func(recs []tr.HistoryRecord) []map[string]any {
		var out []map[string]any
		for _, r := range recs {
			if r.Verb == "checkpoint_pending_reread" {
				out = append(out, r.Result)
			}
		}
		return out
	}
	has := func(trace []string, l string) bool { return slices.Contains(trace, l) }
	// cp9 and cp10 unknown and not in the listing: absence settles nothing
	// (an unknown create can still publish), both stay reserved, no
	// checkpoint is taken.
	trace, recs := run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}, preObserve: true, regen: 1})
	rr := rereads(recs)
	if has(trace, "snapshot cp11 ok") || len(rr) != 1 {
		t.Fatalf("absent: trace %v rereads %v: absence frees no slot", trace, rr)
	}
	if res, _ := rr[0]["resolved"].(map[string]any); !strings.HasPrefix(fmt.Sprint(res["cp9"]), "reserved") ||
		!strings.HasPrefix(fmt.Sprint(res["cp10"]), "reserved") || rr[0]["listing_complete"] != true {
		t.Fatalf("absent: the re-read record %v", rr[0])
	}
	// cp9 and cp10 unknown but landed: the listing names them, they count as
	// known live, and keep_last retires down to 8 before cp11.
	trace, recs = run(&sessionFakes{snap: map[string][]string{"cp9": {"landed"}, "cp10": {"landed"}}})
	rr = rereads(recs)
	if !has(trace, "snapshot cp11 ok") || len(rr) != 1 {
		t.Fatalf("landed: trace %v rereads %v", trace, rr)
	}
	if res, _ := rr[0]["resolved"].(map[string]any); res["cp9"] != "live" || res["cp10"] != "live" {
		t.Fatalf("landed: the re-read record %v", rr[0])
	}
	// An unreadable listing changes nothing, recorded: still at the cap.
	trace, recs = run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}, observe: []string{"unreadable"}})
	rr = rereads(recs)
	if has(trace, "snapshot cp11 ok") || len(rr) != 1 || rr[0]["listing_complete"] != false || rr[0]["why"] == nil {
		t.Fatalf("unreadable: trace %v rereads %v", trace, rr)
	}
	if end := sessionLast(t, recs, "session_end"); end["skipped_snapshot_cap"] != float64(4) {
		t.Fatalf("unreadable: end %v", end)
	}
}

// Review round 1: a complete listing that omits a pending name frees its
// slot only when HEAD's generation is past the one the session saw before
// that checkpoint was sent (every HEAD change is conditional on it, so the
// request can no longer land unseen) and HEAD has no open snapshot
// activity. Otherwise it stays reserved: a checkpoint can still land after
// the runner's timeout.
func TestSessionPendingReleasedOnlyPastItsGeneration(t *testing.T) {
	steps := sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l m n", "rounds": "0", "keep_last": "8"})
	run := func(f *sessionFakes) ([]string, []tr.HistoryRecord) {
		_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, steps)
		if err != nil {
			t.Fatal(err)
		}
		if f.maxHead > sessionSnapshotCap {
			t.Fatalf("HEAD held %d snapshots: a slot freed early let the cap be passed", f.maxHead)
		}
		return sessionTrace(recs, false), recs
	}
	resolved := func(recs []tr.HistoryRecord) map[string]any {
		for _, r := range recs {
			if r.Verb == "checkpoint_pending_reread" {
				m, _ := r.Result["resolved"].(map[string]any)
				return m
			}
		}
		t.Fatal("no re-read")
		return nil
	}
	// cp9 answers unknown and lands later (after the listing that omitted
	// it); cp10 answers unknown. No HEAD transition after they were sent:
	// both stay reserved, no checkpoint is admitted that the late cp9 would
	// push over the cap, and none is refused.
	trace, recs := run(&sessionFakes{snap: map[string][]string{"cp9": {"late"}, "cp10": {tr.OutcomeUnknown}}, preObserve: true})
	if r := resolved(recs); !strings.HasPrefix(fmt.Sprint(r["cp9"]), "reserved") || !strings.HasPrefix(fmt.Sprint(r["cp10"]), "reserved") {
		t.Fatalf("late: resolved %v", r)
	}
	for _, l := range trace {
		if strings.HasPrefix(l, "snapshot cp11") || strings.Contains(l, "refused") && strings.HasPrefix(l, "snapshot") {
			t.Fatalf("late: %s after the re-read: the slots stayed reserved, nothing is taken or refused", l)
		}
	}
	// The generation advanced past both, but HEAD has an open snapshot
	// activity: still reserved.
	_, recs = run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}, preObserve: true, regen: 1, activity: "snap"})
	if r := resolved(recs); !strings.HasPrefix(fmt.Sprint(r["cp9"]), "reserved") {
		t.Fatalf("open activity: resolved %v", r)
	}
	// No generation seen before they were sent: still reserved.
	_, recs = run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}, regen: 1})
	if r := resolved(recs); !strings.HasPrefix(fmt.Sprint(r["cp9"]), "reserved") {
		t.Fatalf("no generation before: resolved %v", r)
	}
	// The generation advanced past both and nothing is open: still reserved
	// (review round 2: the product's create is not conditional on the
	// generation its request saw, so absence settles nothing).
	trace, recs = run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}, preObserve: true, regen: 1})
	if r := resolved(recs); !strings.HasPrefix(fmt.Sprint(r["cp9"]), "reserved") || slices.Contains(trace, "snapshot cp11 ok") {
		t.Fatalf("advanced: resolved %v trace %v", r, trace)
	}
}

// Review round 2: the product's snapshot create is not conditional on the
// generation the request saw (the holder re-reads HEAD and commits the
// pending name at the generation it then finds), so an absent listing
// never settles an unknown create, whatever HEAD's generation and
// activity. Control: a held create (cp9) is absent at the re-read, with
// HEAD's generation advanced and nothing open; it lands later, after a
// later checkpoint is proposed. The driver must never undercount live
// plus outstanding creates: HEAD never passes the cap, and no checkpoint
// is admitted while cp9 is outstanding.
func TestSessionAbsentListingNeverSettlesAnUnknownCreate(t *testing.T) {
	f := &sessionFakes{snap: map[string][]string{"cp9": {"late"}, "cp10": {tr.OutcomeUnknown}}, preObserve: true, regen: 1}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l m n", "rounds": "0", "keep_last": "8"}))
	if err != nil {
		t.Fatal(err)
	}
	if f.maxHead > sessionSnapshotCap {
		t.Fatalf("HEAD held %d snapshots: an outstanding create was counted out", f.maxHead)
	}
	for _, r := range recs {
		if r.Verb == "checkpoint_pending_reread" {
			res, _ := r.Result["resolved"].(map[string]any)
			for _, n := range []string{"cp9", "cp10"} {
				if !strings.HasPrefix(fmt.Sprint(res[n]), "reserved") {
					t.Fatalf("%s resolved %v at a re-read: absence settles nothing", n, res[n])
				}
			}
		}
	}
	for _, l := range sessionTrace(recs, false) {
		if strings.HasPrefix(l, "snapshot cp11") {
			t.Fatalf("%s: a checkpoint admitted while cp9 and cp10 are outstanding", l)
		}
	}
}

// Review round 3: an unknown checkpoint is settled by its own request:
// at the cap the session resubmits each pending (not named) checkpoint
// with the same request id, a replay in the product, and its typed answer
// settles the slot: succeeded, the name is live; refused, the slot is
// freed; anything else (still running, unknown), reserved. Absence alone
// settles nothing, and a create that lands late is never undercounted.
func TestSessionUnknownCheckpointSettledByItsRequest(t *testing.T) {
	steps := sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l m n", "rounds": "0", "keep_last": "8"})
	run := func(f *sessionFakes) ([]string, map[string]any) {
		_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, steps)
		if err != nil {
			t.Fatal(err)
		}
		if f.maxHead > sessionSnapshotCap {
			t.Fatalf("HEAD held %d snapshots: a create was undercounted", f.maxHead)
		}
		// A resubmit carries the original's request id, so it replays: no
		// name is published twice.
		for name, ids := range f.ids {
			for _, id := range ids[1:] {
				if id != ids[0] {
					t.Fatalf("%s: requests carried ids %v: a resubmit carries the original's", name, ids)
				}
			}
		}
		if f.dups != 0 {
			t.Fatalf("%d name(s) published twice: %v", f.dups, f.published)
		}
		var resolved map[string]any
		for _, r := range recs {
			if r.Verb == "checkpoint_pending_reread" && resolved == nil {
				resolved, _ = r.Result["resolved"].(map[string]any)
			}
		}
		return sessionTrace(recs, false), resolved
	}
	// The resubmit answers succeeded: live, counted, keep_last retires, cp11 taken.
	trace, res := run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown, tr.OutcomeOK}, "cp10": {tr.OutcomeUnknown, tr.OutcomeOK}}})
	if !strings.HasPrefix(fmt.Sprint(res["cp9"]), "live") || !strings.HasPrefix(fmt.Sprint(res["cp10"]), "live") || !slices.Contains(trace, "snapshot cp11 ok") {
		t.Fatalf("succeeded: resolved %v trace %v", res, trace)
	}
	// The resubmit answers refused: freed, cp11 taken.
	trace, res = run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown, tr.OutcomeRefused}, "cp10": {tr.OutcomeUnknown, tr.OutcomeRefused}}})
	if !strings.HasPrefix(fmt.Sprint(res["cp9"]), "freed") || !strings.HasPrefix(fmt.Sprint(res["cp10"]), "freed") || !slices.Contains(trace, "snapshot cp11 ok") {
		t.Fatalf("refused: resolved %v trace %v", res, trace)
	}
	// Still running (the resubmit answers unknown): reserved, nothing taken.
	trace, res = run(&sessionFakes{snap: map[string][]string{"cp9": {tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}})
	if !strings.HasPrefix(fmt.Sprint(res["cp9"]), "reserved") || slices.Contains(trace, "snapshot cp11 ok") {
		t.Fatalf("running: resolved %v trace %v", res, trace)
	}
	// A late-landing create whose resubmit answers succeeded: the resubmit
	// replays (same id), the name is published once, when it lands.
	trace, res = run(&sessionFakes{snap: map[string][]string{"cp9": {"late", tr.OutcomeOK}, "cp10": {tr.OutcomeUnknown, tr.OutcomeOK}}})
	if !strings.HasPrefix(fmt.Sprint(res["cp9"]), "live") {
		t.Fatalf("late, then succeeded: resolved %v trace %v", res, trace)
	}
	// A late-landing create whose resubmit answers unknown: reserved, never
	// undercounted (HEAD never above the cap, checked by run).
	trace, res = run(&sessionFakes{snap: map[string][]string{"cp9": {"late", tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}})
	if !strings.HasPrefix(fmt.Sprint(res["cp9"]), "reserved") || slices.Contains(trace, "snapshot cp11 ok") {
		t.Fatalf("late: resolved %v trace %v", res, trace)
	}
}

// Review round 4: the replay above rests on the request id the declared
// command carries, not on the name. Negative control: when a resubmit
// carries a different id, the product (the fake) does not replay: it is a
// new create, and the late original lands too, so the name is published
// twice; the checks of the settlement control see it.
func TestSessionResubmitReplaysOnlyBySameRequestID(t *testing.T) {
	f := &sessionFakes{snap: map[string][]string{"cp9": {"late", tr.OutcomeOK}, "cp10": {tr.OutcomeUnknown, tr.OutcomeOK}},
		changeID: func(name string, nth int, id string) string {
			if nth > 0 {
				return id + "-again"
			}
			return id
		}}
	_, _, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l m n", "rounds": "0", "keep_last": "8"}))
	if err != nil {
		t.Fatal(err)
	}
	if f.dups == 0 || f.published["cp9"] < 2 {
		t.Fatalf("with a changed id the resubmit was replayed (published %v): the replay must depend on the id", f.published)
	}
	if ids := f.ids["cp9"]; len(ids) < 2 || ids[0] == ids[1] {
		t.Fatalf("cp9's requests carried %v", ids)
	}
}

// A fallback delete is placeable: the history checker (C6) places an
// unknown snapshot_delete by a clean baseline, the latest observation of
// its volume before its invoke with nothing that may change the volume in
// between. The cycle's own checkpoint snapshot changes it, so every
// fallback delete is preceded by a typed observation of its volume (its
// snapshot listing read) after the cycle's snapshot and retention, and
// before the delete's invoke. An observation that is not ok (an error, no
// observation record, its listing unreadable: a master outage) sends no
// delete this cycle: one checkpoint_retire record, delete-fallback,
// outcome not_sent, saying why. Seen on a 24 h soak: a retention answered
// unknown in a master outage, the fallback delete right after it answered
// unknown, and C6 could never place it.
func TestSessionFallbackDeleteIsPrecededByAnObservation(t *testing.T) {
	baseline := func(t *testing.T, recs []tr.HistoryRecord) {
		t.Helper()
		lastSnapEnd, lastObs, deletes := uint64(0), uint64(0), 0
		inv := map[uint64]tr.HistoryRecord{}
		for _, r := range recs {
			switch {
			case r.Kind == "invoke":
				inv[r.Seq] = r
				if r.Verb == "snapshot_delete" {
					deletes++
					if lastObs == 0 || lastObs < lastSnapEnd {
						t.Fatalf("snapshot_delete seq %d (%v): no observation of its volume after the cycle's snapshot (completed seq %d; last observation seq %d)", r.Seq, r.Args["name"], lastSnapEnd, lastObs)
					}
				}
			case r.Kind == "complete" && inv[r.Of].Verb == "snapshot":
				lastSnapEnd = r.Seq
			case r.Kind == "complete" && inv[r.Of].Verb == "retain":
				lastSnapEnd = max(lastSnapEnd, r.Seq)
			case r.Kind == "observe" && r.Verb == "observe" && r.Result["snapshots"] != nil:
				lastObs = r.Seq
			}
		}
		if deletes == 0 {
			t.Fatal("no fallback delete ran: the control judges nothing")
		}
	}
	// Retention unknown (the outage), then refused, then ok leaving too many:
	// each fallback delete has its observation.
	f := &sessionFakes{retain: []string{tr.OutcomeUnknown, tr.OutcomeRefused, "noop"}, retire: map[string][]string{"cp1": {tr.OutcomeUnknown}}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	baseline(t, recs)
	// The observation before the delete not ok (its listing unreadable):
	// no delete is sent; the cycle records why.
	f = &sessionFakes{retain: []string{tr.OutcomeUnknown}, observe: []string{"unreadable"}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Kind == "invoke" && r.Verb == "snapshot_delete" {
			t.Fatalf("a delete was sent after an observation that was not ok: seq %d", r.Seq)
		}
	}
	if r := sessionLast(t, recs, "checkpoint_retire"); r["retirement_path"] != "delete-fallback" || r["outcome"] != "not_sent" ||
		!strings.Contains(fmt.Sprint(r["why"]), "listing") {
		t.Fatalf("retire %v", r)
	}
}

// A checkpoint cycle ends inside its derived bound (sessionCycleBound) even
// when every typed operation it sends takes its whole declared deadline:
// the cycle's cost is the guest sync's term of the bound plus, for each
// operation it sent between its sync step and its checkpoint_cycle record,
// that action's runner deadline (each observation included). The cycles
// here retire by fallback deletes, several in one cycle (a refused delete
// holds the own checkpoints until it is answered ok), each with its
// observation before it; the plan's slack is derived from this bound, so a
// bound that trails what a cycle sends ends the session unknown where it
// should stop as planned.
func TestSessionCycleFitsItsBound(t *testing.T) {
	params := sessionParams(map[string]string{"setup_steps": "a b c d e f g h i", "rounds": "0", "keep_last": "2"})
	f := &sessionFakes{retain: []string{tr.OutcomeRefused}, retire: map[string][]string{"cp1": {tr.OutcomeRefused, tr.OutcomeRefused, tr.OutcomeRefused, tr.OutcomeRefused, tr.OutcomeOK}}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, params)
	if err != nil {
		t.Fatal(err)
	}
	c, err := sessionParse(tr.Action{Action: "v3_op_session", Params: params}, &tr.ActionContext{Vars: map[string]string{"work": "/w", "runner_src": "/r"}})
	if err != nil {
		t.Fatal(err)
	}
	bound, why, err := sessionCycleBound(c)
	if err != nil {
		t.Fatal(err)
	}
	sync := c.syncBound + (sessionKillAfterSeconds+sessionWaitGraceSeconds)*sessionSecond
	deadline := func(action string) time.Duration {
		d, err := runnerDeadline(action, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	action := map[string]string{"snapshot": "v3_op_snapshot", "retain": "v3_op_retain", "snapshot_delete": "v3_op_snapshot_delete"}
	var open string
	var cost time.Duration
	most := 0
	deletes := 0
	for _, r := range recs {
		switch {
		case r.Verb == "session_step" && r.Result["kind"] == "sync":
			open, cost, deletes = fmt.Sprint(r.Result["checkpoint"]), sync, 0
		case open == "":
		case r.Kind == "invoke":
			a, ok := action[r.Verb]
			if !ok {
				t.Fatalf("a cycle sent %s, an operation this test does not price", r.Verb)
			}
			cost += deadline(a)
			if r.Verb == "snapshot_delete" {
				deletes++
			}
		case r.Kind == "observe" && r.Verb == "observe":
			cost += deadline("v3_op_observe")
		case r.Verb == "checkpoint_cycle":
			if cost > bound {
				t.Errorf("cycle %s: %d delete(s), every operation at its deadline costs %v, over its bound %v (%s)", open, deletes, cost, bound, why)
			}
			most, open = max(most, deletes), ""
		}
	}
	if most < 2 {
		t.Fatalf("no cycle ran two fallback deletes (most %d): the control judges nothing", most)
	}
}

// A transient outage that fills the cap does not end the session's
// checkpoints. Two cycles in a row meet a master that does not answer:
// retention answers unknown and the observation before the fallback delete
// is unreadable, so nothing is retired and the live count reaches the cap
// (seen in a 24 h soak: checkpoints stopped at 4.3 h for the rest of the
// session). At the cap, with no cycle in flight and more own checkpoints
// than keep_last, the step looks again (an observation of the volume, then
// the retirements, as after a checkpoint), at most once a re-read period.
// The master back, live returns under the cap and the next step
// checkpoints. Red control: the master still down, the cap holds (nothing
// is deleted without its observation, nothing taken past the cap).
func TestSessionCapRecoversAfterATransientOutage(t *testing.T) {
	params := sessionParams(map[string]string{"setup_steps": "a b c d e f g h i j k l", "rounds": "0", "keep_last": "8"})
	f := &sessionFakes{retain: []string{tr.OutcomeUnknown, tr.OutcomeUnknown, tr.OutcomeOK}, observe: []string{"unreadable", "unreadable", "ok"}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, params)
	if err != nil {
		t.Fatal(err)
	}
	var trace []string
	for _, l := range sessionTrace(recs, false) {
		if strings.HasPrefix(l, "skip") || strings.HasPrefix(l, "snapshot cp1") {
			trace = append(trace, l)
		}
	}
	if !slices.Contains(trace, "snapshot cp11 ok") {
		t.Fatalf("no checkpoint after the outage filled the cap: %v", trace)
	}
	if f.maxHead > sessionSnapshotCap {
		t.Fatalf("the cap was passed: %d live", f.maxHead)
	}
	if r := sessionLast(t, recs, "checkpoint_pending_reread"); r["listing_complete"] != true {
		t.Fatalf("the look at the cap: %v", r)
	}

	// Near the plan's end (30 min left, less than the look's bound): a look
	// with no pending name sends no resubmit, its bound is at most a
	// cycle's, and a look and a cycle never run together (no cycle in flight,
	// none starts at the cap), so it stands where the cycle would, inside
	// the slack's one cycle: it still runs, and the session recovers.
	planned := map[string]string{}
	for k, v := range params {
		planned[k] = v
	}
	planned["plan_seconds"], planned["session_seconds"] = "1800", "60000"
	f = &sessionFakes{retain: []string{tr.OutcomeUnknown, tr.OutcomeUnknown, tr.OutcomeOK}, observe: []string{"unreadable", "unreadable", "ok"}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, planned)
	if err != nil {
		t.Fatal(err)
	}
	took := false
	for _, r := range recs {
		took = took || (r.Kind == "invoke" && r.Verb == "snapshot" && r.Args["name"] == "cp11")
	}
	if !took {
		t.Fatal("30 min before the plan's end, a look with no pending name did not run: no checkpoint after the cap")
	}

	// Three pending names (each a resubmit), less than their look's bound
	// left in the plan, and that bound above a cycle's: no look starts (the
	// plan's slack holds one cycle, not this look), the cap holds.
	pend := map[string]string{"setup_steps": "a b c d e f g h i j k l", "rounds": "0", "keep_last": "7", "plan_seconds": "1800", "session_seconds": "60000"}
	for k, v := range sessionParams(nil) {
		if _, set := pend[k]; !set {
			pend[k] = v
		}
	}
	f = &sessionFakes{snap: map[string][]string{"cp8": {tr.OutcomeUnknown}, "cp9": {tr.OutcomeUnknown}, "cp10": {tr.OutcomeUnknown}}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, pend)
	if err != nil {
		t.Fatal(err)
	}
	capped := 0
	for _, r := range recs {
		if r.Verb == "checkpoint_pending_reread" {
			t.Fatalf("a look with three pending names past the plan's room: %v", r.Result)
		}
		if r.Verb == "checkpoint_skipped" && r.Result["reason"] == "snapshot cap" {
			capped++
		}
	}
	if capped == 0 {
		t.Fatal("three pending names did not reach the cap: the control judges nothing")
	}

	// Red control: the master stays down (retention unknown, every
	// observation unreadable): no delete is sent, the cap holds.
	f = &sessionFakes{retain: []string{tr.OutcomeUnknown}, observe: []string{"unreadable"}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, params)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Kind == "invoke" && (r.Verb == "snapshot_delete" || (r.Verb == "snapshot" && r.Args["name"] == "cp11")) {
			t.Fatalf("the master down: %s %v sent", r.Verb, r.Args["name"])
		}
	}
	if end := sessionLast(t, recs, "session_end"); end["skipped_snapshot_cap"] != float64(2) {
		t.Fatalf("end %v", end)
	}
}

// The observation before each fallback delete reconciles the session's
// books: with the holder's maintenance pass on, the holder retires
// checkpoints behind the session, so a name of own[] the listing does not
// show is dropped (no delete is sent for it) and the live count is the
// listing's, never arithmetic.
func TestSessionFallbackObservationSettlesWhatTheHolderRetired(t *testing.T) {
	f := &sessionFakes{retain: []string{tr.OutcomeRefused}, passRetires: map[int][]string{0: {"cp1"}}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Kind == "invoke" && r.Verb == "snapshot_delete" && r.Args["name"] == "cp1" {
			t.Fatalf("a delete was sent for cp1, which the holder had retired and the listing before it did not show: seq %d", r.Seq)
		}
	}
	settled := false
	for _, r := range recs {
		if r.Verb != "checkpoint_retire" || r.Result["retirement_path"] != "delete-fallback" {
			continue
		}
		if fmt.Sprint(r.Result["listing_dropped"]) == "[cp1]" {
			settled = true
			if fmt.Sprint(r.Result["live_after"]) != "2" {
				t.Errorf("live_after %v after the listing showed 2: the count is the listing's", r.Result["live_after"])
			}
		}
	}
	if !settled {
		t.Fatalf("no fallback record names cp1 as dropped by the listing: %v", sessionLast(t, recs, "checkpoint_retire"))
	}
}

// A delete that answers unknown (the holder's not_found: its pass retired
// the name while the delete was in flight) is recorded and decrements
// nothing; the next observation settles it: gone, it is dropped and never
// deleted again; still shown, the delete is sent again.
func TestSessionFallbackNotFoundIsSettledByTheNextObservation(t *testing.T) {
	deletes := func(recs []tr.HistoryRecord, name string) int {
		n := 0
		for _, r := range recs {
			if r.Kind == "invoke" && r.Verb == "snapshot_delete" && r.Args["name"] == name {
				n++
			}
		}
		return n
	}
	f := &sessionFakes{retain: []string{tr.OutcomeRefused}, retire: map[string][]string{"cp1": {"raced"}}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	var first map[string]any
	for _, r := range recs {
		if r.Verb == "checkpoint_retire" && r.Result["name"] == "cp1" && r.Result["outcome"] == tr.OutcomeUnknown {
			first = r.Result
			break
		}
	}
	if first == nil {
		t.Fatal("the raced delete of cp1 is not recorded unknown")
	}
	if fmt.Sprint(first["live_after"]) != "3" {
		t.Errorf("live_after %v after an unknown delete: nothing is decremented (3 live before it)", first["live_after"])
	}
	if n := deletes(recs, "cp1"); n != 1 {
		t.Fatalf("cp1 deleted %d times: the next listing did not show it, so it is dropped, not deleted again", n)
	}
	// Control: the delete answers unknown and the name stays; the next
	// listing shows it, so the delete is sent again.
	f = &sessionFakes{retain: []string{tr.OutcomeRefused}, retire: map[string][]string{"cp1": {tr.OutcomeUnknown, tr.OutcomeOK}}}
	_, recs, err = sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	if n := deletes(recs, "cp1"); n != 2 {
		t.Fatalf("cp1 deleted %d times: still listed after an unknown answer, it is deleted again", n)
	}
}

// A session in mode every records its own cycle bound (cycle_bound_seconds,
// sessionCycleBound rounded up to the second) in its first record
// (session_isolation) and in session_end, beside plan_slack_seconds: the
// soak verdict's checkpoint-coverage line allows a gap of that bound plus
// one interval, and never judges against a number of its own. Mode
// per_step records none (null in session_end, with its reason).
func TestSessionRecordsItsCycleBound(t *testing.T) {
	params := sessionParams(map[string]string{"checkpoint": "every", "interval_seconds": "10", "setup_steps": "clone", "rounds": "0"})
	c, err := sessionParse(tr.Action{Action: "v3_op_session", Params: params}, &tr.ActionContext{Vars: map[string]string{"work": "/w", "runner_src": "/r"}})
	if err != nil {
		t.Fatal(err)
	}
	bound, _, err := sessionCycleBound(c)
	if err != nil {
		t.Fatal(err)
	}
	want := float64((bound + sessionSecond - 1) / sessionSecond)
	release := make(chan struct{})
	l := sessionStart(t, &sessionNode{block: map[string]chan struct{}{"clone": release}}, nil, params)
	l.period()
	l.tick()
	l.expect("started 1")
	l.expect("done cp1")
	close(release)
	r := l.wait()
	for _, verb := range []string{"session_isolation", "session_end"} {
		rec := sessionLast(t, r.recs, verb)
		if rec["cycle_bound_seconds"] != want {
			t.Errorf("%s cycle_bound_seconds %v, want %v (the session's cycle bound)", verb, rec["cycle_bound_seconds"], want)
		}
		if rec["interval_seconds"] != float64(10) || rec["checkpoint"] != "every" {
			t.Errorf("%s: interval_seconds %v, checkpoint %v", verb, rec["interval_seconds"], rec["checkpoint"])
		}
	}
	_, recs, err := sessionRunWith(t, &sessionNode{}, nil, nil, nil, sessionParams(nil))
	if err != nil {
		t.Fatal(err)
	}
	end := sessionLast(t, recs, "session_end")
	if v, ok := end["cycle_bound_seconds"]; !ok || v != nil {
		t.Errorf("per_step: session_end cycle_bound_seconds %v (present %v), want null", v, ok)
	}
}
