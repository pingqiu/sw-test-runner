package randomrun

// The random run: the generator proposes, the product's typed action
// handlers execute and record, and the outcome is fed back. The history gets,
// besides the operations' own records:
//   - first, an observe record "gen_header": generator version, seed, ops,
//     pool, negative share, weights and the model's own configuration (a
//     replay must match them), and the nightly seed the seed was drawn from
//     when param nightly_seed is set;
//   - with a fault schedule, right after the header an observe record
//     "fault_schedule", and the schedule's kills, restarts, healthy points and
//     resolving observations between the operations (faultRun below); the
//     header then names the model's fault-run version;
//   - the records the driver owes about its own state (Announcer: the block
//     model's "gen_slot", which name holds which pool slot), after the
//     header, before each gen_step and before the coverage;
//   - before each operation, an observe record "gen_step": its number,
//     action, params and the limit a negative probes. That is the replay
//     script, and it ties every operation record to its proposal;
//   - two observations of the subject before every negative operation (the
//     first pair is the baseline: equal, with nothing between them), one
//     right before an ordinary operation the driver asks for
//     (BeforeObserver), and one after every negative operation and every
//     refusal, so "a refused
//     operation changed nothing" is judged from the observations around it;
//     an action with a declared rerun is re-issued by the driver, each
//     attempt its own operation; a refused attempt that is re-issued is
//     observed right after it (its "after") and again after the pause,
//     right before the next attempt (that one's "before"), a baseline pair
//     across the pause (attempts.go);
//   - after the last operation (in a fault run, after the final healthy
//     point), the model's coverage tail (Model.Tail: gen_steps forced
//     "tail"), then the end-of-run sweep: an observe record "gen_sweep" listing the
//     model's sweep operations, then each through Exec (reads of every block
//     with acknowledged content, and the last observations the checkers need);
//   - last, an observe record "gen_coverage" (also written to the bundle as
//     gen-coverage.json).
// It stops on a runner error (a handler error), never on a product answer.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Runner executes proposals through a product's handlers.
type Runner struct {
	Name     string // the registered action, in messages
	Node     string
	Driver   Driver
	Handlers map[string]tr.ActionHandlerFunc
	// Header, when set, adds the product's run settings to the run's
	// header (get reads the run's parameters); it may refuse the run.
	Header func(get func(string) string) (map[string]any, error)
	// Judge, when set, runs the pack's checkers on a replay's own history
	// (replayjudge.go): a replay matches only with every required checker
	// PASS there.
	Judge JudgeFunc
	// Unjudged says why a Runner has no Judge (a replay's answer names it).
	Unjudged string
	// Now and Sleep are the fault run's clock (a cut's span, the fence
	// hold); nil: the wall clock and a context-bounded sleep. A test gives
	// a fake one.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// outcomeRank orders outcomes for aggregation: the worst wins.
var outcomeRank = map[string]int{tr.OutcomeOK: 0, tr.OutcomeRefused: 1, tr.OutcomeRefusedEffect: 2, tr.OutcomeUnknown: 3}

// worseOutcome returns the worse of two outcomes; "" (none yet) loses to any.
func worseOutcome(a, b string) string {
	if a == "" || outcomeRank[b] > outcomeRank[a] {
		return b
	}
	return a
}

// Exec runs one proposal through its handler, one call per part the Driver
// splits it into, so that every part's outcome counts: the worst is
// returned. An observation answers no outcome (""). A part of an action
// with a declared rerun (Rerunner) is re-issued by the driver (Attempts):
// its outcome is its last attempt's, and the subjects are observed right
// after each refused attempt that is re-issued and right before the next.
func (r Runner) Exec(ctx context.Context, actx *tr.ActionContext, o Op) (string, error) {
	got, _, err := r.exec(ctx, actx, o, nil)
	return got, err
}

// exec is Exec, also answering the attempts made (Attempts' count, summed
// over the parts); hk, when set, runs around the attempts (BeforeFirst
// before the first part's first attempt; AfterLast once after the whole
// operation, whenever BeforeFirst was called: after the last part, and also
// when an earlier part fails, so a store restore covers the whole paused
// operation) and takes the time of its first call. One operation at a time: a second exec on
// the same history while one runs is refused (opGuard); only a fault may run
// beside an operation (inop.go).
func (r Runner) exec(ctx context.Context, actx *tr.ActionContext, o Op, hk *AttemptHooks) (string, int, error) {
	// The common boundary of every operation a generated, random, loop or
	// replayed run executes (its steps, the sweep, faults, outages, the
	// replay): the scenario-only expect never passes it, whoever proposed
	// the operation, and nothing of it runs.
	if err := CheckGenerated(o); err != nil {
		return "", 0, fmt.Errorf("%s: %w", r.Name, err)
	}
	h, ok := r.Handlers[o.Action]
	if !ok {
		return "", 0, fmt.Errorf("%s: no handler for %s", r.Name, o.Action)
	}
	if actx.History != nil {
		leave, ok := enter(opGuard, actx.History)
		if !ok {
			return "", 0, fmt.Errorf("%s: %s %s: %w", r.Name, o.Action, o.Volume, errTwoOperations)
		}
		defer leave()
	}
	if hk == nil {
		hk = &AttemptHooks{}
	}
	// AfterLast belongs to the whole operation, not to its last part: it
	// runs once BeforeFirst was called, whatever part fails (BeforeFirst
	// may have changed the environment even when it answers an error).
	before := false
	worst, attempts, err := r.execParts(ctx, actx, o, h, hk, &before)
	if before && hk.AfterLast != nil {
		if aerr := hk.AfterLast(); aerr != nil {
			if err == nil {
				return "", 0, aerr
			}
			return "", 0, errors.Join(err, aerr)
		}
	}
	return worst, attempts, err
}

// execParts runs the parts of exec (see there); before is set once the
// first part's BeforeFirst was called.
func (r Runner) execParts(ctx context.Context, actx *tr.ActionContext, o Op, h tr.ActionHandlerFunc, hk *AttemptHooks, before *bool) (string, int, error) {
	observation := o.Action == r.Driver.Observe(o.Volume).Action
	worst, attempts := "", 0
	rr := rerunnerOf(r.Driver)
	calls := r.Driver.Calls(o)
	hk.Took = 0
	for i, p := range calls {
		part := &AttemptHooks{}
		if i == 0 && hk.BeforeFirst != nil {
			part.BeforeFirst = func() error {
				*before = true
				return hk.BeforeFirst()
			}
		}
		out, n, err := AttemptsWith(ctx, actx, h, tr.Action{Action: o.Action, Node: r.Node, Params: p}, rr, o.Volume, func() (map[string]any, error) {
			if err := r.observeSubjects(ctx, actx, o); err != nil {
				return nil, err
			}
			return LastObservation(actx.History, o.Volume)
		}, part)
		// The time of one call: a kill timed into an operation lands at a
		// fraction of it, inside the first call, whatever the number of calls.
		if i == 0 {
			hk.Took = part.Took
		}
		if err != nil {
			return "", 0, err
		}
		attempts += n
		if observation {
			continue // an observation has no outcome (its handler answers "observed")
		}
		got := out["value"]
		if _, known := outcomeRank[got]; !known {
			return "", 0, fmt.Errorf("%s: %s returned outcome %q", r.Name, o.Action, got)
		}
		if worst == "" || outcomeRank[got] > outcomeRank[worst] {
			worst = got
		}
	}
	return worst, attempts, nil
}

// subjects are the subjects an operation names (SubjectNamer; default its
// Volume), each once.
func (r Runner) subjects(o Op) []string {
	sn, ok := r.Driver.(SubjectNamer)
	if !ok {
		return []string{o.Volume}
	}
	var out []string
	for _, s := range sn.ObserveSubjects(o) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// observeOne records one observation of subject s.
func (r Runner) observeOne(ctx context.Context, actx *tr.ActionContext, s string) error {
	obs := r.Driver.Observe(s)
	h, ok := r.Handlers[obs.Action]
	if !ok {
		return fmt.Errorf("%s: no handler for %s", r.Name, obs.Action)
	}
	_, err := h(ctx, actx, tr.Action{Action: obs.Action, Node: r.Node, Params: obs.Params})
	return err
}

// observeSubjects records one observation of each subject o names: the
// observation after a refusal.
func (r Runner) observeSubjects(ctx context.Context, actx *tr.ActionContext, o Op) error {
	for _, s := range r.subjects(o) {
		if err := r.observeOne(ctx, actx, s); err != nil {
			return err
		}
	}
	return nil
}

// Step records one proposal and executes it: the gen_step record, two
// observations of the subject before a negative operation, the operation
// through Exec, and an observation after a refusal or a negative. A run and
// a replay both run every step through here, so a replayed history has the
// same shape as a recorded one.
func (r Runner) Step(ctx context.Context, actx *tr.ActionContext, o Op) (string, error) {
	got, _, err := r.step(ctx, actx, o)
	return got, err
}

// step is Step, also answering the attempts made (exec).
// announce writes the records the driver owes (Announcer), if any.
func (r Runner) announce(actx *tr.ActionContext) error {
	a, ok := r.Driver.(Announcer)
	if !ok {
		return nil
	}
	for _, x := range a.Announce() {
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: x.Verb, Result: x.Result}); err != nil {
			return err
		}
	}
	return nil
}

