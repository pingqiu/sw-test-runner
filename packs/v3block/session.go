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
//   - after an ok snapshot that leaves more than keep_last live, the
//     retirements (retire): the product's retention first, the declared
//     v3_op_retain under the policy the step stores once before the session
//     (v3_op_retain_policy keep_newest = keep_last, keep_younger 0), the
//     live count after it read from its typed answer; the declared
//     v3_op_snapshot_delete of the oldest own checkpoint only as the
//     fallback, each recorded (checkpoint_retire) with its retirement_path
//     and the fallback's reason. keep_last 0 stores no policy and retires
//     nothing;
//   - one observe record checkpoint_cycle: its outcomes and the live count
//     after it.
// The retirements are inside the cycle: in flight for the skip rule, never
// in the checkpoint's wall. The product holds at most 10 snapshots per
// volume (sessionSnapshotCap): keep_last is at most 9, and no checkpoint
// starts while the live count the step knows (from the volume's
// observation before the session, then each typed answer; an unknown
// snapshot holding its slot until a reading names it and keeps it, an
// unknown delete freeing nothing) would pass 10: it is
// recorded as checkpoint_skipped with the reason "snapshot cap".
//
// checkpoint selects when a cycle runs:
//   - per_step: after each session step that ran, before the next step
//     starts (the session waits for it);
//   - every: once per tick of interval_seconds from the session's first
//     step, beside the session. A tick that comes while a cycle is in
//     flight starts nothing: it is ONE observe record checkpoint_skipped
//     (its tick, the reason "in flight", the checkpoint in flight), never
//     queued and never run over the one in flight. No tick is taken after
//     the session's last step; the cycle in flight then is joined;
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
// plan_seconds, when given, is the session's planned duration: no new
// round starts once it has passed since the session began (the round in
// progress finishes; the setup steps are no round), and the session ends
// ok, stopped_by "planned duration". session_seconds stays the hard bound:
// a session it ends is unknown. session_seconds must cover plan_seconds
// plus the derived slack (sessionPlanSlack: a round started just before the
// plan, each step to its bound, and the checkpoint cycles that round may
// carry), else the step is refused. session_end says
// what stopped the session (all steps, planned duration, a step not ok, the
// session bound), the rounds run and how many steps did not run.
//
// Params: volume, mount, workspace, script, log_dir, setup_steps,
// round_steps, rounds, checkpoint, interval_seconds (every),
// checkpoint_prefix (cp), keep_last (8), tree_exclude, step_timeout_seconds
// (1800), sync_timeout_seconds (120), session_seconds (14400),
// plan_seconds (none), env.NAME.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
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
	// sessionProbeTimeoutSeconds bounds each run of the network probe (inside the step's namespace and outside).
	sessionProbeTimeoutSeconds = 10
	// sessionCacheTimeoutSeconds bounds each listing of the staged npm cache for its content hash.
	sessionCacheTimeoutSeconds = 300
	// sessionDropTimeoutSeconds bounds the page cache drop after the before-hash (a sync, then the drop).
	sessionDropTimeoutSeconds = 60
	// sessionKeepLastDefault is keep_last's default; sessionKeepLastMax its largest value (the product's 10
	// snapshots per volume, one place left for the next checkpoint).
	sessionKeepLastDefault = 8
	// sessionNotRunListed is how many of the steps not run session_end names (not_run_count counts them all).
	sessionNotRunListed = 20
	sessionKeepLastMax  = 9
	// sessionSnapshotCap is the product's most snapshots per volume (MaxSnapshots,
	// core/frontend/chunkstore/layout/head.go:25 at the pin): no checkpoint starts that could pass it.
	sessionSnapshotCap = 10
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
	sessionPolicy = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return driven("v3_op_retain_policy")(ctx, actx, act)
	}
	sessionRetain = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return driven("v3_op_retain")(ctx, actx, act)
	}
	// sessionObserve is the typed re-read of the volume (its HEAD's snapshot
	// listing): the declared v3_op_observe.
	sessionObserve = func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		return driven("v3_op_observe")(ctx, actx, act)
	}
	// sessionTicks is the every-mode clock: a tick each d.
	sessionTicks = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTicker(d)
		return t.C, t.Stop
	}
	// sessionNow is the clock of the planned duration (plan_seconds).
	sessionNow = time.Now
	// sessionSecond is the unit of the step's second-counted params and bounds (tests scale it).
	sessionSecond = time.Second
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
	sessionReserved = map[string]bool{"MOUNT": true, "WORKSPACE": true, "ROUND": true, "STEP": true, "COMMIT": true, "PROBE_HOST": true, "PROBE_PORT": true, "NPM_CACHE": true}
	// sessionCommitID is a full commit id: the pin a branch or a short id is not.
	sessionCommitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sessionProbe    = regexp.MustCompile(`^([A-Za-z0-9.-]+):([0-9]{1,5})$`)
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
	plan                                                   time.Duration // plan_seconds: no new round after it (0: none)
	planSlack                                              time.Duration // what a round crossing the plan may still take (sessionPlanSlack)
	commit                                                 string        // the workspace's pinned commit ("" when the step names none)
	npmCache                                               string        // the staged npm cache, hashed before and after ("" when none)
	userEnv                                                []string      // the env.NAME params, as recorded
	probeHost, probePort                                   string        // isolation_probe
	setupSteps, roundSteps                                 []string      // as declared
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
	c.setupSteps, c.roundSteps = setup, round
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
		c.interval = time.Duration(n) * sessionSecond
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
		*b.to = time.Duration(n) * sessionSecond
	}
	// The planned duration: below the hard bound, or none.
	if raw := get("plan_seconds"); raw != "" {
		n, err := sessionInt(act, actx, "plan_seconds", 0, 1, 7*86400)
		if err != nil {
			return c, err
		}
		if c.plan = time.Duration(n) * sessionSecond; c.plan >= c.sessionBound {
			return c, fmt.Errorf("plan_seconds %d: below session_seconds %d (the hard bound)", n, int(c.sessionBound/sessionSecond))
		}
		slack, why, err := sessionPlanSlackWhy(c)
		if err != nil {
			return c, err
		}
		if c.planSlack = slack; c.plan+slack > c.sessionBound {
			return c, fmt.Errorf("session_seconds %d: below plan_seconds %d plus the slack %d a round crossing the plan may still take (%s): at least %d",
				int(c.sessionBound/sessionSecond), n, int(slack/sessionSecond), why, int((c.plan+slack+sessionSecond-1)/sessionSecond))
		}
	}
	for k, v := range act.Params {
		name, ok := strings.CutPrefix(k, "env.")
		if !ok {
			continue
		}
		if !sessionEnvName.MatchString(name) || sessionReserved[name] {
			return c, fmt.Errorf("env.%s: an environment name [A-Z_][A-Z0-9_]* other than those the step sets (MOUNT, WORKSPACE, ROUND, STEP, COMMIT, PROBE_HOST, PROBE_PORT, NPM_CACHE)", name)
		}
		c.env = append(c.env, name+"="+v)
	}
	c.userEnv = append([]string{}, c.env...)
	sort.Strings(c.userEnv)
	if raw, given := act.Params["npm_cache"]; given {
		if c.npmCache = opParam(act, actx, "npm_cache"); c.npmCache == "" {
			c.npmCache = raw
		}
		if !sessionAbsPath.MatchString(c.npmCache) || c.npmCache == "/" {
			return c, fmt.Errorf("npm_cache %q: an absolute path below /", c.npmCache)
		}
		c.env = append(c.env, "NPM_CACHE="+c.npmCache)
	}
	// The pinned commit: a full id, never a branch or a short id.
	if raw, given := act.Params["commit"]; given {
		if c.commit = opParam(act, actx, "commit"); c.commit == "" {
			c.commit = raw
		}
		if !sessionCommitID.MatchString(c.commit) {
			return c, fmt.Errorf("commit %q: a full 40-hex commit id", c.commit)
		}
		c.env = append(c.env, "COMMIT="+c.commit)
	}
	m := sessionProbe.FindStringSubmatch(get("isolation_probe"))
	if m == nil {
		return c, fmt.Errorf("isolation_probe %q: host:port, an address the host reaches and the steps' network namespace must not", get("isolation_probe"))
	}
	c.probeHost, c.probePort = m[1], m[2]
	sort.Strings(c.env)
	return c, nil
}

