package v3block

// v3_op_session: benchmark 1's scripted guest session on the mounted
// filesystem of an attached volume, with the checkpoint driver beside it.
//
// The session runs the steps of a script file on the step's node, as root,
// in order: setup_steps once, then rounds rounds of round_steps. A step is
// `bash SCRIPT NAME`, run from the mount directory under timeout(1) at
// step_timeout_seconds (timeout ends the step's process group at the
// bound and kills it sessionKillAfterSeconds later), its output into
// LOG_DIR/<index>-<name>.log, with MOUNT, WORKSPACE, ROUND (0 in the setup,
// 1..rounds after) and STEP in its environment, and every env.NAME param of
// the step. Each step is ONE observe record session_step: a guest command
// is the workload, not a product operation, so it is no invoke/complete
// and no checker reads it as one. Its outcome, in its result, is typed by
// the exit status alone (sessionOutcome): ok when the command exits 0;
// refused when it exits with any other status (the command answered);
// unknown at its bound (timeout's 124 or 137 at or after the bound) or when
// no exit status came back (the runner's own wait ended, or the transport
// failed). Nothing reads the step's output to decide. The session stops
// after the first step that is not ok; session_end lists what did not run.
//
// A checkpoint is one cycle of:
//   - a guest `sync -f MOUNT` (syncfs of the mounted filesystem), its own
//     session_step record (kind sync, with the checkpoint's name), timed
//     apart from the checkpoint;
//   - the declared v3_op_snapshot on the volume, through the same driven
//     handler a scenario step runs (its declared retry included), named
//     <checkpoint_prefix><n>, n = 1, 2, ... in start order: a normal
//     invoke/complete operation whose ok means the snapshot's commit is in
//     HEAD, so its wall (its own record's invoke to complete) includes the
//     upload; refused or unknown is recorded so and the driver goes on;
//   - after an ok snapshot, while more than keep_last of this step's ok
//     checkpoints remain, the oldest is deleted by the declared
//     v3_op_snapshot_delete (a normal operation; one that does not answer
//     ok is kept, tried again after the next ok checkpoint). The product
//     holds at most 10 snapshots per volume (MaxSnapshots,
//     core/frontend/chunkstore/layout/head.go:25 at the pin), so keep_last
//     is at most 9; 0 deletes nothing.
//
// checkpoint selects when a cycle runs:
//   - per_step: after each session step that ran, before the next step
//     starts (the session waits for it);
//   - every: once per tick of interval_seconds from the session's first
//     step, beside the session. A tick that comes while a cycle is in
//     flight starts nothing: it is ONE observe record checkpoint_skipped
//     (its tick, the checkpoint in flight), never queued and never run
//     over the one in flight. No tick is taken after the session's last
//     step; the cycle in flight then is joined;
//   - none: no checkpoint (the session alone, the baseline).
//
// After the session (and its last cycle), the workspace's tree hash
// (sessionTreeHash), one observe record session_tree: tree_exclude names
// what it leaves out, a declared list ("none" for nothing), each pruned
// whole and recorded in the record. Then one observe record session_end.
//
// The whole step is bounded by session_seconds (the session and its
// cycles) plus the description's runner deadline (the join, the tree hash
// and the records). The step's value is the session's outcome: ok when
// every step ran and was ok, else the first that was not (unknown when the
// session bound ended it). It returns an error only when it cannot run or
// record (no history, a bad param, a record or child operation that could
// not be written).
//
// Params: volume, mount, workspace, script, log_dir, setup_steps,
// round_steps, rounds, checkpoint, interval_seconds (every),
// checkpoint_prefix (cp), keep_last (8), tree_exclude, step_timeout_seconds
// (1800), sync_timeout_seconds (120), session_seconds (14400), env.NAME.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const (
	// sessionStepTimeoutSeconds is a session step's default bound (param step_timeout_seconds).
	sessionStepTimeoutSeconds = 1800
	// sessionSyncTimeoutSeconds is the default bound of the guest sync before each checkpoint (param sync_timeout_seconds).
	sessionSyncTimeoutSeconds = 120
	// sessionSecondsDefault is the default bound of the session and its checkpoints (param session_seconds; the
	// description's plus_param default).
	sessionSecondsDefault = 14400
	// sessionTreeTimeoutSeconds bounds the tree hash's listing of the workspace.
	sessionTreeTimeoutSeconds = 300
	// sessionKillAfterSeconds is timeout(1)'s --kill-after: a step still running this long after its TERM is killed.
	sessionKillAfterSeconds = 10
	// sessionWaitGraceSeconds is how long after a step's bound and kill the runner still waits for its exit status.
	sessionWaitGraceSeconds = 30
	// sessionKeepLastDefault is keep_last's default; sessionKeepLastMax its largest value (the product's 10
	// snapshots per volume, one place left for the next checkpoint).
	sessionKeepLastDefault = 8
	sessionKeepLastMax     = 9
)