func (r Runner) step(ctx context.Context, actx *tr.ActionContext, o Op) (string, int, error) {
	got, n, _, err := r.stepWith(ctx, actx, o, nil)
	return got, n, err
}

// stepWith is step with hooks around the operation's attempts (exec), also
// answering the time its attempts took.
func (r Runner) stepWith(ctx context.Context, actx *tr.ActionContext, o Op, hk *AttemptHooks) (string, int, time.Duration, error) {
	if hk == nil {
		hk = &AttemptHooks{}
	}
	subjects := r.subjects(o)
	step := map[string]any{"opno": o.No, "action": o.Action, "params": o.Params}
	if o.Negative != "" {
		step["negative"] = o.Negative
	}
	if o.Forced != "" {
		step["forced"] = o.Forced
	}
	if err := r.announce(actx); err != nil {
		return "", 0, 0, err
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_step", Volume: o.Volume, Result: step}); err != nil {
		return "", 0, 0, err
	}
	// Two observations of each subject before a negative operation: with
	// nothing between them they must be equal (the product's background work
	// shows there, not at the refusal), and the second is the refusal's
	// "before". The subjects are every volume the operation names
	// (SubjectNamer), observed pair by pair, and once each after.
	if o.Negative != "" {
		for _, s := range subjects {
			for i := 0; i < 2; i++ {
				if err := r.observeOne(ctx, actx, s); err != nil {
					return "", 0, 0, err
				}
			}
		}
	} else if r.observesBefore(o) {
		// One observation of each subject right before an operation the
		// driver asks for: its clean "before", nothing between.
		for _, s := range subjects {
			if err := r.observeOne(ctx, actx, s); err != nil {
				return "", 0, 0, err
			}
		}
	}
	outcome, attempts, err := r.exec(ctx, actx, o, hk)
	if err != nil {
		return "", 0, 0, err
	}
	// After a refusal (with or without a documented effect) or a negative:
	// one observation of each subject. (A rerun's earlier refused attempts
	// were each observed after by exec.)
	if outcome == tr.OutcomeRefused || outcome == tr.OutcomeRefusedEffect || o.Negative != "" {
		if err := r.observeSubjects(ctx, actx, o); err != nil {
			return "", 0, 0, err
		}
	}
	return outcome, attempts, hk.Took, nil
}

// observesBefore says whether the driver asks for an observation of o's
// subjects right before it (BeforeObserver); a negative has its own two.
func (r Runner) observesBefore(o Op) bool {
	bo, ok := r.Driver.(BeforeObserver)
	return ok && o.Negative == "" && bo.ObserveBefore(o)
}

// ParseConfig reads a run's generic parameters through get: seed, ops, pool,
// negative, weights ("action=integer ..."), gen_seconds (the planned
// duration, Config.PlanSeconds), and the fault schedule (faults:
// a rate above 0, or off; fault_processes; fault_restart_within;
// fault_master_outage: the rate of short master outages, or off;
// fault_net_cut: the rate of heal cuts of the host fault_net_cut_host, or
// off).
func ParseConfig(name string, get func(string) string) (Config, error) {
	var c Config
	var err error
	if c.Seed, err = strconv.ParseUint(get("seed"), 10, 64); err != nil {
		return c, fmt.Errorf("%s: seed: %w", name, err)
	}
	if c.Ops, err = strconv.Atoi(get("ops")); err != nil {
		return c, fmt.Errorf("%s: ops: %w", name, err)
	}
	c.Pool = strings.Fields(get("pool"))
	if s := get("gen_seconds"); s != "" {
		if c.PlanSeconds, err = strconv.Atoi(s); err != nil || c.PlanSeconds < 0 {
			return c, fmt.Errorf("%s: gen_seconds %q: a whole number of seconds, 0 or more", name, s)
		}
	}
	if s := get("negative"); s != "" {
		if c.Negative, err = strconv.ParseFloat(s, 64); err != nil {
			return c, fmt.Errorf("%s: negative: %w", name, err)
		}
	}
	if s := get("weights"); s != "" {
		c.Weights = map[string]int{}
		for _, kv := range strings.Fields(s) {
			k, v, ok := strings.Cut(kv, "=")
			n, err := strconv.Atoi(v)
			if !ok || err != nil {
				return c, fmt.Errorf("%s: weight %q is not action=integer", name, kv)
			}
			c.Weights[k] = n
		}
	}
	if s := get("fault_master_outage"); s != "" && s != "off" {
		if c.MasterOutage, err = strconv.ParseFloat(s, 64); err != nil {
			return c, fmt.Errorf("%s: fault_master_outage: %w", name, err)
		}
	}
	if s := get("faults"); s != "" && s != "off" {
		if c.Faults, err = strconv.ParseFloat(s, 64); err != nil {
			return c, fmt.Errorf("%s: faults: %w", name, err)
		}
	}
	if s := get("fault_net_cut"); s != "" && s != "off" {
		if c.NetCut, err = strconv.ParseFloat(s, 64); err != nil {
			return c, fmt.Errorf("%s: fault_net_cut: %w", name, err)
		}
		c.NetCutHost = get("fault_net_cut_host")
	}
	if c.Faults != 0 || c.MasterOutage != 0 || c.NetCut != 0 {
		// In-operation faults (inop.go): fault_during, the actions a kill is
		// timed into (one each); fault_store, the store process a pause
		// stops around an operation of fault_store_action, for at most
		// fault_store_bound seconds (default 75).
		c.InOp.During = strings.Fields(get("fault_during"))
		c.InOp.Store, c.InOp.StoreAction = get("fault_store"), get("fault_store_action")
		if c.InOp.Store != "" {
			c.StoreBound = 75
			if s := get("fault_store_bound"); s != "" {
				if c.StoreBound, err = strconv.Atoi(s); err != nil || c.StoreBound < 1 || c.StoreBound > 600 {
					return c, fmt.Errorf("%s: fault_store_bound %q: 1..600 seconds", name, s)
				}
			}
		}
		c.FaultProcesses = strings.Fields(get("fault_processes"))
		if s := get("fault_restart_within"); s != "" {
			if c.RestartWithin, err = strconv.Atoi(s); err != nil || c.RestartWithin < 1 {
				return c, fmt.Errorf("%s: fault_restart_within %q", name, s)
			}
		}
	}
	return c, nil
}

// checkerSet is the form of a run's required checker set: names separated by
// commas, as the checkers' own --checkers takes them.
var checkerSet = regexp.MustCompile(`^[A-Za-z0-9_]+(,[A-Za-z0-9_]+)*$`)