// sessionCommitCheck refuses at load a v3_op_session step whose commit,
// resolved from the scenario's env, is not a full 40-hex commit id; and
// one whose setup_steps or round_steps is not its names joined by single
// spaces. The session splits a list on any whitespace; a scenario's own
// check of the list (the build phase's check of the repository's scripts)
// reads it as the shell's words: with single spaces both see the same
// names, so a tab, a newline, a doubled or an edge space, or any other
// space character is refused before anything is provisioned.
func sessionCommitCheck(s *tr.Scenario) []error {
	var out []error
	ref := regexp.MustCompile(`^\{\{\s*(\w+)\s*\}\}$`)
	resolve := func(v string) string {
		if m := ref.FindStringSubmatch(strings.TrimSpace(v)); m != nil {
			return s.Env[m[1]]
		}
		return v
	}
	for _, ph := range s.Phases {
		for i, act := range ph.Actions {
			if act.Action != "v3_op_session" {
				continue
			}
			if v, given := act.Params["commit"]; given {
				if v = strings.TrimSpace(resolve(v)); !sessionCommitID.MatchString(v) {
					out = append(out, fmt.Errorf("scenario %q: phase %q, action %d: v3_op_session commit %q is not a full 40-hex commit id (a branch, a tag or a short id is no pin)", s.Name, ph.Name, i, v))
				}
			}
			for _, k := range []string{"setup_steps", "round_steps"} {
				v, given := act.Params[k]
				if !given {
					continue
				}
				if v = resolve(v); v != strings.Join(strings.Fields(v), " ") {
					out = append(out, fmt.Errorf("scenario %q: phase %q, action %d: v3_op_session %s %q: the step names joined by single spaces, nothing else", s.Name, ph.Name, i, k, v))
				}
			}
		}
	}
	return out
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
	s := &sessionRun{c: c, actx: actx, node: boundedNode{inner: inner, bound: deadline}, counts: map[string]int{}, retired: map[string]int{}, ours: map[string]int{},
		pending: map[string]string{}, incomplete: map[string]string{}}
	if _, stderr, code, err := s.node.RunRoot(actionCtx, "mkdir -p "+shellQuote(c.logDir)); err != nil || code != 0 {
		return nil, fmt.Errorf("v3_op_session: mkdir %s: exit %d %v %s", c.logDir, code, err, firstLine(stderr))
	}
	if c.mode != sessionNone {
		// The snapshots the volume holds before the first checkpoint: read from
		// its last observation, never assumed.
		obs, err := randomrun.LastObservation(actx.History, c.volume)
		if err != nil {
			return nil, fmt.Errorf("v3_op_session: %w", err)
		}
		names, ok := sessionNames(obs["snapshots"])
		if obs == nil || !ok {
			return nil, fmt.Errorf("v3_op_session: no observation of %s with its snapshots before the session (v3_op_observe first): the snapshot count the cap counts from", c.volume)
		}
		s.setLive(names, names)
		if c.keepLast > 0 {
			// The product's retention keeps the newest keep_last (and no age rule):
			// stored once, applied by v3_op_retain after a checkpoint.
			out, err := sessionPolicy(actionCtx, actx, tr.Action{Action: "v3_op_retain_policy", Node: c.node,
				Params: map[string]string{"volume": c.volume, "keep_newest": strconv.Itoa(c.keepLast), "keep_younger_seconds": "0"}})
			if err != nil {
				return nil, fmt.Errorf("v3_op_session: retention policy: %w", err)
			}
			s.policy = sessionOutcomeOf(out)
		}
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
	// cg is the host the guests are born in, d the run's subtree, token this step's leaf names' token.
	cg    cgroupOS
	d     string
	token string

	// policy is the outcome of storing the retention policy ("" when none was stored: keep_last 0, or no checkpoint).
	policy string

	mu       sync.Mutex
	inFlight string         // the checkpoint whose cycle runs ("" none)
	started  int            // checkpoints started
	ours     map[string]int // each checkpoint this step started, by its start number
	// live is the volume's snapshot count as the step knows it: a typed
	// reading (the observation before the session, a retention pass's
	// answer) plus each ok checkpoint and each ok delete since; an unknown
	// checkpoint counts too (it may hold a slot), and liveExact is then false
	// (a bound) until the next typed reading. A delete that did not answer ok
	// frees nothing.
	live      int
	liveExact bool
	own       []string // this step's live checkpoints, oldest first
	// pending are the checkpoints that answered unknown and are not settled,
	// by why: each keeps its slot in live. Settled by a typed reading that
	// names it and keeps it (it landed, and a name lands once). An inventory
	// that does not name it settles nothing (it may publish later); a
	// retention pass that named and deleted it leaves it reserved. At the
	// cap, the pending re-read (rereadPending) settles those a complete
	// listing names (live); absence settles nothing, so one it does not
	// name stays reserved, as one a retention pass deleted.
	pending map[string]string
	// rereadAt is when the last pending re-read began (zero: none yet).
	rereadAt time.Time
	// incomplete are the cycles that took no checkpoint (their sync not ok), by name: the sync's answer.
	incomplete  map[string]string
	counts      map[string]int // checkpoint outcomes, "skipped", and "capped" (skipped for the snapshot cap)
	retired     map[string]int // retirements by "<path> <outcome>"
	checkpoints []map[string]any
	err         error // the first failure to record: everything stops
}

func (s *sessionRun) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var stop *tr.RunStopError
	if s.err == nil || errors.As(err, &stop) && !errors.As(s.err, &stop) {
		s.err = err // a run stop is never hidden behind an earlier failure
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

// sessionWorse says a is worse than b: unknown over refused over ok.
func sessionWorse(a, b string) bool {
	rank := map[string]int{tr.OutcomeOK: 0, tr.OutcomeRefused: 1, tr.OutcomeUnknown: 2}
	return rank[a] > rank[b]
}

// Why a pending checkpoint keeps its slot.
const (
	sessionNotNamed            = "not named by any inventory"
	sessionDeletedWhileUnknown = "deleted while unknown"
)

// sessionOutcome types one guest command by its exit status alone.
func sessionOutcome(code int, err error, wall, bound time.Duration) (string, string) {
	switch {
	case err != nil:
		return tr.OutcomeUnknown, "no exit status: " + err.Error()
	case code == 0:
		return tr.OutcomeOK, ""
	case (code == 124 || code == 137) && wall >= bound:
		return tr.OutcomeUnknown, fmt.Sprintf("timeout after %ds (exit %d)", int(bound/sessionSecond), code)
	}
	return tr.OutcomeRefused, fmt.Sprintf("exit %d", code)
}

// guest runs one guest command from the mount under timeout(1) at bound,
// its output into its log, and records it as one session_step.
//
// The command runs in a session of its own whose leader is the ownership
// anchor (sessionGroupCmd): the leader's pid and start time are written to
// the command's receipt before the command starts, and the leader holds
// after the command ends until the step settles it. Whatever ended the
// command (its exit, its bound, the step's context: the run stopped), the
// step settles the session before it returns (sessionSettle, under a
// context of its own): the members outside the anchor's group TERM, then
// KILL, by group id while the anchor is the recorded one; the anchor last.
// The settlement is recorded with the step (group). A settlement that
// cannot read the process table, leaves a member after KILL, or finds the
// anchor gone or replaced (nothing is signalled then) stops the run (a
// tr.RunStopError, whatever the step's ignore_error): no later checkpoint,
// tree or phase runs with a guest that may still be alive.
func (s *sessionRun) guest(ctx context.Context, kind, name string, round int, words []string, bound time.Duration, extra map[string]any) (string, error) {
	idx, log, cmd := s.command(name, round, words, bound, nil)
	base := fmt.Sprintf("%s/groups/%04d-%s", s.c.logDir, idx, name)
	h := s.actx.History
	wctx, cancel := context.WithTimeout(ctx, bound+(sessionKillAfterSeconds+sessionWaitGraceSeconds)*sessionSecond)
	start, wall := h.Now(), time.Now()
	_, stderr, code, err := s.node.RunRoot(wctx, sessionGroupCmd(base, cmd))
	end := h.Now()
	cancel()
	se, serr := sessionSettle(context.WithoutCancel(ctx), sessionRootNode{s.node}, base, sessionKillAfterSeconds)
	group := map[string]any{"receipt": se.File, "pgid": se.PGID, "start": se.Start, "state": se.State, "signaled": se.Signaled, "left_after_kill": se.Left}
	if serr != nil {
		group["error"] = serr.Error()
	}
	if err != nil {
		end = h.Now()
	}
	outcome, detail := sessionOutcome(code, err, time.Duration(end-start), bound)
	res := map[string]any{"kind": kind, "name": name, "round": round, "index": idx, "outcome": outcome, "exit": code,
		"start_mono_ns": start, "end_mono_ns": end, "wall_ns": end - start, "timeout_seconds": int(bound / sessionSecond), "log": log}
	if err != nil {
		res["exit"] = nil
	}
	if err != nil || serr != nil || se.Signaled > 0 {
		res["group"] = group
	}
	if serr != nil {
		// The guest's processes may still run: never an outcome to score.
		res["outcome"], res["detail"] = tr.OutcomeUnknown, "the session's settlement failed: "+serr.Error()
		outcome, detail = tr.OutcomeUnknown, ""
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
	if serr != nil {
		return outcome, &tr.RunStopError{Err: fmt.Errorf("the guest command %s (round %d): %w", name, round, serr)}
	}
	return outcome, nil
}

// sessionGroupCmd runs cmd in a session of its own whose leader is the
// ownership anchor (sessionSettle). The shell creates base.launch, then
// setsid starts the leader in a background job (not a group leader, so
// setsid does not fork), its input /dev/null and its output and error
// base.out (never the runner's pipes: a runner killed by its context
// waits for EOF on them). The leader writes its own pid and start time
// (field 22 of /proc/PID/stat) to base.pgid, the receipt, before anything
// else of the session exists; then, unless base.cancel is there (a
// cleanup came first: "ended: cancelled before start", nothing started),
// it runs cmd as its child, waits for it, writes its exit status to
// base.rc, and HOLDS: it stays alive until the step's settlement ends it
// (base.disarm, or the step's KILL of its group), at most
// sessionAnchorHoldSeconds. While it lives, its session id and its group
// id cannot be reused, so the session's members are the step's own. The
// shell answers the command's exit status (base.rc) as soon as it is
// written, the leader's own status when it ended first.
func sessionGroupCmd(base, cmd string) string {
	pgid, rc := shellQuote(base+".pgid"), shellQuote(base+".rc")
	leader := sessionStartFn + " s=$(st $$); [ \"$s\" != gone ] || exit " + strconv.Itoa(goTestReceiptFailedExit) +
		"; { echo \"$$ $s\" >" + pgid + "; } || exit " + strconv.Itoa(goTestReceiptFailedExit) +
		"; if [ -e " + shellQuote(base+".cancel") + " ]; then echo 'ended: cancelled before start' >>" + pgid +
		"; exit 0; fi; sh -c " + shellQuote(cmd) + " & c=$!; wait $c; echo $? >" + shellQuote(base+".rc.tmp") +
		" && mv " + shellQuote(base+".rc.tmp") + " " + rc +
		"; i=0; while [ ! -e " + shellQuote(base+".disarm") + " ] && [ $i -lt " + strconv.Itoa(sessionAnchorHoldSeconds) +
		" ]; do sleep 1; i=$((i+1)); done"
	return "{ mkdir -p " + shellQuote(dirOf(base)) + " && : >" + shellQuote(base+".launch") + "; } && { setsid sh -c " + shellQuote(leader) +
		" </dev/null >" + shellQuote(base+".out") + " 2>&1 & p=$!; while [ ! -e " + rc + " ] && kill -0 $p 2>/dev/null; do sleep 0.2; done;" +
		" if [ -e " + rc + " ]; then exit $(cat " + rc + "); fi; wait $p; exit $?; }"
}

// sessionAnchorHoldSeconds bounds how long a session's leader holds after
// its command ended, waiting for the step's settlement.
const sessionAnchorHoldSeconds = 600

// sessionStartFn is the shell function st PID: the process's start time
// (field 22 of /proc/PID/stat, read after the last ')' of the command
// name), or "gone".
const sessionStartFn = `st() { s=$(cat /proc/$1/stat 2>/dev/null) || { echo gone; return; }; s=${s##*) }; set -- $s; echo "${20:-gone}"; };`

// sessionMembers reads `ps -e -o pid=,pgid=,sid=`: the members of session
// sid other than its leader's group (their pids), and the groups they
// belong to (each above 1, once, in order). A group never spans sessions,
// so each is the session's own; timeout(1) moves itself and its command
// into such a group. The leader's group (sid itself) is the anchor's, ended
// last.
func sessionMembers(ps string, sid int) (members, groups []int) {
	seen := map[int]bool{}
	for _, l := range strings.Split(ps, "\n") {
		f := strings.Fields(l)
		if len(f) != 3 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		pg, e2 := strconv.Atoi(f[1])
		sd, e3 := strconv.Atoi(f[2])
		if e1 != nil || e2 != nil || e3 != nil || sd != sid || pg == sid {
			continue
		}
		members = append(members, pid)
		if pg > 1 && !seen[pg] {
			seen[pg] = true
			groups = append(groups, pg)
		}
	}
	return members, groups
}

// sessionEnd is what settling one guest command's session found and did.
type sessionEnd struct {
	File  string `json:"receipt"`
	PGID  int    `json:"pgid"`
	Start string `json:"start,omitempty"`
	// State: none (no receipt: the leader will not start the command),
	// cancelled (the leader saw the cancel marker), ended (already
	// settled), settled (this settlement ended it), or the failure's kind:
	// anchor_lost, table_unreadable, residue.
	State    string `json:"state"`
	Signaled int    `json:"signaled"`
	Left     int    `json:"left_after_kill"`
}

// sessionCensus is one bracketed reading of a session: the receipt
// (recorded pid and start), the anchor's live start before and after, and
// the process table between them.
type sessionCensus struct {
	receipt       string // none, cancelled, ended, or "PID START"
	pid           int
	start         string
	live1, live2  string
	table         string
	tableReadable bool
}

func (c sessionCensus) anchorAlive() bool {
	return c.start != "" && c.live1 == c.start && c.live2 == c.start
}

// sessionSettle settles one guest command's session (base: its path
// without an extension) under its own bounded context, after the command
// ended or the step's context did. Ownership: a process is the step's only
// as a member of the session whose leader (the anchor) the step started
// and that still lives, by pid AND start time, read live. Never a signal
// outside that live session, never by name, never once the anchor is gone
// or replaced: then the residue is unknown and the settlement fails.
//
//   - FIRST base.cancel, THEN the receipt (no receipt: the leader will not
//     start the command; nothing to settle);
//   - a census, the anchor's start read before and after the process table;
//     the members of the session outside the anchor's group are signalled
//     by group id, TERM, then (after grace, while any remains) KILL, each
//     signal command checking again that the anchor is the recorded one and
//     that the group still holds a member of the session;
//   - then the anchor's own group: base.disarm and KILL to it, the anchor
//     last, and it must be gone, with no member of its session left;
//   - "ended" appended to the receipt.
//
// An unreadable process table, a member left after KILL, or an anchor gone
// or replaced fails the settlement (an error; the step stops the run).
func sessionSettle(ctx context.Context, node runner, base string, grace int) (sessionEnd, error) {
	pgidFile := base + ".pgid"
	e := sessionEnd{File: pgidFile}
	c, cancel := context.WithTimeout(ctx, time.Duration(2*grace+4)*time.Second+goTestSetupSeconds*time.Second)
	defer cancel()
	fail := func(state, format string, a ...any) (sessionEnd, error) {
		e.State = state
		return e, fmt.Errorf("%s: "+format, append([]any{pgidFile}, a...)...)
	}
	census := func(first bool) (sessionCensus, error) {
		cmd := sessionCensusCmd(base, first)
		out, stderr, code, err := node.Run(c, cmd)
		if err != nil || code != 0 {
			return sessionCensus{}, fmt.Errorf("the census: exit %d %v %s", code, err, firstLine(stderr))
		}
		return parseSessionCensus(out)
	}
	cs, err := census(true)
	if err != nil {
		return fail("table_unreadable", "%v", err)
	}
	switch cs.receipt {
	case "none", "cancelled", "ended":
		e.State = cs.receipt
		return e, nil
	}
	e.PGID, e.Start = cs.pid, cs.start
	if !cs.anchorAlive() {
		return fail("anchor_lost", "the anchor (pid %d, start %s) is not the recorded one (%s, %s): nothing signalled, the residue unknown", cs.pid, cs.start, cs.live1, cs.live2)
	}
	if !cs.tableReadable {
		return fail("table_unreadable", "the process table could not be read: nothing signalled")
	}
	members, groups := sessionMembers(cs.table, cs.pid)
	e.Signaled = len(members)
	signal := func(sig string, groups []int, anchorToo bool) error {
		out, stderr, code, err := node.Run(c, sessionSignalCmd(base, cs.pid, cs.start, sig, groups, anchorToo))
		if err != nil || code != 0 {
			return fmt.Errorf("kill -%s: exit %d %v %s", sig, code, err, firstLine(stderr))
		}
		if strings.TrimSpace(out) != "signalled" {
			return errAnchorLost
		}
		return nil
	}
	// The members outside the anchor's group: TERM, a grace, KILL.
	for _, sig := range []string{"TERM", "KILL"} {
		if len(groups) == 0 {
			break
		}
		if err := signal(sig, groups, false); err != nil {
			if err == errAnchorLost {
				return fail("anchor_lost", "the anchor changed before the %s: nothing more signalled, the residue unknown", sig)
			}
			return fail("table_unreadable", "%v", err)
		}
		for i := 0; i <= grace; i++ {
			if !pause(c, time.Second) {
				break
			}
			if cs, err = census(false); err != nil || !cs.tableReadable {
				return fail("table_unreadable", "the process table could not be read after the %s %v", sig, err)
			}
			if !cs.anchorAlive() {
				return fail("anchor_lost", "the anchor changed after the %s: the residue unknown", sig)
			}
			if members, groups = sessionMembers(cs.table, cs.pid); len(members) == 0 || sig == "KILL" && i >= 1 {
				break
			}
		}
	}
	if len(members) > 0 {
		e.Left = len(members)
		return fail("residue", "%d member(s) of the session left after KILL: %v", len(members), members)
	}
	// The anchor last: its group, disarmed and killed; it must be gone, and
	// nothing of its session left.
	if err := signal("KILL", nil, true); err != nil {
		if err == errAnchorLost {
			return fail("anchor_lost", "the anchor changed before its own end: the residue unknown")
		}
		return fail("table_unreadable", "%v", err)
	}
	for i := 0; ; i++ {
		if cs, err = census(false); err != nil || !cs.tableReadable {
			return fail("table_unreadable", "the process table could not be read after the anchor's end %v", err)
		}
		left := 0
		for _, l := range strings.Split(cs.table, "\n") {
			if f := strings.Fields(l); len(f) == 3 && f[2] == strconv.Itoa(cs.pid) {
				left++
			}
		}
		if cs.live1 != cs.start && left == 0 {
			break
		}
		if i >= grace || !pause(c, time.Second) {
			e.Left = left
			return fail("residue", "the anchor's session still holds %d process(es) (anchor %s) after its KILL", left, cs.live1)
		}
	}
	if _, stderr, code, err := node.Run(c, "echo ended >>"+shellQuote(pgidFile)); err != nil || code != 0 {
		return fail("table_unreadable", "recording the end: exit %d %v %s", code, err, firstLine(stderr))
	}
	e.State = "settled"
	return e, nil
}

var errAnchorLost = errors.New("the anchor is not the recorded one")

// sessionCensusCmd reads base's receipt and, while it names a session, the
// anchor's start, the process table, and the anchor's start again; first
// creates base.cancel before reading the receipt.
func sessionCensusCmd(base string, first bool) string {
	f := shellQuote(base + ".pgid")
	cmd := ""
	if first {
		cmd = ": >" + shellQuote(base+".cancel") + " || exit 3; "
	}
	return cmd + sessionStartFn + " r=$(head -n1 " + f + " 2>/dev/null); case \"$r\" in '') echo receipt none; exit 0;; esac; " +
		"if grep -q 'cancelled before start' " + f + "; then echo receipt cancelled; exit 0; fi; " +
		"if grep -q '^ended' " + f + "; then echo receipt ended; exit 0; fi; " +
		"echo \"receipt $r\"; set -- $r; a=$1; echo \"live $(st $a)\"; " +
		"if t=$(ps -e -o pid=,pgid=,sid=); then echo \"$t\"; else echo 'table unreadable'; fi; echo \"live2 $(st $a)\""
}

// sessionSignalCmd signals, while the anchor (pid, start) is the recorded
// one: each group that still holds a member of the anchor's session
// (checked right before its signal), or with anchorToo the anchor's own
// group after base.disarm. It answers "signalled", or "anchor lost" with
// nothing sent.
func sessionSignalCmd(base string, pid int, start, sig string, groups []int, anchorToo bool) string {
	p := strconv.Itoa(pid)
	cmd := sessionStartFn + " [ \"$(st " + p + ")\" = " + shellQuote(start) + " ] || { echo 'anchor lost'; exit 0; }; "
	for _, g := range groups {
		gs := strconv.Itoa(g)
		cmd += "[ -n \"$(pgrep -s " + p + " -g " + gs + ")\" ] && kill -" + sig + " -- -" + gs + " 2>/dev/null; "
	}
	if anchorToo {
		cmd += ": >" + shellQuote(base+".disarm") + "; kill -" + sig + " -- -" + p + " 2>/dev/null; "
	}
	return cmd + "echo signalled"
}

// parseSessionCensus reads sessionCensusCmd's answer.
func parseSessionCensus(out string) (sessionCensus, error) {
	var c sessionCensus
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) == 0 {
		return c, errors.New("an empty census")
	}
	head := strings.Fields(lines[0])
	if len(head) < 2 || head[0] != "receipt" {
		return c, fmt.Errorf("the census %q names no receipt", lines[0])
	}
	if len(head) == 2 {
		switch head[1] {
		case "none", "cancelled", "ended":
			c.receipt = head[1]
			return c, nil
		}
		return c, fmt.Errorf("the receipt %q is not a pid and a start time", lines[0])
	}
	if len(head) != 3 {
		return c, fmt.Errorf("the receipt %q is not a pid and a start time", lines[0])
	}
	pid, err := strconv.Atoi(head[1])
	if err != nil || pid <= 1 || head[2] == "" {
		return c, fmt.Errorf("the receipt %q is not a pid above 1 and a start time", lines[0])
	}
	c.receipt, c.pid, c.start = head[1]+" "+head[2], pid, head[2]
	if len(lines) < 3 || !strings.HasPrefix(lines[1], "live ") || !strings.HasPrefix(lines[len(lines)-1], "live2 ") {
		return c, fmt.Errorf("the census is not receipt, live, the table, live2: %q", out)
	}
	c.live1, c.live2 = strings.TrimPrefix(lines[1], "live "), strings.TrimPrefix(lines[len(lines)-1], "live2 ")
	body := lines[2 : len(lines)-1]
	if len(body) == 1 && body[0] == "table unreadable" {
		return c, nil
	}
	c.table, c.tableReadable = strings.Join(body, "\n"), true
	return c, nil
}

// sessionRootNode runs every command as root (the guest's group is root's
// when the guest runs as root).
type sessionRootNode struct{ n runner }

func (r sessionRootNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	return r.n.RunRoot(ctx, cmd)
}
func (r sessionRootNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return r.n.RunRoot(ctx, cmd)
}

// command is one guest command from the mount under timeout(1) at bound,
// its environment the step's (and extra), its output into its log.
func (s *sessionRun) command(name string, round int, words []string, bound time.Duration, extra []string) (int64, string, string) {
	idx := s.seq.Add(1)
	log := fmt.Sprintf("%s/%04d-%s.log", s.c.logDir, idx, name)
	env := append(append([]string{"MOUNT=" + s.c.mount, "WORKSPACE=" + s.c.workspace, "ROUND=" + strconv.Itoa(round), "STEP=" + name}, s.c.env...), extra...)
	cmd := "cd " + shellQuote(s.c.mount) + " && env " + strings.Join(quoteAll(env), " ") +
		fmt.Sprintf(" timeout -k %ds %ds ", sessionKillAfterSeconds, int(bound/sessionSecond)) + strings.Join(quoteAll(words), " ") +
		" > " + shellQuote(log) + " 2>&1"
	return idx, log, cmd
}

// sessionIsolated is the word that runs a session step in a network
// namespace of its own: no interface but its loopback, no route. The
// volume's NVMe/TCP connection is the kernel's, in the host's namespace,
// so the guest's storage is not in it.
var sessionIsolated = []string{"unshare", "--net"}

// isolation proves the steps' network isolation before the first step: the
// script's net-probe (a connect to isolation_probe) run in the host's
// namespace must connect (ok: the target is reachable, the probe can
// succeed) and run in a step's namespace must not (refused: isolated). One
// observe record session_isolation; anything else is an error: the session
// does not start.
func (s *sessionRun) isolation(ctx context.Context) error {
	bound := sessionProbeTimeoutSeconds * time.Second
	probe := func(words []string) string {
		_, _, cmd := s.command("net-probe", 0, append(words, "bash", s.c.script, "net-probe"), bound, []string{"PROBE_HOST=" + s.c.probeHost, "PROBE_PORT=" + s.c.probePort})
		pctx, cancel := context.WithTimeout(ctx, bound+(sessionKillAfterSeconds+sessionWaitGraceSeconds)*time.Second)
		start := time.Now()
		_, _, code, err := s.node.RunRoot(pctx, cmd)
		cancel()
		o, _ := sessionOutcome(code, err, time.Since(start), bound)
		return o
	}
	outside, inside := probe(nil), probe(append([]string{}, sessionIsolated...))
	outcome := "isolated"
	switch {
	case outside != tr.OutcomeOK:
		outcome = "unproven"
	case inside != tr.OutcomeRefused:
		outcome = "not_isolated"
	}
	res := map[string]any{"network": "isolated", "by": strings.Join(sessionIsolated, " "), "probe": s.c.probeHost + ":" + s.c.probePort,
		"outside": outside, "inside": inside, "outcome": outcome}
	if err := s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "session_isolation", Volume: s.c.volume, Result: res}); err != nil {
		return err
	}
	switch outcome {
	case "unproven":
		return fmt.Errorf("the network probe to %s:%s did not connect from the host (%s): the steps' isolation is unproven; the session does not start", s.c.probeHost, s.c.probePort, outside)
	case "not_isolated":
		return fmt.Errorf("the network probe to %s:%s answered %s from inside a step's network namespace: the steps are not isolated; the session does not start", s.c.probeHost, s.c.probePort, inside)
	}
	return nil
}