// The checkpoint modes.
const (
	sessionPerStep = "per_step"
	sessionEvery   = "every"
	sessionNone    = "none"
)

// The child operations: the same declared handlers a scenario step runs
// (tests replace them).
var (
	sessionCheckpoint = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return driven("v3_op_snapshot")(ctx, actx, act)
	}
	sessionRetire = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return driven("v3_op_snapshot_delete")(ctx, actx, act)
	}
	// The retention policy and pass (not used yet).
	sessionPolicy = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return driven("v3_op_retain_policy")(ctx, actx, act)
	}
	sessionRetain = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return driven("v3_op_retain")(ctx, actx, act)
	}
	// sessionTicks is the every-mode clock: a tick each d.
	sessionTicks = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTicker(d)
		return t.C, t.Stop
	}
	// sessionEvent, when set (tests), is told of each driver event: "started"
	// or "skipped" with the tick, "done" with the checkpoint's name.
	sessionEvent func(kind, what string)
)

var (
	sessionStepName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	sessionAbsPath  = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)
	sessionRelPath  = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	sessionEnvName  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	sessionPrefix   = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)
	// sessionReserved are the environment names the step sets itself.
	sessionReserved = map[string]bool{"MOUNT": true, "WORKSPACE": true, "ROUND": true, "STEP": true}
)

type sessionStep struct {
	Name  string
	Round int
}

type sessionConfig struct {
	volume, mount, workspace, script, logDir, client, node string
	steps                                                  []sessionStep
	env                                                    []string // NAME=value, by name
	mode                                                   string
	interval                                               time.Duration
	prefix                                                 string
	keepLast                                               int
	exclude                                                []string
	stepBound, syncBound, sessionBound                     time.Duration
}

// sessionInt reads an int param in [lo, hi], def when absent.
func sessionInt(act tr.Action, actx *tr.ActionContext, k string, def, lo, hi int) (int, error) {
	raw := opParam(act, actx, k)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || !digits.MatchString(raw) || n < lo || n > hi {
		return 0, fmt.Errorf("%s %q: a whole number in %d..%d", k, raw, lo, hi)
	}
	return n, nil
}