// Run drives generator g to its end. get reads the run's own parameters
// beyond the config: nightly_seed (the nightly seed the run's seed was drawn
// from), fault_healthy_wait (the seconds the healthy action polls) and
// checkers (the scenario's required checker set, the same list its judge
// passes to --checkers; recorded in the header for the nightly judge).
func (r Runner) Run(ctx context.Context, actx *tr.ActionContext, g *Generator, get func(string) string) (map[string]string, error) {
	if actx.History == nil {
		return nil, fmt.Errorf("%s: no history (typed operations run only with a run bundle)", r.Name)
	}
	header := g.Header()
	if ns := get("nightly_seed"); ns != "" {
		if _, err := strconv.ParseUint(ns, 10, 64); err != nil {
			return nil, fmt.Errorf("%s: nightly_seed: %w", r.Name, err)
		}
		header["nightly_seed"] = ns
	}
	if cs := get("checkers"); cs != "" {
		if !checkerSet.MatchString(cs) {
			return nil, fmt.Errorf("%s: checkers %q is not a comma-separated list of checker names", r.Name, cs)
		}
		header["checkers"] = cs
	}
	// In the header, so a replay waits the same.
	if w := get("fault_healthy_wait"); w != "" && g.Faulty() {
		if n, err := strconv.Atoi(w); err != nil || n < 0 {
			return nil, fmt.Errorf("%s: fault_healthy_wait %q", r.Name, w)
		}
		header["fault_healthy_wait"] = w
	}
	if r.Header != nil {
		extra, err := r.Header(get)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.Name, err)
		}
		for k, v := range extra {
			if _, taken := header[k]; taken {
				return nil, fmt.Errorf("%s: the product's header field %q is the generator's", r.Name, k)
			}
			header[k] = v
		}
	}
	// The model learns from this run's records only: the feed starts at
	// the run's header, not at records an earlier run left in the history.
	if st, err := os.Stat(actx.History.Path()); err == nil {
		g.fed = st.Size()
	}
	g.gated = true // and from that offset, only after the header itself
	if HeaderGapHook != nil {
		HeaderGapHook()
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_header", Result: header}); err != nil {
		return nil, err
	}
	var fr *faultRun
	if g.Faulty() {
		s := g.Schedule()
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "fault_schedule", Result: s.Record()}); err != nil {
			return nil, err
		}
		fr = newFaultRun(r, s.Events, g, header, nil)
		fr.stopOnUnhealthy = true
	}
	if err := r.announce(actx); err != nil {
		return nil, err
	}
	// The start guard (StartTimer): the fault run's, or with none the run's
	// own on the same clock.
	var starts *startGuard
	if fr != nil {
		starts = fr.starts
	} else {
		now, sleep := r.clock()
		starts = newStartGuard(r.Driver, now, sleep)
	}
	if starts != nil {
		defer actx.History.SetInvokeGate(nil) // the gate is this run's
	}
	// The planned duration runs from here, the run's start (its header).
	if g.cfg.PlanSeconds > 0 {
		now := r.Now
		if now == nil {
			now = time.Now
		}
		start, plan := now(), time.Duration(g.cfg.PlanSeconds)*time.Second
		g.planOver = func() bool { return now().Sub(start) >= plan }
		if c, ok := g.m.(Clocked); ok {
			c.Clock(func() time.Duration { return now().Sub(start) }, plan)
		}
	}
	// latch ends the run on the model's own reason once it knows one
	// (modelStop), recording it once (gen_stop) after operation after.
	recorded := false
	latch := func(after int) (bool, error) {
		if !g.modelStop() {
			return false, nil
		}
		if !recorded {
			recorded = true
			if err := stopRunWhy(actx, after, g.Ended()); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	for {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s: %w after %d operations", r.Name, ctx.Err(), g.no)
		}
		o, ok := g.Next()
		if !ok {
			if d := g.Pause(); d > 0 {
				// The model has nothing now and paces (Pacer): the run
				// waits on its clock and asks again.
				if _, sleep := r.clock(); sleep(ctx, d) != nil {
					return nil, fmt.Errorf("%s: %w after %d operations", r.Name, ctx.Err(), g.no)
				}
				continue
			}
			break
		}
		if fr == nil { // a fault run guards inside its step (after its net cut's guard)
			if err := starts.before(ctx, actx, o); err != nil {
				return nil, fmt.Errorf("%s: operation %d (%s %s): %w", r.Name, o.No, o.Action, o.Volume, err)
			}
		}
		outcome, err := fr.stepOp(ctx, actx, r, o)
		if err != nil {
			return nil, fmt.Errorf("%s: operation %d (%s %s): %w", r.Name, o.No, o.Action, o.Volume, err)
		}
		if fr == nil {
			starts.learnt(o, outcome)
		}
		g.Learn(o, outcome)
		if err := g.feed(actx.History); err != nil {
			return nil, fmt.Errorf("%s: %w", r.Name, err)
		}
		// A reason the model learnt ends the run here: no healthy point, no
		// fault event, nothing queued after it (the end below still restarts
		// what the run killed and sweeps).
		if stop, err := latch(o.No); err != nil {
			return nil, err
		} else if stop {
			break
		}
		if fr != nil {
			fr.note(o, outcome)
			// The resolutions' healthy points: what they recorded is fed, and
			// a reason the model learnt there ends the run before a false
			// healthy verdict is read (an execution error surfaces first).
			err := fr.afterStep(ctx, actx)
			if err != nil && !errors.Is(err, errUnhealthy) {
				return nil, fmt.Errorf("%s: operation %d: %w", r.Name, o.No, err)
			}
			if ferr := g.feed(actx.History); ferr != nil {
				return nil, fmt.Errorf("%s: %w", r.Name, ferr)
			}
			if stop, lerr := latch(o.No); lerr != nil {
				return nil, lerr
			} else if stop {
				break
			}
			if errors.Is(err, errUnhealthy) {
				if err := stopRun(actx, o.No); err != nil {
					return nil, err
				}
				g.stop("unhealthy")
				break
			}
			before := fr.next
			err = fr.afterOp(ctx, actx, o.No)
			if fr.next != before {
				// A fault event ran: what was queued before it was decided on a
				// state the event may have changed (a holder fenced, a volume
				// settled); the queue is dropped, nothing of it is proposed.
				g.queue = nil
				fr.forcing = false
			}
			fr.forceTargets(g)
			if ferr := g.feed(actx.History); ferr != nil {
				return nil, fmt.Errorf("%s: %w", r.Name, ferr)
			}
			// The fault events' healthy points: as above, an execution error
			// first, then the model's reason, then a false healthy verdict.
			if err != nil && !errors.Is(err, errUnhealthy) {
				return nil, fmt.Errorf("%s: %w", r.Name, err)
			}
			if stop, lerr := latch(o.No); lerr != nil {
				return nil, lerr
			} else if stop {
				break
			}
			if errors.Is(err, errUnhealthy) {
				// No more operations against dead subjects: record it, then
				// finish, sweep and end.
				if err := stopRun(actx, o.No); err != nil {
					return nil, err
				}
				g.stop("unhealthy")
				break
			} else if err != nil {
				return nil, fmt.Errorf("%s: %w", r.Name, err)
			}
		}
	}
	if fr != nil {
		if err := fr.finish(ctx, actx); err != nil {
			return nil, fmt.Errorf("%s: end of run: %w", r.Name, err)
		}
	}
	if err := g.feed(actx.History); err != nil {
		return nil, fmt.Errorf("%s: %w", r.Name, err)
	}
	// The coverage tail: forced operations decided from the state, each
	// recorded as a gen_step ("forced": "tail") and learnt. Not after a run
	// stopped at a false healthy point: nothing more against dead volumes;
	// nor once the model knows its own stop (Stopper), learnt before the end
	// of the run, in the end of a fault run or in a tail operation: no new
	// work (the sweep's reads and observations still run).
	for g.Ended() != "unhealthy" {
		if stop, err := latch(g.no); err != nil {
			return nil, err
		} else if stop {
			break
		}
		o, ok := g.Tail()
		if !ok {
			break
		}
		// The end of a fault run (its restart and healthy point) may have
		// held an owed start: the tail's start is guarded too.
		if err := starts.before(ctx, actx, o); err != nil {
			return nil, fmt.Errorf("%s: tail operation %d (%s %s): %w", r.Name, o.No, o.Action, o.Volume, err)
		}
		outcome, err := r.Step(ctx, actx, o)
		if err != nil {
			return nil, fmt.Errorf("%s: tail operation %d (%s %s): %w", r.Name, o.No, o.Action, o.Volume, err)
		}
		starts.learnt(o, outcome)
		g.Learn(o, outcome)
		if err := g.feed(actx.History); err != nil {
			return nil, fmt.Errorf("%s: %w", r.Name, err)
		}
	}
	if _, err := latch(g.no); err != nil {
		return nil, err
	}
	if err := r.sweep(ctx, actx, g.m.Sweep()); err != nil {
		return nil, fmt.Errorf("%s: end-of-run sweep: %w", r.Name, err)
	}
	if err := r.announce(actx); err != nil {
		return nil, err
	}
	cov := g.Coverage()
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_coverage", Result: cov}); err != nil {
		return nil, err
	}
	if actx.Bundle != nil {
		b, _ := json.MarshalIndent(cov, "", "  ")
		if err := os.WriteFile(filepath.Join(actx.Bundle.Dir, "gen-coverage.json"), b, 0o644); err != nil {
			return nil, err
		}
	}
	actx.Log("  %s: %d operations, ended %s", r.Name, g.no, g.Ended())
	return map[string]string{"value": g.Ended(), "proposed": strconv.Itoa(g.no)}, nil
}