// claim takes the next checkpoint's name when no cycle is in flight and
// one more snapshot stays within the product's cap; else it returns "" and
// why not (with the checkpoint in flight).
func (s *sessionRun) claim() (name, why, inFlight string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inFlight != "" {
		return "", "in flight", s.inFlight
	}
	if s.live+1 > sessionSnapshotCap {
		return "", "snapshot cap", ""
	}
	s.started++
	s.inFlight = s.c.prefix + strconv.Itoa(s.started)
	s.ours[s.inFlight] = s.started
	return s.inFlight, "", ""
}

// sessionPendingRereadSeconds is the least time between two pending
// re-reads: at most one a minute, however often the cap is met.
const sessionPendingRereadSeconds = 60

// rereadPending, at the cap with checkpoints pending and no cycle in
// flight, re-reads the volume's snapshots (a typed observation of its
// HEAD, v3_op_observe), at most once each sessionPendingRereadSeconds,
// bounded by the observation's runner deadline. A complete listing settles
// every pending name: one it names is known live (counted, and keep_last
// may retire it: retention, or the delete fallback, as after a
// checkpoint); absence settles nothing, since the product's create can
// still publish a name after the runner gave up on its request (the
// holder re-reads HEAD and commits the pending name at the generation it
// then finds). A pending name never seen in an inventory is then settled
// by its own request: resubmitted with the same request id, a replay in
// the product, whose typed answer settles it (succeeded: live; refused:
// freed; else reserved). One a retention pass named and deleted stays
// reserved. An unreadable listing,
// or no observation record of this re-read, changes nothing. Each re-read
// is one observe record checkpoint_pending_reread: the names before it,
// whether the listing was complete, each name resolved and how, the live
// count after it, and why when nothing was resolved. A known snapshot is
// never deleted to make room, and a pending name is never counted absent
// without a complete listing.
func (s *sessionRun) rereadPending(ctx context.Context, trigger string, at int) error {
	s.mu.Lock()
	due := s.inFlight == "" && len(s.pending) > 0 && s.live+1 > sessionSnapshotCap &&
		(s.rereadAt.IsZero() || sessionNow().Sub(s.rereadAt) >= sessionPendingRereadSeconds*sessionSecond)
	var before []string
	for n := range s.pending {
		before = append(before, n)
	}
	if due {
		s.rereadAt = sessionNow()
	}
	s.mu.Unlock()
	if !due {
		return nil
	}
	sort.Strings(before)
	h := s.actx.History
	from := h.NextSeq()
	out, err := sessionObserve(ctx, s.actx, tr.Action{Action: "v3_op_observe", Node: s.c.node, Params: map[string]string{"volume": s.c.volume}})
	to := h.NextSeq()
	res := map[string]any{trigger: at, "pending_before": before, "listing_complete": false}
	var listing []string
	switch {
	case err != nil:
		res["why"] = "the observation: " + err.Error()
	default:
		res["observe_outcome"] = out["value"]
		rs, rerr := randomrun.ObservedWithin(h, randomrun.VerbObserve, s.c.volume, from, to)
		switch {
		case rerr != nil:
			res["why"] = "the observation record: " + rerr.Error()
		case len(rs) == 0:
			res["why"] = "no observation record of this re-read"
		default:
			r := rs[len(rs)-1].Result
			if e, bad := r["snapshots_error"]; bad && e != nil {
				res["why"] = fmt.Sprint("the snapshot listing: ", e)
			} else if names, ok := sessionNames(r["snapshots"]); !ok {
				res["why"] = "the observation holds no snapshot listing"
			} else {
				listing = names
				res["listing_complete"] = true
			}
		}
	}
	resolved := map[string]any{}
	if res["listing_complete"] == true {
		in := map[string]bool{}
		for _, n := range listing {
			in[n] = true
		}
		s.mu.Lock()
		for n, why := range s.pending {
			switch {
			case in[n]:
				resolved[n] = "live"
			case why == sessionNotNamed:
				// Omitted by a complete listing: absence settles nothing.
				// The product's create is not conditional on the
				// generation its request saw: the holder re-reads HEAD and
				// commits the pending name at the generation it then finds,
				// so a request the runner gave up on can still publish. Its
				// own request settles it (below).
			default:
				// A retention pass named and deleted it: a request still in
				// flight could make it again, so it stays reserved.
				resolved[n] = "reserved: " + why
			}
		}
		s.mu.Unlock()
		s.setLive(listing, listing)
	}
	// Each pending checkpoint the listing did not settle, never seen in an
	// inventory, is settled by its own request: resubmitted with the same
	// request id (the declared v3_op_snapshot sends --request-id
	// <volume>-<name>), a replay in the product. The product admits a
	// request id once (CreateSnapshotOperation, core/host/volume/
	// chunk_control.go:944 at product main 0fd6695a) and, before
	// re-admitting work for an operation not yet terminal, settles it from
	// HEAD by its operation instance ("Defence (c)", :957-973), so a
	// resubmit never publishes the name twice. Its typed answer settles the
	// slot: succeeded (ok), the name is live (counted; keep_last may retire
	// it); refused, the slot is freed; anything else (still running,
	// unknown), it stays reserved. One a retention pass named and deleted
	// is not resubmitted: it stays reserved.
	s.mu.Lock()
	var again []string
	for n, why := range s.pending {
		if why == sessionNotNamed {
			again = append(again, n)
		}
	}
	s.mu.Unlock()
	sort.Strings(again)
	for _, n := range again {
		out, err := sessionCheckpoint(ctx, s.actx, tr.Action{Action: "v3_op_snapshot", Node: s.c.node, Params: map[string]string{"volume": s.c.volume, "name": n}})
		if err != nil {
			return fmt.Errorf("resubmit %s: %w", n, err)
		}
		s.mu.Lock()
		switch o := sessionOutcomeOf(out); o {
		case tr.OutcomeOK:
			resolved[n] = "live: its resubmit (the same request id) answered succeeded"
			delete(s.pending, n)
			s.own = append(s.own, n)
			sort.Slice(s.own, func(a, b int) bool { return s.ours[s.own[a]] < s.ours[s.own[b]] })
		case tr.OutcomeRefused:
			resolved[n] = "freed: its resubmit (the same request id) answered refused"
			delete(s.pending, n)
			s.live--
		default:
			resolved[n] = "reserved: its resubmit (the same request id) answered " + o + ": not terminal"
		}
		s.liveExact = len(s.pending) == 0
		s.mu.Unlock()
	}
	if len(resolved) > 0 {
		res["resolved"] = resolved
	}
	s.mu.Lock()
	retire := s.c.keepLast > 0 && s.live-len(s.pending) > s.c.keepLast
	s.mu.Unlock()
	if retire {
		rs, err := s.retire(ctx, "")
		if err != nil {
			return err
		}
		paths := make([]string, len(rs))
		s.mu.Lock()
		for i, r := range rs {
			paths[i] = fmt.Sprint(r["retirement_path"], ":", r["outcome"])
			s.retired[fmt.Sprint(r["retirement_path"], " ", r["outcome"])]++
		}
		s.mu.Unlock()
		res["retirements"] = paths
	}
	s.mu.Lock()
	still := []string{}
	for n := range s.pending {
		still = append(still, n)
	}
	sort.Strings(still)
	res["still_pending"], res["live_after"], res["live_exact"] = still, s.live, s.liveExact
	s.mu.Unlock()
	return h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "checkpoint_pending_reread", Volume: s.c.volume, Result: res})
}