// sessionRelative checks a path relative to a directory: no empty, "." or
// ".." part.
func sessionRelative(p string) bool {
	if !sessionRelPath.MatchString(p) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

func sessionParse(act tr.Action, actx *tr.ActionContext) (sessionConfig, error) {
	get := func(k string) string { return opParam(act, actx, k) }
	c := sessionConfig{volume: get("volume"), mount: get("mount"), workspace: get("workspace"), script: get("script"),
		logDir: get("log_dir"), client: get("client"), node: act.Node, mode: get("checkpoint"), prefix: get("checkpoint_prefix")}
	if c.client == "" {
		c.client = "c1"
	}
	if c.prefix == "" {
		c.prefix = "cp"
	}
	switch {
	case c.volume == "":
		return c, errors.New("volume is required")
	case !sessionAbsPath.MatchString(c.mount) || c.mount == "/":
		return c, fmt.Errorf("mount %q: an absolute path below /", c.mount)
	case !sessionRelative(c.workspace):
		return c, fmt.Errorf("workspace %q: a path relative to the mount", c.workspace)
	case !sessionAbsPath.MatchString(c.script):
		return c, fmt.Errorf("script %q: an absolute path", c.script)
	case !sessionAbsPath.MatchString(c.logDir) || c.logDir == "/":
		return c, fmt.Errorf("log_dir %q: an absolute path below /", c.logDir)
	case !sessionPrefix.MatchString(c.prefix):
		return c, fmt.Errorf("checkpoint_prefix %q: [a-z][a-z0-9]{0,15}", c.prefix)
	}
	rounds, err := sessionInt(act, actx, "rounds", 0, 0, 100000)
	if err != nil {
		return c, err
	}
	setup, round := strings.Fields(get("setup_steps")), strings.Fields(get("round_steps"))
	for _, n := range append(append([]string{}, setup...), round...) {
		if !sessionStepName.MatchString(n) {
			return c, fmt.Errorf("step name %q: [a-z][a-z0-9-]{0,31}", n)
		}
	}
	if rounds > 0 && len(round) == 0 {
		return c, fmt.Errorf("rounds %d with no round_steps", rounds)
	}
	for _, n := range setup {
		c.steps = append(c.steps, sessionStep{Name: n})
	}
	for r := 1; r <= rounds; r++ {
		for _, n := range round {
			c.steps = append(c.steps, sessionStep{Name: n, Round: r})
		}
	}
	if len(c.steps) == 0 {
		return c, errors.New("no step: setup_steps, or round_steps with rounds > 0")
	}
	switch c.mode {
	case sessionPerStep, sessionNone:
	case sessionEvery:
		n, err := sessionInt(act, actx, "interval_seconds", 0, 1, 86400)
		if err != nil {
			return c, err
		}
		if n == 0 {
			return c, errors.New("checkpoint every needs interval_seconds")
		}
		c.interval = time.Duration(n) * time.Second
	default:
		return c, fmt.Errorf("checkpoint %q: per_step, every or none", c.mode)
	}
	if c.keepLast, err = sessionInt(act, actx, "keep_last", sessionKeepLastDefault, 0, sessionKeepLastMax); err != nil {
		return c, err
	}
	// The exclusions are declared, never implied: "none", or each path.
	switch ex := strings.Fields(get("tree_exclude")); {
	case len(ex) == 0:
		return c, errors.New(`tree_exclude is required: the paths the tree hash leaves out, or "none"`)
	case len(ex) == 1 && ex[0] == "none":
		c.exclude = []string{}
	default:
		for _, p := range ex {
			if !sessionRelative(p) {
				return c, fmt.Errorf("tree_exclude %q: a path relative to the workspace", p)
			}
		}
		c.exclude = ex
	}
	for _, b := range []struct {
		k   string
		def int
		to  *time.Duration
	}{{"step_timeout_seconds", sessionStepTimeoutSeconds, &c.stepBound}, {"sync_timeout_seconds", sessionSyncTimeoutSeconds, &c.syncBound},
		{"session_seconds", sessionSecondsDefault, &c.sessionBound}} {
		n, err := sessionInt(act, actx, b.k, b.def, 1, 7*86400)
		if err != nil {
			return c, err
		}
		*b.to = time.Duration(n) * time.Second
	}
	for k, v := range act.Params {
		name, ok := strings.CutPrefix(k, "env.")
		if !ok {
			continue
		}
		if !sessionEnvName.MatchString(name) || sessionReserved[name] {
			return c, fmt.Errorf("env.%s: an environment name [A-Z_][A-Z0-9_]* other than MOUNT, WORKSPACE, ROUND and STEP", name)
		}
		c.env = append(c.env, name+"="+v)
	}
	sort.Strings(c.env)
	return c, nil
}

func v3OpSession(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_op_session: no history (typed operations run only with a run bundle)")
	}
	c, err := sessionParse(act, actx)
	if err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	inner, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	deadline, err := runnerDeadline("v3_op_session", act.Params)
	if err != nil {
		return nil, err
	}
	actionCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	s := &sessionRun{c: c, actx: actx, node: boundedNode{inner: inner, bound: deadline}, counts: map[string]int{}, retired: map[string]int{}}
	if _, stderr, code, err := s.node.RunRoot(actionCtx, "mkdir -p "+shellQuote(c.logDir)); err != nil || code != 0 {
		return nil, fmt.Errorf("v3_op_session: mkdir %s: exit %d %v %s", c.logDir, code, err, firstLine(stderr))
	}
	return s.run(actionCtx)
}