// sweep records the gen_sweep marker with the sweep's operations (so a
// replay re-executes the same sweep from the history alone) and runs each
// through Exec. The outcomes are facts for the checkers; nothing is judged.
func (r Runner) sweep(ctx context.Context, actx *tr.ActionContext, ops []Op) error {
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_sweep", Result: map[string]any{"ops": opList(ops)}}); err != nil {
		return err
	}
	for _, o := range ops {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := r.Exec(ctx, actx, o); err != nil {
			return fmt.Errorf("%s %s: %w", o.Action, o.Volume, err)
		}
	}
	return nil
}

// opList is a record's list of operations: action, volume, params.
func opList(ops []Op) []any {
	list := make([]any, 0, len(ops))
	for _, o := range ops {
		p := map[string]any{}
		for k, v := range o.Params {
			p[k] = v
		}
		list = append(list, map[string]any{"action": o.Action, "volume": o.Volume, "params": p})
	}
	return list
}

// parseOps reads a record's list of operations (opList's form) under key.
func parseOps(res map[string]any, key string) ([]Op, error) {
	raw, ok := res[key].([]any)
	if !ok {
		return nil, fmt.Errorf("%s %v", key, res[key])
	}
	out := make([]Op, 0, len(raw))
	for i, x := range raw {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: op %d is %T", key, i, x)
		}
		a, _ := m["action"].(string)
		v, _ := m["volume"].(string)
		ps, ok := m["params"].(map[string]any)
		if a == "" || !ok {
			return nil, fmt.Errorf("%s: op %d %v", key, i, m)
		}
		o := Op{Action: a, Volume: v, Params: map[string]string{}}
		for k, pv := range ps {
			s, ok := pv.(string)
			if !ok {
				return nil, fmt.Errorf("%s: op %d param %s is %T", key, i, k, pv)
			}
			o.Params[k] = s
		}
		out = append(out, o)
	}
	return out, nil
}

// faultRun executes a fault schedule inside a run and a replay (both run it
// through here, so a replayed history has the same shape):
//   - after operation k completes (and is learnt), every event with
//     after_op k runs through the Driver's fault operation;
//   - before each kill, one single look (Driver.Look): "one down at a time"
//     is checked against what is observed, not only against what this run
//     killed. When the look shows anything down the kill is skipped, and so
//     is its restart. The kill's target is resolved first: the model names,
//     at kill time, the process that holds for the scheduled name
//     (Model.KillTarget); none holding skips the kill too. An observe record
//     "fault_kill" {after_op, scheduled, process, down, skipped, why}
//     records the decision; a replay follows the recorded one;
//   - after each restart, the Driver's healthy operation records a `healthy`
//     observation; at a healthy point (it answers healthy=true) every
//     operation whose outcome was unknown since the last healthy point is
//     RESOLVED as the Driver's Resolution says: by its check, or by
//     observing its subjects. A check that does not answer ok leaves the
//     operation pending for the next healthy point;
//   - a short master outage after operation k (see outage) runs as one
//     event, nothing else down meanwhile;
//   - in a run and its replay, a healthy point still false after its full
//     wait ends the run: an observe record "gen_stop" {after_op, why}, then
//     finish, the sweep and the end (no more operations against dead
//     subjects; Ended "unhealthy");
//   - at the end of the run a process still down is restarted (its scheduled
//     restart lay after the last operation), and the run ends on a healthy
//     point with its resolution, so no unknown is left unobserved.
//
// No time decides anything here, and nothing is judged: the observations are
// facts for the checkers.
type faultRun struct {
	r       Runner
	events  []FaultEvent
	next    int    // the first event not yet run
	down    string // the process down now
	pending []Op
	gen     *Generator   // nil in a replay
	wait    string       // the healthy operation's wait ("" for its default: look once)
	outages map[int][]Op // a replay's recorded outage writes, by after_op
	// outageSkips: a replay's recorded skipped outages, by after_op.
	outageSkips map[int]bool
	// kills are a replay's recorded kill decisions, in order (nil: decide
	// from the look); skip is the process whose kill was skipped, so its
	// restart is skipped too.
	kills         []KillDecision
	skip          string
	downScheduled string // the scheduled name of the kill holding f.down down
	// stopOnUnhealthy: a healthy point still false after its full wait ends
	// the run (errUnhealthy) instead of carrying on against dead subjects.
	stopOnUnhealthy bool
	// The in-operation faults (inop.go): the events armed and waiting for
	// their target operation; the scheduled processes of the kill_during
	// events armed (by process) and of those that fired; the measured
	// durations by action; a replay's records by operation number; the
	// store pause's bound; what a fired fault leaves for after the step.
	armed      []FaultEvent
	duringOf   map[string]bool
	fired      map[string]bool
	durations  map[string][]time.Duration
	inOpRecs   map[int]inOpRecord
	inOpSeen   map[int]inOpRecord // what each in-operation fault that fired did in this run
	storeBound int
	post       func(ctx context.Context, actx *tr.ActionContext) error
	forcing    bool // a target operation is queued for an armed fault
	within     int  // the restart bound: an armed store pause's window
	// The network cut open now (its host, when it was proven cut), and
	// whether the scheduled uncut has nothing left to do (the cut was
	// refused, or the span bound uncut it early); now is the clock.
	cut     string
	cutAt   time.Time
	cutDone bool
	now     func() time.Time
	// forcedUncuts: a replay's recorded forced uncuts, by after_op (non-nil
	// in a replay: the span guard follows them, and keeps its own time's
	// protection); replayDiverged: the replay's own time uncut first.
	forcedUncuts   map[int]bool
	replayDiverged bool
	// sleep is the clock's wait (the fence hold); pastFence: a fence probe
	// ran past the fence in the open cut; skippedCuts: a replay's recorded
	// cuts skipped for nothing to probe, by after_op.
	sleep       func(ctx context.Context, d time.Duration) error
	pastFence   bool
	skippedCuts map[int]bool
	// looked: the open cut's look ran (CutLooker).
	looked bool
	// unquiet: a healthy point's wait for no invocation open ran out, and
	// the history has not been seen idle since (quietStart).
	unquiet bool
	// starts guards a start's dispatch by the product's timing rule
	// (StartTimer; nil: none).
	starts *startGuard
}

// stepOp runs one proposed operation: with the in-operation fault it fires
// (inop.go), or as an ordinary step, its attempts' time measured. With no
// fault run (f nil), an ordinary step.
func (f *faultRun) stepOp(ctx context.Context, actx *tr.ActionContext, r Runner, o Op) (string, error) {
	got, _, err := f.stepOpN(ctx, actx, r, o)
	return got, err
}