// skip records a checkpoint not taken: at a tick or after a step, why
// ("in flight": a cycle runs, named; "snapshot cap": the next snapshot
// could pass the product's cap, by the live count the step knows).
func (s *sessionRun) skip(trigger string, at int, why, inFlight string) error {
	s.mu.Lock()
	s.counts["skipped"]++
	if why == "snapshot cap" {
		s.counts["capped"]++
	}
	res := map[string]any{trigger: at, "reason": why, "live": s.live, "live_exact": s.liveExact}
	s.mu.Unlock()
	if inFlight != "" {
		res["in_flight"] = inFlight
	}
	if s.c.mode == sessionEvery {
		res["interval_seconds"] = int(s.c.interval / sessionSecond)
	}
	return s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "checkpoint_skipped", Volume: s.c.volume, Result: res})
}

// onTick is one tick of the every mode: a cycle starts, or the tick is
// skipped and recorded.
func (s *sessionRun) onTick(ctx context.Context, tick int) {
	if s.failed() != nil {
		return
	}
	if err := s.rereadPending(ctx, "tick", tick); err != nil {
		s.fail(err)
		return
	}
	name, why, inFlight := s.claim()
	if name == "" {
		if err := s.skip("tick", tick, why, inFlight); err != nil {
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

// sessionOutcomeOf is a child operation's answer: ok, refused, else unknown.
func sessionOutcomeOf(out map[string]string) string {
	if o := out["value"]; o == tr.OutcomeOK || o == tr.OutcomeRefused {
		return o
	}
	return tr.OutcomeUnknown
}

// sessionAnswer is the result of the last completion, among the history
// records from byte offset from on, of an operation of verb on vol.
func sessionAnswer(h *tr.History, from int64, verb, vol string) (map[string]any, bool) {
	f, err := os.Open(h.Path())
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if _, err := f.Seek(from, 0); err != nil {
		return nil, false
	}
	inv := map[uint64]bool{}
	var res map[string]any
	found := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var r tr.HistoryRecord
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch {
		case r.Kind == "invoke" && r.Verb == verb && r.Volume == vol:
			inv[r.Seq] = true
		case r.Kind == "complete" && inv[r.Of]:
			res, found = r.Result, true
		}
	}
	return res, found
}

func sessionHistorySize(h *tr.History) int64 {
	st, err := os.Stat(h.Path())
	if err != nil {
		return 0
	}
	return st.Size()
}

// sessionNames reads a list of names from a typed answer.
func sessionNames(v any) ([]string, bool) {
	l, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(l))
	for _, x := range l {
		n, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// retainLive is the volume's snapshots after a retention pass, from its
// typed answer: every snapshot the pass decided on (HEAD's, at the pass:
// its inventory) but those it deleted.
func retainLive(res map[string]any) (inventory, live []string, why string) {
	ds, ok := res["decisions"].([]any)
	if !ok {
		return nil, nil, "the retain answer has no decisions"
	}
	deleted, ok := sessionNames(res["deleted"])
	if !ok {
		return nil, nil, "the retain answer has no deleted list"
	}
	gone := map[string]bool{}
	for _, n := range deleted {
		gone[n] = true
	}
	for _, d := range ds {
		m, _ := d.(map[string]any)
		n, ok := m["name"].(string)
		if !ok {
			return nil, nil, "a retain decision has no name"
		}
		inventory = append(inventory, n)
		if !gone[n] {
			live = append(live, n)
		}
	}
	return inventory, live, ""
}

// setLive takes a typed reading of the volume's snapshots: inventory, the
// snapshots it saw, and names, those live after it. A pending checkpoint
// named live is settled (counted in names); one the reading saw and
// deleted stays reserved ("deleted while unknown"); one it did not see
// keeps its slot. The live count is exact only with none pending; this
// step's own live checkpoints are those named, oldest first.
func (s *sessionRun) setLive(inventory, names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := map[string]bool{}
	for _, n := range names {
		kept[n] = true
		delete(s.pending, n)
	}
	for _, n := range inventory {
		if _, open := s.pending[n]; open && !kept[n] {
			s.pending[n] = sessionDeletedWhileUnknown
		}
	}
	s.live, s.liveExact = len(names)+len(s.pending), len(s.pending) == 0
	s.own = s.own[:0]
	for _, n := range names {
		if _, ok := s.ours[n]; ok {
			s.own = append(s.own, n)
		}
	}
	sort.Slice(s.own, func(a, b int) bool { return s.ours[s.own[a]] < s.ours[s.own[b]] })
}

// retire brings the known live count (the live count less the pending
// reservations) back to keep_last after an ok checkpoint:
// the product's retention first (v3_op_retain under the policy keep_newest
// = keep_last the step stored), its live count read from its typed answer;
// the delete of the oldest own checkpoint (v3_op_snapshot_delete) only when
// retention is refused or unknown, its answer unreadable, the policy was not
// stored, or it leaves more than keep_last. Each retirement is one observe
// record checkpoint_retire with its retirement_path (retention or
// delete-fallback); one that is not ok ends the retirements of this cycle
// (never retried silently; a delete that answered unknown frees no slot).
func (s *sessionRun) retire(ctx context.Context, cp string) ([]map[string]any, error) {
	h := s.actx.History
	var done []map[string]any
	record := func(r map[string]any) error {
		s.mu.Lock()
		r["checkpoint"], r["live_after"], r["live_exact"] = cp, s.live, s.liveExact
		s.mu.Unlock()
		done = append(done, r)
		return h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "checkpoint_retire", Volume: s.c.volume, Result: r})
	}
	over := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.live-len(s.pending) > s.c.keepLast
	}
	reason := ""
	if s.policy != tr.OutcomeOK {
		reason = "the retention policy was not stored (v3_op_retain_policy " + s.policy + ")"
	} else {
		from := sessionHistorySize(h)
		out, err := sessionRetain(ctx, s.actx, tr.Action{Action: "v3_op_retain", Node: s.c.node, Params: map[string]string{"volume": s.c.volume}})
		if err != nil {
			return done, fmt.Errorf("retain after %s: %w", cp, err)
		}
		o := sessionOutcomeOf(out)
		r := map[string]any{"retirement_path": "retention", "outcome": o}
		if o != tr.OutcomeOK {
			reason = "retention answered " + o
		} else if res, ok := sessionAnswer(h, from, "retain", s.c.volume); !ok {
			reason = "the retain answer is not in the history"
		} else if inventory, live, why := retainLive(res); why != "" {
			reason = why
		} else {
			s.setLive(inventory, live)
			r["deleted"], r["refused"] = res["deleted"], res["refused"]
			if over() {
				reason = "retention left more than keep_last"
			}
		}
		if reason != "" {
			r["fallback_reason"] = reason
		}
		if err := record(r); err != nil {
			return done, err
		}
	}
	for reason != "" && over() {
		s.mu.Lock()
		if len(s.own) == 0 {
			s.mu.Unlock()
			return done, nil
		}
		oldest := s.own[0]
		s.mu.Unlock()
		out, err := sessionRetire(ctx, s.actx, tr.Action{Action: "v3_op_snapshot_delete", Node: s.c.node, Params: map[string]string{"volume": s.c.volume, "name": oldest}})
		if err != nil {
			return done, fmt.Errorf("delete %s: %w", oldest, err)
		}
		o := sessionOutcomeOf(out)
		if o == tr.OutcomeOK {
			s.mu.Lock()
			s.live--
			s.own = s.own[1:]
			s.mu.Unlock()
		}
		if err := record(map[string]any{"retirement_path": "delete-fallback", "reason": reason, "name": oldest, "outcome": o}); err != nil {
			return done, err
		}
		if o != tr.OutcomeOK {
			return done, nil
		}
	}
	return done, nil
}