// sessionRun is one session's state; mu guards what the checkpoint cycle
// and the tick loop share.
type sessionRun struct {
	c    sessionConfig
	actx *tr.ActionContext
	node runner
	seq  atomic.Int64 // guest commands started (their log index)
	wg   sync.WaitGroup

	mu          sync.Mutex
	inFlight    string // the checkpoint whose cycle runs ("" none)
	started     int    // checkpoints started
	live        []string
	counts      map[string]int // checkpoint outcomes, and "skipped" ticks
	retired     map[string]int // retirement outcomes
	checkpoints []map[string]any
	err         error // the first failure to record: everything stops
}

func (s *sessionRun) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
	}
}

func (s *sessionRun) failed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func sessionNotify(kind, what string) {
	if sessionEvent != nil {
		sessionEvent(kind, what)
	}
}

// sessionOutcome types one guest command by its exit status alone.
func sessionOutcome(code int, err error, wall, bound time.Duration) (string, string) {
	switch {
	case err != nil:
		return tr.OutcomeUnknown, "no exit status: " + err.Error()
	case code == 0:
		return tr.OutcomeOK, ""
	case (code == 124 || code == 137) && wall >= bound:
		return tr.OutcomeUnknown, fmt.Sprintf("timeout after %ds (exit %d)", int(bound/time.Second), code)
	}
	return tr.OutcomeRefused, fmt.Sprintf("exit %d", code)
}

// guest runs one guest command from the mount under timeout(1) at bound,
// its output into its log, and records it as one session_step.
func (s *sessionRun) guest(ctx context.Context, kind, name string, round int, words []string, bound time.Duration, extra map[string]any) (string, error) {
	idx := s.seq.Add(1)
	log := fmt.Sprintf("%s/%04d-%s.log", s.c.logDir, idx, name)
	env := append([]string{"MOUNT=" + s.c.mount, "WORKSPACE=" + s.c.workspace, "ROUND=" + strconv.Itoa(round), "STEP=" + name}, s.c.env...)
	cmd := "cd " + shellQuote(s.c.mount) + " && env " + strings.Join(quoteAll(env), " ") +
		fmt.Sprintf(" timeout -k %ds %ds ", sessionKillAfterSeconds, int(bound/time.Second)) + strings.Join(quoteAll(words), " ") +
		" > " + shellQuote(log) + " 2>&1"
	h := s.actx.History
	wctx, cancel := context.WithTimeout(ctx, bound+(sessionKillAfterSeconds+sessionWaitGraceSeconds)*time.Second)
	start, wall := h.Now(), time.Now()
	_, stderr, code, err := s.node.RunRoot(wctx, cmd)
	end := h.Now()
	cancel()
	outcome, detail := sessionOutcome(code, err, time.Duration(end-start), bound)
	res := map[string]any{"kind": kind, "name": name, "round": round, "index": idx, "outcome": outcome, "exit": code,
		"start_mono_ns": start, "end_mono_ns": end, "wall_ns": end - start, "timeout_seconds": int(bound / time.Second), "log": log}
	if err != nil {
		res["exit"] = nil
	}
	if detail != "" {
		res["detail"] = detail
	}
	if l := firstLine(stderr); l != "" && outcome != tr.OutcomeOK {
		res["stderr_first_line"] = l
	}
	for k, v := range extra {
		res[k] = v
	}
	if err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "session_step", Volume: s.c.volume,
		FromNs: start, FromWallNs: wall.UnixNano(), Result: res}); err != nil {
		return "", err
	}
	return outcome, nil
}

// claim takes the next checkpoint's name when no cycle is in flight; else
// it returns "" and the one in flight.
func (s *sessionRun) claim() (name, inFlight string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight != "" {
		return "", s.inFlight
	}
	s.started++
	s.inFlight = s.c.prefix + strconv.Itoa(s.started)
	return s.inFlight, ""
}