// stepOpN is stepOp, also answering the attempts made.
func (f *faultRun) stepOpN(ctx context.Context, actx *tr.ActionContext, r Runner, o Op) (string, int, error) {
	if f == nil {
		return r.step(ctx, actx, o)
	}
	if o.Forced == ForcedFault {
		f.forcing = false
	}
	if err := f.opGuard(ctx, actx, o); err != nil {
		return "", 0, err
	}
	// Last before the dispatch: the net cut's guard above may have waited.
	if err := f.starts.before(ctx, actx, o); err != nil {
		return "", 0, err
	}
	if e := f.inOpFor(o); e != nil {
		got, n, fired, err := f.stepInOp(ctx, actx, o, *e)
		if err != nil || fired {
			if err == nil {
				f.starts.learnt(o, got)
			}
			return got, n, err
		}
	}
	got, n, took, err := r.stepWith(ctx, actx, o, nil)
	f.measure(o.Action, took)
	if err == nil {
		f.starts.learnt(o, got)
	}
	return got, n, err
}

// errUnhealthy is a healthy point still false after its full wait.
var errUnhealthy = errors.New("a healthy point still false after its full wait")

// FinishHook, when set (a test seam; nil in a run), runs at the entry of a
// fault run's end (its restart of what is down, or its last healthy point).
var FinishHook func()

// HeaderGapHook, when set (a test seam; nil in a run), runs between the
// feed's start snapshot and the append of the run's header: a record
// another writer appends there is not this run's. It holds no History (the
// package keeps no registry of one): a test's hook writes through its own.
var HeaderGapHook func()

// stopRun records that the run stops proposing after operation opno because
// a healthy point stayed false, and why.
func stopRun(actx *tr.ActionContext, opno int) error {
	return stopRunWhy(actx, opno, errUnhealthy.Error())
}

// stopRunWhy records that the run stops proposing after operation opno, and why.
func stopRunWhy(actx *tr.ActionContext, opno int, why string) error {
	return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_stop",
		Result: map[string]any{"after_op": opno, "why": why}})
}

// KillDecision is one recorded "fault_kill" record: the scheduled process
// of the kill after operation after_op, the process it resolved to, and
// whether it ran.
type KillDecision struct {
	AfterOp   int
	Scheduled string
	Process   string
	Skipped   bool
}

// killDecision resolves a scheduled kill and decides whether it runs. The
// target is the process the model names for it now among those that hold
// (Model.KillTarget; a replay takes the recorded one; with no model, the
// scheduled name). Then one single look: the kill runs only while the look
// shows nothing down and a target exists. The decision is recorded.
func (f *faultRun) killDecision(ctx context.Context, actx *tr.ActionContext, e FaultEvent) (string, bool, error) {
	target, why := e.Process, ""
	if f.gen != nil {
		if p, ok := f.gen.m.KillTarget(e.Process); ok {
			target = p
		} else {
			target, why = "", "nothing holds"
		}
	}
	o := f.r.Driver.Look()
	h, ok := f.r.Handlers[o.Action]
	if !ok {
		return "", false, fmt.Errorf("no handler for %s", o.Action)
	}
	out, err := h(ctx, actx, tr.Action{Action: o.Action, Node: f.r.Node, Params: o.Params})
	if err != nil {
		return "", false, fmt.Errorf("look before kill %s after operation %d: %w", e.Process, e.AfterOp, err)
	}
	down := strings.Fields(out[DownKey])
	if len(down) > 0 && why == "" {
		why = "a process is down"
	}
	skipped := why != ""
	if f.kills != nil {
		k := KillDecision{}
		if len(f.kills) > 0 {
			k = f.kills[0]
		}
		if len(f.kills) == 0 || k.AfterOp != e.AfterOp || (k.Scheduled != e.Process && !(k.Scheduled == "" && k.Process == e.Process)) {
			return "", false, fmt.Errorf("kill %s after operation %d: no recorded fault_kill for it", e.Process, e.AfterOp)
		}
		target, skipped, f.kills = k.Process, k.Skipped, f.kills[1:]
		if skipped && why == "" {
			why = "recorded skipped"
		} else if !skipped {
			why = ""
		}
	}
	if down == nil {
		down = []string{}
	}
	res := map[string]any{"after_op": e.AfterOp, "scheduled": e.Process, "process": target, "down": down, "skipped": skipped}
	if why != "" {
		res["why"] = why
	}
	err = actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "fault_kill", Result: res})
	return target, skipped, err
}

// clock is the run's clock: Now and Sleep, or the wall clock and a
// context-bounded sleep.
func (r Runner) clock() (func() time.Time, func(ctx context.Context, d time.Duration) error) {
	now, sleep := r.Now, r.Sleep
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return now, sleep
}

// newFaultRun takes the header's fault_healthy_wait (absent: "").
func newFaultRun(r Runner, events []FaultEvent, g *Generator, header map[string]any, outages map[int][]Op) *faultRun {
	w, _ := header["fault_healthy_wait"].(string)
	bound, _ := header["fault_store_bound"].(int)
	if b, ok := header["fault_store_bound"].(float64); ok {
		bound = int(b)
	}
	within, _ := header["fault_restart_within"].(int)
	if x, ok := header["fault_restart_within"].(float64); ok {
		within = int(x)
	}
	if within == 0 {
		within = DefaultRestartWithin
	}
	now, sleep := r.clock()
	return &faultRun{r: r, events: events, gen: g, wait: w, outages: outages, duringOf: map[string]bool{}, fired: map[string]bool{}, storeBound: bound, within: within, now: now, sleep: sleep,
		starts: newStartGuard(r.Driver, now, sleep)}
}

// note takes an operation's outcome: an unknown is pending resolution,
// unless the Driver says it has nothing to resolve.
func (f *faultRun) note(o Op, outcome string) {
	if outcome != tr.OutcomeUnknown {
		return
	}
	if check, obs := f.r.Driver.Resolution(o); check != nil || len(obs) > 0 {
		f.pending = append(f.pending, o)
	}
}

// afterOp runs the events scheduled after operation opno (and closes the
// window of an armed store pause).
func (f *faultRun) afterOp(ctx context.Context, actx *tr.ActionContext, opno int) error {
	if h, ok := f.holder(); ok && h.HoldFaults() {
		return f.hold(ctx, actx, opno)
	}
	if err := f.expire(actx, opno); err != nil {
		return err
	}
	if err := f.spanGuard(ctx, actx, opno); err != nil {
		return err
	}
	for f.next < len(f.events) && f.events[f.next].AfterOp <= opno {
		if err := f.run(ctx, actx, f.events[f.next]); err != nil {
			return err
		}
		f.next++
		// The event that ran may have brought the model its own stop
		// (Stopper): the next event at this boundary does not start (the
		// run loop then latches the reason).
		if f.gen != nil && f.next < len(f.events) && f.events[f.next].AfterOp <= opno {
			if err := f.gen.feed(actx.History); err != nil {
				return err
			}
			if st, ok := f.gen.m.(Stopper); ok && st.StopReason() != "" {
				return nil
			}
		}
	}
	return nil
}

// FaultHolder is an optional part of a Model: while HoldFaults says so, the
// run starts no fault (a quiet stretch the model's checkers judge with no
// fault in it). Each event due then is recorded held (a fault_held record)
// and dropped, and so is each in-operation fault armed before; only what
// ends a fault already under way still runs: the restart of the process
// down, the uncut of the cut.
type FaultHolder interface {
	HoldFaults() bool
}

func (f *faultRun) holder() (FaultHolder, bool) {
	if f.gen == nil {
		return nil, false
	}
	h, ok := f.gen.m.(FaultHolder)
	return h, ok
}

// hold is afterOp while the model holds faults (FaultHolder).
func (f *faultRun) hold(ctx context.Context, actx *tr.ActionContext, opno int) error {
	held := func(e FaultEvent) error {
		return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "fault_held", Result: map[string]any{
			"after_op": e.AfterOp, "action": e.Action, "process": e.Process, "target": e.Target, "at_op": opno,
			"why": "held: the model holds faults"}})
	}
	for _, a := range slices.Clone(f.armed) {
		f.disarm(a)
		delete(f.duringOf, a.Process)
		if err := held(a); err != nil {
			return err
		}
	}
	for f.next < len(f.events) && f.events[f.next].AfterOp <= opno {
		e := f.events[f.next]
		f.next++
		if (e.Action == FaultRestart && f.down == e.Process) || (e.Action == FaultNetUncut && f.cut != "") {
			if err := f.run(ctx, actx, e); err != nil {
				return err
			}
			continue
		}
		// Every other event is held, an in-operation one before it is armed
		// (a kill during's restart then finds nothing down: held too).
		if err := held(e); err != nil {
			return err
		}
	}
	return nil
}