// cycle is one checkpoint: the guest sync, the snapshot, the retirements,
// and one observe record checkpoint_cycle with the live count after it.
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
	if synced != tr.OutcomeOK {
		// No checkpoint without its sync: the cycle is incomplete, never a checkpoint.
		s.mu.Lock()
		s.incomplete[name] = synced
		entry["outcome"], entry["reason"] = "incomplete", "the guest sync answered "+synced+": no snapshot invoked"
		entry["live_after"], entry["live_exact"] = s.live, s.liveExact
		s.checkpoints = append(s.checkpoints, entry)
		s.mu.Unlock()
		if err := s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "checkpoint_cycle", Volume: s.c.volume, Result: entry}); err != nil {
			s.fail(err)
		}
		return
	}
	out, err := sessionCheckpoint(ctx, s.actx, tr.Action{Action: "v3_op_snapshot", Node: s.c.node, Params: map[string]string{"volume": s.c.volume, "name": name}})
	if err != nil {
		s.fail(fmt.Errorf("checkpoint %s: %w", name, err))
		return
	}
	o := sessionOutcomeOf(out)
	entry["outcome"] = o
	s.mu.Lock()
	s.counts[o]++
	switch o {
	case tr.OutcomeOK:
		s.live++
		s.own = append(s.own, name)
	case tr.OutcomeUnknown:
		// It may hold a slot: reserved until a typed reading names it.
		s.live++
		s.liveExact = false
		s.pending[name] = sessionNotNamed
	}
	// keep_last counts the snapshots known live: a pending reservation holds
	// its slot against the cap, but never makes the driver delete a known one.
	retire := o == tr.OutcomeOK && s.c.keepLast > 0 && s.live-len(s.pending) > s.c.keepLast
	s.mu.Unlock()
	if retire {
		rs, err := s.retire(ctx, name)
		if err != nil {
			s.fail(err)
			return
		}
		paths := make([]string, len(rs))
		s.mu.Lock()
		for i, r := range rs {
			paths[i] = fmt.Sprint(r["retirement_path"], ":", r["outcome"])
			s.retired[fmt.Sprint(r["retirement_path"], " ", r["outcome"])]++
		}
		s.mu.Unlock()
		entry["retirements"] = paths
	}
	s.mu.Lock()
	entry["live_after"], entry["live_exact"] = s.live, s.liveExact
	s.checkpoints = append(s.checkpoints, entry)
	s.mu.Unlock()
	if err := s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "checkpoint_cycle", Volume: s.c.volume, Result: entry}); err != nil {
		s.fail(err)
	}
}