// onTick is one tick of the every mode: a cycle starts, or the tick is
// skipped and recorded.
func (s *sessionRun) onTick(ctx context.Context, tick int) {
	if s.failed() != nil {
		return
	}
	name, inFlight := s.claim()
	if name == "" {
		s.mu.Lock()
		s.counts["skipped"]++
		s.mu.Unlock()
		err := s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "checkpoint_skipped", Volume: s.c.volume,
			Result: map[string]any{"tick": tick, "in_flight": inFlight, "interval_seconds": int(s.c.interval / time.Second)}})
		if err != nil {
			s.fail(err)
		}
		sessionNotify("skipped", strconv.Itoa(tick))
		return
	}
	s.wg.Add(1)
	sessionNotify("started", strconv.Itoa(tick))
	go func() {
		defer s.wg.Done()
		s.cycle(ctx, name, "tick", tick)
	}()
}

// cycle is one checkpoint: the guest sync, the snapshot, the retirements.
func (s *sessionRun) cycle(ctx context.Context, name, trigger string, at int) {
	defer func() {
		s.mu.Lock()
		s.inFlight = ""
		s.mu.Unlock()
		sessionNotify("done", name)
	}()
	entry := map[string]any{"name": name, "trigger": trigger, trigger: at}
	synced, err := s.guest(ctx, "sync", "sync", 0, []string{"sync", "-f", s.c.mount}, s.c.syncBound, map[string]any{"checkpoint": name})
	if err != nil {
		s.fail(err)
		return
	}
	entry["sync"] = synced
	out, err := sessionCheckpoint(ctx, s.actx, tr.Action{Action: "v3_op_snapshot", Node: s.c.node, Params: map[string]string{"volume": s.c.volume, "name": name}})
	if err != nil {
		s.fail(fmt.Errorf("checkpoint %s: %w", name, err))
		return
	}
	o := out["value"]
	if o != tr.OutcomeOK && o != tr.OutcomeRefused {
		o = tr.OutcomeUnknown
	}
	entry["outcome"] = o
	s.mu.Lock()
	s.counts[o]++
	if o == tr.OutcomeOK {
		s.live = append(s.live, name)
	}
	s.checkpoints = append(s.checkpoints, entry)
	s.mu.Unlock()
	if o != tr.OutcomeOK {
		return
	}
	for s.c.keepLast > 0 {
		s.mu.Lock()
		if len(s.live) <= s.c.keepLast {
			s.mu.Unlock()
			return
		}
		oldest := s.live[0]
		s.mu.Unlock()
		out, err := sessionRetire(ctx, s.actx, tr.Action{Action: "v3_op_snapshot_delete", Node: s.c.node, Params: map[string]string{"volume": s.c.volume, "name": oldest}})
		if err != nil {
			s.fail(fmt.Errorf("retire %s: %w", oldest, err))
			return
		}
		r := out["value"]
		if r != tr.OutcomeOK && r != tr.OutcomeRefused {
			r = tr.OutcomeUnknown
		}
		s.mu.Lock()
		s.retired[r]++
		if r == tr.OutcomeOK {
			s.live = s.live[1:]
		}
		s.mu.Unlock()
		if r != tr.OutcomeOK {
			return // kept: tried again after the next ok checkpoint
		}
	}
}