// finish ends the run: a process still down is restarted (with its healthy
// point); otherwise one last healthy point.
func (f *faultRun) finish(ctx context.Context, actx *tr.ActionContext) error {
	if FinishHook != nil {
		FinishHook()
	}
	f.next = len(f.events)      // kills scheduled after the last operation do not run
	for _, a := range f.armed { // in-operation faults that never found their operation
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "fault_during", Result: map[string]any{
			"after_op": a.AfterOp, "scheduled": a.Process, "action": a.Action, "hit": false, "why": "MISSED: no target operation before the end"}}); err != nil {
			return err
		}
	}
	f.armed = nil
	var err error
	switch {
	case f.cut != "":
		err = f.netUncut(ctx, actx, FaultEvent{Action: FaultNetUncut, Target: f.cut}) // with its healthy point
	case f.down != "":
		err = f.run(ctx, actx, FaultEvent{Action: FaultRestart, Process: f.down})
	default:
		err = f.healthy(ctx, actx)
	}
	if errors.Is(err, errUnhealthy) {
		return nil // the run ends here anyway; the record says it
	}
	return err
}

func (f *faultRun) run(ctx context.Context, actx *tr.ActionContext, e FaultEvent) error {
	if e.Action == FaultMasterOutage {
		return f.outage(ctx, actx, e)
	}
	if e.Action == FaultNetCut {
		return f.netCut(ctx, actx, e)
	}
	if e.Action == FaultNetUncut {
		if f.cut == "" && f.cutDone {
			f.cutDone = false // refused, or already uncut by the span bound
			return nil
		}
		return f.netUncut(ctx, actx, e)
	}
	if e.Action == FaultKillDuring || e.Action == FaultStorePause {
		if e.Action == FaultKillDuring {
			f.duringOf[e.Process] = true
		}
		f.arm(e)
		return nil
	}
	if e.Action == FaultRestart && f.duringOf[e.Process] {
		delete(f.duringOf, e.Process)
		if !f.fired[e.Process] {
			// The kill during an operation never fired (no target operation
			// before its restart): MISSED, and nothing to restart.
			target := ""
			for _, a := range f.armed {
				if a.Action == FaultKillDuring && a.Process == e.Process {
					target = a.Target
					f.disarm(a)
					break
				}
			}
			if f.gen != nil {
				f.gen.inOp(FaultKillDuring, target, false)
			}
			return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "fault_during", Result: map[string]any{
				"after_op": e.AfterOp, "scheduled": e.Process, "hit": false, "why": "MISSED: no target operation before its restart"}})
		}
		delete(f.fired, e.Process)
	}
	scheduled := e.Process
	if e.Action == FaultKill && e.AfterOp > 0 { // a scheduled kill (finish restarts with after_op 0)
		target, skipped, err := f.killDecision(ctx, actx, e)
		if err != nil {
			return err
		}
		if skipped {
			f.skip = e.Process
			return nil
		}
		e.Process = target
	}
	if e.Action == FaultRestart {
		if f.skip != "" && f.skip == e.Process {
			f.skip = ""
			return nil
		}
		if e.Process == f.downScheduled && f.down != "" {
			e.Process = f.down // the process the kill resolved to
		}
	}
	got, err := f.r.Exec(ctx, actx, f.r.Driver.Fault(e))
	if err != nil {
		return fmt.Errorf("%s %s after operation %d: %w", e.Action, e.Process, e.AfterOp, err)
	}
	if f.gen != nil {
		f.gen.Fault(e.Action, scheduled) // coverage by the schedule's names
		f.gen.m.FaultRan(e.Action, e.Process, got)
	}
	if e.Action == FaultKill {
		f.down, f.downScheduled = e.Process, scheduled
		return nil
	}
	f.down, f.downScheduled = "", ""
	return f.healthy(ctx, actx)
}

// netCut runs a network cut through the driver's fault operation. A cut
// refused changed nothing: its scheduled uncut then runs nothing. Any other
// answer leaves the host cut (an unknown cut is uncut as if it held).
func (f *faultRun) netCut(ctx context.Context, actx *tr.ActionContext, e FaultEvent) error {
	// A cut with nothing to probe on the cut host (the model's Prober) is
	// skipped, recorded; a replay skips where the night did.
	skip := f.skippedCuts[e.AfterOp]
	if f.skippedCuts == nil && f.gen != nil {
		if p, ok := f.gen.m.(Prober); ok && !p.CanProbe() {
			skip = true
		}
	}
	if skip {
		f.cutDone = true
		return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "net_cut_skipped", Result: map[string]any{
			"after_op": e.AfterOp, "host": e.Target, "why": "nothing to probe on the cut host"}})
	}
	f.pastFence, f.looked = false, false
	got, err := f.r.Exec(ctx, actx, f.r.Driver.Fault(e))
	if err != nil {
		return fmt.Errorf("%s %s after operation %d: %w", e.Action, e.Target, e.AfterOp, err)
	}
	if f.gen != nil {
		f.gen.Fault(e.Action, e.Target)
		f.gen.m.FaultRan(e.Action, e.Target, got)
	}
	if got == tr.OutcomeRefused {
		f.cutDone = true
		return nil
	}
	f.cut, f.cutAt, f.cutDone = e.Target, f.now(), false
	return nil
}

// netUncut restores the cut host through the driver's fault operation,
// then asks for a healthy point: the heal (the cut-off holder re-granted).
func (f *faultRun) netUncut(ctx context.Context, actx *tr.ActionContext, e FaultEvent) error {
	if f.cut == "" {
		return fmt.Errorf("%s of %s after operation %d: nothing is cut", e.Action, e.Target, e.AfterOp)
	}
	e.Target = f.cut
	got := ""
	attempts := 0
	// A retry runs only while another attempt still fits the span bound
	// (its own deadline, from now); with no bound stated, up to
	// uncutAttempts; with an uncut that states no deadline, once.
	fits := func() bool {
		bound, reserve, reserveOK, ok := f.spanBound()
		if !ok {
			return true
		}
		return reserveOK && f.now().Sub(f.cutAt)+reserve < bound
	}
	for attempts < uncutAttempts && got != tr.OutcomeOK && (attempts == 0 || fits()) {
		attempts++
		var err error
		if got, err = f.r.Exec(ctx, actx, f.r.Driver.Fault(e)); err != nil {
			return fmt.Errorf("%s %s after operation %d: %w", e.Action, e.Target, e.AfterOp, err)
		}
	}
	if f.gen != nil {
		f.gen.Fault(e.Action, e.Target)
		f.gen.m.FaultRan(e.Action, e.Target, got) // the model ends the cut on ok only
	}
	if got != tr.OutcomeOK {
		// Not proven: the cut stays open for every purpose (custody, the
		// model's fence, no other fault). The run ends here, the cut left
		// to its fail-safe.
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "net_cut_uncut_unproven", Result: map[string]any{
			"after_op": e.AfterOp, "host": e.Target, "attempts": attempts, "outcome": got}}); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s after operation %d answered %s %d time(s); the run ends with %s cut, left to the cut's fail-safe",
			errCutUnresolved, e.Action, e.AfterOp, got, attempts, e.Target)
	}
	f.cut = ""
	return f.healthy(ctx, actx)
}

// uncutAttempts bounds the uncut's retries by the same action: a cut
// ends only on an uncut answered ok.
const uncutAttempts = 3

// errCutUnresolved ends a run whose uncut was not proven: the cut stays
// open, left to its fail-safe.
var errCutUnresolved = errors.New("network cut not proven uncut")

