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
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// sessionNode is the guest of v3_op_session's tests: each step's exit
// status by name (0 when not set), a transport failure by name, a step that
// blocks until its channel closes, and the tree listing.
type sessionNode struct {
	mu      sync.Mutex
	cmds    []string
	exits   map[string]int
	broken  map[string]bool
	block   map[string]chan struct{}
	listing string
}

var sessionStepEnv = regexp.MustCompile(`STEP=([a-z0-9-]+)`)

func (n *sessionNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	switch {
	case strings.HasPrefix(cmd, "mkdir -p "):
		return "", "", 0, nil
	case strings.Contains(cmd, " find . -mindepth 1 "):
		return n.listing, "", 0, nil
	case strings.Contains(cmd, " sync -f "):
		return "", "", 0, nil
	}
	m := sessionStepEnv.FindStringSubmatch(cmd)
	if m == nil {
		return "", "unexpected command", 2, nil
	}
	if ch := n.block[m[1]]; ch != nil {
		select {
		case <-ch:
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

// sessionFakes are the checkpoint's and the retirement's fake operations:
// each records an invoke and a complete as the declared one does, with the
// outcome given for its name (ok when not set); a name in hold blocks until
// its channel closes, after telling called.
type sessionFakes struct {
	snap, retire map[string][]string // name -> outcomes, one per call (the last repeats)
	hold         map[string]chan struct{}
	called       chan string
	mu           sync.Mutex
	calls        map[string]int
}

func (f *sessionFakes) op(verb string, outcomes map[string][]string) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		name := act.Params["name"]
		seq, err := actx.History.Invoke(tr.HistoryRecord{Client: "c1", Op: opIDs[verb], Verb: verb, Volume: act.Params["volume"], Args: map[string]any{"name": name}})
		if err != nil {
			return nil, err
		}
		if verb == "snapshot" && f.called != nil {
			f.called <- name
		}
		if ch := f.hold[name]; ch != nil && verb == "snapshot" {
			<-ch
		}
		f.mu.Lock()
		k := verb + " " + name
		i := f.calls[k]
		f.calls[k]++
		f.mu.Unlock()
		o := tr.OutcomeOK
		if l := outcomes[name]; len(l) > 0 {
			o = l[min(i, len(l)-1)]
		}
		return map[string]string{"value": o}, actx.History.Complete(seq, o, nil)
	}
}

func sessionParams(over map[string]string) map[string]string {
	p := map[string]string{"volume": "v1", "mount": "/mnt/bench", "workspace": "repo", "script": "/r/scenarios/v3block/bench-coding-session.sh",
		"log_dir": "/w/io/session", "setup_steps": "clone npm-ci", "round_steps": "edit build test", "rounds": "2", "checkpoint": "per_step",
		"tree_exclude": "node_modules/.cache", "env.MIRROR": "/srv/mirror.git"}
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
	defer func(c, r tr.ActionHandlerFunc) { sessionCheckpoint, sessionRetire = c, r }(sessionCheckpoint, sessionRetire)
	if f == nil {
		f = &sessionFakes{}
	}
	f.calls = map[string]int{}
	sessionCheckpoint, sessionRetire = f.op("snapshot", f.snap), f.op("snapshot_delete", f.retire)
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
	if node.listing == "" {
		node.listing = sessionListing(map[string][3]string{"src": {"d", "755", ""}, "src/a.js": {"f", "644", "1"}})
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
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
				out = append(out, fmt.Sprintf("+%s %v", r.Verb, r.Args["name"]))
			}
		case r.Kind == "complete":
			i := inv[r.Of]
			out = append(out, fmt.Sprintf("%s %v %s", i.Verb, i.Args["name"], r.Outcome))
		case r.Verb == "session_step" && r.Result["kind"] == "sync":
			out = append(out, fmt.Sprintf("sync %v", r.Result["checkpoint"]))
		case r.Verb == "session_step":
			out = append(out, fmt.Sprintf("step %v", r.Result["name"]))
		case r.Verb == "checkpoint_skipped":
			out = append(out, fmt.Sprintf("skip %v %v", r.Result["tick"], r.Result["in_flight"]))
		}
	}
	return out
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
	var want []string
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
	for _, w := range []string{"cd /mnt/bench && env ", "MIRROR=/srv/mirror.git", "MOUNT=/mnt/bench", "ROUND=0", "WORKSPACE=repo",
		" timeout -k 10s 1800s bash /r/scenarios/v3block/bench-coding-session.sh clone > /w/io/session/0001-clone.log 2>&1"} {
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
	sessionWant(t, sessionTrace(r.recs, true), []string{"sync cp1", "+snapshot cp1", "snapshot cp1 ok", "sync cp2", "+snapshot cp2", "snapshot cp2 ok",
		"sync cp3", "+snapshot cp3", "snapshot cp3 ok", "step clone"})
	if end := sessionLast(t, r.recs, "session_end"); end["checkpoints_ok"] != float64(3) || end["ticks_skipped"] != float64(0) || r.out["value"] != tr.OutcomeOK {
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
	sessionWant(t, sessionTrace(r.recs, true), []string{"sync cp1", "+snapshot cp1", "skip 2 cp1", "skip 3 cp1", "snapshot cp1 ok",
		"sync cp2", "+snapshot cp2", "snapshot cp2 ok", "step clone"})
	if end := sessionLast(t, r.recs, "session_end"); end["checkpoints_ok"] != float64(2) || end["ticks_skipped"] != float64(2) {
		t.Fatalf("end %v", end)
	}
}

// A refused or unknown checkpoint is recorded as such (its own operation)
// and the driver goes on: every step runs, each later step has its
// checkpoint, and only ok checkpoints count toward keep_last.
func TestSessionNotOKCheckpointIsRecordedAndTheDriverGoesOn(t *testing.T) {
	f := &sessionFakes{snap: map[string][]string{"cp2": {tr.OutcomeRefused}, "cp3": {tr.OutcomeUnknown}}}
	out, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"rounds": "1", "round_steps": "edit build", "keep_last": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	sessionWant(t, sessionTrace(recs, false), []string{"step clone", "sync cp1", "snapshot cp1 ok", "step npm-ci", "sync cp2", "snapshot cp2 refused",
		"step edit", "sync cp3", "snapshot cp3 unknown", "step build", "sync cp4", "snapshot cp4 ok", "snapshot_delete cp1 ok"})
	end := sessionLast(t, recs, "session_end")
	if out["value"] != tr.OutcomeOK || end["checkpoints_ok"] != float64(2) || end["checkpoints_refused"] != float64(1) || end["checkpoints_unknown"] != float64(1) {
		t.Fatalf("value %v end %v", out, end)
	}
	if live := fmt.Sprint(end["live"]); live != "[cp4]" {
		t.Fatalf("live %s", live)
	}
}

// keep_last: after each ok checkpoint, the oldest of the step's ok
// checkpoints is deleted while more than keep_last remain; a delete that
// does not answer ok keeps its checkpoint, tried again after the next.
func TestSessionRetiresTheOldestBeyondKeepLast(t *testing.T) {
	f := &sessionFakes{retire: map[string][]string{"cp2": {tr.OutcomeRefused, tr.OutcomeOK}}}
	_, recs, err := sessionRunWith(t, &sessionNode{}, f, nil, nil, sessionParams(map[string]string{"setup_steps": "a b c d e", "rounds": "0", "keep_last": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	var ops []string
	for _, s := range sessionTrace(recs, false) {
		if strings.HasPrefix(s, "snapshot") {
			ops = append(ops, s)
		}
	}
	sessionWant(t, ops, []string{"snapshot cp1 ok", "snapshot cp2 ok", "snapshot cp3 ok", "snapshot_delete cp1 ok", "snapshot cp4 ok",
		"snapshot_delete cp2 refused", "snapshot cp5 ok", "snapshot_delete cp2 ok", "snapshot_delete cp3 ok"})
	if end := sessionLast(t, recs, "session_end"); fmt.Sprint(end["live"]) != "[cp4 cp5]" || end["retired_ok"] != float64(3) || end["retired_not_ok"] != float64(1) {
		t.Fatalf("end %v", end)
	}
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
	sessionWant(t, sessionTrace(recs, false), []string{"step clone", "sync cp1", "snapshot cp1 ok", "step npm-ci", "sync cp2", "snapshot cp2 ok"})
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
	if st := recs[0].Result; out["value"] != tr.OutcomeUnknown || st["outcome"] != tr.OutcomeUnknown || st["exit"] != nil {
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