func (s *sessionRun) run(actionCtx context.Context) (map[string]string, error) {
	if err := s.isolation(actionCtx); err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	before, err := s.inputs(actionCtx, "before", "")
	if err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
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
	outcome, ran, why, stoppedBy := tr.OutcomeOK, 0, "", "all steps"
	began := sessionNow()
	for i, st := range s.c.steps {
		if s.failed() != nil {
			break
		}
		if ctx.Err() != nil {
			outcome, why = tr.OutcomeUnknown, fmt.Sprintf("the session bound (%ds) ended it before step %d", int(s.c.sessionBound/sessionSecond), i+1)
			stoppedBy = "the session bound"
			break
		}
		// The planned duration: no new round once it has passed (the round in
		// progress finishes; the setup steps are no round).
		if s.c.plan > 0 && st.Round >= 1 && (i == 0 || s.c.steps[i-1].Round != st.Round) && sessionNow().Sub(began) >= s.c.plan {
			stoppedBy = "planned duration"
			break
		}
		o, err := s.guest(ctx, "step", st.Name, st.Round, append(append([]string{}, sessionIsolated...), "bash", s.c.script, st.Name), s.c.stepBound,
			map[string]any{"network": "isolated"})
		if err != nil {
			s.fail(err)
			break
		}
		ran++
		if s.c.mode == sessionPerStep {
			if err := s.rereadPending(ctx, "step", i+1); err != nil {
				s.fail(err)
				break
			}
			if name, whyNot, _ := s.claim(); name != "" {
				s.cycle(ctx, name, "step", i+1)
			} else if err := s.skip("step", i+1, whyNot, ""); err != nil {
				s.fail(err)
				break
			}
		}
		if o != tr.OutcomeOK {
			outcome, why = o, fmt.Sprintf("step %d %s (round %d) %s", i+1, st.Name, st.Round, o)
			stoppedBy = "a step not ok"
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
	// The staged npm cache again: an offline session must not have changed
	// its content (refused when it did, unknown when it cannot be read).
	after, err := s.inputs(actionCtx, "after", before.Hash)
	if err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	if s.c.npmCache != "" {
		switch a := after.outcome; {
		case a != tr.OutcomeOK && sessionWorse(tr.OutcomeUnknown, outcome):
			outcome, why = tr.OutcomeUnknown, "the npm cache could not be read after the session"
		case a == tr.OutcomeOK && after.Hash != before.Hash && sessionWorse(tr.OutcomeRefused, outcome):
			outcome, why = tr.OutcomeRefused, "the npm cache's content changed during the session"
		}
	}
	// A checkpoint not taken for its sync is in the step's value: the worst
	// of the steps' outcome and the incomplete syncs' answers.
	s.mu.Lock()
	var inc []string
	for n := range s.incomplete {
		inc = append(inc, n)
	}
	sort.Slice(inc, func(a, b int) bool { return s.ours[inc[a]] < s.ours[inc[b]] })
	for _, n := range inc {
		if a := s.incomplete[n]; sessionWorse(a, outcome) {
			outcome = a
			why = fmt.Sprintf("checkpoint %s not taken: its guest sync answered %s", n, a)
		}
	}
	s.mu.Unlock()
	// The steps not run: their count, and the first sessionNotRunListed by name.
	notRun := []string{}
	for _, st := range s.c.steps[ran:] {
		if len(notRun) == sessionNotRunListed {
			break
		}
		notRun = append(notRun, fmt.Sprintf("%s:%d", st.Name, st.Round))
	}
	roundsRun := 0
	for _, st := range s.c.steps[:ran] {
		roundsRun = max(roundsRun, st.Round)
	}
	s.mu.Lock()
	res := map[string]any{"outcome": outcome, "steps": len(s.c.steps), "steps_run": ran, "not_run": notRun, "not_run_count": len(s.c.steps) - ran,
		"stopped_by": stoppedBy, "rounds_run": roundsRun, "plan_seconds": int(s.c.plan / sessionSecond), "checkpoint": s.c.mode,
		"plan_slack_seconds": int(s.c.planSlack / sessionSecond), "interval_seconds": int(s.c.interval / sessionSecond), "keep_last": s.c.keepLast, "checkpoints": append([]map[string]any{}, s.checkpoints...),
		"checkpoints_ok": s.counts[tr.OutcomeOK], "checkpoints_refused": s.counts[tr.OutcomeRefused], "checkpoints_unknown": s.counts[tr.OutcomeUnknown],
		"skipped": s.counts["skipped"], "skipped_snapshot_cap": s.counts["capped"], "retirements": s.retired, "retention_policy": s.policy,
		"live": s.live, "live_exact": s.liveExact, "own_live": append([]string{}, s.own...), "pending": maps.Clone(s.pending), "tree_outcome": tree,
		"checkpoints_incomplete": len(s.incomplete), "setup_steps": s.c.setupSteps, "round_steps": s.c.roundSteps, "network": "isolated"}
	if s.c.commit != "" {
		res["commit"] = s.c.commit
	}
	res["env"] = s.c.userEnv
	if s.c.npmCache != "" {
		res["npm_cache"], res["npm_cache_hash"], res["npm_cache_hash_after"] = s.c.npmCache, before.Hash, after.Hash
		res["npm_cache_changed"] = after.Hash != before.Hash
		res["cache_state"] = before.state
		if before.stateWhy != "" {
			res["cache_state_reason"] = before.stateWhy
		}
	}
	// What the session did not measure is null, its why in unmeasured:
	// never a default a reader could take for a measurement.
	unmeasured := map[string]any{}
	null := func(why string, keys ...string) {
		for _, k := range keys {
			res[k], unmeasured[k] = nil, why
		}
	}
	if s.c.npmCache != "" && after.outcome != tr.OutcomeOK {
		null("the npm cache could not be read after the session ("+after.outcome+")", "npm_cache_hash_after", "npm_cache_changed")
	}
	switch {
	case s.c.mode == sessionNone:
		null("no checkpoint driver (checkpoint none)", "live", "live_exact", "own_live", "pending", "retention_policy")
	case s.policy == "":
		null("keep_last 0: no retention policy stored", "retention_policy")
	}
	if s.c.mode != sessionEvery {
		null("checkpoint "+s.c.mode+": no interval", "interval_seconds")
	}
	if s.c.plan == 0 {
		null("no planned duration (plan_seconds not given)", "plan_seconds", "plan_slack_seconds")
	}
	res["unmeasured"] = unmeasured
	s.mu.Unlock()
	if why != "" {
		res["why"] = why
	}
	if err := s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "session_end", Volume: s.c.volume, Result: res}); err != nil {
		return nil, fmt.Errorf("v3_op_session: %w", err)
	}
	s.actx.Log("  v3_op_session(%s): %s, %d of %d steps, checkpoints ok %d refused %d unknown %d skipped %d, tree %s", s.c.volume, outcome, ran,
		len(s.c.steps), res["checkpoints_ok"], res["checkpoints_refused"], res["checkpoints_unknown"], res["skipped"], tree)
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
	if outcome != tr.OutcomeOK {
		// Not measured: null, never a hash or a count by default.
		res["tree_hash"], res["entries"], res["files"], res["dirs"], res["symlinks"], res["other"] = nil, nil, nil, nil, nil, nil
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

// sessionCacheMethod names the npm cache's content hash in its records.
const sessionCacheMethod = "sha256 over each _cacache/content-v2 file's sha256 by its path, and each _cacache/index-v5 key with the integrity it resolves to; times, access times, npm's logs and temporary files not read"

// sessionCacheCommand lists a staged npm cache for its content hash: every
// content file's sha256 (sha256sum -z, by its path under _cacache), then
// every index bucket's lines, each list closed by its marker. Only the
// content-addressed store and its index are read: npm's own logs (_logs)
// and temporary files change with every run and are not the cache's
// content.
func sessionCacheCommand(cache string) string {
	return "cd " + shellQuote(cache+"/_cacache") + ` && find content-v2 -type f -exec sha256sum -z {} + && printf 'END-CONTENT\0' && find index-v5 -type f -exec cat {} + && printf '\0END-INDEX\0'`
}

type sessionCache struct {
	Hash        string
	Files, Keys int
	outcome     string
	// state is cold after the page cache drop, warm (with stateWhy) when it failed.
	state, stateWhy string
}

// sessionDropCommand writes the dirty pages out, then drops the page cache,
// dentries and inodes (the kernel's drop_caches 3), as root.
const sessionDropCommand = "sync && echo 3 > /proc/sys/vm/drop_caches"

// dropCaches drops the node's page cache: "cold", or "warm" and why not.
func (s *sessionRun) dropCaches(ctx context.Context) (string, string) {
	bound := sessionDropTimeoutSeconds * time.Second
	dctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	start := time.Now()
	_, stderr, code, err := s.node.RunRoot(dctx, sessionDropCommand)
	if o, detail := sessionOutcome(code, err, time.Since(start), bound); o != tr.OutcomeOK {
		if l := firstLine(stderr); l != "" {
			detail += ": " + l
		}
		return "warm", "the page cache drop answered " + o + " (" + detail + ")"
	}
	return "cold", ""
}

var sessionCacheSHA = regexp.MustCompile(`^([0-9a-f]{64}) [ *](content-v2/.+)$`)

// sessionCacheHash is the content hash of a sessionCacheCommand listing:
// the sha256 of each content file, by its path, and each index key with
// the integrity its bucket's last line for it gives (cacache appends; a
// line whose integrity is null deletes the key), in byte order. A line's
// time and size, and any access time, are not in it: npm rewriting an
// entry's time leaves the hash.
func sessionCacheHash(listing string) (sessionCache, error) {
	content, rest, ok := strings.Cut(listing, "END-CONTENT\x00")
	if !ok {
		return sessionCache{}, errors.New("no end of the content list")
	}
	index, ok := strings.CutSuffix(rest, "\x00END-INDEX\x00")
	if !ok {
		return sessionCache{}, errors.New("no end of the index")
	}
	var entries []string
	for _, f := range strings.Split(content, "\x00") {
		if f == "" {
			continue
		}
		m := sessionCacheSHA.FindStringSubmatch(f)
		if m == nil {
			return sessionCache{}, fmt.Errorf("content hash %q does not parse", f)
		}
		entries = append(entries, "c\x00"+m[2]+"\x00"+m[1])
	}
	keys := map[string]string{}
	for _, line := range strings.Split(index, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		_, body, ok := strings.Cut(line, "\t")
		var e struct {
			Key       *string `json:"key"`
			Integrity *string `json:"integrity"`
		}
		if !ok || json.Unmarshal([]byte(body), &e) != nil || e.Key == nil {
			return sessionCache{}, fmt.Errorf("index line %q does not parse", line)
		}
		if e.Integrity == nil {
			delete(keys, *e.Key)
			continue
		}
		keys[*e.Key] = *e.Integrity
	}
	for k, v := range keys {
		entries = append(entries, "k\x00"+k+"\x00"+v)
	}
	sort.Strings(entries)
	h := sha256.New()
	for _, e := range entries {
		h.Write([]byte(e))
		h.Write([]byte{0})
	}
	return sessionCache{Hash: hex.EncodeToString(h.Sum(nil)), Files: len(entries) - len(keys), Keys: len(keys), outcome: tr.OutcomeOK}, nil
}

// inputs hashes the staged npm cache (when the step names one) and records
// it: one observe record session_inputs, before the first step and after
// the session (with changed, against prior). Before the session, a cache
// that cannot be hashed is an error: the session does not start.
func (s *sessionRun) inputs(ctx context.Context, when, prior string) (sessionCache, error) {
	if s.c.npmCache == "" {
		return sessionCache{outcome: tr.OutcomeOK}, nil
	}
	bound := sessionCacheTimeoutSeconds * time.Second
	cctx, cancel := context.WithTimeout(ctx, bound)
	start := time.Now()
	stdout, stderr, code, err := s.node.RunRoot(cctx, sessionCacheCommand(s.c.npmCache))
	cancel()
	o, detail := sessionOutcome(code, err, time.Since(start), bound)
	c := sessionCache{outcome: o}
	if o == tr.OutcomeOK {
		var herr error
		if c, herr = sessionCacheHash(stdout); herr != nil {
			c, detail = sessionCache{outcome: tr.OutcomeUnknown}, "listing: "+herr.Error()
		}
	}
	res := map[string]any{"when": when, "npm_cache": s.c.npmCache, "method": sessionCacheMethod, "outcome": c.outcome}
	if c.outcome == tr.OutcomeOK {
		res["npm_cache_hash"], res["content_files"], res["index_keys"] = c.Hash, c.Files, c.Keys
	} else {
		// Not measured: null, with why; never a hash or a count by default.
		res["npm_cache_hash"], res["content_files"], res["index_keys"] = nil, nil, nil
		res["why"] = "the npm cache could not be read " + when + " the session"
		res["detail"] = detail
		if l := firstLine(stderr); l != "" {
			res["stderr_first_line"] = l
		}
	}
	if when == "before" && c.outcome == tr.OutcomeOK {
		// The hash just read every file of the cache: drop the node's page
		// cache, so the first step reads it cold. A drop that fails is
		// recorded: the run is then labelled warm, and goes on.
		c.state, c.stateWhy = s.dropCaches(ctx)
		res["cache_state"] = c.state
		if c.stateWhy != "" {
			res["cache_state_reason"] = c.stateWhy
		}
	}
	if when == "after" {
		res["changed"] = c.Hash != prior
		if c.outcome != tr.OutcomeOK {
			res["changed"] = nil
		}
	}
	if err := s.actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: s.c.client, Verb: "session_inputs", Volume: s.c.volume, Result: res}); err != nil {
		return c, err
	}
	if when == "before" && c.outcome != tr.OutcomeOK {
		return c, fmt.Errorf("the npm cache %s could not be hashed before the session (%s %s): the session does not start", s.c.npmCache, c.outcome, detail)
	}
	return c, nil
}