// spanGuard keeps a cut inside the driver's cut-span bound (NetCutter)
// after each operation: once the time since the cut plus the uncut's
// reserve reaches it, or the uncut states no deadline to reserve, the cut
// is uncut now, recorded as net_cut_forced_uncut, and the scheduled uncut
// then runs nothing (before each operation, opGuard bounds that whole step
// by its own deadlines). A replay uncuts where the night's record says
// AND, as protection, wherever its own time reaches the bound first (a
// divergence it records); the recorded uncut that then finds nothing cut
// is recorded too, not an error. No bound, nothing forced.
func (f *faultRun) spanGuard(ctx context.Context, actx *tr.ActionContext, opno int) error {
	recorded := f.forcedUncuts != nil && f.forcedUncuts[opno]
	if recorded && f.cut == "" {
		if !f.replayDiverged {
			return fmt.Errorf("the recorded forced uncut after operation %d finds nothing cut", opno)
		}
		return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "net_cut_replay_divergence", Result: map[string]any{
			"recorded_after_op": opno, "why": "the replay's own time had uncut the cut already"}})
	}
	if f.cut == "" {
		return nil
	}
	bound, reserve, reserveOK, hasBound := f.spanBound()
	elapsed := f.now().Sub(f.cutAt)
	if !recorded && (!hasBound || (reserveOK && elapsed+reserve < bound)) {
		return nil
	}
	return f.forceUncut(ctx, actx, opno, recorded, map[string]any{"elapsed_seconds": elapsed.Seconds()})
}

// spanBound is the driver's cut-span bound and the reserve the uncut needs
// (one attempt's own deadline, OpBound; its retries run only while another
// attempt still fits: netUncut); reserveOK false when the uncut states no
// deadline (then nothing runs inside a cut); ok false when the driver
// states no bound.
func (f *faultRun) spanBound() (bound, reserve time.Duration, reserveOK, ok bool) {
	nc, ok := f.r.Driver.(NetCutter)
	if !ok {
		return 0, 0, false, false
	}
	secs, ok := nc.NetCutSpan()
	if !ok {
		return 0, 0, false, false
	}
	if ob, isB := f.r.Driver.(OpBounder); isB {
		reserve, reserveOK = ob.OpBound(f.r.Driver.Fault(FaultEvent{Action: FaultNetUncut, Target: f.cut}))
	}
	return time.Duration(secs) * time.Second, reserve, reserveOK, true
}

// stepBound is the longest the step of operation o may take inside a cut:
// the operation's own deadline (OpBound: every call and attempt of it) plus
// every observation the step itself runs: two of each subject before a
// negative, one before an operation the driver asks for (BeforeObserver),
// and one after (and one after a refusal, unless the action never
// answers refused: Unrefusable), and two between each re-issue of a
// declared rerun (AttemptCounter), each at the observation's own deadline.
// false when any of these states none.
func (f *faultRun) stepBound(o Op) (time.Duration, bool) {
	ob, ok := f.r.Driver.(OpBounder)
	if !ok {
		return 0, false
	}
	d, ok := ob.OpBound(o)
	if !ok {
		return 0, false
	}
	attempts := 1
	if ac, isA := f.r.Driver.(AttemptCounter); isA {
		attempts = max(ac.MaxAttempts(o.Action), 1)
	}
	perSubject := 1 // after a refusal, or a negative
	if u, isU := f.r.Driver.(Unrefusable); isU && u.NeverRefused(o.Action) && o.Negative == "" {
		perSubject = 0 // it never answers refused: no observation after it
	}
	if o.Negative != "" {
		perSubject += 2
	}
	if f.r.observesBefore(o) {
		perSubject++ // the observation right before it (BeforeObserver)
	}
	perSubject += len(f.r.Driver.Calls(o)) * 2 * (attempts - 1)
	for _, s := range f.r.subjects(o) {
		od, ok := ob.OpBound(f.r.Driver.Observe(s))
		if !ok {
			return 0, false
		}
		d += od * time.Duration(perSubject)
	}
	return d, true
}

// opGuard holds the cut-span bound for the step about to run while a cut
// is open: its whole bound (stepBound), added to the time since the cut
// and the uncut's reserve, must stay under the bound, or it does not run
// inside the cut: the run uncuts first (recorded, after the previous
// operation), then runs it. A step with no stated bound, or a cut whose
// uncut states no deadline, never runs anything inside it. In a replay the
// same protection holds, recorded as a divergence.
func (f *faultRun) opGuard(ctx context.Context, actx *tr.ActionContext, o Op) error {
	if f.cut == "" {
		return nil
	}
	bound, reserve, reserveOK, ok := f.spanBound()
	if !ok {
		return nil
	}
	d, stated := f.stepBound(o)
	elapsed := f.now().Sub(f.cutAt)
	// The fence hold: the first fence probe of the cut runs only once the
	// fence has passed (the cut + the driver's fence seconds), when it still
	// fits the bound from there.
	if fp, isF := f.r.Driver.(FenceProber); isF && fp.FenceProbe(o) && !f.pastFence {
		fence := time.Duration(fp.FenceSeconds()) * time.Second
		if wait := fence - elapsed; wait > 0 && stated && reserveOK && fence+d+reserve < bound {
			res := map[string]any{"before_op": o.No, "host": f.cut, "fence_seconds": fp.FenceSeconds()}
			// The cut look (CutLooker), once per cut, inside the hold when its
			// bound fits the wait; the wait is what is left after it.
			if cl, isL := f.r.Driver.(CutLooker); isL && !f.looked {
				lo, lb := cl.CutLook(f.cut)
				if lb > 0 && lb < wait {
					f.looked = true
					t0 := f.now()
					if err := f.cutLook(ctx, actx, lo, lb); err != nil {
						return err
					}
					res["looked_seconds"] = f.now().Sub(t0).Seconds()
					elapsed = f.now().Sub(f.cutAt)
					wait = fence - elapsed
				}
			}
			res["waited_seconds"] = max(wait, 0).Seconds()
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "net_cut_fence_wait", Result: res}); err != nil {
				return err
			}
			if wait > 0 {
				if err := f.sleep(ctx, wait); err != nil {
					return err
				}
			}
			elapsed = f.now().Sub(f.cutAt)
		}
		if elapsed >= fence {
			f.pastFence = true
		}
	}
	if stated && reserveOK && elapsed+d+reserve < bound {
		return nil
	}
	res := map[string]any{"elapsed_seconds": elapsed.Seconds(), "next_op": o.Action}
	if stated {
		res["next_op_seconds"] = d.Seconds()
	} else {
		res["next_op_seconds"] = "not stated"
	}
	return f.forceUncut(ctx, actx, o.No-1, false, res)
}

// cutLook runs the driver's cut look through its handler, bounded by its
// own bound: an observation (its handler records what it saw), no
// outcome, no gen_step.
func (f *faultRun) cutLook(ctx context.Context, actx *tr.ActionContext, o Op, bound time.Duration) error {
	h, ok := f.r.Handlers[o.Action]
	if !ok {
		return fmt.Errorf("no handler for %s", o.Action)
	}
	lctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	if _, err := h(lctx, actx, tr.Action{Action: o.Action, Node: f.r.Node, Params: o.Params}); err != nil && ctx.Err() == nil {
		return fmt.Errorf("the cut look %s: %w", o.Action, err)
	}
	return ctx.Err()
}

// forceUncut uncuts now, recorded as net_cut_forced_uncut after operation
// opno (with why: res), so the scheduled uncut then runs nothing. In a
// replay, an uncut the night's record did not name there is a divergence:
// recorded as one.
func (f *faultRun) forceUncut(ctx context.Context, actx *tr.ActionContext, opno int, recorded bool, res map[string]any) error {
	bound, reserve, reserveOK, _ := f.spanBound()
	host := f.cut
	res["after_op"], res["host"], res["bound_seconds"] = opno, host, int(bound/time.Second)
	if reserveOK {
		res["reserve_seconds"] = reserve.Seconds()
	} else {
		res["reserve_seconds"] = "not stated"
	}
	if f.forcedUncuts != nil && !recorded {
		res["replay_divergence"] = true
		f.replayDiverged = true
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "net_cut_forced_uncut", Result: res}); err != nil {
		return err
	}
	if err := f.netUncut(ctx, actx, FaultEvent{AfterOp: opno, Action: FaultNetUncut, Target: host}); err != nil {
		return err
	}
	f.cutDone = true
	return nil
}