func (s *sessionRun) run(actionCtx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(actionCtx, s.c.sessionBound)
	defer cancel()
	sessionDone, tickDone := make(chan struct{}), make(chan struct{})
	if s.c.mode == sessionEvery {
		ticks, stop := sessionTicks(s.c.interval)
		defer stop()
		go func() {
			defer close(tickDone)
			for tick := 1; ; tick++ {
				select {
				case <-sessionDone:
					return
				case <-ctx.Done():
					return
				case <-ticks:
				}
				select {
				case <-sessionDone: // the session ended with this tick: none after its last step
					return
				default:
				}
				s.onTick(ctx, tick)
			}
		}()
	} else {
		close(tickDone)
	}
	outcome, ran, why := tr.OutcomeOK, 0, ""
	for i, st := range s.c.steps {
		if s.failed() != nil {
			break
		}
		if ctx.Err() != nil {
			outcome, why = tr.OutcomeUnknown, fmt.Sprintf("the session bound (%ds) ended it before step %d", int(s.c.sessionBound/time.Second), i+1)
			break
		}
		o, err := s.guest(ctx, "step", st.Name, st.Round, []string{"bash", s.c.script, st.Name}, s.c.stepBound, nil)
		if err != nil {
			s.fail(err)
			break
		}
		ran++
		if s.c.mode == sessionPerStep {
			if name, _ := s.claim(); name != "" {
				s.cycle(ctx, name, "step", i+1)
			}
		}
		if o != tr.OutcomeOK {
			outcome, why = o, fmt.Sprintf("step %d %s (round %d) %s", i+1, st.Name, st.Round, o)
			break
		}
	}
	close(sessionDone)
	<-tickDone
	s.wg.Wait()
	if err := s.failed(); err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	tree, err := s.tree(actionCtx)
	if err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	var notRun []string
	for _, st := range s.c.steps[ran:] {
		notRun = append(notRun, fmt.Sprintf("%s:%d", st.Name, st.Round))
	}
	s.mu.Lock()
	res := map[string]any{"outcome": outcome, "steps": len(s.c.steps), "steps_run": ran, "not_run": notRun, "checkpoint": s.c.mode,
		"interval_seconds": int(s.c.interval / time.Second), "keep_last": s.c.keepLast, "checkpoints": s.checkpoints,
		"checkpoints_ok": s.counts[tr.OutcomeOK], "checkpoints_refused": s.counts[tr.OutcomeRefused], "checkpoints_unknown": s.counts[tr.OutcomeUnknown],
		"ticks_skipped": s.counts["skipped"], "retired_ok": s.retired[tr.OutcomeOK], "retired_not_ok": s.retired[tr.OutcomeRefused] + s.retired[tr.OutcomeUnknown],
		"live": append([]string{}, s.live...), "tree_outcome": tree}
	s.mu.Unlock()
	if why != "" {
		res["why"] = why
	}
	if err := s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "session_end", Volume: s.c.volume, Result: res}); err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	s.actx.Log("  v3_op_session(%s): %s, %d of %d steps, checkpoints ok %d refused %d unknown %d skipped %d, tree %s", s.c.volume, outcome, ran,
		len(s.c.steps), res["checkpoints_ok"], res["checkpoints_refused"], res["checkpoints_unknown"], res["ticks_skipped"], tree)
	return map[string]string{"value": outcome}, nil
}

// sessionTreeCommand lists the workspace for its tree hash: every entry
// below it but the pruned exclusions, as NUL-separated type, mode bits,
// symlink target and relative path (find -printf %y %m %l %P), then every
// regular file's sha256 (sha256sum -z, no name escaping), each list closed
// by its end marker.
func sessionTreeCommand(ws string, exclude []string) string {
	prune := ""
	if len(exclude) > 0 {
		var parts []string
		for i, e := range exclude {
			if i > 0 {
				parts = append(parts, "-o")
			}
			parts = append(parts, "-path", shellQuote("./"+e))
		}
		prune = `\( ` + strings.Join(parts, " ") + ` \) -prune -o `
	}
	return "cd " + shellQuote(ws) + " && find . -mindepth 1 " + prune + `-printf '%y\0%m\0%l\0%P\0' && printf 'END-ENTRIES\0' && find . -mindepth 1 ` +
		prune + `-type f -exec sha256sum -z {} + && printf 'END-FILES\0'`
}

type sessionTree struct {
	Hash                               string
	Entries, Files, Dirs, Links, Other int
}

var sessionSHA = regexp.MustCompile(`^([0-9a-f]{64}) [ *]\./(.+)$`)