// sessionPlanSlack is what a session may still run after its planned
// duration: a round started just before it, every step to its bound and
// its kill and the runner's wait for its exit status; with checkpoints, the
// cycle in flight (every: one; per_step: one after each step of the round).
func sessionPlanSlack(c sessionConfig) (time.Duration, error) {
	d, _, err := sessionPlanSlackWhy(c)
	return d, err
}

func sessionPlanSlackWhy(c sessionConfig) (time.Duration, string, error) {
	n := time.Duration(len(c.roundSteps))
	step := c.stepBound + (sessionKillAfterSeconds+sessionWaitGraceSeconds)*sessionSecond
	why := fmt.Sprintf("%d round step(s) of %ds with their kill and wait", len(c.roundSteps), int(step/sessionSecond))
	if c.mode == sessionNone {
		return n * step, why, nil
	}
	cycle, cwhy, err := sessionCycleBound(c)
	if err != nil {
		return 0, "", err
	}
	if c.mode == sessionPerStep {
		return n * (step + cycle), why + fmt.Sprintf(", each with its checkpoint cycle of %ds (%s)", int(cycle/sessionSecond), cwhy), nil
	}
	return n*step + cycle, why + fmt.Sprintf(", and the checkpoint cycle in flight, %ds (%s)", int(cycle/sessionSecond), cwhy), nil
}