// OutageNothingServing is a master_outage marker's "skipped" when no volume
// served at the outage: the outage is not run.
const OutageNothingServing = "nothing serving"

// outage runs one short master outage after operation e.AfterOp (skipped,
// with the marker saying so, when nothing serves), in this
// order (the shapes checker MO reads):
//   - an observe record "master_outage": after_op, process, max_seconds and
//     the outage's writes (a replay re-runs the same writes from it);
//   - a healthy point (a normal healthy record: the holders' identities
//     before the kill), resolving as any healthy point does;
//   - the kill of the master; a single look; one write on every serving
//     subject (learnt, an unknown pending like any other); a single look;
//   - the master's restart, bounded by the outage bound, then a healthy point.
//
// Nothing waits on the master in between, so the window from the kill's
// completion to the restart's is the writes and the looks. Whether it was
// short enough, and what the product answered, MO judges.
func (f *faultRun) outage(ctx context.Context, actx *tr.ActionContext, e FaultEvent) error {
	d := f.r.Driver
	master, maxSec, ok := d.MasterOutage()
	if !ok || e.Process != master {
		return fmt.Errorf("master outage of %s after operation %d: the product's master is %q", e.Process, e.AfterOp, master)
	}
	writes := f.outages[e.AfterOp]
	skip := f.outageSkips[e.AfterOp]
	if f.gen != nil {
		writes = f.gen.m.OutageWrites(e.AfterOp)
		skip = len(writes) == 0
	}
	res := map[string]any{"after_op": e.AfterOp, "process": master, "max_seconds": maxSec, "writes": opList(writes)}
	if skip {
		// Nothing serves: no write to make, nothing MO could judge. Skipped,
		// and recorded so a replay skips it too.
		res["skipped"] = OutageNothingServing
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "master_outage", Result: res}); err != nil {
		return err
	}
	if skip {
		return nil
	}
	if err := f.healthy(ctx, actx); err != nil {
		return err
	}
	look := func() error {
		o := d.Look()
		h, ok := f.r.Handlers[o.Action]
		if !ok {
			return fmt.Errorf("no handler for %s", o.Action)
		}
		_, err := h(ctx, actx, tr.Action{Action: o.Action, Node: f.r.Node, Params: o.Params})
		return err
	}
	if _, err := f.r.Exec(ctx, actx, d.Fault(FaultEvent{AfterOp: e.AfterOp, Action: FaultKill, Process: master})); err != nil {
		return fmt.Errorf("master outage after operation %d: kill: %w", e.AfterOp, err)
	}
	if err := look(); err != nil {
		return err
	}
	for _, w := range writes {
		got, err := f.r.Exec(ctx, actx, w)
		if err != nil {
			return fmt.Errorf("master outage after operation %d: %s %s: %w", e.AfterOp, w.Action, w.Volume, err)
		}
		if f.gen != nil {
			f.gen.Learn(w, got)
		}
		f.note(w, got)
	}
	if err := look(); err != nil {
		return err
	}
	if _, err := f.r.Exec(ctx, actx, d.OutageRestart()); err != nil {
		return fmt.Errorf("master outage after operation %d: restart: %w", e.AfterOp, err)
	}
	if f.gen != nil {
		f.gen.Fault(FaultMasterOutage, master)
	}
	return f.healthy(ctx, actx)
}

// healthy asks for a healthy point and, when it is one, resolves.
func (f *faultRun) healthy(ctx context.Context, actx *tr.ActionContext) error {
	o := f.r.Driver.Healthy(f.wait)
	h, ok := f.r.Handlers[o.Action]
	if !ok {
		return fmt.Errorf("no handler for %s", o.Action)
	}
	// A healthy record is a healthy point for C6 only when no invocation is
	// open as it is written (history_check.py healthy_points): another
	// writer's call (a session's checkpoint, a steady load) open then moves
	// C6's due point to a later record, past what the run does next on the
	// unknown's subject (a store pause's follow-up). So the look waits for
	// nothing open and is repeated until its record is one, up to
	// quietLooks looks; the resolution then follows that record.
	for look := 1; ; look++ {
		from, seq, idle := f.quietStart(ctx, actx)
		out, err := h(ctx, actx, tr.Action{Action: o.Action, Node: f.r.Node, Params: o.Params})
		if err != nil {
			return fmt.Errorf("%s: %w", o.Action, err)
		}
		if out[HealthyKey] != HealthyTrue {
			if f.stopOnUnhealthy {
				return errUnhealthy
			}
			return nil // not a healthy point: unknowns stay pending
		}
		// Not idle within the wait: a look again would not be either.
		if !idle || look >= quietLooks || quietRecord(actx.History, from, seq) {
			break
		}
	}
	return f.resolve(ctx, actx)
}

// quietLooks bounds the healthy looks of one healthy point (healthy), and
// quietPolls x quietPoll each wait for no invocation open before a look: a
// session's checkpoint or a steady load's call takes about a second. Past
// the bound the last look stands, as before. A wait that ran out (a call
// that never completes) is not waited again until the history is seen idle
// (faultRun.unquiet): one such call costs one wait, not one per point.
const (
	quietLooks = 10
	quietPolls = 300
	quietPoll  = 100 * time.Millisecond
)

// quietStart waits (bounded) until the history has no invocation open, and
// answers where the next records begin (byte offset and seq) and whether
// none was open there. The seq is read before the count: a call invoked
// between the two is counted (not idle, conservative); with none open, an
// invocation recorded from then on has a seq from seq on, so quietRecord
// sees every call that can be open at a later record.
func (f *faultRun) quietStart(ctx context.Context, actx *tr.ActionContext) (int64, uint64, bool) {
	if actx.History == nil {
		return 0, 0, false
	}
	for i := 0; ; i++ {
		from := historySize(actx.History)
		seq := actx.History.NextSeq()
		if actx.History.Open() == 0 {
			f.unquiet = false
			return from, seq, true
		}
		if f.unquiet || i >= quietPolls || f.sleep == nil || f.sleep(ctx, quietPoll) != nil {
			f.unquiet = f.unquiet || i >= quietPolls
			return from, seq, false
		}
	}
}

// quietRecord says whether the healthy record written since (from, seq) was
// written with no invocation open: the calls invoked from seq on, less
// those completed before it (none was open at seq, quietStart). A history
// with no healthy record there (a driver that records none) has nothing
// for C6 to count: quiet.
func quietRecord(h *tr.History, from int64, seq uint64) bool {
	recs, err := historySince(h, from)
	if err != nil {
		return false
	}
	open := map[uint64]bool{}
	for _, r := range recs {
		if r.Seq < seq {
			continue
		}
		switch r.Kind {
		case tr.HistoryInvoke:
			open[r.Seq] = true
		case tr.HistoryComplete:
			delete(open, r.Of)
		case tr.HistoryObserve:
			if r.Verb == VerbHealthy {
				return len(open) == 0
			}
		}
	}
	return true
}

// resolve resolves every pending unknown, in the order they happened.
func (f *faultRun) resolve(ctx context.Context, actx *tr.ActionContext) error {
	var left []Op
	observed := map[string]bool{}
	failed := map[string]bool{} // subjects with a check still pending
	observe := func(subject string) error {
		if subject == "" || observed[subject] {
			return nil
		}
		observed[subject] = true
		_, err := f.r.Exec(ctx, actx, f.r.Driver.Observe(subject))
		return err
	}
	for _, o := range f.pending {
		check, obs := f.r.Driver.Resolution(o)
		if check != nil {
			got, err := f.r.Exec(ctx, actx, *check)
			if err != nil {
				return fmt.Errorf("resolving operation %d: %w", o.No, err)
			}
			if got != tr.OutcomeOK {
				left = append(left, o)
				failed[o.Volume] = true
			}
			continue
		}
		for _, s := range obs {
			if err := observe(s); err != nil {
				return fmt.Errorf("resolving operation %d: %w", o.No, err)
			}
		}
	}
	if f.gen != nil {
		for _, o := range f.pending {
			if check, _ := f.r.Driver.Resolution(o); check != nil && !failed[o.Volume] {
				f.gen.Resolved(o.Volume)
			}
		}
	}
	f.pending = left
	return nil
}