// sessionTreeHash is the tree hash of a sessionTreeCommand listing: the
// sha256 of every entry in byte order of its relative path, each written as
// type NUL mode NUL path NUL content NUL, where content is the file's
// sha256 (a regular file), the target (a symlink) or empty. Owner, times
// and inode are not in it. A listing that does not parse, or whose files
// and hashes do not match one to one (the tree changed between its two
// passes), has no hash.
func sessionTreeHash(listing string) (sessionTree, error) {
	fields := strings.Split(listing, "\x00")
	type entry struct{ typ, mode, target, path string }
	var entries []entry
	i := 0
	for ; ; i += 4 {
		if i >= len(fields) {
			return sessionTree{}, errors.New("no end of the entries")
		}
		if fields[i] == "END-ENTRIES" {
			i++
			break
		}
		if i+3 >= len(fields) || len(fields[i]) != 1 || fields[i+3] == "" || !digits.MatchString(fields[i+1]) {
			return sessionTree{}, fmt.Errorf("entry %d does not parse", len(entries)+1)
		}
		entries = append(entries, entry{fields[i], fields[i+1], fields[i+2], fields[i+3]})
	}
	sums := map[string]string{}
	for ; ; i++ {
		if i >= len(fields) {
			return sessionTree{}, errors.New("no end of the file hashes")
		}
		if fields[i] == "END-FILES" {
			break
		}
		m := sessionSHA.FindStringSubmatch(fields[i])
		if m == nil {
			return sessionTree{}, fmt.Errorf("file hash %q does not parse", fields[i])
		}
		if _, dup := sums[m[2]]; dup {
			return sessionTree{}, fmt.Errorf("%s hashed twice", m[2])
		}
		sums[m[2]] = m[1]
	}
	sort.Slice(entries, func(a, b int) bool { return entries[a].path < entries[b].path })
	var t sessionTree
	h := sha256.New()
	var b bytes.Buffer
	for k, e := range entries {
		if k > 0 && entries[k-1].path == e.path {
			return sessionTree{}, fmt.Errorf("%s listed twice", e.path)
		}
		content := ""
		switch e.typ {
		case "f":
			sum, ok := sums[e.path]
			if !ok {
				return sessionTree{}, fmt.Errorf("file %s has no hash (the tree changed while it was listed)", e.path)
			}
			delete(sums, e.path)
			content = sum
			t.Files++
		case "l":
			content = e.target
			t.Links++
		case "d":
			t.Dirs++
		default:
			t.Other++
		}
		b.Reset()
		for _, f := range []string{e.typ, e.mode, e.path, content} {
			b.WriteString(f)
			b.WriteByte(0)
		}
		h.Write(b.Bytes())
	}
	if len(sums) != 0 {
		var extra []string
		for p := range sums {
			extra = append(extra, p)
		}
		sort.Strings(extra)
		return sessionTree{}, fmt.Errorf("hashes of files not listed: %s (the tree changed while it was listed)", strings.Join(extra, ", "))
	}
	t.Entries = len(entries)
	t.Hash = hex.EncodeToString(h.Sum(nil))
	return t, nil
}

// tree records the workspace's tree hash: one session_tree record; its
// outcome is returned.
func (s *sessionRun) tree(ctx context.Context) (string, error) {
	ws := s.c.mount + "/" + s.c.workspace
	h := s.actx.History
	tctx, cancel := context.WithTimeout(ctx, sessionTreeTimeoutSeconds*time.Second)
	start := h.Now()
	stdout, stderr, code, err := s.node.RunRoot(tctx, sessionTreeCommand(ws, s.c.exclude))
	end := h.Now()
	cancel()
	outcome, detail := sessionOutcome(code, err, time.Duration(end-start), sessionTreeTimeoutSeconds*time.Second)
	res := map[string]any{"workspace": ws, "exclude": s.c.exclude, "start_mono_ns": start, "end_mono_ns": end, "wall_ns": end - start}
	if outcome == tr.OutcomeOK {
		t, terr := sessionTreeHash(stdout)
		if terr != nil {
			outcome, detail = tr.OutcomeUnknown, "listing: "+terr.Error()
		} else {
			res["tree_hash"], res["entries"], res["files"], res["dirs"], res["symlinks"], res["other"] = t.Hash, t.Entries, t.Files, t.Dirs, t.Links, t.Other
		}
	} else if l := firstLine(stderr); l != "" {
		res["stderr_first_line"] = l
	}
	res["outcome"] = outcome
	if detail != "" {
		res["detail"] = detail
	}
	if err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "session_tree", Volume: s.c.volume, FromNs: start, Result: res}); err != nil {
		return "", err
	}
	return outcome, nil
}