// sessionCycleBound is the longest one checkpoint cycle may take, from the
// runner deadlines of the actions it runs: the guest sync (its bound, its
// kill and the wait), the snapshot's declared attempts (with the pause
// between them) and the driver's observation before and after, and, with
// keep_last, a retention pass and at most the deletes that bring the live
// count from the product's cap back to keep_last.
func sessionCycleBound(c sessionConfig) (time.Duration, string, error) {
	sync := c.syncBound + (sessionKillAfterSeconds+sessionWaitGraceSeconds)*sessionSecond
	snap, err := runnerDeadline("v3_op_snapshot", nil)
	if err != nil {
		return 0, "", err
	}
	obs, err := runnerDeadline("v3_op_observe", nil)
	if err != nil {
		return 0, "", err
	}
	attempts, every := 1, 0
	for _, a := range blockActions.File.Actions {
		if a.Action == "v3_op_snapshot" && a.Retry != nil && a.Retry.MaxAttempts > 0 {
			attempts, every = a.Retry.MaxAttempts, a.Retry.EverySeconds
		}
	}
	snapshot := time.Duration(attempts)*snap + time.Duration(attempts-1)*time.Duration(every)*time.Second + 2*obs
	total := sync + snapshot
	why := fmt.Sprintf("sync %ds, snapshot %d attempt(s) and two observations %ds", int(sync/sessionSecond), attempts, int(snapshot/time.Second))
	if c.keepLast > 0 {
		retain, err := runnerDeadline("v3_op_retain", nil)
		if err != nil {
			return 0, "", err
		}
		del, err := runnerDeadline("v3_op_snapshot_delete", nil)
		if err != nil {
			return 0, "", err
		}
		k := sessionSnapshotCap - c.keepLast
		total += retain + time.Duration(k)*del
		why += fmt.Sprintf(", retention %ds and up to %d delete(s) of %ds", int(retain/time.Second), k, int(del/time.Second))
	}
	return total, why, nil
}
